package procedure

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseEnvironment(t *testing.T) {
	set, issues := Check([]string{filepath.Join("testdata", "valid", "environment.yaml")})
	require.Empty(t, issues)
	require.Len(t, set.Documents, 1)
	d := set.Documents[0]
	assert.Equal(t, KindEnvironment, d.Kind)
	assert.Equal(t, "env.corners", d.ID())
	e := set.Environment("env.corners")
	require.NotNil(t, e)
	assert.Same(t, d.Environment, e)
	assert.Equal(t, "Corners", e.Title)
	assert.Equal(t, Position{Line: 5, Column: 5}, e.IDPos)
	var values [][2]string
	for _, v := range e.Values {
		values = append(values, [2]string{v.Name, v.Value})
	}
	assert.Equal(t, [][2]string{{"plain", "text"}, {"port", "8080"}, {"tls", "true"}, {"home", "{{os.HOME}}"}, {"token", "Bearer {{secret.api_token}}"}}, values)
	assert.Contains(t, e.Blocks, "nodes")
	assert.NotContains(t, e.Blocks, "lxd")
	assert.Equal(t, 1, set.Environments())
	procs, suites := set.Count()
	assert.Zero(t, procs+suites)
	assert.Nil(t, set.Procedure("env.corners"), "an environment is not a procedure")
}

func TestEnvironmentProblems(t *testing.T) {
	head := "version: 1\nkind: environment\nid: e\n"
	tests := []struct {
		name, body, want string
	}{
		{name: "values not a mapping", body: head + "values: [a]\n", want: "4:9: error: values must be a mapping of names to values, not a list"},
		{name: "value a mapping", body: head + "values:\n  a: { b: c }\n", want: `5:6: error: value "a" must be a string, number or boolean, not a mapping`},
		{name: "null value", body: head + "values:\n  a:\n", want: `error: value "a" must be a string, number or boolean`},
		{name: "bad value name", body: head + "values:\n  9a: x\n", want: `5:3: error: value name "9a" must start with a letter or _`},
		{name: "steps reference", body: head + "values:\n  a: \"{{steps.x.outputs.y}}\"\n", want: "an environment's value can refer only to os and secret"},
		{name: "env reference", body: head + "values:\n  a: \"{{env.b}}\"\n", want: "an environment's value can refer only to os and secret"},
		{name: "reference in docker", body: head + "docker:\n  networks: [{ name: \"{{os.NET}}\" }]\n", want: "references are not supported in the docker block of an environment"},
		{name: "no id", body: "version: 1\nkind: environment\ntitle: x\n", want: "error: the environment is missing id"},
		{name: "unknown key", body: head + "tests: []\n", want: `4:1: error: unknown key "tests" in the environment (allowed: version, kind, id, title, description, nodes, docker, lxd, values)`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"e.yaml": tt.body})
			_, issues := Check([]string{filepath.Join(dir, "e.yaml")})
			assert.Contains(t, render(issues), tt.want)
		})
	}
}

// Node facts are written env.nodes.<node>.<fact>.
func TestNodeFactReferences(t *testing.T) {
	scope := refScope{where: "step \"a\""}
	assert.Empty(t, checkReference("env.nodes.app.ipv4", scope))
	assert.Empty(t, checkReference("env.nodes.app.ipv4.eth0", scope))
	assert.Empty(t, checkReference("env.nodesx", scope), "only nodes itself is reserved")
	assert.Equal(t, "a node fact has the form env.nodes.<node>.<fact>", checkReference("env.nodes", scope))
	assert.Equal(t, "a node fact has the form env.nodes.<node>.<fact>", checkReference("env.nodes.app", scope))
}
