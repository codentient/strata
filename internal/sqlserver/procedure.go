// Procedural comparison (task 5.2). This layer compares declared procedural
// bodies — views, procedures, functions, triggers, and DDL triggers — against
// the live snapshot by normalized text and returns one delta per drifting
// object.
//
// Scope, honestly stated:
//   - Only DECLARED objects are compared. Live-only procedural objects are
//     not rendered here — they are removals, and the planner classifies
//     them (6.x). Aligned declared objects produce no delta.
//   - Bodies compare after text normalization (NormalizeBody below):
//     comments and whitespace are folded away; quoted identifiers ([...]
//     and "...") and string literals ('...') are preserved byte-exactly;
//     unquoted identifiers and punctuation are compared byte-exactly.
//   - A nonsensical declaration (empty normalized body) produces a
//     refusal-carrying delta — reason and comment-only SQL, no emitted SQL.
//   - Live definition settings (routine kinds) are not emitted per batch:
//     the engine applies the session prerequisites to every batch (see
//     sessionPrerequisites), so a CREATE VIEW / CREATE PROCEDURE batch
//     starts with its statement. A live setting the prerequisites cannot
//     reproduce is a typed refusal on the restore path — the lost fact is
//     named before publication.
//   - Views are compared as raw SELECT bodies (the declaration shape);
//     declared indexes on an indexed view are re-created in the same batch
//     as the view re-creation — unique clustered first, then nonclustered.
//     The view and its indexes share one batch, executed by the engine in
//     its own transaction: a failed batch rolls back view and indexes
//     together. On the re-creation path the index removal (the indexes
//     dropped by ALTER VIEW) is named in the delta's reason; on a
//     missing-view path the created indexes are named.
//   - Delta order is kind-grouped (views, then procedures, then functions,
//     then triggers, then DDL triggers); per-kind declaration order is
//     preserved within each group.
package sqlserver

import (
	"strconv"
	"strings"

	"strata/internal/desired"
	"strata/internal/engine"
)

// NormalizeBody folds comments and whitespace in a procedural body for
// comparison. Quoted identifiers ([name] and "name") and string literals
// ('...', with ” escapes) are preserved byte-exactly — inner whitespace,
// newlines, and embedded comment-like text are all kept. Unquoted tokens
// are compared byte-exactly (any case change is a drift). Unterminated
// comments or literals are consumed to end of input rather than panic.
func NormalizeBody(text string) string {
	var b strings.Builder
	pendingSpace := false // an output space is owed before the next token
	// A unit is written as one token — no space is owed before the next
	// token unless the source had whitespace or a comment there.
	emit := func(s string) {
		if pendingSpace && b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(s)
		pendingSpace = false
	}
	for i := 0; i < len(text); {
		c := text[i]
		switch {
		case isSpace(c):
			pendingSpace = true
			i++
		case c == '\'':
			end := consumeStringLiteral(text, i)
			emit(text[i:end])
			i = end
		case c == '"':
			end := consumeDoubleQuotedIdentifier(text, i)
			emit(text[i:end])
			i = end
		case c == '[':
			end := consumeBracketedIdentifier(text, i)
			emit(text[i:end])
			i = end
		case c == '-' && i+1 < len(text) && text[i+1] == '-':
			// Line comment — consumed to the end of the line; the trailing
			// newline folds into the next pending space.
			i += 2
			for i < len(text) && text[i] != '\n' && text[i] != '\r' {
				i++
			}
			pendingSpace = true
		case c == '/' && i+1 < len(text) && text[i+1] == '*':
			// Block comment — consumed to the closing "*/"; an unterminated
			// block comment consumes the rest of the input (SQL Server
			// cannot compile it either — the refusal guard is the planner's).
			i = skipBlockComment(text, i)
			pendingSpace = true
		default:
			if pendingSpace && b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteByte(c)
			pendingSpace = false
			i++
		}
	}
	out := b.String()
	// A trailing statement terminator is not part of the body's identity:
	// SQL Server stores the definition verbatim — semicolon included when
	// the creating script ended with one — while a declared body carries
	// none, so both sides fold without it.
	if strings.HasSuffix(out, ";") {
		out = strings.TrimRight(strings.TrimSuffix(out, ";"), " \t\r\n\v\f")
	}
	return out
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

// consumeStringLiteral returns the offset just past the closing quote of a
// literal starting at the opening quote (” escapes the quote itself). An
// unterminated literal consumes the rest of the input.
func consumeStringLiteral(text string, start int) int {
	i := start + 1
	for i < len(text) {
		if text[i] == '\'' {
			if i+1 < len(text) && text[i+1] == '\'' {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return len(text)
}

// consumeDoubleQuotedIdentifier returns the offset just past the closing
// double quote of a "quoted identifier" starting at the opening quote (""
// escapes the quote itself). An unterminated identifier consumes the rest
// of the input.
func consumeDoubleQuotedIdentifier(text string, start int) int {
	i := start + 1
	for i < len(text) {
		if text[i] == '"' {
			if i+1 < len(text) && text[i+1] == '"' {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return len(text)
}

// consumeBracketedIdentifier returns the offset just past the closing
// bracket of a "[bracketed identifier" starting at the opening bracket
// (]] escapes the bracket itself). An unterminated identifier consumes
// the rest of the input.
func consumeBracketedIdentifier(text string, start int) int {
	i := start + 1
	for i < len(text) {
		if text[i] == ']' {
			if i+1 < len(text) && text[i+1] == ']' {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return len(text)
}

// CompareProcedurals compares declared views, procedures, functions,
// triggers, and DDL triggers against the live snapshot. Every drift
// produces exactly one delta; aligned declared objects produce none —
// unless the declaration is nonsensical (empty normalized body), in
// which case the delta carries a reason and comment-only SQL. Delta order
// is kind-grouped (views, then procedures, then functions, then triggers,
// then DDL triggers) with declaration order preserved within each group.
func CompareProcedurals(doc *desired.Document, snap *engine.Snapshot) []Delta {
	if doc == nil || snap == nil {
		return nil
	}
	if strings.TrimSpace(doc.DefaultSchema) == "" {
		reason := "default_schema is required"
		return []Delta{{Object: ObjectRef{Kind: "document"}, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}}
	}
	out := []Delta{}

	for _, v := range doc.Views {
		if v == nil {
			continue
		}
		if d, ok := compareView(v, snap); ok {
			out = append(out, d)
		}
	}
	for _, p := range doc.Procedures {
		if p == nil {
			continue
		}
		if d, ok := compareRoutine(p.Schema, p.Name, "procedure", p.Body, snap); ok {
			out = append(out, d)
		}
	}
	for _, f := range doc.Functions {
		if f == nil {
			continue
		}
		if d, ok := compareRoutine(f.Schema, f.Name, "function", f.Body, snap); ok {
			out = append(out, d)
		}
	}
	for _, t := range doc.Triggers {
		if t == nil {
			continue
		}
		if d, ok := compareTrigger(t.Schema, t.Name, "dml", t.Body, snap); ok {
			out = append(out, d)
		}
	}
	for _, t := range doc.DDLTriggers {
		if t == nil {
			continue
		}
		// A database-scoped DDL trigger carries no owner schema: findTrigger
		// matches it by name and kind alone, and the ref stays unqualified.
		if d, ok := compareTrigger("", t.Name, "ddl", t.Body, snap); ok {
			out = append(out, d)
		}
	}
	return out
}

// --- shared lookups ---------------------------------------------------------

func findView(snap *engine.Snapshot, schema, name string) *engine.ViewRecord {
	for i := range snap.Views {
		v := &snap.Views[i]
		if strings.EqualFold(v.Schema, schema) && strings.EqualFold(v.Name, name) {
			return v
		}
	}
	return nil
}

func findRoutine(snap *engine.Snapshot, schema, name string) *engine.RoutineRecord {
	for i := range snap.Routines {
		r := &snap.Routines[i]
		if strings.EqualFold(r.Schema, schema) && strings.EqualFold(r.Name, name) {
			return r
		}
	}
	return nil
}

func findTrigger(snap *engine.Snapshot, schema, name, kind string) *engine.TriggerRecord {
	for i := range snap.Triggers {
		t := &snap.Triggers[i]
		// DDL triggers are database/server scoped — they do not live in a
		// schema — so they are matched by name and kind only.
		if strings.EqualFold(t.Kind, kind) &&
			strings.EqualFold(t.Name, name) &&
			(kind == "ddl" || strings.EqualFold(t.Schema, schema)) {
			return t
		}
	}
	return nil
}

func fmtRef(ref ObjectRef) string { return quoteIdent(ref.Schema) + "." + quoteIdent(ref.Name) }

// sessionPrerequisites is the session settings every batch runs under: the
// engine applies them per batch, inside the batch's own transaction, so a
// CREATE VIEW / CREATE PROCEDURE batch starts with its statement — SQL Server
// requires it to be first in the batch — and indexed views get the full set
// they demand. The values match SQL Server's defaults for every other object
// kind, so the prerequisites are a no-op outside view and routine batches.
const sessionPrerequisites = "SET QUOTED_IDENTIFIER ON; SET ANSI_NULLS ON; SET ANSI_PADDING ON; SET ANSI_WARNINGS ON; SET CONCAT_NULL_YIELDS_NULL ON; SET NUMERIC_ROUNDABORT OFF;"

// unpreservedSettings names the first captured session setting the engine's
// per-batch prerequisites cannot reproduce — anything other than the ON
// defaults for QUOTED_IDENTIFIER and ANSI_NULLS — in "NAME VALUE" form, or
// an empty string when every captured setting is preservable.
func unpreservedSettings(settings []string) string {
	for _, s := range settings {
		entry := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "SET "))
		entry = strings.ReplaceAll(entry, "=", " ")
		fields := strings.Fields(entry)
		if len(fields) == 0 {
			continue
		}
		if len(fields) == 2 && fields[1] == "ON" && (fields[0] == "QUOTED_IDENTIFIER" || fields[0] == "ANSI_NULLS") {
			continue
		}
		return strings.Join(fields, " ")
	}
	return ""
}

// --- views ------------------------------------------------------------------

func compareView(declared *desired.View, snap *engine.Snapshot) (Delta, bool) {
	ref := ObjectRef{Schema: declared.Schema, Name: declared.Name, Kind: "view"}
	if strings.TrimSpace(declared.Name) == "" {
		reason := "view name is required"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}
	norm := NormalizeBody(declared.Body)
	if norm == "" {
		reason := "view \"" + declared.Name + "\" declared with an empty body — nothing is emitted"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}
	// Declared indexes are bad-checked here — a nonsensical declaration is
	// refused honestly, never emitted broken. Views carry SQL Server-specific
	// rules a table does not: the first index on a view must be a unique
	// clustered index, a view has at most one clustered index, and
	// nonclustered indexes require a unique clustered index to exist.
	var bad []string
	var clustered, nonclustered []*desired.Index
	for _, ix := range declared.Indexes {
		if ix == nil {
			continue
		}
		if strings.TrimSpace(ix.Name) == "" {
			bad = append(bad, "index name is required")
			continue
		}
		bad = append(bad, indexProblems(ix)...)
		if ix.Filter != nil {
			bad = append(bad, "index "+ix.Name+" filter on an indexed view — a view index cannot declare a filter")
		}
		if strings.EqualFold(ix.Kind, "clustered") {
			clustered = append(clustered, ix)
		} else {
			nonclustered = append(nonclustered, ix)
		}
	}
	for _, ix := range clustered {
		if !ix.Unique {
			bad = append(bad, "index "+ix.Name+" is a non-unique clustered index — the first index on a view must be a unique clustered index")
		}
	}
	if len(clustered) > 1 {
		bad = append(bad, "a view has at most one clustered index (declared "+strconv.Itoa(len(clustered))+")")
	}
	uniqueClustered := 0
	for _, ix := range clustered {
		if ix.Unique {
			uniqueClustered++
		}
	}
	if len(nonclustered) > 0 && uniqueClustered == 0 {
		bad = append(bad, "nonclustered indexes require a unique clustered index on the view")
	}
	if len(bad) > 0 {
		reason := "view \"" + declared.Name + "\" declared with a nonsensical index: " + strings.Join(bad, "; ")
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}

	// The view and its indexes share one batch; the session settings SQL
	// Server requires live in the engine's per-batch prerequisites, not in
	// the batch — CREATE/ALTER VIEW must be the first statement of its
	// batch. The indexes are named in the reason — every delta is
	// traceable. On the ALTER VIEW path the live indexes are dropped by
	// ALTER VIEW, so the reason names the removal; on the CREATE path there
	// is no removal.
	indexNames := make([]string, 0, len(declared.Indexes))
	for _, ix := range declared.Indexes {
		if ix == nil || strings.TrimSpace(ix.Name) == "" {
			continue
		}
		indexNames = append(indexNames, ix.Name)
	}

	live := findView(snap, declared.Schema, declared.Name)
	if live == nil {
		// CREATE path — the same re-creation batch the dependency-teardown
		// restore emits; the planner wraps this batch in a transaction so a
		// failed batch rolls back view and indexes together.
		if _, refusal := viewIndexStatements(ref, declared, snap); refusal != "" {
			return Delta{Object: ref, Op: OpCreate, Reason: refusal, SQL: "/* not realized: " + commentSafe(refusal) + " */"}, true
		}
		return Delta{
			Object: ref,
			Op:     OpCreate,
			Reason: "view not found in the live database" + createdIndexNote(indexNames),
			SQL:    ViewRecreateSQL(ref, declared, snap),
		}, true
	}

	if NormalizeBody(live.Body) == norm {
		return Delta{}, false
	}

	// ALTER VIEW path — the view and its indexes in one batch, the unique
	// clustered index first; the planner wraps this batch in a transaction
	// so a failed batch rolls back both together.
	stmts := []string{}
	stmts = append(stmts, viewAlterStatement(ref, declared))
	indexStmts, refusal := viewIndexStatements(ref, declared, snap)
	if refusal != "" {
		return Delta{Object: ref, Op: OpAlter, Reason: refusal, SQL: "/* not realized: " + commentSafe(refusal) + " */"}, true
	}
	stmts = append(stmts, indexStmts...)
	return Delta{
		Object: ref,
		Op:     OpAlter,
		Reason: "view body drifted" + removalIndexNote(indexNames),
		SQL:    strings.Join(stmts, ";\n"),
	}, true
}

// ViewRecreateSQL emits the re-creation batch for a view: the view statement
// first — SQL Server requires CREATE VIEW to be first in its batch — WITH
// SCHEMABINDING for an indexed view, and every declared index re-created in
// the same batch, unique clustered first. The session settings live in the
// engine's per-batch prerequisites. Omitted key directions and filters carry
// over from the live snapshot when one is supplied, so a dependency
// teardown/restore never replaces live facts with SQL Server defaults. The
// planner reuses this byte-for-byte so a restored view is re-created exactly
// as a freshly created one.
func ViewRecreateSQL(ref ObjectRef, declared *desired.View, snap *engine.Snapshot) string {
	stmts := []string{}
	stmts = append(stmts, viewCreateStatement(ref, declared))
	indexStmts, refusal := viewIndexStatements(ref, declared, snap)
	if refusal != "" {
		return "/* not realized: " + commentSafe(refusal) + " */"
	}
	stmts = append(stmts, indexStmts...)
	return strings.Join(stmts, ";\n")
}

// RestoreRoutineSQL emits the re-creation statement for a module the plan
// tears down and restores (procedure or function). The engine applies the
// session prerequisites per batch, so the batch carries only the declared
// body. Captured settings the prerequisites cannot reproduce (anything other
// than the ON defaults) are a typed refusal naming the lost setting: a
// restored module never silently claims settings it did not keep.
func RestoreRoutineSQL(body string, settings []string) (string, string) {
	if bad := unpreservedSettings(settings); bad != "" {
		refusal := "restored module captured session settings the plan cannot preserve (" + bad + ")"
		return "/* not realized: " + commentSafe(refusal) + " */", refusal
	}
	return body, ""
}

// RestoreTriggerSQL emits the re-creation statement for a trigger the plan
// tears down and restores: the declared body — the engine's per-batch
// prerequisites carry the session settings. Triggers carry no settings in
// the snapshot, so nothing is captured.
func RestoreTriggerSQL(body string) string {
	return body
}

// indexedView reports whether the declared view carries a usable index.
func indexedView(declared *desired.View) bool {
	for _, ix := range declared.Indexes {
		if ix != nil && strings.TrimSpace(ix.Name) != "" {
			return true
		}
	}
	return false
}

// viewCreateStatement emits the CREATE VIEW statement, WITH SCHEMABINDING for
// an indexed view — SQL Server requires schema binding before an index can be
// created on a view.
func viewCreateStatement(ref ObjectRef, declared *desired.View) string {
	if indexedView(declared) {
		return "CREATE VIEW " + fmtRef(ref) + " WITH SCHEMABINDING AS\n" + declared.Body
	}
	return "CREATE VIEW " + fmtRef(ref) + " AS\n" + declared.Body
}

// viewAlterStatement emits the ALTER VIEW statement, WITH SCHEMABINDING for an
// indexed view — the schema binding the live view was created with must be
// retained for the indexes to remain valid.
func viewAlterStatement(ref ObjectRef, declared *desired.View) string {
	if indexedView(declared) {
		return "ALTER VIEW " + fmtRef(ref) + " WITH SCHEMABINDING AS\n" + declared.Body
	}
	return "ALTER VIEW " + fmtRef(ref) + " AS\n" + declared.Body
}

// viewIndexStatements re-creates every declared index on the view in the
// same batch as the view: unique clustered first, then nonclustered — in
// declared order within each class. Non-unique clustered indexes on views
// are refused in compareView, so this never sees one.
func viewIndexStatements(ref ObjectRef, declared *desired.View, snap *engine.Snapshot) ([]string, string) {
	var uniqueClustered, nonclustered []string
	for _, ix := range declared.Indexes {
		if ix == nil || strings.TrimSpace(ix.Name) == "" {
			continue
		}
		var liveIx *engine.IndexRecord
		if snap != nil {
			liveIx = findIndex(snap, ref.Schema, ref.Name, ix.Name)
		}
		if ix.KeyDirections == nil && liveIx != nil && equalStrings(ix.Columns, liveIx.Keys) && len(liveIx.KeyDirections) != len(ix.Columns) {
			return nil, "view \"" + ref.Name + "\" index " + ix.Name + ": key direction cannot be preserved from the live index — the snapshot carries " + strconv.Itoa(len(liveIx.KeyDirections)) + " direction(s) for " + strconv.Itoa(len(ix.Columns)) + " key column(s)"
		}
		stmt := indexDefinition(ref, resolveIndexFacts(ix, liveIx))
		if strings.EqualFold(ix.Kind, "clustered") {
			uniqueClustered = append(uniqueClustered, stmt)
			continue
		}
		nonclustered = append(nonclustered, stmt)
	}
	return append(uniqueClustered, nonclustered...), ""
}

// createdIndexNote names indexes created on a missing view — no removal.
func createdIndexNote(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return "; index(es) created: " + strings.Join(names, ", ")
}

// removalIndexNote names indexes dropped by ALTER VIEW and re-created —
// the removal is named in the summary (spec: indexed views keep their indexes).
func removalIndexNote(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return "; index removal (re-created in the same delta): " + strings.Join(names, ", ")
}

// --- procedures and functions ----------------------------------------------

func compareRoutine(ownerSchema, name, kind, body string, snap *engine.Snapshot) (Delta, bool) {
	ref := ObjectRef{Schema: ownerSchema, Name: name, Kind: kind}
	if strings.TrimSpace(name) == "" {
		reason := kind + " name is required"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}
	norm := NormalizeBody(body)
	if norm == "" {
		reason := kind + " \"" + name + "\" declared with an empty body — nothing is emitted"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}

	live := findRoutine(snap, ownerSchema, name)

	if live == nil {
		reason := kind + " not found in the live database"
		return Delta{
			Object: ref,
			Op:     OpCreate,
			Reason: reason,
			SQL:    body,
		}, true
	}

	// A live definition missing a body cannot drift — treat as nonsensical.
	liveNorm := NormalizeBody(live.Body)

	// The live definition's captured session settings are a fact the plan
	// must preserve — but only when the plan actually re-creates or alters
	// the routine: kind drift and body drift emit, alignment never does,
	// so an aligned routine's captured settings are never touched.
	if bad := unpreservedSettings(live.Settings); bad != "" &&
		(strings.ToLower(live.Kind) != kind || liveNorm != norm) {
		reason := kind + " \"" + name + "\" drifted; the live definition captured session settings the plan cannot preserve (" + bad + ")"
		return Delta{
			Object: ref,
			Op:     OpAlter,
			Reason: reason,
			SQL:    "/* not realized: " + commentSafe(reason) + " */",
		}, true
	}

	// kind drift — the live object is the same name but a different routine
	// kind — drop and re-create with the declared kind.
	if strings.ToLower(live.Kind) != kind {
		reason := "kind drifted: declared " + kind + " vs live " + live.Kind
		return Delta{
			Object: ref,
			Op:     OpDropRecreate,
			Reason: reason,
			SQL:    "DROP " + strings.ToUpper(live.Kind) + " " + fmtRef(ref) + ";\n" + body,
		}, true
	}

	if liveNorm == norm {
		return Delta{}, false
	}

	reason := "body drifted: declared " + kind + " definition differs from the live one"
	sql := alterRoutineBody(body, kind)
	return Delta{
		Object: ref,
		Op:     OpAlter,
		Reason: reason,
		SQL:    sql,
	}, true
}

// alterRoutineBody rewrites the leading "CREATE <kind>" of a full CREATE
// definition into "CREATE OR ALTER <kind>" — SQL Server's in-place replace
// form for routines. Bodies without the expected CREATE prefix are emitted
// verbatim (honestly — no invented rewrites).
func alterRoutineBody(body, kind string) string {
	start := 0
	for start < len(body) && isSpace(body[start]) {
		start++
	}
	prefix := "CREATE " + strings.ToUpper(kind)
	if len(body)-start < len(prefix) {
		return body
	}
	if strings.ToUpper(body[start:start+len(prefix)]) != prefix {
		return body
	}
	return body[:start] + "CREATE OR ALTER " + strings.ToUpper(kind) + body[start+len(prefix):]
}

// --- triggers ----------------------------------------------------------------

func compareTrigger(ownerSchema, name, kind, body string, snap *engine.Snapshot) (Delta, bool) {
	objKind := "trigger"
	if kind == "ddl" {
		objKind = "ddl_trigger"
	}
	ref := ObjectRef{Schema: ownerSchema, Name: name, Kind: objKind}
	if strings.TrimSpace(name) == "" {
		reason := objKind + " name is required"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}
	norm := NormalizeBody(body)
	if norm == "" {
		reason := kind + " trigger \"" + name + "\" declared with an empty body — nothing is emitted"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}

	live := findTrigger(snap, ownerSchema, name, kind)

	// DML and DDL triggers live in different namespaces (schema-scoped vs
	// database-scoped), so a same-named trigger of the other kind is a
	// different object, not a kind drift: the declared trigger is simply
	// missing and is created without touching the other.
	if live == nil {
		reason := kind + " trigger not found in the live database"
		return Delta{
			Object: ref,
			Op:     OpCreate,
			Reason: reason,
			SQL:    body,
		}, true
	}

	if NormalizeBody(live.Body) == norm {
		return Delta{}, false
	}

	// triggers carry no settings in the snapshot — nothing to preserve.
	reason := "trigger body drifted"
	return Delta{
		Object: ref,
		Op:     OpDropRecreate,
		Reason: reason,
		SQL:    dropTriggerSQL(live, body),
	}, true
}

// dropTriggerSQL builds the drop-and-recreate SQL for a trigger body change.
// Database-scoped DDL triggers drop with ON DATABASE: the bare name resolves
// only the schema-scoped namespace, so a bare DROP TRIGGER misses them.
func dropTriggerSQL(live *engine.TriggerRecord, body string) string {
	var drop string
	if live.Schema == "" {
		drop = "DROP TRIGGER " + quoteIdent(live.Name) + " ON DATABASE"
	} else {
		drop = "DROP TRIGGER " + quoteIdent(live.Schema) + "." + quoteIdent(live.Name)
	}
	return drop + ";\n" + body
}
