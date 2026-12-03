package tenancy

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"

	"github.com/Khr0x/rulefare/internal/postgres"
)

// ErrUnauthenticated is returned for missing, malformed, unknown or revoked
// credentials. Callers must expose the same response for every case.
var ErrUnauthenticated = errors.New("invalid API key")

const (
	apiKeyPrefixLength = 8
	apiKeySecretLength = 52 // 32 bytes in unpadded base32.
)

// AuthenticateAPIKey resolves a full token by public prefix and verifies the
// secret hash in constant time. Revoked keys are excluded by the query and
// therefore produce the same error as unknown keys.
func (s *Store) AuthenticateAPIKey(ctx context.Context, token string) (OrgID, error) {
	prefix, secret, ok := parseAPIKey(token)
	if !ok {
		return "", ErrUnauthenticated
	}

	var orgID string
	var storedHash []byte
	err := s.db.QueryRow(ctx, `
		SELECT organization_id::text, secret_hash
		FROM api_key
		WHERE prefix = $1 AND revoked_at IS NULL`,
		prefix,
	).Scan(&orgID, &storedHash)
	if err != nil {
		if postgres.IsNoRows(err) {
			return "", ErrUnauthenticated
		}
		return "", fmt.Errorf("authenticate API key: %w", err)
	}

	expected := sha256.Sum256([]byte(secret))
	if subtle.ConstantTimeCompare(storedHash, expected[:]) != 1 {
		return "", ErrUnauthenticated
	}
	return OrgID(orgID), nil
}

func parseAPIKey(token string) (prefix, secret string, ok bool) {
	if !strings.HasPrefix(token, tokenPrefix+"_") {
		return "", "", false
	}
	prefix, secret, ok = strings.Cut(strings.TrimPrefix(token, tokenPrefix+"_"), "_")
	if !ok || len(prefix) != apiKeyPrefixLength || len(secret) != apiKeySecretLength {
		return "", "", false
	}
	for _, r := range prefix {
		if !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') {
			return "", "", false
		}
	}
	for _, r := range secret {
		if !(r >= 'a' && r <= 'z') && !(r >= '2' && r <= '7') {
			return "", "", false
		}
	}
	return prefix, secret, true
}
