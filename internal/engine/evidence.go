package engine

import (
	"context"
	"fmt"
	"sort"

	"github.com/bgrewell/dart/internal/procedure"
)

// The kinds of evidence a step can leave in the run record.
const (
	// EvidenceScreenshot is a PNG of a browser page.
	EvidenceScreenshot = "screenshot"
	// EvidenceDOM is a page's HTML, as the browser had it.
	EvidenceDOM = "dom"
	// EvidenceScreen is the text of a console's screen.
	EvidenceScreen = "screen"
)

// EventStepWarning is something a person should know about a step that
// does not change how it ended, such as a secret typed into a field that
// shows it.
const EventStepWarning EventType = "step.warning"

// Capture is a registered capture type, such as capture.screenshot: what
// a step records beside its result, checked as an action's parameters
// are.
type Capture struct {
	Name   string
	Params []Param
	// Check adds static checks of literal parameter values; optional.
	Check func(Params) []Problem
}

// AddCapture registers a capture type.
func (r *Registry) AddCapture(c Capture) error {
	if c.Name == "" {
		return fmt.Errorf("capture type %q needs a name", c.Name)
	}
	if r.captures == nil {
		r.captures = map[string]*Capture{}
	}
	if _, dup := r.captures[c.Name]; dup {
		return fmt.Errorf("capture type %q is already registered", c.Name)
	}
	r.captures[c.Name] = &c
	return nil
}

// Capture implements procedure.CaptureCatalog.
func (r *Registry) Capture(name string) (procedure.ParamCheck, bool) {
	c, ok := r.captures[name]
	if !ok {
		return nil, false
	}
	return func(p map[string]any) []Problem { return checkParams(c.Params, c.Check, p) }, true
}

// EvidenceSink stores a step's evidence in the run record.
type EvidenceSink interface {
	// AddEvidence stores data at path, a record path such as
	// screenshots/<step>-<name>.png, as evidence of kind, and returns the
	// path written: another, numbered, when path is taken. Text kinds
	// are redacted; a picture cannot be, and is marked so.
	AddEvidence(path string, data []byte, kind string) (string, error)
}

// StepEvidence is a file of evidence a step left, as its result lists it.
type StepEvidence struct {
	// Kind is screenshot, dom or screen.
	Kind string `json:"kind"`
	// Name is the capture.screenshot's name, or failure or page for
	// DART's browser and console diagnostics.
	Name string `json:"name"`
	// Path is the file's place in the run record.
	Path    string `json:"path"`
	Session string `json:"session,omitempty"`
	// URL and Title are the page's when the evidence was taken.
	URL   string `json:"url,omitempty"`
	Title string `json:"title,omitempty"`
}

// ScreenshotRequest is what a capture.screenshot asks of a session.
type ScreenshotRequest struct {
	// FullPage takes the whole scrollable page, not only the viewport.
	FullPage bool
	// Target, when set, takes one element: a browser target.
	Target map[string]any
}

// Shot is a screenshot a session took, and the page it was of.
type Shot struct {
	PNG        []byte
	URL, Title string
}

// ScreenshotSession is a session that can take screenshots of its page,
// as a browser session can.
type ScreenshotSession interface {
	Session
	Screenshot(ctx context.Context, req ScreenshotRequest) (*Shot, error)
}

// StepEnd is what a run tells its open sessions when a step has ended.
type StepEnd struct {
	Step   string
	Status StepStatus
	// Used says the step used the session: its action ran in it, or an
	// assertion or capture looked at it.
	Used bool
	// Stem begins the names of the files the session stores for the
	// step: the step's id, or with several sessions used, the id and the
	// session's name.
	Stem string
	// Evidence stores them; nil when the run keeps no record.
	Evidence EvidenceSink
}

// StepWatcher is a session told of the end of each step while it is
// open, so that it can record evidence of it, such as a failing page.
type StepWatcher interface {
	Session
	StepEnded(ctx context.Context, end StepEnd) ([]StepEvidence, error)
}

// WithEvidence gives each step somewhere to store its evidence:
// screenshots and DOM snapshots.
func WithEvidence(f func(stepID string) EvidenceSink) ExecutorOption {
	return func(e *Executor) { e.evidence = f }
}

// stepEvidence takes a step's evidence once it has ended, before its end
// is reported: its capture.screenshot, then whatever the sessions open
// record of it. A screenshot that cannot be taken makes a passing step
// an error, as a capture that fails must not pass unseen; any other
// trouble is a warning.
func (e *Executor) stepEvidence(ctx context.Context, ps *PlanStep, sr *StepResult, obs *Observation) {
	if e.sessions == nil || ctx.Err() != nil {
		return
	}
	defer func() {
		if p := recover(); p != nil {
			e.warn(ps.Step.ID, fmt.Sprintf("internal error recording the step's evidence: %v", p))
		}
	}()
	var sink EvidenceSink
	if e.evidence != nil {
		sink = e.evidence(ps.Step.ID)
	}
	if c := ps.Step.Capture; c != nil && c.Screenshot != nil && sink != nil {
		if err := e.screenshot(ctx, ps, sr, obs, sink); err != nil {
			msg := e.redactor.String(fmt.Sprintf("capture.screenshot %s: %v", c.Screenshot.Name, err))
			if sr.Status == StepPassed {
				sr.Status, sr.Error = StepError, msg
			} else {
				e.warn(ps.Step.ID, msg)
			}
		}
	}
	used := e.sessions.usedBy(ps.Step.ID)
	for _, name := range e.sessions.openNames() {
		sess, ok := e.sessions.peek(name)
		if !ok {
			continue
		}
		w, ok := sess.(StepWatcher)
		if !ok {
			continue
		}
		end := StepEnd{Step: ps.Step.ID, Status: sr.Status, Evidence: sink, Stem: ps.Step.ID}
		if i := indexOf(used, name); i >= 0 {
			end.Used = true
			if i > 0 {
				end.Stem = ps.Step.ID + "-" + name
			}
		}
		got, err := w.StepEnded(ctx, end)
		for _, ev := range got {
			ev.URL, ev.Title = e.redactor.String(ev.URL), e.redactor.String(ev.Title)
			sr.Evidence = append(sr.Evidence, ev)
		}
		if err != nil {
			e.warn(ps.Step.ID, e.redactor.String(fmt.Sprintf("session %s: %v", name, err)))
		}
	}
}

// screenshot takes a step's capture.screenshot, of the session it names,
// else of the step's own browser or console session, the one its action
// or script names or the default browser one, whether or not it opened,
// else of the default browser one.
func (e *Executor) screenshot(ctx context.Context, ps *PlanStep, sr *StepResult, obs *Observation, sink EvidenceSink) error {
	shot := ps.Step.Capture.Screenshot
	params, err := e.resolver.ResolveParams(shot.Call.Params)
	if err != nil {
		return fmt.Errorf("resolving its parameters: %w", err)
	}
	own := ps.screenshotSession()
	name := own
	switch {
	case name != "":
	case obs != nil && obs.Browser != nil && obs.Browser.Session != "":
		name = obs.Browser.Session
	default:
		name = procedure.DefaultBrowserSession
	}
	if name, err = params.String(procedure.SessionParam, name); err != nil {
		return err
	}
	req := ScreenshotRequest{}
	if req.FullPage, err = params.Bool("full_page", false); err != nil {
		return err
	}
	if t, ok := params["target"]; ok {
		m, ok := t.(map[string]any)
		if !ok {
			return fmt.Errorf("target must be a mapping, such as {role: button, name: Save}")
		}
		req.Target = m
	}
	sess, ok := e.sessions.peek(name)
	if !ok {
		if name == own {
			// The step's own session: the step opened it, or failed to.
			// No other session's page stands in for it
			if ps.browserSession() == "" {
				return fmt.Errorf("session %s has no screen: it failed to open", name)
			}
			return fmt.Errorf("session %s has no page: it failed to open", name)
		}
		return fmt.Errorf("session %s has no page yet: no step has used it", name)
	}
	ss, ok := sess.(ScreenshotSession)
	if !ok {
		return fmt.Errorf("session %s cannot take screenshots", name)
	}
	e.sessions.touch(ps.Step.ID, name)
	got, err := ss.Screenshot(ctx, req)
	if err != nil {
		return err
	}
	path, err := sink.AddEvidence(procedure.ScreenshotFile(ps.Step.ID, shot.Name), got.PNG, EvidenceScreenshot)
	if err != nil {
		return err
	}
	sr.Evidence = append(sr.Evidence, StepEvidence{Kind: EvidenceScreenshot, Name: shot.Name, Path: path, Session: name,
		URL: e.redactor.String(got.URL), Title: e.redactor.String(got.Title)})
	return nil
}

// warn reports a step's warning as an event.
func (e *Executor) warn(step, msg string) {
	e.emit(Event{Type: EventStepWarning, Step: step, Status: "warning", Message: e.redactor.String(msg)})
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

// touch notes that step used the session called name.
func (s *sessionSet) touch(step, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noteUse(step, name)
}

// usedBy returns the sessions step used, in the order it first used
// them.
func (s *sessionSet) usedBy(step string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.used[step]...)
}

// openNames returns the names of the open sessions, sorted.
func (s *sessionSet) openNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.open))
	for name := range s.open {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// browserSession is the browser session the step's action or playwright
// script runs in: the one it names, else the default browser session; ""
// when it runs in none.
func (ps *PlanStep) browserSession() string {
	if ps.Call == nil {
		return ""
	}
	if ps.Call.Type != PlaywrightAction && (ps.Action == nil || ps.Action.Session != procedure.SessionTypeBrowser) {
		return ""
	}
	if name, ok := ps.Call.Params[procedure.SessionParam].(string); ok && name != "" {
		return name
	}
	return procedure.DefaultBrowserSession
}

// screenshotSession is the session a step's capture.screenshot is of
// when it names none: its browser session, else the console session its
// console action runs in; "" when it runs in neither.
func (ps *PlanStep) screenshotSession() string {
	if name := ps.browserSession(); name != "" {
		return name
	}
	if ps.Call == nil || ps.Action == nil || ps.Action.Session != procedure.SessionTypeConsole {
		return ""
	}
	name, _ := ps.Call.Params[procedure.SessionParam].(string)
	return name
}
