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

func TestFloatGuardSkipsCgoFiles(t *testing.T) {
	fsys := fstest.MapFS{
		"internal/probe/probe.go": {Data: []byte("package probe\n")},
		"internal/probe/cgo.go":   {Data: []byte("package probe\n\n/* #include <stdlib.h> */\nimport \"C\"\n\nvar cgoValue float64\n")},
	}
	found, err := floatViolations(fsys, "internal")
	if err != nil {
		t.Fatalf("cgo file: %v", err)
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
	t.Setenv("GOFLAGS", "-mod=mod -tags=alpha,beta")
	if got := goflagsTags(); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("goflagsTags = %q, want [alpha beta]", got)
	}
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
// is kept so every build variant can parse it. cgo files are skipped because
// go/types cannot import "C".
type buildSource struct {
	path string
	dir  string
	src  []byte
	expr constraint.Expr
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
	ctxt.BuildTags = append(ctxt.BuildTags, goflagsTags()...)

	groups := map[string][]buildSource{}
	var allSources []buildSource
	err := fs.WalkDir(fsys, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != "." {
				name := entry.Name()
				if strings.HasPrefix(name, ".") || name == "vendor" || name == "testdata" {
					return fs.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		imports, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range imports.Imports {
			if imp.Path.Value == `"C"` {
				return nil // cgo cannot be type-checked without preprocessing.
			}
		}
		dir := pathpkg.Dir(path)
		source := buildSource{path: path, dir: dir, src: src, expr: parseBuildExpr(src)}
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
			for _, source := range sources {
				match, err := variant.MatchFile(dir, pathpkg.Base(source.path))
				if err != nil {
					return nil, err
				}
				if !match {
					continue
				}
				file, err := parser.ParseFile(fset, source.path, source.src, parser.SkipObjectResolution)
				if err != nil {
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
				return nil, fmt.Errorf("type-check %s: %w", dir, err)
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

// buildVariants derives one context per file whose build expression needs
// custom tags. The SAT walk returns a single satisfying assignment, so a
// 12-way OR produces one variant rather than 4096. Tags come from every file
// in the module, so a dependency whose API changes with alpha+beta is seen by
// untagged consumers too.
func buildVariants(ctxt build.Context, sources []buildSource) ([]build.Context, error) {
	variants := []build.Context{ctxt}
	seen := map[string]bool{contextKey(ctxt): true}
	platform := knownPlatformTags()
	for _, source := range sources {
		if source.expr == nil {
			continue
		}
		assignment, ok := satisfy(source.expr, true, map[string]bool{})
		if !ok {
			continue
		}
		customSet := map[string]bool{}
		mentioned := make([]string, 0, len(assignment))
		for tag := range assignment {
			mentioned = append(mentioned, tag)
			if !isPlatformTag(tag, ctxt, platform) {
				customSet[tag] = true
			}
		}
		slices.Sort(mentioned)
		tags := make([]string, 0, len(ctxt.BuildTags)+len(customSet))
		for _, tag := range ctxt.BuildTags {
			if !customSet[tag] {
				tags = append(tags, tag)
			}
		}
		for _, tag := range mentioned {
			if customSet[tag] && assignment[tag] {
				tags = append(tags, tag)
			}
		}
		slices.Sort(tags)
		candidate := ctxt
		candidate.BuildTags = tags
		key := contextKey(candidate)
		if seen[key] {
			continue
		}
		match, err := candidate.MatchFile(source.dir, pathpkg.Base(source.path))
		if err != nil {
			return nil, err
		}
		if !match {
			continue
		}
		seen[key] = true
		variants = append(variants, candidate)
	}
	return variants, nil
}

// satisfy finds one assignment of build tags that makes expr equal want.
func satisfy(expr constraint.Expr, want bool, assignment map[string]bool) (map[string]bool, bool) {
	switch e := expr.(type) {
	case *constraint.TagExpr:
		if value, ok := assignment[e.Tag]; ok {
			return assignment, value == want
		}
		next := cloneAssignment(assignment)
		next[e.Tag] = want
		return next, true
	case *constraint.NotExpr:
		return satisfy(e.X, !want, assignment)
	case *constraint.AndExpr:
		if want {
			next, ok := satisfy(e.X, true, cloneAssignment(assignment))
			if !ok {
				return nil, false
			}
			return satisfy(e.Y, true, next)
		}
		if next, ok := satisfy(e.X, false, cloneAssignment(assignment)); ok {
			return next, true
		}
		return satisfy(e.Y, false, cloneAssignment(assignment))
	case *constraint.OrExpr:
		if !want {
			next, ok := satisfy(e.X, false, cloneAssignment(assignment))
			if !ok {
				return nil, false
			}
			return satisfy(e.Y, false, next)
		}
		if next, ok := satisfy(e.X, true, cloneAssignment(assignment)); ok {
			return next, true
		}
		return satisfy(e.Y, true, cloneAssignment(assignment))
	}
	return nil, false
}

func cloneAssignment(src map[string]bool) map[string]bool {
	dst := make(map[string]bool, len(src)+1)
	for tag, value := range src {
		dst[tag] = value
	}
	return dst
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
// export data use the same configuration as the surrounding go command.
func goflagsTags() []string {
	for _, field := range strings.Fields(os.Getenv("GOFLAGS")) {
		if strings.HasPrefix(field, "-tags=") {
			var tags []string
			for _, tag := range strings.Split(strings.TrimPrefix(field, "-tags="), ",") {
				if tag != "" {
					tags = append(tags, tag)
				}
			}
			return tags
		}
	}
	return nil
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
	args := []string{
		"list", "-export", "-deps", "-json",
		"-tags=" + strings.Join(tags, ","),
		"./...",
	}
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
		return c.namesMode(types.Unalias(t), foreign)
	case *types.Named:
		if obj := t.Obj(); obj != nil && obj.Pkg() != nil && !isLocalPackage(obj.Pkg().Path()) {
			foreign = true
		}
		return c.namesMode(t.Underlying(), foreign)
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
