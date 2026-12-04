package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Khr0x/rulefare/internal/tenancy"
)

type authFunc func(context.Context, string) (tenancy.OrgID, error)

func (f authFunc) AuthenticateAPIKey(ctx context.Context, token string) (tenancy.OrgID, error) {
	return f(ctx, token)
}

var testToken = "rf_abcdefgh_" + strings.Repeat("a", 52)

func TestRequireAPIKey(t *testing.T) {
	var received string
	var gotOrg tenancy.OrgID
	auth := authFunc(func(_ context.Context, token string) (tenancy.OrgID, error) {
		received = token
		return "org-1", nil
	})
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ok bool
		gotOrg, ok = tenancy.OrgIDFromContext(r.Context())
		if !ok {
			t.Error("organization missing from request context")
		}
		w.WriteHeader(http.StatusNoContent)
	})
	req := httptest.NewRequest("GET", "/v1/organization", nil)
	req.Header.Set("Authorization", "bearer "+testToken)
	rec, lines := do(t, RequireAPIKey(auth, next), req)

	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("response = %d %q", rec.Code, rec.Body.String())
	}
	if received != testToken || gotOrg != "org-1" {
		t.Fatalf("authenticator got %q, context org %q", received, gotOrg)
	}
	if entry := accessLog(t, lines); logInt(t, entry, "status") != 204 {
		t.Fatalf("access log = %v", entry)
	}
}

func TestRequireAPIKeyUniformUnauthorized(t *testing.T) {
	cases := []struct {
		name     string
		header   string
		authErr  error
		wantCall bool
	}{
		{name: "missing header"},
		{name: "wrong scheme", header: "Basic abc"},
		{name: "no token", header: "Bearer"},
		{name: "malformed token", header: "Bearer not-a-key", authErr: tenancy.ErrUnauthenticated, wantCall: true},
		{name: "unknown prefix", header: "Bearer " + testToken, authErr: tenancy.ErrUnauthenticated, wantCall: true},
		{name: "revoked", header: "Bearer " + testToken, authErr: tenancy.ErrUnauthenticated, wantCall: true},
	}
	var wantBody string
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			auth := authFunc(func(context.Context, string) (tenancy.OrgID, error) {
				called = true
				return "", tc.authErr
			})
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Fatal("unauthenticated request reached the next handler")
			})
			req := httptest.NewRequest("GET", "/v1/organization", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			req.Header.Set("X-Request-ID", "uniform-id")
			rec, lines := do(t, RequireAPIKey(auth, next), req)

			if called != tc.wantCall {
				t.Fatalf("authenticator called = %v, want %v", called, tc.wantCall)
			}
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != "application/problem+json" {
				t.Fatalf("Content-Type = %q", got)
			}
			if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
				t.Fatalf("WWW-Authenticate = %q", got)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q", got)
			}
			if wantBody == "" {
				wantBody = rec.Body.String()
			} else if rec.Body.String() != wantBody {
				t.Fatalf("401 body differs:\n%s\nwant\n%s", rec.Body.String(), wantBody)
			}
			if strings.Contains(rec.Body.String(), testToken) {
				t.Fatal("401 body leaks the token")
			}
			if entry := accessLog(t, lines); logInt(t, entry, "status") != 401 {
				t.Fatalf("access log = %v", entry)
			}
			raw, _ := json.Marshal(lines)
			if strings.Contains(string(raw), testToken) || strings.Contains(string(raw), "not-a-key") {
				t.Fatalf("logs leak the credential: %s", raw)
			}
		})
	}
}

func TestRequireAPIKeyRejectsAmbiguousAuthorization(t *testing.T) {
	cases := map[string]func(*http.Request){
		"multiple headers": func(r *http.Request) {
			r.Header.Add("Authorization", "Bearer "+testToken)
			r.Header.Add("Authorization", "Bearer "+testToken)
		},
		"tab separator": func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer\t"+testToken)
		},
		"double space": func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer  "+testToken)
		},
		"extra field": func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+testToken+" extra")
		},
		"unicode space": func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+testToken+"\u00a0")
		},
	}
	for name, setHeader := range cases {
		t.Run(name, func(t *testing.T) {
			called := false
			auth := authFunc(func(context.Context, string) (tenancy.OrgID, error) {
				called = true
				return "org-1", nil
			})
			req := httptest.NewRequest("GET", "/v1/organization", nil)
			setHeader(req)
			rec, _ := do(t, RequireAPIKey(auth, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Fatal("ambiguous Authorization reached the next handler")
			})), req)
			if called {
				t.Fatal("ambiguous Authorization reached the authenticator")
			}
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
		})
	}
}

func TestRequireAPIKeyInternalError(t *testing.T) {
	auth := authFunc(func(context.Context, string) (tenancy.OrgID, error) {
		return "", fmt.Errorf("database unavailable for %s", testToken)
	})
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("authentication failure reached the next handler")
	})
	req := httptest.NewRequest("GET", "/v1/organization", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec, lines := do(t, RequireAPIKey(auth, next), req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "INTERNAL_ERROR" || body["request_id"] != rec.Header().Get("X-Request-ID") {
		t.Fatalf("body = %v", body)
	}
	if strings.Contains(rec.Body.String(), testToken) {
		t.Fatal("500 body leaks the token")
	}
	raw, _ := json.Marshal(lines)
	if strings.Contains(string(raw), testToken) {
		t.Fatalf("logs leak the credential: %s", raw)
	}
	entry := accessLog(t, lines)
	if logInt(t, entry, "status") != 500 || entry["level"] != "ERROR" {
		t.Fatalf("access log = %v", entry)
	}
}

func TestRequireAPIKeyEmptyOrganization(t *testing.T) {
	auth := authFunc(func(context.Context, string) (tenancy.OrgID, error) {
		return "", nil
	})
	req := httptest.NewRequest("GET", "/v1/organization", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec, _ := do(t, RequireAPIKey(auth, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("empty organization reached the next handler")
	})), req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}
