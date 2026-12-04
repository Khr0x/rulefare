package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Khr0x/rulefare/internal/tenancy"
)

type fakeTenancyStore struct {
	authenticate       func(context.Context, string) (tenancy.OrgID, error)
	getOrganization    func(context.Context, tenancy.OrgID) (tenancy.Organization, error)
	updateOrganization func(context.Context, tenancy.OrgID, tenancy.OrganizationUpdate) (tenancy.Organization, error)
	listAPIKeys        func(context.Context, tenancy.OrgID) ([]tenancy.APIKey, error)
	createAPIKey       func(context.Context, tenancy.OrgID) (tenancy.APIKey, string, error)
	revokeAPIKey       func(context.Context, tenancy.OrgID, string) error
}

func (f *fakeTenancyStore) AuthenticateAPIKey(ctx context.Context, token string) (tenancy.OrgID, error) {
	return f.authenticate(ctx, token)
}

func (f *fakeTenancyStore) GetOrganization(ctx context.Context, orgID tenancy.OrgID) (tenancy.Organization, error) {
	if f.getOrganization == nil {
		panic("unexpected GetOrganization call")
	}
	return f.getOrganization(ctx, orgID)
}

func (f *fakeTenancyStore) UpdateOrganization(ctx context.Context, orgID tenancy.OrgID, update tenancy.OrganizationUpdate) (tenancy.Organization, error) {
	if f.updateOrganization == nil {
		panic("unexpected UpdateOrganization call")
	}
	return f.updateOrganization(ctx, orgID, update)
}

func (f *fakeTenancyStore) ListAPIKeys(ctx context.Context, orgID tenancy.OrgID) ([]tenancy.APIKey, error) {
	if f.listAPIKeys == nil {
		panic("unexpected ListAPIKeys call")
	}
	return f.listAPIKeys(ctx, orgID)
}

func (f *fakeTenancyStore) CreateAPIKey(ctx context.Context, orgID tenancy.OrgID) (tenancy.APIKey, string, error) {
	if f.createAPIKey == nil {
		panic("unexpected CreateAPIKey call")
	}
	return f.createAPIKey(ctx, orgID)
}

func (f *fakeTenancyStore) RevokeAPIKey(ctx context.Context, orgID tenancy.OrgID, keyID string) error {
	if f.revokeAPIKey == nil {
		panic("unexpected RevokeAPIKey call")
	}
	return f.revokeAPIKey(ctx, orgID, keyID)
}

func testTenancyHandler(t *testing.T, store TenancyStore) (http.Handler, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	return NewHandler(logger, store), &logs
}

// doTenancyRequest sends one authenticated request. It sets a JSON
// Content-Type only when a body is provided.
func doTenancyRequest(t *testing.T, handler http.Handler, token, method, path, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	var req *http.Request
	if reader == nil {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, reader)
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	var decoded map[string]any
	if rec.Body.Len() != 0 && strings.HasPrefix(rec.Header().Get("Content-Type"), "application/") {
		var value any
		if err := json.Unmarshal(rec.Body.Bytes(), &value); err != nil {
			t.Fatalf("response %q is not JSON: %v", rec.Body.String(), err)
		}
		decoded, _ = value.(map[string]any) // Arrays are decoded by the caller.
	}
	return rec, decoded
}

func TestTenancyRoutesRequireAPIKey(t *testing.T) {
	store := &fakeTenancyStore{
		authenticate: func(context.Context, string) (tenancy.OrgID, error) {
			return "", tenancy.ErrUnauthenticated
		},
	}
	handler, _ := testTenancyHandler(t, store)

	routes := []struct{ method, path string }{
		{http.MethodGet, "/v1"},
		{http.MethodGet, "/v1/"},
		{http.MethodGet, "/v1//organization"},
		{http.MethodGet, "//v1/organization"},
		{http.MethodGet, "/v1/../v1/organization"},
		{http.MethodGet, "/v1//%2e%2e"},
		{http.MethodGet, "/%76%31//%2e%2e"},
		{http.MethodGet, "/%76%31/organization"},
		{http.MethodGet, "/v1/organization"},
		{http.MethodConnect, "/v1/../organization"},
		{http.MethodConnect, "/%76%31/../organization"},
		{http.MethodPatch, "/v1/organization"},
		{http.MethodGet, "/v1/api-keys"},
		{http.MethodPost, "/v1/api-keys"},
		{http.MethodDelete, "/v1/api-keys/9d3c4b2a-1e5f-4a6b-8c7d-0e1f2a3b4c5d"},
	}
	for _, route := range routes {
		rec, body := doTenancyRequest(t, handler, "", route.method, route.path, "")
		if rec.Code != http.StatusUnauthorized || body["code"] != "UNAUTHORIZED" {
			t.Fatalf("%s %s = %d %v, want 401 UNAUTHORIZED", route.method, route.path, rec.Code, body)
		}
	}
}

func TestGetOrganizationUsesAuthenticatedOrg(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	const orgB = "org-b"
	createdAt := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	store := &fakeTenancyStore{
		authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
		getOrganization: func(_ context.Context, got tenancy.OrgID) (tenancy.Organization, error) {
			if got != orgA {
				t.Fatalf("GetOrganization org = %q, want the authenticated organization %q", got, orgA)
			}
			return tenancy.Organization{ID: orgA, Name: "Horizonte Demo", Currency: "MXN", CreatedAt: createdAt}, nil
		},
	}
	handler, logs := testTenancyHandler(t, store)

	rec, body := doTenancyRequest(t, handler, testToken, http.MethodGet, "/v1/organization?organization_id="+orgB, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %v, want 200", rec.Code, body)
	}
	if body["id"] != string(orgA) || body["name"] != "Horizonte Demo" || body["currency"] != "MXN" {
		t.Fatalf("body = %v", body)
	}
	if _, ok := body["organization_id"]; ok {
		t.Fatalf("response leaks an organization_id field: %v", body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	if !strings.Contains(logs.String(), "ignoring organization_id from request query") {
		t.Fatalf("query organization_id was not logged: %s", logs.String())
	}
	if strings.Contains(logs.String(), orgB) {
		t.Fatalf("logs leak the organization_id value: %s", logs.String())
	}
}

func TestGetOrganizationLogsMalformedOrganizationIDQuery(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	store := &fakeTenancyStore{
		authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
		getOrganization: func(context.Context, tenancy.OrgID) (tenancy.Organization, error) {
			return tenancy.Organization{ID: orgA, Name: "Horizonte Demo", Currency: "MXN"}, nil
		},
	}
	handler, logs := testTenancyHandler(t, store)

	req := httptest.NewRequest(http.MethodGet, "/v1/organization", nil)
	req.URL.RawQuery = "organization_id=%ZZ" // URL.Query would drop this pair.
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(logs.String(), "ignoring organization_id from request query") {
		t.Fatalf("malformed query organization_id was not logged: %s", logs.String())
	}
}

func TestUpdateOrganization(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	const orgB = "org-b"
	var gotUpdate tenancy.OrganizationUpdate
	store := &fakeTenancyStore{
		authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
		updateOrganization: func(_ context.Context, got tenancy.OrgID, update tenancy.OrganizationUpdate) (tenancy.Organization, error) {
			if got != orgA {
				t.Fatalf("UpdateOrganization org = %q, want %q", got, orgA)
			}
			gotUpdate = update
			return tenancy.Organization{ID: orgA, Name: "Horizonte Renombrada", Currency: "USD"}, nil
		},
	}
	handler, logs := testTenancyHandler(t, store)

	// organization_id in the body must be ignored in favor of the credential.
	rec, body := doTenancyRequest(t, handler, testToken, http.MethodPatch, "/v1/organization",
		`{"name":"Horizonte Renombrada","organization_id":"`+orgB+`"}`)
	if rec.Code != http.StatusOK || body["name"] != "Horizonte Renombrada" {
		t.Fatalf("PATCH = %d %v, want 200", rec.Code, body)
	}
	if gotUpdate.Name == nil || *gotUpdate.Name != "Horizonte Renombrada" || gotUpdate.Currency != nil {
		t.Fatalf("update = %+v", gotUpdate)
	}
	if !strings.Contains(logs.String(), "ignoring organization_id from request body") {
		t.Fatalf("body organization_id was not logged: %s", logs.String())
	}
	if strings.Contains(logs.String(), orgB) {
		t.Fatalf("logs leak the organization_id value: %s", logs.String())
	}
}

func TestUpdateOrganizationValidation(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	store := &fakeTenancyStore{
		authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
		updateOrganization: func(_ context.Context, _ tenancy.OrgID, _ tenancy.OrganizationUpdate) (tenancy.Organization, error) {
			t.Fatal("invalid request reached the store")
			return tenancy.Organization{}, nil
		},
	}
	handler, _ := testTenancyHandler(t, store)

	cases := []struct {
		name        string
		body        string
		contentType string
		wantStatus  int
		wantCode    string
	}{
		{name: "empty object", body: `{}`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "unknown field", body: `{"nombre":"Agencia"}`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "malformed JSON", body: `{"name":`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "malformed array", body: `{"organization_id":[1 2],"name":"Agencia"}`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "extra JSON document", body: `{"name":"A"} {"name":"B"}`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "null body", body: `null`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "null name with valid currency", body: `{"name":null,"currency":"USD"}`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "null currency with valid name", body: `{"name":"Agencia","currency":null}`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "null name only", body: `{"name":null}`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "null organization_id", body: `{"name":"Agencia","organization_id":null}`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "invalid UTF-8", body: "{\"name\":\"Agencia\xff\"}", wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "NUL overridden by duplicate key", body: `{"name":"A\u0000","name":"B"}`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "null overridden by duplicate key", body: `{"name":null,"name":"Agencia"}`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "wrong type overridden by duplicate key", body: `{"name":42,"name":"Agencia"}`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "case-insensitive duplicate key", body: `{"name":null,"Name":"Agencia"}`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "NUL after huge number", body: `{"organization_id":[1e400,"\u0000"],"name":"Nombre nuevo"}`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "incomplete high surrogate", body: `{"name":"Agencia\uD800"}`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "lone low surrogate", body: `{"name":"Agencia\uDC00"}`, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "wrong content type", body: `{"name":"A"}`, contentType: "text/plain", wantStatus: http.StatusUnsupportedMediaType, wantCode: "UNSUPPORTED_MEDIA_TYPE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPatch, "/v1/organization", strings.NewReader(tc.body))
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			} else {
				req.Header.Set("Content-Type", "application/json")
			}
			req.Header.Set("Authorization", "Bearer "+testToken)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("body %q is not JSON: %v", rec.Body.String(), err)
			}
			if rec.Code != tc.wantStatus || body["code"] != tc.wantCode {
				t.Fatalf("response = %d %v, want %d %s", rec.Code, body, tc.wantStatus, tc.wantCode)
			}
			if rec.Header().Get("Content-Type") != "application/problem+json" {
				t.Fatalf("Content-Type = %q", rec.Header().Get("Content-Type"))
			}
		})
	}
}

func TestUpdateOrganizationRejectsAmbiguousContentTypeParameters(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	store := &fakeTenancyStore{
		authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
		updateOrganization: func(context.Context, tenancy.OrgID, tenancy.OrganizationUpdate) (tenancy.Organization, error) {
			t.Fatal("ambiguous Content-Type parameters reached the store")
			return tenancy.Organization{}, nil
		},
	}
	handler, _ := testTenancyHandler(t, store)

	for _, contentType := range []string{
		`application/json; charset=utf-8; charset*=utf-8''iso-8859-1`,
		`application/json; charset*=utf-8''utf-8`,
		`application/json; charset=iso-8859-1`,
		`application/json; charset="utf -8"`,
		"application/json;\u00a0charset=utf-8",
		"application/json; char\u017fet=utf-8",
		`application/json; boundary=x`,
	} {
		req := httptest.NewRequest(http.MethodPatch, "/v1/organization", strings.NewReader(`{"name":"Agencia"}`))
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("Content-Type %q: status = %d, want 415", contentType, rec.Code)
		}
	}
}

func TestUpdateOrganizationLogsNullOrganizationID(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	store := &fakeTenancyStore{
		authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
		updateOrganization: func(context.Context, tenancy.OrgID, tenancy.OrganizationUpdate) (tenancy.Organization, error) {
			t.Fatal("null organization_id reached the store")
			return tenancy.Organization{}, nil
		},
	}
	handler, logs := testTenancyHandler(t, store)

	rec, _ := doTenancyRequest(t, handler, testToken, http.MethodPatch, "/v1/organization",
		`{"name":"Agencia","organization_id":null}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(logs.String(), "ignoring organization_id from request body") {
		t.Fatalf("null organization_id was not logged: %s", logs.String())
	}
	if strings.Contains(logs.String(), "null") {
		t.Fatalf("logs leak the organization_id value: %s", logs.String())
	}
}

func TestUpdateOrganizationLogsOrganizationIDWithInvalidBody(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	store := &fakeTenancyStore{
		authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
		updateOrganization: func(context.Context, tenancy.OrgID, tenancy.OrganizationUpdate) (tenancy.Organization, error) {
			t.Fatal("invalid body reached the store")
			return tenancy.Organization{}, nil
		},
	}
	handler, logs := testTenancyHandler(t, store)

	for _, body := range []string{
		`{"organization_id":null,"campo_desconocido":true}`,
		`{"name":[1 2],"organization_id":"otra-org"}`,
	} {
		rec, _ := doTenancyRequest(t, handler, testToken, http.MethodPatch, "/v1/organization", body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status = %d, want 400: %s", body, rec.Code, rec.Body.String())
		}
	}
	if !strings.Contains(logs.String(), "ignoring organization_id from request body") {
		t.Fatalf("organization_id was not logged before the decode error: %s", logs.String())
	}
	for _, value := range []string{"null", "otra-org"} {
		if strings.Contains(logs.String(), value) {
			t.Fatalf("logs leak the organization_id value %q: %s", value, logs.String())
		}
	}
}

func TestUpdateOrganizationLogsEscapedOrganizationID(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	store := &fakeTenancyStore{
		authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
		updateOrganization: func(_ context.Context, _ tenancy.OrgID, update tenancy.OrganizationUpdate) (tenancy.Organization, error) {
			return tenancy.Organization{ID: orgA, Name: *update.Name, Currency: "MXN"}, nil
		},
	}
	handler, logs := testTenancyHandler(t, store)

	rec, _ := doTenancyRequest(t, handler, testToken, http.MethodPatch, "/v1/organization",
		`{"name":"Agencia","organization\u005fid":"otra-org"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(logs.String(), "ignoring organization_id from request body") {
		t.Fatalf("escaped organization_id was not logged: %s", logs.String())
	}
	if strings.Contains(logs.String(), "otra-org") {
		t.Fatalf("logs leak the organization_id value: %s", logs.String())
	}
}

func TestUpdateOrganizationDoesNotLogNestedOrganizationID(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	store := &fakeTenancyStore{
		authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
		updateOrganization: func(context.Context, tenancy.OrgID, tenancy.OrganizationUpdate) (tenancy.Organization, error) {
			t.Fatal("invalid body reached the store")
			return tenancy.Organization{}, nil
		},
	}
	handler, logs := testTenancyHandler(t, store)

	rec, _ := doTenancyRequest(t, handler, testToken, http.MethodPatch, "/v1/organization",
		`{"name":["x","organization_id"]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(logs.String(), "ignoring organization_id from request body") {
		t.Fatalf("array value produced a false organization_id warning: %s", logs.String())
	}
}

func TestUpdateOrganizationAcceptsQuotedCharsetAndSurrogatePair(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	store := &fakeTenancyStore{
		authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
		updateOrganization: func(_ context.Context, _ tenancy.OrgID, update tenancy.OrganizationUpdate) (tenancy.Organization, error) {
			return tenancy.Organization{ID: orgA, Name: *update.Name, Currency: "MXN"}, nil
		},
	}
	handler, _ := testTenancyHandler(t, store)

	cases := []struct {
		name        string
		contentType string
		body        string
	}{
		{name: "quoted charset", contentType: `application/json; charset="utf-8"`, body: `{"name":"Agencia"}`},
		{name: "quoted charset with extra separator space", contentType: `application/json;  charset="utf-8"`, body: `{"name":"Agencia"}`},
		{name: "valid surrogate pair", contentType: "application/json", body: `{"name":"Agencia \uD83D\uDE00"}`},
		{name: "literal replacement character", contentType: "application/json", body: `{"name":"Agencia \uFFFD"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPatch, "/v1/organization", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			req.Header.Set("Authorization", "Bearer "+testToken)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestUpdateOrganizationRejectsDuplicateContentType(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	store := &fakeTenancyStore{
		authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
		updateOrganization: func(context.Context, tenancy.OrgID, tenancy.OrganizationUpdate) (tenancy.Organization, error) {
			t.Fatal("ambiguous Content-Type reached the store")
			return tenancy.Organization{}, nil
		},
	}
	handler, _ := testTenancyHandler(t, store)

	req := httptest.NewRequest(http.MethodPatch, "/v1/organization", strings.NewReader(`{"name":"Agencia"}`))
	req.Header.Add("Content-Type", "application/json")
	req.Header.Add("Content-Type", "text/plain")
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("status = %d, want 415: %s", rec.Code, rec.Body.String())
	}
}

func TestTenancyErrors(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	cases := []struct {
		name       string
		storeErr   error
		wantStatus int
		wantCode   string
	}{
		{name: "invalid organization", storeErr: tenancy.ErrInvalidOrganization, wantStatus: http.StatusBadRequest, wantCode: "INVALID_REQUEST"},
		{name: "organization missing", storeErr: tenancy.ErrOrganizationNotFound, wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "API key missing", storeErr: tenancy.ErrAPIKeyNotFound, wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "invalid UUID", storeErr: tenancy.ErrInvalidUUID, wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
		{name: "internal", storeErr: errors.New("database unavailable"), wantStatus: http.StatusInternalServerError, wantCode: "INTERNAL_ERROR"},
	}
	for _, tc := range cases {
		t.Run("get organization/"+tc.name, func(t *testing.T) {
			store := &fakeTenancyStore{
				authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
				getOrganization: func(context.Context, tenancy.OrgID) (tenancy.Organization, error) {
					return tenancy.Organization{}, tc.storeErr
				},
			}
			handler, logs := testTenancyHandler(t, store)
			rec, body := doTenancyRequest(t, handler, testToken, http.MethodGet, "/v1/organization", "")
			if rec.Code != tc.wantStatus || body["code"] != tc.wantCode {
				t.Fatalf("response = %d %v, want %d %s", rec.Code, body, tc.wantStatus, tc.wantCode)
			}
			if tc.wantStatus == http.StatusInternalServerError {
				if strings.Contains(rec.Body.String(), "database unavailable") || strings.Contains(logs.String(), "database unavailable") {
					t.Fatal("internal error detail leaked")
				}
			}
		})
		t.Run("revoke API key/"+tc.name, func(t *testing.T) {
			store := &fakeTenancyStore{
				authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
				revokeAPIKey: func(context.Context, tenancy.OrgID, string) error { return tc.storeErr },
			}
			handler, _ := testTenancyHandler(t, store)
			rec, body := doTenancyRequest(t, handler, testToken, http.MethodDelete, "/v1/api-keys/"+strings.Repeat("a", 36), "")
			if rec.Code != tc.wantStatus || body["code"] != tc.wantCode {
				t.Fatalf("response = %d %v, want %d %s", rec.Code, body, tc.wantStatus, tc.wantCode)
			}
		})
	}
}

func TestListAPIKeys(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	created := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	revoked := created.Add(time.Hour)
	store := &fakeTenancyStore{
		authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
		listAPIKeys: func(_ context.Context, got tenancy.OrgID) ([]tenancy.APIKey, error) {
			if got != orgA {
				t.Fatalf("ListAPIKeys org = %q, want %q", got, orgA)
			}
			return []tenancy.APIKey{
				{ID: "key-1", OrganizationID: orgA, Prefix: "aaaaaaaa", CreatedAt: created},
				{ID: "key-2", OrganizationID: orgA, Prefix: "bbbbbbbb", CreatedAt: created, RevokedAt: &revoked},
			}, nil
		},
	}
	handler, _ := testTenancyHandler(t, store)

	rec, _ := doTenancyRequest(t, handler, testToken, http.MethodGet, "/v1/api-keys", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secret") || strings.Contains(rec.Body.String(), "hash") {
		t.Fatalf("list response leaks secret material: %s", rec.Body.String())
	}
	var list []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("body %q is not a JSON array: %v", rec.Body.String(), err)
	}
	if len(list) != 2 || list[0]["id"] != "key-1" || list[1]["prefix"] != "bbbbbbbb" {
		t.Fatalf("list = %v", list)
	}
	if list[1]["revoked_at"] == nil || list[0]["revoked_at"] != nil {
		t.Fatalf("revocation fields = %v", list)
	}
}

func TestListAPIKeysEmptyIsArray(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	store := &fakeTenancyStore{
		authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
		listAPIKeys: func(context.Context, tenancy.OrgID) ([]tenancy.APIKey, error) {
			return nil, nil
		},
	}
	handler, _ := testTenancyHandler(t, store)
	rec, _ := doTenancyRequest(t, handler, testToken, http.MethodGet, "/v1/api-keys", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("empty list = %d %q, want 200 []", rec.Code, rec.Body.String())
	}
}

func TestCreateAPIKeyReturnsSecretOnce(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	const token = "rf_aaaaaaaa_" + "0123456789bcdefghjkmnpqrstvwxyzABCDEFGH"
	created := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	store := &fakeTenancyStore{
		authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
		createAPIKey: func(_ context.Context, got tenancy.OrgID) (tenancy.APIKey, string, error) {
			if got != orgA {
				t.Fatalf("CreateAPIKey org = %q, want %q", got, orgA)
			}
			return tenancy.APIKey{ID: "key-1", OrganizationID: orgA, Prefix: "aaaaaaaa", CreatedAt: created}, token, nil
		},
	}
	handler, logs := testTenancyHandler(t, store)

	rec, body := doTenancyRequest(t, handler, testToken, http.MethodPost, "/v1/api-keys", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d %v", rec.Code, body)
	}
	if body["api_key"] != token || body["id"] != "key-1" || body["prefix"] != "aaaaaaaa" {
		t.Fatalf("body = %v", body)
	}
	if got := rec.Header().Get("Location"); got != "/v1/api-keys/key-1" {
		t.Fatalf("Location = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if strings.Contains(logs.String(), token) {
		t.Fatal("logs leak the API key")
	}
}

func TestRevokeAPIKeyUsesAuthenticatedOrg(t *testing.T) {
	const orgA tenancy.OrgID = "org-a"
	const keyID = "9d3c4b2a-1e5f-4a6b-8c7d-0e1f2a3b4c5d"
	var gotOrg tenancy.OrgID
	var gotKey string
	store := &fakeTenancyStore{
		authenticate: func(_ context.Context, _ string) (tenancy.OrgID, error) { return orgA, nil },
		revokeAPIKey: func(_ context.Context, org tenancy.OrgID, id string) error {
			gotOrg, gotKey = org, id
			return nil
		},
	}
	handler, _ := testTenancyHandler(t, store)

	rec, body := doTenancyRequest(t, handler, testToken, http.MethodDelete, "/v1/api-keys/"+keyID, "")
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("DELETE = %d %q, want 204 with no body", rec.Code, rec.Body.String())
	}
	if gotOrg != orgA || gotKey != keyID {
		t.Fatalf("RevokeAPIKey(%q, %q), want (%q, %q)", gotOrg, gotKey, orgA, keyID)
	}
	if body != nil {
		t.Fatalf("204 body decoded as %v", body)
	}
}
