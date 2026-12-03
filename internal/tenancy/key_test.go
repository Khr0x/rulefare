package tenancy

import (
	"crypto/sha256"
	"encoding/base32"
	"strings"
	"testing"
)

func TestNewAPIKey(t *testing.T) {
	seen := make(map[string]bool, 100)
	for range 100 {
		token, prefix, hash := newAPIKey()
		if seen[token] {
			t.Fatalf("duplicate token %q", token)
		}
		seen[token] = true

		parts := strings.Split(token, "_")
		if len(parts) != 3 || parts[0] != tokenPrefix {
			t.Fatalf("token %q does not match rf_<prefix>_<secret>", token)
		}
		if parts[1] != prefix {
			t.Fatalf("token prefix %q does not match returned prefix %q", parts[1], prefix)
		}
		if len(prefix) != 8 {
			t.Fatalf("prefix %q has length %d, want 8", prefix, len(prefix))
		}
		for _, r := range prefix {
			if r < 'a' || r > 'z' {
				if r < '0' || r > '9' {
					t.Fatalf("prefix %q contains unsupported character %q", prefix, r)
				}
			}
		}

		secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(parts[2]))
		if err != nil {
			t.Fatalf("secret is not base32: %v", err)
		}
		if len(secret) != secretBytes {
			t.Fatalf("secret has %d bytes, want %d", len(secret), secretBytes)
		}
		if got := sha256.Sum256([]byte(parts[2])); got != hash {
			t.Fatalf("hash = %x, want %x", hash, got)
		}
	}
}

func TestParseUUID(t *testing.T) {
	const valid = "93fe73b1-2552-4999-b1be-c1fd15f49f45"
	if _, err := parseUUID(valid); err != nil {
		t.Fatalf("valid UUID rejected: %v", err)
	}
	if _, err := parseUUID(strings.ToUpper(valid)); err != nil {
		t.Fatalf("uppercase UUID rejected: %v", err)
	}
	for _, value := range []string{
		"",
		"not-a-uuid",
		"93fe73b1_2552_4999_b1be_c1fd15f49f45", // underscores instead of hyphens
		"93fe73b125524999b1bec1fd15f49f45",     // no separators
		"{93fe73b1-2552-4999-b1be-c1fd15f49f45}",
		"93fe73b1-2552-4999-b1be-c1fd15f49f4",
		"93fe73b1-2552-4999-b1be-c1fd15f49f4g",
	} {
		if _, err := parseUUID(value); err != ErrInvalidUUID {
			t.Fatalf("parseUUID(%q) error = %v, want %v", value, err, ErrInvalidUUID)
		}
	}
}
