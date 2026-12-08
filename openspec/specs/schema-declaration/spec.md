# schema-declaration Specification

## Purpose

Developers declare the target state of a database in a single file per project, and strata parses it into the objects the engine diffs. SQL Server only in v0.1.

## Requirements

### Requirement: Desired-state file per project
Each project SHALL have one desired-state file at the project root, named `strata.hcl` — the sole source of desired state; the CLI never rewrites it. It SHALL use native HCL v2 syntax with Strata's typed blocks for supported object kinds, opaque SQL bodies for stored procedures, functions, triggers, and views, and `temporal` and `partitioning` attributes on tables. SQL Server only in v0.1.

#### Scenario: Opaque bodies are preserved exactly
- **WHEN** a stored procedure, function, DML trigger, database-scoped DDL trigger, or view declares `body` as a plain HCL heredoc (`<<DELIMITER`, not `<<-DELIMITER`) or an escaped HCL quoted literal
- **THEN** the SQL passed to the engine is exactly the UTF-8 bytes represented by the literal after HCL delimiter and escape decoding, with no interpolation, SQL parsing, type checking, indentation stripping, line-ending conversion, trimming, or Unicode normalization
- **AND** `$${` and `%%{` produce literal `${` and `%{` respectively; a plain heredoc keeps all payload line endings (including the last one before the closing delimiter), and a quoted literal adds no bytes at either end

#### Scenario: Table attributes still derive engine objects
- **WHEN** a declared table carries `temporal` or `partitioning`
- **THEN** the engine derives the history table or partition function and scheme from the attribute

#### Scenario: Init creates the file atomically
- **WHEN** the developer runs `strata init` in a project directory with no existing `strata.hcl` and no stale temporary file
- **THEN** `strata.hcl` is created at the project root (temporary file, then exclusive-or-fail atomic publication — if the file appears between the check and publication, `init` fails without overwriting), contains an explicit `default_schema = "dbo"` and the native HCL block `schema "dbo" {}`, and contains no procedural definitions; the freshly initialized file passes `strata validate`; the CLI exits 0 and reports the file path
- **AND** a file that omits `default_schema` or names a schema it does not declare still fails validation

#### Scenario: Init refuses to overwrite an existing file
- **WHEN** the developer runs `strata init` and `strata.hcl` already exists at the project root
- **THEN** the CLI reports the existing file path, exits non-zero, and overwrites nothing

#### Scenario: Init leaves no partial file on failure
- **WHEN** the write to create `strata.hcl` fails (before publication — permissions, disk, handled error — or during atomic publication after the temporary file was written)
- **THEN** no partial `strata.hcl` is left at the project root and no file is published; the CLI names the failure and exits non-zero; the temporary file is handled per the stale-cleanup rule

#### Scenario: Init fails on a publication conflict
- **WHEN** `strata init` publishes and a `strata.hcl` appears between the check and publication (a competing init)
- **THEN** the CLI reports the conflicting path, exits non-zero, and leaves the existing file untouched; the temporary file is handled per the stale-cleanup rule

#### Scenario: Init cleans stale temporary files
- **WHEN** an init invocation — a first run, the existing-file refusal path, or any rerun — finds a stale temporary file left by an interrupted run or a handled failure
- **THEN** the invocation attempts to remove the stale file before any publication. If deletion is denied, the CLI reports the cleanup failure naming the path, exits non-zero, and does not publish a new file; on the existing-file refusal path the cleanup failure takes precedence and is named as the failure. Likewise, any failure path of the invocation attempt — a handled write failure, a publication failure, or a conflict — attempts to remove its own temporary file before exiting, and if the removal is denied the CLI reports the leftover path as the cleanup failure. A successful cleanup leaves the CLI to proceed in the same invocation — a first run or a rerun both create `strata.hcl` if no existing file remains, and `init` never waits on another process

#### Scenario: Init never connects
- **WHEN** `strata init` runs (including when it fails)
- **THEN** no database connection is opened

### Requirement: The supported scope is bounded and explicit
The desired-state file SHALL contain only SQL Server database-scoped data objects — schemas, tables, columns, indexes, constraints (primary key, foreign key, check, default, unique), data types (user-defined types), sequences, synonyms, views, stored procedures, functions, DML triggers, database-scoped DDL triggers, and their declared temporal and partitioning attributes. Everything else is outside scope and SHALL be rejected with an error naming the object. SQL Server only in v0.1.

#### Scenario: Validate rejects unsupported kinds
- **WHEN** the developer declares an object kind outside the supported list — full-text indexes, typed XML columns, logins, roles, permissions, certificates, events, assemblies, service broker endpoints and queues, XML schema collections and catalogs, graph CONNECTION constraints, standalone CREATE DEFAULT, or a standalone history table, partition function, or partition scheme
- **THEN** `strata validate` exits non-zero and names the rejected kind

### Requirement: Validate is offline
`strata validate` SHALL parse the file from scratch on every run, never cache, never open a database connection, and wait on no locks. It SHALL exit 0 and report the file valid when the file is well-formed. For every failure it SHALL name the problem and exit non-zero. Drift is `strata status`'s concern, never `strata validate`'s. SQL Server only in v0.1.

#### Scenario: Validate accepts a well-formed file
- **WHEN** the developer runs `strata validate` on a well-formed file
- **THEN** exit code 0 is returned and the file is reported valid

#### Scenario: Validate reports a missing or unreadable file
- **WHEN** the developer runs `strata validate` and `strata.hcl` is missing or cannot be read
- **THEN** the CLI names the file and the missing or read failure, exits non-zero, and no database is contacted

#### Scenario: Opaque bodies are excluded from validation
- **WHEN** the developer runs `strata validate` on a well-formed file with opaque SQL bodies
- **THEN** no references are extracted from bodies and the file is reported valid; a file with a structural error in a non-body section still fails on that error

### Requirement: Validate rejects malformed declarations
`strata validate` SHALL reject, naming the problem (the attribute and the rule) and exiting non-zero, declarations that are malformed or unresolvable: syntax errors with locations, attributes with the wrong shape, an omitted or unresolvable `default_schema`, duplicate names in the same namespace, unsupported foreign-key target forms, unresolved references, and built-in types with an invalid shape or an unknown type name. SQL Server only in v0.1.
#### Scenario: Validate reports malformed syntax
- **WHEN** the developer runs `strata validate` and the file has a syntax error
- **THEN** the CLI names the syntax location, exits non-zero, and no database is contacted

#### Scenario: Validate rejects an omitted or unresolvable default_schema
- **WHEN** the developer runs `strata validate` and the file omits `default_schema`, or names a schema the file does not declare
- **THEN** `strata validate` exits non-zero and names the missing or unresolvable default_schema

#### Scenario: Validate rejects a duplicate name
- **WHEN** the developer declares two objects with the same name in the same namespace — schemas within the database; database-scoped DDL triggers within the database; schema-scoped objects (tables, user-defined types, sequences, synonyms, functions, procedures, DML triggers, views, and constraints) within a schema; columns within a table; indexes within a table or an indexed view — with names compared case-insensitively for duplicate detection (matching SQL Server's default name collation, so `Foo` and `foo` are rejected as duplicates); byte-exact comparison is used for drift, where case-variant changes are real changes
- **THEN** `strata validate` exits non-zero and names the duplicate

#### Scenario: Validate rejects an unsupported foreign-key target form
- **WHEN** the developer declares a foreign-key target with more than a schema-qualified form (`schema.table` or `dbo.table`)
- **THEN** `strata validate` exits non-zero and names the target — SQL Server does not support cross-database foreign keys

#### Scenario: Validate rejects a declared engine-derived object
- **WHEN** the developer declares a temporal history table, partition function, or partition scheme (at any level of the file)
- **THEN** `strata validate` exits non-zero and names the offending declaration, stating it is engine-derived

#### Scenario: Validate rejects an unresolved reference
- **WHEN** the developer declares an object referencing an object that is not declared — excluding references appearing inside opaque SQL bodies and excluding synonym targets, which are covered by their dedicated scenario
- **THEN** `strata validate` exits non-zero and names the unresolved reference

#### Scenario: Validate rejects a foreign key whose target is not a declared table
- **WHEN** the developer declares a foreign key whose target is not a declared table in the file
- **THEN** `strata validate` exits non-zero and names the target

#### Scenario: Validate rejects a synonym targeting a legal-but-unusable object
- **WHEN** the developer declares a synonym targeting an object that is not a declared table, view, stored procedure, or function (SQL Server does not allow synonym chains), or a synonym whose target references another database or server
- **THEN** `strata validate` exits non-zero and names the target

#### Scenario: Validate rejects built-in types not in the SQL Server 2022 set
- **WHEN** the developer declares a built-in type with an invalid shape — an unknown type name, or malformed parameter syntax (shape and the type name are checked against the SQL Server 2022 built-in type set; parameter ranges are reported at apply time, not validate time)
- **THEN** `strata validate` exits non-zero and names the declaration

### Requirement: Declarations use native HCL with literal values
Strata SHALL require one quoted name label per block and the existing per-kind attributes and nesting. Attributes SHALL use only the permitted forms: quoted strings, Boolean literals, decimal integers, tuples of quoted strings, or plain heredocs for procedural bodies. Duplicate attributes in one body, wrong-shaped values including `null`, and non-literal expressions or active templates SHALL be rejected without evaluation. SQL Server only in v0.1.

#### Scenario: Native HCL layout does not change the declaration
- **WHEN** a valid declaration uses a native HCL block comment, an empty schema block, or a multiline tuple of comma-separated quoted strings
- **THEN** `strata validate` exits 0 and reports the file valid; the syntax does not change the declared objects, their defaults, or their order

#### Scenario: Duplicate attributes and expressions are rejected at their source
- **WHEN** a developer repeats an attribute in one body, uses an expression rather than its allowed literal shape (including constant arithmetic, a variable reference, a function call, or a comprehension), or writes an unescaped template interpolation or directive in a string
- **THEN** `strata validate` names the offending attribute or construct and its file, line, and column, exits non-zero, and neither modifies the file nor contacts a database
- **AND** using the same attribute name in separate valid blocks is still allowed

#### Scenario: Bare block names are rejected
- **WHEN** a developer writes a known block with an unquoted label, such as `schema dbo {}`
- **THEN** `strata validate` identifies the label and its location, exits non-zero, and neither modifies the file nor contacts a database

### Requirement: String decoding preserves bytes
Decoded labels and string values SHALL preserve exactly the UTF-8 bytes represented after HCL delimiter and escape decoding with no Unicode normalization. This includes object names, references, SQL-valued attributes, tuple elements, and procedural bodies. SQL Server only in v0.1.

#### Scenario: String bytes reach the declared schema unchanged
- **WHEN** a quoted label or string value contains a decomposed Unicode sequence, including in computed-column text or a CHECK or DEFAULT expression
- **THEN** the decoded value retains the represented sequence byte-for-byte; it is not replaced with the precomposed spelling

#### Scenario: Body syntax that would strip indentation is rejected
- **WHEN** a developer writes a procedural `body` using an indented (`<<-DELIMITER`) heredoc
- **THEN** `strata validate` names the body attribute and its location, exits non-zero, and neither modifies the file nor contacts a database

### Requirement: Declaration integers retain their range
Integer-valued attributes SHALL use non-negative decimal digits and SHALL fit in the existing signed integer range of the Strata build: a maximum of 2,147,483,647 on 32-bit and 9,223,372,036,854,775,807 on 64-bit. Overflow SHALL fail before engine-specific declaration checks. SQL Server only in v0.1.

#### Scenario: Integer overflow is rejected before engine checks
- **WHEN** an integer-valued attribute exceeds the build's maximum by one and the same file contains an unknown SQL Server built-in type name
- **THEN** `strata validate` identifies the overflowing value and its location, exits non-zero without reporting a type-name diagnostic, and does not contact a database

### Requirement: The declaration has one supported syntax
Strata SHALL accept only its native HCL subset. HCL JSON, file imports, and legacy syntax fallback SHALL NOT be supported. The migration guidance SHALL explain how to preserve literal values even when the legacy file passes native validation. SQL Server only in v0.1.

#### Scenario: Legacy syntax requires a manual edit
- **WHEN** `strata validate`, `strata plan`, `strata apply`, or `strata status` reads a file with a brace-less schema declaration, triple-quoted string, or another legacy form that is not valid in the declared native HCL subset
- **THEN** the command exits non-zero with a diagnostic locating the offending declaration, does not rewrite it, and does not connect to the database or execute SQL
- **AND** the developer can correct the file and rerun validation; applying a file whose raw bytes differ from the reviewed file requires a fresh reviewed plan, while restoring the exact reviewed bytes does not itself invalidate an otherwise eligible artifact

#### Scenario: Migration guidance covers syntax valid under both parsers
- **WHEN** a developer converts an old declaration that contains literal template openers in labels or string values
- **THEN** the migration guidance explains that these must be escaped even in old files that pass native validation without edits; it shows the native spellings `$${`, `%%{`, `$$${`, and `%%%{` for the literal bytes `${`, `%{`, `$${`, and `%%{` respectively
