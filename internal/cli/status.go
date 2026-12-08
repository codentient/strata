package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"strata/internal/desired"
	"strata/internal/engine"
	"strata/internal/publish"
	"strata/internal/sqlserver"
)

// statusReadBound bounds the live-metadata read for status. A package var
// so tests can shrink it; production keeps the same 30-second bound as the
// plan, enforced in the CLI itself (see boundedSnapshot).
var statusReadBound = planReadBound

// boundedSnapshot runs the engine's Snapshot under the observable bound and
// returns either a fresh snapshot or a named error. The CLI enforces the
// bound itself, not via the context the engine may choose to honor: the read
// runs in a goroutine and a bound expiry discards the in-flight call, so a
// pathologically slow engine can never block the command past the bound —
// the caller gets a named error and no stale report. The in-flight goroutine
// is discarded rather than blocking the caller, matching the engine's own
// per-section bounds.
func boundedSnapshot(eng engine.Engine, target string) (*engine.Snapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), statusReadBound)
	defer cancel()
	type result struct {
		snap *engine.Snapshot
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		snap, err := eng.Snapshot(ctx, target)
		ch <- result{snap, err}
	}()
	// A select over the bound is the only race-honest shape. If both the
	// result and the deadline fire in the same instant, either branch is
	// returned: the result branch carries a genuinely fresh, complete
	// snapshot (never stale or partial) or a named error, and the deadline
	// branch carries a named stalled-read error — never a false no-drift
	// account. The result branch may legitimately print "no drift" and
	// exit 0, which is a true account of the database, not an error.
	select {
	case res := <-ch:
		return res.snap, res.err
	case <-ctx.Done():
		return nil, fmt.Errorf("stalled read: live metadata read did not return within %s", statusReadBound)
	}
}

// statusCmd compares the live SQL Server database against the desired-state
// file and reports what differs: declared objects that are missing or
// changed, and extra objects the file does not declare (supported kinds
// only — engine-derived and unsupported objects are never reported). It
// prints a readable summary and the last recorded apply outcome for this
// target, exiting 0 on no drift and non-zero on drift. The live-metadata
// read runs under the same observable bound as the plan (default 30
// seconds), enforced by the CLI: a stalled read reports as a named error
// and no stale drift is printed.
func statusCmd(dir string, args []string, out, errOut io.Writer) int {
	var positional []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			return usageError(out, errOut, "unexpected argument: "+arg)
		}
		positional = append(positional, arg)
	}
	if len(positional) == 0 {
		return usageError(out, errOut, "missing target: usage: strata status <target>")
	}
	if len(positional) > 1 {
		return usageError(out, errOut, "unexpected arguments: "+strings.Join(positional[1:], " "))
	}
	target := strings.TrimSpace(positional[0])
	if target == "" {
		return usageError(out, errOut, "missing target: usage: strata status <target>")
	}

	// Read, parse, and validate the desired-state file — before any
	// connection — with the same named-diagnostic contract as plan.
	path := filepath.Join(dir, "strata.hcl")
	content, readErr := os.ReadFile(path)
	if readErr != nil {
		reportError(errOut, "status", "cannot read %s: %v", path, readErr)
		return exitCodeFailure
	}
	doc, parseErr := desired.Parse(string(content))
	if parseErr != nil {
		reportError(errOut, "status", "%s", parseErr)
		return exitCodeFailure
	}
	if diags := desired.Validate(doc); len(diags) > 0 {
		reportError(errOut, "status", "%s: %d diagnostic(s)", path, len(diags))
		for _, d := range diags {
			reportError(errOut, "status", "  - %s", d)
		}
		return exitCodeFailure
	}

	// The live snapshot, bounded by the same observable bound the plan
	// uses — enforced by the CLI itself, not via the context the engine
	// may choose to honor. Any read failure — including a stalled read —
	// is a named error and no drift is printed: a stale or partial
	// summary would be a false account of the database.
	eng, lookupErr := lookupEngine("SQL Server")
	if lookupErr != nil {
		reportError(errOut, "status", "%s", lookupErr)
		return exitCodeFailure
	}
	snap, snapErr := boundedSnapshot(eng, target)
	if snapErr != nil {
		reportError(errOut, "status", "snapshot: %v", snapErr)
		return exitCodeFailure
	}

	report := buildStatusReport(doc, snap)
	printStatusReport(out, report)
	_, _ = fmt.Fprintln(out, "last apply: "+lastRecordedApply(dir, target))

	if report.hasDrift() {
		return exitCodeFailure
	}
	return 0
}

// driftLine is one reported fact: the category (missing, changed, or
// extra), a legible object identity, and the reason.
type driftLine struct {
	category string
	object   string
	reason   string
}

// statusReport is the drift a status run computed: the missing declared
// objects, the changed declared objects, and the extra live objects.
type statusReport struct {
	missing []driftLine
	changed []driftLine
	extra   []driftLine
	blocked []driftLine
}

func (r *statusReport) hasDrift() bool {
	return len(r.missing)+len(r.changed)+len(r.extra)+len(r.blocked) > 0
}

// buildStatusReport computes the drift between the declared document and
// the live snapshot using the same comparison layer the plan uses: one
// delta per drifting declared object, carrying the honest reason — and a
// separate pass over the snapshot for extra objects the file does not
// declare. A delta's missing-vs-changed classification comes from the live
// presence of its object (not the op), so a nonsensical-declaration delta
// for a missing table still reports as missing.
func buildStatusReport(doc *desired.Document, snap *engine.Snapshot) statusReport {
	defaultSchema := strings.TrimSpace(doc.DefaultSchema)

	synonym := sqlserver.CompareSynonyms(doc, snap)
	deltas := make([]sqlserver.Delta, 0, 16)
	deltas = append(deltas, sqlserver.CompareStructural(doc, snap)...)
	deltas = append(deltas, sqlserver.CompareConstraints(doc, snap)...)
	deltas = append(deltas, sqlserver.CompareProcedurals(doc, snap)...)
	deltas = append(deltas, synonym.Deltas...)

	report := statusReport{}
	add := func(d sqlserver.Delta) {
		identity, missing := objectIdentity(d, doc, snap)
		line := driftLine{object: identity, reason: strings.TrimSpace(d.Reason), category: "changed"}
		if line.reason == "" {
			if missing {
				line.reason = "not present in the live database"
			} else {
				line.reason = "differs from the live definition"
			}
		}
		if missing {
			line.category = "missing"
			report.missing = append(report.missing, line)
			return
		}
		report.changed = append(report.changed, line)
	}
	for _, d := range deltas {
		add(d)
	}

	// A live synonym the plan cannot compare — an unsupported target
	// form whose name matches a declaration — is named honestly: the
	// plan refuses it, and status must not print it as aligned.
	if synonym.Blocker != nil {
		report.blocked = append(report.blocked, driftLine{
			category: "blocked",
			object:   "synonym [" + defaultSchema + "].[" + synonym.Blocker.Name + "]",
			reason:   strings.TrimSpace(synonym.Blocker.Reason),
		})
	}

	// A declared schema with no live counterpart drifts on its own — the
	// comparison layers never compare schemas — and names what is missing.
	liveSchemas := map[string]bool{}
	for _, s := range snap.Schemas {
		liveSchemas[strings.ToLower(strings.TrimSpace(s.Name))] = true
	}
	for _, s := range doc.Schemas {
		if s == nil || strings.TrimSpace(s.Name) == "" {
			continue
		}
		if !liveSchemas[strings.ToLower(strings.TrimSpace(s.Name))] {
			report.missing = append(report.missing, driftLine{
				category: "missing",
				object:   "schema [" + s.Name + "]",
				reason:   "schema not present in the live database",
			})
		}
	}

	// Extra objects: live objects the file does not declare, of supported
	// kinds only — engine-derived and unsupported objects are excluded.
	report.extra = extraObjects(doc, snap, defaultSchema, synonym)

	return report
}

// objectIdentity renders one delta's identity and reports whether the
// object is absent live. It never invents a missing marker from the
// delta's op: presence is the honest classification.
func objectIdentity(d sqlserver.Delta, doc *desired.Document, snap *engine.Snapshot) (identity string, missing bool) {
	kind := d.Object.Kind
	schema := d.Object.Schema
	name := d.Object.Name
	quote := func(s string) string { return "[" + strings.ReplaceAll(s, "]", "]]") + "]" }
	qualified := func(name string) string { return quote(schema) + "." + quote(name) }
	switch kind {
	case "document":
		return "document", false
	case "constraint":
		// The delta's name is "table.constraint"; match it to the exact
		// declared constraint for a precise identity, falling back to the
		// raw form.
		for _, t := range doc.Tables {
			if t == nil {
				continue
			}
			for _, c := range t.Constraints {
				if c == nil {
					continue
				}
				if t.Name+"."+c.Name == name {
					identity = "constraint " + quote(schema) + "." + quote(t.Name) + "." + quote(c.Name)
					return identity, !findConstraintLive(snap, schema, t.Name, c.Name)
				}
			}
		}
		return "constraint " + qualified(name), false
	case "table":
		return "table " + qualified(name), !findTableLive(snap, schema, name)
	case "type":
		return "type " + qualified(name), !findTypeLive(snap, schema, name)
	case "sequence":
		return "sequence " + qualified(name), !findSequenceLive(snap, schema, name)
	case "synonym":
		return "synonym " + qualified(name), !findSynonymLive(snap, schema, name)
	case "view":
		return "view " + qualified(name), !findViewLive(snap, schema, name)
	case "procedure", "function":
		return kind + " " + qualified(name), !findRoutineLive(snap, schema, name)
	case "trigger":
		return "trigger " + qualified(name), !findTriggerLive(snap, schema, name, "dml")
	case "ddl_trigger":
		// DDL triggers are schema-free — the identity carries no schema.
		return "ddl_trigger " + quote(name), !findTriggerLive(snap, "", name, "ddl")
	}
	return name, false
}

// extraObjects lists the live objects the file does not declare. Engine-
// derived objects (temporal history tables, partition functions and
// schemes) and unsupported-form synonyms are never reported. Nested
// constraints are reported only on declared tables (an un-declared table
// is reported as extra and its constraints ride along with it).
func extraObjects(doc *desired.Document, snap *engine.Snapshot, defaultSchema string, synonym sqlserver.SynonymResult) []driftLine {
	quote := func(s string) string { return "[" + strings.ReplaceAll(s, "]", "]]") + "]" }
	lower := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

	declaredSchemas := map[string]bool{}
	for _, s := range doc.Schemas {
		if s == nil || strings.TrimSpace(s.Name) == "" {
			continue
		}
		declaredSchemas[lower(s.Name)] = true
	}
	declaredTableNames := map[string]*desired.Table{}
	for _, t := range doc.Tables {
		if t == nil || strings.TrimSpace(t.Name) == "" {
			continue
		}
		declaredTableNames[lower(t.Name)] = t
	}
	declaredTypeNames := map[string]bool{}
	for _, t := range doc.Types {
		if t == nil || strings.TrimSpace(t.Name) == "" {
			continue
		}
		declaredTypeNames[lower(t.Name)] = true
	}
	declaredSequenceNames := map[string]bool{}
	for _, q := range doc.Sequences {
		if q == nil || strings.TrimSpace(q.Name) == "" {
			continue
		}
		declaredSequenceNames[lower(q.Name)] = true
	}
	declaredSynonymNames := map[string]bool{}
	for _, s := range doc.Synonyms {
		if s == nil || strings.TrimSpace(s.Name) == "" {
			continue
		}
		declaredSynonymNames[lower(s.Name)] = true
	}
	declaredViews := map[string]*desired.View{}
	declaredViewNames := map[string]bool{}
	for _, v := range doc.Views {
		if v == nil || strings.TrimSpace(v.Name) == "" {
			continue
		}
		declaredViewNames[lower(v.Name)] = true
		declaredViews[lower(v.Name)] = v
	}
	declaredRoutineNames := map[string]bool{}
	for _, p := range doc.Procedures {
		if p == nil || strings.TrimSpace(p.Name) == "" {
			continue
		}
		declaredRoutineNames[lower(p.Name)] = true
	}
	for _, f := range doc.Functions {
		if f == nil || strings.TrimSpace(f.Name) == "" {
			continue
		}
		declaredRoutineNames[lower(f.Name)] = true
	}
	declaredTriggerNames := map[string]bool{}
	for _, t := range doc.Triggers {
		if t == nil || strings.TrimSpace(t.Name) == "" {
			continue
		}
		declaredTriggerNames[lower(t.Name)] = true
	}
	declaredDDLTriggerNames := map[string]bool{}
	for _, t := range doc.DDLTriggers {
		if t == nil || strings.TrimSpace(t.Name) == "" {
			continue
		}
		declaredDDLTriggerNames[lower(t.Name)] = true
	}

	// Engine-derived identities (history tables) are never reported as extra.
	derived := map[string]bool{}
	for _, d := range snap.EngineDerived() {
		derived[strings.ToLower(strings.TrimSpace(d.Schema))+"."+strings.ToLower(strings.TrimSpace(d.Name))] = true
	}

	// Skipped synonyms are unsupported-form live synonyms — never extra.
	skipped := map[string]bool{}
	for _, s := range synonym.Skipped {
		skipped[strings.ToLower(strings.TrimSpace(s.Schema))+"."+strings.ToLower(strings.TrimSpace(s.Name))] = true
	}
	// The blocker names the one unsupported live synonym the plan refuses;
	// it is never reported as extra either.
	var blockerKey string
	if synonym.Blocker != nil {
		blockerKey = strings.ToLower(strings.TrimSpace(synonym.Blocker.Schema)) + "." + strings.ToLower(strings.TrimSpace(synonym.Blocker.Name))
	}

	inDefaultSchema := func(schema string) bool {
		return strings.EqualFold(strings.TrimSpace(schema), defaultSchema)
	}

	var extra []driftLine
	add := func(kind, schema, name string) {
		extra = append(extra, driftLine{
			category: "extra",
			object:   kind + " " + quote(schema) + "." + quote(name),
			reason:   "not declared",
		})
	}

	for _, s := range snap.Schemas {
		name := strings.TrimSpace(s.Name)
		if name == "" || declaredSchemas[lower(name)] {
			continue
		}
		extra = append(extra, driftLine{
			category: "extra",
			object:   "schema " + quote(name),
			reason:   "not declared",
		})
	}
	for _, t := range snap.Tables {
		name := strings.TrimSpace(t.Name)
		schema := strings.TrimSpace(t.Schema)
		if name == "" {
			continue
		}
		if derived[strings.ToLower(schema)+"."+strings.ToLower(name)] {
			continue
		}
		if inDefaultSchema(schema) && declaredTableNames[lower(name)] != nil {
			continue
		}
		add("table", schema, name)
	}
	for _, t := range snap.Types {
		name := strings.TrimSpace(t.Name)
		schema := strings.TrimSpace(t.Schema)
		if name == "" {
			continue
		}
		if inDefaultSchema(schema) && declaredTypeNames[lower(name)] {
			continue
		}
		add("type", schema, name)
	}
	for _, q := range snap.Sequences {
		name := strings.TrimSpace(q.Name)
		schema := strings.TrimSpace(q.Schema)
		if name == "" {
			continue
		}
		if inDefaultSchema(schema) && declaredSequenceNames[lower(name)] {
			continue
		}
		add("sequence", schema, name)
	}
	for _, rec := range snap.Synonyms {
		name := strings.TrimSpace(rec.Name)
		schema := strings.TrimSpace(rec.Schema)
		if name == "" {
			continue
		}
		key := strings.ToLower(schema) + "." + strings.ToLower(name)
		if skipped[key] || key == blockerKey {
			continue
		}
		if inDefaultSchema(schema) && declaredSynonymNames[lower(name)] {
			continue
		}
		add("synonym", schema, name)
	}
	for _, v := range snap.Views {
		name := strings.TrimSpace(v.Name)
		schema := strings.TrimSpace(v.Schema)
		if name == "" {
			continue
		}
		if inDefaultSchema(schema) && declaredViewNames[lower(name)] {
			continue
		}
		add("view", schema, name)
	}
	for _, r := range snap.Routines {
		name := strings.TrimSpace(r.Name)
		schema := strings.TrimSpace(r.Schema)
		if name == "" {
			continue
		}
		if inDefaultSchema(schema) && declaredRoutineNames[lower(name)] {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(r.Kind))
		if kind != "function" {
			kind = "procedure"
		}
		add(kind, schema, name)
	}
	for _, t := range snap.Triggers {
		name := strings.TrimSpace(t.Name)
		schema := strings.TrimSpace(t.Schema)
		if name == "" {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(t.Kind))
		if kind == "ddl" {
			if declaredDDLTriggerNames[lower(name)] {
				continue
			}
			extra = append(extra, driftLine{
				category: "extra",
				object:   "ddl_trigger " + quote(name),
				reason:   "not declared",
			})
			continue
		}
		if inDefaultSchema(schema) && declaredTriggerNames[lower(name)] {
			continue
		}
		add("trigger", schema, name)
	}
	// Extra indexes on declared tables and declared views: an index the
	// file does not declare on a declared object is reported — an
	// undeclared object reports as extra and its indexes ride along.
	indexOwner := func(owner string) ([]*desired.Index, bool) {
		if table, ok := declaredTableNames[lower(owner)]; ok {
			return table.Indexes, true
		}
		if view, ok := declaredViews[lower(owner)]; ok {
			return view.Indexes, true
		}
		return nil, false
	}
	for _, ix := range snap.Indexes {
		name := strings.TrimSpace(ix.Name)
		owner := strings.TrimSpace(ix.Table)
		schema := strings.TrimSpace(ix.Schema)
		if name == "" || owner == "" {
			continue
		}
		declaredIndexes, declared := indexOwner(owner)
		if !declared || !inDefaultSchema(schema) {
			continue
		}
		matched := false
		for _, declared := range declaredIndexes {
			if declared == nil {
				continue
			}
			if strings.EqualFold(declared.Name, name) {
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		extra = append(extra, driftLine{
			category: "extra",
			object:   "index " + quote(schema) + "." + quote(owner) + "." + quote(name),
			reason:   "not declared",
		})
	}
	for _, c := range snap.Constraints {
		if strings.TrimSpace(c.Table) == "" || strings.TrimSpace(c.Name) == "" {
			continue
		}
		table, ok := declaredTableNames[lower(c.Table)]
		if !ok || !inDefaultSchema(c.Schema) {
			continue
		}
		matched := false
		for _, declared := range table.Constraints {
			if declared == nil {
				continue
			}
			if strings.EqualFold(declared.Name, c.Name) {
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		extra = append(extra, driftLine{
			category: "extra",
			object:   "constraint " + quote(c.Schema) + "." + quote(c.Table) + "." + quote(c.Name),
			reason:   "not declared",
		})
	}
	return extra
}

// --- live existence checks ----------------------------------------------------
// Same matching semantics as the comparison layer: trimmed, case-insensitive
// on (schema, name) — DDL triggers are schema-free and match by name alone.

func findTableLive(snap *engine.Snapshot, schema, name string) bool {
	for i := range snap.Tables {
		t := &snap.Tables[i]
		if strings.EqualFold(strings.TrimSpace(t.Schema), strings.TrimSpace(schema)) && strings.EqualFold(strings.TrimSpace(t.Name), strings.TrimSpace(name)) {
			return true
		}
	}
	return false
}

func findTypeLive(snap *engine.Snapshot, schema, name string) bool {
	for i := range snap.Types {
		t := &snap.Types[i]
		if strings.EqualFold(strings.TrimSpace(t.Schema), strings.TrimSpace(schema)) && strings.EqualFold(strings.TrimSpace(t.Name), strings.TrimSpace(name)) {
			return true
		}
	}
	return false
}

func findSequenceLive(snap *engine.Snapshot, schema, name string) bool {
	for i := range snap.Sequences {
		q := &snap.Sequences[i]
		if strings.EqualFold(strings.TrimSpace(q.Schema), strings.TrimSpace(schema)) && strings.EqualFold(strings.TrimSpace(q.Name), strings.TrimSpace(name)) {
			return true
		}
	}
	return false
}

func findViewLive(snap *engine.Snapshot, schema, name string) bool {
	for i := range snap.Views {
		v := &snap.Views[i]
		if strings.EqualFold(strings.TrimSpace(v.Schema), strings.TrimSpace(schema)) && strings.EqualFold(strings.TrimSpace(v.Name), strings.TrimSpace(name)) {
			return true
		}
	}
	return false
}

func findRoutineLive(snap *engine.Snapshot, schema, name string) bool {
	for i := range snap.Routines {
		r := &snap.Routines[i]
		if strings.EqualFold(strings.TrimSpace(r.Schema), strings.TrimSpace(schema)) && strings.EqualFold(strings.TrimSpace(r.Name), strings.TrimSpace(name)) {
			return true
		}
	}
	return false
}

func findTriggerLive(snap *engine.Snapshot, schema, name, kind string) bool {
	for i := range snap.Triggers {
		t := &snap.Triggers[i]
		if !strings.EqualFold(strings.TrimSpace(t.Kind), strings.TrimSpace(kind)) {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(t.Name), strings.TrimSpace(name)) {
			continue
		}
		if kind == "ddl" {
			return true
		}
		if strings.EqualFold(strings.TrimSpace(t.Schema), strings.TrimSpace(schema)) {
			return true
		}
	}
	return false
}

func findSynonymLive(snap *engine.Snapshot, schema, name string) bool {
	for i := range snap.Synonyms {
		rec := &snap.Synonyms[i]
		if strings.EqualFold(strings.TrimSpace(rec.Schema), strings.TrimSpace(schema)) && strings.EqualFold(strings.TrimSpace(rec.Name), strings.TrimSpace(name)) {
			return true
		}
	}
	return false
}

func findConstraintLive(snap *engine.Snapshot, schema, table, name string) bool {
	for i := range snap.Constraints {
		c := &snap.Constraints[i]
		if strings.EqualFold(strings.TrimSpace(c.Schema), strings.TrimSpace(schema)) && strings.EqualFold(strings.TrimSpace(c.Table), strings.TrimSpace(table)) {
			if name == "" || strings.EqualFold(strings.TrimSpace(c.Name), strings.TrimSpace(name)) {
				return true
			}
		}
	}
	return false
}

// printStatusReport writes the drift summary — the reason lines only, never
// SQL and never a re-plan — and the last recorded apply outcome is printed
// by the caller.
func printStatusReport(out io.Writer, report statusReport) {
	if !report.hasDrift() {
		_, _ = fmt.Fprintln(out, "status: no drift")
		return
	}
	_, _ = fmt.Fprintln(out, "status: drift detected")
	for _, group := range [][]driftLine{report.missing, report.blocked, report.changed, report.extra} {
		for _, line := range group {
			_, _ = fmt.Fprintf(out, "  %s: %s — %s\n", line.category, line.object, line.reason)
		}
	}
}

// lastRecordedApply reads the history file and reports the last recorded
// apply outcome for this target — success, failure, interrupted, or
// refused — with its timestamp. A missing file reports "none recorded". An
// unreadable or malformed file reports "unavailable" — never a failure,
// and never an assertion that the history says no.
func lastRecordedApply(dir, target string) string {
	histPath := filepath.Join(dir, publish.HistoryFileName)
	stat, err := os.Lstat(histPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "none recorded"
		}
		return "unavailable"
	}
	if !stat.Mode().IsRegular() {
		return "unavailable"
	}
	historyBytes, readErr := readRegularFile(histPath)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return "none recorded"
		}
		return "unavailable"
	}
	if err := publish.ValidateHistoryBytes(historyBytes); err != nil {
		return "unavailable"
	}
	records, err := publish.ParseHistoryRecords(historyBytes)
	if err != nil {
		return "unavailable"
	}
	for i := len(records) - 1; i >= 0; i-- {
		r := records[i]
		if r.Target == nil || *r.Target != target {
			continue
		}
		switch r.Outcome {
		case publish.OutcomeSuccess, publish.OutcomeFailure, publish.OutcomeInterrupted, publish.OutcomeRefused:
			return string(r.Outcome) + " (" + r.Timestamp + ")"
		}
	}
	return "none recorded"
}
