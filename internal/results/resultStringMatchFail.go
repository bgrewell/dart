package results

import "fmt"

// ResultStringMatchFail is a failed comparison of two strings.
type ResultStringMatchFail struct {
	Expected string
	Actual   string
}

// String renders the failure for reports.
func (r *ResultStringMatchFail) String() string {
	return fmt.Sprintf("expected %s, got %s", r.Expected, r.Actual)
}

// Redact applies redact to the actual value, which usually comes from the
// node's output.
func (r *ResultStringMatchFail) Redact(redact func(string) string) {
	r.Actual = redact(r.Actual)
}
