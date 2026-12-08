# Design

## Context

Strata is a new CLI — no existing code or users. The proposal covers motivation and v0.1 scope; the specs define the externally observable behavior. This design fixes the implementation shape.

## Goals / Non-Goals

**Goals:**

- One codebase: CLI, desired-state file, and engine registry, with SQL Server as the sole v0.1 engine.
- Everything local-first: no cloud features, no external services, no telemetry.
- Deterministic output: the artifact, the JSON history records, and every exit code are reproducible for the same desired-state file, live database, and configuration.

**Non-Goals:**

- Any second engine (PostgreSQL, MongoDB) — they plug into the registry seam later.
- Data migration between structurally different schemas, seeding/masking, homomorphic cryptography, down-migrations, baselines — all deferred.
- A hosted dashboard or remote workflow.

## Decisions

**Stack: Go (>= 1.27, latest stable), local install.**
Local-first and small. The engine registry is a Go interface; SQL Server logic sits behind it; `database/sql` with a SQL Server driver (e.g. microsoft/go-mssqldb) covers the last-mile driver. gofmt/goimports-clean, stdlib-first per the code standards (tests use `github.com/stretchr/testify` — `require` for fatal assertions, `assert` for non-fatal). Alternative considered: Node.js + TypeScript — rejected; it fails the code standards (latest-Go) and adds a package-manager footprint for no gain.

**Desired-state file grammar: a small HCL-family parser, not full HCL.**
The file needs typed sections (schemas, tables, indexes, constraints, columns, types, sequences, synonyms), one typed body of literal SQL per procedural object, and two attributes (`temporal`, `partitioning`) on tables. Full HCL adds imports, interpolation, and expressions we do not support in values — parsing a superset we cannot honor is worse than an honest minimal grammar. The parser is deliberately purpose-built and documented; the grammar is specified in the specs, not inferred from the parser. Alternative considered: a real HCL parser — rejected, same reason.

**Engine registry seam.**
All SQL Server-specific logic (metadata queries, normalization, delta emission, apply transaction scope) lives behind a single `Engine` interface. The interface is deliberately minimal and grows with the work: task 4.1 lands `Name` plus `Snapshot` (the fresh read-only snapshot the delta is computed from); later tasks add `plan`/`apply`/`status` as they land. Per-engine implementations are registered with the engine registry; the CLI, artifact writer, history writer, and review gates are engine-neutral. PostgreSQL and MongoDB later implement the same interface.

**Plan artifact: `strata.plan.json` at the project root, JSON, fresh nonce per publication.**
The artifact is the unit of review — it carries the payload, hashes, risk classification, change summary, target identity, and the publication nonce. A fresh nonce per publication guarantees the consumed-artifact gate cannot be bypassed by republishing the same content. JSON (not HCL) so the artifact is trivially inspectable and testable.

**Apply: batches, each in its own transaction scope, single-use by a per-target exclusive lock.**
Destructive work and DDL run inside the same transaction as the batch — a failed batch rolls back only itself, committed batches remain committed. An exclusive lock on the project root for the duration of the apply prevents two applies against the same target. `apply` never recomputes the delta: it executes exactly the SQL in the approved artifact, hash-checked immediately before execution.

**History: append-only JSONL-ish records.**
`strata.history.json` is written via a single append-mode write, validated before append, never rewritten by the CLI. Publication records (outcome `published`) and apply records carry the artifact hash, nonce, target identity, and outcome. The gate compares a published record's nonce and hash against the artifact — never against the file mtime or the database.

**Process model: blocking CLI, no daemon.**
No background processes, no watch loops, no prompts that block forever — every phase has an observable bound (default 30 seconds). There is deliberately no embed of a persistent worker; the review step is a human gate between `plan` and `apply`.

## Risks / Trade-offs

- [Risk] Procedural comparison by normalized SQL text is best-effort — SQL Server emits cosmetic-but-real differences, and cannot be fully normalized without a parser.
  → Mitigation: the spec defines the comparison contract precisely (comment/whitespace fold, byte-exact identifiers); a false positive produces a conservative extra delta (an ALTER), never a silent false negative, and drift is always reported for manual review.
- [Risk] Opaque raw-text bodies make the file diffable by hand but not by tool beyond text comparison.
  → Mitigation: accepted — v0.1 compares bodies textually and never parses them; dependency extraction is out of scope.
- [Risk] A read-only snapshot is not transactionally consistent across queries — the plan can drift between capture and apply.
  → Mitigation: the plan is hash-locked and re-verified at apply time; incomplete catalog visibility fails the plan rather than pretending consistency; no plan is published from an unreadable database.
- [Risk] Whole-plan refusals (permissions, signed modules, SYSTEM_VERSIONING) are expensive — the pipeline must hand-hold the failure instead of applying.
  → Mitigation: refusals are named, actionable, and exit non-zero; the pipeline sees the reason before anything commits.
- [Risk] One-file-per-project desired state can conflict in team workflows (a shared file edited by many developers).
  → Mitigation: accepted as the v0.1 contract — the proposal defines one file per project; merging is the team's discipline, not the tool's job.
- [Risk] Artifacts live in the project root and can be stale after a manual edit.
  → Mitigation: the hash-lock model makes stale artifacts refuse rather than apply; `strata validate` and `strata status` surface drift re-checked on every run.

## Migration Plan

None — there are no existing users or formats. The v0.1 file format is defined by the specs and ships with the CLI.

## Open Questions

None that require user input before the plan can be presented.
