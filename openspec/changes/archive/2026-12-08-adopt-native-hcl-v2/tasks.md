# Tasks

## 1. Desired-state parser and CLI

- [x] 1.1 Establish a parser-independent typed expectation for a representative SQL Server declaration covering object order, column and index defaults, temporal and partitioning attributes, case-sensitive identifier spelling, and exact SQL bytes; verify the existing mixed-format input against it with `go test ./internal/desired -run TestDeclarationParity -count=1`. Keep the expectation unchanged through the format cutover.
- [x] 1.2 Replace the custom lexer/parser and test-only serializer with the pinned native HCL parser and strict lossless decoder, switch `init` and all CLI readers, and convert all fixtures including the parity input; run `go test ./internal/desired ./internal/cli ./internal/sqlserver -count=1 -coverprofile <temp-file>` and demonstrate ≥90% line/branch coverage of changed production code (record Go coverage and a branch-case matrix separately). Cover native layout, defaults and object order, lossless quoted and heredoc SQL including LF/CRLF, Unicode and no final newline, escaped and previously doubled markers in labels and strings, legacy schema and triple quotes, missing/extra/bare labels, duplicate or wrong-shaped values, integer bounds, constant and dynamic expressions, `<<-`, misplaced/unsupported/engine-derived objects, no connection or source rewrite for invalid files, and unchanged atomic `init` refusal and cleanup.

## 2. SQL Server integration

- [x] 2.1 On a dedicated live SQL Server database, independently create the objects for a legacy-equivalent fixture containing inline SQL with literal template markers; verify fresh `init` → `validate` in a separate empty project, then validate the converted fixture, run `status` and confirm no drift, and run `plan` and confirm an empty payload bound to the fixture's file bytes. Make a valid syntax-only edit and run `apply --yes`: verify a desired-state hash refusal, zero attempted batches, and unchanged database state. Restore the exact file bytes and rerun with approval: verify acceptance of the still-eligible empty plan, zero objects applied, and a success history entry. Record the commands, exit codes, and observations in the task review evidence.

## Workflow follow-up

- At archive, update the user and developer guides with the native syntax and manual conversion steps in the design; verify that the examples validate with the implemented CLI.
