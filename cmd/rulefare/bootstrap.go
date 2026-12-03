package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Khr0x/rulefare/internal/postgres"
	"github.com/Khr0x/rulefare/internal/tenancy"
)

const orgsUsageText = `Usage:
  rulefare orgs create --name NAME --currency CODE

Creates an organization and prints its ID. The currency is a three-letter
ISO 4217 code and is normalized to uppercase. The schema must already be
migrated; rulefare serve applies pending migrations at startup.
`

const apiKeysUsageText = `Usage:
  rulefare apikeys create --org ORG_ID
  rulefare apikeys revoke --org ORG_ID --id KEY_ID

create prints the full API key exactly once; only its prefix and SHA-256 hash
are stored. revoke is scoped by organization and is idempotent. The schema must
already be migrated; rulefare serve applies pending migrations at startup.
`

// bootstrap implements the CLI commands that seed organizations and API keys.
// They are kept out of `serve` so the HTTP process never needs an admin channel.
func bootstrap(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "orgs":
		return orgsCommand(ctx, args[1:], getenv, stdout, stderr)
	case "apikeys":
		return apiKeysCommand(ctx, args[1:], getenv, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown bootstrap command %q\n", args[0])
		fmt.Fprint(stderr, usage)
		return 2
	}
}

func orgsCommand(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "orgs requires a subcommand: create")
		fmt.Fprint(stderr, orgsUsageText)
		return 2
	}
	switch args[0] {
	case "create":
		return orgsCreate(ctx, args[1:], getenv, stdout, stderr)
	case "-h", "--help":
		fmt.Fprint(stdout, orgsUsageText)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown orgs subcommand %q\n", args[0])
		fmt.Fprint(stderr, orgsUsageText)
		return 2
	}
}

func orgsCreate(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("rulefare orgs create", flag.ContinueOnError)
	name := flags.String("name", "", "organization name (required)")
	currency := flags.String("currency", "", "ISO 4217 currency code (required)")
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), orgsUsageText)
		flags.PrintDefaults()
	}
	if proceed, code := parseBootstrapFlags(flags, args, stdout, stderr); !proceed {
		return code
	}
	if flags.NArg() != 0 || strings.TrimSpace(*name) == "" || strings.TrimSpace(*currency) == "" {
		fmt.Fprintln(stderr, "--name and --currency are required; no positional arguments are accepted")
		flags.Usage()
		return 2
	}

	store, closeStore, err := openStore(ctx, getenv)
	if err != nil {
		return fail(stderr, err)
	}
	defer closeStore()
	id, err := store.CreateOrganization(ctx, *name, *currency)
	if err != nil {
		return fail(stderr, err)
	}
	if _, err := fmt.Fprintf(stdout, "organization_id: %s\n", id); err != nil {
		return fail(stderr, err)
	}
	return 0
}

func apiKeysCommand(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "apikeys requires a subcommand: create or revoke")
		fmt.Fprint(stderr, apiKeysUsageText)
		return 2
	}
	switch args[0] {
	case "create":
		return apiKeysCreate(ctx, args[1:], getenv, stdout, stderr)
	case "revoke":
		return apiKeysRevoke(ctx, args[1:], getenv, stdout, stderr)
	case "-h", "--help":
		fmt.Fprint(stdout, apiKeysUsageText)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown apikeys subcommand %q\n", args[0])
		fmt.Fprint(stderr, apiKeysUsageText)
		return 2
	}
}

func apiKeysCreate(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("rulefare apikeys create", flag.ContinueOnError)
	orgID := flags.String("org", "", "organization UUID (required)")
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), apiKeysUsageText)
		flags.PrintDefaults()
	}
	if proceed, code := parseBootstrapFlags(flags, args, stdout, stderr); !proceed {
		return code
	}
	if flags.NArg() != 0 || strings.TrimSpace(*orgID) == "" {
		fmt.Fprintln(stderr, "--org is required; no positional arguments are accepted")
		flags.Usage()
		return 2
	}

	store, closeStore, err := openStore(ctx, getenv)
	if err != nil {
		return fail(stderr, err)
	}
	defer closeStore()
	key, token, err := store.CreateAPIKey(ctx, tenancy.OrgID(*orgID))
	if err != nil {
		return fail(stderr, err)
	}
	if _, err := fmt.Fprintf(stdout, "api_key_id: %s\napi_key: %s\n", key.ID, token); err != nil {
		// The key is active before its secret reaches the operator. Revoke it
		// with a fresh context even if the request was cancelled, so a failed
		// write cannot leave an unusable key active. If revocation also fails,
		// report the public ID so an operator can revoke it manually; never log
		// the secret.
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		revokeErr := store.RevokeAPIKey(cleanupCtx, tenancy.OrgID(*orgID), key.ID)
		if revokeErr != nil {
			fmt.Fprintf(stderr, "rulefare: write API key output: %v; revoke API key %s manually: %v\n", err, key.ID, revokeErr)
		} else {
			fmt.Fprintf(stderr, "rulefare: write API key output: %v; API key %s was revoked\n", err, key.ID)
		}
		return 1
	}
	return 0
}

func apiKeysRevoke(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("rulefare apikeys revoke", flag.ContinueOnError)
	orgID := flags.String("org", "", "organization UUID (required)")
	keyID := flags.String("id", "", "API key UUID (required)")
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), apiKeysUsageText)
		flags.PrintDefaults()
	}
	if proceed, code := parseBootstrapFlags(flags, args, stdout, stderr); !proceed {
		return code
	}
	if flags.NArg() != 0 || strings.TrimSpace(*orgID) == "" || strings.TrimSpace(*keyID) == "" {
		fmt.Fprintln(stderr, "--org and --id are required; no positional arguments are accepted")
		flags.Usage()
		return 2
	}

	store, closeStore, err := openStore(ctx, getenv)
	if err != nil {
		return fail(stderr, err)
	}
	defer closeStore()
	if err := store.RevokeAPIKey(ctx, tenancy.OrgID(*orgID), *keyID); err != nil {
		return fail(stderr, err)
	}
	if _, err := fmt.Fprintf(stdout, "revoked_api_key_id: %s\n", *keyID); err != nil {
		return fail(stderr, err)
	}
	return 0
}

// parseBootstrapFlags keeps help on stdout like the existing CLI. After a
// successful parse, usage errors go to stderr through flags.Usage.
func parseBootstrapFlags(flags *flag.FlagSet, args []string, stdout, stderr io.Writer) (bool, int) {
	var output bytes.Buffer
	flags.SetOutput(&output)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			if _, copyErr := io.Copy(stdout, &output); copyErr != nil {
				return false, fail(stderr, copyErr)
			}
			return false, 0
		}
		io.Copy(stderr, &output)
		return false, 2
	}
	flags.SetOutput(stderr)
	return true, 0
}

func openStore(ctx context.Context, getenv func(string) string) (*tenancy.Store, func(), error) {
	url := getenv("RULEFARE_DATABASE_URL")
	if url == "" {
		return nil, nil, errors.New("RULEFARE_DATABASE_URL is required")
	}
	pool, err := postgres.Open(ctx, url)
	if err != nil {
		return nil, nil, err
	}
	return tenancy.NewStore(postgres.NewDB(pool)), pool.Close, nil
}
