package results

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDetailStrings(t *testing.T) {
	tests := []struct {
		name    string
		details fmt.Stringer
		want    string
	}{
		{"int", &ResultIntMatchFail{Expected: 0, Actual: 2}, "expected 0, got 2"},
		{"string", &ResultStringMatchFail{Expected: "a", Actual: "b"}, "expected a, got b"},
		{"exit code, no output", &ResultExitCodeFail{Expected: "0", Actual: 1}, "expected exit code 0, got 1 (no output)"},
		{"exit code, one line", &ResultExitCodeFail{Expected: "0", Actual: 1, Output: "x"}, "expected exit code 0, got 1; output: x"},
		{"exit code, lines", &ResultExitCodeFail{Expected: "0", Actual: 1, Output: "x\ny"}, "expected exit code 0, got 1; output:\nx\ny"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.details.String())
		})
	}
}

func TestRedactable(t *testing.T) {
	hide := func(s string) string { return strings.ReplaceAll(s, "hunter2", "[REDACTED]") }
	exit := &ResultExitCodeFail{Output: "pw hunter2"}
	match := &ResultStringMatchFail{Expected: "hunter2?", Actual: "pw hunter2"}
	for _, r := range []Redactable{exit, match} {
		r.Redact(hide)
	}
	assert.Equal(t, "pw [REDACTED]", exit.Output)
	assert.Equal(t, "pw [REDACTED]", match.Actual)
	assert.Equal(t, "hunter2?", match.Expected, "the suite's own text is left alone")
}
