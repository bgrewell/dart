package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/bgrewell/dart/internal/procedure"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A step whose own browser session fails to open takes no screenshot of
// another session's page: its capture is a warning on the failed step,
// and no other session leaves diagnostics for it.
func TestStepEvidenceOwnSessionFailedToOpen(t *testing.T) {
	h := newPicHarness(t)
	require.NoError(t, h.reg.AddSessionKind(SessionKind{Name: procedure.SessionTypeBrowser,
		Open: func(_ context.Context, name string, _ Params) (Session, error) {
			if name == "ui" {
				return nil, errors.New("connecting to ws://127.0.0.1:1/: connection refused")
			}
			s := &picSession{name: name, h: h}
			h.sessions[name] = s
			return s, nil
		}}))
	require.NoError(t, h.reg.AddAction(Action{Name: "web.goto", Observes: "fake", Session: procedure.SessionTypeBrowser,
		Params: []Param{{Name: "session", Type: ParamString}},
		Run: func(ctx context.Context, step StepContext, p Params) (*Observation, error) {
			name, _ := p.String("session", procedure.DefaultBrowserSession)
			if _, err := step.Session(ctx, name); err != nil {
				return nil, err
			}
			h.log = append(h.log, "goto "+name+" by "+step.StepID)
			return &Observation{Kind: "fake", Browser: &BrowserRecord{Session: name}}, nil
		}}))

	plan, issues := Compile(mustParse(t, head+`sessions:
  ui: { type: browser }
steps:
  - { id: a, title: A, action: { type: web.goto } }
  - { id: g, title: G, action: { type: web.goto, session: ui }, capture: { screenshot: s } }
`), h.reg)
	require.Empty(t, issues)
	var warnings []string
	res := NewExecutor(&Resolver{}, &Redactor{}, h.withSink(), OnEvent(func(e Event) {
		if e.Type == EventStepWarning {
			warnings = append(warnings, e.Step+": "+e.Message)
		}
	})).Run(context.Background(), plan)

	g := res.Steps[1]
	assert.Equal(t, StepError, g.Status)
	assert.Contains(t, g.Error, `opening session "ui"`)
	assert.Equal(t, []string{"g: capture.screenshot s: session ui has no page: it failed to open"}, warnings)
	assert.Empty(t, g.Evidence, "nothing of the default session's page")
	assert.Equal(t, []string{
		"goto browser by a",
		"ended browser step=a status=passed used=true stem=a sink=true",
		"ended browser step=g status=error used=false stem=g sink=true",
	}, h.log, "no screenshot is taken, and the default session is not counted as used by g")
	assert.Empty(t, h.sink.files["screenshots/g-s.png"])
}

// The session a step runs in: the one its browser action or playwright
// script names, else the default browser session; none for an action
// that runs in no browser session.
func TestPlanStepBrowserSession(t *testing.T) {
	browserAction := &Action{Session: procedure.SessionTypeBrowser}
	tests := []struct {
		name string
		ps   PlanStep
		want string
	}{
		{"named", PlanStep{Call: &procedure.Call{Params: map[string]any{"session": "ui"}}, Action: browserAction}, "ui"},
		{"default", PlanStep{Call: &procedure.Call{Params: map[string]any{}}, Action: browserAction}, "browser"},
		{"a playwright script", PlanStep{Call: &procedure.Call{Type: PlaywrightAction, Params: map[string]any{"session": "ui"}}}, "ui"},
		{"an HTTP action", PlanStep{Call: &procedure.Call{Params: map[string]any{"session": "api"}}, Action: &Action{Session: procedure.SessionTypeHTTP}}, ""},
		{"no session", PlanStep{Call: &procedure.Call{Params: map[string]any{}}, Action: &Action{}}, ""},
		{"no call", PlanStep{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.ps.browserSession())
		})
	}
}
