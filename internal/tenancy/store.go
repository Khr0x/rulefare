package tenancy

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Khr0x/rulefare/internal/postgres"
)

// OrgID identifies one organization. It comes from the authenticated API key
// in HTTP handlers, never from request input.
type OrgID string

// Organization is the persisted profile of one tenant.
type Organization struct {
	ID        OrgID
	Name      string
	Currency  string
	CreatedAt time.Time
}

// OrganizationUpdate carries the fields to change. Nil fields keep their
// current value.
type OrganizationUpdate struct {
	Name     *string
	Currency *string
}

// APIKey is the public, persisted part of an API key. The full token is never
// stored and is returned only once by CreateAPIKey.
type APIKey struct {
	ID             string
	OrganizationID OrgID
	Prefix         string
	CreatedAt      time.Time
	RevokedAt      *time.Time
}

var (
	// ErrInvalidUUID reports an ID that cannot be a PostgreSQL UUID.
	ErrInvalidUUID = errors.New("must be a UUID")
	// ErrInvalidOrganization reports an invalid organization field. Its
	// message is safe to show to the caller.
	ErrInvalidOrganization = errors.New("invalid organization")
	// ErrOrganizationNotFound reports a missing organization.
	ErrOrganizationNotFound = errors.New("organization not found")
	// ErrAPIKeyNotFound reports a key that does not exist in that organization.
	ErrAPIKeyNotFound = errors.New("API key not found")
)

// Store reads and writes tenancy data through the PostgreSQL adapter.
type Store struct {
	db *postgres.DB
}

// NewStore wraps db. The caller owns the underlying pool.
func NewStore(db *postgres.DB) *Store {
	return &Store{db: db}
}

// CreateOrganization inserts an organization and returns its ID. Names are
// trimmed and currency codes are normalized to uppercase; validation against
// the full ISO 4217 table belongs to T2.5.
func (s *Store) CreateOrganization(ctx context.Context, name, currency string) (OrgID, error) {
	name, err := normalizeOrganizationName(name)
	if err != nil {
		return "", err
	}
	currency, err = normalizeCurrency(currency)
	if err != nil {
		return "", err
	}

	var id string
	if err := s.db.QueryRow(ctx,
		`INSERT INTO organization (name, currency) VALUES ($1, $2) RETURNING id::text`,
		name, currency,
	).Scan(&id); err != nil {
		return "", fmt.Errorf("create organization: %w", err)
	}
	return OrgID(id), nil
}

// GetOrganization returns the organization identified by orgID. The ID always
// comes from the authenticated credential, never from request input.
func (s *Store) GetOrganization(ctx context.Context, orgID OrgID) (Organization, error) {
	orgUUID, err := parseUUID(string(orgID))
	if err != nil {
		return Organization{}, fmt.Errorf("organization id: %w", err)
	}

	var org Organization
	var id string
	err = s.db.QueryRow(ctx, `
		SELECT id::text, name, currency, created_at
		FROM organization
		WHERE id = $1::uuid`,
		orgUUID,
	).Scan(&id, &org.Name, &org.Currency, &org.CreatedAt)
	if err != nil {
		if postgres.IsNoRows(err) {
			return Organization{}, ErrOrganizationNotFound
		}
		return Organization{}, fmt.Errorf("get organization: %w", err)
	}
	org.ID = OrgID(id)
	return org, nil
}

// UpdateOrganization updates the fields present in update for orgID and
// returns the stored row. The ID is always scoped by the authenticated
// organization.
func (s *Store) UpdateOrganization(ctx context.Context, orgID OrgID, update OrganizationUpdate) (Organization, error) {
	orgUUID, err := parseUUID(string(orgID))
	if err != nil {
		return Organization{}, fmt.Errorf("organization id: %w", err)
	}
	if update.Name == nil && update.Currency == nil {
		return Organization{}, fmt.Errorf("%w: no fields to update", ErrInvalidOrganization)
	}

	var name, currency *string
	if update.Name != nil {
		value, err := normalizeOrganizationName(*update.Name)
		if err != nil {
			return Organization{}, err
		}
		name = &value
	}
	if update.Currency != nil {
		value, err := normalizeCurrency(*update.Currency)
		if err != nil {
			return Organization{}, err
		}
		currency = &value
	}

	var org Organization
	var id string
	err = s.db.QueryRow(ctx, `
		UPDATE organization
		SET name = COALESCE($2, name), currency = COALESCE($3, currency)
		WHERE id = $1::uuid
		RETURNING id::text, name, currency, created_at`,
		orgUUID, name, currency,
	).Scan(&id, &org.Name, &org.Currency, &org.CreatedAt)
	if err != nil {
		if postgres.IsNoRows(err) {
			return Organization{}, ErrOrganizationNotFound
		}
		return Organization{}, fmt.Errorf("update organization: %w", err)
	}
	org.ID = OrgID(id)
	return org, nil
}

// ListAPIKeys returns every key of orgID, including revoked keys, ordered by
// creation time. Hashes and secrets are never part of the result.
func (s *Store) ListAPIKeys(ctx context.Context, orgID OrgID) ([]APIKey, error) {
	orgUUID, err := parseUUID(string(orgID))
	if err != nil {
		return nil, fmt.Errorf("organization id: %w", err)
	}

	rows, err := s.db.Query(ctx, `
		SELECT id::text, organization_id::text, prefix, created_at, revoked_at
		FROM api_key
		WHERE organization_id = $1::uuid
		ORDER BY created_at, id`,
		orgUUID,
	)
	if err != nil {
		return nil, fmt.Errorf("list API keys: %w", err)
	}
	defer rows.Close()

	keys := make([]APIKey, 0)
	for rows.Next() {
		var key APIKey
		var storedOrgID string
		var revokedAt sql.NullTime
		if err := rows.Scan(&key.ID, &storedOrgID, &key.Prefix, &key.CreatedAt, &revokedAt); err != nil {
			return nil, fmt.Errorf("scan API key: %w", err)
		}
		key.OrganizationID = OrgID(storedOrgID)
		if revokedAt.Valid {
			key.RevokedAt = &revokedAt.Time
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list API keys: %w", err)
	}
	return keys, nil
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
	err = s.db.QueryRow(ctx, `
		INSERT INTO api_key (organization_id, prefix, secret_hash)
		VALUES ($1::uuid, $2, $3)
		RETURNING id::text, organization_id::text, prefix, created_at`,
		orgUUID, prefix, hash[:],
	).Scan(&key.ID, &storedOrgID, &key.Prefix, &key.CreatedAt)
	if err != nil {
		switch {
		case postgres.IsForeignKeyViolation(err):
			return APIKey{}, "", ErrOrganizationNotFound
		case postgres.IsUniqueViolation(err, "api_key_prefix_unique"):
			return APIKey{}, "", errors.New("API key prefix collision; retry")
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

	tag, err := s.db.Exec(ctx,
		`UPDATE api_key SET revoked_at = COALESCE(revoked_at, now())
		 WHERE organization_id = $1::uuid AND id = $2::uuid`,
		orgUUID, keyUUID,
	)
	if err != nil {
		return fmt.Errorf("revoke API key: %w", err)
	}
	if tag == 0 {
		return ErrAPIKeyNotFound
	}
	return nil
}

func normalizeOrganizationName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("%w: organization name is required", ErrInvalidOrganization)
	}
	if strings.ContainsRune(name, '\x00') {
		// PostgreSQL TEXT rejects NUL, so catch it as input validation
		// instead of surfacing a database error as a 500.
		return "", fmt.Errorf("%w: organization name must not contain NUL", ErrInvalidOrganization)
	}
	return name, nil
}

func normalizeCurrency(currency string) (string, error) {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if !validCurrencyCode(currency) {
		return "", fmt.Errorf("%w: currency must be a three-letter ISO 4217 code, got %q", ErrInvalidOrganization, currency)
	}
	return currency, nil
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

func parseUUID(value string) (string, error) {
	value = strings.TrimSpace(value)
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return "", ErrInvalidUUID
	}
	if _, err := hex.DecodeString(value[0:8] + value[9:13] + value[14:18] + value[19:23] + value[24:36]); err != nil {
		return "", ErrInvalidUUID
	}
	return strings.ToLower(value), nil
}
