package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// picSession is a session that takes screenshots and watches steps end.
type picSession struct {
	name    string
	h       *picHarness
	shotErr error
}

func (s *picSession) Close() error { return nil }

func (s *picSession) Screenshot(_ context.Context, req ScreenshotRequest) (*Shot, error) {
	s.h.log = append(s.h.log, fmt.Sprintf("shot %s full=%t target=%v", s.name, req.FullPage, req.Target))
	if s.shotErr != nil {
		return nil, s.shotErr
	}
	return &Shot{PNG: []byte("png of " + s.name), URL: "http://app/?token=s3cret", Title: "Page"}, nil
}

func (s *picSession) StepEnded(_ context.Context, end StepEnd) ([]StepEvidence, error) {
	s.h.log = append(s.h.log, fmt.Sprintf("ended %s step=%s status=%s used=%t stem=%s sink=%t", s.name, end.Step, end.Status, end.Used, end.Stem, end.Evidence != nil))
	if !end.Used || end.Evidence == nil {
		return nil, s.h.watchErr
	}
	path, err := end.Evidence.AddEvidence("browser/"+end.Stem+"-dom.html", []byte("<html>"), EvidenceDOM)
	if err != nil {
		return nil, err
	}
	return []StepEvidence{{Kind: EvidenceDOM, Name: "page", Path: path, Session: s.name, URL: "http://app/s3cret"}}, s.h.watchErr
}

// memSink keeps evidence in memory.
type memSink struct {
	files map[string]string
	kinds map[string]string
}

func (m *memSink) AddEvidence(path string, data []byte, kind string) (string, error) {
	if _, taken := m.files[path]; taken {
		path += ".2"
	}
	m.files[path], m.kinds[path] = string(data), kind
	return path, nil
}

type picHarness struct {
	reg      *Registry
	log      []string
	sessions map[string]*picSession
	sink     *memSink
	watchErr error
}

func newPicHarness(t *testing.T) *picHarness {
	h := &picHarness{reg: fakeRegistry(t), sessions: map[string]*picSession{}, sink: &memSink{files: map[string]string{}, kinds: map[string]string{}}}
	require.NoError(t, h.reg.AddSessionKind(SessionKind{Name: "pic",
		Open: func(_ context.Context, name string, _ Params) (Session, error) {
			s := &picSession{name: name, h: h}
			h.sessions[name] = s
			return s, nil
		}}))
	require.NoError(t, h.reg.AddAction(Action{Name: "pic.use", Observes: "fake", Session: "pic",
		Params: []Param{{Name: "session", Type: ParamString}, {Name: "warn", Type: ParamString}, {Name: "fail", Type: ParamBool}},
		Run: func(ctx context.Context, step StepContext, p Params) (*Observation, error) {
			name, _ := p.String("session", "")
			if _, err := step.Session(ctx, name); err != nil {
				return nil, err
			}
			h.log = append(h.log, "use "+name+" by "+step.StepID)
			obs := &Observation{Kind: "fake", Browser: &BrowserRecord{Session: name}}
			if w, _ := p.String("warn", ""); w != "" {
				obs.Warnings = append(obs.Warnings, w)
			}
			if fail, _ := p.Bool("fail", false); fail {
				return obs, errors.New("the action failed")
			}
			return obs, nil
		}}))
	require.NoError(t, h.reg.AddAssertion(Assertion{Name: "pic.look", Params: []Param{{Name: "session", Type: ParamString}},
		LiveEval: func(_ context.Context, live LiveContext, p Params) Verdict {
			name, _ := p.String("session", "")
			_, open := live.Session(name)
			h.log = append(h.log, fmt.Sprintf("look %s open=%t", name, open))
			return Verdict{Passed: true, Expected: "page", Actual: "page"}
		}}))
	require.NoError(t, h.reg.AddCapture(Capture{Name: "capture.screenshot",
		Params: []Param{{Name: "full_page", Type: ParamBool}, {Name: "target", Type: ParamAny}, {Name: "session", Type: ParamString}}}))
	return h
}

func (h *picHarness) run(t *testing.T, src string, opts ...ExecutorOption) (*RunResult, []Event) {
	t.Helper()
	plan, issues := Compile(mustParse(t, head+`sessions:
  ui: { type: pic }
  side: { type: pic }
`+src), h.reg)
	require.Empty(t, issues)
	var events []Event
	opts = append(opts, OnEvent(func(e Event) { events = append(events, e) }))
	red := &Redactor{}
	red.Add("s3cret")
	return NewExecutor(&Resolver{}, red, opts...).Run(context.Background(), plan), events
}

func (h *picHarness) withSink() ExecutorOption {
	return WithEvidence(func(string) EvidenceSink { return h.sink })
}

// A step's screenshot is taken after its action and assertions, of the
// session it names, else the step's own; then every open session that
// watches steps hears the step end, and the first session the step used
// names its files by the step alone.
func TestStepEvidence(t *testing.T) {
	h := newPicHarness(t)
	res, _ := h.run(t, `steps:
  - id: a
    title: A
    action: { type: pic.use, session: ui }
    assert: [{ type: pic.look, session: ui }]
    capture: { screenshot: home }
  - id: b
    title: B
    action: { type: pic.use, session: side }
    assert: [{ type: pic.look, session: ui }]
    capture: { screenshot: { name: list, session: ui, full_page: true, target: { role: table } } }
  - { id: c, title: C, action: { type: fake.ok } }
`, h.withSink())
	require.Equal(t, RunPassed, res.Status, res.Error)
	assert.Equal(t, []string{
		"use ui by a",
		"look ui open=true",
		"shot ui full=false target=map[]",
		"ended ui step=a status=passed used=true stem=a sink=true",
		"use side by b",
		"look ui open=true",
		"shot ui full=true target=map[role:table]",
		"ended side step=b status=passed used=true stem=b sink=true",
		"ended ui step=b status=passed used=true stem=b-ui sink=true",
		"ended side step=c status=passed used=false stem=c sink=true",
		"ended ui step=c status=passed used=false stem=c sink=true",
	}, h.log)
	assert.Equal(t, "png of ui", h.sink.files["screenshots/a-home.png"])
	assert.Equal(t, EvidenceScreenshot, h.sink.kinds["screenshots/a-home.png"])
	assert.Equal(t, []StepEvidence{
		{Kind: EvidenceScreenshot, Name: "home", Path: "screenshots/a-home.png", Session: "ui", URL: "http://app/?token=***", Title: "Page"},
		{Kind: EvidenceDOM, Name: "page", Path: "browser/a-dom.html", Session: "ui", URL: "http://app/***"},
	}, res.Steps[0].Evidence, "the evidence is listed, its URLs redacted")
	assert.Equal(t, []StepEvidence{
		{Kind: EvidenceScreenshot, Name: "list", Path: "screenshots/b-list.png", Session: "ui", URL: "http://app/?token=***", Title: "Page"},
		{Kind: EvidenceDOM, Name: "page", Path: "browser/b-dom.html", Session: "side", URL: "http://app/***"},
		{Kind: EvidenceDOM, Name: "page", Path: "browser/b-ui-dom.html", Session: "ui", URL: "http://app/***"},
	}, res.Steps[1].Evidence)
	assert.Empty(t, res.Steps[2].Evidence)
}

// A screenshot that cannot be taken is an error on a step that passed,
// and a warning on one that had already failed; a session's trouble with
// its evidence is a warning.
func TestStepEvidenceFailures(t *testing.T) {
	tests := []struct {
		name       string
		src        string
		setup      func(h *picHarness)
		status     StepStatus
		stepErr    string
		warnings   []string
		wantShotOf string
	}{
		{
			name: "a session no step used has no page",
			src: `steps:
  - { id: a, title: A, action: { type: pic.use, session: ui }, capture: { screenshot: { name: x, session: side } } }
`,
			status:  StepError,
			stepErr: "capture.screenshot x: session side has no page yet: no step has used it",
		},
		{
			name: "a screenshot fails on a passing step",
			src: `steps:
  - { id: a, title: A, action: { type: pic.use, session: ui }, capture: { screenshot: x } }
`,
			setup:   func(h *picHarness) { h.sessions["ui"].shotErr = errors.New("page crashed at s3cret") },
			status:  StepError,
			stepErr: "capture.screenshot x: page crashed at ***",
		},
		{
			name: "a screenshot fails on a failing step",
			src: `steps:
  - { id: a, title: A, action: { type: pic.use, session: ui, fail: true }, capture: { screenshot: x } }
`,
			setup:    func(h *picHarness) { h.sessions["ui"].shotErr = errors.New("page crashed") },
			status:   StepError,
			stepErr:  "the action failed",
			warnings: []string{"capture.screenshot x: page crashed"},
		},
		{
			name: "a session's trouble",
			src: `steps:
  - { id: a, title: A, action: { type: pic.use, session: ui } }
`,
			setup:    func(h *picHarness) { h.watchErr = errors.New("no console for s3cret") },
			status:   StepPassed,
			warnings: []string{"session ui: no console for ***"},
		},
		{
			name: "an action's warnings",
			src: `steps:
  - { id: a, title: A, action: { type: pic.use, session: ui, warn: "typed s3cret where it shows" } }
`,
			status:   StepPassed,
			warnings: []string{"typed *** where it shows"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newPicHarness(t)
			opts := []ExecutorOption{h.withSink()}
			if tt.setup != nil {
				// Sessions open as the run goes: set them up when opened
				orig, _ := h.reg.LookupSessionKind("pic")
				open := orig.Open
				orig.Open = func(ctx context.Context, name string, p Params) (Session, error) {
					s, err := open(ctx, name, p)
					tt.setup(h)
					return s, err
				}
			}
			res, events := h.run(t, tt.src, opts...)
			assert.Equal(t, tt.status, res.Steps[0].Status)
			assert.Equal(t, tt.stepErr, res.Steps[0].Error)
			var warnings []string
			for _, e := range events {
				if e.Type == EventStepWarning {
					assert.Equal(t, "a", e.Step)
					warnings = append(warnings, e.Message)
				}
			}
			assert.Equal(t, tt.warnings, warnings)
		})
	}
}

// Without a record there is nowhere to keep a screenshot: none is taken,
// and sessions hear the step end without a sink. A canceled run takes no
// evidence.
func TestStepEvidenceWithoutARecord(t *testing.T) {
	h := newPicHarness(t)
	res, _ := h.run(t, `steps:
  - { id: a, title: A, action: { type: pic.use, session: ui }, capture: { screenshot: x } }
`)
	assert.Equal(t, RunPassed, res.Status)
	assert.Equal(t, []string{"use ui by a", "ended ui step=a status=passed used=true stem=a sink=false"}, h.log)

	h = newPicHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	require.NoError(t, h.reg.AddAction(Action{Name: "pic.cancel", Run: func(context.Context, StepContext, Params) (*Observation, error) {
		cancel()
		return nil, context.Canceled
	}}))
	plan, issues := Compile(mustParse(t, head+`sessions:
  ui: { type: pic }
steps:
  - { id: a, title: A, action: { type: pic.use, session: ui } }
  - { id: b, title: B, action: { type: pic.cancel }, capture: { screenshot: x } }
`), h.reg)
	require.Empty(t, issues)
	NewExecutor(&Resolver{}, &Redactor{}, h.withSink()).Run(ctx, plan)
	assert.Equal(t, []string{"use ui by a", "ended ui step=a status=passed used=true stem=a sink=true"}, h.log)
}

// An action learns whether a value holds a secret.
func TestStepContextSensitive(t *testing.T) {
	reg := fakeRegistry(t)
	var got []bool
	require.NoError(t, reg.AddAction(Action{Name: "fake.peek", Params: []Param{{Name: "v", Type: ParamString}},
		Run: func(_ context.Context, step StepContext, p Params) (*Observation, error) {
			v, _ := p.String("v", "")
			got = append(got, step.Sensitive(v))
			return &Observation{}, nil
		}}))
	plan, issues := Compile(mustParse(t, head+`steps:
  - { id: a, title: A, action: { type: fake.peek, v: "pre-s3cret-post" } }
  - { id: b, title: B, action: { type: fake.peek, v: "plain" } }
  - { id: c, title: C, action: { type: fake.peek, v: "" } }
`), reg)
	require.Empty(t, issues)
	red := &Redactor{}
	red.Add("s3cret")
	NewExecutor(&Resolver{}, red).Run(context.Background(), plan)
	assert.Equal(t, []bool{true, false, false}, got)
}

// Capture types are registered once, and checked as an action's
// parameters are.
func TestRegistryCaptures(t *testing.T) {
	reg := NewRegistry()
	_, known := reg.Capture("capture.screenshot")
	assert.False(t, known)
	assert.Error(t, reg.AddCapture(Capture{}))
	require.NoError(t, reg.AddCapture(Capture{Name: "capture.screenshot", Params: []Param{{Name: "full_page", Type: ParamBool}}}))
	assert.Error(t, reg.AddCapture(Capture{Name: "capture.screenshot"}))
	check, known := reg.Capture("capture.screenshot")
	require.True(t, known)
	assert.Empty(t, check(map[string]any{"full_page": true}))
	assert.NotEmpty(t, check(map[string]any{"zoom": 2}))
}
