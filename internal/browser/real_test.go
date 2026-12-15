//go:build !windows

package browser

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// realDriver returns a driver that runs the real helper with Node and
// Playwright, or skips the test when either is missing. CI provides both,
// with DART_PLAYWRIGHT_DIR.
func realDriver(t *testing.T) (*Driver, *safeLog) {
	t.Helper()
	node := os.Getenv("DART_NODE")
	if node == "" {
		node = "node"
	}
	if _, err := exec.LookPath(node); err != nil {
		skipBrowser(t, "browser integration tests need Node: "+err.Error())
	}
	dir := os.Getenv("DART_PLAYWRIGHT_DIR")
	if dir == "" {
		skipBrowser(t, "browser integration tests need Playwright: set DART_PLAYWRIGHT_DIR")
	}
	log := &safeLog{}
	d := New(Options{Node: node, PlaywrightDir: dir, Log: log})
	t.Cleanup(func() { _ = d.Close(context.Background()) })
	return d, log
}

// skipBrowser skips a test that needs a browser, or fails it when
// DART_BROWSER_TESTS is require, as in CI, so a broken setup is not
// mistaken for a pass.
func skipBrowser(t *testing.T, why string) {
	t.Helper()
	if os.Getenv("DART_BROWSER_TESTS") == "require" {
		t.Fatal(why)
	}
	t.Skip(why)
}

const testPage = `<!DOCTYPE html><html><head><title>Sign in</title></head><body>
<form method="post" action="/done">
<label>Name <input name="name" placeholder="your name"></label>
<label>Password <input name="password" type="password"></label>
<select name="color" aria-label="Color"><option>red</option><option value="g">green</option></select>
<label><input type="checkbox" name="agree"> Agree</label>
<a href="/other" data-testid="other">Other page</a>
<button type="submit">Sign in</button>
</form></body></html>`

func testSite(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/done":
			_ = r.ParseForm()
			_, _ = io.WriteString(w, `<title>Done</title><p id="who">Hello `+r.PostForm.Get("name")+`</p><p>color `+r.PostForm.Get("color")+` agree `+r.PostForm.Get("agree")+`</p>`)
		case "/other":
			_, _ = io.WriteString(w, `<title>Other</title><h1>Other</h1>`)
		default:
			_, _ = io.WriteString(w, testPage)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

type pageState struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	Value *any   `json:"value"`
	Count int    `json:"count"`
	Vis   bool   `json:"visible"`
	Text  string `json:"text"`
}

func TestRealHelperDrivesAPage(t *testing.T) {
	d, log := realDriver(t)
	srv := testSite(t)
	ctx := context.Background()
	const secret = "pw-S3CRET-42"
	timeout := 10 * time.Second
	ms := timeout.Milliseconds()

	var opened struct {
		Engine  string `json:"engine"`
		Version string `json:"browser_version"`
	}
	require.NoError(t, d.Call(ctx, "open", map[string]any{"session": "ui", "engine": "chromium", "headless": true, "base_url": srv.URL + "/",
		"viewport": map[string]any{"width": 800, "height": 600}, "timeout_ms": ms}, timeout, &opened))
	assert.Equal(t, "chromium", opened.Engine)
	assert.NotEmpty(t, opened.Version)
	p := d.Provenance()
	require.NotNil(t, p)
	assert.Equal(t, "playwright", p.Name)
	assert.GreaterOrEqual(t, compareVersions(p.Version, MinPlaywright), 0)

	var st pageState
	require.NoError(t, d.Call(ctx, "goto", map[string]any{"session": "ui", "url": "login", "timeout_ms": ms}, timeout, &st))
	assert.Equal(t, srv.URL+"/login", st.URL, "a relative URL resolves against base_url")
	assert.Equal(t, "Sign in", st.Title)

	for _, req := range []map[string]any{
		{"op": "fill", "target": map[string]any{"placeholder": "your name"}, "value": "ada"},
		{"op": "fill", "target": map[string]any{"label": "Password"}, "value": secret},
		{"op": "select", "target": map[string]any{"label": "Color"}, "values": []string{"green"}},
		{"op": "check", "target": map[string]any{"label": "Agree"}},
	} {
		op := req["op"].(string)
		delete(req, "op")
		req["session"], req["timeout_ms"] = "ui", ms
		require.NoError(t, d.Call(ctx, op, req, timeout, nil), op)
	}
	var read pageState
	require.NoError(t, d.Call(ctx, "read", map[string]any{"session": "ui", "target": map[string]any{"label": "Name"}, "property": "value", "timeout_ms": ms}, timeout, &read))
	require.NotNil(t, read.Value)
	assert.Equal(t, "ada", *read.Value)
	require.NoError(t, d.Call(ctx, "read", map[string]any{"session": "ui", "target": map[string]any{"testid": "other"}, "attribute": "href", "timeout_ms": ms}, timeout, &read))
	assert.Equal(t, "/other", *read.Value)
	var missing map[string]any
	require.NoError(t, d.Call(ctx, "read", map[string]any{"session": "ui", "target": map[string]any{"testid": "other"}, "attribute": "missing", "timeout_ms": ms}, timeout, &missing))
	v, ok := missing["value"]
	assert.True(t, ok)
	assert.Nil(t, v, "a missing attribute reads as null")

	require.NoError(t, d.Call(ctx, "click", map[string]any{"session": "ui", "target": map[string]any{"role": "button", "name": "Sign in"}, "timeout_ms": ms}, timeout, &st))
	assert.Equal(t, "Done", st.Title, "the observation is the page after the navigation the click started")
	assert.Equal(t, srv.URL+"/done", st.URL)

	var q pageState
	require.NoError(t, d.Call(ctx, "query", map[string]any{"session": "ui", "target": map[string]any{"css": "#who"}, "want": []string{"text"}}, timeout, &q))
	assert.Equal(t, 1, q.Count)
	assert.True(t, q.Vis)
	assert.Equal(t, "Hello ada", q.Text)
	require.NoError(t, d.Call(ctx, "query", map[string]any{"session": "ui", "target": map[string]any{"text": "color g agree on"}}, timeout, &q))
	assert.Equal(t, 1, q.Count, "the select and checkbox were sent")
	require.NoError(t, d.Call(ctx, "query", map[string]any{"session": "ui", "target": map[string]any{"text": "nothing like this"}}, timeout, &q))
	assert.Equal(t, 0, q.Count)

	err := d.Call(ctx, "click", map[string]any{"session": "ui", "target": map[string]any{"role": "button", "name": "Missing"}, "timeout_ms": 300}, timeout, nil)
	var he *Error
	require.ErrorAs(t, err, &he)
	assert.Equal(t, "timeout", he.Code)
	assert.Contains(t, he.Message, "Timeout 300ms exceeded")

	require.NoError(t, d.Call(ctx, "press", map[string]any{"session": "ui", "key": "Tab", "timeout_ms": ms}, timeout, nil))
	require.NoError(t, d.Call(ctx, "close", map[string]any{"session": "ui"}, timeout, nil))
	dir := d.proc.dir
	require.NoError(t, d.Close(ctx))
	assert.NotContains(t, log.String(), secret, "the helper never logs a request's values")
	assert.Contains(t, log.String(), "fill ok")
	assertNothingRunsFrom(t, dir)
}

// Canceling a run mid-step stops the helper and leaves no browser.
func TestRealHelperCancelLeavesNoBrowser(t *testing.T) {
	d, _ := realDriver(t)
	srv := testSite(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	timeout := time.Minute
	require.NoError(t, d.Call(ctx, "open", map[string]any{"session": "ui", "timeout_ms": timeout.Milliseconds()}, timeout, nil))
	require.NoError(t, d.Call(ctx, "goto", map[string]any{"session": "ui", "url": srv.URL, "timeout_ms": timeout.Milliseconds()}, timeout, nil))
	dir := d.proc.dir
	require.NotEmpty(t, processesFrom(dir), "the browser runs from the helper's directory")
	go func() {
		time.Sleep(500 * time.Millisecond)
		cancel()
	}()
	err := d.Call(ctx, "click", map[string]any{"session": "ui", "target": map[string]any{"text": "never there"}, "timeout_ms": timeout.Milliseconds()}, timeout, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the browser helper was stopped")
	assertNothingRunsFrom(t, dir)
	require.NoError(t, d.Close(context.Background()))
}

// The helper killed outright, as by an OOM killer, leaves no browser
// once DART stops it.
func TestRealHelperKilledLeavesNoBrowser(t *testing.T) {
	d, _ := realDriver(t)
	timeout := time.Minute
	require.NoError(t, d.Call(context.Background(), "open", map[string]any{"session": "ui", "timeout_ms": timeout.Milliseconds()}, timeout, nil))
	dir := d.proc.dir
	require.NoError(t, d.proc.cmd.Process.Kill())
	<-d.proc.dead
	require.NoError(t, d.Close(context.Background()))
	assertNothingRunsFrom(t, dir)
}

func processesFrom(dir string) []string {
	var out []string
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err == nil && strings.Contains(string(data), dir) && !isZombieName(e.Name()) {
			out = append(out, e.Name()+" "+strings.ReplaceAll(string(data), "\x00", " ")[:min(120, len(data))])
		}
	}
	return out
}

func isZombieName(pid string) bool {
	data, err := os.ReadFile(filepath.Join("/proc", pid, "stat"))
	if err != nil {
		return true
	}
	f := strings.Fields(string(data))
	return len(f) > 2 && f[2] == "Z"
}

func assertNothingRunsFrom(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat("/proc"); err != nil {
		return
	}
	assert.Eventually(t, func() bool { return len(processesFrom(dir)) == 0 }, 10*time.Second, 100*time.Millisecond,
		"processes left: %v", processesFrom(dir))
}
