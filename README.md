# strata

Declarative schema alignment for SQL Server. You declare the target state of a
database in a single file; strata computes the delta and applies it only after
you show and approve it. Not migration-script generation.

- **v0.1:** SQL Server only. All database-scoped data objects (schemas, tables,
  columns, indexes, constraints, user-defined types, sequences, synonyms, views,
  stored procedures, functions, DML triggers, database-scoped DDL triggers),
  excluding logins, roles, permissions, certificates, events, assemblies, service
  broker endpoints and queues, typed XML and XML schema collections, and full-text
  indexes and catalogs.
- **Workflow:** `init` → edit → `validate` → `plan` → `apply` → `status`.
- **Local-first:** no cloud features, no freemium tiers. The target is a local
  SQL Server instance; the DSN comes from `STRATA_MSSQL_DSN` and never lands in
  files or artifacts.

## Build and test

```sh
go build ./...          # build
go test ./...           # test (unit suites; offline)
go test -tags=integration ./...  # integration suites (live SQL Server required)
strata --help           # print the workflow, no database required
```

Requires Go (see `mise.toml`). The CLI entry is `cmd/strata`; everything lives
under `internal/` — see the developer guide below.

## Documentation

Docs are aligned with the merged main specs under `openspec/specs/` at archive
time — the Strata workflow's archive-step obligation, so the docs never lag the
source of truth once a change is archived.

- [User guide](docs/user-guide.md) — how to declare, validate, plan, apply, and
  check a database.
- [Developer guide](docs/developer-guide.md) — repository layout, the engine
  registry seam, build/test/coverage expectations, and the OpenSpec review gates.

## License

Strata is source-available, not open source. It is licensed under the Apache
License 2.0 with the Commons Clause: you may use, modify, and redistribute it,
but you may not Sell it — which includes offering a product or service whose
value derives, entirely or substantially, from Strata's functionality for a fee
or other consideration. See [LICENSE](LICENSE) for the full terms.
