// Command strata is a local CLI that declares target database state and applies
// only the deltas the developer (or pipeline gate) has approved.
package main

import (
	"os"

	"strata/internal/cli"

	_ "strata/internal/sqlserver"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
