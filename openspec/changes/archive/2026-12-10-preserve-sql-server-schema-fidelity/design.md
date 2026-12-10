# Design

## Context

See proposal.md and the three delta specs. Today `desired.Document` records schemas separately but gives schema-scoped objects only a name; `CompareStructural`, `CompareConstraints`, `CompareProcedurals`, `CompareSynonyms`, `plan.Render`, and `status` use `default_schema` or bare-name maps. The live snapshot already carries schema and many definition facts, but comparison/emission omits several. The catalog adapter opens a connection per section; `read.go` checks only a few completeness relationships. Existing SQL Server engine code and tests use the `engine.Snapshot` seam, while `cli/plan.go` calls SQL Server comparison functions directly.

## Goals / Non-Goals

**Goals:** Make each supported SQL Server declaration fact survive parse, snapshot, comparison, and emitted SQL; safely preserve unspecified live facts; use qualified identities end-to-end; report incomplete metadata before publication or a no-drift claim. Keep the existing reviewable artifact and append-only history contracts.

**Non-Goals:** Generate HCL from a database, interpret procedural SQL bodies, promise byte-for-byte representation of unsupported SQL Server kinds, or introduce other engines. No live database mutation during planning or status.

## Decisions

### 1. Canonical identities and references

Give each root-level schema-scoped desired object a resolved owner schema. `schema = "..."` is optional and `default_schema` remains required; child columns/constraints/indexes inherit their parent; DDL triggers use a separate database-scoped identity. Keys throughout validation, comparison, dependency graph, teardown/restore, status, and duplicate detection are `(scope, schema, kind, name)` with parent identity for children. Lookup is case-insensitive, while comparison preserves original bytes for real case changes. Use one bracket-aware SQL Server reference decoder for FK/synonym targets, alias types, and trigger `on`; a single unqualified part uses `default_schema`, with `]]` escaping inside brackets. Keep the HCL block's one quoted name label unchanged. Alternative — prefixing names with a schema or nesting blocks under `schema` — would break existing files and require duplicate parsers.

### 2. Track presence separately from value

Use optional values (pointers or explicit presence flags) in `desired` for the newly modeled column, index, FK, and sequence facts; `false`, zero, empty filter, and omission must not collapse together. Parser accepts literal-only `collation`, `identity_seed`/`identity_increment`, `persisted`, `key_directions`, `filter`, `on_delete`/`on_update`, `data_type`, and DML-trigger `on`. Validation checks allowed type/action/direction domains, signed numeric range and nonzero increments, filtered-index support, collation character types, and FK action/nullability/default compatibility. A negative signed literal is allowed only on identity and sequence numeric attributes; length remains non-negative. Existing unqualified syntax and omitted attributes retain their meaning. Alternative — treating omission as SQL Server defaults — makes unrelated changes silently reset existing definitions.

### 3. Attest catalog facts at the SQL Server seam

Extend `engine.Snapshot` records with facts required to distinguish supported alias definitions (underlying system type plus size/precision/scale/nullability as needed), trigger parent identity, and any missing definition/permission markers. Fix `ReadTypes` to join the underlying system type instead of returning the alias's own name; inspect all catalog projections against the declaration/comparison/emission matrix for supported kinds. A verified unsupported kind may still be skipped; a supported or unknown kind lacking attested identity, visibility, or essential facts is a named blocker. Establish SQL Server database-level metadata visibility rather than mistaking a filtered catalog result for an empty database. Snapshot hashing includes new facts in canonical order, and all reads honor the existing bound and abort their query/connection on cancellation. Alternative — infer missing facts from defaults or silently trust partial reads — turns plan and status into unsafe assertions. No cloud or new dependency is required.

### 4. One comparison contract, faithful render or refusal

Compare mandatory facts and optional facts only when explicitly declared. On create, omitted facts use SQL Server defaults. On any rebuild, resolve omitted facts from the same fresh live snapshot and carry them into emitted SQL; if preservation cannot be proved, return a typed refusal with the qualified object and lost fact before artifact publication. Apply this to column collation, identity, and persistence; table and indexed-view index key directions/filters; FK actions; sequence data type and allocation state; and alias type bases. In particular, changing seed/increment on an existing identity column refuses instead of dropping row data; a used sequence type change refuses if its next allocation state cannot be preserved. Explicit differences must appear in both plan and status, never as an empty delta. Keep SQL Server-specific catalog rules and emitters in `internal/sqlserver`; the registry-owned engine operation should expose the compared result to the CLI, while `internal/plan` handles engine-neutral step ordering and classification. This replaces the existing direct SQL Server calls from the CLI/renderer rather than establishing another parallel convention. Alternative — emitting SQL and trusting apply-time errors — can destroy semantics even when SQL succeeds.

### 5. Trigger header attestation is narrow and non-mutating

Keep SQL body bytes opaque after HCL decoding. In the SQL Server planning seam, tokenize only a trigger's CREATE/ALTER/CREATE OR ALTER header (comments, quoted and bracketed identifiers included); check the verb against create/replace/restore, the declared trigger name, and DML `on` parent or DDL `ON DATABASE` scope. Verify a matched live DML trigger's catalog parent, not just its name or normalized body. Unknown header forms refuse; no SQL body content is rewritten or type-checked. Legacy DML trigger declarations lacking `on` remain offline-valid, but cannot be created/replaced; for an unchanged live trigger, its attested parent can establish dependency ownership, and a required teardown/restore without `on` refuses. Alternative — trusting the new `on` attribute while executing a contradictory opaque header — can attach the trigger to the wrong table; full SQL parsing would exceed the opaque-body contract.

### 6. Shared failure semantics and migration

`plan` refuses before publishing on unsupported restoration, incomplete visibility, or unverifiable facts, preserving previous artifact/history. `status` reports a blocker (exit 2) rather than no drift; it does not append history. `apply` repeats a complete bounded read and compares the full hash before any payload batch; a changed/incomplete baseline yields the existing refused-history semantics and does not consume the artifact. A timed-out or cancelled metadata read must settle and release SQL locks before command exit, including status and apply preflight; the project apply lock is released. Preserve artifact JSON fields, nonce, history format, and approval rules. New snapshot facts can make older artifacts fail the hash check, so the operator reviews a freshly published plan; rollback uses the previous binary and previous declaration file, not a rewrite or translation of history. SQL Server remains the only registry implementation in v0.1.

## Risks / Trade-offs

- [Metadata visibility can be partial without query errors] → Require an explicit visibility attestation and test low-permission/encrypted fixtures against a live SQL Server; refuse when completeness cannot be proved.
- [Catalog snapshots are not transactionally consistent] → Keep the existing fresh bounded read and apply preflight hash; never claim cross-query transactional consistency.
- [Opaque trigger header grammar is varied] → Limit inspection to supported CREATE/ALTER forms, test comments/brackets/escaped identifiers, and refuse unknown forms rather than guessing.
- [Explicit property changes can demand destructive DDL] → Preserve approved classification and refuse when data/state cannot be restored; specifically never DROP/ADD an existing identity column or restart an issued sequence silently.
- [Expanded identity keys touch many dependency paths] → Migrate all producer/consumer maps together and test two same-named objects in distinct schemas through plan, status, teardown, and apply.
- [Older plans may no longer match snapshot hashes] → Require a newly reviewed plan; never auto-upgrade an artifact or edit append-only history.
