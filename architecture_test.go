package rulefare_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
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
		"internal/probe/probe.go":        {Data: []byte("package probe\n")},
		"internal/probe/probe_darwin.go": {Data: []byte("package probe\n\nvar platform float64\n")},
		"internal/probe/probe_linux.go":  {Data: []byte("package probe\n\nvar platform float32\n")},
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
		want = []string{"internal/probe/probe_linux.go:3: float32"}
	}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations = %q, want %q", found, want)
	}
}

// floatViolations parses and type-checks every production package under root.
// go/types is required because Go infers float64 for expressions such as
// `var saldo = 0.1` or `math.Sqrt(2)`, which contain no float identifier.
func floatViolations(fsys fs.FS, root string) ([]string, error) {
	ctxt := build.Default
	ctxt.OpenFile = func(name string) (io.ReadCloser, error) {
		return fsys.Open(filepath.ToSlash(name))
	}

	groups := map[string][]string{}
	err := fs.WalkDir(fsys, root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		dir := pathpkg.Dir(path)
		match, err := ctxt.MatchFile(dir, pathpkg.Base(path))
		if err != nil {
			return err
		}
		if !match {
			return nil
		}
		groups[dir] = append(groups[dir], path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		return nil, fmt.Errorf("no production Go files under %s", root)
	}

	fset := token.NewFileSet()
	imp, err := moduleImporter(fset)
	if err != nil {
		return nil, err
	}
	checker := &floatTypeChecker{
		cache:  map[types.Type][]string{},
		active: map[types.Type]bool{},
	}

	var found []floatViolation
	seen := map[floatViolation]bool{}
	dirs := make([]string, 0, len(groups))
	for dir := range groups {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)
	for _, dir := range dirs {
		paths := groups[dir]
		slices.Sort(paths)
		files := make([]*ast.File, 0, len(paths))
		for _, path := range paths {
			src, err := fs.ReadFile(fsys, path)
			if err != nil {
				return nil, err
			}
			file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
			if err != nil {
				return nil, err
			}
			files = append(files, file)
		}
		info := &types.Info{
			Types: make(map[ast.Expr]types.TypeAndValue),
			Defs:  make(map[*ast.Ident]types.Object),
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

// moduleImporter builds a gc importer from the export data produced by the go
// command. importer.Default cannot resolve module dependencies, so the export
// files are collected with `go list -export`.
func moduleImporter(fset *token.FileSet) (types.Importer, error) {
	out, err := exec.Command("go", "list", "-export", "-deps", "-json", "./...").Output()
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
// and function signatures. The cache keeps repeated type walks cheap, and
// active breaks recursive types.
type floatTypeChecker struct {
	cache  map[types.Type][]string
	active map[types.Type]bool
}

func (c *floatTypeChecker) names(t types.Type) []string {
	if t == nil {
		return nil
	}
	if names, ok := c.cache[t]; ok {
		return names
	}
	if c.active[t] {
		return nil
	}
	c.active[t] = true
	names := c.compute(t)
	delete(c.active, t)
	c.cache[t] = names
	return names
}

func (c *floatTypeChecker) compute(t types.Type) []string {
	switch t := t.(type) {
	case *types.Basic:
		switch t.Kind() {
		case types.Float32:
			return []string{"float32"}
		case types.Float64, types.UntypedFloat:
			return []string{"float64"}
		}
	case *types.Alias:
		return c.names(types.Unalias(t))
	case *types.Named:
		return c.names(t.Underlying())
	case *types.Tuple:
		var names []string
		for i := 0; i < t.Len(); i++ {
			names = append(names, c.names(t.At(i).Type())...)
		}
		return names
	case *types.Slice:
		return c.names(t.Elem())
	case *types.Array:
		return c.names(t.Elem())
	case *types.Pointer:
		return c.names(t.Elem())
	case *types.Chan:
		return c.names(t.Elem())
	case *types.Map:
		names := append([]string(nil), c.names(t.Key())...)
		return append(names, c.names(t.Elem())...)
	case *types.Struct:
		var names []string
		for i := 0; i < t.NumFields(); i++ {
			names = append(names, c.names(t.Field(i).Type())...)
		}
		return names
	case *types.Signature:
		names := append([]string(nil), c.names(t.Params())...)
		return append(names, c.names(t.Results())...)
	}
	return nil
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
