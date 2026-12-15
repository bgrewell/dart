package assertions

import (
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/eval"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func lookup(t *testing.T, name string) *engine.Assertion {
	reg := engine.NewRegistry()
	require.NoError(t, Register(reg))
	a, ok := reg.LookupAssertion(name)
	require.True(t, ok, name)
	return a
}

func TestEveryEvaluatorIsWrapped(t *testing.T) {
	reg := engine.NewRegistry()
	require.NoError(t, Register(reg))
	for _, name := range eval.Names() {
		a, ok := reg.LookupAssertion("cli." + name)
		assert.True(t, ok, name)
		assert.Equal(t, "cli", a.Requires)
	}
}

func cliObs(code int, stdout, stderr string) *engine.Observation {
	return &engine.Observation{Kind: "cli", CLI: &engine.CLIRecord{ExitCode: code, Stdout: stdout, Stderr: stderr}}
}

func doc(v any) *engine.Observation {
	return &engine.Observation{Kind: "http", HTTP: &engine.HTTPRecord{Status: 200}, Document: v, HasDocument: true}
}

func TestAssertions(t *testing.T) {
	items := doc(map[string]any{"items": []any{map[string]any{"n": "a", "v": 1.0}, map[string]any{"n": "b", "v": 2.0}}, "count": 2.0})
	tests := []struct {
		name     string
		typ      string
		obs      *engine.Observation
		params   engine.Params
		passed   bool
		err      string
		expected string
		actual   string
	}{
		{name: "exit code", typ: "cli.exit_code", obs: cliObs(0, "", ""), params: engine.Params{"value": 0}, passed: true},
		{name: "exit code fails", typ: "cli.exit_code", obs: cliObs(2, "", "oops"), params: engine.Params{"value": 0}, expected: "exit code 0", actual: "exit code 2"},
		{name: "contains", typ: "cli.contains", obs: cliObs(0, "hello world", ""), params: engine.Params{"value": "world"}, passed: true},
		{name: "contains fails", typ: "cli.contains", obs: cliObs(0, "hello", ""), params: engine.Params{"value": "world"}, expected: `output containing "world"`, actual: "hello"},
		{name: "line count", typ: "cli.line_count", obs: cliObs(0, "a\nb\n", ""), params: engine.Params{"value": 2}, passed: true},
		{name: "stderr regex", typ: "cli.stderr_regex", obs: cliObs(1, "", "error 42"), params: engine.Params{"value": `error \d+`}, passed: true},
		{name: "a cli check on an http result", typ: "cli.contains", obs: doc(nil), params: engine.Params{"value": "x"}, err: "cli.contains reads the result of cli.exec"},
		{name: "a bad evaluator value", typ: "cli.line_count", obs: cliObs(0, "", ""), params: engine.Params{"value": "two"}, err: "expected an integer"},
		{name: "status", typ: "http.status", obs: doc(nil), params: engine.Params{"value": 200}, passed: true, expected: "status 200", actual: "status 200"},
		{name: "status list", typ: "http.status", obs: doc(nil), params: engine.Params{"value": []any{201, 200}}, passed: true, expected: "status one of [201 200]"},
		{name: "status fails", typ: "http.status", obs: doc(nil), params: engine.Params{"value": 404}, expected: "status 404", actual: "status 200"},
		{name: "status on a cli result", typ: "http.status", obs: cliObs(0, "", ""), params: engine.Params{"value": 200}, err: "http.status reads the result of http.request"},
		{name: "json.contains any match", typ: "json.contains", obs: items, params: engine.Params{"path": "$.items[*].n", "value": "b"}, passed: true},
		{name: "json.contains numbers loosely", typ: "json.contains", obs: items, params: engine.Params{"path": "$.items[*].v", "value": 2}, passed: true},
		{name: "json.contains fails", typ: "json.contains", obs: items, params: engine.Params{"path": "$.items[*].n", "value": "c"},
			expected: `a match of $.items[*].n equal to "c"`, actual: `2 matches: ["a","b"]`},
		{name: "json.contains with no matches", typ: "json.contains", obs: items, params: engine.Params{"path": "$.nope", "value": "c"}, actual: "no matches"},
		{name: "json.contains with no document", typ: "json.contains", obs: cliObs(0, "text", ""), params: engine.Params{"path": "$.a", "value": 1}, actual: "stdout is not JSON"},
		{name: "json.not_contains with a body that is not JSON fails", typ: "json.not_contains", obs: &engine.Observation{HTTP: &engine.HTTPRecord{Body: "<html>"}}, params: engine.Params{"path": "$.a", "value": 1}, actual: "response is not JSON"},
		{name: "output.equals with a body that is not JSON fails", typ: "output.equals", obs: &engine.Observation{HTTP: &engine.HTTPRecord{Body: "<html>"}}, params: engine.Params{"path": "$.a", "value": 1}, actual: "response is not JSON"},
		{name: "json.not_contains", typ: "json.not_contains", obs: items, params: engine.Params{"path": "$.items[*].n", "value": "c"}, passed: true},
		{name: "json.not_contains fails", typ: "json.not_contains", obs: items, params: engine.Params{"path": "$.items[*].n", "value": "a"}, expected: `no match of $.items[*].n equal to "a"`},
		{name: "output.equals", typ: "output.equals", obs: items, params: engine.Params{"path": "$.count", "value": 2}, passed: true, actual: "1 match: 2"},
		{name: "output.equals needs one match", typ: "output.equals", obs: items, params: engine.Params{"path": "$.items[*].n", "value": "a"}, actual: `2 matches: ["a","b"]`},
		{name: "output.equals fails", typ: "output.equals", obs: items, params: engine.Params{"path": "$.count", "value": 3}, expected: "$.count equal to 3"},
		{name: "a bad path", typ: "output.equals", obs: items, params: engine.Params{"path": "$[", "value": 3}, err: "jsonpath"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := lookup(t, tt.typ).Eval(tt.obs, tt.params)
			if tt.err != "" {
				require.Error(t, v.Err)
				assert.Contains(t, v.Err.Error(), tt.err)
				return
			}
			require.NoError(t, v.Err)
			assert.Equal(t, tt.passed, v.Passed)
			if tt.expected != "" {
				assert.Equal(t, tt.expected, v.Expected)
			}
			if tt.actual != "" {
				assert.Equal(t, tt.actual, v.Actual)
			}
		})
	}
}

func TestCLICheckValidatesLiteralValues(t *testing.T) {
	reg := engine.NewRegistry()
	require.NoError(t, Register(reg))
	check, ok := reg.Assertion("cli.line_count")
	require.True(t, ok)
	assert.Empty(t, check(map[string]any{"value": 3}))
	assert.Empty(t, check(map[string]any{"value": "{{input.n}}"}))
	assert.NotEmpty(t, check(map[string]any{"value": "three"}))
	assert.NotEmpty(t, check(map[string]any{}))
}
