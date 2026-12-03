package tenancy_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Khr0x/rulefare/internal/postgres"
	"github.com/Khr0x/rulefare/internal/postgres/pgtest"
	"github.com/Khr0x/rulefare/internal/tenancy"
	"github.com/Khr0x/rulefare/migrations"
)

func TestAuthenticateAPIKey(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.Schema(t)
	if _, err := postgres.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	store := tenancy.NewStore(postgres.NewDB(pool))

	orgA, err := store.CreateOrganization(ctx, "Horizonte Demo", "MXN")
	if err != nil {
		t.Fatal(err)
	}
	orgB, err := store.CreateOrganization(ctx, "Ruta Clara Demo", "USD")
	if err != nil {
		t.Fatal(err)
	}
	keyA, tokenA, err := store.CreateAPIKey(ctx, orgA)
	if err != nil {
		t.Fatal(err)
	}
	_, tokenB, err := store.CreateAPIKey(ctx, orgB)
	if err != nil {
		t.Fatal(err)
	}

	for token, want := range map[string]tenancy.OrgID{tokenA: orgA, tokenB: orgB} {
		got, err := store.AuthenticateAPIKey(ctx, token)
		if err != nil || got != want {
			t.Fatalf("AuthenticateAPIKey = %q, %v; want %q, nil", got, err, want)
		}
	}

	replacement := "a"
	if tokenA[len(tokenA)-1:] == replacement {
		replacement = "b"
	}
	wrongSecret := tokenA[:len(tokenA)-1] + replacement
	parts := strings.SplitN(tokenA, "_", 3)
	for name, token := range map[string]string{
		"wrong secret":   wrongSecret,
		"unknown prefix": "rf_00000000_" + parts[2],
		"malformed":      "rf_abcdefgh_short",
		"not a token":    "Bearer not-a-key",
		"empty":          "",
	} {
		if _, err := store.AuthenticateAPIKey(ctx, token); !errors.Is(err, tenancy.ErrUnauthenticated) {
			t.Errorf("%s: error = %v, want ErrUnauthenticated", name, err)
		}
	}

	if err := store.RevokeAPIKey(ctx, orgA, keyA.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AuthenticateAPIKey(ctx, tokenA); !errors.Is(err, tenancy.ErrUnauthenticated) {
		t.Fatalf("revoked key error = %v, want ErrUnauthenticated", err)
	}
	if got, err := store.AuthenticateAPIKey(ctx, tokenB); err != nil || got != orgB {
		t.Fatalf("second organization key = %q, %v; want %q, nil", got, err, orgB)
	}
}
