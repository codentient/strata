# Schema declaration delta

## MODIFIED Requirements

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

## ADDED Requirements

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
