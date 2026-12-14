package testtypes

import (
	"testing"

	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/console"
	"github.com/bgrewell/dart/internal/formatters"
	"github.com/bgrewell/dart/internal/results"
	"github.com/bgrewell/dart/pkg/ifaces"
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

// Failure details that quote the node's output are redacted before the
// test reports them.
func TestFailureDetailsRedacted(t *testing.T) {
	tests := []struct {
		name     string
		evaluate map[string]interface{}
		check    string
		get      func(interface{}) string
	}{
		{"exit code output", map[string]interface{}{"exit_code": 0}, "exit_code",
			func(d interface{}) string { return d.(*results.ResultExitCodeFail).Output }},
		{"match actual", map[string]interface{}{"match": "ok"}, "match",
			func(d interface{}) string { return d.(*results.ResultStringMatchFail).Actual }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := &redactingNode{MockNode: nodetypes.NewMockNode()}
			node.redactor.Add("hunter2")
			node.SetResponse("login", 1, "password hunter2 rejected", "")
			created, err := CreateTests([]*config.TestConfig{{Name: "t", Node: config.NodeReference{"n"}, Type: TypeExecute,
				Options: map[string]interface{}{"command": "login", "evaluate": tt.evaluate}}},
				map[string]ifaces.Node{"n": node})
			require.NoError(t, err)
			res, err := created[0].Run(formatters.NewMockTestCompleter())
			require.NoError(t, err)
			require.False(t, res[tt.check].Passed)
			assert.Equal(t, "password [REDACTED] rejected", tt.get(res[tt.check].Details))
		})
	}
}
