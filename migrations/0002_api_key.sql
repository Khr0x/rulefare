-- An API key belongs to exactly one organization. Only the public prefix and
-- the SHA-256 of the secret are stored; the secret is shown once at creation.
-- The composite primary key keeps organization_id in the key, so every lookup
-- is naturally scoped by organization.
CREATE TABLE api_key (
    id              UUID NOT NULL DEFAULT gen_random_uuid(),
    organization_id UUID NOT NULL REFERENCES organization (id) ON DELETE CASCADE,
    prefix          TEXT NOT NULL,
    secret_hash     BYTEA NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at      TIMESTAMPTZ,

    PRIMARY KEY (organization_id, id),
    CONSTRAINT api_key_prefix_unique UNIQUE (prefix),
    CONSTRAINT api_key_prefix_format CHECK (prefix ~ '^[a-z0-9]{8}$'),
    CONSTRAINT api_key_secret_hash_sha256 CHECK (octet_length(secret_hash) = 32),
    CONSTRAINT api_key_revoked_at_valid CHECK (revoked_at IS NULL OR revoked_at >= created_at)
);
