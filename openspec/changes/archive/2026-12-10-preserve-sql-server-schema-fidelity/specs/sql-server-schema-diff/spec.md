# Spec Delta

## ADDED Requirements

### Requirement: Supported objects are matched by qualified identity
For SQL Server, the planner SHALL match schema-scoped declarations and live objects by schema, kind, and name; parent-owned columns, indexes, and constraints SHALL match under the same schema-qualified parent. Database-scoped DDL triggers SHALL match by their database-scoped identity. Dependency ordering and teardown/restore SHALL use those same identities.

#### Scenario: Equal names in different schemas
- **WHEN** `dbo.events` and `audit.events` both exist and only `audit.events` differs from its declaration
- **THEN** `strata plan` emits a delta only for `audit.events` and never alters or drops `dbo.events` because the names coincide

#### Scenario: Cross-schema dependency and restore
- **WHEN** a declared foreign key or dependent view in `audit` refers to `dbo.events` and a supported change requires dependency teardown
- **THEN** the ordered payload names each qualified parent and dependent exactly once, restores each under its declared schema, and does not substitute a same-named object from another schema

#### Scenario: Database-scoped trigger stays unqualified
- **WHEN** a database-scoped DDL trigger and a schema-scoped DML trigger share a name
- **THEN** comparison and any permitted SQL emission distinguish their scopes; a DDL trigger is not assigned the default schema

### Requirement: Material structural facts survive comparison and emission
SQL Server comparison SHALL include every explicit supported declaration fact and emission SHALL realize it on create or rebuild. Unspecified facts SHALL be preserved from the live definition during unrelated changes; if that is impossible, the whole plan SHALL refuse instead of silently substituting SQL Server defaults.

#### Scenario: Column collation and identity definition
- **WHEN** a column explicitly declares a different collation or identity seed/increment from the live column
- **THEN** `strata plan` reports the qualified column as changed and either emits an executable delta that realizes the exact declared values or refuses a change SQL Server cannot perform safely; it never reports no drift for the explicit difference

#### Scenario: Persisted computed column
- **WHEN** a computed column explicitly declares `persisted = true` but the live column is not persisted
- **THEN** `strata plan` reports the qualified column as changed and either realizes the persistence setting safely or refuses; it never silently recreates the column without `PERSISTED`

#### Scenario: Descending or filtered index changes
- **WHEN** an index explicitly declares a descending key or a filter that differs from live
- **THEN** the plan reports that index as changed and any create/recreate SQL includes its declared key directions and filter

#### Scenario: Unspecified index detail survives a rebuild
- **WHEN** a live index has a descending key and a filter, the declaration omits the corresponding optional attributes, and an explicitly declared uniqueness change requires rebuilding that index
- **THEN** the payload preserves the live direction and filter, or the whole plan refuses naming that index; it never replaces it with an unfiltered ascending index

#### Scenario: Foreign-key actions survive a rebuild
- **WHEN** a live foreign key cascades on delete, the declaration leaves `on_delete` unspecified, and a different declared FK fact requires rebuilding it
- **THEN** the emitted FK retains the cascade action or the plan refuses naming the FK; it never silently emits `NO ACTION`

#### Scenario: Explicit FK actions are compared
- **WHEN** a foreign key explicitly declares `on_delete = "set_null"` or `on_update = "cascade"` and the live action differs
- **THEN** the plan reports the qualified FK as changed and the emitted definition carries the declared SQL Server referential actions

#### Scenario: Sequence data type and alias base
- **WHEN** a declared sequence's explicit `data_type` differs from the live sequence, or a supported alias type's actual underlying base definition differs from its declaration
- **THEN** the plan reports the qualified object and either emits the exact declared definition with its other live facts preserved or refuses; it never treats the alias type's own name as its underlying base

#### Scenario: Used sequence cannot restart on type change
- **WHEN** a sequence has already issued values and a changed explicit `data_type` requires rebuilding it
- **THEN** the payload preserves its next allocation state without reusing an issued value, or `strata plan` refuses naming that sequence and state; it never silently restarts from the declaration's `start`

### Requirement: Supported facts must be provable before publication
A SQL Server snapshot SHALL attest the metadata needed to compare and safely emit each supported object. When visibility, type identity, definition, or a needed live property is incomplete or cannot be represented without semantic loss, `strata plan` SHALL refuse before publishing. Verified unsupported kinds remain skipped under the existing rules; an unknown or supported-but-unverifiable kind SHALL NOT be skipped.

#### Scenario: Incomplete supported metadata
- **WHEN** the current login cannot read a supported index filter, alias type base, module definition, or other fact necessary to compare an in-scope object
- **THEN** `strata plan` names the qualified object and unreadable fact, exits non-zero, writes no new artifact or publication record, leaves the previous artifact untouched, and executes no payload, DDL, or other mutating SQL

#### Scenario: Unrepresentable change cannot lose live state
- **WHEN** a supported object must be rebuilt but a live property or state required for faithful restoration cannot be read, expressed, or preserved
- **THEN** `strata plan` names the qualified object and property, exits non-zero, emits no partial plan, and leaves the database, previous artifact, and publication history untouched; after the blocker is resolved, a rerun reads a fresh snapshot and may publish a complete plan

#### Scenario: Complete aligned snapshot
- **WHEN** all supported objects and their compared facts match the declarations, including explicit key directions, FK actions, and schema identities
- **THEN** `strata plan` publishes the usual explicitly empty artifact and publication record, exits 0, and changes no database object

## MODIFIED Requirements

### Requirement: Structural objects are compared structurally
Schemas, tables, columns, indexes, data types, and sequences SHALL be compared structurally. A difference in a required or explicitly declared fact SHALL produce a delta; an omitted optional fact matches any live value and SHALL be preserved on an unrelated rebuild or cause plan refusal. SQL Server only in v0.1.
#### Scenario: Structural per-kind comparison
- **WHEN** the planner compares a supported structural object
- **THEN** columns are compared by name, type, collation when specified, nullability, identity (seed and increment when specified), computed expression and PERSISTED when specified, sparse, temporal, partitioned, and default/check constraints; indexes by kind, key columns, key direction when specified, included columns, clustering, uniqueness, and filtering when specified; data types by name and underlying base definition; sequences by start, increment, min, max, CYCLE behavior, owner schema, and data type when specified

#### Scenario: Structural drift is detected
- **WHEN** the live database's table `users` has a different column set than the file declares
- **THEN** the plan includes a delta for table `users` that brings the column set to the declared set

#### Scenario: Index definition is compared in full
- **WHEN** the live database's index differs from the declared index in an explicit key direction, included columns, clustering, uniqueness, or explicit filter — collation is a column property compared when specified
- **THEN** the plan includes a delta for that index

### Requirement: Constraints are compared structurally
Constraints SHALL be compared by kind, columns, folded expression, enabled state, and referenced columns and explicitly declared delete/update actions — for foreign keys, the referenced table's identity. Omitted optional actions match any live value and SHALL be preserved on rebuild or cause plan refusal. Expression comparison uses the folded form. SQL Server only in v0.1.
#### Scenario: A disabled or untrusted constraint is reported as drift
- **WHEN** the live database's constraint is the same definition as declared but is disabled (NOCHECK), or enabled but untrusted (not validated over existing rows)
- **THEN** the plan includes a delta to re-enable the constraint — for a foreign key, `ALTER TABLE … WITH CHECK CHECK CONSTRAINT …`; for a check constraint, `ALTER TABLE … WITH CHECK CHECK CONSTRAINT …`; both re-enable and validate existing rows at apply time. On success the constraint is enabled and trusted (validated over existing rows) and drift is resolved only after apply; if validation fails at apply time — an orphan row for a foreign key, a predicate-violating row for a check constraint — the apply fails: earlier committed work stays committed, the CLI exits non-zero, and the operator is expected to correct the invalid rows and re-plan. If the terminal history write also failed, the artifact may appear eligible — the operator is expected to inspect the database state and re-plan with fresh data
