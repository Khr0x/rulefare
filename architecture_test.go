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
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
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
			Data: []byte("//go:build t1 && t2 && t3 && t4 && t5 && t6 && t7 && t8\n\npackage many\n\nvar eight float64\n"),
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
	// genericprobe.RateMarker returns Marker[float64] inferred from the
	// imported function: the float appears only as a type argument (the
	// underlying struct is empty), so this fails if TypeArgs is not walked.
	fsys := fstest.MapFS{
		"internal/probe/probe.go": {Data: []byte("package probe\n\nimport \"github.com/Khr0x/rulefare/testfixtures/genericprobe\"\n\nvar m = genericprobe.RateMarker()\nvar n = genericprobe.IntMarker()\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"internal/probe/probe.go:5: float64"}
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
		"internal/probe/cgo.go":   {Data: []byte("package probe\n\n/* #include <stdlib.h>\n#include <math.h>\ntypedef double rate_t;\nstatic rate_t rate(void) { return 0.5; }\nstatic double direct(void) { return 0.5; }\nstatic int accept(double x) { return (int)x; }\nstatic int rf_sqrt(int x) { return x; }\nstatic int parse_int(const char *s) { return atoi(s); }\nstatic int amount = 1;\n#define isqrt rf_sqrt\n#define exp amount\n#define RATE 1e-3\n#define IDX 1\n#define LEN 3 */\nimport \"C\"\nimport \"unsafe\"\n\nvar Double = C.double(2)\nvar CRate = C.rate()\nvar Direct = C.direct()\nvar Sqrt = C.sqrt(2)\nvar Atof = C.atof(C.CString(\"1.5\"))\nvar Accept = C.accept(C.double(2))\nvar ISqrt = C.isqrt(2)\nvar Positive = C.parse_int(C.CString(\"1\")) > 0\nvar ExpVal = C.exp\nvar MacroRate = C.RATE\nvar Ptr unsafe.Pointer = C.malloc(8)\nvar TableArr = [C.LEN]int{}\nvar _ = TableArr[C.IDX]\n\nfunc Release() { C.free(nil); defer C.rate(); go C.free(nil) }\n\nfunc Parse() error {\n\t_, err := C.strtol(C.CString(\"1\"), nil, 10)\n\tif err != nil {\n\t\treturn err\n\t}\n\treturn nil\n}\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatalf("cgo file: %v", err)
	}
	want := []string{
		"internal/probe/cgo.go:20: float64",
		"internal/probe/cgo.go:21: float64",
		"internal/probe/cgo.go:22: float64",
		"internal/probe/cgo.go:23: float64",
		"internal/probe/cgo.go:24: float64",
		"internal/probe/cgo.go:25: float64",
		"internal/probe/cgo.go:29: float64",
		"internal/probe/cgo.go:34: float64",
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
	if len(variants) > 1200 {
		t.Fatalf("variants = %d, want a bounded number of contexts for 10 independent tags", len(variants))
	}
}

func TestFloatGuardCgoConstantsAndTypeArguments(t *testing.T) {
	if os.Getenv("CGO_ENABLED") == "0" {
		t.Skip("cgo disabled")
	}
	// Macro constants keep their values in dimensions and indices, and a
	// generic type argument is a type position, not an index.
	fsys := fstest.MapFS{
		"internal/probe/probe.go": {Data: []byte("package probe\n")},
		"internal/probe/cgo.go":   {Data: []byte("package probe\n\n/* #define LEN 2\n#define IDX 1 */\nimport \"C\"\n\ntype Marker[T any] struct{}\n\nvar _ Marker[C.int]\nvar sized [C.LEN]int = [2]int{}\nvar _ = sized[C.IDX]\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatalf("cgo constants: %v", err)
	}
	if len(found) != 0 {
		t.Fatalf("float violations = %q, want none", found)
	}
}

func TestBuildVariantsNineTagsSubset(t *testing.T) {
	var sources []buildSource
	files := fstest.MapFS{}
	for _, tag := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"} {
		path := "internal/probe/" + tag + ".go"
		src := "//go:build " + tag + "\n\npackage probe\n"
		sources = append(sources, buildSource{path: path, dir: "internal/probe", expr: parseBuildExpr([]byte(src))})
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
	for _, variant := range variants {
		if slices.Contains(variant.BuildTags, "a") && slices.Contains(variant.BuildTags, "c") &&
			slices.Contains(variant.BuildTags, "i") && len(variant.BuildTags) == 3 {
			return
		}
	}
	t.Fatalf("no a,c,i context among %d variants", len(variants))
}

func TestFloatGuardTautologyContradictionIsFast(t *testing.T) {
	var expr strings.Builder
	for i := 0; i < 12; i++ {
		if i > 0 {
			expr.WriteString(" && ")
		}
		tag := string(rune('a' + i))
		expr.WriteString("(" + tag + " || !" + tag + ") && (" + tag + " || !" + tag + ")")
	}
	src := "//go:build " + expr.String() + " && (z && !z)\n\npackage probe\n\nvar Rate float64\n"
	fsys := fstest.MapFS{
		"internal/probe/probe.go": {Data: []byte(src)},
		"internal/probe/ok.go":    {Data: []byte("package probe\n")},
	}
	walkStepCount = 0
	start := time.Now()
	found, err := floatViolations(fsys, "internal")
	t.Logf("elapsed %v steps=%d found=%v err=%v", time.Since(start), walkStepCount, found, err)
	if walkStepCount > 5000 {
		t.Fatalf("search visited %d states, want at most 5000", walkStepCount)
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Fatalf("found %v, want none (unsatisfiable)", found)
	}
}

func TestFloatGuardCgoHeaderMacroState(t *testing.T) {
	if os.Getenv("CGO_ENABLED") == "0" {
		t.Skip("cgo disabled")
	}
	fsys := fstest.MapFS{
		"internal/probe/rate.h":   {Data: []byte("#define USE_RATE 1\n")},
		"internal/probe/cgo.go":   {Data: []byte("package probe\n\n/* #include \"rate.h\"\n#if USE_RATE\nstatic double rate(void) { return 0.5; }\n#else\nstatic int rate(void) { return 0; }\n#endif\n#define N 2\n#define LEN (N + 1)\n#define VERSION \"v1.2\"\n#define RATE 0.5\n#undef RATE\n#define RATE 1\n#if 2 == 2 < 3\nstatic double eqfunc(void) { return 0.5; }\n#else\nstatic int eqfunc(void) { return 0; }\n#endif */\nimport \"C\"\nimport u \"unsafe\"\n\ntype Marker[T any] struct{}\nfunc Zero[T any]() T { var zero T; return zero }\nvar handlers = []func(){}\nvar _ = Marker[C.int]{}\nvar _ = Zero[C.int]()\nfunc Call() { handlers[C.IDX]() }\nvar sized [C.LEN]int = [3]int{}\nvar _ = sized[2]\nvar Version = C.VERSION\nvar Rate = C.rate()\nvar Eq = C.eqfunc()\nvar Ptr u.Pointer = C.malloc(8)\n")},
		"internal/probe/probe.go": {Data: []byte("package probe\n")},
	}
	// C.IDX and C.LEN need defines; add them via rate.h instead.
	fsys["internal/probe/rate.h"] = &fstest.MapFile{Data: []byte("#define USE_RATE 1\n#define IDX 0\n")}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	t.Logf("found=%v", found)
	// Only Rate is floating-point: Version is a string macro, Eq selects
	// the int branch (2 == 2 < 3 is false), Ptr is a valid unsafe.Pointer.
	want := []string{"internal/probe/cgo.go:32: float64"}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations = %q, want exactly %q", found, want)
	}
}

func TestFloatGuardCgoStructFields(t *testing.T) {
	if os.Getenv("CGO_ENABLED") == "0" {
		t.Skip("cgo disabled")
	}
	fsys := fstest.MapFS{
		"internal/probe/probe.go": {Data: []byte("package probe\n")},
		"internal/probe/cgo.go":   {Data: []byte("package probe\n\n/* struct rate { double amount; int x; };\nstruct price { double rates[2]; struct rate one; }; */\nimport \"C\"\n\nvar Rate = C.struct_rate{}\nvar Amount = Rate.amount\nvar Price = C.struct_price{}\nvar First = Price.rates[0]\nvar One = Price.one\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatalf("cgo struct: %v", err)
	}
	want := []string{
		"internal/probe/cgo.go:7: float64",
		"internal/probe/cgo.go:8: float64",
		"internal/probe/cgo.go:9: float64",
		"internal/probe/cgo.go:10: float64",
		"internal/probe/cgo.go:11: float64",
	}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations = %q, want %q", found, want)
	}
}

func TestFloatGuardCgoGroupedImportPreamble(t *testing.T) {
	if os.Getenv("CGO_ENABLED") == "0" {
		t.Skip("cgo disabled")
	}
	// The preamble for a grouped import C is the comment of the "C" spec.
	fsys := fstest.MapFS{
		"internal/probe/probe.go": {Data: []byte("package probe\n")},
		"internal/probe/cgo.go":   {Data: []byte("package probe\n\nimport (\n\t/* typedef double rate_t; */\n\t\"C\"\n)\n\nvar Rate = C.rate_t(2)\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatalf("cgo file: %v", err)
	}
	want := []string{"internal/probe/cgo.go:8: float64"}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations = %q, want %q", found, want)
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
		"internal/probe/cgo.go":   {Data: []byte("package probe\n\n/* #include <stdlib.h>\n// formerly double rate(void)\nstatic int rate(void) { return 1; } */\nimport \"C\"\n\n// Formerly: double rate(void)\nvar Rate = C.rate()\n")},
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

func TestBuildVariantsInterleavedNegationsReachAllPositives(t *testing.T) {
	// Positives and negatives interleaved: no greedy walk reaches the
	// all-positive context, but the positives union must.
	constraints := []string{"alpha", "!alpha", "beta", "!beta", "!gamma", "gamma", "!delta", "delta"}
	var sources []buildSource
	files := fstest.MapFS{}
	for i, c := range constraints {
		path := fmt.Sprintf("internal/probe/f%d.go", i)
		src := "//go:build " + c + "\n\npackage probe\n"
		sources = append(sources, buildSource{path: path, dir: "internal/probe", expr: parseBuildExpr([]byte(src))})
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
	for _, variant := range variants {
		if slices.Contains(variant.BuildTags, "alpha") && slices.Contains(variant.BuildTags, "beta") &&
			slices.Contains(variant.BuildTags, "gamma") && slices.Contains(variant.BuildTags, "delta") {
			return
		}
	}
	t.Fatalf("variants = %v, want one with alpha,beta,gamma,delta", variants)
}

func TestBuildVariantsMixedCombination(t *testing.T) {
	// Negations first, positives after: some context must enable exactly
	// alpha and beta (gamma and delta off).
	constraints := []string{"!alpha", "!beta", "!gamma", "!delta", "alpha", "beta", "gamma", "delta"}
	var sources []buildSource
	files := fstest.MapFS{}
	for i, c := range constraints {
		path := fmt.Sprintf("internal/probe/f%d.go", i)
		src := "//go:build " + c + "\n\npackage probe\n"
		sources = append(sources, buildSource{path: path, dir: "internal/probe", expr: parseBuildExpr([]byte(src))})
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
	for _, variant := range variants {
		if slices.Contains(variant.BuildTags, "alpha") && slices.Contains(variant.BuildTags, "beta") &&
			!slices.Contains(variant.BuildTags, "gamma") && !slices.Contains(variant.BuildTags, "delta") {
			return
		}
	}
	t.Fatalf("variants = %v, want one with only alpha and beta", variants)
}

func TestBuildVariantsMixedCombinationSixTags(t *testing.T) {
	// Six tags, negatives first: some context must enable exactly a, b and
	// c with d, e and f off.
	constraints := []string{"!a", "!b", "!c", "!d", "!e", "!f", "a", "b", "c", "d", "e", "f"}
	var sources []buildSource
	files := fstest.MapFS{}
	for i, c := range constraints {
		path := fmt.Sprintf("internal/probe/f%02d.go", i)
		src := "//go:build " + c + "\n\npackage probe\n"
		sources = append(sources, buildSource{path: path, dir: "internal/probe", expr: parseBuildExpr([]byte(src))})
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
	for _, variant := range variants {
		if slices.Contains(variant.BuildTags, "a") && slices.Contains(variant.BuildTags, "b") &&
			slices.Contains(variant.BuildTags, "c") && !slices.Contains(variant.BuildTags, "d") &&
			!slices.Contains(variant.BuildTags, "e") && !slices.Contains(variant.BuildTags, "f") {
			return
		}
	}
	t.Fatalf("variants = %v, want one with only a, b and c", variants)
}

func TestBuildVariantsMixedCombinationEightTags(t *testing.T) {
	constraints := []string{"!a", "!b", "!c", "!d", "!e", "!f", "!g", "!h", "a", "b", "c", "d", "e", "f", "g", "h"}
	var sources []buildSource
	files := fstest.MapFS{}
	for i, c := range constraints {
		path := fmt.Sprintf("internal/probe/f%02d.go", i)
		src := "//go:build " + c + "\n\npackage probe\n"
		sources = append(sources, buildSource{path: path, dir: "internal/probe", expr: parseBuildExpr([]byte(src))})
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
	for _, variant := range variants {
		if slices.Contains(variant.BuildTags, "a") && slices.Contains(variant.BuildTags, "b") &&
			slices.Contains(variant.BuildTags, "c") && slices.Contains(variant.BuildTags, "d") &&
			!slices.Contains(variant.BuildTags, "e") && !slices.Contains(variant.BuildTags, "f") &&
			!slices.Contains(variant.BuildTags, "g") && !slices.Contains(variant.BuildTags, "h") {
			return
		}
	}
	t.Fatalf("variants = %v, want one with only a, b, c and d", variants)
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
	if len(variants) > 45 {
		t.Fatalf("variants = %d, want a polynomial number of contexts for 10 pairs", len(variants))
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
	// Space-separated values are valid tag lists for Go.
	if got := parseTagsValue("alpha beta"); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("parseTagsValue = %q, want [alpha beta]", got)
	}
	if got := parseTagsValue("alpha,beta"); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("parseTagsValue = %q, want [alpha beta]", got)
	}
	// A single-quoted value is one element for Go's quoted split.
	if got := parseTagsValue("'alpha beta'"); !slices.Equal(got, []string{"alpha beta"}) {
		t.Fatalf("parseTagsValue = %q, want [alpha beta] as one element", got)
	}
}

func TestEffectiveTagsMatchesBuildInfo(t *testing.T) {
	// With build info present it is authoritative: an absent -tags setting
	// (empty effective list) must not resurrect GOFLAGS tags.
	t.Setenv("GOFLAGS", "-tags=alpha")
	info, ok := debug.ReadBuildInfo()
	if !ok {
		if got := effectiveTags(); !slices.Equal(got, []string{"alpha"}) {
			t.Fatalf("effectiveTags without build info = %q, want [alpha] from GOFLAGS", got)
		}
		return
	}
	var want []string
	for _, setting := range info.Settings {
		if setting.Key == "-tags" {
			want = splitCommaTags(setting.Value)
		}
	}
	if got := effectiveTags(); !slices.Equal(got, want) {
		t.Fatalf("effectiveTags = %q, want %q from build info", got, want)
	}
}

func TestBuildTagSolutionsBacktrack(t *testing.T) {
	collect := func(expr constraint.Expr, isPlatform, active func(string) bool) []map[string]bool {
		var out []map[string]bool
		walkSolutions(expr, true, map[string]bool{}, isPlatform, active, false,
			func(assignment map[string]bool) bool {
				out = append(out, assignment)
				return true
			})
		return out
	}
	never := func(string) bool { return false }
	expr := parseBuildExpr([]byte("//go:build (alpha || beta) && !alpha\n\npackage probe\n"))
	sols := collect(expr, never, never)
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
	platformSols := collect(
		platformExpr,
		func(tag string) bool { return tag == "windows" },
		never,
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
	lastSols := collect(lastExpr, never, never)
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
	failedGlobal := map[string]error{}
	importerFor := func(tags []string, dir string) (types.Importer, error) {
		tagKey := strings.Join(tags, ",")
		if imp, ok := importers[tagKey]; ok {
			return imp, nil
		}
		targetKey := tagKey + "|" + dir
		if imp, ok := importers[targetKey]; ok {
			return imp, nil
		}
		var globalErr error
		if err, failed := failedGlobal[tagKey]; failed {
			globalErr = err
		} else if imp, err := moduleImporter(fset, tags, "./..."); err == nil {
			importers[tagKey] = imp
			return imp, nil
		} else {
			globalErr = err
			failedGlobal[tagKey] = err
		}
		// The whole-module listing failed (perhaps an unrelated package does
		// not build under these synthetic tags): list only this package and
		// its dependencies so its types are still checked.
		imp, terr := moduleImporter(fset, tags, module+"/"+dir)
		if terr != nil {
			return nil, globalErr
		}
		importers[targetKey] = imp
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
		for vi, variant := range variants {
			var files []*ast.File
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
					if stripped, err := stripCgo(source.src, pathpkg.Dir(source.path), func(fromDir, name string) ([]byte, error) {
						if data, err := fs.ReadFile(fsys, pathpkg.Join(fromDir, name)); err == nil {
							return data, nil
						}
						return fs.ReadFile(fsys, name)
					}); err == nil {
						src = stripped
					}
				}
				file, err := parser.ParseFile(fset, source.path, src, parser.SkipObjectResolution)
				if err != nil {
					return nil, fmt.Errorf("parse %s: %w", source.path, err)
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
			imp, err := importerFor(variant.BuildTags, dir)
			if err != nil {
				if vi > 0 {
					continue // A synthetic tag combination that is not a valid build.
				}
				return nil, err
			}
			conf := types.Config{Importer: imp}
			if _, err := conf.Check(module+"/"+dir, fset, files, info); err != nil {
				if vi > 0 && !hasCgo {
					continue // Not a valid build under this synthetic combination.
				}
				// Never degrade silently: if a rewritten cgo file cannot be
				// type-checked, effective types would be lost, so fail loudly.
				return nil, fmt.Errorf("type-check %s (cgo rewritten: %v): %w", dir, hasCgo, err)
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
// file in the module. Per file only the first and last solutions are sought,
// with a depth-first walk that stops at the first match in each direction,
// so enumerating a file's alternatives never materializes exponentially
// many assignments. Contexts are the base, each kept solution, greedy
// maximal unions anchored at each solution in forward and reverse order,
// and the all-positive and all-negative unions. Platform tags and the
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
		// Seek only the first and last solutions, stopping each search at
		// its first match: enumerating every alternative of a
		// (a||b)&&(c||d)&&... constraint would materialize 2^N assignments.
		for _, reverse := range []bool{false, true} {
			walkSolutions(source.expr, true, map[string]bool{}, isPlatform, active, reverse,
				func(assignment map[string]bool) bool {
					candidate := contextFor(base, assignment, isPlatform)
					match, err := candidate.MatchFile(source.dir, pathpkg.Base(source.path))
					if err == nil && match {
						addSolution(assignment)
					}
					return false
				})
		}
	}

	variants := []build.Context{base}
	seenContexts := map[string]bool{contextKey(base): true}
	add := func(assignment map[string]bool) {
		candidate := contextFor(base, assignment, isPlatform)
		key := contextKey(candidate)
		if seenContexts[key] {
			return
		}
		seenContexts[key] = true
		variants = append(variants, candidate)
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
	// All-positive and all-negative unions reach combinations that greedy
	// order can miss when negations are interleaved with positives.
	positives := map[string]bool{}
	negatives := map[string]bool{}
	for _, solution := range solutionList {
		for tag, value := range solution {
			if value {
				positives[tag] = true
			} else {
				negatives[tag] = false
			}
		}
	}
	add(positives)
	add(negatives)
	// Greedy completions anchored at pairs of solutions reach mixed
	// combinations (some tags on, others off) that single anchors and
	// polarity unions miss. Merging is commutative, so pairs are processed
	// once (i<j); identical merged assignments share one completion.
	completed := map[string]bool{}
	complete := func(merged map[string]bool) {
		key := assignmentKey(merged)
		if completed[key] {
			return
		}
		completed[key] = true
		for _, other := range solutionList {
			if next, ok := mergeAssignments(merged, other, isPlatform); ok {
				merged = next
			}
		}
		add(merged)
	}
	for i := range solutionList {
		for j := i + 1; j < len(solutionList); j++ {
			if merged, ok := mergeAssignments(solutionList[i], solutionList[j], isPlatform); ok {
				complete(merged)
			}
		}
	}
	// Prefix unions of solutions (positives first) reach exact subsets such
	// as a,b,c on with the rest off, for any number of solutions and
	// independently of files added elsewhere.
	ordered := slices.Clone(solutionList)
	slices.SortFunc(ordered, func(a, b map[string]bool) int {
		ta, tb := 0, 0
		for _, v := range a {
			if v {
				ta++
			}
		}
		for _, v := range b {
			if v {
				tb++
			}
		}
		if ta != tb {
			return tb - ta
		}
		return strings.Compare(assignmentKey(a), assignmentKey(b))
	})
	prefix := map[string]bool{}
	for _, solution := range ordered {
		if next, ok := mergeAssignments(prefix, solution, isPlatform); ok {
			prefix = next
			add(prefix)
		}
	}
	// Consecutive unions (by assignment key) cover exact subsets such as
	// d,e,f that prefix accumulation from the start cannot produce.
	byKey := slices.Clone(solutionList)
	slices.SortFunc(byKey, func(a, b map[string]bool) int {
		return strings.Compare(assignmentKey(a), assignmentKey(b))
	})
	for i := range byKey {
		if i+1 < len(byKey) {
			if merged, ok := mergeAssignments(byKey[i], byKey[i+1], isPlatform); ok {
				add(merged)
			}
		}
		if i+2 < len(byKey) {
			if pair, ok := mergeAssignments(byKey[i], byKey[i+1], isPlatform); ok {
				if merged, ok := mergeAssignments(pair, byKey[i+2], isPlatform); ok {
					add(merged)
				}
			}
		}
	}
	// Windows and strided prefixes over positive solutions cover exact
	// subsets such as d,e,f alone and a,c,e,g, in key order.
	var posSols []map[string]bool
	for _, solution := range byKey {
		allTrue := len(solution) > 0
		for _, v := range solution {
			if !v {
				allTrue = false
			}
		}
		if allTrue {
			posSols = append(posSols, solution)
		}
	}
	for i := range posSols {
		if i+1 < len(posSols) {
			if merged, ok := mergeAssignments(posSols[i], posSols[i+1], isPlatform); ok {
				add(merged)
			}
		}
		if i+2 < len(posSols) {
			if pair, ok := mergeAssignments(posSols[i], posSols[i+1], isPlatform); ok {
				if merged, ok := mergeAssignments(pair, posSols[i+2], isPlatform); ok {
					add(merged)
				}
			}
		}
	}
	for stride := 2; stride <= 3; stride++ {
		for offset := 0; offset < stride; offset++ {
			acc := map[string]bool{}
			for i := offset; i < len(posSols); i += stride {
				if next, ok := mergeAssignments(acc, posSols[i], isPlatform); ok {
					acc = next
					add(acc)
				}
			}
		}
	}
	subsetStart := len(variants)
	// Subset families over the positive tags in key order: intervals, bit
	// patterns with complements, and modular residues. With at most eight
	// positive tags every subset is generated (the supported matrix for
	// small tag sets); larger sets keep the polynomial families above.
	var posTags []string
	posTagSet := map[string]bool{}
	for _, solution := range posSols {
		for tag := range solution {
			if !posTagSet[tag] {
				posTagSet[tag] = true
				posTags = append(posTags, tag)
			}
		}
	}
	slices.Sort(posTags)
	subset := func(tags []string) {
		assignment := make(map[string]bool, len(tags))
		for _, tag := range tags {
			assignment[tag] = true
		}
		add(assignment)
	}
	for bit := 0; bit < 8; bit++ {
		var set, complement []string
		for i, tag := range posTags {
			if i>>bit&1 == 1 {
				set = append(set, tag)
			} else {
				complement = append(complement, tag)
			}
		}
		subset(set)
		subset(complement)
	}
	for mod := 2; mod <= 5; mod++ {
		for residue := 0; residue < mod; residue++ {
			var set []string
			for i, tag := range posTags {
				if i%mod == residue {
					set = append(set, tag)
				}
			}
			subset(set)
		}
	}
	// The supported matrix is every subset of the positive tags, which is
	// only generated for up to ten tags; beyond that the guard reports
	// incomplete coverage instead of silently skipping combinations.
	if len(posTags) > 10 {
		return nil, fmt.Errorf("tag subset coverage incomplete: %d positive tags exceed the supported matrix of 10", len(posTags))
	}
	for mask := 0; mask < 1<<len(posTags); mask++ {
		var set []string
		for i, tag := range posTags {
			if mask>>i&1 == 1 {
				set = append(set, tag)
			}
		}
		subset(set)
	}
	// Deduplicate only the subset-family contexts by file selection across
	// the module (singletons, greedy completions and prefixes are kept in
	// full, so dependency types under those tags are never hidden).
	seenSelections := map[string]bool{}
	for _, candidate := range variants[:subsetStart] {
		seenSelections[selectionSignature(candidate, sources)] = true
	}
	deduped := variants[:subsetStart]
	for _, candidate := range variants[subsetStart:] {
		signature := selectionSignature(candidate, sources)
		if seenSelections[signature] {
			continue
		}
		seenSelections[signature] = true
		deduped = append(deduped, candidate)
	}
	return deduped, nil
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

// walkSolutions calls emit for each assignment making expr equal want,
// searching depth-first over the custom tags in order of appearance
// (preference reversed when reverse is true) and pruning with three-valued
// evaluation: as soon as the partial assignment decides the expression the
// wrong way, the branch is abandoned. Contradictions and forced choices are
// therefore detected without enumerating unrelated alternatives. It stops
// as soon as emit returns false. Platform tags are evaluated from the
// running toolchain, never assigned.
var walkStepCount int

func walkSolutions(expr constraint.Expr, want bool, assignment map[string]bool, isPlatform func(string) bool, active func(string) bool, reverse bool, emit func(map[string]bool) bool) bool {
	tags := orderedCustomTags(expr, isPlatform, active)
	wantValue := 0
	if want {
		wantValue = 1
	}
	values := []bool{true, false}
	if reverse {
		values = []bool{false, true}
	}
	// Precompute every subexpression with its distinct custom tags and size
	// once, for dynamic most-constrained-first tag selection.
	type subInfo struct {
		expr constraint.Expr
		tags []string
		size int
	}
	var subs []subInfo
	var buildSubs func(e constraint.Expr) int
	buildSubs = func(e constraint.Expr) int {
		size := 1
		switch e := e.(type) {
		case *constraint.NotExpr:
			size += buildSubs(e.X)
		case *constraint.AndExpr:
			size += buildSubs(e.X) + buildSubs(e.Y)
		case *constraint.OrExpr:
			size += buildSubs(e.X) + buildSubs(e.Y)
		}
		subs = append(subs, subInfo{expr: e, tags: distinctCustomTags(e, isPlatform), size: size})
		return size
	}
	buildSubs(expr)
	evalCache := map[string]int{}
	pickNextTag := func(current map[string]bool) string {
		evalSub := func(sub subInfo) int {
			var key strings.Builder
			fmt.Fprintf(&key, "%p:", sub.expr)
			for _, tag := range sub.tags {
				switch value, ok := current[tag]; {
				case !ok:
					key.WriteByte('-')
				case value:
					key.WriteByte('1')
				default:
					key.WriteByte('0')
				}
			}
			if value, ok := evalCache[key.String()]; ok {
				return value
			}
			value := evalPartial(sub.expr, current, isPlatform, active)
			evalCache[key.String()] = value
			return value
		}
		bestTag := ""
		bestTier, bestUnassigned, bestSize := 99, len(tags)+1, int(^uint(0)>>1)
		for _, sub := range subs {
			if sub.size == 1 {
				continue // Leaves always win on size; parents decide better.
			}
			if evalSub(sub) != -1 {
				continue
			}
			var unassigned []string
			for _, tag := range sub.tags {
				if _, ok := current[tag]; !ok {
					unassigned = append(unassigned, tag)
				}
			}
			if len(unassigned) == 0 {
				continue
			}
			tier := 1
			if len(unassigned) == 1 {
				tag := unassigned[0]
				withTrue := cloneAssignment(current)
				withTrue[tag] = true
				withFalse := cloneAssignment(current)
				withFalse[tag] = false
				vt, vf := evalPartial(sub.expr, withTrue, isPlatform, active),
					evalPartial(sub.expr, withFalse, isPlatform, active)
				switch {
				case vt == 0 && vf == 0:
					tier = 0 // Constant-false here: prune now.
				case vt == 1 && vf == 1:
					tier = 3 // Constant-true here: assign last.
				}
			}
			if tier < bestTier ||
				(tier == bestTier && len(unassigned) < bestUnassigned) ||
				(tier == bestTier && len(unassigned) == bestUnassigned && sub.size < bestSize) {
				bestTier, bestUnassigned, bestSize, bestTag = tier, len(unassigned), sub.size, unassigned[0]
			}
		}
		if bestTag != "" {
			return bestTag
		}
		for _, candidate := range tags {
			if _, ok := current[candidate]; !ok {
				return candidate
			}
		}
		return ""
	}
	var rec func(current map[string]bool) bool
	rec = func(current map[string]bool) bool {
		walkStepCount++
		switch evalPartial(expr, current, isPlatform, active) {
		case wantValue:
			return emit(cloneAssignment(current))
		case 1 - wantValue:
			return true
		}
		tag := pickNextTag(current)
		if tag == "" {
			return true
		}
		for _, value := range values {
			next := cloneAssignment(current)
			next[tag] = value
			if !rec(next) {
				return false
			}
		}
		return true
	}
	return rec(cloneAssignment(assignment))
}

// evalPartial evaluates expr under a partial assignment with three-valued
// logic: 1 true, 0 false, -1 undecided.
func evalPartial(expr constraint.Expr, assignment map[string]bool, isPlatform func(string) bool, active func(string) bool) int {
	switch e := expr.(type) {
	case *constraint.TagExpr:
		if isPlatform(e.Tag) {
			if active(e.Tag) {
				return 1
			}
			return 0
		}
		value, ok := assignment[e.Tag]
		if !ok {
			return -1
		}
		if value {
			return 1
		}
		return 0
	case *constraint.NotExpr:
		value := evalPartial(e.X, assignment, isPlatform, active)
		if value < 0 {
			return -1
		}
		return 1 - value
	case *constraint.AndExpr:
		x := evalPartial(e.X, assignment, isPlatform, active)
		y := evalPartial(e.Y, assignment, isPlatform, active)
		if x == 0 || y == 0 {
			return 0
		}
		if x == 1 && y == 1 {
			return 1
		}
		return -1
	case *constraint.OrExpr:
		x := evalPartial(e.X, assignment, isPlatform, active)
		y := evalPartial(e.Y, assignment, isPlatform, active)
		if x == 1 || y == 1 {
			return 1
		}
		if x == 0 && y == 0 {
			return 0
		}
		return -1
	}
	return -1
}

func distinctCustomTags(expr constraint.Expr, isPlatform func(string) bool) []string {
	var tags []string
	seen := map[string]bool{}
	var visit func(constraint.Expr)
	visit = func(e constraint.Expr) {
		switch e := e.(type) {
		case *constraint.TagExpr:
			if !isPlatform(e.Tag) && !seen[e.Tag] {
				seen[e.Tag] = true
				tags = append(tags, e.Tag)
			}
		case *constraint.NotExpr:
			visit(e.X)
		case *constraint.AndExpr:
			visit(e.X)
			visit(e.Y)
		case *constraint.OrExpr:
			visit(e.X)
			visit(e.Y)
		}
	}
	visit(expr)
	return tags
}

func orderedCustomTags(expr constraint.Expr, isPlatform func(string) bool, active func(string) bool) []string {
	type tagInfo struct {
		tag    string
		count  int
		appear int
		pos    bool
		neg    bool
	}
	infos := map[string]*tagInfo{}
	var order []string
	forcedFalse := map[string]bool{}
	forcedTrue := map[string]bool{}
	// Single bottom-up pass: registers tag info and returns the set of
	// custom tags in each subtree, so single-tag constant subexpressions
	// are detected without revisiting subtrees.
	// Single bottom-up pass: registers tag info, returns each subtree's
	// custom-tag set and its values under that single tag (when the set has
	// at most one tag), so constant subexpressions are detected in O(1) per
	// node without re-evaluating subtrees.
	and3 := func(x, y int) int {
		if x == 0 || y == 0 {
			return 0
		}
		if x == 1 && y == 1 {
			return 1
		}
		return -1
	}
	or3 := func(x, y int) int {
		if x == 1 || y == 1 {
			return 1
		}
		if x == 0 && y == 0 {
			return 0
		}
		return -1
	}
	var collect func(e constraint.Expr, negated bool) (map[string]bool, int, int)
	var step func(e constraint.Expr, negated bool) (map[string]bool, int, int)
	collect = func(e constraint.Expr, negated bool) (map[string]bool, int, int) {
		set, vt, vf := step(e, negated)
		if len(set) == 1 && vt >= 0 && vt == vf {
			for tag := range set {
				if vt == 0 {
					forcedFalse[tag] = true
				} else {
					forcedTrue[tag] = true
				}
			}
		}
		return set, vt, vf
	}
	step = func(e constraint.Expr, negated bool) (map[string]bool, int, int) {
		switch e := e.(type) {
		case *constraint.TagExpr:
			if isPlatform(e.Tag) {
				value := 0
				if active(e.Tag) {
					value = 1
				}
				return map[string]bool{}, value, value
			}
			info, ok := infos[e.Tag]
			if !ok {
				info = &tagInfo{tag: e.Tag, appear: len(order)}
				infos[e.Tag] = info
				order = append(order, e.Tag)
			}
			info.count++
			if negated {
				info.neg = true
			} else {
				info.pos = true
			}
			return map[string]bool{e.Tag: true}, 1, 0
		case *constraint.NotExpr:
			set, vt, vf := collect(e.X, !negated)
			if vt < 0 {
				return set, -1, -1
			}
			return set, 1 - vt, 1 - vf
		case *constraint.AndExpr:
			setX, xt, xf := collect(e.X, negated)
			setY, yt, yf := collect(e.Y, negated)
			for tag := range setY {
				setX[tag] = true
			}
			if len(setX) > 1 {
				return setX, -1, -1
			}
			return setX, and3(xt, yt), and3(xf, yf)
		case *constraint.OrExpr:
			setX, xt, xf := collect(e.X, negated)
			setY, yt, yf := collect(e.Y, negated)
			for tag := range setY {
				setX[tag] = true
			}
			if len(setX) > 1 {
				return setX, -1, -1
			}
			return setX, or3(xt, yt), or3(xf, yf)
		}
		return map[string]bool{}, -1, -1
	}
	collect(expr, false)
	// Contradiction tags first, then both-polarity tags, then the rest by
	// frequency and appearance; tautology-only tags go last because they
	// never constrain the result.
	tier := func(tag string) int {
		info := infos[tag]
		switch {
		case forcedFalse[tag]:
			return 0
		case info.pos && info.neg && !forcedTrue[tag]:
			return 1
		case forcedTrue[tag]:
			return 3
		default:
			return 2
		}
	}
	slices.SortFunc(order, func(a, b string) int {
		ia, ib := infos[a], infos[b]
		if tier(a) != tier(b) {
			return tier(a) - tier(b)
		}
		if ia.count != ib.count {
			return ib.count - ia.count
		}
		return ia.appear - ib.appear
	})
	return order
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
func stripCgo(src []byte, sourceDir string, readHeader func(fromDir, name string) ([]byte, error)) ([]byte, error) {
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
	constValues := map[string]string{}
	macroVars := map[string]int{}
	macroBodies := map[string]string{}
	definedMacros := map[string]bool{}
	seenHeaders := map[string]bool{}
	var expand func(text, dir string) string
	expand = func(text, dir string) string {
		return filterPreprocessor(text, macroVars, definedMacros, macroBodies, func(name string) (string, bool) {
			resolved := pathpkg.Join(dir, name)
			if seenHeaders[resolved] {
				return "", true
			}
			seenHeaders[resolved] = true
			data, err := readHeader(dir, name)
			if err != nil {
				return "", false
			}
			return expand(stripCComments(string(data)), pathpkg.Join(dir, pathpkg.Dir(name))), true
		})
	}
	preamble := expand(stripCComments(cgoPreamble(file, fset, src)), sourceDir)
	aliases := map[string]string{"double_t": "float64", "float_t": "float32"}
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
	// Declaration scans run on text with string/char literals blanked, so a
	// signature mentioned inside a literal cannot invent a declaration.
	declStringRe := regexp.MustCompile(`"([^"\\]|\\.)*"|'([^'\\]|\\.)*'`)
	scanText := declStringRe.ReplaceAllString(preamble, `""`)
	typedefRe := regexp.MustCompile(`\btypedef\s+(?:const\s+)?([A-Za-z_]\w*)\s+([A-Za-z_]\w*)\s*;`)
	for range 2 {
		for _, match := range typedefRe.FindAllStringSubmatch(scanText, -1) {
			if resolved := resolve(match[1]); resolved != "" {
				aliases[match[2]] = resolved
			}
		}
	}
	funcRe := regexp.MustCompile(`\b([A-Za-z_]\w*)\s+([A-Za-z_]\w*)\s*\(`)
	declared := map[string]bool{}
	for _, match := range funcRe.FindAllStringSubmatch(scanText, -1) {
		// Calls inside preamble bodies (return foo(...)) are not declarations.
		switch match[1] {
		case "return", "if", "while", "for", "switch", "sizeof", "case", "else", "do":
			continue
		}
		declared[match[2]] = true
		if resolved := resolve(match[1]); resolved != "" {
			cFloat[match[2]] = resolved
		}
	}
	varRe := regexp.MustCompile(`\b([A-Za-z_]\w*)\s+([A-Za-z_]\w*)\s*(?:=|;)`)
	for _, match := range varRe.FindAllStringSubmatch(scanText, -1) {
		declared[match[2]] = true
		if resolved := resolve(match[1]); resolved != "" {
			cFloat[match[2]] = resolved
		}
	}
	// Struct and union declarations from the preamble keep their fields,
	// including nested structs and array declarators: a Go composite
	// literal of the synthetic struct type reports the effective field
	// types instead of erasing the whole literal to 0.
	type cField struct{ name, goType string }
	type rawField struct {
		tokens  []string
		pointer bool
		dim     string
	}
	rawStructs := map[string][]rawField{}
	structRe := regexp.MustCompile(`(?s)\b(?:struct|union)\s+([A-Za-z_]\w*)\s*\{([^}]*)\}`)
	arrayDeclRe := regexp.MustCompile(`\[\s*([^\]]*)\]`)
	for _, match := range structRe.FindAllStringSubmatch(scanText, -1) {
		var raw []rawField
		for _, decl := range strings.Split(match[2], ";") {
			decl = strings.TrimSpace(decl)
			if decl == "" {
				continue
			}
			dim := ""
			if m := arrayDeclRe.FindStringSubmatch(decl); m != nil {
				dim = strings.TrimSpace(m[1])
			}
			tokens := strings.FieldsFunc(arrayDeclRe.ReplaceAllString(strings.ReplaceAll(decl, "*", " "), " "), func(r rune) bool {
				return r == ' ' || r == '\t' || r == ':'
			})
			if len(tokens) < 2 {
				continue
			}
			raw = append(raw, rawField{tokens: tokens, pointer: strings.Contains(decl, "*"), dim: dim})
		}
		if len(raw) > 0 {
			rawStructs[match[1]] = raw
		}
	}
	synthFieldsText := func(fields []cField) string {
		parts := make([]string, len(fields))
		for i, f := range fields {
			parts[i] = f.name + " " + f.goType
		}
		return "struct{" + strings.Join(parts, "; ") + "}"
	}
	var resolveStruct func(name string, seen map[string]bool) ([]cField, bool)
	resolveStruct = func(name string, seen map[string]bool) ([]cField, bool) {
		raw, ok := rawStructs[name]
		if !ok || seen[name] {
			return nil, false
		}
		seen[name] = true
		defer delete(seen, name)
		var fields []cField
		for _, rf := range raw {
			tokens := rf.tokens
			goType := "int64"
			nested := false
			if len(tokens) >= 3 && (tokens[0] == "struct" || tokens[0] == "union") {
				if inner, ok := resolveStruct(tokens[1], seen); ok {
					goType = synthFieldsText(inner)
					nested = true
				}
			}
			if !nested {
				for _, tok := range tokens[:len(tokens)-1] {
					if resolved := resolve(tok); resolved != "" {
						goType = resolved
						break
					}
					switch tok {
					case "double":
						goType = "float64"
					case "float":
						goType = "float32"
					case "char":
						goType = "byte"
					default:
						continue
					}
					break
				}
			}
			if rf.pointer {
				goType = "*" + goType
			}
			if rf.dim != "" {
				goType = "[" + rf.dim + "]" + goType
			}
			fields = append(fields, cField{name: tokens[len(tokens)-1], goType: goType})
		}
		return fields, true
	}
	cStructs := map[string][]cField{}
	for name := range rawStructs {
		if fields, ok := resolveStruct(name, map[string]bool{}); ok {
			cStructs[name] = fields
		}
	}
	structTypeText := func(selName string) string {
		for _, prefix := range []string{"struct_", "union_"} {
			if !strings.HasPrefix(selName, prefix) {
				continue
			}
			fields, ok := cStructs[strings.TrimPrefix(selName, prefix)]
			if !ok {
				return ""
			}
			parts := make([]string, len(fields))
			for i, f := range fields {
				parts[i] = f.name + " " + f.goType
			}
			return "struct{" + strings.Join(parts, "; ") + "}"
		}
		return ""
	}
	// Macro definitions are collected in textual order (last definition
	// wins, #undef removes), then classified to a fixpoint so integer
	// expressions see constants resolved through alias chains. A body
	// containing a floating literal anywhere outside a string is
	// floating-point; an integer expression keeps its evaluated value; a
	// single identifier is an alias.
	macroEventRe := regexp.MustCompile(`(?m)^[ \t]*#(define|undef)\s+([A-Za-z_]\w*)(?:\([^)]*\))?\s*(.*)$`)
	floatLitRe := regexp.MustCompile(`(?:\d+\.\d*|\.\d+)(?:[eE][+-]?\d+)?[fFlL]*|\d+[eE][+-]?\d+[fFlL]*`)
	identOnlyRe := regexp.MustCompile(`^\(?\s*([A-Za-z_]\w*)\s*\)?$`)
	stringLitRe := regexp.MustCompile(`"([^"\\]|\\.)*"|'([^'\\]|\\.)*'`)
	defs := map[string]string{}
	var defOrder []string
	for _, match := range macroEventRe.FindAllStringSubmatch(preamble, -1) {
		kind, name, body := match[1], match[2], strings.TrimSpace(match[3])
		if kind == "undef" {
			delete(defs, name)
			delete(cFloat, name)
			delete(constValues, name)
			delete(declared, name)
			continue
		}
		if _, seen := defs[name]; !seen {
			defOrder = append(defOrder, name)
		}
		defs[name] = body
	}
	intVars := func() map[string]int {
		vars := map[string]int{}
		for name, value := range constValues {
			if parsed, err := strconv.Atoi(value); err == nil {
				vars[name] = parsed
			}
		}
		return vars
	}
	unwrapParens := func(s string) string {
		for strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") {
			s = strings.TrimSpace(s[1 : len(s)-1])
		}
		return s
	}
	for range len(defOrder) + 1 {
		for _, name := range defOrder {
			body, ok := defs[name]
			if !ok {
				continue
			}
			unwrapped := unwrapParens(strings.TrimSpace(body))
			noStrings := stringLitRe.ReplaceAllString(unwrapped, "0")
			if floatLitRe.MatchString(noStrings) && !strings.HasPrefix(strings.ToLower(unwrapped), "0x") {
				cFloat[name] = "float64"
				delete(constValues, name)
				continue
			}
			if identOnlyRe.MatchString(unwrapped) {
				continue
			}
			if value, known := evalHashIf(noStrings, intVars()); known {
				declared[name] = true
				constValues[name] = strconv.Itoa(value)
				delete(cFloat, name)
			}
		}
		for _, name := range defOrder {
			body, ok := defs[name]
			if !ok {
				continue
			}
			match := identOnlyRe.FindStringSubmatch(unwrapParens(strings.TrimSpace(body)))
			if match == nil {
				continue
			}
			target := match[1]
			if cFloat[target] != "" {
				cFloat[name] = cFloat[target]
				delete(constValues, name)
			}
			if declared[target] && cFloat[target] == "" {
				declared[name] = true
			}
			if constValues[target] != "" && cFloat[target] == "" {
				constValues[name] = constValues[target]
			}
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
	needUnsafe := false
	unsafeName := "unsafe"
	unsafeFound := false
	for _, spec := range file.Imports {
		if spec.Path.Value == `"unsafe"` {
			unsafeFound = true
			if spec.Name != nil {
				unsafeName = spec.Name.Name
			}
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		switch n := node.(type) {
		case *ast.CallExpr:
			if sel, ok := cSelector(n.Fun); ok {
				// Replace only the function position with a dummy literal
				// whose result types match the effective C types: arguments
				// (and their own rewrites) stay intact, calls work as
				// statements, defer/go calls and in expressions, and calls
				// assigned to several variables return error second, as
				// cgo wrappers do. C.double/C.float conversions, preamble
				// functions returning double/float and well-known system
				// header functions keep floating-point result types, unless
				// the preamble declares the name with a non-floating type.
				retType := "int"
				switch {
				case sel.Sel.Name == "double":
					retType = "float64"
				case sel.Sel.Name == "float":
					retType = "float32"
				case cFloat[sel.Sel.Name] != "":
					retType = cFloat[sel.Sel.Name]
				case structTypeText(sel.Sel.Name) != "":
					retType = structTypeText(sel.Sel.Name)
				case resolve(sel.Sel.Name) != "":
					retType = resolve(sel.Sel.Name)
				case declared[sel.Sel.Name]:
					// Declared in the preamble with a non-floating type.
				case sel.Sel.Name == "CString":
					retType = "*byte"
				case sel.Sel.Name == "malloc" || sel.Sel.Name == "calloc" || sel.Sel.Name == "realloc":
					if unsafeName == "." {
						retType = "Pointer"
					} else {
						retType = unsafeName + ".Pointer"
					}
					needUnsafe = !unsafeFound
				case sel.Sel.Name == "GoString" || sel.Sel.Name == "GoStringN":
					retType = "string"
				case cLongFuncs[sel.Sel.Name]:
					retType = "int64"
				default:
					if libm := cLibmFloatType(sel.Sel.Name); libm != "" {
						retType = libm
					}
				}
				repl := dummyFuncText(retType, multiReturnCount(stack))
				edits = append(edits, edit{offset(n.Fun.Pos()), offset(n.Fun.End()), repl})
			}
		case *ast.CompositeLit:
			if sel, ok := cSelector(n.Type); ok {
				if text := structTypeText(sel.Sel.Name); text != "" {
					// Keep the elements (and their rewrites): only the
					// type position becomes the synthetic struct type.
					edits = append(edits, edit{offset(n.Type.Pos()), offset(n.Type.End()), text})
				} else {
					edits = append(edits, edit{offset(n.Pos()), offset(n.End()), "0"})
				}
			}
		case *ast.SelectorExpr:
			if sel, ok := cSelector(n); ok {
				repl := "0"
				if r := constContextRepl(stack, n, sel.Sel.Name, constValues); r != "" {
					repl = r
				} else if isTypeContext(stack, n) {
					repl = "int64"
					switch {
					case sel.Sel.Name == "double":
						repl = "float64"
					case sel.Sel.Name == "float":
						repl = "float32"
					case sel.Sel.Name == "char" || sel.Sel.Name == "uchar":
						repl = "byte"
					case cFloat[sel.Sel.Name] != "":
						repl = cFloat[sel.Sel.Name]
					case structTypeText(sel.Sel.Name) != "":
						repl = structTypeText(sel.Sel.Name)
					case resolve(sel.Sel.Name) != "":
						repl = resolve(sel.Sel.Name)
					}
				} else if cFloat[sel.Sel.Name] != "" {
					repl = cFloat[sel.Sel.Name] + "(0)"
				} else if constValues[sel.Sel.Name] != "" {
					repl = constValues[sel.Sel.Name]
				} else if declared[sel.Sel.Name] {
					repl = "0"
				} else if resolved := resolve(sel.Sel.Name); resolved != "" {
					repl = resolved + "(0)"
				} else if libm := cLibmFloatType(sel.Sel.Name); libm != "" {
					repl = libm + "(0)"
				}
				edits = append(edits, edit{offset(n.Pos()), offset(n.End()), repl})
			}
		}
		stack = append(stack, node)
		return true
	})

	if needUnsafe {
		at := offset(file.Name.End())
		edits = append(edits, edit{at, at, ";import \"unsafe\""})
	}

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
		repl := e.repl
		// Preserve line count so reported positions match the original file.
		if missing := strings.Count(string(out[e.start:e.end]), "\n") - strings.Count(repl, "\n"); missing > 0 {
			repl += strings.Repeat("\n", missing)
		}
		next := make([]byte, 0, len(out)-(e.end-e.start)+len(repl))
		next = append(next, out[:e.start]...)
		next = append(next, repl...)
		next = append(next, out[e.end:]...)
		out = next
	}
	return out, nil
}

// cgoPreamble returns the comment text attached to import "C": for a
// grouped import that is the comment of the "C" spec itself, otherwise the
// last comment group immediately before the declaration (with only
// whitespace between). Other comments are not preamble.
func cgoPreamble(file *ast.File, fset *token.FileSet, src []byte) string {
	offset := func(pos token.Pos) int { return fset.Position(pos).Offset }
	lastGroupBefore := func(pos token.Pos) string {
		var best *ast.CommentGroup
		for _, group := range file.Comments {
			if group.End() > pos {
				continue
			}
			gap := strings.TrimSpace(string(src[offset(group.End()):offset(pos)]))
			if gap == "" {
				best = group
			}
		}
		if best != nil {
			return best.Text()
		}
		return ""
	}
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
			if spec.Doc != nil {
				return spec.Doc.Text()
			}
			if text := lastGroupBefore(spec.Pos()); text != "" && len(gen.Specs) > 1 {
				return text
			}
		}
		if text := lastGroupBefore(gen.Pos()); text != "" {
			return text
		}
	}
	return ""
}

// cLongFuncs return C long or long long, typed int64 by cgo.
var cLongFuncs = map[string]bool{
	"strtol": true, "strtoll": true, "strtoul": true, "strtoull": true,
	"atol": true, "atoll": true, "ftell": true, "labs": true, "llabs": true,
}

// cLibmFloat are the functions returning double that system headers such as
// <math.h> and <stdlib.h> declare rather than a cgo preamble.
var cLibmFloat = map[string]bool{
	"sqrt": true, "cbrt": true, "sin": true, "cos": true, "tan": true,
	"asin": true, "acos": true, "atan": true, "atan2": true,
	"sinh": true, "cosh": true, "tanh": true, "asinh": true, "acosh": true, "atanh": true,
	"exp": true, "exp2": true, "log": true, "log2": true, "log10": true,
	"pow": true, "fabs": true, "floor": true, "ceil": true, "round": true,
	"trunc": true, "fmod": true, "remainder": true, "hypot": true,
	"nearbyint": true, "rint": true, "scalbn": true, "erf": true, "erfc": true,
	"tgamma": true, "lgamma": true, "atof": true, "strtod": true,
}

// cLibmFloatType returns the Go type of a libm call, handling the float
// variants (sqrtf, sinf, ...) that return float32.
func cLibmFloatType(name string) string {
	if cLibmFloat[name] {
		return "float64"
	}
	if strings.HasSuffix(name, "f") && cLibmFloat[strings.TrimSuffix(name, "f")] {
		return "float32"
	}
	return ""
}

// multiReturnCount returns how many values a call must produce when it is
// the single right-hand side of an assignment or declaration to several
// variables, as cgo allows for calls returning a result plus errno.
func multiReturnCount(stack []ast.Node) int {
	for i := len(stack) - 1; i >= 0; i-- {
		switch n := stack[i].(type) {
		case *ast.ParenExpr:
			continue
		case *ast.AssignStmt:
			if len(n.Rhs) == 1 && len(n.Lhs) > 1 {
				return len(n.Lhs)
			}
			return 1
		case *ast.ValueSpec:
			if len(n.Values) == 1 && len(n.Names) > 1 {
				return len(n.Names)
			}
			return 1
		default:
			return 1
		}
	}
	return 1
}

// dummyFuncText is a function literal replacing a C call's function
// position: it accepts any arguments and returns count values of the
// effective types (the C result first, error second when several values
// are assigned, as cgo's errno convention produces).
func dummyFuncText(retType string, count int) string {
	zero := "0"
	switch {
	case retType == "string":
		zero = `""`
	case strings.HasPrefix(retType, "struct{"):
		zero = retType + "{}"
	case strings.HasSuffix(retType, "Pointer") || strings.HasPrefix(retType, "*"):
		zero = "nil"
	}
	if count == 1 {
		return "func(...any) " + retType + " { return " + zero + " }"
	}
	types := []string{retType, "error"}
	values := []string{zero, "nil"}
	for i := 2; i < count; i++ {
		types = append(types, "int")
		values = append(values, "0")
	}
	return "func(...any) (" + strings.Join(types, ", ") + ") { return " + strings.Join(values, ", ") + " }"
}

// stripCComments removes // and /* */ comments from C source, respecting
// string and character literals. Former signatures mentioned in comments
// must not be read as declarations.
func stripCComments(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		switch {
		case s[i] == '"' || s[i] == '\'':
			quote := s[i]
			b.WriteByte(s[i])
			i++
			for i < len(s) {
				b.WriteByte(s[i])
				if s[i] == '\\' && i+1 < len(s) {
					i++
					b.WriteByte(s[i])
				} else if s[i] == quote {
					i++
					break
				}
				i++
			}
		case i+1 < len(s) && s[i] == '/' && s[i+1] == '*':
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				i = len(s)
			} else {
				i += 2 + end + 2
			}
			b.WriteByte(' ')
		case i+1 < len(s) && s[i] == '/' && s[i+1] == '/':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		default:
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}

// filterPreprocessor processes preprocessor directives in textual order:
// it drops lines in branches whose condition evaluates false (honouring
// nesting, #elif with its condition, and #else of a taken branch), records
// defined macros and their integer values in vars/defined (shared across
// includes, in inclusion order), and expands quoted #includes in place
// through includefn. Unknown #if conditions keep both branches.
func filterPreprocessor(text string, vars map[string]int, defined map[string]bool, bodies map[string]string, includefn func(name string) (string, bool)) string {
	if vars == nil {
		vars = map[string]int{}
	}
	if defined == nil {
		defined = map[string]bool{}
	}
	type frame struct {
		active bool
		taken  bool // a branch condition evaluated true
	}
	var stack []frame
	isActive := func() bool {
		for _, f := range stack {
			if !f.active {
				return false
			}
		}
		return true
	}
	parentActive := func() bool {
		for _, f := range stack[:len(stack)-1] {
			if !f.active {
				return false
			}
		}
		return true
	}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "#define "):
			if isActive() {
				rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "#define"))
				name, body, hasBody := strings.Cut(rest, " ")
				if i := strings.Index(name, "("); i >= 0 {
					name = name[:i]
				}
				defined[name] = true
				if hasBody {
					bodies[name] = strings.TrimSpace(body)
				}
				out = append(out, line)
			}
		case strings.HasPrefix(trimmed, "#undef "):
			if isActive() {
				name := strings.TrimSpace(strings.TrimPrefix(trimmed, "#undef"))
				delete(vars, name)
				delete(defined, name)
				delete(bodies, name)
				out = append(out, line)
			}
		case strings.HasPrefix(trimmed, "#ifdef "):
			name := strings.TrimSpace(strings.TrimPrefix(trimmed, "#ifdef"))
			cond := defined[name]
			stack = append(stack, frame{active: isActive() && cond, taken: cond})
		case strings.HasPrefix(trimmed, "#ifndef "):
			name := strings.TrimSpace(strings.TrimPrefix(trimmed, "#ifndef"))
			cond := !defined[name]
			stack = append(stack, frame{active: isActive() && cond, taken: cond})
		case strings.HasPrefix(trimmed, "#include"):
			if isActive() && includefn != nil {
				if match := includeQuotedRe.FindStringSubmatch(trimmed); match != nil {
					if content, ok := includefn(match[1]); ok {
						out = append(out, content)
					}
					continue
				}
			}
			if isActive() {
				out = append(out, line)
			}
		case strings.HasPrefix(trimmed, "#elif"):
			if len(stack) > 0 {
				top := &stack[len(stack)-1]
				if top.taken {
					top.active = false
				} else {
					cond := strings.TrimSpace(strings.TrimPrefix(trimmed, "#elif"))
					switch value, known := evalHashIf(cond, vars, bodies); {
					case known && value != 0:
						top.active = parentActive()
						top.taken = true
					case known:
						top.active = false
					default:
						top.active = parentActive()
					}
				}
			}
		case strings.HasPrefix(trimmed, "#if"):
			cond := strings.TrimSpace(strings.TrimPrefix(trimmed, "#if"))
			parent := isActive()
			switch value, known := evalHashIf(cond, vars, bodies); {
			case known && value == 0:
				stack = append(stack, frame{active: false})
			case known:
				stack = append(stack, frame{active: parent, taken: true})
			default:
				stack = append(stack, frame{active: parent})
			}
		case strings.HasPrefix(trimmed, "#else"):
			if len(stack) > 0 {
				top := &stack[len(stack)-1]
				top.active = parentActive() && !top.taken
			}
		case strings.HasPrefix(trimmed, "#endif"):
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		default:
			if isActive() {
				out = append(out, line)
			}
		}
	}
	return strings.Join(out, "\n")
}

var includeQuotedRe = regexp.MustCompile(`#include\s*"([^"]+)"`)

// evalHashIf evaluates a simple preprocessor condition: integer literals,
// identifiers resolved through vars (undefined macros are 0), parentheses
// and the logical, comparison and arithmetic operators. The second result
// is false when the expression uses anything else.
func evalHashIf(cond string, vars map[string]int, bodies ...map[string]string) (int, bool) {
	var bodyMap map[string]string
	if len(bodies) > 0 {
		bodyMap = bodies[0]
	}
	p := &hashIfParser{tokens: tokenizeHashIf(cond), ok: true, vars: vars, bodies: bodyMap}
	value := p.parseOr()
	if !p.ok || p.pos != len(p.tokens) {
		return 0, false
	}
	return value, true
}

type hashIfParser struct {
	tokens []string
	pos    int
	ok     bool
	vars   map[string]int
	bodies map[string]string
	depth  int
}

func (p *hashIfParser) peek() string {
	if p.pos >= len(p.tokens) {
		return ""
	}
	return p.tokens[p.pos]
}

func (p *hashIfParser) parseOr() int {
	value := p.parseAnd()
	for p.peek() == "||" {
		p.pos++
		right := p.parseAnd()
		if value != 0 || right != 0 {
			value = 1
		} else {
			value = 0
		}
	}
	return value
}

func (p *hashIfParser) parseAnd() int {
	value := p.parseEq()
	for p.peek() == "&&" {
		p.pos++
		right := p.parseEq()
		if value != 0 && right != 0 {
			value = 1
		} else {
			value = 0
		}
	}
	return value
}

func (p *hashIfParser) parseEq() int {
	value := p.parseCmp()
	for {
		op := p.peek()
		if op != "==" && op != "!=" {
			return value
		}
		p.pos++
		right := p.parseCmp()
		if (op == "==") == (value == right) {
			value = 1
		} else {
			value = 0
		}
	}
}

func (p *hashIfParser) parseCmp() int {
	value := p.parseAdd()
	for {
		op := p.peek()
		switch op {
		case "<", ">", "<=", ">=":
		default:
			return value
		}
		p.pos++
		right := p.parseAdd()
		matched := map[string]bool{
			"<": value < right, ">": value > right,
			"<=": value <= right, ">=": value >= right,
		}
		if matched[op] {
			value = 1
		} else {
			value = 0
		}
	}
}

func (p *hashIfParser) parseAdd() int {
	value := p.parseMul()
	for p.peek() == "+" || p.peek() == "-" {
		op := p.peek()
		p.pos++
		right := p.parseMul()
		if op == "+" {
			value += right
		} else {
			value -= right
		}
	}
	return value
}

func (p *hashIfParser) parseMul() int {
	value := p.parseUnary()
	for {
		op := p.peek()
		if op != "*" && op != "/" && op != "%" {
			return value
		}
		p.pos++
		right := p.parseUnary()
		switch op {
		case "*":
			value *= right
		case "/":
			if right == 0 {
				p.ok = false
				return 0
			}
			value /= right
		case "%":
			if right == 0 {
				p.ok = false
				return 0
			}
			value %= right
		}
	}
}

func (p *hashIfParser) parseUnary() int {
	switch p.peek() {
	case "!":
		p.pos++
		if p.parseUnary() == 0 {
			return 1
		}
		return 0
	case "(":
		p.pos++
		value := p.parseOr()
		if p.peek() != ")" {
			p.ok = false
			return 0
		}
		p.pos++
		return value
	case "-":
		p.pos++
		return -p.parseUnary()
	case "+":
		p.pos++
		return p.parseUnary()
	}
	return p.parsePrimary()
}

func (p *hashIfParser) parsePrimary() int {
	token := p.peek()
	if token == "" || token == "?" {
		p.ok = false
		return 0
	}
	// A macro identifier expands textually (as the preprocessor does): its
	// replacement tokens are spliced into the stream so surrounding
	// operators keep their precedence (`3*N` with N=`1+2` is `3*1+2`).
	if body, ok := p.bodies[token]; ok {
		if p.depth >= 64 {
			p.ok = false
			return 0
		}
		p.depth++
		expanded := tokenizeHashIf(body)
		p.tokens = append(p.tokens[:p.pos], append(expanded, p.tokens[p.pos+1:]...)...)
		return p.parsePrimary()
	}
	p.pos++
	if token[0] >= '0' && token[0] <= '9' {
		value, err := strconv.ParseInt(token, 0, 64)
		if err != nil {
			p.ok = false
			return 0
		}
		return int(value)
	}
	// An identifier without a macro body resolves through recorded values.
	return p.vars[token]
}

func tokenizeHashIf(s string) []string {
	var tokens []string
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t':
			i++
		case c >= '0' && c <= '9':
			j := i
			for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || s[j] == 'x' || s[j] == 'X' ||
				(s[j] >= 'a' && s[j] <= 'f') || (s[j] >= 'A' && s[j] <= 'F')) {
				j++
			}
			tokens = append(tokens, s[i:j])
			i = j
		case c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
			j := i
			for j < len(s) && (s[j] == '_' || (s[j] >= '0' && s[j] <= '9') ||
				(s[j] >= 'a' && s[j] <= 'z') || (s[j] >= 'A' && s[j] <= 'Z')) {
				j++
			}
			tokens = append(tokens, s[i:j])
			i = j
		case strings.ContainsRune("()!&|<>=+-*/%", rune(c)):
			if i+1 < len(s) && (s[i+1] == '&' || s[i+1] == '|' || s[i+1] == '=') {
				tokens = append(tokens, s[i:i+2])
				i += 2
			} else {
				tokens = append(tokens, s[i:i+1])
				i++
			}
		default:
			tokens = append(tokens, "?")
			i++
		}
	}
	return tokens
}

// constContextRepl returns the replacement for a selector in a constant
// context (array length, index), or "" outside one. Macro constants keep
// their declared value; otherwise lengths get 1 and indices 0 so the
// resulting code still type-checks. A generic instantiation argument
// (Marker[C.int]) is a type position, not an index.
func constContextRepl(stack []ast.Node, node ast.Node, name string, consts map[string]string) string {
	for i := len(stack) - 1; i >= 0; i-- {
		child := node
		if i+1 < len(stack) {
			child = stack[i+1]
		}
		switch p := stack[i].(type) {
		case *ast.ParenExpr:
			continue
		case *ast.ArrayType:
			if p.Len != nil && child == ast.Expr(p.Len) {
				if v := consts[name]; v != "" {
					return v
				}
				return "1"
			}
			return ""
		case *ast.IndexExpr:
			if child == ast.Expr(p.Index) {
				if v := consts[name]; v != "" {
					return v
				}
				if isTypeContext(stack[:i], p) {
					return ""
				}
				return "0"
			}
			return ""
		case *ast.SliceExpr:
			if (p.Low != nil && child == ast.Expr(p.Low)) ||
				(p.High != nil && child == ast.Expr(p.High)) {
				if v := consts[name]; v != "" {
					return v
				}
				return "0"
			}
			return ""
		default:
			return ""
		}
	}
	return ""
}

// isTypeContext reports whether the selector sits in a type position,
// checking identity against the parent fields so values in declarations
// (var x = C.foo) are not mistaken for types.
func isTypeContext(stack []ast.Node, node ast.Node) bool {
	for i := len(stack) - 1; i >= 0; i-- {
		child := node
		if i+1 < len(stack) {
			child = stack[i+1]
		}
		switch p := stack[i].(type) {
		case *ast.ParenExpr:
			continue
		case *ast.Field:
			return child == ast.Expr(p.Type)
		case *ast.ValueSpec:
			return p.Type != nil && child == p.Type
		case *ast.TypeSpec:
			return child == ast.Expr(p.Type)
		case *ast.ArrayType:
			return child == ast.Expr(p.Elt)
		case *ast.StarExpr:
			return child == ast.Expr(p.X)
		case *ast.MapType:
			return child == ast.Expr(p.Key) || child == ast.Expr(p.Value)
		case *ast.ChanType:
			return child == ast.Expr(p.Value)
		case *ast.Ellipsis:
			return child == ast.Expr(p.Elt)
		case *ast.TypeAssertExpr:
			return p.Type != nil && child == p.Type
		case *ast.CallExpr:
			return child == ast.Expr(p.Fun)
		case *ast.CompositeLit:
			return p.Type != nil && child == p.Type
		case *ast.IndexExpr:
			if child == ast.Expr(p.X) {
				return true
			}
			if child == ast.Expr(p.Index) {
				return isTypeContext(stack[:i], p)
			}
			return false
		case *ast.IndexListExpr:
			if child == ast.Expr(p.X) {
				return true
			}
			for _, idx := range p.Indices {
				if child == ast.Expr(idx) {
					return true
				}
			}
			return false
		default:
			return false
		}
	}
	return false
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
// command for one package pattern (the whole module, or a single package
// with its dependencies) under the given build tags.
func moduleImporter(fset *token.FileSet, tags []string, pattern string) (types.Importer, error) {
	args := []string{"list", "-export", "-deps", "-json"}
	if raceEnabled() {
		args = append(args, "-race")
	}
	args = append(args, "-tags="+tagsArg(tags), pattern)
	out, err := exec.Command("go", args...).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, fmt.Errorf("go list -export %s: %w\n%s", pattern, err, exitErr.Stderr)
		}
		return nil, fmt.Errorf("go list -export %s: %w", pattern, err)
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
