-- One organization per agency or consortium. v1 fixes a single operational
-- currency per organization; ISO 4217 validation with exponents lives in Go.
CREATE TABLE organization (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name       TEXT NOT NULL,
    currency   CHAR(3) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT organization_name_not_blank CHECK (btrim(name) <> ''),
    CONSTRAINT organization_currency_format CHECK (currency ~ '^[A-Z]{3}$')
);
