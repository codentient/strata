# Tasks

## 1. Scaffolding

- [x] 1.1 Set up the Go module (go.mod, cmd/strata CLI entry, local-first install) and verify `strata --help` prints the workflow without opening a database — line/branch coverage ≥90%
- [x] 1.2 Create the engine-registry interface and a SQL Server registry entry with a no-op engine skeleton, and verify the interface compiles and the SQL Server engine is registered under the canonical name — line/branch coverage ≥90%

## 2. Desired-state file and `strata init`

- [x] 2.1 Implement the desired-state parser for the HCL-family grammar (typed sections for structural objects, opaque raw-text bodies for stored procedures, functions, triggers, and views, `temporal` and `partitioning` attributes on tables) and verify the parser round-trips a declared file with mixed typed sections and raw bodies, including bodies containing template-looking sequences — line/branch coverage ≥90%
- [x] 2.2 Implement `strata init` (stale-temp cleanup, exclusive-or-fail atomic creation, conflict and refusal reporting, no connection, rerun after cleanup proceeds to create) and verify `strata init` creates, refuses, cleans, and never overwrites a pre-existing file — line/branch coverage ≥90%

## 3. `strata validate`

- [x] 3.1 Implement offline validation (parse from scratch, no cache, no locks, no database, named diagnostics with attribute and rule) and verify valid files pass and every rejected category (syntax, default_schema, duplicates, FK targets, unsupported objects, built-in types, engine-derived objects) is named and exits non-zero — line/branch coverage ≥90%
- [x] 3.2 Implement validate-time HCL-family grammar rejection for case-insensitive duplicate names and byte-exact drift candidates, and verify two `Foo`/`foo` declarations are rejected as duplicates while a byte-exact drift comparison reports them as real changes — line/branch coverage ≥90%

## 4. SQL Server engine — metadata and completeness

- [x] 4.1 Implement the SQL Server engine's metadata reads (schemas, tables, columns, indexes, constraints, types, sequences, synonyms, views, procedural bodies, synonyms, partition and temporal definitions) behind the registry seam and verify a successful read produces a complete snapshot with an artifact hash that covers the fresh snapshot — line/branch coverage ≥90%
- [x] 4.2 Implement the fresh read-only snapshot (no mutation), stalled-read abort, completeness failure, and engine-derived object identification, and verify an unreachable database, a stalled read, and an unreadable supported object all fail the plan with a named diagnostic and no artifact — line/branch coverage ≥90%

## 5. Schema comparison and delta

- [x] 5.1 Implement structural comparison (columns by name/type/collation/nullability/identity/computed/sparse/temporal/partitioned/default/check; indexes by kind/keys/direction/included/clustering/uniqueness/filtering; types by name and base; sequences by start/increment/min/max/CYCLE/owner/data type) and verify drift in each category produces an additive delta and aligned objects produce none — line/branch coverage ≥90%
- [x] 5.2 Implement procedural-body comparison by normalized text (comment and whitespace folded; quoted identifiers and string literals preserved; unquoted identifiers byte-exact; live definition settings preserved; churn-only changes produce no delta) and verify formatting-only changes are silent and body changes emit an ALTER delta — line/branch coverage ≥90%
- [x] 5.3 Implement constraint comparison (folded expression, enabled state, referenced columns, delete/update actions; FK referenced-table identity; NOCHECK/untrusted reported as drift) and verify an aligned-but-disabled constraint is flagged and a valid constraint is aligned — line/branch coverage ≥90%
- [x] 5.4 Implement synonym comparison (base object, schema, target form; unsupported three- and four-part live synonyms named and skipped; name collision with a declared synonym refused) and verify a supported synonym drift produces an additive delta and a four-part synonym never receives a retarget or drop — line/branch coverage ≥90%
- [x] 5.5 Implement engine-derived object derivation (temporal history tables and partition functions/schemes derived from declared tables, never declared, history rows never discarded) and verify a new temporal table includes its history table in the same delta without separate declared objects and an aligned temporal table produces no history delta — line/branch coverage ≥90%
- [x] 5.6 Implement shared partition function behavior (reuse on match; one delta naming all consumers; consumers stay within declared partitioning; NEXT USED filegroup for schemes with an existing assignment; SPLIT RANGE refusal when a scheme has no NEXT USED; consumer violation refused with named diagnosis) and verify shared-function changes are visible and refused plans name the function and every excluded consumer — line/branch coverage ≥90%
- [x] 5.7 Implement indexed-view restoration (re-create every declared index in the same batch as the view re-creation, unique clustered first, session settings emitted, ALTER VIEW and DROP VIEW/CREATE VIEW paths, removal named in the summary) and verify a rebuilt indexed view restores all indexes in one batch — line/branch coverage ≥90%

## 6. Delta ordering and plan rendering

- [x] 6.1 Implement dependency-ordered plan rendering (topological order, GO separators only at object boundaries, once-per-plan teardown/restore of unchanged dependents, removed dependents dropped by their own delta, unchanged objects never primary deltas) and verify a view appears after its referenced tables and functions and that a shared dependent is restored exactly once — line/branch coverage ≥90%
- [x] 6.2 Implement destructive classification (non-destructive by default; destructive for drops/removals/type-narrowing/drop-and-recreate/partition-scheme replacement; signed-module in-place changes are refusals, never rendered) and verify render-vs-refusal split is correct and the artifact carries per-delta and plan-level classifications — line/branch coverage ≥90%
- [x] 6.3 Implement publication (atomic artifact write with fresh nonce, nonce-matched publication record appended atomically via a single append-mode write, failed append leaves artifact ineligible) and verify `strata plan` writes a complete, self-consistent artifact and refuses incompatible operations with no partial artifact — line/branch coverage ≥90%

## 7. `strata apply` and history

- [x] 7.1 Implement the hash-locked apply path (target identity, desired-state hash, payload hash, live-snapshot hash verified immediately before execution; mismatch aborts; per-target exclusive lock; single-use consumption keyed by nonce, refusing re-use) and verify stale, tampered, drifted, wrong-target, unpublished, and consumed artifacts all refuse with zero batches executed — line/branch coverage ≥90%
- [x] 7.2 Implement batch execution (batch-at-a-time in recorded order, each batch in its own transaction scope, no further batch after a failure, committed batches remain committed, interrupted batch state recorded as confirmed/none/unknown) and verify a mid-batch failure stops the run, reports the failing batch, and records what committed — line/branch coverage ≥90%
- [x] 7.3 Implement the review gate (interactive confirmation printing payload and summary including risk; `--yes` as attestation; exact-artifact review obligation) and verify apply refuses without confirmation and runs the recorded payload after confirmation — line/branch coverage ≥90%
- [x] 7.4 Implement the history contract (single append-mode write; published/success/failure/interrupted/refused records carrying artifact hash, nonce, target identity, outcome; validated before append; hand-restored files refused) and verify every apply invocation records exactly one record and malformed history fails with a named error and no statements executed — line/branch coverage ≥90%

## 8. `strata status`

- [x] 8.1 Implement drift reporting (missing/extra/changed declared objects, supported kinds only, readable summary, last-recorded-apply outcome, exit 0 on no drift and non-zero on drift) and verify drift and no-drift cases exit with the documented codes — line/branch coverage ≥90%
- [x] 8.2 Implement the unavailable-history and stalled-read behavior (unreadable/malformed history reported as "unavailable", stalled read fails with a named error and non-zero exit, no stale drift reported) and verify a stalled live read produces no false drift and an unreadable history file is never reported as success — line/branch coverage ≥90%

## 9. Integration

- [x] 9.1 Run the full workflow end-to-end against a live SQL Server instance: init → edit → validate → plan → (manual approval) → apply → status, and verify a clean round-trip with no drift, a non-empty-plan change applied with a correct hash-locked record, and a consumed artifact refusing a rerun
- [x] 9.2 Confirm the v0.1 contract against the specs after the run: every spec scenario exercised by a runnable check (or explicitly noted as not runnable), CLI output and exit codes matching the specs, and SQL Server is the only engine executed

## Workflow follow-up

- Archive the change after implementation and reviews are complete (see the strata-openspec archive command).
- Verify the archived main specs retain engine coverage and audit passes.
