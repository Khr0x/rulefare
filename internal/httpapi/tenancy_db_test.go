package httpapi_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Khr0x/rulefare/internal/httpapi/tenanttest"
)

type organizationBody struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Currency  string    `json:"currency"`
	CreatedAt time.Time `json:"created_at"`
}

type apiKeyBody struct {
	ID        string     `json:"id"`
	Prefix    string     `json:"prefix"`
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at"`
	APIKey    string     `json:"api_key"`
}

func TestTenancyAPIIsolation(t *testing.T) {
	env := tenanttest.New(t)
	ctx := context.Background()

	// Each credential resolves to its own organization, even when the other
	// organization's ID is injected through query or body.
	recA := env.Do(t, env.TokenA, http.MethodGet, "/v1/organization?organization_id="+string(env.OrgB), nil)
	if recA.Code != http.StatusOK {
		t.Fatalf("GET organization A = %d: %s", recA.Code, recA.Body.String())
	}
	orgA := tenanttest.DecodeJSON[organizationBody](t, recA)
	if orgA.ID != string(env.OrgA) || orgA.Name != "Horizonte Demo" || orgA.Currency != "MXN" {
		t.Fatalf("organization A = %+v", orgA)
	}
	recB := env.Do(t, env.TokenB, http.MethodGet, "/v1/organization", nil)
	orgB := tenanttest.DecodeJSON[organizationBody](t, recB)
	if recB.Code != http.StatusOK || orgB.ID != string(env.OrgB) || orgB.Name != "Ruta Clara Demo" || orgB.Currency != "USD" {
		t.Fatalf("organization B = %d %+v", recB.Code, orgB)
	}

	// Updating A with B's ID in the body must not touch B.
	rec := env.Do(t, env.TokenA, http.MethodPatch, "/v1/organization", map[string]string{
		"name":            "Horizonte Renombrada",
		"organization_id": string(env.OrgB),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH organization A = %d: %s", rec.Code, rec.Body.String())
	}
	updatedA := tenanttest.DecodeJSON[organizationBody](t, rec)
	if updatedA.ID != string(env.OrgA) || updatedA.Name != "Horizonte Renombrada" || updatedA.Currency != "MXN" {
		t.Fatalf("updated organization A = %+v", updatedA)
	}
	storedB, err := env.Store.GetOrganization(ctx, env.OrgB)
	if err != nil {
		t.Fatal(err)
	}
	if storedB.Name != "Ruta Clara Demo" || storedB.Currency != "USD" {
		t.Fatalf("organization B changed after A's update: %+v", storedB)
	}

	// Currency updates stay scoped too.
	rec = env.Do(t, env.TokenA, http.MethodPatch, "/v1/organization", map[string]string{"currency": "eur"})
	updatedA = tenanttest.DecodeJSON[organizationBody](t, rec)
	if rec.Code != http.StatusOK || updatedA.Currency != "EUR" {
		t.Fatalf("currency update A = %d %+v", rec.Code, updatedA)
	}
	storedB, err = env.Store.GetOrganization(ctx, env.OrgB)
	if err != nil || storedB.Currency != "USD" {
		t.Fatalf("currency update leaked to B: %+v, %v", storedB, err)
	}

	// Well-formed codes outside the ISO 4217 table are rejected.
	rec = env.Do(t, env.TokenA, http.MethodPatch, "/v1/organization", map[string]string{"currency": "ZZZ"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown currency update = %d: %s", rec.Code, rec.Body.String())
	}
	storedA, err := env.Store.GetOrganization(ctx, env.OrgA)
	if err != nil || storedA.Currency != "EUR" {
		t.Fatalf("unknown currency changed A: %+v, %v", storedA, err)
	}

	// Key listings only contain the authenticated organization's keys.
	listA := listKeys(t, env, env.TokenA)
	if len(listA) != 1 || listA[0].ID != env.KeyA.ID {
		t.Fatalf("keys A = %+v, want only %q", listA, env.KeyA.ID)
	}
	listB := listKeys(t, env, env.TokenB)
	if len(listB) != 1 || listB[0].ID != env.KeyB.ID {
		t.Fatalf("keys B = %+v, want only %q", listB, env.KeyB.ID)
	}

	// A new key is returned once and can authenticate as A.
	rec = env.Do(t, env.TokenA, http.MethodPost, "/v1/api-keys", nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST API key = %d: %s", rec.Code, rec.Body.String())
	}
	created := tenanttest.DecodeJSON[apiKeyBody](t, rec)
	if created.ID == "" || created.Prefix == "" || created.APIKey == "" {
		t.Fatalf("created key = %+v", created)
	}
	if rec.Header().Get("Location") != "/v1/api-keys/"+created.ID {
		t.Fatalf("Location = %q", rec.Header().Get("Location"))
	}
	rec = env.Do(t, created.APIKey, http.MethodGet, "/v1/organization", nil)
	if rec.Code != http.StatusOK || tenanttest.DecodeJSON[organizationBody](t, rec).ID != string(env.OrgA) {
		t.Fatalf("new key authenticated as another organization: %d %s", rec.Code, rec.Body.String())
	}

	// The reusable isolation suite: A must receive 404 for B's key and must
	// not revoke it.
	env.AssertCrossTenantNotFound(t, tenanttest.CrossTenantCase{
		Name:   "revoke another organization's API key",
		Method: http.MethodDelete,
		Path:   "/v1/api-keys/" + env.KeyB.ID,
	})
	if org, err := env.Store.AuthenticateAPIKey(ctx, env.TokenB); err != nil || org != env.OrgB {
		t.Fatalf("B key was affected by A's delete: org %q, err %v", org, err)
	}

	// Revoking an own key is idempotent from the API and takes effect.
	rec = env.Do(t, env.TokenA, http.MethodDelete, "/v1/api-keys/"+created.ID, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE own key = %d: %s", rec.Code, rec.Body.String())
	}
	rec = env.Do(t, created.APIKey, http.MethodGet, "/v1/organization", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked key status = %d, want 401", rec.Code)
	}
	listA = listKeys(t, env, env.TokenA)
	if len(listA) != 2 {
		t.Fatalf("keys A after create/revoke = %+v, want 2", listA)
	}
	for _, key := range listA {
		if key.ID == created.ID && key.RevokedAt == nil {
			t.Fatalf("created key is listed without revoked_at: %+v", key)
		}
	}

	// A's revocations never affected B.
	if org, err := env.Store.AuthenticateAPIKey(ctx, env.TokenB); err != nil || org != env.OrgB {
		t.Fatalf("B key stopped working after A's operations: org %q, err %v", org, err)
	}
	keysB := listKeys(t, env, env.TokenB)
	if len(keysB) != 1 || keysB[0].ID != env.KeyB.ID {
		t.Fatalf("keys B after A's operations = %+v", keysB)
	}
}

func listKeys(t *testing.T, env *tenanttest.Env, token string) []apiKeyBody {
	t.Helper()
	rec := env.Do(t, token, http.MethodGet, "/v1/api-keys", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/api-keys = %d: %s", rec.Code, rec.Body.String())
	}
	return tenanttest.DecodeJSON[[]apiKeyBody](t, rec)
}
