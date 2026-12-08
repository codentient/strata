// Engine-derived object identification. Temporal history tables and partition
// functions and schemes are owned by SQL Server and derived from the declared
// tables — they are never declared in the desired-state file, never reported
// as extra, and never dropped by the delta. This file identifies them from a
// snapshot so the planner can exclude them. Derivation of the DDL itself is a
// later task.
package engine

import (
	"sort"
	"strings"
)

// DerivedObject is an object owned by the engine.
type DerivedObject struct {
	Schema string
	Name   string
	Kind   string // "history table", "partition function", or "partition scheme"
}

// EngineDerived returns every engine-owned object in the snapshot: the
// history table of every temporal table (resolved against the live table
// rows), plus every partition function and partition scheme (reported as-is
// from the section rows). Each object is reported at most once — matched
// case-insensitively by schema and name, exactly by kind — and the result
// is canonically ordered (schema, name, kind): for a clean snapshot (each
// logical object reported exactly once), the list is identical regardless
// of the catalog's return order.
//
// A temporal table whose history table does not resolve contributes nothing
// (a real snapshot never reaches this function in that state — the
// completeness check refuses it before hashing); identities are never
// fabricated from the bare TemporalHistoryTable name.
//
// The returned identities only say which objects are engine-derived; they do
// not carry the DDL (derivation is a later task).
func (s *Snapshot) EngineDerived() []DerivedObject {
	if s == nil {
		return nil
	}
	type dedupKey struct{ schema, name, kind string }
	seen := map[dedupKey]bool{}
	out := []DerivedObject{}

	add := func(schema, name, kind string) {
		if schema == "" || name == "" {
			return
		}
		key := dedupKey{strings.ToLower(schema), strings.ToLower(name), kind}
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, DerivedObject{Schema: schema, Name: name, Kind: kind})
	}

	// History-table identities resolve from the live table rows within the
	// parent table's schema (SQL Server creates the history table there) —
	// the resolved row's identity is the real one, and a same-named table in
	// another schema is never a match. A history table that does not resolve
	// (only possible on a half-built snapshot the completeness check would
	// have refused) is never fabricated.
	//
	// Partition-function and partition-scheme identities are reported as-is
	// from the section rows (full schema, name), each at most once — a
	// half-built snapshot carrying two same-named rows in different schemas
	// keeps both (dedup is on schema+name, not name alone). The bare-name risk
	// belongs to the checkCompleteness lookup (read.go), which is where it
	// is disclosed; this reporting never performs that lookup.
	tableRows := map[string]TableRecord{}
	for _, t := range s.Tables {
		tableRows[strings.ToLower(t.Schema)+"."+strings.ToLower(t.Name)] = t
	}
	for _, t := range s.Tables {
		if t.Temporal && t.TemporalHistoryTable != "" {
			key := strings.ToLower(t.Schema) + "." + strings.ToLower(t.TemporalHistoryTable)
			if row, ok := tableRows[key]; ok {
				add(row.Schema, row.Name, "history table")
			}
		}
	}
	for _, pf := range s.PartitionFunctions {
		add(pf.Schema, pf.Name, "partition function")
	}
	for _, ps := range s.PartitionSchemes {
		add(ps.Schema, ps.Name, "partition scheme")
	}

	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Schema != b.Schema {
			return a.Schema < b.Schema
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Kind < b.Kind
	})
	return out
}
