# schema-alignment-workflow Specification

## Purpose

The workflow from initialization through status, with a human review gate and an immutable, hash-locked artifact: developers apply only the SQL they reviewed, not a recomputed delta. SQL Server only in v0.1.

## Requirements

### Requirement: Plan renders an approval-ready artifact
`strata plan` SHALL compute the delta from a fresh live snapshot (deadline default 30 seconds) and write `strata.plan.json` at the project root, atomically — temporary file, then rename, every publication carrying a fresh nonce — then append the publication record and report success. Operations that cannot run inside a user transaction SHALL be refused at plan time — the whole plan refuses and no partial artifact is written. SQL Server only in v0.1.

#### Scenario: A non-empty plan writes a complete artifact
- **WHEN** the developer runs `strata plan` against a database that differs from the desired state
- **THEN** the artifact file is written, containing the payload and all hashes, per-delta risk classifications, the plan-level classification, and the change summary, the publication record is appended, and the CLI exits 0

#### Scenario: An empty plan writes an explicitly empty artifact
- **WHEN** the developer runs `strata plan` against a database that already matches the desired state
- **THEN** the artifact contains an empty payload, an empty summary, and the plan-level classification `non-destructive`, the publication record is appended, and the CLI exits 0

#### Scenario: A plan with an incompatible operation refuses the whole plan
- **WHEN** the plan contains an operation that cannot run inside a user transaction
- **THEN** the whole plan is refused: no artifact is written, no publication record is appended, the previous artifact is left untouched, the CLI names each incompatible object and the reason, and exits non-zero

#### Scenario: A failed plan leaves the previous artifact untouched
- **WHEN** the developer runs `strata plan` and the live snapshot fails, stalls, is cancelled, or the artifact cannot be written
- **THEN** no new artifact is presented for apply, the CLI names the failure and exits non-zero, and any pre-existing artifact is left untouched

#### Scenario: A plan whose history cannot be read or parsed refuses to publish
- **WHEN** the history file cannot be read or is malformed at append time
- **THEN** the CLI names the failure, exits non-zero, and the published artifact is left ineligible for apply — the developer is expected to restore the file by hand and re-run `strata plan`

#### Scenario: A plan whose publication record cannot be appended
- **WHEN** the artifact is renamed but the publication record cannot be appended (write failure, missing record, or a cancellation between the rename and the append)
- **THEN** the CLI reports the write failure and exits non-zero; the new artifact remains on disk with an unannounced nonce, and `strata apply` refuses it (publication unconfirmed) — the developer re-runs `strata plan`

### Requirement: The artifact is immutable and reviewable
The artifact SHALL carry the target identity, the desired-state and live-snapshot hashes, the ordered delta SQL (the payload), the payload hash, the per-delta and plan-level classifications, the change summary, and the `published_nonce`. SQL Server only in v0.1. The artifact is the unit of review — any change to the payload or hashes means it no longer matches what was reviewed; an empty delta writes an explicitly empty artifact.

#### Scenario: A non-empty artifact carries full metadata
- **WHEN** the plan renders a complete artifact for a non-empty delta
- **THEN** the artifact contains the target identity, the desired-state file hash, the live snapshot hash, the ordered delta SQL, the payload hash, per-delta and plan-level classifications, the change summary, and the `published_nonce`

### Requirement: Apply requires the approved artifact, hash-locked
`strata apply` SHALL verify the target identity, desired-state hash, payload hash, and live-snapshot hash against the current desired-state file, live database, and target immediately before running; any mismatch aborts with no batch executed. External DDL between batch commits is out of scope. SQL Server only in v0.1.

#### Scenario: Apply refuses a stale desired-state file
- **WHEN** the developer runs `strata apply` and the current desired-state file differs from the hash recorded in the artifact
- **THEN** no approved payload is executed, the CLI names the hash mismatch, and exits non-zero

#### Scenario: Apply refuses a tampered payload
- **WHEN** the developer runs `strata apply` and the payload embedded in the artifact does not match its recorded hash
- **THEN** no approved payload is executed, the CLI names the payload mismatch, and exits non-zero

#### Scenario: Apply refuses a drifted live database
- **WHEN** the developer runs `strata apply` and the live database no longer matches the snapshot hash recorded in the artifact
- **THEN** no approved payload is executed, the CLI names the baseline mismatch, and exits non-zero

#### Scenario: Apply refuses a wrong-target artifact
- **WHEN** the developer runs `strata apply` and the current connection does not target the server instance and database recorded in the artifact
- **THEN** no approved payload is executed, the CLI names the target mismatch, and exits non-zero

#### Scenario: Apply refuses an unconfirmed or unpublished artifact
- **WHEN** the approved artifact has no `published` record in `strata.history.json` whose nonce equals the artifact's stored nonce and whose recorded hash equals the artifact hash recomputed from the artifact's contents
- **THEN** no approved payload is executed, the CLI names the missing or unmatched publication record, and exits non-zero

#### Scenario: Apply refuses a consumed artifact
- **WHEN** the developer runs `strata apply` and the artifact was already used by an apply invocation (success, failure, or interruption)
- **THEN** no approved payload is executed, the CLI names the consumed artifact, and exits non-zero

### Requirement: Apply requires explicit approval
Apply SHALL require explicit approval — an interactive confirmation (the CLI prints the payload and the change summary, including each delta's risk classification, before the developer confirms) or the `--yes` flag. `--yes` constitutes the settled-attempt attestation; the pipeline SHALL review the exact artifact (payload and hashes) before applying. SQL Server only in v0.1.

#### Scenario: Apply requires explicit approval
- **WHEN** the developer runs `strata apply` without `--yes` and without an interactive confirmation
- **THEN** the CLI prints the payload and change summary and exits non-zero; no approved payload is executed

#### Scenario: A plan that replaces a reviewed plan is not applied by --yes without re-review
- **WHEN** a pipeline runs `strata apply --yes` for a plan that replaced a previously reviewed plan
- **THEN** the pipeline SHALL NOT apply it without first re-reviewing the exact artifact — the payload and hashes of the new plan; the CLI's `--yes` flag attests the review happened, it is not itself the review

#### Scenario: Apply executes after interactive approval
- **WHEN** the developer runs `strata apply` and confirms after the CLI prints the payload and change summary
- **THEN** the CLI executes exactly the SQL stored in the approved artifact

### Requirement: Apply executes the approved plan verbatim, stopping on failure
`strata apply` SHALL execute the approved payload batch by batch, in the recorded order, each batch in its own transaction scope. SQL Server only in v0.1. A failed batch SHALL roll back its own effects; after a failure, no further batch is executed and the CLI names the failing batch and exits non-zero. The baseline verification uses read-only queries and is not part of the approved payload. Every phase is bounded by an observable timeout, default 30 seconds.

#### Scenario: Apply runs the approved SQL verbatim
- **WHEN** the approved artifact matches the desired-state file, the live database, and the target identity, and the developer has confirmed
- **THEN** the approved payload is executed exactly as recorded, in order, and a successful non-empty plan exits 0 with a summary of the objects applied

#### Scenario: Apply stops at a failure
- **WHEN** a batch in the approved plan fails
- **THEN** no batch after the failing one is executed, the CLI names the failing batch, and exits non-zero; whatever committed before the failure remains committed

#### Scenario: Interrupted apply is reported honestly
- **WHEN** the connection is lost, the CLI is interrupted, or execution stalls during the execution phase of an apply — once at least one batch has been attempted, or once an empty plan leaves preflight and any batch (if any) would be attempted
- **THEN** no further batch is executed, the CLI reports what it was executing; each executed batch records `confirmed`; a batch that failed and rolled back records `none`; a batch whose commit state is unknown records `unknown`; if cancellation arrives between batches or after the last batch but before the terminal record is appended, the outcome is recorded as `interrupted` with the confirmed state of every executed batch — and a rolled-back batch is recorded as rolled back, not confirmed — the CLI exits non-zero and never reports success for an unconfirmed batch

#### Scenario: Preflight interruption is a refusal
- **WHEN** the connection is lost, the CLI is interrupted, or the preflight stalls — including cancellation that arrives after the last preflight check but before the first batch is attempted — before the first batch is attempted — for an empty plan, the preflight ends when the final confirmation is received (`--yes` constitutes that confirmation for preflight purposes)
- **THEN** the CLI records a `refused` history entry with zero batches attempted, exits non-zero, and never executes a batch

#### Scenario: An approved empty plan is a no-op
- **WHEN** the developer applies an approved artifact with an empty payload
- **THEN** no batches are executed, the CLI prints a no-op summary, records a `success` history entry with zero objects applied, and the artifact is consumed (the approved payload was executed, and the record exists) — if the history entry cannot be appended, the CLI reports the write failure and exits non-zero, and the record is not written

### Requirement: Apply runs under an exclusive lock
`strata apply` SHALL hold an exclusive lock — from the eligibility check through the terminal history append — and SHALL refuse a second concurrent apply for the same project (same project root, same target) while the lock is held. SQL Server only in v0.1.

#### Scenario: A concurrent apply is refused
- **WHEN** a second apply invocation targets the same project while the first apply is still in flight
- **THEN** the second invocation is refused — the CLI names the in-flight apply, exits non-zero, and no approved payload is executed

### Requirement: Rerun requires a fresh plan after settling
An artifact SHALL be consumed when the approved payload is executed or is recorded as interrupted — the consumption record carries the same `published_nonce` as the artifact; a preflight refusal does not consume it. `strata apply` SHALL refuse the artifact if a record with the artifact's `published_nonce` and outcome `success`, `failure`, or `interrupted` exists. SQL Server only in v0.1.

#### Scenario: Rerun after failure requires a fresh plan
- **WHEN** an apply executes and fails, is interrupted, or succeeds and the developer reruns `strata apply` with the stale artifact
- **THEN** no approved payload is executed and the CLI names the consumed artifact; a fresh `strata plan` must be produced, approved, and applied. A preflight refusal does not consume the artifact — the developer may re-approve and rerun against the unchanged artifact. If the history write failed and the terminal record is absent, the artifact may appear eligible again — the CLI names the write failure, and the developer is expected to produce a fresh plan and inspect the database state rather than assume eligibility. If the history file is malformed, both plan and apply fail with a named error and no record is appended; the CLI never repairs history — the developer is expected to restore the file by hand (backup and repair) before re-planning

#### Scenario: A fresh plan supersedes a consumed artifact
- **WHEN** a `strata plan` publishes the same content as a consumed artifact
- **THEN** the publication record is written under a new `published_nonce`, so the artifact is eligible again, and `strata apply` may run the freshly published artifact after review

#### Scenario: A history file that cannot be read stops apply
- **WHEN** the developer runs `strata apply` and the history file cannot be read or is malformed
- **THEN** the CLI fails with a named error and no statements are executed

#### Scenario: Rerun after preflight refusal is eligibility-preserving
- **WHEN** an apply is refused in preflight and the reviewer re-approves and reruns
- **THEN** no batch is executed for the refusal itself, and `strata apply` may run the same artifact — the refusal records `refused` and does not consume it

### Requirement: The review step attests the prior attempt settled
The reviewer SHALL attest at the review step — required in every approval mode, including `--yes` — that the prior attempt genuinely settled: a plan whose snapshot was taken while a prior attempt was in flight is not reviewable and must not be approved. When there is no prior attempt to settle, the attestation is vacuous and any approval is valid. SQL Server only in v0.1.

#### Scenario: A plan taken while an attempt is in flight is not reviewable
- **WHEN** the developer attempts to review and apply a plan whose snapshot was taken while a prior apply attempt was still in flight
- **THEN** the review step requires the reviewer to attest that the prior attempt settled before the plan can be approved; the attestation cannot be completed, and no apply may proceed

### Requirement: Status reports drift, reading the artifact history
`strata status` SHALL compare the live SQL Server database against the desired-state file and report what differs — objects missing, extra (supported kinds only), or changed in definition — as a readable summary, exiting 0 on no drift and non-zero on drift, under an observable bound on the live-metadata read (default 30 seconds). An unreadable or malformed history file is reported as "unavailable", never as a failure. SQL Server only in v0.1.

#### Scenario: Status reports drift
- **WHEN** the developer runs `strata status` and the database differs in a declared object
- **THEN** a readable summary of the drift is written to the console, the last recorded apply outcome for this target is shown, and the exit code is non-zero

#### Scenario: Status confirms no drift
- **WHEN** the developer runs `strata status` and the database matches the desired state
- **THEN** a no-drift summary is written to the console, the last recorded apply outcome for this target is shown, and the exit code is 0

#### Scenario: Status reports extra objects
- **WHEN** the developer runs `strata status` and the database contains a supported object the file does not declare (engine-derived and unsupported objects are never reported as extra)
- **THEN** the object is reported as extra in the drift summary and the exit code is non-zero

#### Scenario: Status reports the last recorded apply
- **WHEN** the history file is readable and an apply has been recorded for this target
- **THEN** the last recorded apply outcome is shown

#### Scenario: Status reports no apply yet
- **WHEN** the history file is readable and no apply has been recorded for this target
- **THEN** "none recorded" is shown

#### Scenario: Status reports an unavailable history file
- **WHEN** the history file cannot be read or is malformed
- **THEN** the CLI reports the outcome as "unavailable", never as a failure

#### Scenario: Status fails on a stalled live read
- **WHEN** the live metadata read stalls past the bound
- **THEN** the CLI names the stalled read, exits non-zero, and no stale drift is reported

### Requirement: Apply records a history entry
After every `strata apply` invocation the CLI SHALL append one record to `strata.history.json` via a single append-mode write — overlapping writers do not clobber each other's records; plan publication appends one record after the rename, with the same single-append write. The file is validated before append; any read or parse failure is reported with a non-zero exit, leaving any committed work intact. The CLI never rewrites or repairs history by itself. SQL Server only in v0.1.

#### Scenario: A history record carries the operation's contract
- **WHEN** a record is appended
- **THEN** it carries the artifact hash (or `null` if missing or malformed), the `published_nonce` (or `null`), the target identity (or `null` for a refusal before the connection can be opened), the objects applied or attempted, the last attempted batch and its commit state (`confirmed`, `unknown`, or `none`), the timestamp, and the outcome (`published`, `success`, `failure`, `interrupted`, or `refused`)

#### Scenario: A successful apply records a history entry
- **WHEN** the approved plan applies successfully
- **THEN** a history record with the artifact hash, target identity, objects applied, last attempted batch and `confirmed` commit state, timestamp, and `success` is written; in an empty plan the record is `success` with zero objects applied and `none` last attempted batch

#### Scenario: A failed apply records a history entry
- **WHEN** the approved plan fails after committing some batches
- **THEN** a history record with the artifact hash, target identity, objects applied, last attempted batch and `none` (rolled back) commit state, timestamp, and `failure` is written

#### Scenario: A refused apply records a history entry
- **WHEN** the approved plan is refused because it is stale, consumed, or mismatched
- **THEN** a history record with the artifact hash (or `null`), target identity, and the outcome `refused` is written

#### Scenario: An interrupted apply records a history entry
- **WHEN** an apply is interrupted during the execution phase
- **THEN** a history record with the artifact hash, target identity, objects applied, timestamp, and the outcome `interrupted` is written; a batch whose commit was confirmed records `confirmed`, a batch that failed and rolled back records `none`, and a batch whose commit state is unknown records `unknown`, and the last attempted batch is whatever was actually in flight; if cancellation arrives between batches, the last attempted batch was already confirmed and the outcome is recorded as `interrupted` with the confirmed state; a preflight interruption records `refused` with a `none` last attempted batch

### Requirement: Errors are readable and non-destructive
Failures (invalid desired-state file, unsupported engine, missing or malformed artifact, SQL errors) SHALL produce a readable message naming what failed; the exit code SHALL be non-zero; no approved payload is executed when a preflight check fails. SQL Server only in v0.1.

#### Scenario: Unknown engine is rejected before any connection
- **WHEN** the CLI is invoked to target an engine other than SQL Server
- **THEN** the CLI names the rejected engine, exits non-zero, and opens no connection to any database

#### Scenario: Invalid desired-state file stops the run before connect
- **WHEN** `strata plan`, `strata apply`, or `strata status` is invoked and the desired-state file is missing, unreadable, or invalid
- **THEN** the error names the invalid declaration, the exit code is non-zero, and no database connection is opened. First-run `strata init` is exempt — the file does not exist yet

#### Scenario: Malformed artifact stops an apply
- **WHEN** `strata apply` is invoked with a missing or malformed artifact (missing file, missing fields, invalid JSON)
- **THEN** the CLI names the malformed artifact, exits non-zero, and no statements are executed

### Requirement: Status reports schema-qualified fidelity
For SQL Server, `strata status` SHALL identify schema-scoped supported objects by schema-qualified identity, schemas by their database-scoped names, and DDL triggers by their database-scoped names. It SHALL compare the same explicit definition facts as planning and distinguish missing, extra, and changed objects across all declared and live user schemas. Status never writes an artifact, appends history, or changes the database.

#### Scenario: Same-name objects in two schemas
- **WHEN** `dbo.events` matches its declaration and `audit.events` differs only in an explicitly declared filtered index, while both tables are declared
- **THEN** `strata status` names `audit.events` and its changed index, does not report `dbo.events` as changed or extra, exits 2, and leaves files and database untouched

#### Scenario: Extra object in another schema
- **WHEN** `dbo.events` is declared and `audit.events` is a supported live table with no matching declaration
- **THEN** `strata status` reports `audit.events` as extra, exits 2, and does not mistake it for the declared `dbo.events`

#### Scenario: Missing qualified object is not satisfied by a namesake
- **WHEN** `audit.events` is declared and missing live while `dbo.events` exists
- **THEN** `strata status` reports `audit.events` as missing, exits 2, and does not use `dbo.events` to satisfy it

#### Scenario: Complete alignment across schemas
- **WHEN** all supported live objects in every user schema and their explicit definition facts match the file, with no supported extras in any user schema
- **THEN** `strata status` reports no drift, exits 0, and shows the last recorded apply outcome under the existing history rules

### Requirement: Status does not assert alignment from incomplete metadata
When a supported SQL Server object's identity or definition cannot be verified, catalog completeness cannot be established, or an object's kind cannot be verified as outside scope, `strata status` SHALL name the blocker and exit 2 rather than claim no drift or a complete drift list. A failed or timed-out read SHALL abort the in-flight query and release its locks before exiting. Status SHALL NOT rewrite files, append history, or change the database; a rerun reads fresh metadata.

#### Scenario: Protected definition prevents comparison
- **WHEN** the current login cannot read a supported object's definition needed to compare it to its declaration
- **THEN** `strata status` names the qualified object and missing fact, exits 2, reports no unqualified no-drift conclusion, and leaves the desired file, plan artifact, history, and database unchanged

#### Scenario: Incomplete catalog visibility
- **WHEN** the current login cannot establish that all supported objects are visible, or cannot verify an object's kind as outside the supported set
- **THEN** `strata status` identifies the inaccessible scope or object, exits 2, and never reports no drift based only on the visible subset

#### Scenario: Stalled read is aborted
- **WHEN** a metadata read times out or is cancelled during `strata status`
- **THEN** the CLI aborts the in-flight query and releases its locks before exiting 2; a rerun starts a fresh read without waiting on the abandoned one

#### Scenario: Read succeeds after access is restored
- **WHEN** metadata access is restored after a blocked status invocation and `strata status` is rerun
- **THEN** the rerun reads a fresh complete snapshot, reports the actual drift or alignment with the usual exit code, and does not reuse the blocked result

### Requirement: Apply preflight binds newly tracked facts
SQL Server `strata apply` SHALL compare the current complete snapshot hash with the reviewed artifact using all fidelity facts covered by the snapshot. It SHALL not run an approved payload against a changed baseline, even if an older comparison would have ignored the change. The artifact and append-only history formats remain unchanged.

#### Scenario: Index definition changes after review
- **WHEN** a plan is published and reviewed, then a live index key direction or filter changes before `strata apply`
- **THEN** apply rejects the snapshot-hash mismatch before executing an approved payload batch, exits 2, and writes the usual refused history record without consuming the artifact; a fresh plan is needed for the changed baseline

#### Scenario: Preflight metadata becomes inaccessible
- **WHEN** an artifact is published and reviewed but the login loses access to a supported definition before `strata apply` completes preflight
- **THEN** apply names the inaccessible fact, exits 2 without executing any approved payload batch or changing the database, appends the usual refused history record, and does not consume the artifact; after access is restored, preflight is repeated against a fresh snapshot before a rerun can execute it

#### Scenario: Stalled apply preflight releases the read and lock
- **WHEN** an approved artifact's preflight metadata read times out or is cancelled before any payload batch executes
- **THEN** apply aborts the in-flight query, releases its database locks and exclusive project apply lock, names the stalled step, exits 2, appends the usual refused history record without consuming the artifact, and changes no database object; a rerun obtains a fresh snapshot after the read is settled
