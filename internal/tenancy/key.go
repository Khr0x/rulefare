// Package tenancy owns organizations and API keys. It never stores the API
// key secret: only its public prefix and the SHA-256 hash are persisted.
package tenancy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"strings"
)

const (
	tokenPrefix = "rf"
	prefixBytes = 5 // base32 without padding: exactly 8 characters.
	secretBytes = 32
)

var prefixEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// newAPIKey returns the only copy of the full token, its public prefix and the
// SHA-256 hash of the secret part. Both parts use lowercase base32, so the two
// underscores are unambiguous delimiters. T2.3 will hash that same secret text
// during authentication.
//
// crypto/rand.Read never returns an error in this Go version: it fills the
// buffer or terminates the process. The encoding fixes the prefix length.
func newAPIKey() (token, prefix string, hash [sha256.Size]byte) {
	var prefixRaw [prefixBytes]byte
	rand.Read(prefixRaw[:])
	prefix = strings.ToLower(prefixEncoding.EncodeToString(prefixRaw[:]))

	secretRaw := make([]byte, secretBytes)
	rand.Read(secretRaw)
	secret := strings.ToLower(prefixEncoding.EncodeToString(secretRaw))
	hash = sha256.Sum256([]byte(secret))
	return tokenPrefix + "_" + prefix + "_" + secret, prefix, hash
}
