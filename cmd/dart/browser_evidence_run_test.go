//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/runrecord"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordFiles returns the record's files, by path, from its manifest.
func recordFiles(t *testing.T, run string) map[string]runrecord.File {
	t.Helper()
	m, _ := checkRecord(t, run)
	out := map[string]runrecord.File{}
	for _, f := range m.Files {
		out[f.Path] = f
	}
	return out
}

// magentaPixels counts the pixels of a PNG in the record in Playwright's
// mask color.
func magentaPixels(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	img, err := png.Decode(bytes.NewReader(data))
	require.NoError(t, err)
	n := 0
	b := img.Bounds()
	for x := b.Min.X; x < b.Max.X; x++ {
		for y := b.Min.Y; y < b.Max.Y; y++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			if r>>8 > 240 && g>>8 < 20 && bl>>8 > 240 {
				n++
			}
		}
	}
	return n
}

// A run that fails leaves the failing page: a screenshot, its DOM,
// redacted, its URL in the results, and the session's trace, kept on
// failure. A secret typed into a field that shows it is a warning, and is
// masked in the step's screenshot.
func TestRunBrowserEvidenceOnFailure(t *testing.T) {
	pwDir := needBrowser(t)
	const password = "pw-S3CRET-evidence-7"
	url := startFixtureApp(t, password)
	dir := t.TempDir()
	writeFile(t, dir, "p.yaml", procHead+`sessions:
  ui: { type: browser, base_url: "{{env.app_url}}", viewport: { width: 800, height: 600 }, trace: on_failure }
steps:
  - id: open
    title: Open
    action: { type: browser.goto, session: ui, url: /login }
    capture: { screenshot: { name: login, full_page: true } }
  - id: typed
    title: Type the password where it shows
    action: { type: browser.fill, session: ui, target: { label: Username }, value: "{{secret.fixture_admin_password}}" }
    capture: { screenshot: typed }
  - id: wrong
    title: Expect another page
    action: { type: browser.goto, session: ui, url: /login }
    assert: [{ type: browser.title, equals: Nowhere, timeout: 1s }]
`)
	run := filepath.Join(t.TempDir(), "rec")
	env := localEnv(map[string]string{"DART_SECRET_FIXTURE_ADMIN_PASSWORD": password, "DART_PLAYWRIGHT_DIR": pwDir})
	code, stdout, stderr := runCLI(t, env, filepath.Join(dir, "p.yaml"), "--env-value", "app_url="+url, "--artifacts-dir", run)
	require.Equal(t, 1, code, stdout+stderr)
	assert.Contains(t, stderr, `warning: step typed: browser.fill typed a secret into label "Username", a field of type text, not a password field`)

	files := recordFiles(t, run)
	for _, p := range []string{"screenshots/open-login.png", "screenshots/typed-typed.png", "screenshots/wrong-failure.png"} {
		f, ok := files[p]
		require.True(t, ok, p)
		assert.Equal(t, "screenshot", string(f.Kind), p)
		assert.Equal(t, "image/png", f.MediaType, p)
		assert.Equal(t, runrecord.SensitivityUnredacted, f.Sensitivity, p)
		assert.NotEmpty(t, f.Step, p)
	}
	assert.NotContains(t, files, "screenshots/open-failure.png", "a passing step leaves no diagnostics")
	assert.Greater(t, magentaPixels(t, filepath.Join(run, "screenshots", "typed-typed.png")), 1000, "the field holding the secret is masked")
	assert.Zero(t, magentaPixels(t, filepath.Join(run, "screenshots", "open-login.png")))

	dom := files["browser/wrong-dom.html"]
	assert.Equal(t, runrecord.KindDOM, dom.Kind)
	assert.Equal(t, runrecord.SensitivityRedacted, dom.Sensitivity)
	html, err := os.ReadFile(filepath.Join(run, "browser", "wrong-dom.html"))
	require.NoError(t, err)
	assert.Contains(t, string(html), "Sign in")

	trace := files["browser/ui-trace.zip"]
	assert.Equal(t, runrecord.KindTrace, trace.Kind)
	assert.Equal(t, runrecord.SensitivityUnredacted, trace.Sensitivity)
	assert.Contains(t, files, "browser/network.jsonl")

	var res struct {
		Steps []struct {
			ID       string `json:"id"`
			Evidence []struct {
				Kind, Name, Path, Session, URL string
			} `json:"evidence"`
		} `json:"steps"`
	}
	data, err := os.ReadFile(filepath.Join(run, "results.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &res))
	wrong := res.Steps[2]
	require.Len(t, wrong.Evidence, 2)
	assert.Equal(t, "screenshots/wrong-failure.png", wrong.Evidence[0].Path)
	assert.Equal(t, "failure", wrong.Evidence[0].Name)
	assert.Equal(t, url+"/login", wrong.Evidence[0].URL)
	assert.Equal(t, "browser/wrong-dom.html", wrong.Evidence[1].Path)

	events, err := os.ReadFile(filepath.Join(run, "events.jsonl"))
	require.NoError(t, err)
	assert.Contains(t, string(events), `"type":"step.warning","procedure":"demo.p","step":"typed"`)
	assert.Contains(t, string(events), `"artifacts":["screenshots/wrong-failure.png","browser/wrong-dom.html"]`)

	// The trace holds what was typed, and is marked so; nothing else may
	require.NoError(t, os.Remove(filepath.Join(run, "browser", "ui-trace.zip")))
	assertNoSecretInRecord(t, run, password)
	assertNoHelperLeft(t)
}

// A run that passes keeps no trace kept on failure; diagnostics: always
// leaves each step's page.
func TestRunBrowserEvidenceOnPass(t *testing.T) {
	pwDir := needBrowser(t)
	url := startFixtureApp(t, "pw-unused-1")
	dir := t.TempDir()
	writeFile(t, dir, "p.yaml", procHead+`sessions:
  browser: { type: browser, base_url: "{{env.app_url}}", diagnostics: always, trace: on_failure, device_scale_factor: 2, viewport: { width: 400, height: 300 } }
steps:
  - { id: open, title: Open, action: { type: browser.goto, url: /login }, assert: [{ type: browser.title, contains: Sign in }] }
`)
	run := filepath.Join(t.TempDir(), "rec")
	code, stdout, stderr := runCLI(t, localEnv(map[string]string{"DART_PLAYWRIGHT_DIR": pwDir}), filepath.Join(dir, "p.yaml"), "--env-value", "app_url="+url, "--artifacts-dir", run)
	require.Equal(t, 0, code, stdout+stderr)
	files := recordFiles(t, run)
	assert.Contains(t, files, "screenshots/open-page.png")
	assert.Contains(t, files, "browser/open-dom.html")
	assert.NotContains(t, files, "browser/browser-trace.zip")
	data, err := os.ReadFile(filepath.Join(run, "screenshots", "open-page.png"))
	require.NoError(t, err)
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	require.NoError(t, err)
	assert.Equal(t, image.Point{800, 600}, image.Point{cfg.Width, cfg.Height}, "the viewport at device scale 2")
	assertNoHelperLeft(t)
}

// The page's console messages and errors, and its requests, go to the
// run's browser logs, with their session and step, redacted.
func TestRunBrowserConsoleAndNetwork(t *testing.T) {
	pwDir := needBrowser(t)
	const token = "tok-S3CRET-console-3"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!DOCTYPE html><title>Broken</title><p>broken</p>
<script>console.warn("query " + location.search); setTimeout(() => { throw new Error("the page broke") }, 0);</script>`)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	writeFile(t, dir, "p.yaml", procHead+`steps:
  - id: open
    title: Open
    action: { type: browser.goto, url: "`+srv.URL+`/?t={{secret.page_token}}" }
  - id: wait
    title: Wait for the error
    action: { type: browser.read, target: { text: broken } }
    assert: [{ type: browser.title, equals: Broken }]
`)
	run := filepath.Join(t.TempDir(), "rec")
	code, stdout, stderr := runCLI(t, localEnv(map[string]string{"DART_SECRET_PAGE_TOKEN": token, "DART_PLAYWRIGHT_DIR": pwDir}), filepath.Join(dir, "p.yaml"), "--artifacts-dir", run)
	require.Equal(t, 0, code, stdout+stderr)
	files := recordFiles(t, run)
	console := files["browser/console.jsonl"]
	assert.Equal(t, "application/x-ndjson", console.MediaType)
	assert.Equal(t, runrecord.SensitivityRedacted, console.Sensitivity)

	lines := func(name string) []map[string]any {
		data, err := os.ReadFile(filepath.Join(run, "browser", name))
		require.NoError(t, err)
		var out []map[string]any
		for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var m map[string]any
			require.NoError(t, json.Unmarshal([]byte(l), &m), l)
			out = append(out, m)
		}
		return out
	}
	var seen []string
	for _, l := range lines("console.jsonl") {
		assert.Equal(t, "browser", l["session"])
		assert.NotEmpty(t, l["time"])
		seen = append(seen, l["level"].(string)+" "+l["text"].(string))
	}
	assert.Contains(t, seen, "warning query ?t=***")
	assert.Contains(t, seen, "error the page broke")
	net := lines("network.jsonl")
	require.NotEmpty(t, net)
	assert.Equal(t, "open", net[0]["step"])
	assert.Equal(t, srv.URL+"/?t=***", net[0]["url"])
	assert.EqualValues(t, 200, net[0]["status"])
	assertNoSecretInRecord(t, run, token)
	assertNoHelperLeft(t)
}
