package desired

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReferenceDecoderSplits is the branch-case matrix for the accepting
// side of decodeReference: bare, qualified, bracketed, mixed, escaped,
// dotted, whitespace-padded, and default-fallback forms.
func TestReferenceDecoderSplits(t *testing.T) {
	cases := []struct {
		name          string
		ref           string
		defaultSchema string
		wantSchema    string
		wantName      string
		wantQualified bool
	}{
		{"bare name takes the default schema", "events", "dbo", "dbo", "events", false},
		{"bare name with an empty default", "events", "", "", "events", false},
		{"qualified name", "audit.events", "dbo", "audit", "events", true},
		{"bracketed parts", "[audit].[events]", "dbo", "audit", "events", true},
		{"bracketed schema, bare name", "[audit].events", "dbo", "audit", "events", true},
		{"bare schema, bracketed name", "audit.[events]", "dbo", "audit", "events", true},
		{"single bracketed part takes the default", "[events]", "audit", "audit", "events", false},
		{"escaped closing bracket", "[a]]b].[c]", "dbo", "a]b", "c", true},
		{"escaped bracket in both parts", "[audit]]1].[e]]x]", "dbo", "audit]1", "e]x", true},
		{"dotted schema and dotted name", "[audit.events].[logs]", "dbo", "audit.events", "logs", true},
		{"dotted name in a plain schema", "[audit].[events.logs]", "dbo", "audit", "events.logs", true},
		{"bare parts are trimmed", " dbo . events ", "dbo", "dbo", "events", true},
		{"tab-padded bare parts", "\tdbo\t.\tevents\t", "dbo", "dbo", "events", true},
		{"whitespace around a bracketed separator", "[dbo] . [events]", "dbo", "dbo", "events", true},
		{"bracketed spaces are significant bytes", "[dbo].[ events ]", "dbo", "dbo", " events ", true},
		{"case is preserved", "[Audit].[Events]", "dbo", "Audit", "Events", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			schema, name, qualified, problem := decodeReference(tc.ref, tc.defaultSchema)
			require.Nil(t, problem, "decodeReference(%q) must accept", tc.ref)
			assert.Equal(t, tc.wantSchema, schema)
			assert.Equal(t, tc.wantName, name)
			assert.Equal(t, tc.wantQualified, qualified)
		})
	}
}

// TestReferenceDecoderProblems is the branch-case matrix for the rejecting
// side: every defect class names exactly one problem, the first in scan
// order.
func TestReferenceDecoderProblems(t *testing.T) {
	cases := []struct {
		name  string
		ref   string
		want  referenceProblem
		parts []string // schema part returned alongside an EmptyPart==2 problem
	}{
		{name: "empty reference", ref: "", want: referenceProblem{EmptyPart: 1}},
		{name: "whitespace-only reference", ref: "   ", want: referenceProblem{EmptyPart: 1}},
		{name: "empty schema part", ref: ".events", want: referenceProblem{EmptyPart: 1}},
		{name: "empty name part", ref: "dbo.", want: referenceProblem{EmptyPart: 2}, parts: []string{"dbo"}},
		{name: "empty middle part", ref: "dbo..events", want: referenceProblem{EmptyPart: 2}, parts: []string{"dbo"}},
		{name: "empty bracketed part", ref: "[]", want: referenceProblem{EmptyPart: 1}},
		{name: "blank bracketed part", ref: "[  ]", want: referenceProblem{EmptyPart: 1}},
		{name: "empty bracketed name part", ref: "dbo.[]", want: referenceProblem{EmptyPart: 2}, parts: []string{"dbo"}},
		{name: "more than two parts", ref: "mydb.dbo.events", want: referenceProblem{TooManyParts: true}},
		{name: "more than two parts, all bare", ref: "a.b.c", want: referenceProblem{TooManyParts: true}},
		{name: "dotted form of a three-part reference", ref: "audit.events.logs", want: referenceProblem{TooManyParts: true}},
		{name: "unterminated bracket", ref: "[dbo.events", want: referenceProblem{Malformed: true}},
		{name: "trailing escaped bracket never closes", ref: "[a]]", want: referenceProblem{Malformed: true}},
		{name: "stray opening bracket in a bare part", ref: "dbo[events", want: referenceProblem{Malformed: true}},
		{name: "stray closing bracket in a bare part", ref: "dbo]events", want: referenceProblem{Malformed: true}},
		{name: "junk after a closing bracket", ref: "[dbo]x.events", want: referenceProblem{Malformed: true}},
		{name: "empty schema before a defect stays empty", ref: ".[dbo", want: referenceProblem{EmptyPart: 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			schema, name, qualified, problem := decodeReference(tc.ref, "dbo")
			require.NotNil(t, problem, "decodeReference(%q) must reject", tc.ref)
			assert.Equal(t, tc.want, *problem)
			if tc.parts != nil {
				// The empty-name contract: the decoded schema part comes
				// back so a caller can keep checking it.
				assert.Equal(t, tc.parts[0], schema)
				assert.True(t, qualified)
			} else {
				assert.Empty(t, schema)
				assert.False(t, qualified)
			}
			assert.Empty(t, name)
		})
	}
}

// TestReferenceDecoderPartialSchema pins the empty-name contract: the
// decoded schema part is returned so a caller can keep checking it (the
// type validator reports "int." against an undeclared schema "int" as an
// unresolved reference, exactly as before qualified lookups).
func TestReferenceDecoderPartialSchema(t *testing.T) {
	schema, name, qualified, problem := decodeReference("int.", "dbo")
	require.NotNil(t, problem)
	assert.Equal(t, 2, problem.EmptyPart)
	assert.Equal(t, "int", schema)
	assert.Empty(t, name)
	assert.True(t, qualified)
}
