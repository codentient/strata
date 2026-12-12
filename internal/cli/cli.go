// Package cli implements the strata command line surface.
package cli

import (
	"fmt"
	"io"
)

// usage is the top-level help text: the workflow, in one glance.
const usage = `strata — declarative schema alignment (SQL Server v0.1)

Usage:
  strata init        Create a strata.hcl target-state file (refuses to overwrite)
  strata validate    Check the desired-state file offline, no database
  strata plan        Compute the delta and write the approval-ready artifact
  strata apply       Execute the approved artifact, hash-checked
  strata status      Report drift and the last recorded apply

Run 'strata <command> --help' for command details.
`

// Run dispatches a single command and returns the process exit code (0 = success).
//
// The dispatch is deliberately dumb: the concrete commands land in later tasks.
// Anything unrecognized is answered with the usage text and a non-zero exit.
func Run(args []string, out, err io.Writer) int {
	if len(args) == 0 {
		return usageError(out, err, "missing command")
	}
	if isHelp(args) {
		_, _ = fmt.Fprint(out, usage)
		return 0
	}
	cmd := args[0]
	switch cmd {
	case "init":
		return initCmd(".", out, err)
	case "validate":
		return validateCmd(".", out, err)
	case "plan":
		return planCmd(".", args[1:], out, err)
	case "apply":
		return applyCmd(".", args[1:], out, err)
	case "status":
		return statusCmd(".", args[1:], out, err)
	default:
		return usageError(out, err, "unknown command: "+cmd)
	}
}

func isHelp(args []string) bool {
	for _, a := range args {
		if a == "--help" || a == "-h" || a == "help" {
			return true
		}
	}
	return false
}

func usageError(out, err io.Writer, reason string) int {
	_, _ = fmt.Fprintln(err, "strata: "+reason)
	_, _ = fmt.Fprint(out, usage)
	return 2
}
