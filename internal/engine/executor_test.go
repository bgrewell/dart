package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/procedure"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRegistry has fake.ok, which returns its params as the document,
// fake.fail, which errors, and fake.check, which passes when its param
// "pass" is true.
func fakeRegistry(t *testing.T) *Registry {
	reg := NewRegistry()
	require.NoError(t, reg.AddAction(Action{
		Name: "fake.ok", Observes: "fake",
		Params: []Param{{Name: "doc", Type: ParamAny}, {Name: "code", Type: ParamInt}, {Name: "node", Type: ParamString}, {Name: "claim", Type: ParamString}},
		Preflight: func(p Params, pending map[string]bool) []error {
			if n, ok := p["node"]; ok && n != "here" && !pending["node"] {
				return []error{fmt.Errorf("node %v is not defined", n)}
			}
			return nil
		},
		Run: func(_ context.Context, _ StepContext, p Params) (*Observation, error) {
			obs := &Observation{Kind: "fake", CLI: &CLIRecord{Stdout: "printed " + p.text("doc")}}
			if doc, ok := p["doc"]; ok {
				obs.Document, obs.HasDocument = doc, true
			}
			code, _ := p.Int("code", 0)
			obs.CLI.ExitCode = code
			// A script's claim of an outcome
			obs.Claim = p.text("claim")
			return obs, nil
		},
		Implicit: func(o *Observation) Verdict {
			return Verdict{Passed: o.CLI.ExitCode == 0, Expected: "code 0", Actual: text(o.CLI.ExitCode)}
		},
		ImplicitType:   "fake.code",
		ImplicitUnless: []string{"fake.check"},
	}))
	require.NoError(t, reg.AddAction(Action{
		Name: "fake.fail", Params: []Param{{Name: "msg", Type: ParamString}},
		Run: func(_ context.Context, _ StepContext, p Params) (*Observation, error) {
			return nil, errors.New(p.text("msg"))
		},
	}))
	require.NoError(t, reg.AddAction(Action{Name: "other.act", Observes: "other",
		Run: func(context.Context, StepContext, Params) (*Observation, error) { return &Observation{}, nil }}))
	require.NoError(t, reg.AddAssertion(Assertion{
		Name: "fake.check", Requires: "fake",
		Params: []Param{{Name: "pass", Type: ParamAny, Required: true}},
		Eval: func(_ *Observation, p Params) Verdict {
			pass, err := p.Bool("pass", false)
			return Verdict{Passed: pass, Err: err, Expected: "pass", Actual: p.text("pass")}
		},
	}))
	return reg
}

func (p Params) text(name string) string { return text(p[name]) }

func mustParse(t *testing.T, src string) *procedure.Document {
	t.Helper()
	doc, issues := procedure.Parse("p.yaml", []byte(src))
	require.Empty(t, issues)
	return doc
}

const head = "version: 1\nkind: procedure\nid: p\ntitle: P\n"

func TestCompileRefuses(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{
			name: "unknown types",
			src: head + `steps:
  - id: a
    title: A
    action: { type: browser.click }
    assert:
      - { type: nope.check }
`,
			want: []string{"p.yaml:8:21: error: action type browser.click is not available in this build", "p.yaml:10:17: error: assertion type nope.check is not available in this build"},
		},
		{
			name: "an assertion for another action",
			src: head + `steps:
  - id: a
    title: A
    action: { type: other.act }
    assert:
      - { type: fake.check, pass: true }
`,
			want: []string{`p.yaml:10:17: error: assertion fake.check reads the result of a fake action, but step "a" runs other.act`},
		},
		{
			name: "later features",
			src: head + `steps:
  - id: s
    title: S
    script: { playwright: x.spec.ts, idempotent: true, mutates: false, destructive: false }
`,
			want: []string{
				`p.yaml:8:13: error: step "s": script.playwright arrives in Phase 2, with the browser actions`,
			},
		},
		{
			name: "outcome assertions must read the action they judge",
			src: head + `outcomes:
  ok: { default: true, assert: [{ type: fake.check, pass: true }] }
  bad:
    assert: [{ type: fake.check, pass: true }]
    then:
      - { id: t, title: T, action: { type: nope.act } }
steps:
  - id: a
    title: A
    action: { type: other.act }
    decide: [bad]
    assert: [{ type: fake.check, pass: true }]
`,
			want: []string{
				`p.yaml:6:41: error: assertion fake.check of outcome "ok", checked after the last step "a", reads the result of a fake action, but step "a" runs other.act`,
				`p.yaml:8:22: error: assertion fake.check of outcome "bad", decided by step "a", reads the result of a fake action, but step "a" runs other.act`,
				`p.yaml:10:44: error: action type nope.act is not available in this build`,
				`p.yaml:16:22: error: assertion fake.check reads the result of a fake action, but step "a" runs other.act`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan, issues := Compile(mustParse(t, tt.src), fakeRegistry(t))
			assert.Nil(t, plan)
			issues.Sort()
			var got []string
			for _, i := range issues {
				got = append(got, i.String())
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func run(t *testing.T, src string, ctx context.Context, r *Resolver) *RunResult {
	t.Helper()
	plan, issues := Compile(mustParse(t, src), fakeRegistry(t))
	require.Empty(t, issues)
	if r == nil {
		r = &Resolver{}
	}
	return NewExecutor(r, &Redactor{}).Run(ctx, plan)
}

func statuses(r *RunResult) string {
	var s []string
	for _, st := range r.Steps {
		s = append(s, st.ID+"="+string(st.Status))
	}
	return strings.Join(s, " ")
}

func TestExecutor(t *testing.T) {
	tests := []struct {
		name    string
		steps   string
		status  RunStatus
		steps2  string
		outcome string
		check   func(t *testing.T, r *RunResult)
	}{
		{
			name: "passes and passes outputs on",
			steps: `  - id: a
    title: A
    action: { type: fake.ok, doc: { items: [{ n: 1 }, { n: 2 }], name: x } }
    outputs: { name: $.name, ns: "$.items[1].n" }
  - id: b
    title: B
    action: { type: fake.ok, doc: "{{steps.a.outputs.name}}-{{steps.a.outputs.ns}}" }
    assert: [{ type: fake.check, pass: true }]
`,
			status: RunPassed, steps2: "a=passed b=passed", outcome: "success",
			check: func(t *testing.T, r *RunResult) {
				assert.Equal(t, map[string]any{"name": "x", "ns": 2}, r.Steps[0].Outputs)
				assert.Equal(t, "printed x-2", r.Steps[1].Action.Observation.CLI.Stdout)
				require.Len(t, r.Steps[0].Assertions, 1, "the implicit assertion is reported when it passes")
				assert.Equal(t, &AssertionResult{Index: -1, Type: "fake.code", Implicit: true, Status: StepPassed, Expected: "code 0", Actual: "0"}, r.Steps[0].Assertions[0])
			},
		},
		{
			name: "a failed assertion fails the run and skips the rest",
			steps: `  - id: a
    title: A
    action: { type: fake.ok }
    assert: [{ type: fake.check, pass: false }, { type: fake.check, pass: true }]
  - id: b
    title: B
    action: { type: fake.ok }
`,
			status: RunFailed, steps2: "a=failed b=skipped",
			check: func(t *testing.T, r *RunResult) {
				require.Len(t, r.Steps[0].Assertions, 2, "no implicit assertion beside fake.check")
				assert.Equal(t, StepFailed, r.Steps[0].Assertions[0].Status)
				assert.Equal(t, StepPassed, r.Steps[0].Assertions[1].Status)
				assert.Empty(t, r.Outcome)
			},
		},
		{
			name: "the implicit check fails a step with no assertion about it",
			steps: `  - id: a
    title: A
    action: { type: fake.ok, code: 3 }
`,
			status: RunFailed, steps2: "a=failed",
			check: func(t *testing.T, r *RunResult) {
				require.Len(t, r.Steps[0].Assertions, 1)
				assert.Equal(t, -1, r.Steps[0].Assertions[0].Index)
				assert.Equal(t, "fake.code", r.Steps[0].Assertions[0].Type)
				assert.True(t, r.Steps[0].Assertions[0].Implicit)
				assert.Equal(t, StepFailed, r.Steps[0].Assertions[0].Status)
			},
		},
		{
			name: "an assertion turns the implicit check off",
			steps: `  - id: a
    title: A
    action: { type: fake.ok, code: 3 }
    assert: [{ type: fake.check, pass: true }]
`,
			status: RunPassed, steps2: "a=passed", outcome: "success",
		},
		{
			name: "an action error is an error",
			steps: `  - id: a
    title: A
    action: { type: fake.fail, msg: boom }
  - id: b
    title: B
    action: { type: fake.ok }
`,
			status: RunError, steps2: "a=error b=skipped",
			check: func(t *testing.T, r *RunResult) {
				assert.Equal(t, "boom", r.Steps[0].Error)
				assert.Equal(t, StepError, r.Steps[0].Action.Status)
			},
		},
		{
			name: "an unresolved reference is an error",
			steps: `  - id: a
    title: A
    action: { type: fake.ok, doc: "{{env.missing}}" }
`,
			status: RunError, steps2: "a=error",
			check: func(t *testing.T, r *RunResult) {
				assert.Contains(t, r.Steps[0].Error, "env.missing is not set")
			},
		},
		{
			name: "an assertion that cannot be evaluated is an error",
			steps: `  - id: a
    title: A
    action: { type: fake.ok }
    assert: [{ type: fake.check, pass: maybe }]
`,
			status: RunError, steps2: "a=error",
		},
		{
			name: "an output with several matches is an error",
			steps: `  - id: a
    title: A
    action: { type: fake.ok, doc: { w: [1, 2, 3] } }
    outputs: { v: "$.w[*]" }
`,
			status: RunError, steps2: "a=error",
			check: func(t *testing.T, r *RunResult) {
				assert.Equal(t, "output v matched 3 values; an output needs exactly one", r.Steps[0].Error)
			},
		},
		{
			name: "an output with no document is an error naming it",
			steps: `  - id: a
    title: A
    action: { type: fake.ok }
    outputs: { v: $.v }
`,
			status: RunError, steps2: "a=error",
			check: func(t *testing.T, r *RunResult) {
				assert.Equal(t, "output v: fake.ok produced no JSON document to read $.v from", r.Steps[0].Error)
			},
		},
		{
			name: "an output with no match is an error naming it",
			steps: `  - id: a
    title: A
    action: { type: fake.ok, doc: { w: 1 } }
    outputs: { v: $.v }
`,
			status: RunError, steps2: "a=error",
			check: func(t *testing.T, r *RunResult) {
				assert.Equal(t, "output v: $.v matched nothing in the document", r.Steps[0].Error)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := run(t, head+"steps:\n"+tt.steps, context.Background(), nil)
			assert.Equal(t, tt.status, r.Status)
			assert.Equal(t, tt.steps2, statuses(r))
			assert.Equal(t, tt.outcome, r.Outcome)
			assert.Equal(t, "p", r.Procedure)
			assert.True(t, strings.HasPrefix(r.RunID, "run-"))
			if tt.check != nil {
				tt.check(t, r)
			}
		})
	}
}

func TestExecutorCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := run(t, head+"steps:\n  - id: a\n    title: A\n    action: { type: fake.ok }\n", ctx, nil)
	assert.Equal(t, RunCanceled, r.Status)
	assert.Equal(t, "a=skipped", statuses(r))
	assert.Equal(t, "the run was canceled", r.Error)
}

func TestExecutorRedacts(t *testing.T) {
	src := head + `inputs:
  pw: { type: secret }
steps:
  - id: a
    title: A
    action: { type: fake.ok, doc: { t: "{{secret.tok}}", p: "{{input.pw}}" } }
    assert: [{ type: fake.check, pass: "{{secret.tok}}" }]
`
	doc := mustParse(t, src)
	red := &Redactor{}
	inputs, err := BindInputs(doc.Procedure, map[string]string{"pw": "hunter2"}, red)
	require.NoError(t, err)
	res := &Resolver{Inputs: inputs, Secrets: &Secrets{File: map[string]string{"tok": "tok-value"}}, Redactor: red}
	plan, issues := Compile(doc, fakeRegistry(t))
	require.Empty(t, issues)
	r := NewExecutor(res, red).Run(context.Background(), plan)
	assert.Equal(t, RunError, r.Status)
	all := strings.Join([]string{r.Steps[0].Action.Observation.CLI.Stdout, r.Steps[0].Assertions[0].Message, r.Steps[0].Assertions[0].Actual, text(r.Inputs)}, " ")
	assert.NotContains(t, all, "tok-value")
	assert.NotContains(t, all, "hunter2")
	assert.Contains(t, all, "***")
	assert.Equal(t, map[string]any{"p": "***", "t": "***"}, r.Steps[0].Action.Observation.Document)
}

func TestExecutorEvents(t *testing.T) {
	src := head + `steps:
  - id: a
    title: A
    action: { type: fake.ok, doc: { v: 1 } }
    assert: [{ type: fake.check, pass: true }]
    outputs: { v: $.v }
  - id: b
    title: B
    action: { type: fake.ok, code: 1 }
  - id: c
    title: C
    action: { type: fake.ok }
`
	plan, issues := Compile(mustParse(t, src), fakeRegistry(t))
	require.Empty(t, issues)
	var got []string
	r := NewExecutor(&Resolver{}, &Redactor{}, WithRunID("run-x"), OnEvent(func(e Event) {
		s := string(e.Type) + " " + e.Step + " " + e.Action + e.Assertion + " " + e.Status
		if e.Index != nil {
			s += fmt.Sprintf(" #%d", *e.Index)
		}
		if e.HasValue {
			s += fmt.Sprintf(" %s=%v", e.Output, e.Value)
		}
		got = append(got, strings.Join(strings.Fields(s), " "))
	})).Run(context.Background(), plan)
	assert.Equal(t, "run-x", r.RunID)
	assert.Equal(t, []string{
		"run.started running",
		"step.started a",
		"action.completed a fake.ok passed",
		"assertion.completed a fake.check passed #0",
		"output.extracted a v=1",
		"step.finished a passed",
		"step.started b",
		"action.completed b fake.ok passed",
		"assertion.completed b fake.code failed #-1",
		"step.finished b failed",
		"step.finished c skipped",
		"run.finished failed",
	}, got)
}

func TestExecutorSurvivesAPanic(t *testing.T) {
	reg := fakeRegistry(t)
	require.NoError(t, reg.AddAction(Action{Name: "fake.panic", Run: func(context.Context, StepContext, Params) (*Observation, error) {
		panic("kaboom")
	}}))
	plan, issues := Compile(mustParse(t, head+`steps:
  - { id: a, title: A, action: { type: fake.panic } }
  - { id: b, title: B, action: { type: fake.ok } }
`), reg)
	require.Empty(t, issues)
	r := NewExecutor(&Resolver{}, &Redactor{}).Run(context.Background(), plan)
	assert.Equal(t, RunError, r.Status)
	assert.True(t, r.Interrupted)
	assert.Equal(t, "internal error: kaboom", r.Steps[0].Error)
	assert.Equal(t, "a=error b=skipped", statuses(r))
}

func TestExecutorStepContextAndCapture(t *testing.T) {
	reg := fakeRegistry(t)
	var seen StepContext
	require.NoError(t, reg.AddAction(Action{Name: "fake.files", Run: func(_ context.Context, s StepContext, _ Params) (*Observation, error) {
		seen = s
		return &Observation{CaptureMissed: `artifacts pattern "*.log" matched no files on node local`}, nil
	}}))
	plan, issues := Compile(mustParse(t, head+`steps:
  - id: a
    title: A
    action: { type: fake.files }
    capture: { files: ["*.log"] }
`), reg)
	require.Empty(t, issues)
	type sink struct{ FileSink }
	r := NewExecutor(&Resolver{}, &Redactor{}, WithFiles(func(id string) FileSink {
		assert.Equal(t, "a", id)
		return sink{}
	})).Run(context.Background(), plan)
	assert.Equal(t, "a", seen.StepID)
	assert.Equal(t, []string{"*.log"}, seen.Capture)
	assert.NotNil(t, seen.Files)
	assert.Equal(t, RunFailed, r.Status)
	require.Len(t, r.Steps[0].Assertions, 1)
	assert.Equal(t, CaptureCheck, r.Steps[0].Assertions[0].Type)
	assert.Contains(t, r.Steps[0].Assertions[0].Message, `"*.log" matched no files`)
}

// capture.files patterns are resolved when the step runs, so they can use
// earlier steps' outputs, and a secret in one stays out of the result.
func TestExecutorResolvesCapturePatterns(t *testing.T) {
	reg := fakeRegistry(t)
	var seen []string
	require.NoError(t, reg.AddAction(Action{Name: "fake.files", Run: func(_ context.Context, s StepContext, _ Params) (*Observation, error) {
		seen = s.Capture
		return &Observation{CaptureMissed: `artifacts pattern "` + s.Capture[0] + `" matched no files on node local`}, nil
	}}))
	plan, issues := Compile(mustParse(t, head+`steps:
  - { id: a, title: A, action: { type: fake.ok, doc: { dir: logs } }, outputs: { dir: $.dir } }
  - id: b
    title: B
    action: { type: fake.files }
    capture: { files: ["/{{secret.tok}}/{{steps.a.outputs.dir}}/*.log", "{{os.N}}"] }
  - id: c
    title: C
    action: { type: fake.files }
    capture: { files: ["{{os.MISSING}}"] }
`), reg)
	require.Empty(t, issues)
	red := &Redactor{}
	r := &Resolver{
		Secrets:  &Secrets{File: map[string]string{"tok": "s3cr3t"}},
		LookupOS: func(k string) (string, bool) { return "7", k == "N" },
		Redactor: red,
	}
	type sink struct{ FileSink }
	var events []Event
	res := NewExecutor(r, red, WithFiles(func(string) FileSink { return sink{} }), OnEvent(func(e Event) { events = append(events, e) })).Run(context.Background(), plan)
	assert.Equal(t, []string{"/s3cr3t/logs/*.log", "7"}, seen, "the action gets the patterns resolved")
	require.Len(t, res.Steps[1].Assertions, 1)
	assert.Equal(t, `artifacts pattern "/***/logs/*.log" matched no files on node local`, res.Steps[1].Assertions[0].Message)
	for _, e := range events {
		assert.NotContains(t, e.Message, "s3cr3t")
	}

	// A reference that cannot be resolved is the step's error
	res.Steps = nil
	plan.Steps = plan.Steps[2:]
	res = NewExecutor(r, red, WithFiles(func(string) FileSink { return sink{} })).Run(context.Background(), plan)
	assert.Equal(t, StepError, res.Steps[0].Status)
	assert.Contains(t, res.Steps[0].Error, "resolving capture.files: os.MISSING is not set")
}

// The run's status is the worst of its steps': canceled > error >
// incomplete > unclassified > failed > passed.
func TestRunStatusRanking(t *testing.T) {
	tests := []struct {
		steps []StepStatus
		want  RunStatus
	}{
		{[]StepStatus{StepPassed, StepSkipped}, RunPassed},
		{[]StepStatus{StepFailed, StepPassed}, RunFailed},
		{[]StepStatus{StepFailed, StepUnclassified}, RunUnclassified},
		{[]StepStatus{StepUnclassified, StepBlocked, StepFailed}, RunIncomplete},
		{[]StepStatus{StepBlocked, StepError}, RunError},
		{[]StepStatus{StepBlocked}, RunIncomplete},
	}
	for _, tt := range tests {
		res := &RunResult{}
		for _, s := range tt.steps {
			res.Steps = append(res.Steps, &StepResult{Status: s})
		}
		assert.Equal(t, tt.want, runStatus(context.Background(), res), "%v", tt.steps)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Equal(t, RunCanceled, runStatus(ctx, &RunResult{Steps: []*StepResult{{Status: StepError}}}))
}
