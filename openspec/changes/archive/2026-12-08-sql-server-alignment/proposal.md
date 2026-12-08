# Proposal

## Why

Developers need a way to declare the schema they want, see what differs in a live database, and know that only the changes they reviewed will run. This is strata's first release: a local-first schema-alignment CLI for SQL Server, not a migration-script generator.

## What Changes

- Ship the v0.1 workflow: `init` → edit the desired-state file → `validate` → `plan` → `apply` → `status`. Each project has one HCL-style file with typed sections for structural objects and opaque SQL bodies for stored procedures, functions, triggers, and views.
- Support all SQL Server database-scoped data objects in v0.1: schemas; tables and columns, including partitioned and temporal tables; indexes; primary key, foreign key, check, default, and unique constraints; data types; sequences; synonyms; views; stored procedures; functions; DML triggers; and database-scoped DDL triggers. The engine derives temporal history tables and partition functions and schemes; users never declare them directly. Out of scope: logins, roles, permissions, certificates, events, assemblies, service broker endpoints and queues, typed XML and XML schema collections, graph CONNECTION constraints, standalone SQL Server defaults, and full-text indexes and catalogs.
- Compare structural objects against live definitions. Compare procedural objects by normalized SQL text: use `ALTER` for body-only changes and dependency-ordered drop and recreate for structural changes.
- Render the delta SQL and its binary risk classification (`non-destructive` or `destructive`) in a plan artifact for human review. Require explicit human approval before applying either risk class. Hash-lock the approved artifact so `apply` runs exactly the SQL that was reviewed, without recomputing the delta.
- Build strata and its engine registry from scratch. Keep SQL Server logic in the registry so later engines can plug in. Use Atlas's grammar and workflow as references only; do not fork Atlas.
- Exclude non-data objects, including logins, roles, permissions, certificates, and events. Defer PostgreSQL and MongoDB support, data migration between structurally different schemas (such as schemas with different partitioning or missing columns), seeding, masking, and homomorphic cryptography for development and staging, and risk levels beyond the binary classification.

## Capabilities

### New Capabilities

- `schema-declaration`: Define and validate a project's desired schema in one file, with typed structural declarations and opaque procedural SQL bodies.
- `sql-server-schema-diff`: Compare the declared schema with live SQL Server data objects and render an ordered SQL delta, including engine-derived objects.
- `schema-alignment-workflow`: Run the CLI from initialization through status, review the SQL and risk in a plan artifact, and apply only the exact hash-locked plan a human approved.

### Modified Capabilities

## Impact

Introduces the CLI, desired-state file and plan formats, and engine registry. SQL Server is the only database engine strata connects to or changes in v0.1. There are no existing CLI users or formats to migrate.
