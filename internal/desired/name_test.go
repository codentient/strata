package desired

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Duplicate detection must be case-insensitive — matching SQL Server's
// default name collation — so the same file name declared twice in any case
// collides. The drift contract (byte-exact) is pinned by the spec for the
// status/diff tasks; it has no call site in this change.
func TestSameNameIsCaseInsensitive(t *testing.T) {
	assert.True(t, SameName("Foo", "foo"))
	assert.True(t, SameName("users", "users"))
	assert.False(t, SameName("users", "orgs"))
	assert.True(t, containsFold([]string{"foo"}, "Foo"))
}

func TestDuplicateDetectionRejectsCaseVariantDeclarations(t *testing.T) {
	file := validFile() + `
table "Foo" {
  column "id" {
    type = "int"
  }
}
table "foo" {
  column "id" {
    type = "int"
  }
}
`
	doc, err := Parse("strata.hcl", []byte(file))
	require.NoError(t, err)
	diags := Validate(doc)
	require.NotEmpty(t, diags)
	found := false
	for _, d := range diags {
		if strings.Contains(d.Rule, "duplicate name") {
			found = true
			assert.Contains(t, d.Subject, "foo")
		}
	}
	assert.True(t, found, "expected a duplicate-name diagnostic")
}
