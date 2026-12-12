package httpapi

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
)

type recordingMux struct {
	http.ServeMux
	operations map[string]bool
}

func (m *recordingMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	m.Handle(pattern, http.HandlerFunc(handler))
}

func (m *recordingMux) Handle(pattern string, handler http.Handler) {
	m.ServeMux.Handle(pattern, handler)
	// These patterns mount the authenticated router. Its handlers register
	// their own method and path, including the /v1 prefix.
	if pattern == "/v1" || pattern == "/v1/" {
		return
	}
	m.operations[strings.Join(strings.Fields(pattern), " ")] = true
}

func TestOpenAPIRouteParity(t *testing.T) {
	registered := make(map[string]bool)
	root := &recordingMux{operations: registered}
	v1 := &recordingMux{operations: registered}
	newRouter(root, v1, &fakeTenancyStore{}, nil)

	documented := openAPIOperations(t)
	for _, operation := range slices.Sorted(maps.Keys(registered)) {
		if !documented[operation] {
			t.Errorf("%s is registered but missing from api/openapi.json", operation)
		}
	}
	for _, operation := range slices.Sorted(maps.Keys(documented)) {
		if !registered[operation] {
			t.Errorf("%s is documented in api/openapi.json but not registered", operation)
		}
	}
}

func openAPIOperations(t *testing.T) map[string]bool {
	t.Helper()
	data, err := os.ReadFile("../../api/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatalf("decode api/openapi.json: %v", err)
	}

	// Only explicit operations count. GET also serves HEAD implicitly, and
	// OpenAPI path items can contain metadata such as parameters and servers.
	documented := make(map[string]bool)
	for path, raw := range spec.Paths {
		if strings.HasPrefix(path, "x-") {
			continue
		}
		var item map[string]json.RawMessage
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatalf("decode OpenAPI path %s: %v", path, err)
		}
		for field := range item {
			switch field {
			case "$ref":
				t.Errorf("cannot check %s: the parity test requires inline OpenAPI path items", path)
			case "get", "put", "post", "delete", "options", "head", "patch", "trace":
				documented[strings.ToUpper(field)+" "+path] = true
			}
		}
	}

	return documented
}
