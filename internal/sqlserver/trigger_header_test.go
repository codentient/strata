package sqlserver

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/desired"
	"strata/internal/engine"
)

func TestParseTriggerHeaderForms(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		ok     bool
		verb   string
		trig   string
		schema string
		table  string
		scope  string
	}{
		{"plain create", "CREATE TRIGGER trg ON dbo.events AFTER INSERT AS SELECT 1", true, "create", "trg", "dbo", "events", ""},
		{"brackets and comments", "/* c */ CREATE -- x\nTRIGGER [trg] ON [audit].[ev] AFTER UPDATE AS SELECT 1", true, "create", "trg", "audit", "ev", ""},
		{"create or alter quoted one-part parent", "CREATE OR ALTER TRIGGER \"trg\" ON ev AFTER INSERT AS SELECT 1", true, "create_or_alter", "trg", "", "ev", ""},
		{"alter", "ALTER TRIGGER trg ON dbo.events AFTER INSERT AS SELECT 1", true, "alter", "trg", "dbo", "events", ""},
		{"comment inside parent", "CREATE TRIGGER trg ON dbo./*x*/events AFTER INSERT AS SELECT 1", true, "create", "trg", "dbo", "events", ""},
		{"ddl on database", "CREATE TRIGGER trg ON DATABASE FOR ALTER_TABLE AS SELECT 1", true, "create", "trg", "", "", "database"},
		{"ddl on all server", "CREATE TRIGGER trg ON ALL SERVER FOR CREATE_TABLE AS SELECT 1", true, "create", "trg", "", "", "server"},
		{"unknown verb", "DROP TRIGGER trg ON dbo.events", false, "", "", "", "", ""},
		{"qualified trigger name", "CREATE TRIGGER dbo.trg ON dbo.events AFTER INSERT AS SELECT 1", true, "create", "trg", "dbo", "events", ""},
		{"missing on", "CREATE TRIGGER trg", false, "", "", "", "", ""},
		{"not a trigger", "CREATE PROCEDURE p AS SELECT 1", false, "", "", "", "", ""},
		{"unterminated comment", "CREATE /* open TRIGGER trg ON dbo.events AS SELECT 1", false, "", "", "", "", ""},
		{"unterminated bracket", "CREATE TRIGGER [trg ON dbo.events AFTER INSERT AS SELECT 1", false, "", "", "", "", ""},
		{"qualified name missing identifier", "CREATE TRIGGER dbo.; ON dbo.events AS SELECT 1", false, "", "", "", "", ""},
		{"on with no parent", "CREATE TRIGGER trg ON", false, "", "", "", "", ""},
		{"all without server", "CREATE TRIGGER trg ON ALL SCHEMA FOR x AS SELECT 1", false, "", "", "", "", ""},
		{"parent dot dangling", "CREATE TRIGGER trg ON dbo. AS SELECT 1", false, "", "", "", "", ""},
		{"create or without alter", "CREATE OR DROP TRIGGER trg ON dbo.t AS SELECT 1", false, "", "", "", "", ""},
		{"bracket escape", "CREATE TRIGGER [a]]b] ON [x].[y] AFTER INSERT AS SELECT 1", true, "create", "a]b", "x", "y", ""},
		{"quote escape", "CREATE TRIGGER \"a\"\"b\" ON \"x\".\"y\" AFTER INSERT AS SELECT 1", true, "create", "a\"b", "x", "y", ""},
		{"unterminated quote", "CREATE TRIGGER \"trg ON dbo.events AS SELECT 1", false, "", "", "", "", ""},
		{"junk before verb", "; CREATE TRIGGER trg ON dbo.t AS SELECT 1", false, "", "", "", "", ""},
		{"junk where keyword expected", "CREATE ; TRIGGER trg ON dbo.t AS SELECT 1", false, "", "", "", "", ""},
		{"delimited verb refuses", "[CREATE] TRIGGER trg ON dbo.t AS SELECT 1", false, "", "", "", "", ""},
		{"delimited keyword refuses", "CREATE [TRIGGER] trg ON dbo.t AS SELECT 1", false, "", "", "", "", ""},
		{"bracketed AS parent", "CREATE TRIGGER trg ON [dbo].[AS] AFTER INSERT AS SELECT 1", true, "create", "trg", "dbo", "AS", ""},
		{"three-part parent refuses", "CREATE TRIGGER trg ON a.b.c AFTER INSERT AS SELECT 1", false, "", "", "", "", ""},
		{"three-part parent spaced refuses", "CREATE TRIGGER trg ON a.b . c AFTER INSERT AS SELECT 1", false, "", "", "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, ok := ParseTriggerHeader(c.body)
			require.Equal(t, c.ok, ok)
			if !ok {
				return
			}
			assert.Equal(t, c.verb, h.Verb)
			assert.Equal(t, c.trig, h.Name)
			assert.Equal(t, c.schema, h.ParentSchema)
			assert.Equal(t, c.table, h.ParentTable)
			assert.Equal(t, c.scope, h.Scope)
		})
	}
}

func TestResolveTriggerParent(t *testing.T) {
	schema, table, ok := resolveDeclaredParent("[audit].[ev]", "dbo")
	require.True(t, ok)
	assert.Equal(t, "audit", schema)
	assert.Equal(t, "ev", table)

	schema, table, ok = resolveDeclaredParent("ev", "dbo")
	require.True(t, ok)
	assert.Equal(t, "dbo", schema)
	assert.Equal(t, "ev", table)

	_, _, ok = resolveDeclaredParent("a.b.c", "dbo")
	assert.False(t, ok)
	_, _, ok = resolveDeclaredParent("dbo.", "dbo")
	assert.False(t, ok)

	schema, table, ok = resolveDeclaredParent("[a]]b]", "dbo")
	require.True(t, ok)
	assert.Equal(t, "dbo", schema)
	assert.Equal(t, "a]b", table)

	_, _, ok = resolveDeclaredParent("a]b", "dbo")
	assert.False(t, ok)

	_, _, ok = resolveDeclaredParent("", "dbo")
	assert.False(t, ok)

	schema, table, ok = resolveDeclaredParent("\"x\".\"y\"", "dbo")
	require.True(t, ok)
	assert.Equal(t, "x", schema)
	assert.Equal(t, "y", table)
}

func triggerSnap() *engine.Snapshot {
	return &engine.Snapshot{
		Target: "localhost",
		Triggers: []engine.TriggerRecord{
			{Schema: "dbo", Name: "trg_ev", Kind: "dml", ParentSchema: "dbo", ParentTable: "events", Body: "CREATE TRIGGER dbo.trg_ev ON dbo.events AFTER INSERT AS SELECT 1"},
		},
	}
}

func TestAttestTriggersAcceptsAttestedDeclarations(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Triggers: []*desired.Trigger{
			{Schema: "dbo", Name: "trg_ev", On: "dbo.events", Body: "CREATE TRIGGER dbo.trg_ev ON dbo.events AFTER INSERT AS SELECT 1"},
			{Schema: "audit", Name: "trg_bracketed", On: "[audit].[aux]", Body: "/* h */ CREATE TRIGGER [trg_bracketed] ON [audit].[aux] AFTER INSERT AS SELECT 1"},
		},
		DDLTriggers: []*desired.Trigger{
			{Name: "trg_ddl", Body: "CREATE OR ALTER TRIGGER trg_ddl ON DATABASE FOR ALTER_TABLE AS SELECT 1"},
		},
	}
	assert.Equal(t, "", AttestTriggers(doc, triggerSnap(), nil, false))
}

func TestAttestTriggersRefusals(t *testing.T) {
	createDelta := func(kind, schema, name string) []Delta {
		return []Delta{{Object: ObjectRef{Schema: schema, Name: name, Kind: kind}, Op: OpCreate}}
	}
	body := func(verb, on string) string {
		return verb + " TRIGGER trg_new ON " + on + " AFTER INSERT AS SELECT 1"
	}

	cases := []struct {
		name     string
		doc      *desired.Document
		snap     *engine.Snapshot
		deltas   []Delta
		teardown bool
		want     string
	}{
		{
			name:   "legacy without on cannot be created",
			doc:    &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{{Schema: "dbo", Name: "trg_new", Body: body("CREATE", "dbo.events")}}},
			deltas: createDelta("trigger", "dbo", "trg_new"),
			want:   "unknown parent",
		},
		{
			name: "legacy without on is accepted while unchanged",
			doc:  &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{{Schema: "dbo", Name: "trg_ev", On: "", Body: "CREATE TRIGGER dbo.trg_ev ON dbo.events AFTER INSERT AS SELECT 1"}}},
			want: "",
		},
		{
			name:     "legacy without on refuses a teardown restore",
			doc:      &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{{Schema: "dbo", Name: "trg_ev", On: "", Body: "CREATE TRIGGER dbo.trg_ev ON dbo.events AFTER INSERT AS SELECT 1"}}},
			teardown: true,
			want:     "unknown parent",
		},
		{
			name: "header parent disagrees with declared on",
			doc:  &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{{Schema: "dbo", Name: "trg_ev", On: "dbo.events", Body: "CREATE TRIGGER dbo.trg_ev ON dbo.other AFTER INSERT AS SELECT 1"}}},
			want: "disagrees with declared on",
		},
		{
			name: "live parent disagrees with declared on",
			doc:  &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{{Schema: "dbo", Name: "trg_ev", On: "dbo.other", Body: "CREATE TRIGGER dbo.trg_ev ON dbo.other AFTER INSERT AS SELECT 1"}}},
			snap: triggerSnap(),
			want: "live parent",
		},
		{
			name:   "alter-only body cannot create",
			doc:    &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{{Schema: "dbo", Name: "trg_new", On: "dbo.events", Body: body("ALTER", "dbo.events")}}},
			deltas: createDelta("trigger", "dbo", "trg_new"),
			want:   "can only alter",
		},
		{
			name: "alter-only body is accepted while unchanged",
			doc:  &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{{Schema: "dbo", Name: "trg_ev", On: "dbo.events", Body: "ALTER TRIGGER dbo.trg_ev ON dbo.events AFTER INSERT AS SELECT 1"}}},
			want: "",
		},
		{
			name:   "alter-only body cannot replace",
			doc:    &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{{Schema: "dbo", Name: "trg_ev", On: "dbo.events", Body: "ALTER TRIGGER dbo.trg_ev ON dbo.events AFTER INSERT AS SELECT 2"}}},
			deltas: []Delta{{Object: ObjectRef{Schema: "dbo", Name: "trg_ev", Kind: "trigger"}, Op: OpDropRecreate}},
			want:   "can only alter",
		},
		{
			name: "unknown header form refuses",
			doc:  &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{{Schema: "dbo", Name: "trg_ev", On: "dbo.events", Body: "CREATE FULLTEXT TRIGGER trg_ev ON dbo.events AFTER INSERT AS SELECT 1"}}},
			want: "not a recognized",
		},
		{
			name: "ddl header on all server refuses",
			doc:  &desired.Document{DefaultSchema: "dbo", DDLTriggers: []*desired.Trigger{{Name: "trg_ddl", Body: "CREATE TRIGGER trg_ddl ON ALL SERVER FOR CREATE_TABLE AS SELECT 1"}}},
			want: "ON ALL SERVER is not database-scoped",
		},
		{
			name: "ddl header on a table refuses",
			doc:  &desired.Document{DefaultSchema: "dbo", DDLTriggers: []*desired.Trigger{{Name: "trg_ddl", Body: "CREATE TRIGGER trg_ddl ON audit.events FOR ALTER_TABLE AS SELECT 1"}}},
			want: "is not ON DATABASE",
		},
		{
			name:   "ddl alter-only body cannot create",
			doc:    &desired.Document{DefaultSchema: "dbo", DDLTriggers: []*desired.Trigger{{Name: "trg_new", Body: "ALTER TRIGGER trg_new ON DATABASE FOR ALTER_TABLE AS SELECT 1"}}},
			deltas: createDelta("ddl_trigger", "", "trg_new"),
			want:   "can only alter",
		},
		{
			name: "ddl qualified header refuses",
			doc:  &desired.Document{DefaultSchema: "dbo", DDLTriggers: []*desired.Trigger{{Name: "trg_ddl", Body: "CREATE TRIGGER dbo.trg_ddl ON DATABASE FOR ALTER_TABLE AS SELECT 1"}}},
			want: "schema-qualified trigger",
		},
		{
			name: "header names a different trigger",
			doc:  &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{{Schema: "dbo", Name: "trg_other", On: "dbo.events", Body: "CREATE TRIGGER dbo.trg_ev ON dbo.events AFTER INSERT AS SELECT 1"}}},
			want: "body header names",
		},
		{
			name: "qualifier disagrees with declared schema",
			doc:  &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{{Schema: "audit", Name: "trg_ev", On: "dbo.events", Body: "CREATE TRIGGER dbo.trg_ev ON dbo.events AFTER INSERT AS SELECT 1"}}},
			want: "declared in schema",
		},
		{
			name: "dml header scope database refuses",
			doc:  &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{{Schema: "dbo", Name: "trg_ev", On: "dbo.events", Body: "CREATE TRIGGER trg_ev ON DATABASE FOR ALTER_TABLE AS SELECT 1"}}},
			want: "is not a parent table or view",
		},
		{
			name: "three-part on refuses",
			doc:  &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{{Schema: "dbo", Name: "trg_ev", On: "a.b.c", Body: "CREATE TRIGGER dbo.trg_ev ON a.b AFTER INSERT AS SELECT 1"}}},
			want: "not a supported qualified reference",
		},
		{
			name: "nil entries and nil document attest nothing",
			doc:  nil,
			want: "",
		},
		{
			name: "nil trigger entries are skipped",
			doc:  &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{nil}, DDLTriggers: []*desired.Trigger{nil}},
			want: "",
		},
		{
			name: "ddl parse failure refuses",
			doc:  &desired.Document{DefaultSchema: "dbo", DDLTriggers: []*desired.Trigger{{Name: "trg_ddl", Body: "DROP TRIGGER trg_ddl ON DATABASE"}}},
			want: "not a recognized",
		},
		{
			name: "ddl header names a different trigger",
			doc:  &desired.Document{DefaultSchema: "dbo", DDLTriggers: []*desired.Trigger{{Name: "trg_other", Body: "CREATE TRIGGER trg_ddl ON DATABASE FOR ALTER_TABLE AS SELECT 1"}}},
			want: "body header names",
		},
		{
			name:     "ddl alter-only cannot survive teardown",
			doc:      &desired.Document{DefaultSchema: "dbo", DDLTriggers: []*desired.Trigger{{Name: "trg_ddl", Body: "ALTER TRIGGER trg_ddl ON DATABASE FOR ALTER_TABLE AS SELECT 1"}}},
			teardown: true,
			want:     "can only alter",
		},
		{
			name: "one-part on accepts one-part header via default schema",
			doc:  &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{{Schema: "dbo", Name: "trg_ev", On: "events", Body: "CREATE TRIGGER dbo.trg_ev ON events AFTER INSERT AS SELECT 1"}}},
			want: "",
		},
		{
			name: "one-part on refuses explicit other-schema header",
			doc:  &desired.Document{DefaultSchema: "dbo", Triggers: []*desired.Trigger{{Schema: "dbo", Name: "trg_ev", On: "events", Body: "CREATE TRIGGER dbo.trg_ev ON audit.events AFTER INSERT AS SELECT 1"}}},
			want: "disagrees with declared on",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reason := AttestTriggers(c.doc, c.snap, c.deltas, c.teardown)
			if c.want == "" {
				assert.Equal(t, "", reason)
				return
			}
			require.Contains(t, reason, c.want)
		})
	}
}

func TestAttestTriggersNamesTheTrigger(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Triggers: []*desired.Trigger{
			{Schema: "dbo", Name: "trg_ev", On: "dbo.events", Body: "CREATE TRIGGER dbo.trg_ev ON dbo.other AFTER INSERT AS SELECT 1"},
		},
	}
	reason := AttestTriggers(doc, triggerSnap(), nil, false)
	require.True(t, strings.Contains(reason, "trg_ev"), "refusal must name the trigger: %s", reason)
}
