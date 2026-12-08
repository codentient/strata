package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEngineDerivedListsHistoryTablesAndPartitionObjects(t *testing.T) {
	snap := &Snapshot{
		Tables: []TableRecord{
			{Schema: "dbo", Name: "users", Temporal: true, TemporalHistoryTable: "users_Hist"},
			{Schema: "dbo", Name: "users_Hist"},
			{Schema: "dbo", Name: "orgs", Partitioned: true, PartitionFunction: "pf_orgs", PartitionScheme: "ps_orgs"},
			{Schema: "dbo", Name: "plain"},
		},
		PartitionFunctions: []PartitionFunctionRecord{{Schema: "dbo", Name: "pf_orgs"}},
		PartitionSchemes:   []PartitionSchemeRecord{{Schema: "dbo", Name: "ps_orgs"}},
	}

	derived := snap.EngineDerived()
	kinds := map[DerivedObject]int{}
	for _, d := range derived {
		kinds[d]++
	}

	assert.Equal(t, 1, kinds[DerivedObject{Schema: "dbo", Name: "users_Hist", Kind: "history table"}])
	assert.Equal(t, 1, kinds[DerivedObject{Schema: "dbo", Name: "pf_orgs", Kind: "partition function"}])
	assert.Equal(t, 1, kinds[DerivedObject{Schema: "dbo", Name: "ps_orgs", Kind: "partition scheme"}])
	assert.Equal(t, 3, len(derived), "no duplicates and no extras")
}

func TestEngineDerivedDedupesSharedPartitionObjects(t *testing.T) {
	// Two tables partitioned on the same function/scheme: the objects are
	// identified once, not once per consumer.
	snap := &Snapshot{
		Tables: []TableRecord{
			{Schema: "dbo", Name: "users", Partitioned: true, PartitionFunction: "pf_shared", PartitionScheme: "ps_shared"},
			{Schema: "dbo", Name: "orgs", Partitioned: true, PartitionFunction: "pf_shared", PartitionScheme: "ps_shared"},
		},
		PartitionFunctions: []PartitionFunctionRecord{{Schema: "dbo", Name: "pf_shared"}},
		PartitionSchemes:   []PartitionSchemeRecord{{Schema: "dbo", Name: "ps_shared"}},
	}

	derived := snap.EngineDerived()
	assert.Equal(t, 2, len(derived), "shared function/scheme each reported once")
}

func TestEngineDerivedIsCanonicalRegardlessOfCatalogOrder(t *testing.T) {
	// Same content, catalog order varies: the derivation must be identical.
	forward := &Snapshot{
		Tables: []TableRecord{
			{Schema: "dbo", Name: "users", Temporal: true, TemporalHistoryTable: "users_Hist"},
			{Schema: "dbo", Name: "users_Hist"},
			{Schema: "staging", Name: "orgs", Temporal: true, TemporalHistoryTable: "orgs_Hist"},
			{Schema: "staging", Name: "orgs_Hist"},
		},
		PartitionFunctions: []PartitionFunctionRecord{{Schema: "dbo", Name: "pf_z"}, {Schema: "dbo", Name: "pf_a"}},
		PartitionSchemes:   []PartitionSchemeRecord{{Schema: "staging", Name: "ps_a"}, {Schema: "dbo", Name: "ps_z"}},
	}
	backward := &Snapshot{
		Tables: []TableRecord{
			{Schema: "staging", Name: "orgs", Temporal: true, TemporalHistoryTable: "orgs_Hist"},
			{Schema: "staging", Name: "orgs_Hist"},
			{Schema: "dbo", Name: "users", Temporal: true, TemporalHistoryTable: "users_Hist"},
			{Schema: "dbo", Name: "users_Hist"},
		},
		PartitionFunctions: []PartitionFunctionRecord{{Schema: "dbo", Name: "pf_a"}, {Schema: "dbo", Name: "pf_z"}},
		PartitionSchemes:   []PartitionSchemeRecord{{Schema: "dbo", Name: "ps_z"}, {Schema: "staging", Name: "ps_a"}},
	}

	forwardDerived := forward.EngineDerived()
	backwardDerived := backward.EngineDerived()
	require.NotEmpty(t, forwardDerived)
	assert.Equal(t, forwardDerived, backwardDerived)

	// The canonical order is schema, then name, then kind.
	for i := 1; i < len(forwardDerived); i++ {
		a, b := forwardDerived[i-1], forwardDerived[i]
		if a.Schema == b.Schema && a.Name == b.Name {
			assert.Less(t, a.Kind, b.Kind, "kind ordering within a name is stable")
		} else {
			if a.Schema != b.Schema {
				assert.Less(t, a.Schema, b.Schema, "schema ordering")
			} else {
				assert.Less(t, a.Name, b.Name, "name ordering within a schema")
			}
		}
	}
}

func TestEngineDerivedHandlesNilSnapshotAndEmptySections(t *testing.T) {
	var nilSnap *Snapshot
	assert.Nil(t, nilSnap.EngineDerived(), "nil snapshot derives nothing")

	empty := &Snapshot{}
	assert.Empty(t, empty.EngineDerived(), "empty snapshot derives nothing")
}

func TestEngineDerivedIgnoresMissingHistoryTableName(t *testing.T) {
	// An incomplete temporal table (missing its history table name) is a
	// plan failure — but the pure identification function must not fabricate
	// an identity for it.
	snap := &Snapshot{
		Tables: []TableRecord{{Schema: "dbo", Name: "users", Temporal: true}},
	}
	assert.Empty(t, snap.EngineDerived())
}

func TestEngineDerivedIgnoresEmptyNames(t *testing.T) {
	snap := &Snapshot{
		PartitionFunctions: []PartitionFunctionRecord{{Schema: "", Name: "pf_x"}, {Schema: "dbo", Name: ""}},
		PartitionSchemes:   []PartitionSchemeRecord{{Schema: "", Name: "ps_x"}},
	}
	assert.Empty(t, snap.EngineDerived(), "empty identities are never derived")
}

func TestEngineDerivedIgnoresHistoryTableInAnotherSchema(t *testing.T) {
	// A same-named table in a DIFFERENT schema is not the parent's history
	// table (SQL Server always creates it in the parent's schema) — it is
	// never treated as one.
	snap := &Snapshot{
		Tables: []TableRecord{
			{Schema: "dbo", Name: "users", Temporal: true, TemporalHistoryTable: "users_Hist"},
			{Schema: "staging", Name: "users_Hist"},
		},
	}
	assert.Empty(t, snap.EngineDerived(), "wrong-schema candidates are never derived")
}

func TestEngineDerivedHistoryTableResolvesCaseInsensitively(t *testing.T) {
	snap := &Snapshot{
		Tables: []TableRecord{
			{Schema: "dbo", Name: "users", Temporal: true, TemporalHistoryTable: "USERS_HIST"},
			{Schema: "dbo", Name: "users_Hist"},
		},
	}
	derived := snap.EngineDerived()
	assert.Equal(t, []DerivedObject{{Schema: "dbo", Name: "users_Hist", Kind: "history table"}}, derived)
}

func TestEngineDerivedDedupesCaseVariantRows(t *testing.T) {
	// A half-built snapshot carrying the same partition function in two
	// case-variants reports it once (SQL Server's default collation treats
	// them as the same object).
	snap := &Snapshot{
		PartitionFunctions: []PartitionFunctionRecord{{Schema: "dbo", Name: "PF_users"}, {Schema: "dbo", Name: "pf_users"}},
	}
	derived := snap.EngineDerived()
	assert.Len(t, derived, 1)
	// first-seen wins: the first row's casing survives
	assert.Equal(t, DerivedObject{Schema: "dbo", Name: "PF_users", Kind: "partition function"}, derived[0])
}
