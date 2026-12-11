# Rulefare

**A platform in development for travel agencies and operators.**

Its first planned product is **Commission Cloud**. It will help finance teams compare the commissions they expect to collect with supplier deposits and explain any differences. [MVP scope](./propuesta/mvp/travel_commission_engine_alcance_v1.md)

The rules engine is available as a Go package and through the CLI. Given a set of commercial rules, the context of a transaction, and an effective date, it deterministically selects the applicable rule and returns a decision trace.

## Quick start

Run these commands from the repository root with Go 1.27.5 or later.

```sh
mkdir -p bin
go build -o bin/rulefare ./cmd/rulefare
./bin/rulefare rules validate \
  --schema engine/testdata/schema.json \
  --ruleset engine/testdata/ruleset.json
./bin/rulefare rules evaluate \
  --schema engine/testdata/schema.json \
  --ruleset engine/testdata/ruleset.json \
  --context engine/testdata/context.json \
  --layer operation \
  --at 2026-07-01T00:00:00Z
```

The example returns `MATCH`, selects `HOTELBEDS_MX`, and shows the rate `0.17` along with the trace. [CLI reference](#cli)

You can also run the HTTP server with PostgreSQL and apply migrations at startup. [Local Docker Compose stack](#local-docker-compose-stack)

## Current status

The rules engine and its CLI are implemented. The platform starts with PostgreSQL, applies organization and API key migrations, and exposes health probes. Commission amount calculations, the business API, the user interface, and reconciliation are on the roadmap. [MVP roadmap](./propuesta/mvp/roadmap.md)

| Area | Verified status |
|---|---|
| Contracts, validation, and CEL compilation | Implemented |
| Effective dates, scope, CEL evaluation, and `NO_MATCH` | Implemented |
| Ranking by specificity and priority | Ties block selection. IDs stabilize display order |
| `Layer`, `EffectiveAt`, and `Context` validation (T2.7) | Runs before any rule evaluation, with typed errors and input normalization |
| Deep copy of returned outcomes (T2.8) | Implemented and tested |
| Decision trace (T2.5) | Records specificity, tie-breaking, and sanitized CEL errors. Local tests cover stability and privacy |
| `rules validate` and `rules evaluate` (T3.1/T3.2) | Implemented and tested without external services |
| Concurrent evaluation (T3.3) | Dedicated determinism and isolation tests pass with `-race` |
| Fuzzing for rulesets, CEL, scopes, and contexts (T3.4) | Three targets with versioned seeds passed local campaigns and run briefly in CI |
| Benchmarks and profiling (T3.5/T3.6/T3.9) | Resource limits are active. The evaluation baseline regression was fixed, and the benchmark with distinct conditions was measured |
| API, CLI, error, and limit documentation (T3.8) | Contracts and examples were verified locally. [Package guide](./engine/README.md) |
| Idle CPU and I/O | Median idle CPU usage of 0.0027%. Zero file or network I/O across 4,100 observed evaluations. [Local system measurements](./propuesta/mvp/benchmarks/2026-09-22/system/README.md) |
| Runtime and payload limits (T3.9) | Implemented and measured. Resource exhaustion stops the entire evaluation and prevents fallback |
| Technical corpus (T1.6) | An independent finance-focused reviewer checked 32 cases using snapshots and reversed rule order. Acceptance of real-world rates is tracked separately. [Reviewed cases](./engine/testdata/README.md) |
| F2 platform | In progress. Includes `rulefare serve` with environment configuration and graceful shutdown (T1.1), an engine dependency boundary enforced by tests (T1.2), PostgreSQL with embedded migrations and an advisory lock (T1.3), structured logs, `X-Request-ID`, `traceparent`, and panic recovery (T1.4), `/healthz` and `/readyz` (T1.5), a distroless image and a local stack with `docker compose up --wait` (T1.6), `organization` and `api_key` migrations (T2.1), the `orgs` and `apikeys` bootstrap CLI (T2.2), API key authentication with `OrgID` in the request context (T2.3), and authenticated organization and API key endpoints with a reusable cross-tenant isolation suite and a schema guard (T2.4) |
| F1 verification | Build, tests, race detection, fuzzing, benchmarks, CPU and I/O measurements, and `govulncheck` completed. [F1 CI run](https://github.com/Khr0x/rulefare/actions/runs/35778045359), [measurement artifacts](https://github.com/Khr0x/rulefare/actions/runs/35778045359#artifacts) |

The engine, documentation, and CI workflow are versioned together. The technical acceptance of F1 is backed by the CI run for merge commit `09ff1e2`. [F1 technical acceptance](./propuesta/mvp/verificacion/2026-09-22/README.md#cierre-técnico-de-f1)

## Local verification

Use Go 1.27.5 or later and install `govulncheck` to run the vulnerability scan.

```sh
go build ./...
gofmt -l engine cmd
go test ./...
go test -race ./...
go vet ./...
govulncheck ./...
```

The F1 implementation plan records the engine's technical acceptance results. [F1 implementation plan](./propuesta/mvp/f1_motor_reglas_plan_implementacion.md#estado-verificado-al-2026-09-22)

## Fuzzing

`go test ./...` and `go test -race ./...` run the seeds in `engine/fuzz_test.go`. Run each target separately to generate new inputs.

```sh
go test ./engine -run '^$' -fuzz '^FuzzCompileRuleset$' -fuzztime=10s -parallel=2 -timeout=2m
go test ./engine -run '^$' -fuzz '^FuzzRuleCondition$' -fuzztime=10s -parallel=2 -timeout=2m
go test ./engine -run '^$' -fuzz '^FuzzEvaluateContext$' -fuzztime=10s -parallel=2 -timeout=2m
```

`FuzzCompileRuleset` starts from valid and invalid fixtures. It checks that compilation is deterministic, the inputs stay intact, and resolution is independent of rule order. `FuzzRuleCondition` varies CEL expressions and scopes independently of JSON generation. `FuzzEvaluateContext` exercises unexpected inputs and checks that statuses and errors stay consistent, traces are sanitized, and modifying returned results leaves later evaluations unchanged.

The fuzz harness caps inputs at 64 KiB to bound each campaign. Production uses the engine's T3.9 limits. CI runs each target for 10 seconds with two workers. Go saves reproducible failures to `engine/testdata/fuzz/` so they can be kept as regression cases. All three targets passed in CI for merge commit `09ff1e2`. [CI run](https://github.com/Khr0x/rulefare/actions/runs/35778045359)

## Performance

```sh
bash scripts/benchmark.sh bin/benchmarks-local
bash scripts/benchmark.sh bin/benchmarks-container --container
```

The benchmark runner measures throughput and allocations with 10, 100, and 10,000 candidate rules, compile performance with 10,000 rules, p95 and p99 latency with 100 candidates, and memory in a fresh process. It records metrics, the environment, the commit, the working tree status, and source hashes. Container mode runs Docker with 1 CPU and 512 MiB. Local mode sets `GOMAXPROCS` and Go's soft memory limit.

The September 22, 2026 baseline recorded p95 latency of **0.497 ms**, p99 latency of **0.643 ms**, and **47,598 B/op** for 100 candidates on Linux arm64. RSS after garbage collection with 10,000 rules was **136.7 MiB**. T3.6 profiling identified duplicate CEL programs. Reusing identical conditions cut RSS to **29.5 MiB**, with p95 and p99 latency of 0.409 and 0.435 ms. The second optimization removed unused functions from the evaluation tables and brought median RSS for the distinct-condition benchmark down to **86.4 MiB** from **145.3 MiB**. Final p95 and p99 latency was **0.417 and 0.434 ms**. The F1 CI run includes evidence for the 32-case technical corpus. Acceptance of real-world rates is tracked separately. [Baseline](./propuesta/mvp/benchmarks/2026-09-22/README.md), [T3.6 profiling](./propuesta/mvp/benchmarks/2026-09-22/t3.6/README.md), [distinct-condition optimization](./propuesta/mvp/benchmarks/2026-09-22/t3.6-unique/README.md), [CI run](https://github.com/Khr0x/rulefare/actions/runs/35778045359)

The initial T3.9 measurements showed that evaluation with 100 candidates increased from 127 to 206 µs. The subsequent optimization kept all safeguards active and brought the repeated-condition baseline to **19.8 µs**, **15,882 B/op**, and **143 allocations/op**, with p95 and p99 latency of **0.042 and 0.057 ms**. The benchmark with 100 distinct conditions recorded **124.1 µs**, and median RSS for distinct conditions remained **94.6 MiB**. The baseline regression was resolved. Performance depends on the mix of rules being evaluated. [Initial T3.9 measurements](./propuesta/mvp/benchmarks/2026-09-22/t3.9/README.md), [T3.9 optimization](./propuesta/mvp/benchmarks/2026-09-22/t3.9-optimization/README.md)

CI for merge commit `09ff1e2` ran the benchmarks and saved artifacts by commit SHA. Review the reports for budget compliance. Benchmark measurements depend on the platform, and the CI workflow records them without enforcing performance thresholds. [CI run](https://github.com/Khr0x/rulefare/actions/runs/35778045359)

## Repository layout

```text
cmd/rulefare/ CLI with rules, serve, healthcheck, orgs, and apikeys subcommands
internal/     F2 platform: configuration (platform), HTTP server (httpapi), PostgreSQL (postgres), and tenancy (tenancy)
migrations/   Versioned SQL schema embedded in the binary
scripts/      Local and container benchmark runner
engine/       Domain-agnostic rules engine in Go and CEL, with no I/O
propuesta/    Scope, roadmap, and target architecture
Dockerfile    Multi-stage image with a Go build stage and a distroless runtime
compose.yaml  Local app and PostgreSQL stack with health checks
.github/      GitHub Actions CI
```

## Go API

The `engine` package guide covers compilation and evaluation, schemas and rules, outcomes, ranking, decision traces, typed errors, and validation codes. It includes a complete Go example. [Package guide](./engine/README.md), [resource limits](./engine/LIMITS.md)

## CLI

`--context` accepts a JSON object whose top-level fields are the schema variables. `--at` is required and accepts RFC3339 timestamps with a time zone and optional fractional seconds.

| Command | stdout | stderr |
|---|---|---|
| `rules validate` | Human-readable report or a `ValidationReport` with `issues` when using `--json` | Usage, file read, or decoding errors |
| `rules evaluate` | JSON `Result` with outcome and trace, including `INVALID_INPUT`, `AMBIGUOUS_MATCH`, or `LIMIT_EXCEEDED` | JSON report for compilation or context validation failures. Diagnostics for resource limits, ambiguity, usage, or I/O errors |

The CLI writes a result to stdout only once it reaches `Evaluate`. Exit code `0` means success, including `NO_MATCH`. Code `1` means a file, JSON, compilation, evaluation, or write error. Code `2` means incorrect usage or a malformed `--at` value. `--help` and `-h` work at the root and for subcommands.

Each file can contain up to **8 MiB**, including whitespace, and must contain a single non-null JSON object. The decoder uses `DisallowUnknownFields` for struct fields and `UseNumber` to preserve integers. The engine validates context variables against the schema. The CLI rejects duplicate object keys at any depth, including case variants that would land on the same struct field, so a repeated field cannot silently override a value. Map keys such as context variables remain case-sensitive. The CLI also rejects extra JSON documents and trailing text. Decoding errors omit values from the file.

The `rules` commands run without external services or infrastructure setup and ignore `RULEFARE_*` environment variables.

### `rulefare serve`

This command binds the HTTP port, connects to PostgreSQL, applies pending migrations, and then starts serving requests. A database connection or migration failure exits with code `1` before serving requests. [Database migrations](./migrations/README.md)

Every `/v1` route requires `Authorization: Bearer <api_key>`. The organization always comes from the key: an `organization_id` in the query or in a `PATCH /v1/organization` body is ignored, and its presence is logged without the value. Path IDs identify the addressed resource. Missing, malformed, unknown, and revoked keys receive the same `401 application/problem+json`. Another organization's resource receives `404`, never `403`, so the API does not disclose that it exists. Create the first key with the bootstrap CLI.

| Route | Purpose | Response |
|---|---|---|
| `GET /healthz` | Liveness check for the process itself | `200 {"status":"ok"}` |
| `GET /readyz` | Readiness check for PostgreSQL connectivity, migration history integrity, and pending migrations, with a 2-second timeout | `200` with `"status":"ready"` or `503` with `"status":"not_ready"`. `checks` reports `ok` or `fail` for each dependency. Failure details go to the log |
| `GET /v1/organization` | Profile of the authenticated organization | `200 {"id","name","currency","created_at"}` |
| `PATCH /v1/organization` | Update `name` and/or `currency` | `200` with the updated profile. Unknown fields and empty bodies are rejected with `400` |
| `GET /v1/api-keys` | List the organization's keys, including revoked ones | `200` with an array of `{"id","prefix","created_at","revoked_at"}` |
| `POST /v1/api-keys` | Create a key for the authenticated organization | `201` with the key metadata plus `api_key`, the only copy of the secret |
| `DELETE /v1/api-keys/{id}` | Revoke one of the organization's keys. Idempotent | `204`. A key from another organization is `404` |

```sh
KEY=rf_... # Output of: rulefare apikeys create --org <org_id>
curl -s -H "Authorization: Bearer $KEY" localhost:8080/v1/organization
curl -s -H "Authorization: Bearer $KEY" localhost:8080/v1/api-keys
curl -s -X POST -H "Authorization: Bearer $KEY" localhost:8080/v1/api-keys
curl -s -X DELETE -H "Authorization: Bearer $KEY" localhost:8080/v1/api-keys/<key_id>
```

Successful probes are logged at `DEBUG`. Failed `/readyz` requests are logged at `WARN`. The server takes its configuration from environment variables. Invalid values stop startup with exit code `1` and a log entry naming the affected variables.

| Variable | Default | Purpose |
|---|---|---|
| `RULEFARE_HTTP_ADDR` | `127.0.0.1:8080` | `host:port` to bind. Containers use `:8080` |
| `RULEFARE_DATABASE_URL` | Required | PostgreSQL connection string. Its value is omitted from logs |
| `RULEFARE_SHUTDOWN_TIMEOUT` | `15s` | Time allowed for in-flight requests to finish after SIGINT or SIGTERM |

The server writes JSON logs to stderr. Each request produces a `request` record with `request_id`, `trace_id`, method, path, status, response bytes, and duration. The record omits query strings, headers, and bodies. The server preserves valid client-supplied `X-Request-ID` values of up to 128 characters matching `[A-Za-z0-9._-]` and always returns an ID in the response. A valid W3C `traceparent` supplies the caller's `trace_id`. A handler panic is logged with its type and stack trace, never the raw panic value. If no response has started, it returns a generic `500` `application/problem+json` response with code `INTERNAL_ERROR`. If headers were already on the wire, the server aborts the connection so the client cannot accept a truncated response. On SIGINT or SIGTERM, the server stops accepting connections, waits for in-flight requests, and exits with `0`. If the shutdown timeout expires, it closes the connections and exits with `1`.

### Local Docker Compose stack

The multi-stage image compiles the binary in `golang` and runs it in a shell-free `distroless` image. Compose waits for PostgreSQL to become healthy, starts `serve` to apply migrations, and checks for an HTTP `200` from `/readyz` using `rulefare healthcheck`.

```sh
docker compose up --build --wait
curl -s http://127.0.0.1:8080/readyz
docker compose down      # Keep the PostgreSQL volume
docker compose down -v   # Delete the PostgreSQL volume and its local data
```

The local development stack binds the app to `127.0.0.1:8080` and PostgreSQL to `127.0.0.1:55432`. It uses `rulefare` as both username and password. To change the credentials, update the PostgreSQL service and the app's connection URI in `compose.yaml`. When running `serve` directly, set `RULEFARE_DATABASE_URL` to connect to a different database.

To run the app directly against that database, use the binary built in the quick start.

```sh
RULEFARE_DATABASE_URL='postgres://rulefare:rulefare@127.0.0.1:55432/rulefare?sslmode=disable' \
  ./bin/rulefare serve
```

### Bootstrap organizations and API keys

`orgs create` and `apikeys create|revoke` write directly to PostgreSQL. They read `RULEFARE_DATABASE_URL` and expect the schema to be migrated; `serve` applies pending migrations at startup. The commands keep HTTP and admin concerns out of the server process.

`apikeys create` prints the full key exactly once. Only its 8-character public prefix and the SHA-256 hash of the secret are stored, so a lost key must be replaced. If writing the output fails, the command revokes the new key and reports its public ID. `apikeys revoke` is scoped by organization and is idempotent.

```sh
docker compose up --build --wait
docker compose exec app rulefare orgs create --name "Horizonte Demo" --currency MXN
# organization_id: <org_id>
docker compose exec app rulefare apikeys create --org <org_id>
# api_key_id: <key_id>
# api_key: rf_...
docker compose exec app rulefare apikeys revoke --org <org_id> --id <key_id>
```

When running the binary directly, set `RULEFARE_DATABASE_URL`:

```sh
RULEFARE_DATABASE_URL='postgres://rulefare:rulefare@127.0.0.1:55432/rulefare?sslmode=disable' \
  ./bin/rulefare orgs create --name "Horizonte Demo" --currency MXN
```

Integration tests use `RULEFARE_TEST_DATABASE_URL` in `postgres://` format and create an isolated schema per test. With the variable unset, local runs skip the integration tests and CI fails.

```sh
RULEFARE_TEST_DATABASE_URL='postgres://rulefare:rulefare@127.0.0.1:55432/rulefare?sslmode=disable' go test ./...
```

## Guarantees and limits

- `Compile` clones the inputs, validates their structure, and precompiles CEL with limits on size, node count, nesting, and recursion.
- `Evaluate` performs no I/O. `TestEvaluateConcurrent` shares a `Program` across 16 goroutines and checks for identical results and traces and for isolated outcomes, traces, and errors. It passes with `-race` and with `GOMAXPROCS` set to 1 and 4. [CI run on main](https://github.com/Khr0x/rulefare/actions/runs/35778045359)
- Callers can share contexts for concurrent reads and must keep them read-only during evaluation. Each evaluation returns independent results and errors that callers can modify.
- `Evaluate` validates the full input before filtering rules or running CEL. Invalid input returns `*InvalidEvaluationError` with a sorted `Report`, status `INVALID_INPUT`, and an empty candidate list. Evaluation stops before selecting a winner or invoking a fallback.
- The returned outcome is a deep copy. Modifying it leaves the program and later evaluations intact.
- For ordinary CEL runtime errors, the trace records `rule_id` and `status: "CONDITION_ERROR"`. The internal error text stays out of `reason` because it may contain context values.
- T3.9 limits CEL cost per condition and per evaluation, regex patterns before execution, strings, aggregate text size, cardinality, and decimal precision. When a limit is reached, the engine returns `EvaluationLimitError` with status `LIMIT_EXCEEDED` and stops before returning a winner, a partial trace, or a fallback result. These limits bound resource consumption. [Resource limits](./engine/LIMITS.md)
- The CLI caps each JSON document at 8 MiB before decoding and uses `UseNumber` to preserve integers. This file limit complements the engine's runtime and per-value limits. Go callers should set their own decoding limits.

<a name="contrato-de-evaluación-t27"></a>

## Evaluation contract (T2.7)

- `Layer` must exactly match a compiled layer. Empty, whitespace-only, and unknown layers produce validation errors.
- `EffectiveAt` is required and must be a non-zero timestamp within UTC years 1–9999. The engine normalizes it to UTC using the supplied value.
- `Context` must be a non-null map containing **all** variables declared in `Schema`, including variables that none of the rules use. The engine rejects missing, null, and unknown variables.
- `bool` and `string` require the exact Go types. The engine rejects values that would require conversion from strings or numbers.
- `int` accepts signed and unsigned Go integers that fit in `int64`, `json.Number` values written as base-10 integer literals that fit in `int64`, and integral `float64` values within ±(2^53−1). All accepted values normalize to `int64`. The engine rejects fractions, NaN, infinities, overflow, numeric strings, and `float32` values.
- Use `json.Decoder.UseNumber()` to preserve large integers when decoding JSON. For `json.Number`, the engine rejects fractions and exponential notation.
- `timestamp` accepts a `time.Time` or an RFC3339 string with a time zone and optional fractional seconds. It must be non-zero and within UTC years 1–9999. The engine normalizes it to `time.Time` in UTC.
- Normalization creates a new map. The validation report uses codes such as `REQUIRED`, `SCHEMA_MISMATCH`, and `INVALID_RANGE`, plus JSON paths and messages that omit context values.

`NO_MATCH` means a valid evaluation had no applicable rules. An ordinary CEL expression error on valid input produces `CONDITION_ERROR` without internal error text in `reason`. The evaluator discards that rule and allows another valid rule to win. Invalid input stops evaluation before CEL runs or a fallback can apply.

## Canonical documentation

If the documents disagree, use this order of precedence.

1. Use the v1 scope to check what each release includes. [v1 scope](./propuesta/mvp/travel_commission_engine_alcance_v1.md)
2. Use the roadmap for delivery order, dependencies, and status. [MVP roadmap](./propuesta/mvp/roadmap.md)
3. Use the F1 implementation plan for engine internals and verification. [F1 implementation plan](./propuesta/mvp/f1_motor_reglas_plan_implementacion.md)
4. Use the rule hierarchy for selection semantics. [Rule hierarchy and resolution](./propuesta/mvp/travel_commission_engine_jerarquia_reglas.md)

The documents under `propuesta/otras-fases/` cover target architecture and future options beyond the MVP scope.

The F1 technical verification records dependencies, acceptance tests, and vulnerability scan results. GitHub Actions records CI runs and artifacts by commit. [F1 technical verification](./propuesta/mvp/verificacion/2026-09-22/README.md), [GitHub Actions](https://github.com/Khr0x/rulefare/actions)
