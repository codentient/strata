# Design

## Context

`internal/desired` has a custom lexer and parser that produce a `Document` for validation and SQL Server comparison. `init` emits the old syntax; `validate`, `plan`, `apply`, and `status` read it. `plan` and `apply` bind approval to the original file bytes, not the document. See the [proposal](proposal.md) and [declaration delta](specs/schema-declaration/spec.md).

## Goals / Non-Goals

- Replace the grammar and syntax diagnostics without changing the typed document, SQL Server defaults, supported objects, or drift logic.
- Keep literal SQL, labels, and string values lossless after syntax decoding. Do not add a templating engine, formatter, converter, or legacy parser path.

## Decisions

1. **Parse native HCL, then decode Strata's schema explicitly.** Pin the official `github.com/hashicorp/hcl/v2` v2.25.0 release; its Go 1.25 minimum fits Strata's Go 1.27 toolchain. Pass the original `[]byte` and the file path to `hclsyntax.ParseConfig` so reports include real file, line, and column without copying the input to a string first. Walk native blocks in source order; check kinds, nesting, attributes, and exactly one quoted label (check its source range). Use HCL's already lossless block labels. Keep `desired.Validate` and the engine responsible for the same domain rules, including duplicate names, defaults, reference validity, and named rejection of unsupported or engine-derived kinds. Fail before connection on syntax or shape errors. Do not use reflection-based `hclsimple` or infer validity by conversion into Go fields; neither gives the explicit shape and byte guarantees this boundary needs.
2. **Decode literals without evaluating expressions.** Accept only the specified expression nodes and source forms. Read Boolean literals directly; check that integers are written as decimal digits before parsing them to the existing `int` type, and validate every tuple element as a quoted literal. A nil HCL evaluation context is insufficient: constants and some templates can still evaluate. Use source-ranged `hclsyntax.LexExpression` for quoted strings and plain SQL heredocs, including the closing delimiter's line ending when needed to lex that expression. Verify delimiter/token kinds, reject interpolation/directive tokens (even constant ones) and the `<<-` form, and decode only the literal tokens using `hclsyntax.ParseStringLiteralToken`. This reuses HCL's own escape rules without routing string data through NFC-normalizing `cty.StringVal`. Do not trim, normalize, or re-scan decoded bytes for template markers. Use the same literal path for SQL-valued attributes, references, and tuple elements as for procedural bodies.
3. **Cut over readers, starter, and fixtures together.** Update the `init` template to `schema "dbo" {}` without changing publication. Move all four CLI readers to the same parser; `plan` and `apply` still hash the untouched read buffer. Convert parser, validator, CLI, and SQL Server fixtures in the same cutover. Remove the old lexer and test-only `Document.Serialize` path; compare parsed documents and decoded body bytes against explicit expectations instead of testing a serializer no command uses. Do not change the engine, approval, or history format.

## Risks / Trade-offs

- **A syntactically valid conversion can change SQL or names.** Assert exact bytes for CRLF and LF, indentation, decomposed Unicode, quoted bodies with no final newline, backslashes, and escaped or already doubled template openers. Verify a converted declaration against an independently provisioned SQL Server baseline; no drift or SQL payload is expected.
- **A shape check could accidentally accept coercion or evaluation.** Exercise constant expressions, unescaped interpolation and directives, `null`, quoted Booleans or numbers, mixed tuples, overflow, and unknown or misplaced declarations. Assert useful source locations and no database connection on invalid input.
- **Legacy files may still parse.** Native validation cannot infer which parser the author intended. Document literal escape changes even where syntax diagnostics do not catch them rather than running a second grammar or guessing a source version.

## Migration Plan

1. Back up `strata.hcl`. Add braces to bodyless schemas and put attributes and blocks on native HCL lines. Replace triple-quoted bodies with plain heredocs using a delimiter not appearing by itself in the SQL, or use a quoted literal with escapes when the body has no final newline. A heredoc introducer's newline is not payload: add an initial blank payload line if the old literal began with a newline. Preserve the existing payload line endings deliberately.
2. Audit all old string literals and quoted labels for literal `${` and `%{`, including ones already preceded by a dollar or percent sign. For example, old literal `$${` must be written `$$${` in native HCL. Run `strata validate`, then generate and review a fresh plan for changed bytes. The CLI does not rewrite files or carry approval across a conversion.
3. To roll back the file format, restore the backed-up file with the old binary; keep the existing artifact eligibility and history rules. Align the user and developer guides with the merged spec at archive, including the manual conversion steps and the raw-file hash effect.
