package rulefare_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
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

// floatException names the only floating-point identifier allowed in one
// production file. The guard exists so monetary code cannot adopt binary
// floating point by accident; add entries only for non-monetary telemetry.
type floatException struct {
	file string
	name string
}

var floatExceptions = []floatException{
	{file: "internal/httpapi/middleware.go", name: "float64"}, // duration_ms telemetry
}

// TestNoFloatingPointInInternal walks the AST of production files under
// internal/ and fails on float32 or float64 outside floatExceptions. Test files
// are skipped because decoding JSON numbers into float64 is legitimate there.
func TestNoFloatingPointInInternal(t *testing.T) {
	found, err := floatViolations(os.DirFS("."), "internal", floatExceptions)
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
		"internal/httpapi/middleware.go": {
			Data: []byte("package httpapi\n\nvar duration = float64(1)\n"),
		},
	}

	found, err := floatViolations(fsys, "internal", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"internal/httpapi/middleware.go:3: float64",
		"internal/money/money.go:4: float64",
		"internal/money/money.go:5: float32",
	}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations = %q, want %q", found, want)
	}

	found, err = floatViolations(fsys, "internal", floatExceptions)
	if err != nil {
		t.Fatal(err)
	}
	want = []string{
		"internal/money/money.go:4: float64",
		"internal/money/money.go:5: float32",
	}
	if !slices.Equal(found, want) {
		t.Fatalf("float violations with exceptions = %q, want %q", found, want)
	}
}

func floatViolations(fsys fs.FS, root string, exceptions []floatException) ([]string, error) {
	var found []string
	err := fs.WalkDir(fsys, root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(node ast.Node) bool {
			ident, ok := node.(*ast.Ident)
			if !ok || (ident.Name != "float32" && ident.Name != "float64") {
				return true
			}
			for _, exception := range exceptions {
				if exception.file == path && exception.name == ident.Name {
					return true
				}
			}
			found = append(found, fmt.Sprintf("%s:%d: %s", path, fset.Position(ident.Pos()).Line, ident.Name))
			return true
		})
		return nil
	})
	slices.Sort(found)
	return found, err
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
