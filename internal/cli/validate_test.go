package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const validStrataHcl = `default_schema = "dbo"

schema "dbo" {}
table "users" {
  column "id" {
    type = "int"
  }
}
`

func validateIn(t *testing.T, dir string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := validateCmd(dir, &out, &errOut)
	return code, out.String(), errOut.String()
}

func writeFile(t *testing.T, dir, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "strata.hcl"), []byte(content), 0o644))
}

func TestValidateAcceptsWellFormedFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, validStrataHcl)

	code, out, errOut := validateIn(t, dir)
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "strata.hcl is valid")
	assert.Empty(t, errOut)
}

func TestValidateNamesMissingFile(t *testing.T) {
	dir := t.TempDir()

	code, out, errOut := validateIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "strata validate: cannot read")
	assert.Empty(t, out)
}

func TestValidateNamesUnreadableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not block root")
	}
	dir := t.TempDir()
	writeFile(t, dir, validStrataHcl)
	require.NoError(t, os.Chmod(filepath.Join(dir, "strata.hcl"), 0o000))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "strata.hcl"), 0o644) })

	code, _, errOut := validateIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "strata validate: cannot read")
}

func TestValidateReportsSyntaxErrorWithLocation(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "dbo"
table "users" {
  column "id" {
    type = "int"
  }
  column "name" {
    type = "int"
  }
}
table "no_closing_brace" {
  column "id" {
    type = "int"
`)
	code, _, errOut := validateIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "strata validate:")
	assert.Contains(t, errOut, "line")
}

func TestValidateReportsDiagnosticsAndDoesNotValidate(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "bogus"

table "users" {
  column "id" {
    type = "banana"
  }
}
`)
	code, out, errOut := validateIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "default_schema")
	assert.Contains(t, errOut, "unknown type name")
}

func TestValidateParsesFromScratch(t *testing.T) {
	// A second validate after an edit reports the updated file, not a cache.
	dir := t.TempDir()
	writeFile(t, dir, validStrataHcl)
	code, _, _ := validateIn(t, dir)
	assert.Equal(t, 0, code)

	writeFile(t, dir, `default_schema = "zzz"
`)
	code, _, errOut := validateIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "default_schema")
}

func TestRunDispatchesValidate(t *testing.T) {
	// Dispatches to validateCmd end-to-end: a valid file in the CWD.
	tmp := t.TempDir()
	old, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tmp))
	t.Cleanup(func() { _ = os.Chdir(old) })
	writeFile(t, tmp, validStrataHcl)

	var out, errOut bytes.Buffer
	code := Run([]string{"validate"}, &out, &errOut)
	assert.Equal(t, 0, code)
	assert.Contains(t, out.String(), "strata.hcl is valid")
	assert.Empty(t, errOut.String())
}

func TestValidatePrintsAllDiagnostics(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "bogus"

table "users" {
  column "id" {
    type = "banana"
  }
  column "id" {
    type = "int"
  }
}

table "users" {
  column "id" {
    type = "int"
  }
}
`)
	code, _, errOut := validateIn(t, dir)
	assert.Equal(t, 2, code)
	// default_schema, column type, column duplicate, table duplicate — all reported
	assert.Contains(t, errOut, "default_schema")
	assert.Contains(t, errOut, "unknown type name")
	assert.Contains(t, errOut, "duplicate name")
	// The report states the diagnostic count.
	assert.Regexp(t, `\d+ diagnostic`, errOut)
}

// Validate must report the file validity through the shared usageError
// path only on dispatch mistakes; here the command is wired normally.
func TestValidateHelpExitsZero(t *testing.T) {
	var out, errOut bytes.Buffer
	code := Run([]string{"validate", "--help"}, &out, &errOut)
	assert.Equal(t, 0, code)
	assert.Contains(t, out.String(), "Usage")
	assert.NotContains(t, out.String(), "command not implemented")
}

// The CLI contract: exit code 2 with a named diagnostic, not a panic.
func TestValidateFailureViaDispatchDoesNotPrintUsage(t *testing.T) {
	// The dispatch path must report a validation failure as a plain error,
	// never as the dispatcher's generic usage text.
	tmp := t.TempDir()
	old, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tmp))
	t.Cleanup(func() { _ = os.Chdir(old) })
	writeFile(t, tmp, `default_schema = "zzz"`+"\n")

	var out, errOut bytes.Buffer
	code := Run([]string{"validate"}, &out, &errOut)
	assert.Equal(t, 2, code)
	assert.NotContains(t, out.String(), "Usage")
	assert.Contains(t, errOut.String(), "default_schema")
}

func TestValidateReportsEachFailureKind(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
table "t" {
  column "c" {
    type = "banana"
  }
}
history_table "h" {
  body = <<BODY_END

SELECT 1
BODY_END
}
`)
	code, _, errOut := validateIn(t, dir)
	assert.Equal(t, 2, code)
	for _, rule := range []string{"unknown type name", "engine-derived object"} {
		assert.Contains(t, errOut, rule)
	}
}

// A file that parses but reports nothing bad validates silently.
func TestValidateEmptyDiagnosticAfterFix(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, validStrataHcl)
	code, out, errOut := validateIn(t, dir)
	assert.Equal(t, 0, code)
	assert.True(t, strings.Contains(out, "valid") || strings.Contains(out, "strata.hcl"))
	assert.Empty(t, errOut)
}
