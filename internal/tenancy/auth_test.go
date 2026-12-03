package tenancy

import (
	"context"
	"crypto/sha256"
	"strings"
	"testing"
)

func TestParseAPIKey(t *testing.T) {
	token, prefix, hash := newAPIKey()
	gotPrefix, secret, ok := parseAPIKey(token)
	if !ok || gotPrefix != prefix {
		t.Fatalf("parseAPIKey(%q) = %q, %v; want %q, true", token, gotPrefix, ok, prefix)
	}
	if sha256.Sum256([]byte(secret)) != hash {
		t.Fatal("parsed secret does not match the generated hash")
	}

	invalid := []string{
		"",
		"rf_",
		"rf_abcdefgh_",
		"rf_abcdefgh_" + strings.Repeat("a", 51),
		"rf_abcdefgh_" + strings.Repeat("a", 53),
		"rf_abcdefgh_" + strings.Repeat("a", 52) + "_",
		"rf_ABCDEFGH_" + strings.Repeat("a", 52),
		"rf_abcdefghi_" + strings.Repeat("a", 52),
		"rf_abcdefg_" + strings.Repeat("a", 52),
		"rf_abcdefgh_" + strings.Repeat("A", 52),
		"rf_abcdefgh_" + strings.Repeat("0", 52),
		"RF_abcdefgh_" + strings.Repeat("a", 52),
	}
	for _, token := range invalid {
		if _, _, ok := parseAPIKey(token); ok {
			t.Errorf("parseAPIKey(%q) accepted a malformed token", token)
		}
	}
}

func TestOrgIDContext(t *testing.T) {
	if _, ok := OrgIDFromContext(context.Background()); ok {
		t.Fatal("empty context has an organization")
	}
	const id OrgID = "5b7c2b4e-04f2-4f4f-9f4d-1b3a6f7c8d90"
	ctx := WithOrgID(context.Background(), id)
	got, ok := OrgIDFromContext(ctx)
	if !ok || got != id {
		t.Fatalf("OrgIDFromContext = %q, %v; want %q, true", got, ok, id)
	}
	if _, ok := OrgIDFromContext(WithOrgID(context.Background(), "")); ok {
		t.Fatal("empty organization ID is accepted")
	}
}
