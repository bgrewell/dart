package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A step whose own browser session fails to open leaves no screenshot of
// the default session's page: its capture is a warning on the failed
// step, and the default session leaves no diagnostics for it.
func TestRunScreenshotOwnSessionFailedToOpen(t *testing.T) {
	pwDir := needBrowser(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!DOCTYPE html><title>Default</title><p>the default session's page</p>`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`sessions:
  ui: { type: browser, connect: "ws://127.0.0.1:1/" }
  browser: { type: browser }
steps:
  - { id: a, title: A, action: { type: browser.goto, url: "{{env.app_url}}" } }
  - id: g
    title: G
    action: { type: browser.goto, session: ui, url: "{{env.app_url}}" }
    capture: { screenshot: s }
`)
	run := filepath.Join(t.TempDir(), "rec")
	env := localEnv(map[string]string{"DART_PLAYWRIGHT_DIR": pwDir})
	code, stdout, stderr := runCLI(t, env, p, "--env-value", "app_url="+srv.URL, "--artifacts-dir", run)
	require.Equal(t, 5, code, stdout+stderr)
	assert.Contains(t, stderr, "warning: step g: capture.screenshot s: session ui has no page: it failed to open")

	files := recordFiles(t, run)
	for path := range files {
		assert.NotRegexp(t, `^(screenshots|browser)/g-`, path, "no evidence of another session's page for g")
	}
	var res struct {
		Steps []struct {
			ID       string            `json:"id"`
			Evidence []json.RawMessage `json:"evidence"`
		} `json:"steps"`
	}
	data, err := os.ReadFile(filepath.Join(run, "results.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &res))
	require.Len(t, res.Steps, 2)
	assert.Equal(t, "g", res.Steps[1].ID)
	assert.Empty(t, res.Steps[1].Evidence)
	assertNoHelperLeft(t)
}
