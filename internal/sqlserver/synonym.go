// Synonym comparison (task 5.4). Compares declared synonyms against the
// live synonyms by base object, schema, and target form, and returns one
// delta per drifting declared synonym.
//
// Scope, honestly stated:
//   - Only DECLARED objects are compared — the synonym is schema-scoped to
//     the default schema, in declaration order. A declared synonym with no
//     live record drifts (create delta); an aligned declared synonym
//     produces no delta.
//   - Three- or four-part live targets are unsupported: a live synonym
//     with such a recorded target is named and skipped — never retargeted
//     and never dropped — unless its name matches a synonym declared in
//     the file, in which case the plan fails as a blocker (the comparison
//     refuses to render that synonym's delta and hands the blocker to the
//     planner; the planner writes no artifact). The same holds for a
//     degenerate record — fewer than two bracket-aware parts — which cannot
//     attest a supported target.
//   - Supported live records compare their resolved base (schema + object)
//     against the declared target's resolved base — case-insensitively.
//     The declared form is always one or two parts (the validator rejects
//     more), and it resolves to the same qualified base as the recorded
//     form, so the compared dimensions reduce honestly to base object and
//     base schema; the recorded "two-part" form is covered by the supported
//     branch (unsupported forms are blocked or skipped before this point).
//   - A nonsensical declaration (missing name, empty or unparseable target,
//     empty parts, more than two parts) produces a refusal-carrying delta —
//     reason and comment-only SQL, no emitted SQL.
//   - Live-only synonyms (no declaration) are not rendered here — removals
//     are the planner's concern (6.x).
//   - Retarget emission: DROP SYNONYM + CREATE SYNONYM — a synonym cannot
//     be altered in place; a drift is a drop and re-create.
//   - Delta order is declaration order.
package sqlserver

import (
	"fmt"
	"strings"

	"strata/internal/desired"
	"strata/internal/engine"
)

// SynonymBlocker is an unsupported live synonym whose name matches a
// synonym declared in the file. The planner must fail the plan naming it
// — no artifact is written and no delta for that synonym is rendered.
type SynonymBlocker struct {
	Schema     string
	Name       string
	TargetForm string // "three-part", "four-part", or "degenerate"
	Reason     string
}

// SkippedSynonym is an unsupported live synonym whose name matches no
// declaration — named in the plan output and skipped. No delta is
// rendered for it: no retarget, no drop.
type SkippedSynonym struct {
	Schema     string
	Name       string
	TargetForm string
}

// SynonymResult is the outcome of comparing declared synonyms against the
// live snapshot: one delta per drifting declared synonym, the skipped
// unsupported live synonyms, and any blocker.
type SynonymResult struct {
	Deltas  []Delta
	Skipped []SkippedSynonym
	Blocker *SynonymBlocker
}

// CompareSynonyms compares declared synonyms against the live snapshot.
func CompareSynonyms(doc *desired.Document, snap *engine.Snapshot) SynonymResult {
	if doc == nil || snap == nil {
		return SynonymResult{}
	}
	if strings.TrimSpace(doc.DefaultSchema) == "" {
		reason := "default_schema is required"
		return SynonymResult{Deltas: []Delta{{Object: ObjectRef{Kind: "document"}, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}}}
	}
	schema := doc.DefaultSchema
	out := []Delta{}
	var skipped []SkippedSynonym
	var blocker *SynonymBlocker

	// Declared names, lower-cased trimmed — name-only match per the spec.
	declaredNames := map[string]bool{}
	for _, s := range doc.Synonyms {
		if s == nil || strings.TrimSpace(s.Name) == "" {
			continue
		}
		declaredNames[strings.ToLower(strings.TrimSpace(s.Name))] = true
	}

	// Blocker determination, whole snapshot — any unsupported live record
	// whose name matches any declaration makes the plan fail; the first
	// such record is the named blocker. This runs before the per-declared
	// loop so a refused (nonsensical) declaration still gates its own
	// unsupported live record.
	for _, rec := range snap.Synonyms {
		if !isUnsupportedForm(rec.TargetForm) {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(rec.Name))
		if declaredNames[key] {
			blocker = &SynonymBlocker{
				Schema:     rec.Schema,
				Name:       rec.Name,
				TargetForm: rec.TargetForm,
				Reason:     fmt.Sprintf("live synonym %q recorded as %s — a target this plan does not support", rec.Schema+"."+rec.Name, rec.TargetForm),
			}
			break
		}
	}

	// Skipped: unsupported live synonyms whose names match no declaration —
	// named in the plan output, never retargeted, never dropped.
	for _, rec := range snap.Synonyms {
		if !isUnsupportedForm(rec.TargetForm) {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(rec.Name))
		if !declaredNames[key] {
			skipped = append(skipped, SkippedSynonym{Schema: rec.Schema, Name: rec.Name, TargetForm: rec.TargetForm})
		}
	}

	blockerName := ""
	if blocker != nil {
		blockerName = strings.ToLower(strings.TrimSpace(blocker.Name))
	}

	for _, s := range doc.Synonyms {
		if s == nil {
			continue
		}
		ref := ObjectRef{Schema: schema, Name: s.Name, Kind: "synonym"}

		// Honest refusal before any live lookup.
		if bad := synonymProblems(s); bad != "" {
			out = append(out, Delta{Object: ref, Op: OpAlter, Reason: bad, SQL: "/* not realized: " + commentSafe(bad) + " */"})
			continue
		}

		// A declared synonym gated by the blocker renders no delta — no
		// retarget, no create.
		if blocker != nil && strings.ToLower(strings.TrimSpace(s.Name)) == blockerName {
			continue
		}

		targetSchema, baseObject := resolveSynonymTarget(schema, s.Target)

		// Supported live record matching schema+name — drift comparison.
		live := findLiveSynonym(snap, schema, s.Name)
		if live == nil {
			reason := fmt.Sprintf("synonym %q not present in the live database", ref.String())
			out = append(out, Delta{
				Object: ref,
				Op:     OpCreate,
				Reason: reason,
				SQL:    createSynonymSQL(schema, s.Name, targetSchema, baseObject),
			})
			continue
		}

		var reasons []string
		if !strings.EqualFold(live.BaseSchema, targetSchema) {
			reasons = append(reasons, fmt.Sprintf("base schema %q vs declared %q", live.BaseSchema, targetSchema))
		}
		if !strings.EqualFold(live.BaseObject, baseObject) {
			reasons = append(reasons, fmt.Sprintf("base object %q vs declared %q", live.BaseObject, baseObject))
		}
		if len(reasons) == 0 {
			continue
		}
		reason := fmt.Sprintf("synonym %q drifted: %s", ref.String(), strings.Join(reasons, "; "))
		out = append(out, Delta{
			Object: ref,
			Op:     OpDropRecreate,
			Reason: reason,
			SQL:    dropCreateSynonymSQL(schema, s.Name, targetSchema, baseObject),
		})
	}

	return SynonymResult{Deltas: out, Skipped: skipped, Blocker: blocker}
}

// synonymProblems refuses a declaration with nonsensical facts before any
// live lookup — empty name, empty or unparseable target, empty parts,
// more than two parts.
func synonymProblems(s *desired.Synonym) string {
	if strings.TrimSpace(s.Name) == "" {
		return "missing synonym name"
	}
	target := strings.TrimSpace(s.Target)
	if target == "" {
		return "missing synonym target"
	}
	parts := strings.Split(target, ".")
	if len(parts) > 2 {
		return fmt.Sprintf("target %q: more than schema-qualified form (schema.object) — cross-database or cross-server targets are not supported", target)
	}
	if strings.TrimSpace(parts[len(parts)-1]) == "" {
		return fmt.Sprintf("target %q has an empty object part", target)
	}
	if len(parts) == 2 && strings.TrimSpace(parts[0]) == "" {
		return fmt.Sprintf("target %q has an empty schema part", target)
	}
	return ""
}

// resolveSynonymTarget resolves a declared target string into the base
// schema and object, applying the default schema for a one-part target.
func resolveSynonymTarget(defaultSchema, target string) (schema, object string) {
	parts := strings.Split(target, ".")
	if len(parts) == 1 {
		return defaultSchema, strings.TrimSpace(parts[0])
	}
	return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
}

// isUnsupportedForm reports whether the recorded target form is one this
// plan does not support: a three- or four-part cross-database or
// cross-server reference, or a degenerate record (fewer than two
// bracket-aware parts) that cannot attest a supported target.
func isUnsupportedForm(form string) bool {
	return form == "three-part" || form == "four-part" || form == "degenerate"
}

// createSynonymSQL emits a CREATE SYNONYM for a missing declared synonym.
func createSynonymSQL(schema, name, targetSchema, baseObject string) string {
	return "CREATE SYNONYM " + quoteIdent(schema) + "." + quoteIdent(name) + " FOR " + quoteIdent(targetSchema) + "." + quoteIdent(baseObject) + ";"
}

// dropCreateSynonymSQL emits the retarget as a drop and re-create.
func dropCreateSynonymSQL(schema, name, targetSchema, baseObject string) string {
	return "DROP SYNONYM " + quoteIdent(schema) + "." + quoteIdent(name) + ";\n" + createSynonymSQL(schema, name, targetSchema, baseObject)
}

// findLiveSynonym finds the live record for the declared synonym's
// schema+name — the supported comparison match. Names are compared
// trimmed + case-insensitively, matching the declared-names key.
func findLiveSynonym(snap *engine.Snapshot, schema, name string) *engine.SynonymRecord {
	for i := range snap.Synonyms {
		rec := &snap.Synonyms[i]
		if strings.EqualFold(strings.TrimSpace(rec.Schema), strings.TrimSpace(schema)) && strings.EqualFold(strings.TrimSpace(rec.Name), strings.TrimSpace(name)) {
			return rec
		}
	}
	return nil
}
