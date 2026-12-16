package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/bgrewell/dart/internal/procedure"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A live assertion whose session opening changes nothing it looks at, as
// a console's, can open its session on first use, for the step it is
// evaluated for; one already open is used as it is.
func TestLiveOpen(t *testing.T) {
	h := newSessionHarness(t)
	var got []string
	require.NoError(t, h.reg.AddAssertion(Assertion{
		Name:   "fake.screen",
		Params: []Param{{Name: "session", Type: ParamString}},
		LiveEval: func(ctx context.Context, live LiveContext, p Params) Verdict {
			name, _ := p.String("session", "")
			s, err := live.Open(ctx, name)
			if err != nil {
				return Verdict{Err: err}
			}
			got = append(got, fmt.Sprintf("%s %s", live.Step, s.(*fakeSession).name))
			return Verdict{Passed: true}
		},
		Session: "fake",
	}))
	res, _ := h.run(t, sessionsHead+`steps:
  - { id: a, title: A, action: { type: fake.ok }, assert: [{ type: fake.screen, session: api }] }
  - { id: b, title: B, action: { type: fake.use, session: api }, assert: [{ type: fake.screen, session: api }] }
`, nil, nil)
	require.Equal(t, RunPassed, res.Status, res.Error)
	assert.Equal(t, []string{"a api", "b api"}, got)
	assert.Equal(t, []string{"open api", "use api by b", "close api"}, h.log, "opened once, by the assertion")
	assert.Equal(t, []*SessionResult{{Name: "api", Kind: "fake", Step: "a"}}, res.Sessions)

	h = newSessionHarness(t)
	h.openErr = errors.New("no such node")
	require.NoError(t, h.reg.AddAssertion(Assertion{
		Name:   "fake.screen",
		Params: []Param{{Name: "session", Type: ParamString}},
		LiveEval: func(ctx context.Context, live LiveContext, p Params) Verdict {
			_, err := live.Open(ctx, "api")
			return Verdict{Err: err}
		},
		Session: "fake",
	}))
	res, _ = h.run(t, sessionsHead+`steps:
  - { id: a, title: A, action: { type: fake.ok }, assert: [{ type: fake.screen, session: api }] }
`, nil, nil)
	assert.Equal(t, RunError, res.Status)
	last := res.Steps[0].Assertions[len(res.Steps[0].Assertions)-1]
	assert.Equal(t, "fake.screen", last.Type)
	assert.Equal(t, `opening session "api": no such node`, last.Message)
}

// Pre-flight runs a session type's Preflight on each session a step or
// assertion uses, with its parameters resolved, and what waits for a
// step's output pending; an unused session is not checked.
func TestSessionPreflight(t *testing.T) {
	reg := fakeRegistry(t)
	type call struct {
		p       Params
		pending map[string]bool
	}
	var calls []call
	require.NoError(t, reg.AddSessionKind(SessionKind{
		Name:   "fake",
		Params: []Param{{Name: "node", Type: ParamString}, {Name: "later", Type: ParamString}},
		Open:   func(context.Context, string, Params) (Session, error) { return nil, nil },
		Preflight: func(p Params, pending map[string]bool) []error {
			calls = append(calls, call{p, pending})
			if p["node"] == "bad" {
				return []error{errors.New("node bad cannot")}
			}
			return nil
		},
	}))
	require.NoError(t, reg.AddAction(Action{Name: "fake.use", Session: "fake", Params: []Param{{Name: "session", Type: ParamString}},
		Run: func(context.Context, StepContext, Params) (*Observation, error) { return nil, nil }}))
	require.NoError(t, reg.AddAssertion(Assertion{Name: "fake.look", Session: "fake", Params: []Param{{Name: "session", Type: ParamString}},
		LiveEval: func(context.Context, LiveContext, Params) Verdict { return Verdict{} }}))
	doc := mustParse(t, head+`sessions:
  used: { type: fake, node: "{{input.node}}", later: "{{steps.a.outputs.x}}" }
  looked: { type: fake, node: bad }
  unused: { type: fake, node: bad }
steps:
  - { id: a, title: A, action: { type: fake.use, session: used }, outputs: { x: $.x } }
  - { id: b, title: B, action: { type: fake.ok }, assert: [{ type: fake.look, session: looked }] }
`)
	err := Preflight(doc.Procedure, reg, &Resolver{Inputs: map[string]any{"node": "vm1"}})
	require.Error(t, err)
	assert.Equal(t, `session "looked": node bad cannot`, err.Error())
	require.Len(t, calls, 2)
	assert.Equal(t, call{Params{"node": "vm1"}, map[string]bool{"later": true}}, calls[0])
	assert.Equal(t, call{Params{"node": "bad"}, map[string]bool{}}, calls[1])
}

// A capture.screenshot without a session is of the step's browser
// session, else of the console session its console action runs in.
func TestPlanStepScreenshotSession(t *testing.T) {
	console := &Action{Session: procedure.SessionTypeConsole}
	tests := []struct {
		name string
		ps   PlanStep
		want string
	}{
		{"a browser action", PlanStep{Call: &procedure.Call{Params: map[string]any{}}, Action: &Action{Session: procedure.SessionTypeBrowser}}, "browser"},
		{"a console action", PlanStep{Call: &procedure.Call{Params: map[string]any{"session": "vm"}}, Action: console}, "vm"},
		{"a console action without its session", PlanStep{Call: &procedure.Call{Params: map[string]any{}}, Action: console}, ""},
		{"an HTTP action", PlanStep{Call: &procedure.Call{Params: map[string]any{"session": "api"}}, Action: &Action{Session: procedure.SessionTypeHTTP}}, ""},
		{"no call", PlanStep{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.ps.screenshotSession())
		})
	}
}
