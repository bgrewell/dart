package eval

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/internal/results"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A failed exit code check carries an excerpt of what the command printed.
func TestExitCodeFailureDetails(t *testing.T) {
	var many []string
	for i := 1; i <= 30; i++ {
		many = append(many, fmt.Sprintf("line %d", i))
	}
	tests := []struct {
		name     string
		key      string
		value    interface{}
		result   *execution.ExecutionResult
		want     results.ResultExitCodeFail
		wantText string
	}{
		{"empty output", "exit_code", 0.0, execResult(1, "", ""),
			results.ResultExitCodeFail{Expected: "0", Actual: 1}, "expected exit code 0, got 1 (no output)"},
		{"stderr only", "exit_code", 0.0, execResult(1, "", "boom\n"),
			results.ResultExitCodeFail{Expected: "0", Actual: 1, Output: "boom"}, "expected exit code 0, got 1; output: boom"},
		{"stdout only", "exit_code", 0.0, execResult(1, "only out\n", ""),
			results.ResultExitCodeFail{Expected: "0", Actual: 1, Output: "only out"}, "expected exit code 0, got 1; output: only out"},
		{"long output truncated", "exit_code", 0.0, execResult(1, "", strings.Join(many, "\n")),
			results.ResultExitCodeFail{Expected: "0", Actual: 1, Output: execution.TruncatedNote + "\n" + strings.Join(many[10:], "\n")},
			"expected exit code 0, got 1; output:\n" + execution.TruncatedNote + "\n" + strings.Join(many[10:], "\n")},
		{"list", "exit_code", []interface{}{0.0, 2.0}, execResult(1, "", "x"),
			results.ResultExitCodeFail{Expected: "one of [0 2]", Actual: 1, Output: "x"}, "expected exit code one of [0 2], got 1; output: x"},
		{"negated", "exit_code_not", 0.0, execResult(0, "fine", ""),
			results.ResultExitCodeFail{Expected: "none of [0]", Actual: 0, Output: "fine"}, "expected exit code none of [0], got 0; output: fine"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := mustNew(t, tt.key, tt.value).Verify(tt.result)
			require.False(t, r.Passed)
			details, ok := r.Details.(*results.ResultExitCodeFail)
			require.True(t, ok, "%T", r.Details)
			assert.Equal(t, tt.want, *details)
			assert.Equal(t, tt.wantText, fmt.Sprint(details), "as reports render it")
		})
	}

	passed := mustNew(t, "exit_code", 0.0).Verify(execResult(0, "out", ""))
	assert.Equal(t, 0, passed.Details, "a pass keeps the plain code")
}
