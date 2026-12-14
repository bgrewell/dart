package steptypes

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/console"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/internal/formatters"
	"github.com/bgrewell/dart/pkg/nodetypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// redactingNode is a mock node whose console has had a value typed with
// sensitive set.
type redactingNode struct {
	*nodetypes.MockNode
	redactor console.Redactor
}

func (n *redactingNode) ConsoleRedactor() *console.Redactor { return &n.redactor }

// A failed command's error carries its output: stderr, else stdout,
// shortened to its end, with sensitive values redacted.
func TestExecuteStepFailureOutput(t *testing.T) {
	var many []string
	for i := 1; i <= 25; i++ {
		many = append(many, fmt.Sprintf("line %d", i))
	}
	tests := []struct {
		name    string
		stdout  string
		stderr  string
		secret  string
		wantErr string
	}{
		{"empty output", "", "", "", "command failed with exit code 1 (no output)"},
		{"stderr only", "", "error message\n", "", "command failed with exit code 1: error message"},
		{"stdout only", "out-only\n", "", "", "command failed with exit code 1: out-only"},
		{"stderr preferred", "out", "err", "", "command failed with exit code 1: err"},
		{"long output truncated", "", strings.Join(many, "\n"), "",
			"command failed with exit code 1:\n" + execution.TruncatedNote + "\n" + strings.Join(many[5:], "\n")},
		{"sensitive value redacted", "login failed for hunter2", "", "hunter2",
			"command failed with exit code 1: login failed for [REDACTED]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := &redactingNode{MockNode: nodetypes.NewMockNode()}
			if tt.secret != "" {
				node.redactor.Add(tt.secret)
			}
			node.SetResponse("cmd", 1, tt.stdout, tt.stderr)
			step := &ExecuteStep{BaseStep: BaseStep{title: "t"}, node: node, commands: []string{"cmd"}}
			err := step.Run(formatters.NewMockTaskCompleter())
			require.Error(t, err)
			assert.Equal(t, tt.wantErr, err.Error())
		})
	}
}

// The file steps' commands report their output the same way.
func TestExecCheckedFailureOutput(t *testing.T) {
	node := nodetypes.NewMockNode()
	node.SetResponse("cat '/x'", 1, "", "cat: /x: No such file or directory\n")
	_, err := execChecked(node, "cat '/x'")
	assert.EqualError(t, err, "command failed with exit code 1: cat: /x: No such file or directory")
}
