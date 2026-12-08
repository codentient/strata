package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"strata/internal/desired"
)

// validateCmd checks the desired-state file at dir/strata.hcl against every
// named rule. It is offline: it parses from scratch every run, never caches,
// and never opens a database or lock. It reports every violation it finds
// and exits non-zero; a clean file reports valid and exits 0.
func validateCmd(dir string, out, err io.Writer) int {
	path := filepath.Join(dir, "strata.hcl")
	content, readErr := os.ReadFile(path)
	if readErr != nil {
		reportError(err, "validate", "cannot read %s: %v", path, readErr)
		return exitCodeFailure
	}

	doc, parseErr := desired.Parse(string(content))
	if parseErr != nil {
		reportError(err, "validate", "%s", parseErr)
		return exitCodeFailure
	}

	diags := desired.Validate(doc)
	if len(diags) > 0 {
		_, _ = fmt.Fprintf(err, "strata validate: %s: %d diagnostic(s)\n", path, len(diags))
		for _, d := range diags {
			_, _ = fmt.Fprintf(err, "  - %s\n", d)
		}
		return exitCodeFailure
	}

	_, _ = fmt.Fprintf(out, "%s is valid\n", path)
	return 0
}
