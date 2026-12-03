package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Khr0x/rulefare/internal/postgres"
	"github.com/Khr0x/rulefare/internal/postgres/pgtest"
	"github.com/Khr0x/rulefare/migrations"
)

func TestBootstrapLifecycle(t *testing.T) {
	ctx := context.Background()
	url := pgtest.SchemaURL(t)
	pool, err := postgres.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := postgres.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}

	getenv := func(key string) string {
		if key == "RULEFARE_DATABASE_URL" {
			return url
		}
		return ""
	}
	run := func(args ...string) (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := bootstrap(ctx, args, getenv, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	code, stdout, stderr := run("orgs", "create", "--name", "  Horizonte Demo  ", "--currency", "mxn")
	if code != 0 || stderr != "" {
		t.Fatalf("orgs create: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	orgID := outputField(t, stdout, "organization_id")
	var name, currency string
	if err := pool.QueryRow(ctx,
		`SELECT name, currency FROM organization WHERE id = $1::uuid`, orgID,
	).Scan(&name, &currency); err != nil {
		t.Fatal(err)
	}
	if name != "Horizonte Demo" || currency != "MXN" {
		t.Fatalf("organization = (%q, %q); want trimmed name and uppercase currency", name, currency)
	}

	code, stdout, stderr = run("apikeys", "create", "--org", orgID)
	if code != 0 || stderr != "" {
		t.Fatalf("apikeys create: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	keyID := outputField(t, stdout, "api_key_id")
	token := outputField(t, stdout, "api_key")
	if strings.Count(stdout, token) != 1 {
		t.Fatalf("full API key appears %d times in stdout; want exactly once", strings.Count(stdout, token))
	}
	parts := strings.Split(token, "_")
	if len(parts) != 3 || parts[0] != "rf" {
		t.Fatalf("token %q does not match rf_<prefix>_<secret>", token)
	}
	prefix, secret := parts[1], parts[2]
	var storedPrefix string
	var storedHash []byte
	if err := pool.QueryRow(ctx,
		`SELECT prefix, secret_hash FROM api_key WHERE organization_id = $1::uuid AND id = $2::uuid`,
		orgID, keyID,
	).Scan(&storedPrefix, &storedHash); err != nil {
		t.Fatal(err)
	}
	wantHash := sha256.Sum256([]byte(secret))
	if storedPrefix != prefix || !bytes.Equal(storedHash, wantHash[:]) {
		t.Fatalf("stored prefix/hash do not match the generated token")
	}

	malformedID := strings.ReplaceAll(keyID, "-", "_")
	code, stdout, stderr = run("apikeys", "revoke", "--org", orgID, "--id", malformedID)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "API key id: must be a UUID") {
		t.Fatalf("malformed key id: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	var revoked bool
	if err := pool.QueryRow(ctx,
		`SELECT revoked_at IS NOT NULL FROM api_key WHERE organization_id = $1::uuid AND id = $2::uuid`,
		orgID, keyID,
	).Scan(&revoked); err != nil {
		t.Fatal(err)
	}
	if revoked {
		t.Fatal("a malformed UUID revoked the key")
	}

	code, stdout, stderr = run("apikeys", "revoke", "--org", orgID, "--id", keyID)
	if code != 0 || stderr != "" || !strings.Contains(stdout, keyID) {
		t.Fatalf("apikeys revoke: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	var firstRevoked time.Time
	if err := pool.QueryRow(ctx,
		`SELECT revoked_at FROM api_key WHERE organization_id = $1::uuid AND id = $2::uuid`,
		orgID, keyID,
	).Scan(&firstRevoked); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = run("apikeys", "revoke", "--org", orgID, "--id", keyID)
	if code != 0 || stderr != "" {
		t.Fatalf("idempotent revoke: code %d, stderr %q", code, stderr)
	}
	var secondRevoked time.Time
	if err := pool.QueryRow(ctx,
		`SELECT revoked_at FROM api_key WHERE organization_id = $1::uuid AND id = $2::uuid`,
		orgID, keyID,
	).Scan(&secondRevoked); err != nil {
		t.Fatal(err)
	}
	if !secondRevoked.Equal(firstRevoked) {
		t.Fatalf("revoke changed revoked_at from %v to %v", firstRevoked, secondRevoked)
	}

	code, stdout, stderr = run("orgs", "create", "--name", "Ruta Clara Demo", "--currency", "USD")
	if code != 0 || stderr != "" {
		t.Fatalf("second orgs create: code %d, stderr %q", code, stderr)
	}
	otherOrgID := outputField(t, stdout, "organization_id")
	code, stdout, stderr = run("apikeys", "create", "--org", otherOrgID)
	if code != 0 || stderr != "" {
		t.Fatalf("second apikeys create: code %d, stderr %q", code, stderr)
	}
	otherKeyID := outputField(t, stdout, "api_key_id")

	code, _, stderr = run("apikeys", "revoke", "--org", orgID, "--id", otherKeyID)
	if code != 1 || !strings.Contains(stderr, "API key not found") {
		t.Fatalf("cross-organization revoke: code %d, stderr %q; want not found", code, stderr)
	}
	var otherRevoked bool
	if err := pool.QueryRow(ctx,
		`SELECT revoked_at IS NOT NULL FROM api_key WHERE organization_id = $1::uuid AND id = $2::uuid`,
		otherOrgID, otherKeyID,
	).Scan(&otherRevoked); err != nil {
		t.Fatal(err)
	}
	if otherRevoked {
		t.Fatal("cross-organization revoke changed the other organization's key")
	}

	code, stdout, stderr = run("apikeys", "create", "--org", "00000000-0000-0000-0000-000000000000")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "organization not found") {
		t.Fatalf("unknown organization: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, _, stderr = run("apikeys", "revoke", "--org", orgID, "--id", "not-a-uuid")
	if code != 1 || !strings.Contains(stderr, "API key id: must be a UUID") {
		t.Fatalf("invalid key id: code %d, stderr %q", code, stderr)
	}
	code, _, stderr = run("apikeys", "revoke", "--org", orgID, "--id", "00000000-0000-0000-0000-000000000000")
	if code != 1 || !strings.Contains(stderr, "API key not found") {
		t.Fatalf("missing key: code %d, stderr %q", code, stderr)
	}
}

func TestBootstrapRevokesKeyWhenOutputFails(t *testing.T) {
	ctx := context.Background()
	url := pgtest.SchemaURL(t)
	pool, err := postgres.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := postgres.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	getenv := func(key string) string {
		if key == "RULEFARE_DATABASE_URL" {
			return url
		}
		return ""
	}

	var stdout, stderr bytes.Buffer
	code := bootstrap(ctx, []string{"orgs", "create", "--name", "Output Failure", "--currency", "MXN"}, getenv, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("orgs create: code %d, stderr %q", code, stderr.String())
	}
	orgID := outputField(t, stdout.String(), "organization_id")

	var writeErr bytes.Buffer
	code = bootstrap(ctx, []string{"apikeys", "create", "--org", orgID}, getenv, brokenWriter{}, &writeErr)
	if code != 1 {
		t.Fatalf("apikeys create with a failing writer = %d, want 1", code)
	}
	var keyID string
	var revoked bool
	if err := pool.QueryRow(ctx,
		`SELECT id::text, revoked_at IS NOT NULL FROM api_key WHERE organization_id = $1::uuid`,
		orgID,
	).Scan(&keyID, &revoked); err != nil {
		t.Fatal(err)
	}
	if !revoked {
		t.Fatal("failed output left the API key active")
	}
	if !strings.Contains(writeErr.String(), keyID) || !strings.Contains(writeErr.String(), "was revoked") {
		t.Fatalf("stderr does not report the revoked key ID: %q", writeErr.String())
	}
	if strings.Contains(writeErr.String(), "rf_") || strings.Contains(writeErr.String(), "api_key: ") {
		t.Fatalf("stderr leaks the secret: %q", writeErr.String())
	}
}

func TestBootstrapRevokesKeyOnBrokenPipe(t *testing.T) {
	ctx := context.Background()
	url := pgtest.SchemaURL(t)
	pool, err := postgres.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := postgres.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	getenv := func(key string) string {
		if key == "RULEFARE_DATABASE_URL" {
			return url
		}
		return ""
	}
	code := bootstrap(ctx, []string{"orgs", "create", "--name", "Broken Pipe", "--currency", "MXN"}, getenv, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("orgs create: code %d, stderr %q", code, stderr.String())
	}
	orgID := outputField(t, stdout.String(), "organization_id")

	binary := filepath.Join(t.TempDir(), "rulefare")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build rulefare: %v\n%s", err, out)
	}
	t.Setenv("RULEFARE_DATABASE_URL", url)
	cmd := exec.Command(binary, "apikeys", "create", "--org", orgID)
	var childErr bytes.Buffer
	cmd.Stderr = &childErr
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Closing the read end makes the child's write hit a broken pipe. The
	// command must turn that into EPIPE, revoke the key, and report its ID.
	if err := stdoutPipe.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("child exited successfully after its stdout pipe closed")
	}

	var keyID string
	var revoked bool
	if err := pool.QueryRow(ctx,
		`SELECT id::text, revoked_at IS NOT NULL FROM api_key WHERE organization_id = $1::uuid`,
		orgID,
	).Scan(&keyID, &revoked); err != nil {
		t.Fatal(err)
	}
	if !revoked {
		t.Fatal("broken stdout pipe left the API key active")
	}
	if !strings.Contains(childErr.String(), keyID) || !strings.Contains(childErr.String(), "was revoked") {
		t.Fatalf("stderr does not report the revoked key ID: %q", childErr.String())
	}
	if strings.Contains(childErr.String(), "rf_") || strings.Contains(childErr.String(), "api_key: ") {
		t.Fatalf("stderr leaks the secret: %q", childErr.String())
	}
}

func TestBootstrapUsage(t *testing.T) {
	getenv := func(string) string { return "" }
	for _, args := range [][]string{
		nil,
		{"orgs"},
		{"orgs", "create"},
		{"apikeys"},
		{"apikeys", "create"},
		{"apikeys", "revoke", "--org", "x"},
		{"apikeys", "unknown"},
	} {
		var stdout, stderr bytes.Buffer
		if code := bootstrap(context.Background(), args, getenv, &stdout, &stderr); code != 2 {
			t.Fatalf("%v: code %d, want 2", args, code)
		}
		if stderr.Len() == 0 {
			t.Fatalf("%v: expected a usage diagnostic", args)
		}
	}

	var stdout, stderr bytes.Buffer
	code := bootstrap(context.Background(),
		[]string{"orgs", "create", "--name", "Agencia", "--currency", "MXN"},
		getenv, &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "RULEFARE_DATABASE_URL is required") {
		t.Fatalf("missing database URL: code %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}

func TestBootstrapHelp(t *testing.T) {
	for _, args := range [][]string{
		{"orgs", "--help"},
		{"apikeys", "--help"},
		{"orgs", "create", "--help"},
		{"apikeys", "create", "--help"},
		{"apikeys", "revoke", "--help"},
	} {
		code, stdout, stderr := invoke(args...)
		if code != 0 || stdout == "" || stderr != "" {
			t.Fatalf("%v: code %d, stdout %q, stderr %q; want help on stdout", args, code, stdout, stderr)
		}
	}
}

func outputField(t *testing.T, output, name string) string {
	t.Helper()
	prefix := name + ": "
	for _, line := range strings.Split(output, "\n") {
		if value, ok := strings.CutPrefix(line, prefix); ok {
			return value
		}
	}
	t.Fatalf("%q not found in output %q", name, output)
	return ""
}
