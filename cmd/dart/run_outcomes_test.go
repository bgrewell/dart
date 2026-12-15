package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// outcomesProc decides between a happy path, reached when the command
// prints "created", and quota-exceeded, when it prints "limit reached".
// The echo node prints the command, so the command picks the result.
const outcomesProc = procHead + `inputs:
  say: { type: string }
outcomes:
  success:
    default: true
    assert: [{ type: cli.contains, value: "{{input.say}}" }]
  quota-exceeded:
    assert: [{ type: cli.contains, value: "limit reached" }]
    then:
      - { id: cleanup-check, title: Nothing left behind, action: { type: cli.exec, command: "echo {{input.say}}" }, assert: [{ type: cli.contains, value: checked }] }
steps:
  - id: create
    title: Create
    action: { type: cli.exec, command: "echo {{input.say}}" }
    decide: [quota-exceeded]
    assert: [{ type: cli.contains, value: created }]
`

// dart run exits 0 only when the run passes with the expected outcome.
func TestRunOutcomes(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", outcomesProc)
	noOutcomes := writeFile(t, dir, "plain.yaml", procHead+"steps:\n  - { id: a, title: A, action: { type: cli.exec, command: \"echo a\" } }\n")
	tests := []struct {
		name   string
		args   []string
		code   int
		stdout []string
		stderr string
	}{
		{name: "the happy path", args: []string{p, "--input", "say=created"}, code: 0,
			stdout: []string{"→ continues: the step's own assertions passed", "final check (outcome success)", "passed in", "; outcome success"}},
		{name: "another outcome than expected", args: []string{p, "--input", "say=limit reached"}, code: 1,
			stdout: []string{"→ outcome quota-exceeded", "outcome quota-exceeded passed", "✗ quota-exceeded/cleanup-check  Nothing left behind",
				"failed in", "ended with outcome quota-exceeded (expected success)"}},
		{name: "the expected other outcome", args: []string{p, "--input", "say=limit reached checked", "--expect-outcome", "quota-exceeded"}, code: 0,
			stdout: []string{"✓ quota-exceeded/cleanup-check", "; outcome quota-exceeded"}},
		{name: "a failing then: step", args: []string{p, "--input", "say=limit reached x", "--expect-outcome", "quota-exceeded"}, code: 1,
			stdout: []string{"✗ quota-exceeded/cleanup-check", "failed in", "; outcome quota-exceeded"}},
		{name: "unclassified, with every set listed", args: []string{p, "--input", "say=something else"}, code: 3,
			stdout: []string{"? create  Create", "→ unclassified: nothing passed",
				"the step's own assertions did not pass", "✓ cli.exit_code (implicit, exit code 0)", `✗ cli.contains: expected output containing "created"`,
				"outcome quota-exceeded did not pass", `✗ cli.contains: expected output containing "limit reached"`,
				"unclassified in", "1 unclassified"}},
		{name: "two sets at once", args: []string{p, "--input", "say=created limit reached"}, code: 5,
			stdout: []string{"→ ambiguous: more than one set passed", `the step's own assertions and outcome "quota-exceeded" passed in the same round`}},
		{name: "a failing final check", args: []string{writeFile(t, dir, "final.yaml", procHead+`outcomes:
  done: { default: true, assert: [{ type: cli.contains, value: nope }] }
steps:
  - { id: a, title: A, action: { type: cli.exec, command: "echo a" } }
`)}, code: 1, stdout: []string{"final check (outcome done)", `✗ cli.contains: expected output containing "nope"`, "failed in", "; outcome done"}},
		{name: "an unknown expected outcome", args: []string{p, "--input", "say=created", "--expect-outcome", "gone"}, code: 2,
			stderr: "--expect-outcome gone: procedure demo.p has no such outcome (it has success, quota-exceeded)"},
		{name: "success without an outcomes block", args: []string{noOutcomes, "--expect-outcome", "success"}, code: 0},
		{name: "anything else without an outcomes block", args: []string{noOutcomes, "--expect-outcome", "created"}, code: 2,
			stderr: "--expect-outcome created: procedure demo.p has no such outcome (it has success)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runCLI(t, runTestEnv(nil), append(tt.args, "--color", "never")...)
			assert.Equal(t, tt.code, code, stdout+stderr)
			for _, want := range tt.stdout {
				assert.Contains(t, stdout, want)
			}
			if tt.stderr != "" {
				assert.Contains(t, stderr, tt.stderr)
				assert.NotContains(t, stdout, "✓")
			}
		})
	}
}

// An outcome's record: the decision in results.json, its events, and its
// then: steps in junit.xml.
func TestRunOutcomeRecord(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", outcomesProc)
	run := filepath.Join(dir, "rec")
	code, stdout, _ := runCLI(t, runTestEnv(nil), p, "--input", "say=limit reached checked", "--expect-outcome", "quota-exceeded", "--artifacts-dir", run, "--format", "json")
	require.Equal(t, 0, code)
	_, res := checkRecord(t, run)
	assert.Equal(t, &engine.RunDecision{Result: engine.DecisionOutcome, Step: "create", Outcome: "quota-exceeded"}, res.Decision)
	require.NotNil(t, res.Steps[0].Decision)
	d := res.Steps[0].Decision
	assert.Equal(t, int64(30000), d.TimeoutMS)
	assert.False(t, d.Live)
	require.Len(t, d.Rounds, 1)
	require.Len(t, d.Rounds[0].Sets, 2)
	assert.Equal(t, engine.SetHappyPath, d.Rounds[0].Sets[0].Set)
	assert.False(t, d.Rounds[0].Sets[0].Passed)
	assert.True(t, d.Rounds[0].Sets[1].Passed)
	results, err := os.ReadFile(filepath.Join(run, "results.json"))
	require.NoError(t, err)
	assert.JSONEq(t, stdout, string(results))

	var types []string
	assertions := 0
	for _, e := range readEvents(t, run) {
		types = append(types, e["type"].(string))
		if e["type"] == "assertion.completed" {
			assertions++
		}
	}
	assert.Equal(t, []string{"run.started", "step.started", "action.completed", "decision.started",
		"assertion.completed", "assertion.completed", "assertion.completed", "outcome.reached", "step.finished",
		"step.started", "action.completed", "assertion.completed", "assertion.completed", "step.finished", "run.finished"}, types)
	assert.NotContains(t, types, "decision.round", "only a live decision reports its rounds")
	total := 0
	for _, s := range res.Steps {
		total += len(s.Assertions)
	}
	assert.Equal(t, total+len(res.Assertions), assertions)

	junit, err := os.ReadFile(filepath.Join(run, "junit.xml"))
	require.NoError(t, err)
	assert.Contains(t, string(junit), `name="quota-exceeded/cleanup-check: Nothing left behind"`)

	var m map[string]any
	data, err := os.ReadFile(filepath.Join(run, "manifest.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &m))
	assert.Equal(t, "quota-exceeded", m["outcome"])
	assert.Equal(t, "procedure", m["kind"])
}
