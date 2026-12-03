// Package tenancy owns organizations and API keys. It never stores the API
// key secret: only its public prefix and the SHA-256 hash are persisted.
package tenancy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"fmt"
	"strings"
)

const (
	tokenPrefix  = "rf"
	prefixBytes  = 5 // base32 without padding: exactly 8 characters.
	secretBytes  = 32
	prefixLength = 8
)

var prefixEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// newAPIKey returns the only copy of the full token, its public prefix and the
// SHA-256 hash of the secret part. Both parts use lowercase base32, so the two
// underscores are unambiguous delimiters. T2.3 will hash that same secret text
// during authentication.
func newAPIKey() (token, prefix string, hash [sha256.Size]byte, err error) {
	var prefixRaw [prefixBytes]byte
	if _, err := rand.Read(prefixRaw[:]); err != nil {
		return "", "", hash, fmt.Errorf("generate API key prefix: %w", err)
	}
	prefix = strings.ToLower(prefixEncoding.EncodeToString(prefixRaw[:]))
	if len(prefix) != prefixLength {
		return "", "", hash, fmt.Errorf("generated prefix has length %d, want %d", len(prefix), prefixLength)
	}

	secretRaw := make([]byte, secretBytes)
	if _, err := rand.Read(secretRaw); err != nil {
		return "", "", hash, fmt.Errorf("generate API key secret: %w", err)
	}
	secret := strings.ToLower(prefixEncoding.EncodeToString(secretRaw))
	hash = sha256.Sum256([]byte(secret))
	return tokenPrefix + "_" + prefix + "_" + secret, prefix, hash, nil
}
