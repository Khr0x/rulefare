// Package tenanttest boots an isolated PostgreSQL schema, two organizations
// and their API keys, and an HTTP handler wired to the real tenancy store.
//
// It is the reusable isolation suite from F2-T2.4. F3-F8 add their endpoints
// as CrossTenantCase values: a request authenticated as organization A that
// targets a resource owned by organization B must return 404, never 200 or
// 403. The caller must create the B resource first and keep it alive while
// the case runs.
package tenanttest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Khr0x/rulefare/internal/httpapi"
	"github.com/Khr0x/rulefare/internal/postgres"
	"github.com/Khr0x/rulefare/internal/postgres/pgtest"
	"github.com/Khr0x/rulefare/internal/tenancy"
	"github.com/Khr0x/rulefare/migrations"
)

// Env holds the migrated schema, the tenancy store and two authenticated
// tenants. TokenA belongs to OrgA and TokenB to OrgB.
type Env struct {
	Handler http.Handler
	Store   *tenancy.Store
	DB      *postgres.DB

	OrgA, OrgB     tenancy.OrgID
	KeyA, KeyB     tenancy.APIKey
	TokenA, TokenB string
}

// New creates an isolated schema, applies the real migrations, seeds two
// organizations with one API key each and returns the HTTP handler.
func New(t *testing.T) *Env {
	t.Helper()
	ctx := context.Background()
	pool := pgtest.Schema(t)
	if _, err := postgres.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("migrate test schema: %v", err)
	}

	db := postgres.NewDB(pool)
	store := tenancy.NewStore(db)
	orgA, err := store.CreateOrganization(ctx, "Horizonte Demo", "MXN")
	if err != nil {
		t.Fatalf("create organization A: %v", err)
	}
	orgB, err := store.CreateOrganization(ctx, "Ruta Clara Demo", "USD")
	if err != nil {
		t.Fatalf("create organization B: %v", err)
	}
	keyA, tokenA, err := store.CreateAPIKey(ctx, orgA)
	if err != nil {
		t.Fatalf("create API key A: %v", err)
	}
	keyB, tokenB, err := store.CreateAPIKey(ctx, orgB)
	if err != nil {
		t.Fatalf("create API key B: %v", err)
	}

	return &Env{
		Handler: httpapi.NewHandler(slog.New(slog.DiscardHandler), store),
		Store:   store,
		DB:      db,
		OrgA:    orgA,
		OrgB:    orgB,
		KeyA:    keyA,
		KeyB:    keyB,
		TokenA:  tokenA,
		TokenB:  tokenB,
	}
}

// Do sends one request authenticated with token. A nil body sends no payload;
// otherwise body may be a string, []byte or any JSON-marshalable value. The
// request carries a JSON Content-Type when a body is present.
func (e *Env) Do(t *testing.T, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		switch value := body.(type) {
		case string:
			reader = strings.NewReader(value)
		case []byte:
			reader = bytes.NewReader(value)
		default:
			data, err := json.Marshal(value)
			if err != nil {
				t.Fatalf("marshal request body: %v", err)
			}
			reader = bytes.NewReader(data)
		}
	}

	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.Handler.ServeHTTP(rec, req)
	return rec
}

// DecodeJSON decodes a JSON response into T and fails the test on error.
func DecodeJSON[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(rec.Body.Bytes(), &value); err != nil {
		t.Fatalf("response %q is not JSON: %v", rec.Body.String(), err)
	}
	return value
}

// CrossTenantCase is one request from organization A against a resource owned
// by organization B. Future phases append their endpoints to this suite.
type CrossTenantCase struct {
	Name   string
	Method string
	Path   string
	Body   any
}

// AssertCrossTenantNotFound requires every case to return the uniform 404
// NOT_FOUND response. It deliberately does not accept 403: the API must not
// disclose that a resource exists in another organization.
func (e *Env) AssertCrossTenantNotFound(t *testing.T, cases ...CrossTenantCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			rec := e.Do(t, e.TokenA, tc.Method, tc.Path, tc.Body)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s %s with organization A returned %d, want 404; body: %s",
					tc.Method, tc.Path, rec.Code, rec.Body.String())
			}
			var body struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("404 body is not JSON: %v", err)
			}
			if body.Code != "NOT_FOUND" {
				t.Fatalf("404 code = %q, want NOT_FOUND", body.Code)
			}
			if strings.Contains(rec.Body.String(), string(e.OrgB)) {
				t.Fatalf("404 body leaks organization B: %s", rec.Body.String())
			}
		})
	}
}
