// Package exitcode holds the exit codes of DART's subcommands (dart
// validate, dart run, dart test). The legacy flag-only invocation keeps its
// own codes: 0 passed, 1 failed, 2 usage error.
package exitcode

// The subcommand exit codes.
const (
	// Passed: the run passed, or the definitions are valid. Warnings do
	// not change it.
	Passed = 0
	// Failed: the run ended with a failed assertion or step.
	Failed = 1
	// Usage: the command line or a definition is invalid; nothing ran.
	Usage = 2
	// Unclassified: a decision point matched no outcome before its
	// timeout.
	Unclassified = 3
	// Incomplete: the run could not finish, such as a manual step in a
	// non-interactive run.
	Incomplete = 4
	// Infrastructure: an action, provider or environment failed, as
	// opposed to the system under test.
	Infrastructure = 5
)
