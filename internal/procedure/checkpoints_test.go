package procedure

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckpointRules(t *testing.T) {
	step := func(cp string) string {
		return procedureWith("steps:\n  - id: cp\n    title: CP\n    checkpoint: " + cp + "\n")
	}
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{name: "valid", src: step("{ name: base.v1_x-2, nodes: [app, db], stateful: true }")},
		{name: "missing name", src: step("{ nodes: [app] }"), want: []string{"p.yaml:8:5: error: checkpoint of step \"cp\" is missing name"}},
		{name: "empty name", src: step(`{ name: "", nodes: [app] }`), want: []string{"p.yaml:8:25: error: checkpoint of step \"cp\" name is empty"}},
		{name: "bad name", src: step("{ name: -base, nodes: [app] }"), want: []string{"p.yaml:8:25: error: checkpoint of step \"cp\": name \"-base\" is not valid: use letters, digits, '.', '_' and '-', starting with a letter or digit, at most 63 characters"}},
		{name: "long name", src: step("{ name: a123456789012345678901234567890123456789012345678901234567890123, nodes: [app] }"), want: []string{"p.yaml:8:25: error: checkpoint of step \"cp\": name \"a123456789012345678901234567890123456789012345678901234567890123\" is not valid: use letters, digits, '.', '_' and '-', starting with a letter or digit, at most 63 characters"}},
		{name: "a reference for a name", src: step(`{ name: "{{input.x}}", nodes: [app] }`), want: []string{"p.yaml:8:25: error: checkpoint of step \"cp\": name \"{{input.x}}\" cannot be a reference: a run resumes from it by name, before anything is resolved", "p.yaml:8:26: error: {{input.x}} in step \"cp\": the input namespace has no input \"x\": the procedure does not declare it"}},
		{name: "missing nodes", src: step("{ name: base }"), want: []string{"p.yaml:8:5: error: checkpoint of step \"cp\" is missing nodes: name the environment's nodes to snapshot"}},
		{name: "empty nodes", src: step("{ name: base, nodes: [] }"), want: []string{"p.yaml:8:38: error: checkpoint.nodes of step \"cp\" is empty: name the nodes to snapshot"}},
		{name: "nodes not a list", src: step("{ name: base, nodes: app }"), want: []string{"p.yaml:8:38: error: checkpoint.nodes of step \"cp\" must be a list"}},
		{name: "local", src: step("{ name: base, nodes: [local] }"), want: []string{"p.yaml:8:39: error: checkpoint of step \"cp\": node local is this host, which cannot be snapshotted: name the environment's nodes"}},
		{name: "a reference for a node", src: step(`{ name: base, nodes: ["{{env.node}}"] }`), want: []string{"p.yaml:8:39: error: checkpoint of step \"cp\": node \"{{env.node}}\" cannot be a reference: name one of the environment's nodes"}},
		{name: "a node twice", src: step("{ name: base, nodes: [app, app] }"), want: []string{"p.yaml:8:44: error: checkpoint of step \"cp\" names node \"app\" twice"}},
		{name: "stateful not a boolean", src: step("{ name: base, nodes: [app], stateful: maybe }"), want: []string{"p.yaml:8:55: error: checkpoint.stateful of step \"cp\" must be true or false, not a string"}},
		{name: "an unknown key", src: step("{ name: base, nodes: [app], memory: true }"), want: []string{"p.yaml:8:45: error: unknown key \"memory\" in checkpoint of step \"cp\" (allowed: name, nodes, stateful)"}},
		{name: "not a mapping", src: step("base"), want: []string{"p.yaml:8:17: error: checkpoint of step \"cp\" must be a mapping, not a string"}},
		{
			name: "a name used twice",
			src: procedureWith(`steps:
  - { id: a, title: A, checkpoint: { name: base, nodes: [app] } }
  - { id: b, title: B, checkpoint: { name: base, nodes: [app] } }
`),
			want: []string{"p.yaml:7:44: error: checkpoint of step \"b\": name \"base\" is already used by step \"a\"; each checkpoint needs its own name so --resume can find it"},
		},
		{
			name: "with another kind",
			src: procedureWith(`steps:
  - { id: a, title: A, script: { run: ./s.sh, idempotent: true, mutates: false, destructive: false }, checkpoint: { name: base, nodes: [app] } }
`),
			want: []string{"p.yaml:6:103: error: step \"a\" has both script and checkpoint: a step does exactly one"},
		},
		{
			name: "with what a checkpoint does not do",
			src: procedureWith(`outcomes:
  ok: { default: true }
  other: { assert: [{ type: cli.exit_code, value: 1 }] }
steps:
  - id: a
    title: A
    checkpoint: { name: base, nodes: [app] }
    assert: [{ type: cli.exit_code, value: 0 }]
    decide: [other]
    outputs: { x: $.x }
    capture: { files: [x] }
`),
			want: []string{"p.yaml:9:5: error: step \"a\" is a checkpoint and cannot have assert: a checkpoint observes nothing", "p.yaml:9:5: error: step \"a\" is a checkpoint and cannot have decide: a checkpoint observes nothing", "p.yaml:9:5: error: step \"a\" is a checkpoint and cannot have outputs: a checkpoint observes nothing", "p.yaml:9:5: error: step \"a\" is a checkpoint and cannot have capture: a checkpoint observes nothing"},
		},
		{
			name: "in a then: step",
			src: procedureWith(`outcomes:
  ok: { default: true }
  other:
    assert: [{ type: cli.exit_code, value: 1 }]
    then:
      - { id: t, title: T, checkpoint: { name: base, nodes: [app] } }
steps:
  - { id: a, title: A, action: { type: cli.exec, command: "true" }, decide: [other], assert: [{ type: cli.exit_code, value: 0 }] }
`),
			want: []string{"p.yaml:10:28: error: step \"t\" is a then: step and cannot be a checkpoint: a run resumes only along its main steps"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"p.yaml": tt.src, "s.sh": "#!/bin/sh\necho '{}'\n"})
			_, issues := Check([]string{filepath.Join(dir, "p.yaml")})
			assert.Equal(t, tt.want, messages(dir, issues))
		})
	}
}

func TestParsedCheckpoint(t *testing.T) {
	doc, issues := Parse("p.yaml", []byte(procedureWith("steps:\n  - id: cp\n    title: CP\n    checkpoint: { name: base, nodes: [app, db], stateful: true }\n")))
	require.Empty(t, issues)
	s := doc.Procedure.Steps[0]
	require.NotNil(t, s.Checkpoint)
	assert.Equal(t, StepCheckpoint, s.Kind())
	assert.Equal(t, "base", s.Checkpoint.Name)
	assert.Equal(t, []string{"app", "db"}, []string{s.Checkpoint.Nodes[0].Value, s.Checkpoint.Nodes[1].Value})
	assert.True(t, s.Checkpoint.Stateful)
	assert.Equal(t, map[string]any{"id": "cp", "title": "CP", "checkpoint": map[string]any{"name": "base", "nodes": []any{"app", "db"}, "stateful": true}}, s.Definition())
	assert.Nil(t, (&Step{}).Definition())
}
