# User guide

Declarative schema alignment for SQL Server. You declare the target state of a
database in a single file; strata computes the delta, shows it to you, and
applies it only after you approve. Not migration-script generation.

- **v0.1:** SQL Server only. An unrecognized engine is rejected before any
  connection. PostgreSQL and MongoDB come later.
- **Local-first:** no cloud features, no freemium tiers. The target is a local
  SQL Server instance; the DSN comes from the `STRATA_MSSQL_DSN` environment
  variable and never lands in files, artifacts, or history records.

## Requirements

- **Homebrew** (macOS and Linux): `brew install codentient/tap/strata`
  installs the latest stable release from the project tap. The tap carries
  stable releases only; prereleases stay on GitHub Releases. If you previously
  installed the cask, remove it first (`brew uninstall --cask
  codentient/tap/strata`): cask installations are quarantined on macOS, so
  Gatekeeper refuses the unsigned binary.
- Prebuilt binaries for macOS, Linux, and Windows (amd64 and arm64) are
  attached to the project's GitHub Releases.
- Go (see `mise.toml`) to build from source: `go build ./...`. The CLI entry
  is `cmd/strata`; everything lives under `internal/`.
- A SQL Server instance reachable by a local DSN in `STRATA_MSSQL_DSN` for
  `plan`, `apply`, and `status`. `init` and `validate` run fully offline.

## The workflow

```
init  →  edit  →  validate  →  plan  →  apply  →  status
```

### `strata init`

Creates `strata.hcl` at the project root — an explicit `default_schema = "dbo"`
and the native HCL block `schema "dbo" {}`, with no procedural definitions. The
file is created atomically (temporary file, then an exclusive-or-fail
publication: if `strata.hcl` appears between the check and publication, `init`
refuses). It never overwrites an existing file — a conflicting existing file
wins, nothing is replaced, and the CLI exits non-zero. It never connects to a
database.

### Edit

Write the desired state into `strata.hcl`. The supported scope is bounded and
explicit:

- Schemas, tables, columns, indexes, constraints (primary key, foreign key,
  check, default, unique), user-defined types, sequences, synonyms, views,
  stored procedures, functions, DML triggers, database-scoped DDL triggers —
  plus their declared `temporal` and `partitioning` attributes on tables.
- Schema-qualified identity: an object's owner schema is part of its
  identity — `dbo.events` and `audit.events` are two distinct tables.
  Top-level declarations carry their schema (`schema = "audit"` or
  `default_schema`); nested columns, indexes, and constraints inherit their
  parent table's schema; database-scoped DDL triggers carry no schema.
- Index declarations carry an optional `filter` (a quoted SQL Server
  predicate for a filtered index) and key directions; sequence declarations
  carry `data_type`, `start`, `minimum`, `maximum`, `increment`, and `cycle`.
- Typed sections for structural objects; opaque raw-text bodies for stored
  procedures, functions, triggers, and views — bodies are never interpolated,
  parsed, or type-checked.
- `temporal` and `partitioning` on a table are engine-derived: the engine
  derives the history table / partition function and scheme — you never
  declare those objects yourself.

Everything else is rejected with an error naming the object: full-text indexes,
typed XML columns, logins, roles, permissions, certificates, events,
assemblies, service broker endpoints and queues, XML schema collections and
catalogs, graph CONNECTION constraints, standalone `CREATE DEFAULT`, and
standalone history tables, partition functions, and partition schemes.

### Syntax

`strata.hcl` uses native HCL v2 syntax — the only supported syntax. Every
block takes exactly one quoted name label, and empty schemas still need their
braces (`schema "dbo" {}`). Attribute values are literals only: quoted
strings, Boolean literals, decimal integers, tuples of quoted strings — and,
for stored-procedure, function, DML-trigger, database-scoped DDL-trigger, and
view bodies, plain heredocs (`<<DELIMITER`, not `<<-DELIMITER`). There is no
expression evaluation: `${` and `%{` inside strings and labels must be
escaped (`$${`, `%%{`), and unescaped interpolation or directives are
rejected. Triple-quoted strings, HCL JSON, file imports, bare block labels,
duplicate attributes, and wrong-shaped values (including `null`) are rejected
with the file, line, and column. Decoded strings and SQL bodies keep their
exact bytes — no Unicode normalization, line-ending conversion, or trimming.

### `strata validate`

Parses the file from scratch on every run — no cache, no locks, no database.
Exits 0 and reports the file valid when well-formed; otherwise names the
problem (the attribute and the rule) and exits non-zero.

Rejections, each named:

- Syntax errors with locations.
- Attributes with the wrong shape.
- Missing `default_schema`, or a `default_schema` naming a schema the file does
  not declare.
- Duplicate names in the same namespace — case-insensitive comparison for
  detection (`Foo` and `foo` are rejected as duplicates), byte-exact comparison
  for drift.
- Unsupported foreign-key target forms (more than schema-qualified
  `schema.table`), unresolved or unsupported foreign-key targets (a FK target
  must be a declared table).
- Declared engine-derived objects (temporal history tables, partition functions,
  partition schemes) — stated as engine-derived.
- Unresolved references and unusable synonym targets (a synonym may target a
  declared table, view, stored procedure, or function; SQL Server does not
  allow synonym chains; a synonym cannot target another database or server).
- Built-in types with an invalid shape or an unknown type name (checked
  against the SQL Server 2022 built-in type set; parameter ranges are reported
  at apply time, not validate time).
- Integer attributes outside their legal range (a negative size, or sequence
  bounds that cannot describe the declared type), and empty or malformed index
  filter literals — each named with its rule.

Opaque body text is excluded from validation: no references are extracted from
bodies.

### `strata plan <target>`

Computes the delta from a fresh read-only snapshot (default deadline 30
seconds), renders an ordered, dependency-sorted plan, writes the approval-ready
artifact `strata.plan.json` at the project root (temporary file, then rename,
every publication carrying a fresh nonce), then appends the publication record
to `strata.history.json` and exits 0.

The artifact is the unit of review — anything that changes the payload or the
hashes means it no longer matches what was reviewed. A non-empty plan writes
the payload, all hashes, per-delta and plan-level risk classifications, the
change summary, and the `published_nonce`; an empty plan writes an explicitly
empty artifact with a `non-destructive` plan classification and an empty
summary.

The whole plan refuses — no artifact, no publication record, previous artifact
untouched, every refused object named, exit non-zero — when the plan contains an
operation that cannot run inside a user transaction (e.g. signed modules,
incompatible operations). Named refusals also include a live module whose
definition is not readable (encrypted or hidden from the login), a DDL trigger
header scoped ON ALL SERVER, a DML trigger header scoped to something other
than its parent table or view, a sequence change whose type or bounds would
leave the last issued value outside the new bounds, and an in-place change to
a routine's captured session settings or explicit signature: the plan cannot
preserve those facts, so nothing publishes.
A failed plan (snapshot failure, stall, cancellation,
unwritable artifact) leaves any pre-existing artifact untouched. A plan whose
history cannot be read or parsed refuses to publish: the artifact is left
ineligible for apply — restore the file by hand and re-run `strata plan`.

### `strata apply <target> [--yes]`

Executes the exact approved artifact, hash-locked and exclusive-locked. Every
apply invocation verifies, immediately before running:

- Target identity (the current connection must target the server instance and
  database the artifact was published for).
- Desired-state hash (the current file must match the recorded hash).
- Payload hash (the payload embedded in the artifact must match its recorded
  hash).
- Live-snapshot hash (the live database must still match the snapshot the delta
  was rendered from). The snapshot carries the definition facts the plan
  binds — index filter expressions and key directions, sequence allocation
  state, captured module session settings and signatures, stored bodies, and
  trigger headers — so a moved filter, issued sequence, or captured setting
  aborts the apply as well.

Any mismatch aborts with no batch executed and a non-zero exit. A missing or
malformed artifact (missing file, missing fields, invalid JSON) refuses with
no statements executed. An unpublished artifact (no matching `published`
record whose nonce equals the artifact's `published_nonce` and whose recorded
hash equals the artifact hash recomputed from its contents) is refused. An
already-consumed artifact — a record with the artifact's `published_nonce` and
outcome `success`, `failure`, or `interrupted` — is refused; a preflight
refusal does not consume it. Concurrency for the same project (same project
root, same target) is refused while the first apply holds the exclusive lock.

Approval is required and is a real attestation:

- **Interactive:** the CLI prints the exact artifact — engine, target,
  artifact hash, payload hash, desired-state hash, snapshot hash,
  classification, nonce, the payload, the change summary, and each delta with
  its classification and reason — and asks `[y/N]`. Anything but `y`/`yes`
  refuses; nothing is executed.
- **`--yes`:** attests that the review happened. The pipeline must still review
  the exact artifact (payload and hashes) before applying — the flag is the
  settled-attempt attestation, not the review. A plan taken while a prior
  attempt was in flight is not reviewable and must not be approved.

Execution is batch-at-a-time, in recorded order, each batch in its own
transaction scope, stopped at the first failure with no further batch executed
(committed batches stay committed). Every phase is bounded by a timeout
(default 30 seconds) — a stalled read, connection loss, or interruption records
what was actually in flight (`confirmed` / `unknown` / `none`) and reports the
truth: a terminal success is never reported for an unconfirmed batch. An
approved empty plan is a no-op that records a `success` entry with zero objects
applied.

After every apply invocation, exactly one history record is appended (the
publication record for `plan`, the outcome record for `apply`).

### `strata status <target>`

Compares the live database against the desired-state file and reports what
differs — objects missing, extra (supported kinds only; engine-derived and
unsupported objects are never reported as extra), or changed in definition,
each named by its schema-qualified identity — as a readable summary, plus the
last recorded apply outcome for this target ("none recorded" when no apply has
been recorded). Exits 0 on no drift, non-zero on drift. A live fact the
metadata cannot attest (an encrypted module, a definition hidden from the
login) is a named blocker with a non-zero exit: status never reports no drift
from incomplete metadata. An unreadable or malformed history file is reported
as "unavailable", never as a failure. A stalled live read fails with a named
error, a non-zero exit, and no stale drift reported.

## Migrating from the legacy declaration format

Files in the pre-native-HCL format — brace-less `schema "dbo"` blocks and
triple-quoted bodies — are rejected with a located diagnostic. There is no
fallback parser, no rewrite tool, and the CLI never rewrites `strata.hcl`;
convert by hand:

1. Back up `strata.hcl`.
2. Add braces to body-less schemas (`schema "dbo" {}`) and put attributes and
   blocks on native HCL lines.
3. Replace triple-quoted bodies with plain heredocs using a delimiter that
   does not appear alone in the SQL (`<<DELIMITER`, not `<<-DELIMITER`), or use
   a quoted literal with escapes when the body has no final newline. A heredoc
   introducer's newline is not payload: add an initial blank payload line if
   the old literal began with a newline. Preserve the existing payload line
   endings deliberately.
4. Audit every old string literal and quoted label for literal `${` and `%{`,
   including ones already preceded by a dollar or percent sign — they must be
   escaped even in files that pass native validation without edits. The native
   spellings: `$${` writes `${`, `%%{` writes `%{`, `$$${` writes `$${`, and
   `%%%{` writes `%%{`.
5. Run `strata validate`, then generate and review a fresh plan. The plan
   binds to the raw `strata.hcl` bytes, so changed bytes need a fresh reviewed
   plan even for syntax-only edits; restoring the exact reviewed bytes does
   not itself invalidate an otherwise eligible artifact.

To roll back the file format, restore the backed-up file with the previous
binary; existing artifact eligibility and history rules are unchanged.

## Exit codes

- `0` — success (valid file, clean `plan`/`apply`, no drift).
- `2` — failure (invalid declaration, unsupported engine, refused plan/apply,
  consumed artifact, drift detected, unusable history, missing or malformed
  artifact, SQL errors). The exact code is 2; anything unrecognized prints the
  usage text and exits non-zero as well.

## Artifacts and history

Two files at the project root — both never rewritten or repaired by the CLI:

- **`strata.plan.json`** — the approval-ready artifact: `version`, `engine`,
  `target`, `desired_state_sha256`, `snapshot_sha256`, `payload`,
  `payload_sha256`, `plan_classification` (`non-destructive` or
  `destructive`), `steps` (each with `object`, `kind`, `phase`, `destructive`,
  `reason`), `summary`, `published_nonce` (a fresh 32-hex-character nonce per
  publication).
- **`strata.history.json`** — an append-only JSONL file, one record per plan
  publication or apply invocation. Each record carries `artifact_hash` (or
  `null`), `published_nonce` (or `null`), `target` (or `null` for a refusal
  before the connection could be opened), `objects` applied or attempted,
  `last_attempted_batch` and `commit_state` (`confirmed`, `unknown`, or
  `none`), `timestamp`, and `outcome` (`published`, `success`, `failure`,
  `interrupted`, or `refused`).

The history file is validated before any append — a read or parse failure is
reported with a non-zero exit and no record is appended; committed work is left
intact. A damaged file is for hand-restoration, never automated repair —
restore by hand and re-run `strata plan`.

## Worked example

```sh
cd my-project
# The URL path names a named SQL Server instance; the database is the
# `database` query parameter.
export STRATA_MSSQL_DSN="sqlserver://user:pass@127.0.0.1:1433?database=mydb"

strata init                     # creates strata.hcl (never overwrites)
# edit strata.hcl to the desired state
strata validate                 # exit 0: "strata.hcl is valid"
strata plan mydb                # writes strata.plan.json + publication record
strata apply mydb               # prints the exact artifact; confirm "y"
                                #   or: strata apply mydb --yes (after reviewing)
strata status mydb              # "no drift", last apply: success — exit 0
```
