package tenancy_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Khr0x/rulefare/internal/postgres"
	"github.com/Khr0x/rulefare/internal/postgres/pgtest"
	"github.com/Khr0x/rulefare/internal/tenancy"
	"github.com/Khr0x/rulefare/migrations"
)

func newTestStore(t *testing.T) (*tenancy.Store, context.Context) {
	t.Helper()
	ctx := context.Background()
	pool := pgtest.Schema(t)
	if _, err := postgres.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	return tenancy.NewStore(postgres.NewDB(pool)), ctx
}

func TestOrganizationReadAndUpdateAreScoped(t *testing.T) {
	store, ctx := newTestStore(t)
	orgA, err := store.CreateOrganization(ctx, "  Horizonte Demo  ", "mxn")
	if err != nil {
		t.Fatal(err)
	}
	orgB, err := store.CreateOrganization(ctx, "Ruta Clara Demo", "USD")
	if err != nil {
		t.Fatal(err)
	}

	gotA, err := store.GetOrganization(ctx, orgA)
	if err != nil {
		t.Fatal(err)
	}
	if gotA.ID != orgA || gotA.Name != "Horizonte Demo" || gotA.Currency != "MXN" || gotA.CreatedAt.IsZero() {
		t.Fatalf("GetOrganization(A) = %+v", gotA)
	}

	name := "  Horizonte Renombrada  "
	updated, err := store.UpdateOrganization(ctx, orgA, tenancy.OrganizationUpdate{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	if updated.ID != orgA || updated.Name != "Horizonte Renombrada" || updated.Currency != "MXN" {
		t.Fatalf("UpdateOrganization(A) = %+v", updated)
	}

	currency := "eur"
	updated, err = store.UpdateOrganization(ctx, orgA, tenancy.OrganizationUpdate{Currency: &currency})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "Horizonte Renombrada" || updated.Currency != "EUR" {
		t.Fatalf("UpdateOrganization(A, currency) = %+v", updated)
	}

	gotB, err := store.GetOrganization(ctx, orgB)
	if err != nil {
		t.Fatal(err)
	}
	if gotB.Name != "Ruta Clara Demo" || gotB.Currency != "USD" {
		t.Fatalf("organization B changed after updating A: %+v", gotB)
	}

	if _, err := store.GetOrganization(ctx, tenancy.OrgID("not-a-uuid")); !errors.Is(err, tenancy.ErrInvalidUUID) {
		t.Fatalf("invalid UUID error = %v, want ErrInvalidUUID", err)
	}
	missing := tenancy.OrgID("00000000-0000-4000-8000-000000000000")
	if _, err := store.GetOrganization(ctx, missing); !errors.Is(err, tenancy.ErrOrganizationNotFound) {
		t.Fatalf("missing organization error = %v, want ErrOrganizationNotFound", err)
	}
	if _, err := store.UpdateOrganization(ctx, missing, tenancy.OrganizationUpdate{Name: &name}); !errors.Is(err, tenancy.ErrOrganizationNotFound) {
		t.Fatalf("missing organization update error = %v, want ErrOrganizationNotFound", err)
	}
}

func TestOrganizationUpdateValidation(t *testing.T) {
	store, ctx := newTestStore(t)
	org, err := store.CreateOrganization(ctx, "Horizonte Demo", "MXN")
	if err != nil {
		t.Fatal(err)
	}

	blank := "   "
	short := "MX"
	nul := "Agencia\x00"
	if _, err := store.UpdateOrganization(ctx, org, tenancy.OrganizationUpdate{}); !errors.Is(err, tenancy.ErrInvalidOrganization) {
		t.Fatalf("empty update error = %v, want ErrInvalidOrganization", err)
	}
	if _, err := store.UpdateOrganization(ctx, org, tenancy.OrganizationUpdate{Name: &blank}); !errors.Is(err, tenancy.ErrInvalidOrganization) {
		t.Fatalf("blank name error = %v, want ErrInvalidOrganization", err)
	}
	if _, err := store.UpdateOrganization(ctx, org, tenancy.OrganizationUpdate{Name: &nul}); !errors.Is(err, tenancy.ErrInvalidOrganization) {
		t.Fatalf("NUL name error = %v, want ErrInvalidOrganization", err)
	}
	if _, err := store.CreateOrganization(ctx, nul, "MXN"); !errors.Is(err, tenancy.ErrInvalidOrganization) {
		t.Fatalf("NUL create error = %v, want ErrInvalidOrganization", err)
	}
	if _, err := store.UpdateOrganization(ctx, org, tenancy.OrganizationUpdate{Currency: &short}); !errors.Is(err, tenancy.ErrInvalidOrganization) {
		t.Fatalf("invalid currency error = %v, want ErrInvalidOrganization", err)
	}
	unknown := "ZZZ"
	if _, err := store.UpdateOrganization(ctx, org, tenancy.OrganizationUpdate{Currency: &unknown}); !errors.Is(err, tenancy.ErrInvalidOrganization) {
		t.Fatalf("unknown currency update error = %v, want ErrInvalidOrganization", err)
	}
	if _, err := store.CreateOrganization(ctx, "Agencia", unknown); !errors.Is(err, tenancy.ErrInvalidOrganization) {
		t.Fatalf("unknown currency create error = %v, want ErrInvalidOrganization", err)
	}
	lower := "eur"
	if updated, err := store.UpdateOrganization(ctx, org, tenancy.OrganizationUpdate{Currency: &lower}); err != nil || updated.Currency != "EUR" {
		t.Fatalf("lowercase currency update = %+v, %v; want EUR", updated, err)
	}
}

func TestListAPIKeysIsScopedAndIncludesRevoked(t *testing.T) {
	store, ctx := newTestStore(t)
	orgA, err := store.CreateOrganization(ctx, "Horizonte Demo", "MXN")
	if err != nil {
		t.Fatal(err)
	}
	orgB, err := store.CreateOrganization(ctx, "Ruta Clara Demo", "USD")
	if err != nil {
		t.Fatal(err)
	}
	keyA1, _, err := store.CreateAPIKey(ctx, orgA)
	if err != nil {
		t.Fatal(err)
	}
	keyA2, tokenA2, err := store.CreateAPIKey(ctx, orgA)
	if err != nil {
		t.Fatal(err)
	}
	keyB, tokenB, err := store.CreateAPIKey(ctx, orgB)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RevokeAPIKey(ctx, orgA, keyA1.ID); err != nil {
		t.Fatal(err)
	}

	keysA, err := store.ListAPIKeys(ctx, orgA)
	if err != nil {
		t.Fatal(err)
	}
	if len(keysA) != 2 {
		t.Fatalf("ListAPIKeys(A) returned %d keys, want 2: %+v", len(keysA), keysA)
	}
	for _, key := range keysA {
		if key.OrganizationID != orgA {
			t.Fatalf("ListAPIKeys(A) leaked a key from %q: %+v", key.OrganizationID, key)
		}
	}
	if keysA[0].ID != keyA1.ID || keysA[0].RevokedAt == nil {
		t.Fatalf("revoked key = %+v, want id %q with revoked_at", keysA[0], keyA1.ID)
	}
	if keysA[1].ID != keyA2.ID || keysA[1].RevokedAt != nil {
		t.Fatalf("active key = %+v, want id %q without revoked_at", keysA[1], keyA2.ID)
	}

	keysB, err := store.ListAPIKeys(ctx, orgB)
	if err != nil {
		t.Fatal(err)
	}
	if len(keysB) != 1 || keysB[0].ID != keyB.ID || keysB[0].RevokedAt != nil {
		t.Fatalf("ListAPIKeys(B) = %+v, want only %q", keysB, keyB.ID)
	}

	// The revoked key no longer authenticates; the active ones still do.
	if _, err := store.AuthenticateAPIKey(ctx, tokenA2); err != nil {
		t.Fatalf("active key A2 no longer authenticates: %v", err)
	}
	if _, err := store.AuthenticateAPIKey(ctx, tokenB); err != nil {
		t.Fatalf("active key B no longer authenticates: %v", err)
	}
}
