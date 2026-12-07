package postgres_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Khr0x/rulefare/internal/postgres"
	"github.com/Khr0x/rulefare/internal/postgres/pgtest"
	"github.com/Khr0x/rulefare/migrations"
)

// TestEmbeddedMigrationsApplyFromScratch covers the real schema, not the
// synthetic files used by the migrator tests. The second run must be a no-op.
func TestEmbeddedMigrationsApplyFromScratch(t *testing.T) {
	pool := pgtest.Schema(t)
	ctx := context.Background()

	applied, err := postgres.Migrate(ctx, pool, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(applied, []int64{1, 2}) {
		t.Fatalf("first run applied %v, want [1 2]", applied)
	}

	applied, err = postgres.Migrate(ctx, pool, migrations.FS)
	if err != nil || len(applied) != 0 {
		t.Fatalf("second run applied %v, err %v; want nothing", applied, err)
	}
	if pending, err := postgres.Pending(ctx, pool, migrations.FS); err != nil || pending != 0 {
		t.Fatalf("pending = %d, err %v; want 0", pending, err)
	}
}

// TestBusinessTablesHaveOrganizationID is the schema guard for multi-tenancy.
// Every business table must carry a NOT NULL organization_id so isolation does
// not depend on remembering it in each query. Only the tenant registry itself
// and the migration history are exempt. F3+ tables are covered automatically.
func TestBusinessTablesHaveOrganizationID(t *testing.T) {
	pool := pgtest.Schema(t)
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}

	var inspected bool
	if err := pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = current_schema()
			  AND table_name = 'api_key'
			  AND column_name = 'organization_id'
			  AND is_nullable = 'NO'
		)`).Scan(&inspected); err != nil {
		t.Fatal(err)
	}
	if !inspected {
		t.Fatal("api_key has no NOT NULL organization_id; the schema guard would pass vacuously")
	}

	missing := func() []string {
		rows, err := pool.Query(ctx, `
			SELECT t.table_name
			FROM information_schema.tables t
			WHERE t.table_schema = current_schema()
			  AND t.table_type = 'BASE TABLE'
			  AND t.table_name NOT IN ('organization', 'schema_migrations')
			  AND NOT EXISTS (
				SELECT 1 FROM information_schema.columns c
				WHERE c.table_schema = t.table_schema
				  AND c.table_name = t.table_name
				  AND c.column_name = 'organization_id'
				  AND c.is_nullable = 'NO'
			  )
			ORDER BY t.table_name`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()

		var tables []string
		for rows.Next() {
			var table string
			if err := rows.Scan(&table); err != nil {
				t.Fatal(err)
			}
			tables = append(tables, table)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return tables
	}

	if got := missing(); len(got) != 0 {
		t.Fatalf("business tables without a NOT NULL organization_id: %v", got)
	}

	// Prove the guard fails for a new unscoped business table.
	if _, err := pool.Exec(ctx, `CREATE TABLE unscoped_resource (id UUID PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if got := missing(); !slices.Equal(got, []string{"unscoped_resource"}) {
		t.Fatalf("guard found %v, want [unscoped_resource]", got)
	}
}

// TestSchemaHasNoFloatingPointColumns is the database half of the anti-float
// guard. Money is stored as BIGINT minor units, so no column may resolve to
// REAL or DOUBLE PRECISION, including arrays, domains, composites and ranges.
// information_schema reports domain elements as USER-DEFINED, so the check
// follows pg_type domain, array, composite and range links to the base type.
// UNION (not UNION ALL) makes the recursion cycle-safe without an arbitrary
// depth limit, and the final filter compares built-in type OIDs so a user type
// named float4 is not a false positive.
func TestSchemaHasNoFloatingPointColumns(t *testing.T) {
	pool := pgtest.Schema(t)
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}

	floating := func() []string {
		rows, err := pool.Query(ctx, `
			WITH RECURSIVE column_types AS (
				SELECT a.attrelid, a.attnum, a.attname, a.atttypid AS typid
				FROM pg_catalog.pg_attribute a
				JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
				JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = current_schema()
				  AND c.relkind IN ('r', 'p', 'f', 'm')
				  AND a.attnum > 0
				  AND NOT a.attisdropped
				UNION
				SELECT ct.attrelid, ct.attnum, ct.attname, next.typid
				FROM column_types ct
				JOIN pg_catalog.pg_type t ON t.oid = ct.typid
				CROSS JOIN LATERAL (
					SELECT t.typbasetype AS typid
					WHERE t.typtype = 'd' AND t.typbasetype <> 0
					UNION ALL
					SELECT t.typelem
					WHERE t.typelem <> 0 AND t.typcategory = 'A'
					UNION ALL
					SELECT a.atttypid
					FROM pg_catalog.pg_attribute a
					WHERE t.typtype = 'c'
					  AND a.attrelid = t.typrelid
					  AND a.attnum > 0
					  AND NOT a.attisdropped
					UNION ALL
					SELECT r.rngsubtype
					FROM pg_catalog.pg_range r
					WHERE r.rngtypid = t.oid OR r.rngmultitypid = t.oid
				) next
			)
			SELECT DISTINCT c.relname || '.' || ct.attname || ' ' ||
			       CASE t.typname WHEN 'float4' THEN 'real' ELSE 'double precision' END
			FROM column_types ct
			JOIN pg_catalog.pg_class c ON c.oid = ct.attrelid
			JOIN pg_catalog.pg_type t ON t.oid = ct.typid
			WHERE t.oid IN ('pg_catalog.float4'::regtype, 'pg_catalog.float8'::regtype)
			ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()

		var columns []string
		for rows.Next() {
			var column string
			if err := rows.Scan(&column); err != nil {
				t.Fatal(err)
			}
			columns = append(columns, column)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return columns
	}

	// The guard must not pass vacuously before the migrations add columns.
	var total int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_schema = current_schema()`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total == 0 {
		t.Fatal("schema has no columns; the anti-float guard would pass vacuously")
	}

	if got := floating(); len(got) != 0 {
		t.Fatalf("schema has floating-point columns: %v", got)
	}

	// Prove the guard fails for scalars, arrays, domains, composites and ranges.
	if _, err := pool.Exec(ctx, `
		CREATE DOMAIN rate_real AS REAL;
		CREATE DOMAIN rate_real_alias AS rate_real;
		CREATE DOMAIN rate_array AS REAL[];
		CREATE TYPE rate_pair AS (base REAL, quote INTEGER);
		CREATE TYPE rate_span AS RANGE (subtype = REAL);
		CREATE TABLE floating_point_probe (
			amount        DOUBLE PRECISION,
			amounts       DOUBLE PRECISION[],
			array_domain  rate_array,
			composite     rate_pair,
			direct_domain rate_real,
			domain_arrays rate_real_alias[],
			ratio         REAL,
			ratios        REAL[],
			span          rate_span,
			spans         rate_span_multirange
		);
		DO $$
		DECLARE s text := current_schema();
		BEGIN
			EXECUTE format('CREATE TYPE %I.float4 AS ENUM (''activo'')', s);
			EXECUTE format('ALTER TABLE floating_point_probe ADD COLUMN choice %I.float4', s);
			EXECUTE format('CREATE DOMAIN %I.d0 AS REAL', s);
			FOR i IN 1..20 LOOP
				EXECUTE format('CREATE DOMAIN %I.d%s AS %I.d%s', s, i, s, i-1);
			END LOOP;
			EXECUTE format('ALTER TABLE floating_point_probe ADD COLUMN deep_domain %I.d20', s);
		END $$`); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"floating_point_probe.amount double precision",
		"floating_point_probe.amounts double precision",
		"floating_point_probe.array_domain real",
		"floating_point_probe.composite real",
		"floating_point_probe.deep_domain real",
		"floating_point_probe.direct_domain real",
		"floating_point_probe.domain_arrays real",
		"floating_point_probe.ratio real",
		"floating_point_probe.ratios real",
		"floating_point_probe.span real",
		"floating_point_probe.spans real",
	}
	if got := floating(); !slices.Equal(got, want) {
		t.Fatalf("anti-float guard found %v, want %v", got, want)
	}
}

func TestOrganizationAndAPIKeySchema(t *testing.T) {
	pool := pgtest.Schema(t)
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}

	var orgID string
	if err := pool.QueryRow(ctx,
		`INSERT INTO organization (name, currency) VALUES ('Horizonte Demo', 'MXN') RETURNING id::text`,
	).Scan(&orgID); err != nil {
		t.Fatalf("insert organization: %v", err)
	}
	if orgID == "" {
		t.Fatal("organization id was not generated")
	}

	var otherOrgID string
	if err := pool.QueryRow(ctx,
		`INSERT INTO organization (name, currency) VALUES ('Ruta Clara Demo', 'USD') RETURNING id::text`,
	).Scan(&otherOrgID); err != nil {
		t.Fatalf("insert second organization: %v", err)
	}

	var keyID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO api_key (organization_id, prefix, secret_hash)
		VALUES ($1::uuid, 'a1b2c3d4', decode(repeat('ab', 32), 'hex'))
		RETURNING id::text`, orgID,
	).Scan(&keyID); err != nil {
		t.Fatalf("insert api key: %v", err)
	}

	var createdAt time.Time
	var revoked bool
	if err := pool.QueryRow(ctx,
		`SELECT created_at, revoked_at IS NOT NULL FROM api_key WHERE organization_id = $1::uuid AND id = $2::uuid`,
		orgID, keyID,
	).Scan(&createdAt, &revoked); err != nil {
		t.Fatalf("read api key defaults: %v", err)
	}
	if createdAt.IsZero() || revoked {
		t.Fatalf("created_at = %v, revoked = %v; want a creation timestamp and no revocation", createdAt, revoked)
	}

	rejected := []struct {
		name string
		sql  string
		args []any
	}{
		{
			name: "blank organization name",
			sql:  `INSERT INTO organization (name, currency) VALUES ('   ', 'MXN')`,
		},
		{
			name: "lowercase currency",
			sql:  `INSERT INTO organization (name, currency) VALUES ('Agencia', 'mxn')`,
		},
		{
			name: "currency with wrong length",
			sql:  `INSERT INTO organization (name, currency) VALUES ('Agencia', 'MX')`,
		},
		{
			name: "unknown organization",
			sql: `INSERT INTO api_key (organization_id, prefix, secret_hash)
			      VALUES (gen_random_uuid(), 'deadbeef', decode(repeat('ab', 32), 'hex'))`,
		},
		{
			name: "uppercase prefix",
			sql:  `INSERT INTO api_key (organization_id, prefix, secret_hash) VALUES ($1::uuid, 'A1B2C3D4', decode(repeat('ab', 32), 'hex'))`,
			args: []any{orgID},
		},
		{
			name: "prefix with wrong length",
			sql:  `INSERT INTO api_key (organization_id, prefix, secret_hash) VALUES ($1::uuid, 'short', decode(repeat('ab', 32), 'hex'))`,
			args: []any{orgID},
		},
		{
			name: "secret hash with wrong length",
			sql:  `INSERT INTO api_key (organization_id, prefix, secret_hash) VALUES ($1::uuid, 'deadbeef', decode('ab', 'hex'))`,
			args: []any{orgID},
		},
		{
			name: "prefix reused across organizations",
			sql:  `INSERT INTO api_key (organization_id, prefix, secret_hash) VALUES ($1::uuid, 'a1b2c3d4', decode(repeat('ab', 32), 'hex'))`,
			args: []any{otherOrgID},
		},
		{
			name: "revoked before creation",
			sql: `INSERT INTO api_key (organization_id, prefix, secret_hash, created_at, revoked_at)
			      VALUES ($1::uuid, 'deadbeef', decode(repeat('ab', 32), 'hex'),
			              '2026-01-02T00:00:00Z', '2026-01-01T00:00:00Z')`,
			args: []any{orgID},
		},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.Exec(ctx, tc.sql, tc.args...); err == nil {
				t.Fatal("insert succeeded; want a constraint violation")
			}
		})
	}

	if _, err := pool.Exec(ctx,
		`UPDATE api_key SET revoked_at = created_at - interval '1 second' WHERE organization_id = $1::uuid AND id = $2::uuid`,
		orgID, keyID,
	); err == nil {
		t.Fatal("revoking before creation succeeded; want a constraint violation")
	}
	if _, err := pool.Exec(ctx,
		`UPDATE api_key SET revoked_at = now() WHERE organization_id = $1::uuid AND id = $2::uuid`,
		orgID, keyID,
	); err != nil {
		t.Fatalf("revoke api key: %v", err)
	}

	if _, err := pool.Exec(ctx, `DELETE FROM organization WHERE id = $1::uuid`, orgID); err != nil {
		t.Fatalf("delete organization: %v", err)
	}
	var remaining int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM api_key WHERE organization_id = $1::uuid`, orgID,
	).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("api keys after organization delete = %d, err %v; want 0", remaining, err)
	}
}
