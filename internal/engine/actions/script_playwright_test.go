package actions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/browser"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stoppingBrowser is a fake helper that can be stopped and prepared for
// TypeScript, as the run's is.
type stoppingBrowser struct {
	*fakeBrowser
	mu      sync.Mutex
	stopped []string
	tsErr   error
	tsAsked int
}

func (b *stoppingBrowser) StopHelper(reason string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = append(b.stopped, reason)
}

func (b *stoppingBrowser) PrepareTypeScript() error {
	b.tsAsked++
	return b.tsErr
}

// playwrightStep runs script.playwright in session ui, with the script
// at a file of its own, and returns what it observed.
func playwrightStep(t *testing.T, d BrowserDriver, params engine.Params, l *logs, attempts *[]engine.Attempt) (*engine.Observation, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "flow.mjs")
	require.NoError(t, os.WriteFile(path, []byte("export default async () => ({})\n"), 0o600))
	p := engine.Params{"playwright": "./flow.mjs#place", "path": path, "export": "place", "session": "ui", "retries": 0, "retry_delay": "1s"}
	for k, v := range params {
		p[k] = v
	}
	reg := engine.NewRegistry()
	require.NoError(t, Register(reg, Options{Browser: d, Sleep: func(context.Context, time.Duration) error { return nil }}))
	a, ok := reg.LookupAction(engine.PlaywrightAction)
	require.True(t, ok)
	step := stepIn(map[string]engine.Session{"ui": openSession(t, d, "ui", nil)})
	step.StepID = "place"
	if l != nil {
		step.Logs = l
	}
	if attempts != nil {
		step.Attempt = func(a engine.Attempt, _ bool) { *attempts = append(*attempts, a) }
	}
	return a.Run(context.Background(), step, p)
}

// A script's object is the step's document, an outcome key in it a
// claim; its log is the step's stderr log; the page it left is recorded.
func TestPlaywrightScriptDocument(t *testing.T) {
	f := &fakeBrowser{answer: func(op string, req map[string]any) (any, error) {
		if op != "script" {
			return map[string]any{}, nil
		}
		return map[string]any{"document": map[string]any{"id": "dep-0001", "outcome": "name-taken"}, "log": []string{"one", "two"},
			"url": "http://app/deployments", "title": "Deployments"}, nil
	}}
	l := &logs{}
	var attempts []engine.Attempt
	obs, err := playwrightStep(t, f, engine.Params{"inputs": map[string]any{"name": "campus-1"}, "timeout": "5s"}, l, &attempts)
	require.NoError(t, err)
	call := f.last()
	assert.Equal(t, "script", call.op)
	assert.Equal(t, "ui", call.req["session"])
	assert.Equal(t, "place", call.req["export"])
	assert.Equal(t, "./flow.mjs#place", call.req["name"])
	assert.Equal(t, map[string]any{"name": "campus-1"}, call.req["inputs"])
	assert.Equal(t, filepath.Base(call.req["module"].(string)), "flow.mjs")
	assert.NotContains(t, call.req, "artifact_dir", "a run without a record has no artifacts directory")

	assert.Equal(t, map[string]any{"id": "dep-0001", "outcome": "name-taken"}, obs.Document)
	assert.True(t, obs.HasDocument)
	assert.Equal(t, "name-taken", obs.Claim)
	assert.Equal(t, &engine.BrowserRecord{Session: "ui", URL: "http://app/deployments", Title: "Deployments"}, obs.Browser)
	assert.Equal(t, "./flow.mjs#place", obs.Script.Playwright)
	assert.Equal(t, "ui", obs.Script.Session)
	assert.Equal(t, "logs/s.stderr.log", obs.Script.StderrLog)
	assert.Equal(t, "one\ntwo\n", l.files["stderr"])
	require.Len(t, attempts, 1)
	assert.Nil(t, attempts[0].ExitCode)
	assert.Empty(t, attempts[0].Error)

	data, err := json.Marshal(obs.Script)
	require.NoError(t, err)
	assert.JSONEq(t, `{"playwright":"./flow.mjs#place","session":"ui","duration_ms":`+jsonNumber(obs.Script.DurationMS)+`,"stderr_log":"logs/s.stderr.log"}`, string(data),
		"a playwright script's record has no exit code, target or run")
}

func jsonNumber(n int64) string {
	data, _ := json.Marshal(n)
	return string(data)
}

// What a script threw, or a function it lacks, or what it returned that
// is no object, fails the step with the helper's message; a throw's
// stack goes to the step's log.
func TestPlaywrightScriptErrors(t *testing.T) {
	tests := []struct {
		name   string
		answer map[string]any
		want   string
		log    string
	}{
		{"threw", map[string]any{"error": map[string]any{"message": "the map would not load", "stack": "Error: the map would not load\n    at place (flow.mjs:3:9)"}, "log": []string{"before"}},
			"script ./flow.mjs#place threw: the map would not load", "before\nError: the map would not load\n    at place (flow.mjs:3:9)\n"},
		{"no export", map[string]any{"error": map[string]any{"message": "./flow.mjs#place has no exported function place", "export": true}},
			"script ./flow.mjs#place: ./flow.mjs#place has no exported function place", ""},
		{"no object", map[string]any{"error": map[string]any{"message": "it returned nothing, where it must return one JSON object", "output": true}},
			"script ./flow.mjs#place: invalid output: it returned nothing, where it must return one JSON object", ""},
		{"no document", map[string]any{"log": []string{}},
			"script ./flow.mjs#place: invalid output: it returned no JSON object", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeBrowser{answer: func(op string, _ map[string]any) (any, error) {
				if op != "script" {
					return map[string]any{}, nil
				}
				return tt.answer, nil
			}}
			l := &logs{}
			obs, err := playwrightStep(t, f, nil, l, nil)
			assert.EqualError(t, err, tt.want)
			require.NotNil(t, obs)
			assert.False(t, obs.HasDocument)
			assert.Equal(t, tt.log, l.files["stderr"])
		})
	}
}

// An idempotent script is tried again when it fails in the page; each
// try's log is kept, marked.
func TestPlaywrightScriptRetries(t *testing.T) {
	tries := 0
	f := &fakeBrowser{answer: func(op string, _ map[string]any) (any, error) {
		if op != "script" {
			return map[string]any{}, nil
		}
		tries++
		if tries < 3 {
			return map[string]any{"error": map[string]any{"message": "not yet"}, "log": []string{"try"}}, nil
		}
		return map[string]any{"document": map[string]any{"ok": true}, "log": []string{"done"}}, nil
	}}
	l := &logs{}
	var attempts []engine.Attempt
	obs, err := playwrightStep(t, f, engine.Params{"retries": 2}, l, &attempts)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"ok": true}, obs.Document)
	require.Len(t, attempts, 3)
	assert.Equal(t, "script ./flow.mjs#place threw: not yet", attempts[0].Error)
	assert.Empty(t, attempts[2].Error)
	assert.Equal(t, "--- attempt 1 ---\ntry\n--- attempt 2 ---\ntry\n--- attempt 3 ---\ndone\n", l.files["stderr"])

	// Retries spent: the last try's error, with the count
	tries = -10
	_, err = playwrightStep(t, f, engine.Params{"retries": 1}, nil, nil)
	assert.EqualError(t, err, "script ./flow.mjs#place threw: not yet (after 2 tries)")
}

// A script that does not end in time stops the helper, as its function
// cannot be stopped on its own; it is not tried again, and the helper's
// later calls fail with the reason.
func TestPlaywrightScriptTimeoutStopsHelper(t *testing.T) {
	f := &stoppingBrowser{fakeBrowser: &fakeBrowser{}}
	f.answer = func(op string, _ map[string]any) (any, error) {
		if op == "script" {
			time.Sleep(200 * time.Millisecond)
			return nil, context.DeadlineExceeded
		}
		return map[string]any{}, nil
	}
	var attempts []engine.Attempt
	_, err := playwrightStep(t, f, engine.Params{"timeout": "50ms", "retries": 3}, nil, &attempts)
	assert.EqualError(t, err, "script ./flow.mjs#place timed out after 50ms: the browser helper was stopped, with its browsers, as a script's function cannot be stopped on its own; later browser steps fail")
	assert.Len(t, attempts, 1, "a stopped helper's session is gone: no retry")
	assert.Equal(t, []string{"the browser helper was stopped after step place timed out"}, f.stopped)

	// A helper stopped before: the call says why
	f.answer = func(op string, _ map[string]any) (any, error) {
		if op == "script" {
			return nil, &browser.StoppedError{Reason: "the browser helper was stopped after step earlier timed out"}
		}
		return map[string]any{}, nil
	}
	_, err = playwrightStep(t, f, nil, nil, nil)
	assert.EqualError(t, err, "script ./flow.mjs#place: the browser helper was stopped after step earlier timed out")
	assert.True(t, errors.Is(err, browser.ErrStopped))
}

// A canceled run stops the helper too.
func TestPlaywrightScriptCanceled(t *testing.T) {
	f := &stoppingBrowser{fakeBrowser: &fakeBrowser{}}
	ctx, cancel := context.WithCancel(context.Background())
	f.answer = func(op string, _ map[string]any) (any, error) {
		if op == "script" {
			cancel()
			return nil, context.Canceled
		}
		return map[string]any{}, nil
	}
	path := filepath.Join(t.TempDir(), "flow.mjs")
	require.NoError(t, os.WriteFile(path, []byte("export default async () => ({})\n"), 0o600))
	reg := engine.NewRegistry()
	require.NoError(t, Register(reg, Options{Browser: f}))
	a, _ := reg.LookupAction(engine.PlaywrightAction)
	step := stepIn(map[string]engine.Session{"ui": openSession(t, f, "ui", nil)})
	step.StepID = "place"
	_, err := a.Run(ctx, step, engine.Params{"playwright": "./flow.mjs", "path": path, "session": "ui", "retries": 2})
	assert.EqualError(t, err, "script ./flow.mjs: the browser helper was stopped")
	assert.Equal(t, []string{"the browser helper was stopped when step place was canceled"}, f.stopped)
}

// Before the helper runs: a script that is missing, inputs that are not
// a mapping, a session that is not a browser's.
func TestPlaywrightScriptRefuses(t *testing.T) {
	f := &fakeBrowser{}
	reg := engine.NewRegistry()
	require.NoError(t, Register(reg, Options{Browser: f}))
	a, _ := reg.LookupAction(engine.PlaywrightAction)
	path := filepath.Join(t.TempDir(), "flow.mjs")
	require.NoError(t, os.WriteFile(path, []byte("export default async () => ({})\n"), 0o600))
	step := stepIn(map[string]engine.Session{"ui": openSession(t, f, "ui", nil), "api": &httpSession{}})
	tests := []struct {
		name   string
		params engine.Params
		want   string
	}{
		{"not found", engine.Params{"playwright": "./x.mjs", "path": ""}, "script ./x.mjs was not found beside the procedure"},
		{"gone", engine.Params{"playwright": "./x.mjs", "path": path + ".gone"}, "reading script ./x.mjs: stat " + path + ".gone: no such file or directory"},
		{"directory", engine.Params{"playwright": "./x.mjs", "path": filepath.Dir(path)}, "script ./x.mjs is not a regular file"},
		{"inputs", engine.Params{"playwright": "./x.mjs", "path": path, "inputs": "x"}, "script.inputs must be a mapping"},
		{"session", engine.Params{"playwright": "./x.mjs", "path": path, "session": "api"}, `session "api" is not a browser session`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := a.Run(context.Background(), step, tt.params)
			assert.EqualError(t, err, tt.want)
		})
	}
	reg = engine.NewRegistry()
	require.NoError(t, Register(reg, Options{}))
	a, _ = reg.LookupAction(engine.PlaywrightAction)
	_, err := a.Run(context.Background(), step, engine.Params{"playwright": "./x.mjs", "path": path})
	assert.EqualError(t, err, "playwright scripts need the browser helper, which is not available here")
}

// Pre-flight asks the helper to make ready for a TypeScript script, and
// reports a Node that cannot run one; JavaScript needs nothing.
func TestPlaywrightScriptPreflight(t *testing.T) {
	f := &stoppingBrowser{fakeBrowser: &fakeBrowser{}}
	reg := engine.NewRegistry()
	require.NoError(t, Register(reg, Options{Browser: f}))
	a, _ := reg.LookupAction(engine.PlaywrightAction)
	assert.Empty(t, a.Preflight(engine.Params{"playwright": "./flow.mjs#x"}, nil))
	assert.Empty(t, a.Preflight(engine.Params{"playwright": "./flow.js"}, nil))
	assert.Equal(t, 0, f.tsAsked)
	assert.Empty(t, a.Preflight(engine.Params{"playwright": "./flow.ts#x"}, nil))
	assert.Equal(t, 1, f.tsAsked)
	f.tsErr = errors.New("TypeScript playwright: scripts need Node 22.6 or later; this is Node 20.18.0; use .js/.mjs or upgrade")
	assert.Equal(t, []error{f.tsErr}, a.Preflight(engine.Params{"playwright": "./Flow.TS"}, nil))
}
