# sql-server-schema-diff Specification

## Purpose

Strata compares the declared target state against the live SQL Server database and renders an ordered delta of SQL that brings the database to the declared state. SQL Server only in v0.1.

## Requirements

### Requirement: Structural objects are compared structurally
Schemas, tables, columns, indexes, data types, and sequences are compared structurally. Any difference SHALL produce a delta for that object. SQL Server only in v0.1.
#### Scenario: Structural per-kind comparison
- **WHEN** the planner compares a supported structural object
- **THEN** columns are compared by name, type, collation, nullability, identity (seed and increment), computed expression and PERSISTED, sparse, temporal, partitioned, and default/check constraints; indexes by kind, key columns, key direction, included columns, clustering, uniqueness, and filtering; data types by name and base definition; sequences by start, increment, min, max, CYCLE behavior, owner schema, and data type

#### Scenario: Structural drift is detected
- **WHEN** the live database's table `users` has a different column set than the file declares
- **THEN** the plan includes a delta for table `users` that brings the column set to the declared set

#### Scenario: Index definition is compared in full
- **WHEN** the live database's index differs from the declared index (key direction, included columns, clustering, uniqueness, or filtering — collation is a property of the column and is caught by the column delta)
- **THEN** the plan includes a delta for that index

### Requirement: Constraints are compared structurally
Constraints SHALL be compared by kind, columns, folded expression, enabled state, and referenced columns and delete/update actions — for foreign keys, the referenced table's identity. Expression comparison uses the folded form. SQL Server only in v0.1.
#### Scenario: A disabled or untrusted constraint is reported as drift
- **WHEN** the live database's constraint is the same definition as declared but is disabled (NOCHECK), or enabled but untrusted (not validated over existing rows)
- **THEN** the plan includes a delta to re-enable the constraint — for a foreign key, `ALTER TABLE … WITH CHECK CHECK CONSTRAINT …`; for a check constraint, `ALTER TABLE … WITH CHECK CHECK CONSTRAINT …`; both re-enable and validate existing rows at apply time. On success the constraint is enabled and trusted (validated over existing rows) and drift is resolved only after apply; if validation fails at apply time — an orphan row for a foreign key, a predicate-violating row for a check constraint — the apply fails: earlier committed work stays committed, the CLI exits non-zero, and the operator is expected to correct the invalid rows and re-plan. If the terminal history write also failed, the artifact may appear eligible — the operator is expected to inspect the database state and re-plan with fresh data

### Requirement: Synonyms are compared structurally
Synonyms SHALL be compared by base object, schema, and target form. Three- or four-part references are rejected at validate time. A live synonym whose recorded target is a three- or four-part form SHALL be treated as unsupported — named and skipped — unless its name matches a synonym declared in the file, in which case the plan fails as a blocker. SQL Server only in v0.1.
#### Scenario: Synonym drift is detected
- **WHEN** the live database's supported synonym — a two-part target referring to a plain schema-qualified base object, with no three- or four-part target — points at a different base object than the file declares
- **THEN** the plan includes a delta for that synonym

#### Scenario: A four-part live synonym is named and skipped
- **WHEN** the live database contains a synonym whose recorded target is a three- or four-part form and its name does not match a declared synonym
- **THEN** the plan names it as skipped and never includes a delta that retargets or drops it

#### Scenario: A cross-database live synonym whose name matches a declaration is a blocker
- **WHEN** the live database contains a synonym whose recorded target is a three- or four-part form and the name of that synonym matches a synonym declared in the file
- **THEN** the plan fails naming the synonym — it is treated as a blocker, not a skip; no artifact is written, no delta that depends on that synonym is rendered, the CLI names the object and the reason, and exits non-zero

### Requirement: Procedural objects are compared by normalized text
Stored procedures, functions, triggers, and views SHALL be compared by normalized text: comments and whitespace folded; quoted identifiers and string literals preserved exactly; unquoted identifiers compared byte-exactly. Live definition settings are preserved on emit; new objects are emitted under QUOTED_IDENTIFIER=ON and ANSI_NULLS=ON. A churn-only change SHALL NOT produce a delta. SQL Server only in v0.1.
#### Scenario: Formatting-only change produces no delta
- **WHEN** the developer reformats a stored procedure body without changing its statements, quoted identifiers, or string literals and without changing any unquoted identifier
- **THEN** no delta for that procedure is produced

#### Scenario: A body change produces a delta
- **WHEN** the developer changes a statement in a stored procedure body, a quoted identifier, or a string literal
- **THEN** the plan includes a delta for that procedure and the body is replaced

#### Scenario: An identifier case change is detected
- **WHEN** the developer changes an unquoted identifier's case
- **THEN** the plan includes a delta for that object

### Requirement: Teardown never silently loses permissions
A delta that must tear down a live object with live permissions SHALL NOT be rendered in v0.1; nor SHALL one that tears down a signed module (SQL Server drops the module signature on definition change and the permissions it supplied are gone — whether or not the object carries explicit grants). The plan fails the whole plan — no artifact is written, the CLI names the object and the reason, and exits non-zero. SQL Server only in v0.1.
#### Scenario: Permission loss fails the whole plan
- **WHEN** a live function with an explicit SELECT grant must be torn down and rebuilt to change its definition
- **THEN** the plan refuses, no artifact is written, and the CLI names the function and the permission-loss reason

### Requirement: Engine-derived objects are never declared
Temporal history tables and partition functions and schemes SHALL be derived from the declared tables by the engine, never declared, and appear in the delta only as part of the parent table's delta. Existing history rows SHALL NOT be discarded; no plan SHALL remove a history table or disable SYSTEM_VERSIONING — a temporal change that requires disabling SYSTEM_VERSIONING is refused, and no plan SHALL split a batch in a way that leaves SYSTEM_VERSIONING off. SQL Server only in v0.1.
#### Scenario: A new temporal table produces its history table
- **WHEN** the developer declares a new temporal table
- **THEN** the delta for that table includes the history table creation in the same delta, and no history table appears as a separate declared object

#### Scenario: A temporal change requiring a SYSTEM_VERSIONING disable is refused
- **WHEN** a change to a temporal table's declared partitioning or columns requires disabling SYSTEM_VERSIONING
- **THEN** the plan refuses: no artifact is written, the CLI names the table and the reason, and exits non-zero

#### Scenario: An aligned temporal table produces no history delta
- **WHEN** the developer declares a temporal table whose live history table is already aligned with the declared definition
- **THEN** the delta for that table contains no history-table recreation

#### Scenario: A partitioned table reuses its scheme
- **WHEN** a partition function or scheme already exists with a matching definition
- **THEN** the delta for the partitioned table reuses it and does not rebuild it

### Requirement: A shared partition function change is visible, or refused
A shared partition function SHALL be reused when the declared definition matches; a change SHALL be emitted as one delta whose all consumers are named, and applied consumers SHALL remain within their declared partitioning. When a parent table's partitioning requires a definition change, the delta SHALL include the function delta and the affected tables and indexes. A change that would repartition a consumer beyond its declared partitioning SHALL be refused. SQL Server only in v0.1.
#### Scenario: An altered shared partition function is visible
- **WHEN** a parent table's partitioning requires a partition function whose definition must change, and every consumer of that function declares partitioning consistent with the desired definition
- **THEN** the delta includes the function delta and every table and index that uses it, and the summary names them

#### Scenario: A partition function change updates every attached scheme
- **WHEN** a parent table's partitioning requires a partition function whose definition must change and the delta emits a SPLIT RANGE
- **THEN** the delta includes the function change and every scheme attached to that function — including a scheme with no table or index attached — with its NEXT USED filegroup set before every SPLIT RANGE that references it (SQL Server reads NEXT USED from the scheme at the moment the split executes): where the scheme already has a NEXT USED, the delta sets it to the scheme's existing filegroup; where the scheme has no existing NEXT USED, the plan refuses — no artifact is written, the CLI names the scheme and the reason, and exits non-zero; the plan names the schemes and the reason

#### Scenario: An altered shared partition function is refused
- **WHEN** a parent table's partitioning requires a partition function whose definition would violate a consumer's declared partitioning, or a live consumer has no declared partitioning or cannot be read
- **THEN** the plan is refused: no artifact is written, the CLI names the function and every excluded or undeclared consumer — any live consumer whose partitioning would be violated, whose declaration could not be read, or that has no declared partitioning — with the reason, and exits non-zero

### Requirement: Delta is ordered to be applyable
The rendered delta SHALL be ordered so that applying it in sequence performs the declared changes, with `GO` separators at object boundaries only. The planner SHALL compute a dependency-aware order over the declared dependency graph — not a fixed object-kind order — and the ordering SHALL be satisfiable: a cycle or unsatisfiable ordering is reported and no plan is rendered. SQL Server only in v0.1.
#### Scenario: The plan is ordered as a topological sort
- **WHEN** the plan is rendered
- **THEN** the delta SQL is ordered by declared dependencies — a view appears after its referenced tables and functions, and partition objects appear before the table that declares them — and applying the delta in order attempts the declared changes; data-dependent outcomes (e.g. duplicate rows blocking a unique constraint) are reported at apply time, never hidden in the plan

#### Scenario: Dependent teardown and restore is once per plan
- **WHEN** a change requires dependent objects to be removed or altered first
- **THEN** the teardown and restore of those dependents SHALL be included once per plan — not once per affected parent — ordered so dependents do not block the change and are restored to their declared definitions after it; a dependent object itself changed is restored to its declared definition; a dependent no longer declared is dropped by its own delta, not silently restored; unchanged objects are never rendered as primary deltas

#### Scenario: Partition objects precede the objects that use them
- **WHEN** the plan includes a newly partitioned table
- **THEN** the partition function and scheme appear before the table that declares them

#### Scenario: An unsatisfiable ordering is reported, not silently rendered
- **WHEN** declared dependencies cannot be ordered (a cycle, or a reference that cannot resolve)
- **THEN** the CLI names the blocker, exits non-zero, and writes no artifact

### Requirement: Indexed views keep their indexes across a rebuild
Any re-creation of an indexed view (ALTER VIEW, DROP VIEW and CREATE VIEW, or dependency teardown) SHALL re-create every declared index on the view — unique clustered first, then nonclustered — in the same batch as the view, with the session settings emitted, so a failed batch rolls back view and indexes together. Rebuilding with live permissions refuses the plan rather than emit the drop. SQL Server only in v0.1.
#### Scenario: An indexed view is restored with its indexes
- **WHEN** a table change, a view-body change, or a dependency teardown re-creates an indexed view
- **THEN** every declared index on the view — unique clustered and every nonclustered — is re-created in the same delta with the required session settings emitted, the unique clustered index re-created before any nonclustered index, and the index removal is named in the change summary

### Requirement: Teardown and restore preserve point-in-time objects
The point-in-time settings of each module the plan tears down and restores SHALL be captured from the live object before teardown and emitted with the restored module — a restored module never appears under a default setting. SQL Server only in v0.1.
#### Scenario: A restored module keeps its settings
- **WHEN** the plan tears down and restores a module whose live definition carries non-default settings
- **THEN** the restored module is emitted with those captured settings, and the change summary names the preservation

### Requirement: Publication failure behaves like cancellation
A publication failure (write error, or a rename failure before the rename) SHALL behave identically to a cancellation: the previous artifact left untouched, the temporary file removed (or named as a cleanup failure), and the CLI names the failure and exits non-zero. After the rename, the new artifact is complete and replaces the previous one — it remains ineligible for apply until the publication record for its nonce is appended and matched by `strata apply`. SQL Server only in v0.1.
#### Scenario: A denied cleanup reports the failure
- **WHEN** a publication failure occurs before the rename (write error or cancelled write) and the temporary file cannot be removed
- **THEN** the CLI reports the leftover path as a cleanup failure, exits non-zero, and the previous artifact is untouched

### Requirement: Binary risk classification per delta
Every primary delta and the once-per-plan teardown/restore of unchanged dependents SHALL be classified `non-destructive` or `destructive`, determined by the operations the plan actually emits — never by final-state equivalence. The plan-level classification SHALL be destructive when any delta or auxiliary operation is destructive. SQL Server only in v0.1.
#### Scenario: Destructive operations
- **WHEN** a delta contains a drop or removal, a column or constraint removal, a type-narrowing redefinition, a drop-and-recreate of an object, a partition-scheme replacement, or any equivalent destructive operation — history-table replacement is not renderable and is refused, never classified and rendered
- **THEN** the delta is classified destructive — and rendered; destructive classification is not itself a refusal
- **WHEN** a procedure change is emitted as an ALTER and the procedure is not signed, or as drop and recreate and the procedure is not signed
- **THEN** the delta is classified non-destructive (ALTER, unsigned) or destructive (drop and recreate) and rendered; an in-place change to a signed module is the refusal: the plan fails the whole plan — no artifact is written, the CLI names the module and the reason, and exits non-zero

#### Scenario: A dropped column is flagged destructive
- **WHEN** the developer removes a column from a declared table
- **THEN** the delta for that table is classified destructive

#### Scenario: A created index is flagged non-destructive
- **WHEN** the developer adds a new index to a declared table
- **THEN** the delta for that index is classified non-destructive

#### Scenario: A changed stored procedure is classified by its emitted operation
- **WHEN** the developer changes a stored procedure body and the planner emits an ALTER PROCEDURE and the procedure is not signed
- **THEN** the delta for that procedure is classified non-destructive
- **WHEN** the change cannot be emitted as an ALTER and is emitted as drop and recreate and the procedure is not signed
- **THEN** the delta for that procedure is classified destructive and rendered
- **WHEN** the change is an in-place change to a signed module
- **THEN** the plan is refused — no artifact is written, the CLI names the procedure and the reason, and exits non-zero

#### Scenario: A parent delta inherits destructive child operations
- **WHEN** a table's delta contains a child operation classified destructive
- **THEN** the table's delta is classified destructive

### Requirement: Delta is computed from a live snapshot, or not at all
The delta SHALL be computed by reading a fresh, read-only snapshot of the live database on every run — never a mutation. The snapshot is not transactionally consistent; the artifact's snapshot hash proves self-consistency of the plan, not of the live database; the apply-time preflight re-verifies the baseline. If catalog visibility cannot be established as complete, the plan fails naming what could not be read. SQL Server only in v0.1.
#### Scenario: Unreachable database produces no plan
- **WHEN** the developer runs `strata plan` and the database is unreachable
- **THEN** no plan artifact is written, the CLI names the failure, and exits non-zero

#### Scenario: A read stall produces no plan
- **WHEN** a metadata read stalls past the bound or is cancelled
- **THEN** no plan artifact is written, the CLI names the stalled step, and exits non-zero; any pre-existing artifact is left untouched

### Requirement: Completeness is a hard requirement
Every declared object and every live object that is a supported kind — and every live object whose kind cannot be verified as outside the supported set — SHALL be readable and complete on a fresh snapshot; if catalog visibility cannot be established, the plan fails naming what could not be read. The snapshot is bounded (default 30 seconds): an unreachable database, a stalled read, or a cancellation fails the plan and leaves any existing artifact untouched. SQL Server only in v0.1.
#### Scenario: Completeness cannot be established
- **WHEN** the planner cannot read complete metadata for a supported object (insufficient permissions, an encrypted module, incomplete catalog visibility)
- **THEN** the plan fails with a diagnostic naming what could not be read, exits non-zero, and no artifact is written

### Requirement: The plan is computed before publication
The only file writes the plan makes SHALL be the artifact and the publication record in `strata.history.json` — appended after the rename, via a single append-mode write. If the record cannot be appended, the CLI reports the write failure and exits non-zero; `strata apply` refuses the artifact because no `published` record matches its nonce — the developer re-runs `strata plan`. SQL Server only in v0.1.
#### Scenario: A next plan cleans up a stale temporary file
- **WHEN** a plan fails during artifact publication (cancelled, write error, or crash before or just after the rename)
- **THEN** no partial artifact is left visible at the project root. Before the rename, the previous artifact is untouched. After the rename, the new artifact is complete — after the rename, a publication-record append failure leaves an ineligible artifact on disk (no fresh `published` record); re-running the plan is the recovery. A stale `.new` temporary file is removed by the next run; if removal is denied, the plan command reports the cleanup failure naming the path, exits non-zero, and does not publish a replacement artifact

### Requirement: A stalled read is aborted
When a metadata read stalls or the plan is cancelled, the CLI SHALL abort the in-flight read (and its transaction or connection) before exiting — the read's locks are released, the database is otherwise unchanged, and a rerun starts clean. SQL Server only in v0.1.
#### Scenario: A stalled read releases locks
- **WHEN** a metadata read stalls past the bound or the plan is cancelled mid-read
- **THEN** the CLI aborts the in-flight read, releases its locks, names the stalled step, and exits non-zero — a subsequent plan starts clean

### Requirement: Unsupported live objects are named, not dropped
Objects in the live database that are outside the supported object kinds (including service broker queues) SHALL NOT be dropped and SHALL NOT appear in the delta. They are named in the plan output as skipped; other deltas still apply. SQL Server only in v0.1.
#### Scenario: An unsupported object is skipped but named
- **WHEN** the live database contains an object kind outside v0.1 scope (e.g. an XML schema collection)
- **THEN** the plan names that object as skipped, still renders the remaining delta, and never includes a drop for it

### Requirement: Unverifiable and blocking objects fail the plan
An object whose kind cannot be verified as outside the supported set SHALL NOT be skipped — the plan fails naming it. If skipping an object would block a supported change — e.g. a schema-bound security object built on a function the plan must alter — the plan SHALL NOT render the affected delta: the CLI names the blocker, exits non-zero, and no artifact is written. SQL Server only in v0.1.
#### Scenario: A blocker fails the plan
- **WHEN** an object outside v0.1 scope blocks a required change
- **THEN** the CLI names the blocker and the blocked change, exits non-zero, and writes no artifact
