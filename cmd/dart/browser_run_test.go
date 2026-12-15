//go:build !windows

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/runrecord"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// needBrowser skips a test without Node and Playwright, which CI
// provides, with DART_PLAYWRIGHT_DIR. It gives the test a temporary
// directory of its own, where the browser helper's goes, so
// assertNoHelperLeft looks only for what the test started.
func needBrowser(t *testing.T) string {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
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
	return dir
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

// startFixtureApp builds and starts the fixture app with an admin
// password, and returns its URL.
func startFixtureApp(t *testing.T, password string) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("building the fixture app needs go: " + err.Error())
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "fixture-app")
	build := exec.Command(goBin, "build", "-o", bin, "../../examples/fixture-app")
	out, err := build.CombinedOutput()
	require.NoError(t, err, string(out))
	ctx, cancel := context.WithCancel(context.Background())
	app := exec.CommandContext(ctx, bin, "--listen", "127.0.0.1:0", "--data", filepath.Join(dir, "data.json"))
	app.Env = append(os.Environ(), "FIXTURE_ADMIN_PASSWORD="+password)
	stderr, err := app.StderrPipe()
	require.NoError(t, err)
	require.NoError(t, app.Start())
	t.Cleanup(func() {
		cancel()
		_ = app.Wait() // it was killed
	})
	addr := make(chan string, 1)
	go func() {
		s := bufio.NewScanner(stderr)
		re := regexp.MustCompile(`listening on (\S+),`)
		for s.Scan() {
			if m := re.FindStringSubmatch(s.Text()); m != nil {
				addr <- m[1]
			}
		}
	}()
	select {
	case a := <-addr:
		return "http://" + a
	case <-time.After(30 * time.Second):
		t.Fatal("the fixture app did not start")
	}
	return ""
}

// The browser example signs in through the fixture app's form, creates a
// deployment through its form and sees it in the list. The run records
// the driver and the helper's log, never the password, and leaves no
// helper or browser running.
func TestRunBrowserExample(t *testing.T) {
	pwDir := needBrowser(t)
	const password = "pw-S3CRET-browser-9"
	url := startFixtureApp(t, password)
	run := filepath.Join(t.TempDir(), "rec")
	env := localEnv(map[string]string{"DART_SECRET_FIXTURE_ADMIN_PASSWORD": password, "DART_PLAYWRIGHT_DIR": pwDir})
	code, stdout, stderr := runCLI(t, env, "../../examples/procedures/browser-signin.yaml",
		"--env-value", "app_url="+url, "--input", "name=campus-1", "--artifacts-dir", run)
	require.Equal(t, 0, code, stdout+stderr)
	assert.Contains(t, stdout, `✓ browser.visible (role cell "campus-1" (exact) visible)`)

	m, _ := checkRecord(t, run)
	require.Len(t, m.Drivers, 1)
	d := m.Drivers[0]
	assert.Equal(t, "playwright", d.Name)
	assert.Regexp(t, `^1\.\d+\.\d+`, d.Version)
	assert.Regexp(t, `^node \d+`, d.Runtime)
	assert.Equal(t, 1, d.Protocol)
	require.Len(t, d.Browsers, 1)
	assert.Equal(t, "chromium", d.Browsers[0].Engine)
	assert.Equal(t, []runrecord.ManifestSession{{Name: "ui", Kind: "browser"}}, m.Sessions)
	var log *runrecord.File
	for i := range m.Files {
		if m.Files[i].Path == "logs/browser-helper.log" {
			log = &m.Files[i]
		}
	}
	require.NotNil(t, log, "the helper's log is in the record")
	assert.Equal(t, "redacted", log.Sensitivity)

	var res struct {
		Steps []struct {
			ID      string          `json:"id"`
			Action  json.RawMessage `json:"action"`
			Outputs map[string]any  `json:"outputs"`
		} `json:"steps"`
	}
	data, err := os.ReadFile(filepath.Join(run, "results.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &res))
	last := res.Steps[len(res.Steps)-1]
	assert.Regexp(t, `^dep-\d{4}$`, last.Outputs["id"], "browser.read feeds outputs")

	assertNoSecretInRecord(t, run, password)
	assertNoHelperLeft(t)
}

// A decision point with live browser assertions polls the page: the
// first creation goes on, the second finds the name taken.
func TestRunBrowserDecision(t *testing.T) {
	pwDir := needBrowser(t)
	const password = "pw-S3CRET-decide-4"
	url := startFixtureApp(t, password)
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`outcomes:
  created: { default: true }
  name-taken:
    assert: [{ type: browser.visible, target: { role: alert } }]
    then:
      - { id: back, title: Back, action: { type: browser.click, target: { role: link, name: Back to deployments } },
          assert: [{ type: browser.visible, target: { role: cell, name: dup, exact: true } }] }
sessions:
  browser: { type: browser, base_url: "{{env.app_url}}" }
steps:
  - { id: open, title: Open, action: { type: browser.goto, url: /login } }
  - { id: user, title: User, action: { type: browser.fill, target: { label: Username }, value: admin } }
  - { id: pass, title: Pass, action: { type: browser.fill, target: { label: Password }, value: "{{secret.fixture_admin_password}}" } }
  - { id: in, title: In, action: { type: browser.click, target: { role: button, name: Sign in } } }
  - { id: new, title: New, action: { type: browser.goto, url: /deployments/new } }
  - { id: name, title: Name, action: { type: browser.fill, target: { label: Name }, value: dup } }
  - id: create
    title: Create
    action: { type: browser.click, target: { role: button, name: Create } }
    decide: { outcomes: [name-taken], timeout: 10s }
    assert: [{ type: browser.url, matches: /deployments$ }]
`)
	env := localEnv(map[string]string{"DART_SECRET_FIXTURE_ADMIN_PASSWORD": password, "DART_PLAYWRIGHT_DIR": pwDir})
	code, stdout, stderr := runCLI(t, env, p, "--env-value", "app_url="+url, "--artifacts-dir", filepath.Join(dir, "one"))
	require.Equal(t, 0, code, stdout+stderr)
	assert.Contains(t, stdout, "outcome created")

	code, stdout, stderr = runCLI(t, env, p, "--env-value", "app_url="+url, "--expect-outcome", "name-taken", "--artifacts-dir", filepath.Join(dir, "two"))
	require.Equal(t, 0, code, stdout+stderr)
	assert.Contains(t, stdout, "outcome name-taken")
	assert.Contains(t, stdout, `✓ browser.visible (role cell "dup" (exact) visible)`)
	assertNoSecretInRecord(t, filepath.Join(dir, "two"), password)
	assertNoHelperLeft(t)
}

// A fill whose target never appears fails with Playwright's error, which
// never carries the secret it was to fill in.
func TestRunBrowserFailureRedacts(t *testing.T) {
	pwDir := needBrowser(t)
	const password = "pw-S3CRET-fail-7"
	url := startFixtureApp(t, password)
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: open, title: Open, action: { type: browser.goto, url: "{{env.app_url}}/login" } }
  - { id: pass, title: Pass, action: { type: browser.fill, target: { label: "No such {{secret.fixture_admin_password}}" }, value: "{{secret.fixture_admin_password}}", timeout: 500ms } }
`)
	env := localEnv(map[string]string{"DART_SECRET_FIXTURE_ADMIN_PASSWORD": password, "DART_PLAYWRIGHT_DIR": pwDir})
	run := filepath.Join(dir, "rec")
	code, stdout, stderr := runCLI(t, env, p, "--env-value", "app_url="+url, "--artifacts-dir", run)
	assert.Equal(t, 5, code, stdout+stderr)
	assert.Contains(t, stdout, "browser.fill: locator.fill: Timeout 500ms exceeded")
	assert.NotContains(t, stdout+stderr, password)
	assert.Contains(t, stdout, "No such ***", "the target is redacted where the error echoes it")
	assertNoSecretInRecord(t, run, password)
	assertNoHelperLeft(t)
}

func assertNoSecretInRecord(t *testing.T, run, secret string) {
	t.Helper()
	require.NoError(t, filepath.WalkDir(run, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.NotContains(t, string(data), secret, path)
		return nil
	}))
}

// assertNoHelperLeft checks that no helper of the test's, or browser it
// started, still runs.
func assertNoHelperLeft(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/proc"); err != nil {
		return
	}
	dir := filepath.Join(os.Getenv("TMPDIR"), "dart-browser-")
	left := func() []string {
		var out []string
		entries, _ := os.ReadDir("/proc")
		for _, e := range entries {
			data, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
			if err != nil || !strings.Contains(string(data), dir) {
				continue
			}
			if stat, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat")); err == nil && strings.Contains(string(stat), ") Z ") {
				continue // ended, waiting to be reaped
			}
			out = append(out, e.Name())
		}
		return out
	}
	assert.Eventually(t, func() bool { return len(left()) == 0 }, 5*time.Second, 50*time.Millisecond, "processes left: %v", left())
}
