package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/browser"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/procedure"
)

// forever stands in for no timeout: a playwright script without one may
// run as long as it needs, as a run: script may.
const forever = 365 * 24 * time.Hour

// HelperStopper is a BrowserDriver that can stop the helper, with its
// browsers, for a reason every later browser call returns. A playwright
// script's function cannot be stopped on its own, so one that times out,
// or whose run is canceled, stops the helper.
type HelperStopper interface {
	StopHelper(reason string)
}

// TypeScriptPreparer is a BrowserDriver that can make ready for
// TypeScript playwright scripts before the helper starts: it says why
// they cannot run, such as a Node too old to strip their types.
type TypeScriptPreparer interface {
	PrepareTypeScript() error
}

// scriptPlaywright is the internal action playwright: script steps run:
// a function the script exports, called in the run's browser helper with
// the session's live page. What it returns is the step's document.
func scriptPlaywright(d BrowserDriver, sleep func(context.Context, time.Duration) error) engine.Action {
	return engine.Action{
		Name:        engine.PlaywrightAction,
		Internal:    true,
		Description: "Run a playwright: script step's function in its browser session. It returns one JSON object: the step's document.",
		Observes:    "script",
		Params: []engine.Param{
			{Name: "playwright", Type: engine.ParamString, Required: true, Description: "The script, as the definition names it: path#export."},
			{Name: "path", Type: engine.ParamString, Required: true, Description: "Where the script is on this host."},
			{Name: "export", Type: engine.ParamString, Description: "The function to call; the default export when empty."},
			sessionParam,
			{Name: "timeout", Type: engine.ParamDuration, Description: "How long each try may take."},
			{Name: "inputs", Type: engine.ParamAny, Description: "The script's inputs, given to its function."},
			{Name: "retries", Type: engine.ParamInt, Description: "How many more times to try a function that failed."},
			{Name: "retry_delay", Type: engine.ParamDuration, Description: "How long to wait between tries."},
		},
		Run: func(ctx context.Context, step engine.StepContext, p engine.Params) (*engine.Observation, error) {
			s, err := newPlaywrightRun(p)
			if err != nil {
				return nil, err
			}
			return s.run(ctx, d, sleep, step)
		},
		Preflight: func(p engine.Params, pending map[string]bool) []error {
			name, err := p.String("playwright", "")
			if err != nil || !isTypeScript(name) {
				return nil
			}
			if prep, ok := d.(TypeScriptPreparer); ok {
				if err := prep.PrepareTypeScript(); err != nil {
					return []error{err}
				}
			}
			return nil
		},
	}
}

// isTypeScript reports whether a playwright: value names a TypeScript
// file.
func isTypeScript(playwright string) bool {
	name, _, _ := strings.Cut(playwright, "#")
	return strings.EqualFold(filepath.Ext(name), ".ts")
}

// playwrightRun is one playwright: script step's run.
type playwrightRun struct {
	name, path, export, session string
	timeout                     time.Duration
	retries                     int
	delay                       time.Duration
	inputs                      map[string]any
}

func newPlaywrightRun(p engine.Params) (*playwrightRun, error) {
	s := &playwrightRun{}
	var err error
	if s.name, err = p.String("playwright", ""); err != nil {
		return nil, err
	}
	if s.path, err = p.String("path", ""); err != nil {
		return nil, err
	}
	if s.export, err = p.String("export", ""); err != nil {
		return nil, err
	}
	if s.session, err = p.String(procedure.SessionParam, procedure.DefaultBrowserSession); err != nil {
		return nil, err
	}
	if s.timeout, err = p.Duration("timeout", 0); err != nil {
		return nil, err
	}
	if s.retries, err = p.Int("retries", 0); err != nil {
		return nil, err
	}
	if s.delay, err = p.Duration("retry_delay", time.Second); err != nil {
		return nil, err
	}
	inputs := p["inputs"]
	if inputs == nil {
		inputs = map[string]any{}
	}
	m, ok := inputs.(map[string]any)
	if !ok {
		return nil, errors.New("script.inputs must be a mapping")
	}
	// The inputs go to the helper as JSON
	if _, err := json.Marshal(m); err != nil {
		return nil, fmt.Errorf("encoding the script's inputs as JSON: %w", err)
	}
	s.inputs = m
	if s.path == "" {
		return nil, fmt.Errorf("script %s was not found beside the procedure", s.name)
	}
	if info, err := os.Stat(s.path); err != nil {
		return nil, fmt.Errorf("reading script %s: %w", s.name, err)
	} else if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("script %s is not a regular file", s.name)
	}
	return s, nil
}

// scriptAnswer is the helper's answer to a script call.
type scriptAnswer struct {
	Document map[string]any `json:"document"`
	Error    *struct {
		Message string `json:"message"`
		Stack   string `json:"stack"`
		// Export says the module has no such function, and Output that
		// the function returned no JSON object.
		Export bool `json:"export"`
		Output bool `json:"output"`
	} `json:"error"`
	Log   []string `json:"log"`
	URL   string   `json:"url"`
	Title string   `json:"title"`
}

// errHelperStopped is a try after which the helper was stopped.
var errHelperStopped = errors.New("the browser helper was stopped")

// run tries the function until a try succeeds or the retries are spent.
// A try that stops the helper is not retried: its session is gone.
func (s *playwrightRun) run(ctx context.Context, d BrowserDriver, sleep func(context.Context, time.Duration) error, step engine.StepContext) (*engine.Observation, error) {
	if d == nil {
		return nil, errors.New("playwright scripts need the browser helper, which is not available here")
	}
	bs, err := stepBrowserSession(ctx, step, engine.Params{procedure.SessionParam: s.session})
	if err != nil {
		return nil, err
	}
	rec := &engine.ScriptRecord{Playwright: s.name, Session: s.session, Attempts: []engine.Attempt{}}
	obs := &engine.Observation{Kind: "script", Script: rec}
	files, err := openFiles(step, nil, LocalTarget, true)
	if err != nil {
		return nil, err
	}
	var logs bytes.Buffer
	start := time.Now()
	var lastErr error
	for attempt := 1; ; attempt++ {
		a, ans, err := s.try(ctx, d, bs, step, files, attempt)
		rec.Attempts = append(rec.Attempts, a)
		if ans != nil {
			if s.retries > 0 && (len(ans.Log) > 0 || ans.Error != nil && ans.Error.Stack != "") {
				fmt.Fprintf(&logs, "--- attempt %d ---\n", attempt)
			}
			for _, line := range ans.Log {
				logs.WriteString(line + "\n")
			}
			if ans.Error != nil && ans.Error.Stack != "" {
				logs.WriteString(ans.Error.Stack + "\n")
			}
			obs.Browser = &engine.BrowserRecord{Session: s.session, URL: ans.URL, Title: ans.Title}
		}
		lastErr = err
		retry := err != nil && !errors.Is(err, errHelperStopped) && ans != nil && attempt <= s.retries && ctx.Err() == nil
		if step.Attempt != nil {
			step.Attempt(a, retry)
		}
		if err == nil {
			obs.Document, obs.HasDocument = ans.Document, true
			if claim, ok := ans.Document["outcome"].(string); ok {
				obs.Claim = claim
			}
			break
		}
		if !retry {
			break
		}
		if sleep(ctx, s.delay) != nil {
			break
		}
	}
	rec.DurationMS = time.Since(start).Milliseconds()
	missed, collectErr := files.finish()
	obs.CaptureMissed = missed
	if logs.Len() > 0 && step.Logs != nil {
		name, err := step.Logs.AddLog("stderr", &logs)
		if err != nil {
			collectErr = errors.Join(collectErr, fmt.Errorf("storing the script's log: %w", err))
		}
		rec.StderrLog = name
	}
	if lastErr != nil {
		if len(rec.Attempts) > 1 {
			lastErr = fmt.Errorf("%w (after %d tries)", lastErr, len(rec.Attempts))
		}
		return obs, lastErr
	}
	return obs, collectErr
}

// try calls the function once. It returns the try's record, the helper's
// answer when there is one, and why the try failed.
func (s *playwrightRun) try(ctx context.Context, d BrowserDriver, bs *browserSession, step engine.StepContext, files *stepFiles, n int) (engine.Attempt, *scriptAnswer, error) {
	a := engine.Attempt{Attempt: n}
	start := time.Now()
	fail := func(ans *scriptAnswer, err error) (engine.Attempt, *scriptAnswer, error) {
		a.Error = err.Error()
		a.DurationMS = time.Since(start).Milliseconds()
		return a, ans, err
	}
	req := map[string]any{"session": bs.name, "module": s.path, "name": s.name, "export": s.export, "inputs": s.inputs}
	if files != nil {
		req["artifact_dir"] = files.capture.Dir()
	}
	timeout := s.timeout
	if timeout <= 0 {
		timeout = forever
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ans := &scriptAnswer{}
	err := d.Call(callCtx, "script", req, timeout, ans)
	switch {
	case err == nil:
	case errors.Is(err, browser.ErrStopped):
		return fail(nil, fmt.Errorf("script %s: %w", s.name, err))
	case ctx.Err() != nil:
		// The run was canceled: the call stopped the helper
		s.stop(d, fmt.Sprintf("the browser helper was stopped when step %s was canceled", step.StepID))
		return fail(nil, fmt.Errorf("script %s: %w", s.name, errHelperStopped))
	case callCtx.Err() != nil:
		s.stop(d, fmt.Sprintf("the browser helper was stopped after step %s timed out", step.StepID))
		return fail(nil, fmt.Errorf("script %s timed out after %s: %w, with its browsers, as a script's function cannot be stopped on its own; later browser steps fail", s.name, s.timeout, errHelperStopped))
	default:
		return fail(nil, fmt.Errorf("script %s: %w", s.name, err))
	}
	if e := ans.Error; e != nil {
		switch {
		case e.Export:
			return fail(ans, fmt.Errorf("script %s: %s", s.name, e.Message))
		case e.Output:
			return fail(ans, fmt.Errorf("script %s: %w: %s", s.name, errInvalidOutput, e.Message))
		}
		return fail(ans, fmt.Errorf("script %s threw: %s", s.name, e.Message))
	}
	if ans.Document == nil {
		return fail(ans, fmt.Errorf("script %s: %w: it returned no JSON object", s.name, errInvalidOutput))
	}
	a.DurationMS = time.Since(start).Milliseconds()
	return a, ans, nil
}

// stop stops the helper for reason, where the driver can.
func (s *playwrightRun) stop(d BrowserDriver, reason string) {
	if st, ok := d.(HelperStopper); ok {
		st.StopHelper(reason)
	}
}
