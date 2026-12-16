package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/procedure"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// checkpointRegistry is fakeRegistry with a checkpoint.take that records
// the checkpoints it takes.
func checkpointRegistry(t *testing.T, taken *[]string) *Registry {
	reg := fakeRegistry(t)
	require.NoError(t, reg.AddAction(Action{Name: CheckpointAction, Internal: true, Observes: "checkpoint",
		Run: func(_ context.Context, _ StepContext, p Params) (*Observation, error) {
			*taken = append(*taken, p.text("name"))
			return CheckpointObservation(p.text("name"), nil, false), nil
		}}))
	return reg
}

const cpProc = head + `inputs:
  who: { type: string }
  pw: { type: secret }
steps:
  - id: one
    title: One
    action: { type: fake.ok, doc: { token: "{{input.pw}}", name: "{{input.who}}" } }
    outputs: { token: $.token, name: $.name }
  - id: cp
    title: Checkpoint
    checkpoint: { name: base, nodes: [app] }
  - id: two
    title: Two
    action: { type: fake.ok, doc: "{{steps.one.outputs.name}}" }
`

func cpPlan(t *testing.T, src string, taken *[]string) (*Plan, *Registry) {
	t.Helper()
	reg := checkpointRegistry(t, taken)
	plan, issues := Compile(mustParse(t, src), reg)
	require.Empty(t, issues)
	return plan, reg
}

func TestCheckpointSavesState(t *testing.T) {
	var taken []string
	plan, _ := cpPlan(t, cpProc, &taken)
	red := &Redactor{}
	red.Add("s3cret")
	inputs := map[string]any{"who": "ann", "pw": "s3cret"}
	var saved *CheckpointState
	res := NewExecutor(&Resolver{Inputs: inputs}, red, WithRunID("r1"), WithCheckpoints(func(st *CheckpointState) error {
		saved = st
		return nil
	})).Run(context.Background(), plan)
	require.Equal(t, RunPassed, res.Status, statuses(res))
	assert.Equal(t, []string{"base"}, taken)
	require.NotNil(t, saved)
	assert.Equal(t, "r1", saved.RunID)
	assert.Equal(t, "p", saved.Procedure)
	assert.Equal(t, "cp", saved.Step)
	assert.Equal(t, 1, saved.Index)
	assert.Equal(t, []string{"app"}, saved.Nodes)
	assert.Equal(t, map[string]any{"token": RedactedMarker, "name": "ann"}, saved.Outputs["one"], "outputs are redacted")
	assert.Equal(t, []string{"one.token"}, saved.Unrecorded)
	assert.Equal(t, []string{"pw"}, saved.SecretInputs)
	assert.NotContains(t, saved.Inputs, "pw", "a secret input is never hashed")
	assert.Contains(t, saved.Inputs, "who")
	require.Len(t, saved.Steps, 2)

	// A state that cannot be saved is the checkpoint step's error
	res = NewExecutor(&Resolver{Inputs: inputs}, red, WithCheckpoints(func(*CheckpointState) error {
		return errors.New("disk full")
	})).Run(context.Background(), plan)
	assert.Equal(t, RunError, res.Status)
	assert.Equal(t, "one=passed cp=error two=skipped", statuses(res))
	assert.Contains(t, res.Steps[1].Error, "the snapshots are taken, but the checkpoint's state could not be saved: disk full")
}

func TestExecutorResumes(t *testing.T) {
	var taken []string
	plan, _ := cpPlan(t, cpProc, &taken)
	var ran []string
	res := NewExecutor(&Resolver{Inputs: map[string]any{"who": "ann", "pw": "x"}}, &Redactor{},
		OnStepFinished(func(sr *StepResult) { ran = append(ran, sr.ID+"="+string(sr.Status)) }),
		WithResume(&Resume{From: ResumedFrom{RunID: "r1", Checkpoint: "base", Step: "cp"}, Index: 1,
			Outputs: map[string]map[string]any{"one": {"name": "bob"}}})).Run(context.Background(), plan)
	require.Equal(t, RunPassed, res.Status, statuses(res))
	assert.Empty(t, taken, "the checkpoint is not taken again")
	assert.Equal(t, "one=resumed cp=resumed two=passed", statuses(res))
	assert.Equal(t, []string{"one=resumed", "cp=resumed", "two=passed"}, ran)
	assert.Equal(t, "printed bob", res.Steps[2].Action.Observation.CLI.Stdout, "the saved outputs are the earlier steps'")
	require.NotNil(t, res.ResumedFrom)
	assert.Equal(t, "r1", res.ResumedFrom.RunID)
}

func TestDigestStep(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "s.sh")
	require.NoError(t, os.WriteFile(script, []byte("echo one\n"), 0o600))
	src := head + `inputs:
  who: { type: string }
  pw: { type: secret }
steps:
  - id: a
    title: "A {{input.who}}"
    action: { type: fake.ok, doc: "{{input.who}} {{input.pw}} {{secret.key}} {{env.x}}" }
`
	proc := mustParse(t, src).Procedure
	s := proc.Steps[0]
	digest := func(inputs map[string]any, path string) string {
		d, err := DigestStep(proc, s, inputs, path)
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(d, "sha256:"))
		return d
	}
	base := digest(map[string]any{"who": "ann", "pw": "one"}, "")
	for _, tc := range []struct {
		name   string
		inputs map[string]any
		path   string
		same   bool
	}{
		{"same inputs", map[string]any{"who": "ann", "pw": "one"}, "", true},
		{"a secret input's value is not hashed", map[string]any{"who": "ann", "pw": "two"}, "", true},
		{"a plain input's value is", map[string]any{"who": "bob", "pw": "one"}, "", false},
		{"a script's contents are", map[string]any{"who": "ann", "pw": "one"}, script, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.same, digest(tc.inputs, tc.path) == base)
		})
	}
	withScript := digest(map[string]any{"who": "ann", "pw": "one"}, script)
	require.NoError(t, os.WriteFile(script, []byte("echo two\n"), 0o600))
	assert.NotEqual(t, withScript, digest(map[string]any{"who": "ann", "pw": "one"}, script), "a script that changed")
	_, err := DigestStep(proc, s, nil, filepath.Join(dir, "missing.sh"))
	assert.ErrorContains(t, err, `step "a": reading its script`)

	assert.Equal(t, "ann {{input.pw}} {{secret.key}} {{env.x}} \\{{x}}", inputText(proc, "{{input.who}} {{input.pw}} {{secret.key}} {{env.x}} \\{{x}}", map[string]any{"who": "ann", "pw": "p"}))
	assert.Equal(t, "{{ broken", inputText(proc, "{{ broken", nil), "a template that does not parse is kept")
}

func TestResumeIndex(t *testing.T) {
	var taken []string
	plan, _ := cpPlan(t, cpProc, &taken)
	inputs := map[string]any{"who": "ann", "pw": "x"}
	state := func() *CheckpointState {
		var st *CheckpointState
		NewExecutor(&Resolver{Inputs: inputs}, &Redactor{}, WithCheckpoints(func(s *CheckpointState) error { st = s; return nil })).Run(context.Background(), plan)
		require.NotNil(t, st)
		st.Unrecorded = nil
		return st
	}
	i, err := ResumeIndex(plan, state(), &Resolver{Inputs: inputs}, &Redactor{})
	require.NoError(t, err)
	assert.Equal(t, 1, i)

	edit := func(old, new string) *Plan {
		p, _ := cpPlan(t, strings.Replace(cpProc, old, new, 1), &taken)
		return p
	}
	for _, tc := range []struct {
		name   string
		plan   *Plan
		st     func(*CheckpointState)
		inputs map[string]any
		want   string
	}{
		{name: "another procedure", plan: edit("id: p\n", "id: q\n"), want: "was taken by procedure p, not q"},
		{name: "no such checkpoint", plan: edit("name: base", "name: other"), want: "has no checkpoint base any more"},
		{name: "a changed step", plan: edit("title: One", "title: Uno"), want: "step one, before the checkpoint, has changed"},
		{name: "a new step", st: func(s *CheckpointState) { s.Steps = s.Steps[1:]; s.Index = 0 }, want: "step 1 before the checkpoint was cp and is now one"},
		{name: "a removed step", st: func(s *CheckpointState) { s.Steps = append(s.Steps, StepDigest{ID: "gone"}) }, want: "step gone, before the checkpoint, has been removed"},
		{name: "a changed input", inputs: map[string]any{"who": "bob", "pw": "x"}, want: "input who differs"},
		{name: "an input now unset", inputs: map[string]any{"pw": "x"}, want: "input who had a value when the checkpoint was taken, and has none now"},
		{name: "an input now set", st: func(s *CheckpointState) { delete(s.Inputs, "who") }, want: "input who has a value now, and had none"},
		{name: "an input that was a secret", st: func(s *CheckpointState) { delete(s.Inputs, "who"); s.SecretInputs = []string{"who"} }, want: "input who was a secret when the checkpoint was taken, and is not now"},
		{name: "an input that is now a secret", st: func(s *CheckpointState) { s.Inputs["pw"] = "sha256:x" }, want: "input pw is a secret now"},
		{name: "a needed output that held a secret", st: func(s *CheckpointState) { s.Unrecorded = []string{"one.name"} }, want: "step two needs output one.name, which held a secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := plan
			if tc.plan != nil {
				p = tc.plan
			}
			st := state()
			if tc.st != nil {
				tc.st(st)
			}
			in := inputs
			if tc.inputs != nil {
				in = tc.inputs
			}
			_, err := ResumeIndex(p, st, &Resolver{Inputs: in}, &Redactor{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
	st := state()
	st.Unrecorded = []string{"one.token"}
	_, err = ResumeIndex(plan, st, &Resolver{Inputs: inputs}, &Redactor{})
	assert.NoError(t, err, "an unsaved output nothing later needs")
}

func TestStepRefs(t *testing.T) {
	assert.Equal(t, []string{"a.outputs.x", "b.outputs.y[0]"},
		stepRefs(map[string]any{"k": []any{"{{steps.a.outputs.x}}", "{{ input.z }}"}, "l": "x {{ steps.b.outputs.y[0] }}", "n": 3}))
	assert.Empty(t, stepRefs("{{ broken"))
}

func TestSessionsAcross(t *testing.T) {
	reg := NewRegistry()
	for _, a := range []Action{
		{Name: "web.get", Session: procedure.SessionTypeHTTP, Run: func(context.Context, StepContext, Params) (*Observation, error) { return &Observation{}, nil }},
		{Name: "page.go", Session: procedure.SessionTypeBrowser, Params: []Param{{Name: "session", Type: ParamString}}, Run: func(context.Context, StepContext, Params) (*Observation, error) { return &Observation{}, nil }},
		{Name: CheckpointAction, Internal: true, Run: func(context.Context, StepContext, Params) (*Observation, error) { return &Observation{}, nil }},
	} {
		require.NoError(t, reg.AddAction(a))
	}
	src := head + `steps:
  - { id: a, title: A, action: { type: web.get } }
  - { id: b, title: B, action: { type: page.go, session: admin } }
  - { id: c, title: C, action: { type: page.go } }
  - { id: cp, title: CP, checkpoint: { name: base, nodes: [app] } }
  - { id: d, title: D, action: { type: page.go, session: admin } }
  - { id: e, title: E, action: { type: web.get } }
`
	plan := &Plan{Procedure: mustParse(t, src).Procedure}
	for _, s := range plan.Procedure.Steps {
		plan.Steps = append(plan.Steps, &PlanStep{Step: s})
	}
	assert.Equal(t, []string{"admin", "http"}, SessionsAcross(plan, 3, reg))
	assert.Equal(t, []string{"http"}, SessionsAcross(plan, 0, reg), "only the one used on both sides")
	assert.Empty(t, SessionsAcross(plan, 5, reg), "nothing after the last step")
}
