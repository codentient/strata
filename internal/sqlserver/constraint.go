// Constraint comparison (task 5.3). Compares declared constraints — primary
// keys, foreign keys, checks, defaults, and unique constraints — against the
// live snapshot by kind, columns, folded expression, enabled state, and (for
// foreign keys) referenced columns and referenced-table identity, and returns
// one additive delta per drifting constraint.
//
// Scope, honestly stated:
//   - Only DECLARED objects are compared, in table declaration order with
//     constraint declaration order preserved within each table. Aligned
//     declared constraints produce no delta; an aligned-but-disabled or
//     untrusted check or foreign-key constraint produces a re-enable delta.
//     SQL Server cannot carry a disabled/untrusted state for a primary
//     key, unique, or default constraint — an aligned-but-disabled record
//     for such a kind is refused honestly, never emitted as an ALTER.
//   - Foreign-key referential actions: declared on_delete / on_update are
//     compared against the live actions, and an omitted action matches any
//     live value. A rebuild carries the declared actions; where the
//     declaration omits one, the attested live action is preserved so a
//     rebuild never silently resets referential behavior — and a live action
//     that is not attested in a preservable form refuses the plan.
//   - A nonsensical declaration (missing required facts, unparseable target,
//     column/target-column count mismatch) produces a refusal-carrying
//     delta — reason and comment-only SQL, no emitted SQL.
//   - Expression comparison uses the folded form via NormalizeBody (comments
//     and whitespace folded; quoted identifiers and string literals
//     preserved) — the same normalization the procedural layer uses.
//   - Re-enable emission: a same-definition check or foreign-key constraint
//     that is disabled (NOCHECK) or enabled-but-untrusted emits `ALTER
//     TABLE ... WITH CHECK CHECK CONSTRAINT [name]`, which re-enables and
//     validates existing rows at apply time. If the constraint ALSO drifts
//     (kind/columns/expression/FK identity) the drift wins and the constraint
//     is drop+recreated — re-enabling a drifted constraint would pretend a
//     fix that does not happen.
//   - Delta order: constraints in table declaration order, declaration
//     order preserved within each table.
package sqlserver

import (
	"strconv"
	"strings"

	"strata/internal/desired"
	"strata/internal/engine"
)

// CompareConstraints compares declared constraints against the live
// snapshot. Every drift produces exactly one delta; aligned constraints
// produce none; nonsensical declarations produce a refusal delta.
func CompareConstraints(doc *desired.Document, snap *engine.Snapshot) []Delta {
	if doc == nil || snap == nil {
		return nil
	}
	if strings.TrimSpace(doc.DefaultSchema) == "" {
		reason := "default_schema is required"
		return []Delta{{Object: ObjectRef{Kind: "document"}, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}}
	}
	out := []Delta{}

	for _, t := range doc.Tables {
		if t == nil {
			continue
		}
		for _, c := range t.Constraints {
			if c == nil {
				continue
			}
			if d, ok := compareConstraint(t, c, snap); ok {
				out = append(out, d)
			}
		}
	}
	return out
}

// --- helpers -----------------------------------------------------------------

func findConstraint(snap *engine.Snapshot, schema, table, name string) *engine.ConstraintRecord {
	for i := range snap.Constraints {
		r := &snap.Constraints[i]
		if strings.EqualFold(r.Schema, schema) && strings.EqualFold(r.Table, table) && strings.EqualFold(r.Name, name) {
			return r
		}
	}
	return nil
}

// quoteIdent renders a name as a bracketed identifier, escaping ] as ]] —
// the same doubling SQL Server uses, so a name containing ] cannot break the
// emitted SQL.
func quoteIdent(name string) string {
	return "[" + strings.ReplaceAll(name, "]", "]]") + "]"
}

// commentSafe neutralizes the comment-closing (and opening) sequences in a
// reason, so the refusal delta's comment-only SQL cannot be closed early by
// user text and become live SQL.
func commentSafe(s string) string {
	return strings.NewReplacer("/*", "* /", "*/", "* /").Replace(s)
}

// normalizeKind folds a declared constraint kind for matching — the same
// fold the desired validator uses (case-insensitive, no trim), so a kind the
// validator rejects is refused here as unknown too. The normalized form is
// what is reported and emitted.
func normalizeKind(kind string) string {
	return strings.ToLower(kind)
}

// foldAction normalizes a referential action to one comparable key: the
// declared snake_case form ("set_null") and SQL Server's catalog desc form
// ("SET NULL") fold to the same key, so case and spacing never fake drift.
func foldAction(s string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), " ", "_"))
}

// actionKeyword renders a supported referential action as SQL Server grammar.
// The second result is false outside the supported domain — the caller
// refuses instead of emitting a guess.
func actionKeyword(s string) (string, bool) {
	switch foldAction(s) {
	case "no_action":
		return "NO ACTION", true
	case "cascade":
		return "CASCADE", true
	case "set_null":
		return "SET NULL", true
	case "set_default":
		return "SET DEFAULT", true
	}
	return "", false
}

// preservedConstraintDefinition renders the definition for a rebuild: declared
// referential actions win; an omitted action carries the attested live action.
// An omitted action whose live value is unattested or unsupported refuses —
// the rebuild would otherwise silently invent SQL Server's NO ACTION default.
func preservedConstraintDefinition(c *desired.Constraint, live *engine.ConstraintRecord) (string, string) {
	if normalizeKind(c.Kind) != "foreign key" {
		return constraintDefinition(c), ""
	}
	preserved := *c
	for _, act := range []struct {
		clause   string
		declared *string
		live     string
	}{
		{"delete", c.OnDelete, live.DeleteAction},
		{"update", c.OnUpdate, live.UpdateAction},
	} {
		if act.declared != nil {
			continue
		}
		kw, ok := actionKeyword(act.live)
		if !ok {
			return "", "live " + act.clause + " action \"" + act.live + "\" is not attested in a preservable form"
		}
		value := kw
		if act.clause == "delete" {
			preserved.OnDelete = &value
		} else {
			preserved.OnUpdate = &value
		}
	}
	return constraintDefinition(&preserved), ""
}

func fmtConstraintRef(schema, table, name string) ObjectRef {
	return ObjectRef{Schema: schema, Name: table + "." + name, Kind: "constraint"}
}

func constraintColumnList(cols []string) string {
	quoted := make([]string, 0, len(cols))
	for _, c := range cols {
		quoted = append(quoted, quoteIdent(c))
	}
	return strings.Join(quoted, ", ")
}

// constraintDefinition emits the table-level constraint definition text
// (after the ADD CONSTRAINT keyword) for a declared constraint.
func constraintDefinition(c *desired.Constraint) string {
	kind := normalizeKind(c.Kind)
	switch kind {
	case "primary key":
		return "PRIMARY KEY (" + constraintColumnList(c.Columns) + ")"
	case "unique":
		return "UNIQUE (" + constraintColumnList(c.Columns) + ")"
	case "check":
		return "CHECK (" + c.Expression + ")"
	case "default":
		return "DEFAULT (" + c.Expression + ") FOR " + quoteIdent(c.Columns[0])
	case "foreign key":
		targetSchema, targetTable := splitTarget(c.Target)
		def := "FOREIGN KEY (" + constraintColumnList(c.Columns) + ") REFERENCES " + quoteIdent(targetSchema) + "." + quoteIdent(targetTable) + " (" + constraintColumnList(c.TargetColumns) + ")"
		for _, act := range []struct {
			clause string
			value  *string
		}{{"DELETE", c.OnDelete}, {"UPDATE", c.OnUpdate}} {
			if act.value == nil {
				continue
			}
			kw, ok := actionKeyword(*act.value)
			if !ok {
				// Unreachable — constraintProblems refuses unknown actions
				// first — emitted honestly rather than silently dropped.
				return "/* not realized: referential action " + commentSafe(*act.value) + " is not supported */"
			}
			def += " ON " + act.clause + " " + kw
		}
		return def
	}
	// Unreachable — constraintProblems refuses unknown kinds before this
	// is reached — honestly emitted rather than silently blank.
	return "/* not realized: constraint kind " + commentSafe(c.Kind) + " is not supported */"
}

// splitTarget splits a declared schema-qualified foreign-key target
// ("dbo.users") into its schema and table parts, trimmed. It returns two
// empty strings for a malformed target (not exactly one dot) — callers
// refuse before this is reached, and the fallback is honest, never guessed.
func splitTarget(target string) (string, string) {
	parts := strings.Split(target, ".")
	if len(parts) != 2 {
		return "", ""
	}
	return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
}

// --- comparison --------------------------------------------------------------

func compareConstraint(table *desired.Table, declared *desired.Constraint, snap *engine.Snapshot) (Delta, bool) {
	ref := fmtConstraintRef(table.Schema, table.Name, declared.Name)
	kind := normalizeKind(declared.Kind)

	// An empty table name is refused before any live lookup — the delta
	// would emit a name that is not SQL Server grammar.
	if strings.TrimSpace(table.Name) == "" {
		reason := "table name is required"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}

	// Nonsensical declarations refuse honestly before any live lookup.
	if bad := constraintProblems(declared); len(bad) > 0 {
		reason := "constraint \"" + declared.Name + "\" on table \"" + table.Name + "\": " + strings.Join(bad, "; ")
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}

	live := findConstraint(snap, table.Schema, table.Name, declared.Name)

	// Missing live — the table exists nowhere (or the constraint is missing);
	// the planner orders the table creation before this ADD.
	if live == nil {
		reason := "constraint \"" + declared.Name + "\" not found in the live database"
		return Delta{
			Object: ref,
			Op:     OpCreate,
			Reason: reason,
			SQL:    "ALTER TABLE " + quoteIdent(table.Schema) + "." + quoteIdent(table.Name) + " ADD CONSTRAINT " + quoteIdent(declared.Name) + " " + constraintDefinition(declared),
		}, true
	}

	// Same-name live constraint — compare the aligned facts.
	var drifts []string
	if !strings.EqualFold(live.Kind, kind) {
		drifts = append(drifts, "kind drifted: declared "+kind+" vs live "+live.Kind)
	}
	if !equalColumns(declared.Columns, live.Columns) {
		drifts = append(drifts, "columns drifted: declared ["+strings.Join(declared.Columns, ", ")+"] vs live ["+strings.Join(live.Columns, ", ")+"]")
	}
	if kind == "check" || kind == "default" {
		declaredExpr := NormalizeBody(declared.Expression)
		liveExpr := NormalizeBody(live.Expression)
		if declaredExpr != liveExpr {
			drifts = append(drifts, "expression drifted: declared \""+declaredExpr+"\" vs live \""+liveExpr+"\"")
		}
	}
	if kind == "foreign key" {
		if !equalColumns(declared.TargetColumns, live.ReferencedColumns) {
			drifts = append(drifts, "referenced columns drifted: declared ["+strings.Join(declared.TargetColumns, ", ")+"] vs live ["+strings.Join(live.ReferencedColumns, ", ")+"]")
		}
		targetSchema, targetTable := splitTarget(declared.Target)
		liveTargetMatches := strings.EqualFold(live.ReferencedSchema, targetSchema) && strings.EqualFold(live.ReferencedTable, targetTable)
		if !liveTargetMatches {
			drifts = append(drifts, "referenced table drifted: declared ["+targetSchema+"].["+targetTable+"] vs live ["+live.ReferencedSchema+"].["+live.ReferencedTable+"]")
		}
		if declared.OnDelete != nil && foldAction(*declared.OnDelete) != foldAction(live.DeleteAction) {
			drifts = append(drifts, "delete action drifted: declared "+foldAction(*declared.OnDelete)+" vs live "+foldAction(live.DeleteAction))
		}
		if declared.OnUpdate != nil && foldAction(*declared.OnUpdate) != foldAction(live.UpdateAction) {
			drifts = append(drifts, "update action drifted: declared "+foldAction(*declared.OnUpdate)+" vs live "+foldAction(live.UpdateAction))
		}
	}

	// Drift — drop and re-create with the declared definition. This wins
	// over any enabled/untrusted state — re-enabling a drifted constraint
	// would pretend a fix that does not happen.
	if len(drifts) > 0 {
		reason := "constraint \"" + declared.Name + "\" drifted: " + strings.Join(drifts, "; ")
		rebuildDef, rebuildRefusal := preservedConstraintDefinition(declared, live)
		if rebuildRefusal != "" {
			rebuildRefusal = reason + "; " + rebuildRefusal
			return Delta{Object: ref, Op: OpAlter, Reason: rebuildRefusal, SQL: "/* not realized: " + commentSafe(rebuildRefusal) + " */"}, true
		}
		sql := "ALTER TABLE " + quoteIdent(table.Schema) + "." + quoteIdent(table.Name) + " DROP CONSTRAINT " + quoteIdent(declared.Name) + ";\n" +
			"ALTER TABLE " + quoteIdent(table.Schema) + "." + quoteIdent(table.Name) + " ADD CONSTRAINT " + quoteIdent(declared.Name) + " " + rebuildDef
		return Delta{Object: ref, Op: OpDropRecreate, Reason: reason, SQL: sql}, true
	}

	// Same definition — but disabled (NOCHECK) or enabled-but-untrusted.
	if !live.Enabled || live.Untrusted {
		// SQL Server only represents a disabled/untrusted state for check and
		// foreign-key constraints — for every other kind, an aligned-but-disabled
		// record is not renderable: refuse honestly, never fabricate an ALTER.
		if kind != "foreign key" && kind != "check" {
			reason := "constraint \"" + declared.Name + "\" (" + kind + ") is " + stateWord(live) + " — not renderable (SQL Server cannot disable " + kind + " constraints)"
			return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
		}
		reason := "constraint \"" + declared.Name + "\" is " + stateWord(live) + " — re-enable and validate"
		return Delta{
			Object: ref,
			Op:     OpAlter,
			Reason: reason,
			SQL:    "ALTER TABLE " + quoteIdent(table.Schema) + "." + quoteIdent(table.Name) + " WITH CHECK CHECK CONSTRAINT " + quoteIdent(declared.Name),
		}, true
	}

	return Delta{}, false
}

// constraintProblems reports facts the declaration cannot carry or must
// carry — the nonsensical cases the comparison refuses honestly.
func constraintProblems(c *desired.Constraint) []string {
	var bad []string
	if strings.TrimSpace(c.Name) == "" {
		bad = append(bad, "missing name")
	}
	kind := normalizeKind(c.Kind)
	requiresColumns := map[string]bool{
		"primary key": true, "unique": true, "default": true, "foreign key": true,
	}
	if requiresColumns[kind] && len(c.Columns) == 0 {
		bad = append(bad, "missing columns")
	}
	if !requiresColumns[kind] && kind != "check" {
		bad = append(bad, "unknown kind \""+c.Kind+"\"")
	}
	if kind == "default" && len(c.Columns) > 1 {
		bad = append(bad, "default constraint declares more than one column (SQL Server defaults are single-column)")
	}
	if kind == "check" && len(c.Columns) > 0 {
		bad = append(bad, "check constraint carries columns (table-level CHECK has no column list)")
	}
	switch kind {
	case "check", "default":
		if strings.TrimSpace(c.Expression) == "" {
			bad = append(bad, "missing expression")
		}
	case "foreign key":
		if strings.TrimSpace(c.Target) == "" {
			bad = append(bad, "missing target")
		} else {
			schemaPart, tablePart := splitTarget(c.Target)
			if schemaPart == "" || tablePart == "" {
				bad = append(bad, "target must be schema.table")
			}
		}
		if len(c.TargetColumns) == 0 {
			bad = append(bad, "missing target_columns")
		}
		if len(c.Columns) > 0 && len(c.TargetColumns) > 0 && len(c.Columns) != len(c.TargetColumns) {
			bad = append(bad, "column/target_column count mismatch (declared "+strconv.Itoa(len(c.Columns))+" vs referenced "+strconv.Itoa(len(c.TargetColumns))+")")
		}
		if c.OnDelete != nil {
			if _, ok := actionKeyword(*c.OnDelete); !ok {
				bad = append(bad, "unknown on_delete action \""+*c.OnDelete+"\"")
			}
		}
		if c.OnUpdate != nil {
			if _, ok := actionKeyword(*c.OnUpdate); !ok {
				bad = append(bad, "unknown on_update action \""+*c.OnUpdate+"\"")
			}
		}
	}
	return bad
}

// equalColumns compares two column lists element-wise and in order —
// length must match and every element must trim + EqualFold — so list
// shape (not just joined text) is compared.
func equalColumns(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(strings.TrimSpace(a[i]), strings.TrimSpace(b[i])) {
			return false
		}
	}
	return true
}

func stateWord(live *engine.ConstraintRecord) string {
	if !live.Enabled && live.Untrusted {
		return "disabled (NOCHECK) and untrusted"
	}
	if !live.Enabled {
		return "disabled (NOCHECK)"
	}
	return "enabled but untrusted"
}
