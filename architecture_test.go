package rulefare_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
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

// Check the production Go files that the toolchain selects for this build.
func TestNoFloatingPointInInternal(t *testing.T) {
	for _, finding := range floatViolations(t, "./internal/...") {
		t.Error(finding)
	}
}

func TestFloatGuardDetectsViolations(t *testing.T) {
	got := floatViolations(t, "./testdata/floatguard")
	want := []string{
		"testdata/floatguard/probe.go:10: float32",
		"testdata/floatguard/probe.go:11: float64",
		"testdata/floatguard/probe.go:12: float64",
		"testdata/floatguard/probe.go:13: float64",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("floating-point types = %v, want %v", got, want)
	}
}

func floatViolations(t *testing.T, pattern string) []string {
	t.Helper()
	config := &packages.Config{Mode: packages.LoadSyntax}
	// The nested go command inherits the environment, but not go test -race.
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "-race" && setting.Value == "true" {
				config.BuildFlags = []string{"-race"}
			}
		}
	}
	pkgs, err := packages.Load(config, pattern)
	if err != nil || len(pkgs) == 0 {
		t.Fatalf("load %s: %d packages, error %v", pattern, len(pkgs), err)
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, pkg := range pkgs {
		if len(pkg.Errors) != 0 || pkg.IllTyped {
			t.Fatalf("cannot check types in %s: %v", pkg.PkgPath, pkg.Errors)
		}
		record := func(pos token.Pos, typ types.Type) {
			if !pos.IsValid() {
				return
			}
			position := pkg.Fset.PositionFor(pos, false)
			if !slices.Contains(pkg.GoFiles, position.Filename) {
				// cgo maps generated expressions back to the original Go source.
				position = pkg.Fset.Position(pos)
				if !slices.Contains(pkg.GoFiles, position.Filename) {
					return
				}
			}
			for _, name := range floatingTypes(typ) {
				path, err := filepath.Rel(root, position.Filename)
				if err != nil {
					t.Fatal(err)
				}
				seen[fmt.Sprintf("%s:%d: %s", filepath.ToSlash(path), position.Line, name)] = true
			}
		}
		for expr, value := range pkg.TypesInfo.Types {
			record(expr.Pos(), value.Type)
		}
		for _, obj := range pkg.TypesInfo.Defs {
			if obj != nil {
				record(obj.Pos(), obj.Type())
			}
		}
	}
	var findings []string
	for finding := range seen {
		findings = append(findings, finding)
	}
	slices.Sort(findings)
	return findings
}

// Follow the effective type, including components and instantiated type arguments.
// For foreign types, only their public API is relevant to the consuming package.
func floatingTypes(root types.Type) []string {
	type visit struct {
		typ     types.Type
		foreign bool
	}
	seen := map[visit]bool{}
	var names []string
	var walk func(types.Type, bool)
	walk = func(typ types.Type, foreign bool) {
		key := visit{typ, foreign}
		if typ == nil || seen[key] {
			return
		}
		seen[key] = true
		switch t := typ.(type) {
		case *types.Basic:
			switch t.Kind() {
			case types.Float32:
				names = append(names, "float32")
			case types.Float64, types.UntypedFloat:
				names = append(names, "float64")
			}
		case *types.Alias:
			for i := 0; i < t.TypeArgs().Len(); i++ {
				walk(t.TypeArgs().At(i), foreign)
			}
			walk(types.Unalias(t), foreign)
		case *types.Named:
			if pkg := t.Obj().Pkg(); pkg != nil && pkg.Path() != module && !strings.HasPrefix(pkg.Path(), module+"/") {
				foreign = true
			}
			for i := 0; i < t.TypeArgs().Len(); i++ {
				walk(t.TypeArgs().At(i), foreign)
			}
			walk(t.Underlying(), foreign)
		case *types.Interface:
			for method := range t.Methods() {
				if !foreign || method.Exported() {
					walk(method.Type(), foreign)
				}
			}
		case *types.Struct:
			for field := range t.Fields() {
				if !foreign || field.Exported() {
					walk(field.Type(), foreign)
				}
			}
		case *types.Tuple:
			for v := range t.Variables() {
				walk(v.Type(), foreign)
			}
		case *types.Signature:
			walk(t.Params(), foreign)
			walk(t.Results(), foreign)
		case *types.Map:
			walk(t.Key(), foreign)
			walk(t.Elem(), foreign)
		case interface{ Elem() types.Type }:
			walk(t.Elem(), foreign)
		}
	}
	walk(root, false)
	return names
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
