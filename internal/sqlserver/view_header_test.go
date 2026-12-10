package sqlserver

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestStripViewHeader(t *testing.T) {
	cases := []struct{ def, want string }{
		{"CREATE VIEW dbo.v AS SELECT 1", " SELECT 1"},
		{"CREATE OR ALTER VIEW dbo.v WITH SCHEMABINDING AS\nSELECT 1", "\nSELECT 1"},
		{"ALTER VIEW [dbo].[v] (a) AS SELECT 1", " SELECT 1"},
		{"CREATE VIEW dbo.v WITH SCHEMABINDING, VIEW_METADATA AS SELECT 1", " SELECT 1"},
		{"CREATE VIEW dbo.v AS SELECT id AS x FROM t", " SELECT id AS x FROM t"},
		{"CREATE VIEW dbo.v AS (SELECT 1 UNION SELECT 2)", " (SELECT 1 UNION SELECT 2)"},
		{"SELECT 1", "SELECT 1"},
		{"CREATE PROCEDURE p AS SELECT 1", "CREATE PROCEDURE p AS SELECT 1"},
		{"", ""},
		{"CREATE VIEW dbo.v", "CREATE VIEW dbo.v"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, stripViewHeader(c.def), "definition %q", c.def)
	}
}

func TestStripViewHeaderCommentsAndQuotedNames(t *testing.T) {
	cases := []struct{ def, want string }{
		{"/* lead */ CREATE VIEW dbo.v AS SELECT 1", " SELECT 1"},
		{"CREATE VIEW dbo.v -- mid\nAS SELECT 1", " SELECT 1"},
		{"CREATE VIEW dbo.v /* ) */ AS SELECT 1", " SELECT 1"},
		{"CREATE VIEW [dbo].[my view] AS SELECT 1", " SELECT 1"},
		{"CREATE VIEW dbo.v (a, -- x\nb) AS SELECT 1", " SELECT 1"},
		{"CREATE VIEW \"dbo\".\"v\" AS SELECT 1", " SELECT 1"},
		{"CREATE VIEW dbo.v (a /* ) */, b) AS SELECT 1", " SELECT 1"},
		{"CREATE VIEW dbo.v /* a /* b */ c */ AS SELECT 1", " SELECT 1"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, stripViewHeader(c.def), "definition %q", c.def)
	}
}
