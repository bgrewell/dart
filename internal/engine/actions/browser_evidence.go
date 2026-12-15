package actions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/browser"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/procedure"
)

// The modes of a browser session's diagnostics and trace.
const (
	EvidenceOnFailure = "on_failure"
	EvidenceAlways    = "always"
	EvidenceNever     = "never"
)

var (
	evidenceModes = []string{EvidenceOnFailure, EvidenceAlways, EvidenceNever}
	colorSchemes  = []string{"light", "dark"}
)

// evidenceTimeout bounds taking a step's diagnostics, so that a page that
// hangs cannot hold the run.
const evidenceTimeout = 15 * time.Second

// BrowserFiles is implemented by a BrowserDriver whose helper makes
// files, screenshots, DOM snapshots and traces, that DART takes into the
// run record; *browser.Driver implements it.
type BrowserFiles interface {
	// TakeFile opens a file the helper made; closing it removes it.
	TakeFile(path string) (io.ReadCloser, error)
}

// BrowserEvidence is implemented by a BrowserDriver that keeps the run's
// browser evidence for its record: the console and network logs, and
// traces.
type BrowserEvidence interface {
	// AddBrowserEvents adds what a session saw while step ran, or since
	// the last step when step is "", to the run's browser logs.
	AddBrowserEvents(session, step string, ev BrowserEvents)
	// KeepTrace keeps a session's trace, a file the helper made, for the
	// run record.
	KeepTrace(session, path string)
}

// BrowserEvents are a session's console messages and requests.
type BrowserEvents struct {
	Console        []map[string]any `json:"console"`
	Network        []map[string]any `json:"network"`
	DroppedConsole int              `json:"dropped_console"`
	DroppedNetwork int              `json:"dropped_network"`
}

// checkEvidenceParams checks a browser session's evidence and
// reproducibility parameters.
func checkEvidenceParams(p engine.Params) []engine.Problem {
	var out []engine.Problem
	for _, k := range []string{"diagnostics", "trace"} {
		if v, ok := p[k].(string); ok && !procedure.HasReferences(v) && !slices.Contains(evidenceModes, v) {
			out = append(out, engine.Problem{Param: k, Message: fmt.Sprintf("%s %q must be one of %s", k, v, strings.Join(evidenceModes, ", "))})
		}
	}
	if v, ok := p["color_scheme"].(string); ok && !procedure.HasReferences(v) && !slices.Contains(colorSchemes, v) {
		out = append(out, engine.Problem{Param: "color_scheme", Message: fmt.Sprintf("color_scheme %q must be light or dark", v)})
	}
	if v, ok := p["device_scale_factor"]; ok {
		if s, isString := v.(string); !isString || !procedure.HasReferences(s) {
			if _, err := scaleFactor(v); err != nil {
				out = append(out, engine.Problem{Param: "device_scale_factor", Message: err.Error()})
			}
		}
	}
	return out
}

// scaleFactor reads device_scale_factor: a number above 0 and at most 4.
func scaleFactor(v any) (float64, error) {
	var f float64
	switch n := v.(type) {
	case int:
		f = float64(n)
	case int64:
		f = float64(n)
	case uint64:
		f = float64(n)
	case float64:
		f = n
	case string:
		if _, err := fmt.Sscan(n, &f); err != nil {
			return 0, fmt.Errorf("device_scale_factor must be a number, not %q", n)
		}
	default:
		return 0, fmt.Errorf("device_scale_factor must be a number, such as 2")
	}
	if f <= 0 || f > 4 {
		return 0, fmt.Errorf("device_scale_factor must be above 0 and at most 4, not %v", f)
	}
	return f, nil
}

// evidenceOptions reads a session's evidence and reproducibility
// parameters into the session, and the helper's open request.
func (s *browserSession) evidenceOptions(p engine.Params, req map[string]any) error {
	var err error
	if s.diagnostics, err = p.String("diagnostics", EvidenceOnFailure); err != nil {
		return err
	}
	if s.trace, err = p.String("trace", EvidenceNever); err != nil {
		return err
	}
	if problems := checkEvidenceParams(engine.Params{"diagnostics": s.diagnostics, "trace": s.trace}); len(problems) > 0 {
		return errors.New(problems[0].Message)
	}
	if s.trace != EvidenceNever {
		req["trace"] = true
	}
	if v, ok := p["device_scale_factor"]; ok {
		f, err := scaleFactor(v)
		if err != nil {
			return err
		}
		req["device_scale_factor"] = f
	}
	scheme, err := p.String("color_scheme", "")
	if err != nil {
		return err
	}
	if scheme != "" {
		if !slices.Contains(colorSchemes, scheme) {
			return fmt.Errorf("color_scheme %q must be light or dark", scheme)
		}
		req["color_scheme"] = scheme
	}
	reduce, err := p.Bool("reduced_motion", false)
	if err != nil {
		return err
	}
	if reduce {
		req["reduced_motion"] = "reduce"
	}
	return nil
}

// mask covers t in the session's screenshots from now on.
func (s *browserSession) mask(t map[string]any) {
	if t == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.masks {
		if fmt.Sprint(m) == fmt.Sprint(t) {
			return
		}
	}
	s.masks = append(s.masks, t)
}

func (s *browserSession) maskList() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any{}, s.masks...)
}

// secretFieldWarning says that a secret was typed into a field that
// shows it.
func secretFieldWarning(t map[string]any, inputType string) string {
	field := "a field"
	if inputType != "" {
		field = fmt.Sprintf("a field of type %s", inputType)
	}
	return fmt.Sprintf("browser.fill typed a secret into %s, %s, not a password field, which shows it: DART covers it in its own screenshots, but a trace, or a screenshot of another field showing it, does not hide it", describeTarget(t), field)
}

// pageFile is a file the helper made of the page, and the page then.
type pageFile struct {
	Path  string `json:"path"`
	URL   string `json:"url"`
	Title string `json:"title"`
}

// take reads, and removes, a file the helper made.
func (s *browserSession) take(path string) ([]byte, error) {
	f, ok := s.d.(BrowserFiles)
	if !ok {
		return nil, errors.New("this browser helper cannot hand over files")
	}
	r, err := f.TakeFile(path)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(r)
	return data, errors.Join(readErr, r.Close())
}

// shoot takes a screenshot, with the secrets typed into the page masked.
func (s *browserSession) shoot(ctx context.Context, fullPage bool, t map[string]any, timeout time.Duration) (*engine.Shot, error) {
	req := map[string]any{"session": s.name, "full_page": fullPage, "mask": s.maskList(), "timeout_ms": timeout.Milliseconds()}
	if t != nil {
		req["target"] = t
	}
	var res pageFile
	if err := s.d.Call(ctx, "screenshot", req, timeout, &res); err != nil {
		return nil, err
	}
	png, err := s.take(res.Path)
	if err != nil {
		return nil, err
	}
	return &engine.Shot{PNG: png, URL: res.URL, Title: res.Title}, nil
}

// Screenshot implements engine.ScreenshotSession, for capture.screenshot.
func (s *browserSession) Screenshot(ctx context.Context, req engine.ScreenshotRequest) (*engine.Shot, error) {
	var t map[string]any
	if req.Target != nil {
		var err error
		if t, err = target(engine.Params{"target": req.Target}, true); err != nil {
			return nil, err
		}
	}
	return s.shoot(ctx, req.FullPage, t, DefaultBrowserTimeout)
}

// failing says whether a step that ended so failed.
func failing(status engine.StepStatus) bool {
	switch status {
	case engine.StepFailed, engine.StepError, engine.StepUnclassified:
		return true
	}
	return false
}

// StepEnded implements engine.StepWatcher: for a step that used the
// session, it leaves a screenshot and the DOM of the page when the
// session's diagnostics say so; for every step, it adds what the page
// logged and requested to the run's browser logs.
func (s *browserSession) StepEnded(ctx context.Context, end engine.StepEnd) ([]engine.StepEvidence, error) {
	var out []engine.StepEvidence
	var errs []error
	failed := end.Used && failing(end.Status)
	if failed {
		s.mu.Lock()
		s.failed = true
		s.mu.Unlock()
	}
	if end.Used && end.Evidence != nil && (s.diagnostics == EvidenceAlways || failed && s.diagnostics == EvidenceOnFailure) {
		ev, err := s.diagnose(ctx, end, failed)
		out = append(out, ev...)
		if err != nil {
			errs = append(errs, fmt.Errorf("browser diagnostics: %w", err))
		}
	}
	if err := s.pullEvents(ctx, end.Step); err != nil {
		errs = append(errs, err)
	}
	return out, unlessStopped(errs)
}

// unlessStopped joins errs, leaving out those of a helper a step
// stopped: its sessions are gone, and the step that stopped it says why.
func unlessStopped(errs []error) error {
	var out []error
	for _, err := range errs {
		if !errors.Is(err, browser.ErrStopped) {
			out = append(out, err)
		}
	}
	return errors.Join(out...)
}

// diagnose leaves the page as the step left it: a screenshot of the
// viewport, <stem>-failure.png, or -page.png for a step that passed, and
// the page's DOM, <stem>-dom.html, redacted.
func (s *browserSession) diagnose(ctx context.Context, end engine.StepEnd, failed bool) ([]engine.StepEvidence, error) {
	ctx, cancel := context.WithTimeout(ctx, evidenceTimeout)
	defer cancel()
	name := "page"
	if failed {
		name = "failure"
	}
	var out []engine.StepEvidence
	var errs []error
	if shot, err := s.shoot(ctx, false, nil, evidenceTimeout); err != nil {
		errs = append(errs, fmt.Errorf("screenshot: %w", err))
	} else if path, err := end.Evidence.AddEvidence(fmt.Sprintf("screenshots/%s-%s.png", end.Stem, name), shot.PNG, engine.EvidenceScreenshot); err != nil {
		errs = append(errs, err)
	} else {
		out = append(out, engine.StepEvidence{Kind: engine.EvidenceScreenshot, Name: name, Path: path, Session: s.name, URL: shot.URL, Title: shot.Title})
	}
	var page pageFile
	if err := s.d.Call(ctx, "content", map[string]any{"session": s.name}, evidenceTimeout, &page); err != nil {
		errs = append(errs, fmt.Errorf("DOM snapshot: %w", err))
	} else if html, err := s.take(page.Path); err != nil {
		errs = append(errs, fmt.Errorf("DOM snapshot: %w", err))
	} else if path, err := end.Evidence.AddEvidence(fmt.Sprintf("browser/%s-dom.html", end.Stem), html, engine.EvidenceDOM); err != nil {
		errs = append(errs, err)
	} else {
		out = append(out, engine.StepEvidence{Kind: engine.EvidenceDOM, Name: name, Path: path, Session: s.name, URL: page.URL, Title: page.Title})
	}
	return out, errors.Join(errs...)
}

// pullEvents hands what the page logged and requested since it was last
// asked to the run's browser logs.
func (s *browserSession) pullEvents(ctx context.Context, step string) error {
	keeper, ok := s.d.(BrowserEvidence)
	if !ok {
		return nil
	}
	var ev BrowserEvents
	if err := s.d.Call(ctx, "events", map[string]any{"session": s.name}, evidenceTimeout, &ev); err != nil {
		return fmt.Errorf("reading the page's console and requests: %w", err)
	}
	keeper.AddBrowserEvents(s.name, step, ev)
	return nil
}

// Close closes the session's page and browser context, once it has
// handed over what the page logged since the last step, and its trace,
// when the session keeps one.
func (s *browserSession) Close() error {
	ctx := context.Background()
	var errs []error
	if err := s.pullEvents(ctx, ""); err != nil {
		errs = append(errs, err)
	}
	s.mu.Lock()
	keep := s.trace == EvidenceAlways || s.trace == EvidenceOnFailure && s.failed
	s.mu.Unlock()
	var res struct {
		Trace      string `json:"trace"`
		TraceError string `json:"trace_error"`
	}
	req := map[string]any{"session": s.name}
	if s.trace != EvidenceNever {
		req["keep_trace"] = keep
	}
	if err := s.d.Call(ctx, "close", req, openTimeout, &res); err != nil {
		errs = append(errs, err)
	}
	if res.TraceError != "" {
		errs = append(errs, fmt.Errorf("saving the trace: %s", res.TraceError))
	}
	if res.Trace != "" {
		if keeper, ok := s.d.(BrowserEvidence); ok {
			keeper.KeepTrace(s.name, res.Trace)
		}
	}
	return unlessStopped(errs)
}

// screenshotCapture is capture.screenshot's parameters, checked as an
// action's are.
func screenshotCapture() engine.Capture {
	return engine.Capture{
		Name: procedure.CaptureScreenshot,
		Params: []engine.Param{
			{Name: "full_page", Type: engine.ParamBool, Description: "Take the whole scrollable page, not only the viewport (default false)."},
			{Name: "target", Type: engine.ParamAny, Description: "Take only this element: a browser target."},
			sessionParam,
		},
		Check: func(p engine.Params) []engine.Problem {
			out := checkTargetParam(p)
			if _, hasTarget := p["target"]; hasTarget {
				if fp, ok := p["full_page"].(bool); ok && fp {
					out = append(out, engine.Problem{Param: "full_page", Message: "give full_page or target, not both: a target's screenshot is of the element"})
				}
			}
			return out
		},
	}
}
