# Proposal

## Why

`strata.hcl` looks like HCL but relies on a custom grammar, so valid HCL and valid Strata declarations can differ in surprising ways. Adopt native HCL v2 syntax in v0.1 without changing Strata’s literal-only model or treating SQL bodies as executable templates.

## What Changes

- **BREAKING** Replace the custom parser with the native syntax parser from `github.com/hashicorp/hcl/v2`. Empty schema declarations require braces (`schema "dbo" {}`), and triple-quoted SQL must be rewritten by hand as a plain HCL heredoc (`<<DELIMITER`, not `<<-DELIMITER`) or an escaped quoted string. There is no legacy syntax fallback, automatic rewriting, or rewrite tool.
- **BREAKING** In SQL literals, write `$${` for a literal `${` and `%%{` for a literal `%{`. Reject unescaped interpolation and directive openers rather than executing them. Keep decoded SQL byte-for-byte, including whitespace and Unicode spelling; do not normalize it or parse it as SQL.
- Keep the existing declaration shapes and SQL Server domain validation. Reject duplicate attributes in the same HCL body and reject expressions in place of allowed literal forms. Preserve the decoded spelling of structural identifiers without Unicode normalization; existing name comparison rules are unchanged.
- Keep a single root `strata.hcl` as the sole desired-state input. This change is in scope for v0.1 and covers SQL Server only, with no additional SQL object kinds. No expression evaluation, imports, sidecar files, Terraform features, or HCL JSON mode. PostgreSQL and MongoDB remain deferred.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `schema-declaration`: Require native HCL syntax for Strata’s literal declaration shapes, define opaque SQL literal decoding, reject same-body duplicate attributes, and make `strata init` emit valid native HCL.

## Impact

The desired-state parser, `strata init` starter file, user documentation, examples, and fixtures need to move to native syntax together. Users must edit incompatible files themselves and produce a new reviewed plan when the bytes differ from the reviewed file, including syntax-only changes: the plan still binds to the raw `strata.hcl` bytes, not its decoded contents. Restoring the exact reviewed bytes does not itself invalidate an otherwise eligible plan. The CLI workflow, review gates, and SQL Server diff behavior are unchanged.
