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
//   - Live definition settings (routine kinds) are preserved on emit as
//     SET statements; a new object is emitted under QUOTED_IDENTIFIER=ON
//     and ANSI_NULLS=ON. The live settings are stored as entries of
//     "<name> <value>" form (e.g. "QUOTED_IDENTIFIER ON") and emitted as
//     "SET <entry>".
//   - Views are compared as raw SELECT bodies (the declaration shape);
//     declared indexes on an indexed view are re-created in the same batch
//     as the view re-creation — unique clustered first, then nonclustered —
//     with the session settings SQL Server requires for indexed views
//     emitted as their own batch before the view batch (CREATE VIEW and
//     ALTER VIEW must be the first statement in their batch). The view and
//     its indexes share one batch, but the batch is NOT self-transactional:
//     the planner (6.x) wraps it in a transaction; a failed batch rolls back
//     is the planner's guarantee, not this layer's. On the re-creation path
//     the index removal (the indexes dropped by ALTER VIEW) is named in the
//     delta's reason; on a missing-view path the created indexes are named.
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
			end := strings.Index(text[i+2:], "*/")
			if end == -1 {
				i = len(text)
			} else {
				i += 2 + end + 2
			}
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
	return b.String()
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
	schema := doc.DefaultSchema
	out := []Delta{}

	for _, v := range doc.Views {
		if v == nil {
			continue
		}
		if d, ok := compareView(schema, v, snap); ok {
			out = append(out, d)
		}
	}
	for _, p := range doc.Procedures {
		if p == nil {
			continue
		}
		if d, ok := compareRoutine(schema, p.Name, "procedure", p.Body, snap); ok {
			out = append(out, d)
		}
	}
	for _, f := range doc.Functions {
		if f == nil {
			continue
		}
		if d, ok := compareRoutine(schema, f.Name, "function", f.Body, snap); ok {
			out = append(out, d)
		}
	}
	for _, t := range doc.Triggers {
		if t == nil {
			continue
		}
		if d, ok := compareTrigger(schema, t.Name, "dml", t.Body, snap); ok {
			out = append(out, d)
		}
	}
	for _, t := range doc.DDLTriggers {
		if t == nil {
			continue
		}
		if d, ok := compareTrigger(schema, t.Name, "ddl", t.Body, snap); ok {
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

func findTriggerByName(snap *engine.Snapshot, name, kind string) *engine.TriggerRecord {
	for i := range snap.Triggers {
		t := &snap.Triggers[i]
		if strings.EqualFold(t.Kind, kind) && strings.EqualFold(t.Name, name) {
			return t
		}
	}
	return nil
}

func fmtRef(ref ObjectRef) string { return quoteIdent(ref.Schema) + "." + quoteIdent(ref.Name) }

// settingsEmit renders a routine's live definition settings as SET
// statements. Each entry is "<name> <value>" and is emitted as "SET <entry>".
func settingsEmit(settings []string) string {
	var stmts []string
	for _, s := range settings {
		if strings.TrimSpace(s) == "" {
			continue
		}
		stmts = append(stmts, "SET "+s)
	}
	return strings.Join(stmts, ";\n")
}

// --- views ------------------------------------------------------------------

func compareView(defaultSchema string, declared *desired.View, snap *engine.Snapshot) (Delta, bool) {
	ref := ObjectRef{Schema: defaultSchema, Name: declared.Name, Kind: "view"}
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

	// The session settings SQL Server requires for an indexed view (and the
	// standard settings otherwise) are emitted as their own batch before the
	// view batch — SQL Server requires CREATE VIEW / ALTER VIEW to be the
	// first statement in its batch. The view and its indexes then share one
	// batch, so a failed batch leaves the view and its indexes un-created or
	// reverted together (the planner wraps this batch in a transaction).
	// The indexes are named in the reason — every delta is traceable. On the
	// ALTER VIEW path the live indexes are dropped by ALTER VIEW, so the
	// reason names the removal; on the CREATE path there is no removal.
	indexNames := make([]string, 0, len(declared.Indexes))
	for _, ix := range declared.Indexes {
		if ix == nil || strings.TrimSpace(ix.Name) == "" {
			continue
		}
		indexNames = append(indexNames, ix.Name)
	}

	live := findView(snap, defaultSchema, declared.Name)
	if live == nil {
		// CREATE path — the same re-creation batch the dependency-teardown
		// restore emits; the planner wraps this batch in a transaction so a
		// failed batch rolls back view and indexes together.
		return Delta{
			Object: ref,
			Op:     OpCreate,
			Reason: "view not found in the live database" + createdIndexNote(indexNames),
			SQL:    ViewRecreateSQL(ref, declared),
		}, true
	}

	if NormalizeBody(live.Body) == norm {
		return Delta{}, false
	}

	// ALTER VIEW path — the view and its indexes in one batch, the unique
	// clustered index first; the planner wraps this batch in a transaction
	// so a failed batch rolls back both together.
	stmts := []string{}
	stmts = append(stmts, viewSessionSettings(declared)...)
	stmts = append(stmts, "GO")
	stmts = append(stmts, viewAlterStatement(ref, declared))
	stmts = append(stmts, viewIndexStatements(ref, declared)...)
	return Delta{
		Object: ref,
		Op:     OpAlter,
		Reason: "view body drifted" + removalIndexNote(indexNames),
		SQL:    strings.Join(stmts, ";\n"),
	}, true
}

// ViewRecreateSQL emits the re-creation batch for a view: the session
// settings (own batch, so CREATE VIEW — or ALTER VIEW — is the first
// statement of its batch), the view — WITH SCHEMABINDING for an indexed view —
// and every declared index re-created in the same batch as the view, unique
// clustered first. The planner reuses this byte-for-byte for dependency
// teardown/restore so a restored view is re-created exactly as a freshly
// created one.
func ViewRecreateSQL(ref ObjectRef, declared *desired.View) string {
	stmts := []string{}
	stmts = append(stmts, viewSessionSettings(declared)...)
	stmts = append(stmts, "GO")
	stmts = append(stmts, viewCreateStatement(ref, declared))
	stmts = append(stmts, viewIndexStatements(ref, declared)...)
	return strings.Join(stmts, ";\n")
}

// RestoreRoutineSQL emits the re-creation statement for a module the plan
// tears down and restores (procedure or function): the point-in-time settings
// captured from the live object before teardown, then the declared body. A
// module with no captured settings emits the standard settings — the same
// floor the CREATE path emits — so a restored module never silently claims
// settings that were never read.
func RestoreRoutineSQL(body string, settings []string) string {
	var stmts []string
	if emit := settingsEmit(settings); emit != "" {
		// The settings block is terminated with a semicolon before the body —
		// the CREATE and ALTER paths emit the same terminator, so a restored
		// module lands under byte-identical settings semantics.
		stmts = append(stmts, emit+";")
	} else {
		stmts = append(stmts, "SET QUOTED_IDENTIFIER ON; SET ANSI_NULLS ON;")
	}
	stmts = append(stmts, body)
	return strings.Join(stmts, "\n")
}

// RestoreTriggerSQL emits the re-creation statement for a trigger the plan
// tears down and restores: the standard settings, then the declared body.
// Triggers carry no settings in the snapshot, so nothing is captured.
func RestoreTriggerSQL(body string) string {
	return "SET QUOTED_IDENTIFIER ON; SET ANSI_NULLS ON;\n" + body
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

// viewSessionSettings returns the SET statements emitted as their own batch
// before the view batch. Indexed views require the full set — SQL Server
// refuses indexed-view objects otherwise, with NUMERIC_ROUNDABORT OFF —
// plain views get the standard settings.
func viewSessionSettings(declared *desired.View) []string {
	indexed := false
	for _, ix := range declared.Indexes {
		if ix != nil && strings.TrimSpace(ix.Name) != "" {
			indexed = true
			break
		}
	}
	if !indexed {
		return []string{"SET QUOTED_IDENTIFIER ON", "SET ANSI_NULLS ON"}
	}
	return []string{
		"SET QUOTED_IDENTIFIER ON",
		"SET ANSI_NULLS ON",
		"SET ANSI_PADDING ON",
		"SET ANSI_WARNINGS ON",
		"SET CONCAT_NULL_YIELDS_NULL ON",
		"SET NUMERIC_ROUNDABORT OFF",
	}
}

// viewIndexStatements re-creates every declared index on the view in the
// same batch as the view: unique clustered first, then nonclustered — in
// declared order within each class. Non-unique clustered indexes on views
// are refused in compareView, so this never sees one.
func viewIndexStatements(ref ObjectRef, declared *desired.View) []string {
	var uniqueClustered, nonclustered []string
	for _, ix := range declared.Indexes {
		if ix == nil || strings.TrimSpace(ix.Name) == "" {
			continue
		}
		stmt := indexDefinition(ref, ix)
		if strings.EqualFold(ix.Kind, "clustered") {
			uniqueClustered = append(uniqueClustered, stmt)
			continue
		}
		nonclustered = append(nonclustered, stmt)
	}
	return append(uniqueClustered, nonclustered...)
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

func compareRoutine(defaultSchema, name, kind, body string, snap *engine.Snapshot) (Delta, bool) {
	ref := ObjectRef{Schema: defaultSchema, Name: name, Kind: kind}
	if strings.TrimSpace(name) == "" {
		reason := kind + " name is required"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}
	norm := NormalizeBody(body)
	if norm == "" {
		reason := kind + " \"" + name + "\" declared with an empty body — nothing is emitted"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}

	live := findRoutine(snap, defaultSchema, name)

	// kind drift — the live object is the same name but a different routine
	// kind — drop and re-create with the declared kind.
	if live != nil && strings.ToLower(live.Kind) != kind {
		reason := "kind drifted: declared " + kind + " vs live " + live.Kind
		return Delta{
			Object: ref,
			Op:     OpDropRecreate,
			Reason: reason,
			SQL:    "DROP " + strings.ToUpper(live.Kind) + " " + fmtRef(ref) + ";\n" + body,
		}, true
	}

	if live == nil {
		reason := kind + " not found in the live database"
		return Delta{
			Object: ref,
			Op:     OpCreate,
			Reason: reason,
			SQL:    "SET QUOTED_IDENTIFIER ON; SET ANSI_NULLS ON;\n" + body,
		}, true
	}

	// A live definition missing a body cannot drift — treat as nonsensical.
	liveNorm := NormalizeBody(live.Body)
	if liveNorm == norm {
		return Delta{}, false
	}

	reason := "body drifted: declared " + kind + " definition differs from the live one"
	sql := alterRoutineBody(body, kind)
	if settings := settingsEmit(live.Settings); settings != "" {
		sql = settings + ";\n" + sql
	}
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

func compareTrigger(defaultSchema, name, kind, body string, snap *engine.Snapshot) (Delta, bool) {
	objKind := "trigger"
	if kind == "ddl" {
		objKind = "ddl_trigger"
	}
	ref := ObjectRef{Schema: defaultSchema, Name: name, Kind: objKind}
	if strings.TrimSpace(name) == "" {
		reason := objKind + " name is required"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}
	norm := NormalizeBody(body)
	if norm == "" {
		reason := kind + " trigger \"" + name + "\" declared with an empty body — nothing is emitted"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}

	live := findTrigger(snap, defaultSchema, name, kind)

	// kind drift — same name, the live trigger is a different kind —
	// drop and re-create with the declared kind.
	liveWrong := findTriggerByName(snap, name, otherKind(kind))
	if live == nil && liveWrong != nil {
		reason := "kind drifted: declared " + kind + " trigger vs live " + kindOf(liveWrong) + " trigger"
		return Delta{
			Object: ref,
			Op:     OpDropRecreate,
			Reason: reason,
			SQL:    dropTriggerSQL(liveWrong, body),
		}, true
	}

	if live == nil {
		reason := kind + " trigger not found in the live database"
		return Delta{
			Object: ref,
			Op:     OpCreate,
			Reason: reason,
			SQL:    "SET QUOTED_IDENTIFIER ON; SET ANSI_NULLS ON;\n" + body,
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
func dropTriggerSQL(live *engine.TriggerRecord, body string) string {
	var drop string
	if live.Schema == "" {
		drop = "DROP TRIGGER " + quoteIdent(live.Name)
	} else {
		drop = "DROP TRIGGER " + quoteIdent(live.Schema) + "." + quoteIdent(live.Name)
	}
	return drop + ";\n" + body
}

func otherKind(kind string) string {
	if kind == "ddl" {
		return "dml"
	}
	return "ddl"
}

// ddl trigger records lack a schema prefix (ON ALL SERVER or database
// scoped), but carry the kind string; make the reason legible.
func kindOf(t *engine.TriggerRecord) string {
	return strings.ToLower(t.Kind)
}
