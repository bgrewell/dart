package actions

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// evidenceBrowser is a fake helper that makes files, and keeps the run's
// browser evidence as the browser host does.
type evidenceBrowser struct {
	fakeBrowser
	mu     sync.Mutex
	files  map[string]string
	taken  []string
	events []string
	traces []string
	n      int
}

func newEvidenceBrowser(answer func(op string, req map[string]any) (any, error)) *evidenceBrowser {
	e := &evidenceBrowser{files: map[string]string{}}
	e.answer = func(op string, req map[string]any) (any, error) {
		if answer != nil {
			if res, err := answer(op, req); res != nil || err != nil {
				return res, err
			}
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		switch op {
		case "screenshot", "content":
			e.n++
			path := "/helper/" + op + "-" + string(rune('0'+e.n))
			e.files[path] = op + " of " + req["session"].(string)
			return map[string]any{"path": path, "url": "http://app/now", "title": "Now"}, nil
		case "events":
			return map[string]any{"console": []any{map[string]any{"level": "error", "text": "boom"}}, "network": []any{}, "dropped_network": 2}, nil
		}
		return map[string]any{"url": "http://app/now", "title": "Now"}, nil
	}
	return e
}

func (e *evidenceBrowser) TakeFile(path string) (io.ReadCloser, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	data, ok := e.files[path]
	if !ok {
		return nil, errors.New("no such file " + path)
	}
	delete(e.files, path)
	e.taken = append(e.taken, path)
	return io.NopCloser(strings.NewReader(data)), nil
}

func (e *evidenceBrowser) AddBrowserEvents(session, step string, ev BrowserEvents) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, session+"/"+step+": "+ev.Console[0]["text"].(string))
	if ev.DroppedNetwork > 0 {
		e.events = append(e.events, session+"/"+step+": dropped requests")
	}
}

func (e *evidenceBrowser) KeepTrace(session, path string) {
	e.traces = append(e.traces, session+" "+path)
}

// memEvidence is an engine.EvidenceSink in memory.
type memEvidence map[string]string

func (m memEvidence) AddEvidence(path string, data []byte, kind string) (string, error) {
	m[path] = kind + ": " + string(data)
	return path, nil
}

// The session's settings for repeatable pictures, and its evidence, are
// sent when it opens; a bad one is refused.
func TestBrowserSessionEvidenceOptions(t *testing.T) {
	f := newEvidenceBrowser(nil)
	s := openSession(t, f, "ui", engine.Params{"device_scale_factor": 2, "color_scheme": "dark", "reduced_motion": true, "trace": "on_failure", "diagnostics": "always"})
	req := f.calls[0].req
	assert.Equal(t, 2.0, req["device_scale_factor"])
	assert.Equal(t, "dark", req["color_scheme"])
	assert.Equal(t, "reduce", req["reduced_motion"])
	assert.Equal(t, true, req["trace"])
	assert.Equal(t, EvidenceAlways, s.diagnostics)

	f = newEvidenceBrowser(nil)
	s = openSession(t, f, "ui", nil)
	for _, k := range []string{"device_scale_factor", "color_scheme", "reduced_motion", "trace"} {
		assert.NotContains(t, f.calls[0].req, k)
	}
	assert.Equal(t, EvidenceOnFailure, s.diagnostics)
	assert.Equal(t, EvidenceNever, s.trace)

	for _, tc := range []struct {
		params engine.Params
		err    string
	}{
		{engine.Params{"diagnostics": "sometimes"}, `diagnostics "sometimes" must be one of on_failure, always, never`},
		{engine.Params{"trace": "yes"}, `trace "yes" must be one of on_failure, always, never`},
		{engine.Params{"color_scheme": "blue"}, `color_scheme "blue" must be light or dark`},
		{engine.Params{"device_scale_factor": 5}, "device_scale_factor must be above 0 and at most 4, not 5"},
		{engine.Params{"device_scale_factor": "x"}, `device_scale_factor must be a number, not "x"`},
		{engine.Params{"device_scale_factor": true}, "device_scale_factor must be a number, such as 2"},
	} {
		_, err := openBrowserSession(context.Background(), newEvidenceBrowser(nil), "ui", tc.params)
		assert.EqualError(t, err, tc.err)
	}
}

func TestScaleFactor(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want float64
		ok   bool
	}{
		{1, 1, true}, {int64(2), 2, true}, {uint64(3), 3, true}, {1.5, 1.5, true}, {"2.5", 2.5, true}, {4, 4, true},
		{0, 0, false}, {-1, 0, false}, {4.5, 0, false}, {"two", 0, false}, {nil, 0, false},
	} {
		got, err := scaleFactor(tc.in)
		if tc.ok {
			assert.NoError(t, err, tc.in)
			assert.Equal(t, tc.want, got)
		} else {
			assert.Error(t, err, tc.in)
		}
	}
	assert.Empty(t, checkEvidenceParams(engine.Params{"device_scale_factor": "{{input.dpr}}", "trace": "{{input.t}}"}), "a reference is checked when it resolves")
}

// A secret filled into a field that shows it is a warning, which never
// holds the secret, and the field is masked in the session's screenshots
// from then on; into a password field it is masked without a warning.
func TestBrowserFillSecret(t *testing.T) {
	inputType := "text"
	f := newEvidenceBrowser(func(op string, _ map[string]any) (any, error) {
		if op == "fill" {
			return map[string]any{"url": "http://app/login", "title": "Sign in", "input_type": inputType}, nil
		}
		return nil, nil
	})
	reg := browserRegistry(t, f)
	fill, ok := reg.LookupAction("browser.fill")
	require.True(t, ok)
	s := openSession(t, f, "ui", nil)
	step := stepIn(map[string]engine.Session{"ui": s})
	step.Sensitive = func(v string) bool { return strings.Contains(v, "hunter2") }

	obs, err := fill.Run(context.Background(), step, engine.Params{"session": "ui", "target": map[string]any{"label": "Token"}, "value": "hunter2"})
	require.NoError(t, err)
	assert.Equal(t, true, f.last().req["secret"])
	require.Len(t, obs.Warnings, 1)
	assert.Equal(t, `browser.fill typed a secret into label "Token", a field of type text, not a password field, which shows it: DART covers it in its own screenshots, but a trace, or a screenshot of another field showing it, does not hide it`, obs.Warnings[0])
	assert.NotContains(t, obs.Warnings[0], "hunter2")

	inputType = "password"
	obs, err = fill.Run(context.Background(), step, engine.Params{"session": "ui", "target": map[string]any{"label": "Password"}, "value": "hunter2"})
	require.NoError(t, err)
	assert.Empty(t, obs.Warnings)

	obs, err = fill.Run(context.Background(), step, engine.Params{"session": "ui", "target": map[string]any{"label": "Name"}, "value": "campus-1"})
	require.NoError(t, err)
	assert.NotContains(t, f.last().req, "secret", "a plain value is not asked about")
	assert.Empty(t, obs.Warnings)

	// The same field filled twice is masked once
	_, err = fill.Run(context.Background(), step, engine.Params{"session": "ui", "target": map[string]any{"label": "Password"}, "value": "hunter2"})
	require.NoError(t, err)
	_, err = s.Screenshot(context.Background(), engine.ScreenshotRequest{})
	require.NoError(t, err)
	assert.Equal(t, []any{map[string]any{"label": "Token"}, map[string]any{"label": "Password"}}, f.last().req["mask"])
}

// A capture.screenshot takes the page, the whole page, or an element, and
// hands over the helper's file.
func TestBrowserScreenshot(t *testing.T) {
	f := newEvidenceBrowser(nil)
	s := openSession(t, f, "ui", nil)
	shot, err := s.Screenshot(context.Background(), engine.ScreenshotRequest{FullPage: true})
	require.NoError(t, err)
	assert.Equal(t, "screenshot of ui", string(shot.PNG))
	assert.Equal(t, "http://app/now", shot.URL)
	req := f.last().req
	assert.Equal(t, true, req["full_page"])
	assert.NotContains(t, req, "target")
	assert.Empty(t, f.files, "the helper's file is taken")

	_, err = s.Screenshot(context.Background(), engine.ScreenshotRequest{Target: map[string]any{"role": "button", "name": "Save", "exact": "true"}})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"role": "button", "name": "Save", "exact": true}, f.last().req["target"])

	_, err = s.Screenshot(context.Background(), engine.ScreenshotRequest{Target: map[string]any{"role": "button", "css": "b"}})
	assert.ErrorContains(t, err, "give exactly one locator")

	plain := openSession(t, &fakeBrowser{answer: func(string, map[string]any) (any, error) {
		return map[string]any{"path": "/helper/x.png"}, nil
	}}, "other", nil)
	_, err = plain.Screenshot(context.Background(), engine.ScreenshotRequest{})
	assert.EqualError(t, err, "this browser helper cannot hand over files")
}

// A step that used the session leaves a screenshot and the DOM when its
// diagnostics say so; every step hands over what the page logged.
func TestBrowserStepEnded(t *testing.T) {
	tests := []struct {
		name        string
		diagnostics string
		end         engine.StepEnd
		files       []string
		evidence    []string
	}{
		{"a failed step", "", engine.StepEnd{Step: "a", Status: engine.StepFailed, Used: true, Stem: "a"},
			[]string{"screenshots/a-failure.png", "browser/a-dom.html"}, []string{"screenshot failure", "dom failure"}},
		{"an error, under another session's name", "on_failure", engine.StepEnd{Step: "a", Status: engine.StepError, Used: true, Stem: "a-ui"},
			[]string{"screenshots/a-ui-failure.png", "browser/a-ui-dom.html"}, []string{"screenshot failure", "dom failure"}},
		{"an unclassified step", "", engine.StepEnd{Step: "a", Status: engine.StepUnclassified, Used: true, Stem: "a"},
			[]string{"screenshots/a-failure.png", "browser/a-dom.html"}, []string{"screenshot failure", "dom failure"}},
		{"a passing step", "", engine.StepEnd{Step: "a", Status: engine.StepPassed, Used: true, Stem: "a"}, nil, nil},
		{"a passing step, always", "always", engine.StepEnd{Step: "a", Status: engine.StepPassed, Used: true, Stem: "a"},
			[]string{"screenshots/a-page.png", "browser/a-dom.html"}, []string{"screenshot page", "dom page"}},
		{"a failed step, never", "never", engine.StepEnd{Step: "a", Status: engine.StepFailed, Used: true, Stem: "a"}, nil, nil},
		{"a step that did not use the session", "always", engine.StepEnd{Step: "a", Status: engine.StepFailed, Stem: "a"}, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newEvidenceBrowser(nil)
			params := engine.Params{}
			if tt.diagnostics != "" {
				params["diagnostics"] = tt.diagnostics
			}
			s := openSession(t, f, "ui", params)
			sink := memEvidence{}
			tt.end.Evidence = sink
			got, err := s.StepEnded(context.Background(), tt.end)
			require.NoError(t, err)
			var files, evidence []string
			for path := range sink {
				files = append(files, path)
			}
			for _, ev := range got {
				evidence = append(evidence, ev.Kind+" "+ev.Name)
				assert.Equal(t, "ui", ev.Session)
				assert.Equal(t, "http://app/now", ev.URL)
				assert.Contains(t, files, ev.Path)
			}
			assert.ElementsMatch(t, tt.files, files)
			assert.Equal(t, tt.evidence, evidence)
			assert.Equal(t, []string{"ui/a: boom", "ui/a: dropped requests"}, f.events, "the page's events are handed over after every step")
			if len(tt.files) > 0 {
				assert.Equal(t, "screenshot: screenshot of ui", sink[tt.files[0]])
				assert.Equal(t, "dom: content of ui", sink[tt.files[1]])
				assert.Equal(t, false, f.calls[1].req["full_page"], "diagnostics take the viewport")
			}
		})
	}

	// Without a record, there is no screenshot; the events still go
	f := newEvidenceBrowser(nil)
	s := openSession(t, f, "ui", nil)
	got, err := s.StepEnded(context.Background(), engine.StepEnd{Step: "a", Status: engine.StepFailed, Used: true, Stem: "a"})
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.Equal(t, []string{"open", "events"}, f.ops())

	// Trouble taking them is the session's error, with what it could take
	f = newEvidenceBrowser(func(op string, _ map[string]any) (any, error) {
		if op == "content" || op == "events" {
			return nil, errors.New(op + " failed")
		}
		return nil, nil
	})
	s = openSession(t, f, "ui", nil)
	sink := memEvidence{}
	got, err = s.StepEnded(context.Background(), engine.StepEnd{Step: "a", Status: engine.StepFailed, Used: true, Stem: "a", Evidence: sink})
	assert.EqualError(t, err, "browser diagnostics: DOM snapshot: content failed\nreading the page's console and requests: events failed")
	require.Len(t, got, 1)
	assert.Equal(t, "screenshot", got[0].Kind)

	// A driver that keeps no evidence is not asked for events
	plain := &fakeBrowser{}
	s = openSession(t, plain, "ui", nil)
	_, err = s.StepEnded(context.Background(), engine.StepEnd{Step: "a", Status: engine.StepPassed, Used: true, Stem: "a"})
	require.NoError(t, err)
	assert.Equal(t, []string{"open"}, plain.ops())
}

// A session's trace is kept on failure, always or never, when it closes;
// closing hands over the page's last events.
func TestBrowserSessionTrace(t *testing.T) {
	tests := []struct {
		trace  string
		failed bool
		keep   any
		kept   bool
	}{
		{"on_failure", true, true, true},
		{"on_failure", false, false, false},
		{"always", false, true, true},
		{"never", true, nil, false},
		{"", true, nil, false},
	}
	for _, tt := range tests {
		f := newEvidenceBrowser(func(op string, req map[string]any) (any, error) {
			if op == "close" && req["keep_trace"] == true {
				return map[string]any{"trace": "/helper/trace-1.zip"}, nil
			}
			return nil, nil
		})
		params := engine.Params{}
		if tt.trace != "" {
			params["trace"] = tt.trace
		}
		s := openSession(t, f, "ui", params)
		status := engine.StepPassed
		if tt.failed {
			status = engine.StepFailed
		}
		_, err := s.StepEnded(context.Background(), engine.StepEnd{Step: "a", Status: status, Used: true, Stem: "a"})
		require.NoError(t, err)
		require.NoError(t, s.Close())
		assert.Equal(t, tt.keep, f.last().req["keep_trace"], tt.trace)
		assert.Equal(t, "close", f.last().op)
		if tt.kept {
			assert.Equal(t, []string{"ui /helper/trace-1.zip"}, f.traces, tt.trace)
		} else {
			assert.Empty(t, f.traces, tt.trace)
		}
		assert.Equal(t, []string{"ui/a: boom", "ui/a: dropped requests", "ui/: boom", "ui/: dropped requests"}, f.events)
	}

	f := newEvidenceBrowser(func(op string, _ map[string]any) (any, error) {
		if op == "close" {
			return map[string]any{"trace_error": "disk full"}, nil
		}
		return nil, nil
	})
	s := openSession(t, f, "ui", engine.Params{"trace": "always"})
	assert.EqualError(t, s.Close(), "saving the trace: disk full")
}

// capture.screenshot's parameters are checked as an action's are.
func TestScreenshotCapture(t *testing.T) {
	reg := browserRegistry(t, nil)
	check, ok := reg.Capture("capture.screenshot")
	require.True(t, ok)
	assert.Empty(t, check(map[string]any{"full_page": true, "session": "ui"}))
	assert.Empty(t, check(map[string]any{"target": map[string]any{"role": "table"}}))
	var got []string
	for _, p := range check(map[string]any{"full_page": true, "target": map[string]any{"text": "x"}}) {
		got = append(got, p.Message)
	}
	assert.Equal(t, []string{"give full_page or target, not both: a target's screenshot is of the element"}, got)
	assert.NotEmpty(t, check(map[string]any{"target": map[string]any{}}))
}
