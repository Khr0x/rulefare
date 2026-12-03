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
		token, prefix, hash, err := newAPIKey()
		if err != nil {
			t.Fatal(err)
		}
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
		if len(prefix) != prefixLength {
			t.Fatalf("prefix %q has length %d, want %d", prefix, len(prefix), prefixLength)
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
	if _, err := parseUUID("00000000-0000-0000-0000-000000000000"); err != nil {
		t.Fatalf("valid UUID rejected: %v", err)
	}
	for _, value := range []string{"", "not-a-uuid", "00000000-0000-0000-0000-00000000000"} {
		if _, err := parseUUID(value); err != ErrInvalidUUID {
			t.Fatalf("parseUUID(%q) error = %v, want %v", value, err, ErrInvalidUUID)
		}
	}
}
