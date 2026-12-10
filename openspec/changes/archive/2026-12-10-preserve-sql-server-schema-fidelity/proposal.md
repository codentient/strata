# Proposal

## Why

Strata reads SQL Server schema names and definition attributes that its declarations, comparisons, and SQL rendering do not consistently carry through, even where the diff spec already requires them. This can report false drift or false alignment and publish SQL that changes the wrong object or loses part of its definition; restoring fidelity is a prerequisite for importing an existing database into `strata.hcl`.

## What Changes

- Cover SQL Server only in v0.1, within the existing scope of supported database-scoped schema objects. The import CLI is a separate subsequent change; PostgreSQL, MongoDB, and additional SQL Server object kinds are out of scope.
- Let one `strata.hcl` declare objects in multiple schemas. Resolve references, dependencies, and drift by schema-qualified identity so same-named objects in different schemas remain distinct. Child objects follow their parent where appropriate; database-scoped DDL triggers stay unqualified. Existing valid unqualified declarations still use `default_schema`.
- SQL Server planning inspects only the `CREATE`/`ALTER` header of DML and database-scoped DDL triggers. It verifies the declared name and parent for DML triggers, and the declared name, `ON DATABASE` scope, and a verb compatible with the planned operation for DDL triggers. `ON ALL SERVER` and table targets are not valid for database-scoped DDL triggers. This is a narrow exception to the no-SQL-parsing rule: Strata preserves the declared SQL bytes and never parses or type-checks the trigger body after the header.
- **BREAKING** (planning behavior only): Legacy DML trigger declarations without `on` still pass offline validation, and aligned existing triggers are unaffected. `strata plan` refuses to publish a plan that would create or replace a trigger, including an in-place alteration, if a DML declaration omits `on` or either kind of trigger has an unrecognizable or incompatible header. For DML triggers, set `on = "schema.table"` (or name the declared parent view); correct the SQL header and rerun `strata plan`.
- Bring declarations, catalog reads, comparison, and SQL rendering into line with the existing diff contract: column collation, identity seed and increment, and computed `PERSISTED`; index key directions and filters; foreign-key delete and update actions; sequence schema and data type; and the underlying definition of supported user-defined alias types. Creation and rebuilds must realize the declared definition without dropping unrelated live properties or state. Omitting an attribute must not silently authorize discarding a live fact.
- Refuse a plan that cannot verify a supported fact needed for comparison or cannot safely realize or restore a definition. Name the qualified object and the reason, exit non-zero, and leave the database, previous artifact, and publication history untouched. Continue to name and skip verified out-of-scope objects only when they do not block a supported change.
- Make `strata status` report qualified missing, extra, and changed objects using the same fidelity rules. When it cannot establish a supported object's definition, report the blocker and exit non-zero instead of claiming alignment or presenting uncertain drift as fact.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `schema-declaration`: Add optional schema qualification and the SQL Server definition attributes needed to express the supported facts, with namespace-aware validation.
- `sql-server-schema-diff`: Require qualified matching and refuse plans that cannot verify or preserve supported definitions. Repair comparison and rendering gaps for facts already covered by the spec.
- `schema-alignment-workflow`: Require qualified drift reporting and a non-zero blocker outcome when `status` cannot establish a supported definition.

## Impact

Affects the HCL declaration model and validation, SQL Server catalog snapshots, dependency ordering and SQL rendering, and CLI plan and status diagnostics. Fidelity facts participate in the existing snapshot hash and apply preflight; the approval gate, artifact format, and history contract stay unchanged.
