package tenancy

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// OrgID identifies one organization. It comes from the authenticated API key
// in HTTP handlers, never from request input.
type OrgID string

// APIKey is the public, persisted part of an API key.
type APIKey struct {
	ID             string
	OrganizationID OrgID
	Prefix         string
	CreatedAt      time.Time
}

var (
	// ErrInvalidUUID reports an ID that cannot be a PostgreSQL UUID.
	ErrInvalidUUID = errors.New("must be a UUID")
	// ErrOrganizationNotFound reports a missing organization.
	ErrOrganizationNotFound = errors.New("organization not found")
	// ErrAPIKeyNotFound reports a key that does not exist in that organization.
	ErrAPIKeyNotFound = errors.New("API key not found")
)

// Store reads and writes tenancy data through an existing pool.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore wraps pool. The caller owns the pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// CreateOrganization inserts an organization and returns its ID. Names are
// trimmed and currency codes are normalized to uppercase; validation against
// the full ISO 4217 table belongs to T2.5.
func (s *Store) CreateOrganization(ctx context.Context, name, currency string) (OrgID, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("organization name is required")
	}
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if !validCurrencyCode(currency) {
		return "", fmt.Errorf("currency must be a three-letter ISO 4217 code, got %q", currency)
	}

	var id string
	if err := s.pool.QueryRow(ctx,
		`INSERT INTO organization (name, currency) VALUES ($1, $2) RETURNING id::text`,
		name, currency,
	).Scan(&id); err != nil {
		return "", fmt.Errorf("create organization: %w", err)
	}
	return OrgID(id), nil
}

// CreateAPIKey creates a key for orgID and returns it with the only copy of the
// full token. The token must be shown once and not stored; only its prefix and
// the SHA-256 hash of its secret are persisted.
func (s *Store) CreateAPIKey(ctx context.Context, orgID OrgID) (APIKey, string, error) {
	orgUUID, err := parseUUID(string(orgID))
	if err != nil {
		return APIKey{}, "", fmt.Errorf("organization id: %w", err)
	}
	token, prefix, hash := newAPIKey()

	var key APIKey
	var storedOrgID string
	err = s.pool.QueryRow(ctx, `
		INSERT INTO api_key (organization_id, prefix, secret_hash)
		VALUES ($1, $2, $3)
		RETURNING id::text, organization_id::text, prefix, created_at`,
		orgUUID, prefix, hash[:],
	).Scan(&key.ID, &storedOrgID, &key.Prefix, &key.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			switch {
			case pgErr.Code == "23503":
				return APIKey{}, "", ErrOrganizationNotFound
			case pgErr.Code == "23505" && pgErr.ConstraintName == "api_key_prefix_unique":
				return APIKey{}, "", errors.New("API key prefix collision; retry")
			}
		}
		return APIKey{}, "", fmt.Errorf("create API key: %w", err)
	}
	key.OrganizationID = OrgID(storedOrgID)
	return key, token, nil
}

// RevokeAPIKey marks a key as revoked without changing its original
// revocation time. It is scoped by organization and idempotent: revoking an
// already revoked key succeeds, while another organization's key is not found.
func (s *Store) RevokeAPIKey(ctx context.Context, orgID OrgID, keyID string) error {
	orgUUID, err := parseUUID(string(orgID))
	if err != nil {
		return fmt.Errorf("organization id: %w", err)
	}
	keyUUID, err := parseUUID(keyID)
	if err != nil {
		return fmt.Errorf("API key id: %w", err)
	}

	tag, err := s.pool.Exec(ctx,
		`UPDATE api_key SET revoked_at = COALESCE(revoked_at, now())
		 WHERE organization_id = $1 AND id = $2`,
		orgUUID, keyUUID,
	)
	if err != nil {
		return fmt.Errorf("revoke API key: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrAPIKeyNotFound
	}
	return nil
}

func validCurrencyCode(currency string) bool {
	if len(currency) != 3 {
		return false
	}
	for _, r := range currency {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

func parseUUID(value string) (pgtype.UUID, error) {
	value = strings.TrimSpace(value)
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return pgtype.UUID{}, ErrInvalidUUID
	}
	raw, err := hex.DecodeString(value[0:8] + value[9:13] + value[14:18] + value[19:23] + value[24:36])
	if err != nil {
		return pgtype.UUID{}, ErrInvalidUUID
	}
	var id pgtype.UUID
	copy(id.Bytes[:], raw)
	id.Valid = true
	return id, nil
}
