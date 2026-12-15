package main

import "io"

// subcommand is a dart subcommand: it takes the arguments after its name
// and returns the process exit code.
type subcommand func(args []string, stdout, stderr io.Writer) int

// lookupSubcommand returns the subcommand called name. The legacy
// flag-only invocation is used when there is none.
func lookupSubcommand(name string) (subcommand, bool) {
	switch name {
	case "validate":
		return runValidate, true
	case "run":
		return runRun, true
	case "test":
		return runTest, true
	case "browser":
		return runBrowser, true
	}
	return nil, false
}
