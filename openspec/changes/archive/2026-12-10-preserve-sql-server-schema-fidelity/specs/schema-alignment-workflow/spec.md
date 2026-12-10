# Spec Delta

## ADDED Requirements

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
