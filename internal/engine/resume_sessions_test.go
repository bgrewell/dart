package engine

import (
	"context"
	"testing"

	"github.com/bgrewell/dart/internal/procedure"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A console session used on both sides of a checkpoint starts afresh as
// a browser one does: by the session its step's console action names,
// and by an assertion or screenshot that reads it without naming it.
func TestSessionsAcrossConsole(t *testing.T) {
	run := func(context.Context, StepContext, Params) (*Observation, error) { return &Observation{}, nil }
	eval := func(*Observation, Params) Verdict { return Verdict{Passed: true} }
	reg := NewRegistry()
	for _, a := range []Action{
		{Name: "cli.run", Run: run},
		{Name: "console.press", Session: procedure.SessionTypeConsole, Params: []Param{{Name: "session", Type: ParamString}}, Run: run},
		{Name: "page.go", Session: procedure.SessionTypeBrowser, Params: []Param{{Name: "session", Type: ParamString}}, Run: run},
		{Name: CheckpointAction, Internal: true, Run: run},
	} {
		require.NoError(t, reg.AddAction(a))
	}
	for _, a := range []Assertion{
		{Name: "console.text", Session: procedure.SessionTypeConsole, Params: []Param{{Name: "session", Type: ParamString}}, Eval: eval},
		{Name: "page.text", Session: procedure.SessionTypeBrowser, Params: []Param{{Name: "session", Type: ParamString}}, Eval: eval},
		{Name: "exit.ok", Eval: eval},
	} {
		require.NoError(t, reg.AddAssertion(a))
	}
	across := func(src string, index int) []string {
		t.Helper()
		plan := &Plan{Procedure: mustParse(t, head+src).Procedure}
		for _, s := range plan.Procedure.Steps {
			plan.Steps = append(plan.Steps, &PlanStep{Step: s})
		}
		return SessionsAcross(plan, index, reg)
	}
	const cp = "  - { id: cp, title: CP, checkpoint: { name: base, nodes: [app] } }\n"

	tests := []struct {
		name, before, after string
		outcomes            string
		want                []string
	}{
		{name: "a console action on both sides",
			before: "  - { id: a, title: A, action: { type: console.press, session: vm } }\n",
			after:  "  - { id: b, title: B, action: { type: console.press, session: vm } }\n",
			want:   []string{"vm"}},
		{name: "two console sessions, one on each side",
			before: "  - { id: a, title: A, action: { type: console.press, session: vm } }\n",
			after:  "  - { id: b, title: B, action: { type: console.press, session: vm2 } }\n"},
		{name: "an unnamed console.text reads its step's session",
			before: "  - { id: a, title: A, action: { type: console.press, session: vm } }\n",
			after:  "  - { id: b, title: B, action: { type: console.press, session: vm2 }, assert: [{ type: console.text }] }\n  - { id: c, title: C, action: { type: cli.run }, assert: [{ type: console.text, session: vm }] }\n",
			want:   []string{"vm"}},
		{name: "an unnamed screenshot of a console step is of its session, not the browser",
			before: "  - { id: a, title: A, action: { type: page.go } }\n",
			after:  "  - { id: b, title: B, action: { type: console.press, session: vm }, capture: { screenshot: shot } }\n"},
		{name: "an unnamed screenshot of a console step, both sides",
			before: "  - { id: a, title: A, action: { type: console.press, session: vm }, capture: { screenshot: one } }\n",
			after:  "  - { id: b, title: B, action: { type: cli.run }, capture: { screenshot: { name: two, session: vm } } }\n",
			want:   []string{"vm"}},
		{name: "an assertion of no session on a console step uses none",
			before: "  - { id: a, title: A, action: { type: cli.run } }\n",
			after:  "  - { id: b, title: B, action: { type: console.press, session: vm }, assert: [{ type: exit.ok }] }\n"},
		{name: "a browser assertion on a console step reads the browser",
			before: "  - { id: a, title: A, action: { type: page.go } }\n",
			after:  "  - { id: b, title: B, action: { type: console.press, session: vm }, assert: [{ type: page.text }] }\n",
			want:   []string{"browser"}},
		{name: "an outcome's assertion is judged after the checkpoint",
			before:   "  - { id: a, title: A, action: { type: console.press, session: vm } }\n",
			after:    "  - { id: b, title: B, action: { type: cli.run } }\n",
			outcomes: "outcomes:\n  ok: { default: true, assert: [{ type: console.text, session: vm }] }\n",
			want:     []string{"vm"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := across(tt.outcomes+"steps:\n"+tt.before+cp+tt.after, 1)
			if len(tt.want) == 0 {
				assert.Empty(t, got)
				return
			}
			assert.Equal(t, tt.want, got)
		})
	}
}
