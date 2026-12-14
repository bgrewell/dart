package results

import (
	"fmt"
	"strings"
)

// ResultExitCodeFail is a failed exit code check: the accepted codes, the
// code the command exited with, and an excerpt of what it printed (stderr,
// else stdout), so the failure says why without rerunning the command.
type ResultExitCodeFail struct {
	// Expected describes the accepted codes, such as "0" or "one of [0 2]".
	Expected string
	Actual   int
	// Output is the excerpt; empty when the command printed nothing.
	Output string
}

// String renders the failure on one line per part, for reports.
func (r *ResultExitCodeFail) String() string {
	text := fmt.Sprintf("expected exit code %s, got %d", r.Expected, r.Actual)
	switch {
	case r.Output == "":
		return text + " (no output)"
	case strings.Contains(r.Output, "\n"):
		return text + "; output:\n" + r.Output
	default:
		return text + "; output: " + r.Output
	}
}

// Redact applies redact to the output, so values that must not be shown
// are removed before the failure is reported.
func (r *ResultExitCodeFail) Redact(redact func(string) string) {
	r.Output = redact(r.Output)
}

// Redactable is implemented by details that hold text from the node, which
// may show values that must not be reported.
type Redactable interface {
	Redact(redact func(string) string)
}
