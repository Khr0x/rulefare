package rulefare_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"os/exec"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

const module = "github.com/Khr0x/rulefare"

// importRule restricts the direct imports of one package. Standard-library
// imports are always allowed; anything else must match an allowed prefix or be
// listed as an allowed module package.
type importRule struct {
	pkg           string
	allowed       []string
	allowedModule []string
}

// rules is the dependency boundary from the F2 plan: the engine stays
// independent of the platform, money stays a leaf package, and tenancy talks
// to PostgreSQL only through internal/postgres and validates currencies with
// the leaf money package.
var rules = []importRule{
	{pkg: module + "/engine", allowed: []string{"github.com/google/cel-go/"}},
	{pkg: module + "/internal/money"},
	{pkg: module + "/internal/tenancy", allowedModule: []string{module + "/internal/postgres", module + "/internal/money"}},
}

type listedPackage struct {
	ImportPath string
	Imports    []string
	Standard   bool
	Export     string
}

func TestDependencyBoundaries(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-json", "./...").Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			t.Fatalf("go list: %v\n%s", err, exitErr.Stderr)
		}
		t.Fatalf("go list: %v", err)
	}
	packages := map[string]listedPackage{}
	decoder := json.NewDecoder(strings.NewReader(string(out)))
	for {
		var p listedPackage
		if err := decoder.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("decode go list output: %v", err)
		}
		packages[p.ImportPath] = p
	}
	if _, ok := packages[module+"/engine"]; !ok {
		t.Fatal("engine package not found; the boundary check would pass vacuously")
	}
	for _, v := range violations(packages, rules) {
		t.Error(v)
	}
}

func TestDependencyBoundariesDetectViolations(t *testing.T) {
	packages := map[string]listedPackage{
		module + "/engine": {ImportPath: module + "/engine", Imports: []string{
			"fmt", "github.com/google/cel-go/cel", module + "/internal/postgres", "github.com/jackc/pgx/v5",
		}},
		"fmt":                          {ImportPath: "fmt", Standard: true},
		"github.com/google/cel-go/cel": {ImportPath: "github.com/google/cel-go/cel"},
		module + "/internal/postgres":  {ImportPath: module + "/internal/postgres"},
		"github.com/jackc/pgx/v5":      {ImportPath: "github.com/jackc/pgx/v5"},
	}
	got := violations(packages, rules)
	want := []string{
		module + "/engine imports forbidden package " + module + "/internal/postgres",
		module + "/engine imports forbidden package github.com/jackc/pgx/v5",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("violations = %q, want %q", got, want)
	}
}

func TestTenancyDependencyBoundary(t *testing.T) {
	packages := map[string]listedPackage{
		module + "/internal/tenancy": {
			ImportPath: module + "/internal/tenancy",
			Imports: []string{
				"fmt", module + "/internal/postgres", module + "/internal/money", "github.com/jackc/pgx/v5",
			},
		},
		"fmt":                         {ImportPath: "fmt", Standard: true},
		module + "/internal/postgres": {ImportPath: module + "/internal/postgres"},
		module + "/internal/money":    {ImportPath: module + "/internal/money"},
		"github.com/jackc/pgx/v5":     {ImportPath: "github.com/jackc/pgx/v5"},
	}
	got := violations(packages, rules)
	want := []string{module + "/internal/tenancy imports forbidden package github.com/jackc/pgx/v5"}
	if !slices.Equal(got, want) {
		t.Fatalf("violations = %q, want %q", got, want)
	}
}

// TestNoFloatingPointInInternal type-checks the production packages under
// internal/ and fails when any expression or declaration has effective type
// float32 or float64, including inferred types such as `var x = 0.1` or
// `math.Sqrt(2)`. Money stays in exact integer minor units; there is no
// exception list that could hide a new use. Test files are skipped because
// decoding JSON numbers into float64 is legitimate there.
func TestNoFloatingPointInInternal(t *testing.T) {
	found, err := floatViolations(os.DirFS("."), "internal")
	if err != nil {
		t.Fatal(err)
	}
	for _, violation := range found {
		t.Error(violation)
	}
}

func TestFloatGuardDetectsViolations(t *testing.T) {
	fsys := fstest.MapFS{
		"internal/money/money.go": {
			Data: []byte("package money\n\ntype Amount struct {\n\tValue float64\n\tRate float32\n}\n"),
		},
		"internal/money/money_test.go": {
			Data: []byte("package money\n\nvar ignored float64\n"),
		},
		// Inferred types, tuple results and imported named types count: none of
		// these lines writes a float type, and ParseFloat returns
		// (float64, error).
		"internal/httpapi/middleware.go": {
			Data: []byte("package httpapi\n\nimport (\n\t\"fmt\"\n\t\"math\"\n\t\"sort\"\n\t\"strconv\"\n)\n\nvar duration = float64(1)\nvar saldo = 0.1\nvar tasa = math.Sqrt(2)\nvar explicito float64\nvar tuple = fmt.Sprint(strconv.ParseFloat(\"1\", 64))\nvar ordered sort.Float64Slice\n"),
		},
	}

	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"internal/httpapi/middleware.go:10: float64",
		"internal/httpapi/middleware.go:11: float64",
		"internal/httpapi/middleware.go:12: float64",
		"internal/httpapi/middleware.go:13: float64",
		"internal/httpapi/middleware.go:14: float64",
		"internal/httpapi/middleware.go:15: float64",
		"internal/money/money.go:3: float32",
		"internal/money/money.go:3: float64",
		"internal/money/money.go:4: float64",
		"internal/money/money.go:5: float32",
	}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations = %q, want %q", found, want)
	}
}

func TestFloatGuardRespectsBuildConstraints(t *testing.T) {
	// Both platform files declare the same name. Type-checking them together
	// would fail, but the guard must analyze only the files selected for the
	// current GOOS.
	fsys := fstest.MapFS{
		"internal/probe/probe.go":            {Data: []byte("package probe\n")},
		"internal/probe/probe_darwin.go":     {Data: []byte("package probe\n\nvar platform float64\n")},
		"internal/probe/probe_linux.go":      {Data: []byte("package probe\n\nvar platform float32\n")},
		"internal/probe/directive_darwin.go": {Data: []byte("//go:build darwin\n\npackage probe\n\nvar directive int64\n")},
		"internal/probe/directive_linux.go":  {Data: []byte("//go:build linux\n\npackage probe\n\nvar directive float32\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatalf("platform files were mixed: %v", err)
	}
	var want []string
	switch build.Default.GOOS {
	case "darwin":
		want = []string{"internal/probe/probe_darwin.go:3: float64"}
	case "linux":
		want = []string{
			"internal/probe/directive_linux.go:5: float32",
			"internal/probe/probe_linux.go:3: float32",
		}
	}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations = %q, want %q", found, want)
	}
}

func TestFloatGuardChecksManyAndLegacyTags(t *testing.T) {
	fsys := fstest.MapFS{
		"internal/many/many.go": {
			Data: []byte("//go:build t1 && t2 && t3 && t4 && t5 && t6 && t7 && t8 && t9\n\npackage many\n\nvar nine float64\n"),
		},
		"internal/legacy/legacy.go": {
			Data: []byte("// +build alpha\n// +build beta\n\npackage legacy\n\nvar old float64\n"),
		},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"internal/legacy/legacy.go:6: float64",
		"internal/many/many.go:5: float64",
	}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations = %q, want %q", found, want)
	}
}

func TestFloatGuardChecksCombinedBuildTags(t *testing.T) {
	// saldo is an int64 in every single-tag variant and becomes float64 only
	// when alpha and beta are both set. The untagged consumer must be checked
	// in that combined variant.
	fsys := fstest.MapFS{
		"internal/cross/cross.go":    {Data: []byte("package cross\n\nvar saldo = value()\n")},
		"internal/cross/default.go":  {Data: []byte("//go:build !(alpha && beta)\n\npackage cross\n\nfunc value() int64 { return 0 }\n")},
		"internal/cross/combined.go": {Data: []byte("//go:build alpha && beta\n\npackage cross\n\nfunc value() float64 { return 0 }\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"internal/cross/combined.go:5: float64",
		"internal/cross/cross.go:3: float64",
	}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations = %q, want %q", found, want)
	}
}

func TestFloatGuardScansCgoFileFloats(t *testing.T) {
	if os.Getenv("CGO_ENABLED") == "0" {
		t.Skip("cgo disabled")
	}
	// Rate is inferred as float64 from math.Sqrt(2) inside a cgo file, and
	// Uses references Count, which is declared in that same cgo file.
	fsys := fstest.MapFS{
		"internal/probe/probe.go": {Data: []byte("package probe\n\nvar Uses = Count + 1\n")},
		"internal/probe/cgo.go":   {Data: []byte("package probe\n\n/* #include <stdlib.h> */\nimport \"C\"\nimport \"math\"\n\nvar Rate = math.Sqrt(2)\nvar Count = 3\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatalf("cgo file: %v", err)
	}
	want := []string{"internal/probe/cgo.go:7: float64"}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations = %q, want %q", found, want)
	}
}

func TestFloatGuardDetectsGenericTypeArguments(t *testing.T) {
	fsys := fstest.MapFS{
		"internal/probe/probe.go": {Data: []byte("package probe\n\ntype Amount[T any] struct {\n\tValue T\n}\n\nvar amount Amount[float64]\nvar other Amount[int64]\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"internal/probe/probe.go:7: float64"}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations = %q, want %q", found, want)
	}
}

func TestFloatGuardCgoConversionsAndCalls(t *testing.T) {
	if os.Getenv("CGO_ENABLED") == "0" {
		t.Skip("cgo disabled")
	}
	// C.double keeps its float64 effective type, preamble functions
	// returning double (directly or through typedef) do too, the C calls as
	// statements (including defer C.rate()) do not derail the type-check,
	// and Rate in the plain file is still seen.
	fsys := fstest.MapFS{
		"internal/probe/probe.go": {Data: []byte("package probe\n\nimport \"math\"\n\nvar Rate = math.Sqrt(2)\n")},
		"internal/probe/cgo.go":   {Data: []byte("package probe\n\n/* #include <stdlib.h>\ntypedef double rate_t;\nstatic rate_t rate(void) { return 0.5; }\nstatic double direct(void) { return 0.5; } */\nimport \"C\"\n\nvar Double = C.double(2)\nvar CRate = C.rate()\nvar Direct = C.direct()\n\nfunc Release() { C.free(nil); defer C.rate(); go C.free(nil) }\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatalf("cgo file: %v", err)
	}
	want := []string{
		"internal/probe/cgo.go:9: float64",
		"internal/probe/cgo.go:10: float64",
		"internal/probe/cgo.go:11: float64",
		"internal/probe/probe.go:5: float64",
	}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations = %q, want %q", found, want)
	}
}

func TestBuildVariantsMergesAcrossFilesWithNegations(t *testing.T) {
	// a.go offers alpha or beta, b.go requires alpha, c.go is excluded only
	// when both tags are on. The alpha+beta context must be generated.
	sources := []buildSource{
		{path: "internal/a/a.go", dir: "internal/a", expr: parseBuildExpr([]byte("//go:build alpha || beta\n\npackage a\n"))},
		{path: "internal/b/b.go", dir: "internal/b", expr: parseBuildExpr([]byte("//go:build alpha\n\npackage b\n"))},
		{path: "internal/c/c.go", dir: "internal/c", expr: parseBuildExpr([]byte("//go:build !alpha || !beta\n\npackage c\n"))},
	}
	files := fstest.MapFS{}
	for _, s := range sources {
		var expr string
		switch s.dir {
		case "internal/a":
			expr = "//go:build alpha || beta\n\npackage a\n"
		case "internal/b":
			expr = "//go:build alpha\n\npackage b\n"
		default:
			expr = "//go:build !alpha || !beta\n\npackage c\n"
		}
		files[s.path] = &fstest.MapFile{Data: []byte(expr)}
	}
	ctxt := build.Default
	ctxt.OpenFile = func(name string) (io.ReadCloser, error) {
		return files.Open(filepath.ToSlash(name))
	}
	variants, err := buildVariants(ctxt, sources)
	if err != nil {
		t.Fatal(err)
	}
	for _, variant := range variants {
		if slices.Contains(variant.BuildTags, "alpha") && slices.Contains(variant.BuildTags, "beta") {
			return
		}
	}
	t.Fatalf("variants = %v, want one with alpha and beta", variants)
}

func TestBuildVariantsIndependentFilesDoNotExplode(t *testing.T) {
	var sources []buildSource
	files := fstest.MapFS{}
	for i := 1; i <= 10; i++ {
		tag := fmt.Sprintf("t%d", i)
		dir := fmt.Sprintf("internal/p%d", i)
		path := dir + "/p.go"
		src := "//go:build " + tag + "\n\npackage p\n"
		sources = append(sources, buildSource{path: path, dir: dir, expr: parseBuildExpr([]byte(src))})
		files[path] = &fstest.MapFile{Data: []byte(src)}
	}
	ctxt := build.Default
	ctxt.OpenFile = func(name string) (io.ReadCloser, error) {
		return files.Open(filepath.ToSlash(name))
	}
	variants, err := buildVariants(ctxt, sources)
	if err != nil {
		t.Fatal(err)
	}
	if len(variants) > 13 {
		t.Fatalf("variants = %d, want at most base, 10 singles and the all-on context", len(variants))
	}
}

func TestFloatGuardCgoIgnoresGoComments(t *testing.T) {
	if os.Getenv("CGO_ENABLED") == "0" {
		t.Skip("cgo disabled")
	}
	// The Go comment mentions a former double signature, but the preamble
	// function returns int, so nothing here is floating-point.
	fsys := fstest.MapFS{
		"internal/probe/probe.go": {Data: []byte("package probe\n")},
		"internal/probe/cgo.go":   {Data: []byte("package probe\n\n/* #include <stdlib.h>\nstatic int rate(void) { return 1; } */\nimport \"C\"\n\n// Formerly: double rate(void)\nvar Rate = C.rate()\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatalf("cgo file: %v", err)
	}
	if len(found) != 0 {
		t.Fatalf("float violations = %q, want none", found)
	}
}

func TestBuildVariantsMergesNegativesFirstOrder(t *testing.T) {
	// Negative solutions come first in file order; the reverse greedy union
	// must still reach alpha+beta.
	exprs := []string{
		"//go:build !alpha\n\npackage probe\n",
		"//go:build !beta\n\npackage probe\n",
		"//go:build alpha\n\npackage probe\n",
		"//go:build beta\n\npackage probe\n",
	}
	var sources []buildSource
	files := fstest.MapFS{}
	for i, expr := range exprs {
		path := fmt.Sprintf("internal/probe/f%d.go", i)
		sources = append(sources, buildSource{path: path, dir: "internal/probe", expr: parseBuildExpr([]byte(expr))})
		files[path] = &fstest.MapFile{Data: []byte(expr)}
	}
	ctxt := build.Default
	ctxt.OpenFile = func(name string) (io.ReadCloser, error) {
		return files.Open(filepath.ToSlash(name))
	}
	variants, err := buildVariants(ctxt, sources)
	if err != nil {
		t.Fatal(err)
	}
	for _, variant := range variants {
		if slices.Contains(variant.BuildTags, "alpha") && slices.Contains(variant.BuildTags, "beta") {
			return
		}
	}
	t.Fatalf("variants = %v, want one with alpha and beta", variants)
}

func TestBuildVariantsPairOrsDoNotExplode(t *testing.T) {
	var constraint strings.Builder
	for i := 1; i <= 10; i++ {
		if i > 1 {
			constraint.WriteString(" && ")
		}
		fmt.Fprintf(&constraint, "(t%d || u%d)", i, i)
	}
	src := "//go:build " + constraint.String() + "\n\npackage probe\n"
	source := buildSource{path: "internal/probe/probe.go", dir: "internal/probe", expr: parseBuildExpr([]byte(src))}
	fsys := fstest.MapFS{source.path: {Data: []byte(src)}}
	ctxt := build.Default
	ctxt.OpenFile = func(name string) (io.ReadCloser, error) {
		return fsys.Open(filepath.ToSlash(name))
	}
	variants, err := buildVariants(ctxt, []buildSource{source})
	if err != nil {
		t.Fatal(err)
	}
	if len(variants) > 3 {
		t.Fatalf("variants = %d, want base plus the included selection", len(variants))
	}
}

func TestBuildVariantsSingleFileOrDoesNotExplode(t *testing.T) {
	source := buildSource{
		path: "internal/probe/probe.go",
		dir:  "internal/probe",
		expr: parseBuildExpr([]byte("//go:build t1 || t2 || t3 || t4 || t5 || t6 || t7 || t8 || t9 || t10\n\npackage probe\n")),
	}
	fsys := fstest.MapFS{source.path: {Data: []byte("//go:build t1 || t2 || t3 || t4 || t5 || t6 || t7 || t8 || t9 || t10\n\npackage probe\n")}}
	ctxt := build.Default
	ctxt.OpenFile = func(name string) (io.ReadCloser, error) {
		return fsys.Open(filepath.ToSlash(name))
	}
	variants, err := buildVariants(ctxt, []buildSource{source})
	if err != nil {
		t.Fatal(err)
	}
	if len(variants) > 12 {
		t.Fatalf("variants = %d, want at most base plus the 10 alternatives", len(variants))
	}
}

func TestRaceEnabledMatchesBuildInfo(t *testing.T) {
	want := false
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "-race" && setting.Value == "true" {
				want = true
			}
		}
	}
	if got := raceEnabled(); got != want {
		t.Fatalf("raceEnabled = %v, want %v", got, want)
	}
}

func TestFloatGuardSkipsCgoWhenDisabled(t *testing.T) {
	t.Setenv("CGO_ENABLED", "0")
	fsys := fstest.MapFS{
		"internal/probe/probe.go": {Data: []byte("package probe\n")},
		"internal/probe/cgo.go":   {Data: []byte("package probe\n\n/* #include <stdlib.h> */\nimport \"C\"\n\nvar cgoValue float64\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatalf("cgo file with CGO_ENABLED=0: %v", err)
	}
	if len(found) != 0 {
		t.Fatalf("float violations = %q, want none", found)
	}
}

func TestFloatGuardIgnoresIgnoreTagFile(t *testing.T) {
	fsys := fstest.MapFS{
		"internal/probe/probe.go": {Data: []byte("package probe\n")},
		"internal/probe/gen.go":   {Data: []byte("//go:build ignore\n\npackage probe\n\nvar generated float64\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatalf("ignore-tagged file: %v", err)
	}
	if len(found) != 0 {
		t.Fatalf("float violations = %q, want none", found)
	}
}

func TestFloatGuardChecksTripleTagCombination(t *testing.T) {
	fsys := fstest.MapFS{
		"internal/cross/cross.go":    {Data: []byte("package cross\n\nvar saldo = value()\n")},
		"internal/cross/default.go":  {Data: []byte("//go:build !(alpha && beta && gamma)\n\npackage cross\n\nfunc value() int64 { return 0 }\n")},
		"internal/cross/combined.go": {Data: []byte("//go:build alpha && beta && gamma\n\npackage cross\n\nfunc value() float64 { return 0 }\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"internal/cross/combined.go:5: float64",
		"internal/cross/cross.go:3: float64",
	}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations = %q, want %q", found, want)
	}
}

func TestFloatGuardIgnoresUnderscoreFiles(t *testing.T) {
	fsys := fstest.MapFS{
		"internal/probe/probe.go":    {Data: []byte("package probe\n")},
		"internal/probe/_scratch.go": {Data: []byte("this is not valid Go")},
		"_scratch.go":                {Data: []byte("this is not valid Go")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatalf("ignored file: %v", err)
	}
	if len(found) != 0 {
		t.Fatalf("float violations = %q, want none", found)
	}
}

func TestBuildVariantsIgnoreArchitectureTags(t *testing.T) {
	sources := []buildSource{{
		path: "internal/probe/probe.go",
		dir:  "internal/probe",
		expr: parseBuildExpr([]byte("//go:build arm.7 && !arm.6\n\npackage probe\n")),
	}}
	variants, err := buildVariants(build.Default, sources)
	if err != nil {
		t.Fatal(err)
	}
	if len(variants) != 1 {
		t.Fatalf("variants = %d, want only the base context", len(variants))
	}
}

func TestBuildVariantsUseModuleWideTags(t *testing.T) {
	source := buildSource{
		path: "pkg/rates/rates.go",
		dir:  "pkg/rates",
		expr: parseBuildExpr([]byte("//go:build alpha && beta\n\npackage rates\n")),
	}
	fsys := fstest.MapFS{source.path: {Data: []byte("//go:build alpha && beta\n\npackage rates\n")}}
	ctxt := build.Default
	ctxt.OpenFile = func(name string) (io.ReadCloser, error) {
		return fsys.Open(filepath.ToSlash(name))
	}
	variants, err := buildVariants(ctxt, []buildSource{source})
	if err != nil {
		t.Fatal(err)
	}
	for _, variant := range variants {
		if slices.Contains(variant.BuildTags, "alpha") && slices.Contains(variant.BuildTags, "beta") {
			return
		}
	}
	t.Fatalf("variants = %v, want one with alpha and beta", variants)
}

func TestGoflagsTags(t *testing.T) {
	t.Setenv("GOFLAGS", "-mod=mod -tags=alpha --tags=i")
	if got := goflagsTags(); !slices.Equal(got, []string{"i"}) {
		t.Fatalf("goflagsTags = %q, want [i]", got)
	}
	// Go honors quotes around a GOFLAGS element, so both tags are selected.
	t.Setenv("GOFLAGS", `"-tags=alpha beta"`)
	if got := goflagsTags(); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("goflagsTags = %q, want [alpha beta]", got)
	}
	// A value with spaces is a quoted list: commas are not separators.
	if got := parseTagsValue("alpha,beta gamma"); !slices.Equal(got, []string{"alpha,beta", "gamma"}) {
		t.Fatalf("parseTagsValue = %q, want [alpha,beta gamma]", got)
	}
	// A single-quoted value is one element for Go's quoted split.
	if got := parseTagsValue("'alpha beta'"); !slices.Equal(got, []string{"alpha beta"}) {
		t.Fatalf("parseTagsValue = %q, want [alpha beta] as one element", got)
	}
}

func TestBuildTagSolutionsBacktrack(t *testing.T) {
	expr := parseBuildExpr([]byte("//go:build (alpha || beta) && !alpha\n\npackage probe\n"))
	sols := solutions(expr, true, map[string]bool{}, func(string) bool { return false }, func(string) bool { return false })
	found := false
	for _, sol := range sols {
		if sol["beta"] && !sol["alpha"] {
			found = true
		}
	}
	if !found {
		t.Fatalf("solutions = %v, want beta without alpha", sols)
	}

	platformExpr := parseBuildExpr([]byte("//go:build windows || beta\n\npackage probe\n"))
	platformSols := solutions(
		platformExpr, true, map[string]bool{},
		func(tag string) bool { return tag == "windows" },
		func(tag string) bool { return false },
	)
	found = false
	for _, sol := range platformSols {
		if sol["beta"] {
			found = true
		}
	}
	if !found {
		t.Fatalf("solutions = %v, want beta when windows is inactive", platformSols)
	}

	// Only the ninth alternative survives the negations; a capped search that
	// stops after a few alternatives would miss it.
	lastExpr := parseBuildExpr([]byte("//go:build (a || b || c || d || e || f || g || h || i) && !a && !b && !c && !d && !e && !f && !g && !h\n\npackage probe\n"))
	lastSols := solutions(lastExpr, true, map[string]bool{}, func(string) bool { return false }, func(string) bool { return false })
	found = false
	for _, sol := range lastSols {
		if sol["i"] {
			only := true
			for _, tag := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
				if sol[tag] {
					only = false
				}
			}
			found = only
		}
	}
	if !found {
		t.Fatalf("solutions = %v, want the last alternative i alone", lastSols)
	}
}

func TestBuildVariantsMergeConsumerAndDependencyTags(t *testing.T) {
	consumer := buildSource{
		path: "internal/consumer/consumer.go",
		dir:  "internal/consumer",
		expr: parseBuildExpr([]byte("//go:build alpha\n\npackage consumer\n")),
	}
	provider := buildSource{
		path: "pkg/rates/rates.go",
		dir:  "pkg/rates",
		expr: parseBuildExpr([]byte("//go:build beta\n\npackage rates\n")),
	}
	fsys := fstest.MapFS{
		consumer.path: {Data: []byte("//go:build alpha\n\npackage consumer\n")},
		provider.path: {Data: []byte("//go:build beta\n\npackage rates\n")},
	}
	ctxt := build.Default
	ctxt.OpenFile = func(name string) (io.ReadCloser, error) {
		return fsys.Open(filepath.ToSlash(name))
	}
	variants, err := buildVariants(ctxt, []buildSource{consumer, provider})
	if err != nil {
		t.Fatal(err)
	}
	for _, variant := range variants {
		if slices.Contains(variant.BuildTags, "alpha") && slices.Contains(variant.BuildTags, "beta") {
			return
		}
	}
	t.Fatalf("variants = %v, want one with alpha and beta", variants)
}

func TestFloatGuardChecksBuildTagVariants(t *testing.T) {
	// Both files declare the same name under complementary custom tags. The
	// guard must type-check both variants instead of silently choosing one.
	fsys := fstest.MapFS{
		"internal/tagged/tagged.go":  {Data: []byte("package tagged\n")},
		"internal/tagged/custom.go":  {Data: []byte("//go:build custom\n\npackage tagged\n\nvar rate float64\n")},
		"internal/tagged/default.go": {Data: []byte("//go:build !custom\n\npackage tagged\n\nvar rate int64\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatalf("tag variants were mixed: %v", err)
	}
	want := []string{"internal/tagged/custom.go:5: float64"}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations = %q, want %q", found, want)
	}
}

func TestFloatGuardDetectsInterfaceMethods(t *testing.T) {
	fsys := fstest.MapFS{
		"internal/probe/probe.go": {
			Data: []byte("package probe\n\ntype rateSource interface {\n\tRate() float64\n}\n\nvar source rateSource\n"),
		},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"internal/probe/probe.go:3: float64",
		"internal/probe/probe.go:4: float64",
		"internal/probe/probe.go:7: float64",
	}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations = %q, want %q", found, want)
	}
}

// buildSource is one production Go file and its build expression. The source
// is kept so every build variant can parse it. cgo files are rewritten before
// type-checking because go/types cannot import "C".
type buildSource struct {
	path string
	dir  string
	src  []byte
	expr constraint.Expr
	cgo  bool
}

// floatViolations parses and type-checks every production package under root.
// go/types is required because Go infers float64 for expressions such as
// `var saldo = 0.1` or `math.Sqrt(2)`, which contain no float identifier.
// Build variants are derived from each file's constraint, so platform, custom
// tags and dependency-only tags are covered without exponential enumeration.
func floatViolations(fsys fs.FS, root string) ([]string, error) {
	ctxt := build.Default
	ctxt.OpenFile = func(name string) (io.ReadCloser, error) {
		return fsys.Open(filepath.ToSlash(name))
	}
	switch os.Getenv("CGO_ENABLED") {
	case "0":
		ctxt.CgoEnabled = false
	case "1":
		ctxt.CgoEnabled = true
	}
	ctxt.BuildTags = append(ctxt.BuildTags, effectiveTags()...)
	if raceEnabled() && !slices.Contains(ctxt.BuildTags, "race") {
		ctxt.BuildTags = append(ctxt.BuildTags, "race")
	}

	groups := map[string][]buildSource{}
	var allSources []buildSource
	err := fs.WalkDir(fsys, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != "." {
				name := entry.Name()
				if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "vendor" || name == "testdata" {
					return fs.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		base := pathpkg.Base(path)
		if strings.HasPrefix(base, "_") || strings.HasPrefix(base, ".") {
			return nil // go build ignores these files.
		}
		src, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		imports, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ImportsOnly)
		if err != nil {
			return err
		}
		importsC := false
		for _, imp := range imports.Imports {
			if imp.Path.Value == `"C"` {
				importsC = true
			}
		}
		dir := pathpkg.Dir(path)
		source := buildSource{path: path, dir: dir, src: src, expr: parseBuildExpr(src), cgo: importsC}
		allSources = append(allSources, source)
		if dir == root || strings.HasPrefix(dir, root+"/") {
			groups[dir] = append(groups[dir], source)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		return nil, fmt.Errorf("no production Go files under %s", root)
	}
	if len(allSources) == 0 {
		return nil, fmt.Errorf("no production Go files in the module")
	}

	fset := token.NewFileSet()
	variants, err := buildVariants(ctxt, allSources)
	if err != nil {
		return nil, err
	}
	importers := map[string]types.Importer{}
	importerFor := func(tags []string) (types.Importer, error) {
		key := strings.Join(tags, ",")
		if imp, ok := importers[key]; ok {
			return imp, nil
		}
		imp, err := moduleImporter(fset, tags)
		if err != nil {
			return nil, err
		}
		importers[key] = imp
		return imp, nil
	}
	checker := &floatTypeChecker{
		cache:  map[floatCacheKey][]string{},
		active: map[floatCacheKey]bool{},
	}

	var found []floatViolation
	seen := map[floatViolation]bool{}
	dirs := make([]string, 0, len(groups))
	for dir := range groups {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)
	for _, dir := range dirs {
		sources := groups[dir]
		slices.SortFunc(sources, func(a, b buildSource) int {
			return strings.Compare(a.path, b.path)
		})
		for _, variant := range variants {
			var files []*ast.File
			var matched []buildSource
			hasCgo := false
			for _, source := range sources {
				match, err := variant.MatchFile(dir, pathpkg.Base(source.path))
				if err != nil {
					return nil, err
				}
				if !match {
					continue
				}
				src := source.src
				if source.cgo {
					if !variant.CgoEnabled {
						continue // go build excludes cgo files when disabled.
					}
					hasCgo = true
					if stripped, err := stripCgo(source.src); err == nil {
						src = stripped
					}
				}
				matched = append(matched, source)
				file, err := parser.ParseFile(fset, source.path, src, parser.SkipObjectResolution)
				if err != nil {
					if hasCgo {
						for _, m := range matched {
							scanCgoFloats(seen, &found, fset, m)
						}
						files = nil
						break
					}
					return nil, err
				}
				files = append(files, file)
			}
			if len(files) == 0 {
				continue
			}
			info := &types.Info{
				Types: make(map[ast.Expr]types.TypeAndValue),
				Defs:  make(map[*ast.Ident]types.Object),
			}
			imp, err := importerFor(variant.BuildTags)
			if err != nil {
				return nil, err
			}
			conf := types.Config{Importer: imp}
			if _, err := conf.Check(module+"/"+dir, fset, files, info); err != nil {
				if !hasCgo {
					return nil, fmt.Errorf("type-check %s: %w", dir, err)
				}
				// The cgo rewriting could not handle this file; fall back to
				// scanning the original sources instead of failing the guard.
				for _, m := range matched {
					scanCgoFloats(seen, &found, fset, m)
				}
				continue
			}
			for expr, tv := range info.Types {
				for _, name := range checker.names(tv.Type) {
					addFloatViolation(seen, &found, fset, expr.Pos(), name)
				}
			}
			for _, obj := range info.Defs {
				if obj == nil {
					continue
				}
				for _, name := range checker.names(obj.Type()) {
					addFloatViolation(seen, &found, fset, obj.Pos(), name)
				}
			}
		}
	}
	slices.SortFunc(found, func(a, b floatViolation) int {
		if c := strings.Compare(a.file, b.file); c != 0 {
			return c
		}
		if a.line != b.line {
			return cmp.Compare(a.line, b.line)
		}
		return strings.Compare(a.name, b.name)
	})
	violations := make([]string, len(found))
	for i, v := range found {
		violations[i] = v.String()
	}
	return violations, nil
}

// buildVariants derives contexts from the satisfying assignments of every
// file in the module, plus greedy maximal unions anchored at each solution
// in forward and reverse file order. Only the first and last solutions of
// each file are kept: a file with ten || pairs contributes two assignments
// instead of 1024. Candidate contexts are deduplicated by their file
// selection across the module, so contexts that select the same files (and
// therefore type-check identically) collapse to one. Platform tags and the
// conventional "ignore" tag are fixed to the running toolchain instead of
// being forced, so impossible arm/GOOS combinations and //go:build ignore
// files never produce variants.
func buildVariants(ctxt build.Context, sources []buildSource) ([]build.Context, error) {
	known := knownPlatformTags()
	isPlatform := func(tag string) bool { return tag == "ignore" || isPlatformTag(tag, ctxt, known) }
	active := func(tag string) bool { return tag != "ignore" && activeTag(tag, ctxt) }

	base := ctxt
	base.BuildTags = slices.DeleteFunc(slices.Clone(ctxt.BuildTags), func(tag string) bool {
		return tag == "ignore"
	})

	var solutionList []map[string]bool
	seenSolutions := map[string]bool{}
	addSolution := func(assignment map[string]bool) {
		key := assignmentKey(assignment)
		if seenSolutions[key] {
			return
		}
		seenSolutions[key] = true
		solutionList = append(solutionList, assignment)
	}
	for _, source := range sources {
		if source.expr == nil {
			continue
		}
		sols := solutions(source.expr, true, map[string]bool{}, isPlatform, active)
		// Keep only the first and last solutions of each file: enumerating
		// every alternative of a (a||b)&&(c||d)&&... constraint is
		// exponential, and middle solutions are reached through the file
		// selections of other contexts.
		if len(sols) > 2 {
			sols = []map[string]bool{sols[0], sols[len(sols)-1]}
		}
		for _, assignment := range sols {
			candidate := contextFor(base, assignment, isPlatform)
			match, err := candidate.MatchFile(source.dir, pathpkg.Base(source.path))
			if err != nil {
				return nil, err
			}
			if match {
				addSolution(assignment)
			}
		}
	}

	var candidates []build.Context
	seenContexts := map[string]bool{}
	addContext := func(c build.Context) {
		key := contextKey(c)
		if seenContexts[key] {
			return
		}
		seenContexts[key] = true
		candidates = append(candidates, c)
	}
	addContext(base)
	add := func(assignment map[string]bool) {
		addContext(contextFor(base, assignment, isPlatform))
	}
	for _, solution := range solutionList {
		add(solution)
	}
	// Greedy maximal unions anchored at each solution, in forward and in
	// reverse order: anchoring in both directions reaches combinations
	// whose constituents appear on either side of conflicting solutions.
	for _, reverse := range []bool{false, true} {
		order := slices.Clone(solutionList)
		if reverse {
			slices.Reverse(order)
		}
		for _, solution := range solutionList {
			merged := cloneAssignment(solution)
			for _, other := range order {
				if next, ok := mergeAssignments(merged, other, isPlatform); ok {
					merged = next
				}
			}
			add(merged)
		}
	}

	// Deduplicate by file selection across the module: contexts selecting
	// the same files type-check identically and must not each launch a
	// `go list` of the whole module.
	variants := []build.Context{base}
	seenSignatures := map[string]bool{selectionSignature(base, sources): true}
	for _, candidate := range candidates[1:] {
		signature := selectionSignature(candidate, sources)
		if seenSignatures[signature] {
			continue
		}
		seenSignatures[signature] = true
		variants = append(variants, candidate)
	}
	return variants, nil
}

func selectionSignature(ctxt build.Context, sources []buildSource) string {
	var sb strings.Builder
	sb.Grow(len(sources))
	for _, source := range sources {
		match, err := ctxt.MatchFile(source.dir, pathpkg.Base(source.path))
		if err == nil && match {
			sb.WriteByte('1')
		} else {
			sb.WriteByte('0')
		}
	}
	return sb.String()
}

func assignmentKey(assignment map[string]bool) string {
	tags := make([]string, 0, len(assignment))
	for tag, value := range assignment {
		if value {
			tags = append(tags, tag+"=1")
		} else {
			tags = append(tags, tag+"=0")
		}
	}
	slices.Sort(tags)
	return strings.Join(tags, ",")
}

// solutions enumerates the tag assignments that make expr equal want, with
// backtracking: when a branch conflicts with a later constraint it yields no
// solutions and the caller tries the next branch. An unassigned tag is forced
// to the wanted value, so an Or over nine alternatives yields nine solutions
// rather than an exponential enumeration. Platform tags are evaluated from
// the running toolchain, never assigned, which prunes impossible variants
// such as windows||beta on Linux or arm.7&&!arm.6.
func solutions(expr constraint.Expr, want bool, assignment map[string]bool, isPlatform func(string) bool, active func(string) bool) []map[string]bool {
	switch e := expr.(type) {
	case *constraint.TagExpr:
		if isPlatform(e.Tag) {
			if active(e.Tag) == want {
				return []map[string]bool{cloneAssignment(assignment)}
			}
			return nil
		}
		if value, ok := assignment[e.Tag]; ok {
			if value == want {
				return []map[string]bool{cloneAssignment(assignment)}
			}
			return nil
		}
		next := cloneAssignment(assignment)
		next[e.Tag] = want
		return []map[string]bool{next}
	case *constraint.NotExpr:
		return solutions(e.X, !want, assignment, isPlatform, active)
	case *constraint.AndExpr:
		var out []map[string]bool
		if want {
			for _, left := range solutions(e.X, true, assignment, isPlatform, active) {
				out = append(out, solutions(e.Y, true, left, isPlatform, active)...)
			}
		} else {
			out = append(out, solutions(e.X, false, assignment, isPlatform, active)...)
			out = append(out, solutions(e.Y, false, assignment, isPlatform, active)...)
		}
		return out
	case *constraint.OrExpr:
		var out []map[string]bool
		if want {
			out = append(out, solutions(e.X, true, assignment, isPlatform, active)...)
			out = append(out, solutions(e.Y, true, assignment, isPlatform, active)...)
		} else {
			for _, left := range solutions(e.X, false, assignment, isPlatform, active) {
				out = append(out, solutions(e.Y, false, left, isPlatform, active)...)
			}
		}
		return out
	}
	return nil
}

func contextFor(base build.Context, assignment map[string]bool, isPlatform func(string) bool) build.Context {
	mentioned := map[string]bool{}
	for tag := range assignment {
		mentioned[tag] = true
	}
	tags := make([]string, 0, len(base.BuildTags)+len(assignment))
	for _, tag := range base.BuildTags {
		if !mentioned[tag] {
			tags = append(tags, tag)
		}
	}
	for tag, value := range assignment {
		if isPlatform(tag) || !value {
			continue
		}
		tags = append(tags, tag)
	}
	slices.Sort(tags)
	candidate := base
	candidate.BuildTags = tags
	return candidate
}

func mergeAssignments(a, b map[string]bool, isPlatform func(string) bool) (map[string]bool, bool) {
	merged := cloneAssignment(a)
	for tag, value := range b {
		if isPlatform(tag) {
			continue
		}
		if old, ok := merged[tag]; ok && old != value {
			return nil, false
		}
		merged[tag] = value
	}
	return merged, true
}

func cloneAssignment(src map[string]bool) map[string]bool {
	dst := make(map[string]bool, len(src)+1)
	for tag, value := range src {
		dst[tag] = value
	}
	return dst
}

var unixOS = map[string]bool{
	"aix": true, "android": true, "darwin": true, "dragonfly": true, "freebsd": true,
	"hurd": true, "illumos": true, "ios": true, "linux": true, "netbsd": true,
	"openbsd": true, "solaris": true,
}

// activeTag mirrors go/build's tag matching for toolchain-selected tags.
func activeTag(tag string, ctxt build.Context) bool {
	if ctxt.CgoEnabled && tag == "cgo" {
		return true
	}
	if tag == ctxt.GOOS || tag == ctxt.GOARCH || tag == ctxt.Compiler {
		return true
	}
	if ctxt.GOOS == "android" && tag == "linux" {
		return true
	}
	if ctxt.GOOS == "illumos" && tag == "solaris" {
		return true
	}
	if ctxt.GOOS == "ios" && tag == "darwin" {
		return true
	}
	if tag == "unix" {
		return unixOS[ctxt.GOOS]
	}
	return slices.Contains(ctxt.ToolTags, tag) ||
		slices.Contains(ctxt.ReleaseTags, tag) ||
		slices.Contains(ctxt.BuildTags, tag)
}

// stripCgo rewrites a cgo source so go/types can check it: the import "C" is
// removed, C.xxx calls and composite literals become 0, C.xxx types become
// int64 and other C.xxx values become 0. Replacements never add or remove
// lines, so reported positions match the original file. Types inferred from
// ordinary Go expressions (math.Sqrt(2)) and declarations referenced from
// other files keep their effective types.
func stripCgo(src []byte) ([]byte, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "cgo.go", src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	// Floating-point C functions and variables declared in the preamble
	// (static double rate(void) { ... }) keep their effective types,
	// including through typedef aliases (typedef double rate_t;). Only the
	// comment attached to import "C" counts as preamble: Go comments elsewhere
	// may mention former signatures and must not change types.
	cFloat := map[string]string{}
	preamble := cgoPreamble(file, fset, src)
	aliases := map[string]string{}
	resolve := func(word string) string {
		for i := 0; i < 8; i++ {
			switch word {
			case "double", "float64":
				return "float64"
			case "float", "float32":
				return "float32"
			}
			next, ok := aliases[word]
			if !ok {
				return ""
			}
			word = next
		}
		return ""
	}
	typedefRe := regexp.MustCompile(`\btypedef\s+(?:const\s+)?([A-Za-z_]\w*)\s+([A-Za-z_]\w*)\s*;`)
	for range 2 {
		for _, match := range typedefRe.FindAllStringSubmatch(preamble, -1) {
			if resolved := resolve(match[1]); resolved != "" {
				aliases[match[2]] = resolved
			}
		}
	}
	funcRe := regexp.MustCompile(`\b([A-Za-z_]\w*)\s+([A-Za-z_]\w*)\s*\(`)
	for _, match := range funcRe.FindAllStringSubmatch(preamble, -1) {
		if resolved := resolve(match[1]); resolved != "" {
			cFloat[match[2]] = resolved
		}
	}
	varRe := regexp.MustCompile(`\b([A-Za-z_]\w*)\s+([A-Za-z_]\w*)\s*(?:=|;)`)
	for _, match := range varRe.FindAllStringSubmatch(preamble, -1) {
		if resolved := resolve(match[1]); resolved != "" {
			cFloat[match[2]] = resolved
		}
	}
	type edit struct {
		start, end int
		repl       string
	}
	var edits []edit
	offset := func(pos token.Pos) int { return fset.Position(pos).Offset }
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.IMPORT {
			continue
		}
		for _, specNode := range gen.Specs {
			spec, ok := specNode.(*ast.ImportSpec)
			if !ok || spec.Path.Value != `"C"` {
				continue
			}
			if len(gen.Specs) == 1 {
				edits = append(edits, edit{offset(gen.Pos()), offset(gen.End()), ""})
			} else {
				edits = append(edits, edit{offset(spec.Pos()), offset(spec.End()), ""})
			}
		}
	}
	cSelector := func(expr ast.Expr) (*ast.SelectorExpr, bool) {
		sel, ok := expr.(*ast.SelectorExpr)
		if !ok {
			return nil, false
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || id.Name != "C" {
			return nil, false
		}
		return sel, true
	}
	var stack []ast.Node
	ast.Inspect(file, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		switch n := node.(type) {
		case *ast.CallExpr:
			if sel, ok := cSelector(n.Fun); ok {
				// A call used as a statement (including defer and go) must
				// become a valid statement first: float64(0) is not callable.
				// Otherwise C.double/C.float conversions and preamble
				// functions returning double/float keep their effective
				// types instead of being erased to int.
				repl := "0"
				switch statementKind(stack) {
				case stmtExpr:
					repl = "_ = 0"
				case stmtDeferGo:
					repl = "func() {}()"
				case stmtNone:
					switch {
					case sel.Sel.Name == "double":
						repl = "float64(0)"
					case sel.Sel.Name == "float":
						repl = "float32(0)"
					case cFloat[sel.Sel.Name] != "":
						repl = cFloat[sel.Sel.Name] + "(0)"
					}
				}
				edits = append(edits, edit{offset(n.Pos()), offset(n.End()), repl})
			}
		case *ast.CompositeLit:
			if _, ok := cSelector(n.Type); ok {
				edits = append(edits, edit{offset(n.Pos()), offset(n.End()), "0"})
			}
		case *ast.SelectorExpr:
			if sel, ok := cSelector(n); ok {
				repl := "0"
				if isTypeContext(stack) {
					repl = "int64"
					switch {
					case sel.Sel.Name == "double":
						repl = "float64"
					case sel.Sel.Name == "float":
						repl = "float32"
					case cFloat[sel.Sel.Name] != "":
						repl = cFloat[sel.Sel.Name]
					}
				} else if cFloat[sel.Sel.Name] != "" {
					repl = cFloat[sel.Sel.Name] + "(0)"
				}
				edits = append(edits, edit{offset(n.Pos()), offset(n.End()), repl})
			}
		}
		stack = append(stack, node)
		return true
	})

	slices.SortFunc(edits, func(a, b edit) int {
		if a.start != b.start {
			return cmp.Compare(a.start, b.start)
		}
		return cmp.Compare(b.end, a.end)
	})
	out := src
	last := -1
	kept := edits[:0]
	for _, e := range edits {
		if e.start < last {
			continue
		}
		kept = append(kept, e)
		last = e.end
	}
	for i := len(kept) - 1; i >= 0; i-- {
		e := kept[i]
		next := make([]byte, 0, len(out)-(e.end-e.start)+len(e.repl))
		next = append(next, out[:e.start]...)
		next = append(next, e.repl...)
		next = append(next, out[e.end:]...)
		out = next
	}
	return out, nil
}

type stmtKind int

const (
	stmtNone stmtKind = iota
	stmtExpr
	stmtDeferGo
)

// statementKind reports whether the innermost non-parenthesized ancestor is
// an expression statement, or the call of a defer/go statement, where a C
// call must be replaced by a valid statement instead of a bare value.
func statementKind(stack []ast.Node) stmtKind {
	for i := len(stack) - 1; i >= 0; i-- {
		switch stack[i].(type) {
		case *ast.ParenExpr:
			continue
		case *ast.ExprStmt:
			return stmtExpr
		case *ast.DeferStmt, *ast.GoStmt:
			return stmtDeferGo
		default:
			return stmtNone
		}
	}
	return stmtNone
}

// cgoPreamble returns the comment text attached to import "C" (the last
// comment group immediately before that declaration, with only whitespace
// between them). Other comments are not preamble.
func cgoPreamble(file *ast.File, fset *token.FileSet, src []byte) string {
	offset := func(pos token.Pos) int { return fset.Position(pos).Offset }
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.IMPORT {
			continue
		}
		importsC := false
		for _, specNode := range gen.Specs {
			if spec, ok := specNode.(*ast.ImportSpec); ok && spec.Path.Value == `"C"` {
				importsC = true
			}
		}
		if !importsC {
			continue
		}
		var best *ast.CommentGroup
		for _, group := range file.Comments {
			if group.End() > gen.Pos() {
				continue
			}
			gap := strings.TrimSpace(string(src[offset(group.End()):offset(gen.Pos())]))
			if gap == "" {
				best = group
			}
		}
		if best != nil {
			return best.Text()
		}
	}
	return ""
}

// isTypeContext reports whether the innermost non-parenthesized ancestor is a
// type position, where C.xxx should become a type rather than a value.
func isTypeContext(stack []ast.Node) bool {
	for i := len(stack) - 1; i >= 0; i-- {
		switch stack[i].(type) {
		case *ast.ParenExpr:
			continue
		case *ast.Field, *ast.ArrayType, *ast.StarExpr, *ast.MapType, *ast.ChanType,
			*ast.Ellipsis, *ast.TypeSpec, *ast.ValueSpec, *ast.TypeAssertExpr,
			*ast.IndexExpr, *ast.IndexListExpr:
			return true
		default:
			return false
		}
	}
	return false
}

// scanCgoFloats is the fallback for cgo files whose rewriting does not
// type-check: go/types cannot process cgo, but explicit float types and
// simple inferred literals are still visible in the AST.
func scanCgoFloats(seen map[floatViolation]bool, found *[]floatViolation, fset *token.FileSet, source buildSource) {
	file, err := parser.ParseFile(fset, source.path, source.src, parser.SkipObjectResolution)
	if err != nil {
		return
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.Ident:
			if node.Name == "float32" || node.Name == "float64" {
				addFloatViolation(seen, found, fset, node.Pos(), node.Name)
			}
		case *ast.ValueSpec:
			if node.Type == nil {
				for _, value := range node.Values {
					if floatLiteral(value) {
						addFloatViolation(seen, found, fset, value.Pos(), "float64")
					}
				}
			}
		case *ast.AssignStmt:
			if node.Tok == token.DEFINE {
				for _, value := range node.Rhs {
					if floatLiteral(value) {
						addFloatViolation(seen, found, fset, value.Pos(), "float64")
					}
				}
			}
		}
		return true
	})
}

func floatLiteral(expr ast.Expr) bool {
	lit, ok := expr.(*ast.BasicLit)
	return ok && lit.Kind == token.FLOAT
}

// raceEnabled reports whether this test binary was built with -race, as
// recorded in its build info. The go command adds the "race" build tag and
// instrumentation in that configuration, so the guard must analyze it too.
func raceEnabled() bool {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, setting := range info.Settings {
		if setting.Key == "-race" && setting.Value == "true" {
			return true
		}
	}
	return false
}

// effectiveTags returns the build tags of the surrounding go command. The
// go command records the effective tags in this binary's build info and
// omits the setting when the list is empty, so a present build info is
// authoritative (including `go test -tags=` clearing GOFLAGS); GOFLAGS is
// only a fallback when there is no build info.
func effectiveTags() []string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return goflagsTags()
	}
	for _, setting := range info.Settings {
		if setting.Key == "-tags" {
			// The toolchain serializes the effective tags joined by commas.
			return splitCommaTags(setting.Value)
		}
	}
	return nil
}

func splitCommaTags(s string) []string {
	var tags []string
	for _, tag := range strings.Split(s, ",") {
		if tag != "" && !strings.ContainsAny(tag, `"' `) {
			tags = append(tags, tag)
		}
	}
	return tags
}

// parseBuildExpr combines every //go:build or // +build line before package.
func parseBuildExpr(src []byte) constraint.Expr {
	var expr constraint.Expr
	for _, line := range strings.Split(string(src), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "package ") {
			break
		}
		parsed, err := constraint.Parse(line)
		if err != nil || parsed == nil {
			continue
		}
		if expr == nil {
			expr = parsed
		} else {
			expr = &constraint.AndExpr{X: expr, Y: parsed}
		}
	}
	return expr
}

// goflagsTags returns the tags selected by GOFLAGS, so file matching and
// export data use the same configuration as the surrounding go command. Go
// splits GOFLAGS honoring quoted elements and accepts -tags=x and --tags=x;
// the last occurrence wins.
func goflagsTags() []string {
	var tags []string
	for _, field := range splitGOFLAGS(os.Getenv("GOFLAGS")) {
		switch {
		case strings.HasPrefix(field, "-tags="):
			tags = parseTagsValue(strings.TrimPrefix(field, "-tags="))
		case strings.HasPrefix(field, "--tags="):
			tags = parseTagsValue(strings.TrimPrefix(field, "--tags="))
		}
	}
	return tags
}

// parseTagsValue mirrors the go command's tagsFlag.Set: a value containing a
// space or a single quote is a quoted list (commas are not separators);
// otherwise it is split on commas. Tokens still containing quote characters
// cannot be build tags and are dropped so they never reach `go list`.
func parseTagsValue(s string) []string {
	var tags []string
	add := func(tag string) {
		if tag != "" && !strings.ContainsAny(tag, `"'`) {
			tags = append(tags, tag)
		}
	}
	if strings.Contains(s, " ") || strings.Contains(s, "'") {
		for _, tag := range splitGOFLAGS(s) {
			add(tag)
		}
		return tags
	}
	for _, tag := range strings.Split(s, ",") {
		add(tag)
	}
	return tags
}

// tagsArg renders tags as one -tags argument value. Tags containing commas
// (possible from the quoted-list form) keep their identity by switching to
// the space-separated quoted form that tagsFlag also accepts.
func tagsArg(tags []string) string {
	for _, tag := range tags {
		if strings.Contains(tag, ",") {
			parts := make([]string, len(tags))
			for i, t := range tags {
				if strings.ContainsAny(t, ", ") {
					parts[i] = "'" + t + "'"
				} else {
					parts[i] = t
				}
			}
			return strings.Join(parts, " ")
		}
	}
	return strings.Join(tags, ",")
}

// splitGOFLAGS splits s like the go command's quoted.Split: whitespace
// separates elements, and an element may be wrapped in single or double
// quotes (without unescaping).
func splitGOFLAGS(s string) []string {
	var fields []string
	isSpace := func(c byte) bool {
		return c == ' ' || c == '\t' || c == '\n' || c == '\r'
	}
	for len(s) > 0 {
		for len(s) > 0 && isSpace(s[0]) {
			s = s[1:]
		}
		if len(s) == 0 {
			break
		}
		if s[0] == '"' || s[0] == '\'' {
			quote := s[0]
			s = s[1:]
			i := strings.IndexByte(s, quote)
			if i < 0 {
				return nil
			}
			fields = append(fields, s[:i])
			s = s[i+1:]
			continue
		}
		i := 0
		for i < len(s) && !isSpace(s[i]) {
			i++
		}
		fields = append(fields, s[:i])
		s = s[i:]
	}
	return fields
}

func isPlatformTag(tag string, ctxt build.Context, known map[string]bool) bool {
	if known[tag] || slices.Contains(ctxt.ToolTags, tag) || slices.Contains(ctxt.ReleaseTags, tag) {
		return true
	}
	for _, prefix := range []string{
		"goexperiment.", "386.", "amd64.v", "arm.", "arm64.v", "mips.", "mips64.",
		"ppc64.power", "riscv64.", "wasm.",
	} {
		if strings.HasPrefix(tag, prefix) {
			return true
		}
	}
	return false
}

func contextKey(ctxt build.Context) string {
	return ctxt.GOOS + "/" + ctxt.GOARCH + "/" + strings.Join(ctxt.BuildTags, ",")
}

var (
	platformTagsOnce sync.Once
	platformTags     map[string]bool
)

// knownPlatformTags is the set of toolchain-selected build tags. Adding one of
// them to BuildTags would defeat go/build's GOOS/GOARCH matching.
func knownPlatformTags() map[string]bool {
	platformTagsOnce.Do(func() {
		platformTags = map[string]bool{
			"cgo": true, "unix": true, "boringcrypto": true,
			"asan": true, "msan": true, "race": true,
		}
		for _, tag := range []string{
			"aix", "android", "darwin", "dragonfly", "freebsd", "illumos", "ios",
			"js", "linux", "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows",
			"386", "amd64", "arm", "arm64", "loong64", "mips", "mips64", "mips64le",
			"mipsle", "ppc64", "ppc64le", "riscv64", "s390x", "wasm",
		} {
			platformTags[tag] = true
		}
		out, err := exec.Command("go", "tool", "dist", "list").Output()
		if err != nil {
			return
		}
		for _, pair := range strings.Fields(string(out)) {
			if osName, arch, ok := strings.Cut(pair, "/"); ok {
				platformTags[osName] = true
				platformTags[arch] = true
			}
		}
	})
	return platformTags
}

// moduleImporter builds a gc importer from the export data produced by the go
// command for the given build tags. importer.Default cannot resolve module
// dependencies, so the export files are collected with `go list -export`.
func moduleImporter(fset *token.FileSet, tags []string) (types.Importer, error) {
	args := []string{"list", "-export", "-deps", "-json"}
	if raceEnabled() {
		args = append(args, "-race")
	}
	args = append(args, "-tags="+tagsArg(tags), "./...")
	out, err := exec.Command("go", args...).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, fmt.Errorf("go list -export: %w\n%s", err, exitErr.Stderr)
		}
		return nil, fmt.Errorf("go list -export: %w", err)
	}
	exports := map[string]string{}
	decoder := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listedPackage
		if err := decoder.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode go list output: %w", err)
		}
		if p.Export != "" {
			exports[p.ImportPath] = p.Export
		}
	}
	return importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		export, ok := exports[path]
		if !ok {
			return nil, fmt.Errorf("no export data for %q", path)
		}
		return os.Open(export)
	}), nil
}

// floatTypeChecker finds float32/float64 anywhere inside a type: basic types,
// named types (including imported ones such as sort.Float64Slice or
// sql.NullFloat64), tuples, slices, arrays, maps, pointers, channels, structs
// and function signatures. Imported structs and interfaces only expose their
// exported fields and methods, so unrelated implementation details of a
// dependency are not treated as our own float usage. The cache keeps repeated
// walks cheap, and active breaks recursive types.
type floatCacheKey struct {
	typ     types.Type
	foreign bool
}

type floatTypeChecker struct {
	cache  map[floatCacheKey][]string
	active map[floatCacheKey]bool
}

func (c *floatTypeChecker) names(t types.Type) []string {
	return c.namesMode(t, false)
}

func (c *floatTypeChecker) namesMode(t types.Type, foreign bool) []string {
	if t == nil {
		return nil
	}
	key := floatCacheKey{typ: t, foreign: foreign}
	if names, ok := c.cache[key]; ok {
		return names
	}
	if c.active[key] {
		return nil
	}
	c.active[key] = true
	names := c.compute(t, foreign)
	delete(c.active, key)
	c.cache[key] = names
	return names
}

func (c *floatTypeChecker) compute(t types.Type, foreign bool) []string {
	switch t := t.(type) {
	case *types.Basic:
		switch t.Kind() {
		case types.Float32:
			return []string{"float32"}
		case types.Float64, types.UntypedFloat:
			return []string{"float64"}
		}
	case *types.Alias:
		names := c.namesMode(types.Unalias(t), foreign)
		if args := t.TypeArgs(); args != nil {
			for i := 0; i < args.Len(); i++ {
				names = append(names, c.namesMode(args.At(i), foreign)...)
			}
		}
		return names
	case *types.Named:
		if obj := t.Obj(); obj != nil && obj.Pkg() != nil && !isLocalPackage(obj.Pkg().Path()) {
			foreign = true
		}
		names := c.namesMode(t.Underlying(), foreign)
		if args := t.TypeArgs(); args != nil {
			for i := 0; i < args.Len(); i++ {
				names = append(names, c.namesMode(args.At(i), foreign)...)
			}
		}
		return names
	case *types.Interface:
		iface := t.Complete()
		var names []string
		for i := 0; i < iface.NumMethods(); i++ {
			method := iface.Method(i)
			if foreign && !method.Exported() {
				continue
			}
			names = append(names, c.namesMode(method.Type(), foreign)...)
		}
		return names
	case *types.Tuple:
		var names []string
		for i := 0; i < t.Len(); i++ {
			names = append(names, c.namesMode(t.At(i).Type(), foreign)...)
		}
		return names
	case *types.Slice:
		return c.namesMode(t.Elem(), foreign)
	case *types.Array:
		return c.namesMode(t.Elem(), foreign)
	case *types.Pointer:
		return c.namesMode(t.Elem(), foreign)
	case *types.Chan:
		return c.namesMode(t.Elem(), foreign)
	case *types.Map:
		names := append([]string(nil), c.namesMode(t.Key(), foreign)...)
		return append(names, c.namesMode(t.Elem(), foreign)...)
	case *types.Struct:
		var names []string
		for i := 0; i < t.NumFields(); i++ {
			field := t.Field(i)
			if foreign && !field.Exported() {
				continue
			}
			names = append(names, c.namesMode(field.Type(), foreign)...)
		}
		return names
	case *types.Signature:
		names := append([]string(nil), c.namesMode(t.Params(), foreign)...)
		return append(names, c.namesMode(t.Results(), foreign)...)
	}
	return nil
}

func isLocalPackage(path string) bool {
	return path == module || strings.HasPrefix(path, module+"/")
}

type floatViolation struct {
	file string
	line int
	name string
}

func (v floatViolation) String() string {
	return fmt.Sprintf("%s:%d: %s", v.file, v.line, v.name)
}

func addFloatViolation(seen map[floatViolation]bool, found *[]floatViolation, fset *token.FileSet, pos token.Pos, name string) {
	if !pos.IsValid() {
		return
	}
	position := fset.Position(pos)
	violation := floatViolation{file: position.Filename, line: position.Line, name: name}
	if seen[violation] {
		return
	}
	seen[violation] = true
	*found = append(*found, violation)
}

func violations(packages map[string]listedPackage, rules []importRule) []string {
	var found []string
	for _, rule := range rules {
		p, ok := packages[rule.pkg]
		if !ok {
			continue // Package not written yet; the rule applies once it exists.
		}
		for _, dep := range p.Imports {
			if packages[dep].Standard || allowed(dep, rule.allowed) || slices.Contains(rule.allowedModule, dep) {
				continue
			}
			found = append(found, rule.pkg+" imports forbidden package "+dep)
		}
	}
	return found
}

func allowed(dep string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(dep, prefix) {
			return true
		}
	}
	return false
}
