# Developer guide

This guide describes the repository layout and the contracts that hold the
codebase together. The source of truth for *behavior* is the merged main specs
under `openspec/specs/` — the docs here summarize, they do not extend, those
specs.

## Layout

- `cmd/strata` — CLI entry point (thin wrapper over `internal/cli`; untested by
  design, 3-line wrapper).
- `internal/cli` — command dispatch (`init`, `validate`, `plan`, `apply`,
  `status`), the review gate, the hash-locked apply path, the exclusive apply
  lock, and the history append. Exit code `2` on every failure path, `0` on
  success.
- `internal/desired` — the desired-state parser: native HCL v2
  (`github.com/hashicorp/hcl/v2`) with a strict literal-only schema decode —
  typed structural sections, opaque raw-text bodies for stored procedures,
  functions, triggers, and views, `temporal` and `partitioning` attributes on
  tables. Literals are decoded byte-exactly through HCL's own escape rules —
  never through cty values, which NFC-normalize — and expressions are never
  evaluated. Offline validation (syntax, default_schema, duplicates —
  case-insensitive for detection, byte-exact for drift — FK targets, synonym
  targets, unresolved references, built-in types, engine-derived objects). No
  database imports.
- `internal/engine` — the engine seam: the `Engine` interface, the registry
  (`Register`/`Lookup`), the fresh read-only snapshot (one 30s whole-snapshot
  bound, per-section goroutine cancellation, completeness failure), snapshot
  hashing over every tracked definition fact (index filters and key
  directions, sequence allocation state, captured module session settings and
  signatures, stored bodies, trigger headers), and engine-derived object
  derivation (history tables, partition functions/schemes).
- `internal/sqlserver` — the SQL Server engine: metadata reads behind the
  registry seam, structural and constraint/synonym/procedure/indexed-view/
  partition comparison by schema-qualified identity, the fidelity refusals
  (unreadable or encrypted modules, wrong-scope trigger headers, sequence
  changes against the issued allocation state, unpreserved captured facts),
  and delta emission. The only engine in v0.1. The DSN comes from the
  `STRATA_MSSQL_DSN` environment variable, read lazily per invocation.
- `internal/plan` — dependency-ordered plan rendering (topological order,
  `GO` separators only at object boundaries, once-per-plan teardown/restore of
  unchanged dependents), destructive classification (non-destructive by
  default), and risk rendering.
- `internal/publish` — artifact construction and hashing (the pure,
  file-I/O-free publication contract: `Artifact`, `Step`, `HistoryRecord`,
  `FreshNonce`, `HashBytes`/`PayloadSHA256`, `PublicationRecord`,
  `ApplyRecord`, `ValidateHistoryBytes`/`ParseHistoryRecords`).
- `openspec/` — the OpenSpec change artifacts (proposal, delta specs, design,
  tasks, reviews) and the review gate (`review.mjs`).
- `.github/workflows/` — CI (`ci.yml`: lint, unit tests with coverage
  reporting, integration against a real SQL Server 2022 container) and
  release (`release.yml`: on `release/**` pushes — runs CI once as the
  gate, tags HEAD, publishes goreleaser archives).
- `.golangci.yml`, `.goreleaser.yaml` — the lint and release configs (v2
  schemas; tool versions pinned in the workflows, in sync with `mise.toml`).

## Contracts

- **Fresh read-only snapshot:** one bounded snapshot per plan; no mutation
  outside the approved payload. Unreadable/uncomplete facts fail the plan with
  a named diagnostic and no artifact.
- **Artifact (`strata.plan.json`):** immutable, hash-locked, self-consistent —
  payload and hashes recomputed at build time, a fresh 32-hex-character nonce
  per publication. The unit of review.
- **History (`strata.history.json`):** append-only JSONL; one record per plan
  publication or apply invocation, appended via a single append-mode write
  after validation; never rewritten or repaired by the CLI.
- **Apply:** verify target identity, desired-state hash, payload hash, and
  live-snapshot hash immediately before execution; refuse on any mismatch;
  exclusive per-target lock from the eligibility check through the terminal
  history append; consume the artifact on success/failure/interrupted; a
  preflight refusal does not consume it.
- **Qualified identity:** every compared key is `(schema, kind, name)`;
  lookups are case-insensitive while comparisons are byte-exact, so
  same-named objects in different schemas stay distinct and real case changes
  are drift. DDL triggers are database-scoped and carry no schema.
- **Fidelity refusals:** unreadable or encrypted module definitions,
  wrong-scope trigger headers, sequence type or bounds changes against the
  issued allocation state, and in-place changes to captured session settings
  or explicit signatures refuse the whole plan with a named diagnostic and no
  artifact. Status refuses to report no drift from incomplete metadata.
- **Review gate:** `--yes` is an attestation (the pipeline reviews the exact
  artifact first); interactive approval prints the exact artifact and requires
  `y`/`yes`.

## Non-negotiables

- Local-first; the DSN never lands in files, artifacts, or history records.
- SQL Server is the only engine in v0.1 — all engine-specific behavior lives in
  `internal/sqlserver` behind `internal/engine`; do not leak it into the CLI
  or the planner.
- Line/branch coverage ≥ 90% per code task (see each change's tasks.md).
- Task completion and archiving are gated by `node openspec/review.mjs` — do not
  edit completion markers directly; run the gate.

## Workflow (Strata OpenSpec)

Plan → apply → archive, per `.omp/commands/strata-openspec.md`:

1. `/strata-openspec plan` — the proposal is drafted (`strata-proposer`), the
   delta specs are red-teamed and recorded in `reviews.json` (keyed by
   change-relative path), then design and tasks are written; run
   `node openspec/review.mjs specs <name>` before implementation.
2. `/strata-openspec apply` — one reviewed task at a time, per-task tree
   snapshots in `reviews.json` under `tasks`; the parent agent writes receipts;
   `node openspec/review.mjs complete <name> <task-id>` marks the task done.
3. `/strata-openspec archive` — requires the user's authorization, re-checks
   evidence, merges the change into the main specs, then aligns the developer
   and user guides with the merged main specs.

## Toolchain and testing

Go (see `mise.toml`); testify (`require` for fatal assertions, `assert` for
non-fatal); table-driven tests; `go test ./...` — on unix (the flock-based
lock tests are unix-only; Windows support is compile-verified for the
binary). Lint: `golangci-lint` against `.golangci.yml`. Unit suites cover the
desired-state parser, validator, planner, publisher, and CLI. Integration is
verified against a live SQL Server instance (`docker strata-mssql`) with
`go test -tags=integration ./...` against dedicated created-empty databases:
the full workflow, drift/no-drift cycles, and the end-to-end fidelity
workflow and refusal evidence. Plain `go test ./...` stays offline. CI
(`.github/workflows/ci.yml`) runs build, vet, lint, unit tests with coverage
reported (not gated), and the integration suite against a real SQL Server
2022 container. Releases: pushing a `release/vX.Y.Z` branch runs CI once,
tags HEAD, and publishes goreleaser archives (darwin/linux/windows ×
amd64/arm64) to a GitHub Release; a `-rc` version marks a prerelease.

## What's missing / to complete

- PostgreSQL and MongoDB engines (deferred by design, not v0.1).
- Full per-package internals guides beyond the contracts above.
- A formal testing matrix (unit vs live) per engine.
