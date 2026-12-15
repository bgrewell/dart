package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeSession records that it was closed.
type fakeSession struct {
	name     string
	params   Params
	closed   int
	closeErr error
	log      *[]string
}

func (s *fakeSession) Close() error {
	s.closed++
	*s.log = append(*s.log, "close "+s.name)
	return s.closeErr
}

// sessionHarness is a registry with a fake session type and actions that
// use it, and a log of what happened, in order.
type sessionHarness struct {
	reg      *Registry
	log      []string
	opened   map[string]*fakeSession
	openErr  error
	closeErr error
	cancel   context.CancelFunc
}

func newSessionHarness(t *testing.T) *sessionHarness {
	h := &sessionHarness{reg: fakeRegistry(t), opened: map[string]*fakeSession{}}
	require.NoError(t, h.reg.AddSessionKind(SessionKind{
		Name:   "fake",
		Params: []Param{{Name: "token", Type: ParamString}},
		Open: func(_ context.Context, name string, p Params) (Session, error) {
			if h.openErr != nil {
				return nil, h.openErr
			}
			s := &fakeSession{name: name, params: p, closeErr: h.closeErr, log: &h.log}
			h.opened[name] = s
			h.log = append(h.log, "open "+name)
			return s, nil
		},
	}))
	use := func(_ context.Context, step StepContext, p Params) (*Observation, error) {
		name, _ := p.String("session", "")
		s, err := step.Session(context.Background(), name)
		if err != nil {
			return nil, err
		}
		h.log = append(h.log, "use "+name+" by "+step.StepID)
		_ = s
		return &Observation{Kind: "fake", CLI: &CLIRecord{}}, nil
	}
	require.NoError(t, h.reg.AddAction(Action{Name: "fake.use", Observes: "fake", Session: "fake",
		Params: []Param{{Name: "session", Type: ParamString}}, Run: use}))
	require.NoError(t, h.reg.AddAction(Action{Name: "fake.boom", Run: func(context.Context, StepContext, Params) (*Observation, error) {
		panic("kaboom")
	}}))
	require.NoError(t, h.reg.AddAction(Action{Name: "fake.cancel", Run: func(context.Context, StepContext, Params) (*Observation, error) {
		h.cancel()
		return nil, context.Canceled
	}}))
	return h
}

func (h *sessionHarness) run(t *testing.T, src string, env *fakeEnv, r *Resolver) (*RunResult, []Event) {
	t.Helper()
	plan, issues := Compile(mustParse(t, src), h.reg)
	require.Empty(t, issues)
	if r == nil {
		r = &Resolver{}
	}
	var events []Event
	opts := []ExecutorOption{OnEvent(func(e Event) {
		events = append(events, e)
		if strings.HasPrefix(string(e.Type), "environment.cleanup.started") {
			h.log = append(h.log, "environment cleanup")
		}
	})}
	if env != nil {
		opts = append(opts, WithEnvironment(env))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.cancel = cancel
	return NewExecutor(r, &Redactor{}, opts...).Run(ctx, plan), events
}

const sessionsHead = head + `sessions:
  api: { type: fake }
  other: { type: fake }
`

// A session opens on first use, once, and closes after the last step,
// before the environment is cleaned up.
func TestSessionsOpenLazilyAndCloseBeforeCleanup(t *testing.T) {
	h := newSessionHarness(t)
	res, events := h.run(t, sessionsHead+`steps:
  - { id: a, title: A, action: { type: fake.ok } }
  - { id: b, title: B, action: { type: fake.use, session: api } }
  - { id: c, title: C, action: { type: fake.use, session: api } }
`, &fakeEnv{}, nil)
	assert.Equal(t, RunPassed, res.Status)
	assert.Equal(t, []string{"open api", "use api by b", "use api by c", "close api", "environment cleanup"}, h.log)
	assert.Equal(t, 1, h.opened["api"].closed)
	assert.NotContains(t, h.opened, "other", "a session no step uses is never opened")
	assert.Equal(t, []*SessionResult{{Name: "api", Kind: "fake", Step: "b"}}, res.Sessions)

	var got []string
	for _, e := range events {
		if e.Session != "" {
			got = append(got, string(e.Type)+" "+e.Session+" "+e.Step+" "+e.Status)
			assert.Equal(t, map[string]any{"kind": "fake"}, e.Value)
		}
	}
	assert.Equal(t, []string{"session.opened api b open", "session.closed api  closed"}, got)
}

// Sessions close however the run ends.
func TestSessionsCloseOnEveryEnding(t *testing.T) {
	use := "  - { id: a, title: A, action: { type: fake.use, session: api } }\n"
	tests := []struct {
		name   string
		steps  string
		status RunStatus
	}{
		{"passed", use, RunPassed},
		{"a later step errors", use + "  - { id: b, title: B, action: { type: fake.fail, msg: no } }\n", RunError},
		{"a later step fails", use + "  - { id: b, title: B, action: { type: fake.ok, code: 3 } }\n", RunFailed},
		{"a later step panics", use + "  - { id: b, title: B, action: { type: fake.boom } }\n", RunError},
		{"the run is canceled", use + "  - { id: b, title: B, action: { type: fake.cancel } }\n  - { id: c, title: C, action: { type: fake.use, session: other } }\n", RunCanceled},
		{"an outcome is reached", use, RunPassed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newSessionHarness(t)
			src := sessionsHead + "steps:\n" + tt.steps
			if tt.name == "an outcome is reached" {
				src = sessionsHead + `outcomes:
  ok: { default: true }
  stop: { assert: [{ type: fake.check, pass: true }], then: [{ id: t, title: T, action: { type: fake.use, session: other } }] }
steps:
  - { id: a, title: A, action: { type: fake.use, session: api } }
  - { id: d, title: D, action: { type: fake.ok }, decide: [stop], assert: [{ type: fake.check, pass: false }] }
`
			}
			res, _ := h.run(t, src, &fakeEnv{}, nil)
			assert.Equal(t, tt.status, res.Status)
			for name, s := range h.opened {
				assert.Equal(t, 1, s.closed, "session %s closed exactly once", name)
			}
			require.NotEmpty(t, h.log)
			assert.Equal(t, "environment cleanup", h.log[len(h.log)-1], "sessions close before the environment is cleaned up")
			assert.NotEmpty(t, res.Sessions)
		})
	}
}

// Sessions close in the reverse of the order they opened, and a session
// that fails to close is reported without changing the run's status.
func TestSessionsCloseInReverseAndReportCloseErrors(t *testing.T) {
	h := newSessionHarness(t)
	h.closeErr = errors.New("still busy with s3cret")
	r := &Resolver{Secrets: &Secrets{File: map[string]string{"pw": "s3cret"}}}
	r.Redactor = &Redactor{}
	r.Redactor.Add("s3cret")
	plan, issues := Compile(mustParse(t, sessionsHead+`steps:
  - { id: a, title: A, action: { type: fake.use, session: api } }
  - { id: b, title: B, action: { type: fake.use, session: other } }
`), h.reg)
	require.Empty(t, issues)
	var closed []Event
	res := NewExecutor(r, r.Redactor, OnEvent(func(e Event) {
		if e.Type == EventSessionClosed {
			closed = append(closed, e)
		}
	})).Run(context.Background(), plan)
	assert.Equal(t, RunPassed, res.Status)
	assert.Equal(t, []string{"open api", "use api by a", "open other", "use other by b", "close other", "close api"}, h.log)
	require.Len(t, closed, 2)
	assert.Equal(t, "error", closed[0].Status)
	assert.Equal(t, "still busy with ***", closed[0].Message)
	assert.Equal(t, "still busy with ***", res.Sessions[0].Error)
}

// A session that fails to open fails the step that needed it, and is
// tried again by the next step that needs it.
func TestSessionOpenFailureIsAStepError(t *testing.T) {
	h := newSessionHarness(t)
	h.openErr = errors.New("no route")
	res, events := h.run(t, sessionsHead+`steps:
  - { id: a, title: A, action: { type: fake.use, session: api } }
`, nil, nil)
	assert.Equal(t, RunError, res.Status)
	assert.Equal(t, `opening session "api": no route`, res.Steps[0].Error)
	assert.Empty(t, res.Sessions)
	for _, e := range events {
		assert.Empty(t, e.Session, "no session event for a session that never opened")
	}
}

// A session's parameters are resolved when it opens, from inputs, env and
// secrets, and secrets in them are redacted from what the run reports.
func TestSessionParamsResolveWhenOpened(t *testing.T) {
	h := newSessionHarness(t)
	r := &Resolver{Inputs: map[string]any{"who": "admin"}, Env: map[string]string{"site": "lab"},
		Secrets: &Secrets{File: map[string]string{"tok": "t0ken"}}}
	res, _ := h.run(t, head+`sessions:
  api: { type: fake, token: "{{input.who}}@{{env.site}}:{{secret.tok}}" }
steps:
  - { id: a, title: A, action: { type: fake.use, session: api } }
`, nil, r)
	assert.Equal(t, RunPassed, res.Status)
	assert.Equal(t, "admin@lab:t0ken", h.opened["api"].params["token"])
	assert.Equal(t, []string{"tok"}, r.SecretNames())
}

// The default HTTP session needs no declaration, and is not added when
// this build has no http session type.
func TestCompileSessions(t *testing.T) {
	h := newSessionHarness(t)
	plan, issues := Compile(mustParse(t, sessionsHead+"steps:\n  - { id: a, title: A, action: { type: fake.ok } }\n"), h.reg)
	require.Empty(t, issues)
	assert.Len(t, plan.Sessions, 2)
	assert.NotContains(t, plan.Sessions, "http")

	require.NoError(t, h.reg.AddSessionKind(SessionKind{Name: "http", Open: func(context.Context, string, Params) (Session, error) { return nil, nil }}))
	plan, issues = Compile(mustParse(t, sessionsHead+"steps:\n  - { id: a, title: A, action: { type: fake.ok } }\n"), h.reg)
	require.Empty(t, issues)
	require.Contains(t, plan.Sessions, "http")
	assert.Equal(t, "http", plan.Sessions["http"].Kind.Name)

	_, issues = Compile(mustParse(t, head+"sessions:\n  ui: { type: browser }\nsteps:\n  - { id: a, title: A, action: { type: fake.ok } }\n"), h.reg)
	require.Len(t, issues, 1)
	assert.Contains(t, issues[0].Message, `session "ui": session type browser is not available in this build`)
}

func TestRegistrySessionKinds(t *testing.T) {
	h := newSessionHarness(t)
	assert.Error(t, h.reg.AddSessionKind(SessionKind{Name: "fake", Open: func(context.Context, string, Params) (Session, error) { return nil, nil }}), "duplicate")
	assert.Error(t, h.reg.AddSessionKind(SessionKind{Name: "x"}), "no Open")
	assert.Equal(t, []string{"fake"}, h.reg.SessionTypes())
	assert.Equal(t, "fake", h.reg.ActionSession("fake.use"))
	assert.Equal(t, "", h.reg.ActionSession("fake.ok"))
	check, ok := h.reg.SessionType("fake")
	require.True(t, ok)
	assert.Len(t, check(map[string]any{"nope": 1}), 1)
	_, ok = h.reg.SessionType("browser")
	assert.False(t, ok)
}

// A closed session set refuses to open more.
func TestSessionSetRefusesAfterClose(t *testing.T) {
	h := newSessionHarness(t)
	kind, _ := h.reg.LookupSessionKind("fake")
	set := newSessionSet(map[string]*PlanSession{"api": {Name: "api", Kind: kind}}, &Resolver{}, &Redactor{}, func(Event) {})
	assert.Empty(t, set.closeAll())
	_, err := set.get(context.Background(), "a", "api")
	assert.ErrorContains(t, err, "closed")
	_, err = newSessionSet(nil, &Resolver{}, &Redactor{}, func(Event) {}).get(context.Background(), "a", "nope")
	assert.ErrorContains(t, err, "not declared")
	assert.ErrorContains(t, closeSession(nil), "missing")
}
