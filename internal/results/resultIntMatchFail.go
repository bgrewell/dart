package results

import "fmt"

// ResultIntMatchFail is a failed comparison of two integers.
type ResultIntMatchFail struct {
	Expected int
	Actual   int
}

// String renders the failure for reports.
func (r *ResultIntMatchFail) String() string {
	return fmt.Sprintf("expected %d, got %d", r.Expected, r.Actual)
}
