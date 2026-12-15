//go:build !windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/browser"
	"github.com/bgrewell/dart/internal/exitcode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeNPM installs the playwright@<version> it is given into the
// working directory's node_modules, and logs its arguments.
const fakeNPM = `#!/bin/sh
echo "npm $*" >> "$FAKE_LOG"
for a in "$@"; do
  case "$a" in playwright@*)
    mkdir -p node_modules/playwright
    printf '{"name":"playwright","version":"%s"}\n' "${a#playwright@}" > node_modules/playwright/package.json;;
  esac
done
`

// fakeNode is node: --version, Playwright's installer, which makes a
// directory per engine in PLAYWRIGHT_BROWSERS_PATH, and the browser
// helper, which answers hello, browsers and shutdown on its answers fd.
const fakeNode = `#!/bin/sh
case "$1" in --version) echo "${FAKE_NODE_VERSION:-v22.6.0}"; exit 0;; esac
case "$1" in *cli.js)
  cli="$(basename "$1")"; shift
  echo "node $cli $* browsers=$PLAYWRIGHT_BROWSERS_PATH" >> "$FAKE_LOG"
  if [ "$1" = install ]; then shift; for e in "$@"; do mkdir -p "$PLAYWRIGHT_BROWSERS_PATH/$e-1"; done; exit 0; fi;;
esac
fd="${DART_HELPER_ANSWERS_FD:-1}"
read -r hello
printf '%s\n' "{\"id\":1,\"result\":{\"protocol\":1,\"node\":\"22.6.0\",\"playwright\":\"1.65.2\",\"playwright_package\":\"playwright\",\"playwright_dir\":\"$FAKE_PW_DIR/node_modules/playwright\",\"playwright_from\":\"$FAKE_PW_DIR\",\"capabilities\":[\"hello\",\"browsers\",\"shutdown\"]}}" >&"$fd"
read -r browsers
printf '%s\n' "{\"id\":2,\"result\":{\"browsers_path\":\"$PLAYWRIGHT_BROWSERS_PATH\",\"engines\":{\"chromium\":{\"installed\":${FAKE_CHROMIUM:-true},\"executable\":\"/b/chrome\"},\"firefox\":{\"installed\":false,\"executable\":\"/b/firefox\"}}}}" >&"$fd"
read -r shutdown
printf '%s\n' '{"id":3,"result":{}}' >&"$fd"
`

// fakeTools puts npm and node on PATH, logging to the returned file.
func fakeTools(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "npm"), []byte(fakeNPM), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "node"), []byte(fakeNode), 0o755))
	log := filepath.Join(t.TempDir(), "log")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_LOG", log)
	for _, v := range []string{"DART_NODE", "DART_PLAYWRIGHT_DIR", "DART_BROWSER_DIR", "PLAYWRIGHT_BROWSERS_PATH"} {
		t.Setenv(v, "")
		require.NoError(t, os.Unsetenv(v))
	}
	return log
}

func browserCLI(t *testing.T, managed string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	wd := t.TempDir()
	code := browserCommand(context.Background(), args, &out, &errOut, browserCmdEnv{
		lookupEnv:  os.LookupEnv,
		environ:    os.Environ,
		managedDir: func() string { return managed },
		getwd:      func() (string, error) { return wd, nil },
		installer:  &browser.Installer{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH},
	})
	return code, out.String(), errOut.String()
}

func TestBrowserUsage(t *testing.T) {
	fakeTools(t)
	tests := []struct {
		args []string
		want string
	}{
		{nil, "no command given: install or check"},
		{[]string{"uninstall"}, `unknown command "uninstall": use install or check`},
		{[]string{"install", "--engine", "chromium,edge"}, `--engine "edge" must be one of chromium, firefox, webkit`},
		{[]string{"install", "--playwright", "latest"}, `--playwright "latest" is not an exact version, such as 1.65.2`},
		{[]string{"install", "--node", "lts"}, `--node "lts" is not a Node version, such as 22.12.0, or 22 for the latest 22.x`},
		{[]string{"install", "extra"}, `unexpected argument "extra"`},
		{[]string{"install", "--bogus"}, "-bogus"},
		{[]string{"check", "--yaml"}, "-yaml"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			code, _, stderr := browserCLI(t, "", tt.args...)
			assert.Equal(t, exitcode.Usage, code)
			assert.Contains(t, stderr, tt.want)
			assert.Contains(t, stderr, "Usage: dart browser install")
		})
	}
	code, stdout, _ := browserCLI(t, "", "--help")
	assert.Equal(t, 0, code)
	assert.Contains(t, stdout, "dart browser check")
	code, _, stderr := browserCLI(t, "", "install")
	assert.Equal(t, exitcode.Usage, code)
	assert.Contains(t, stderr, "no default directory can be found")
}

// dart browser install with npm and node on PATH: it installs into the
// managed directory by default, then into --dir; again, it changes
// nothing; and dart browser check sees the bundle.
func TestBrowserInstallAndCheck(t *testing.T) {
	log := fakeTools(t)
	managed := filepath.Join(t.TempDir(), "cache", "dart", "browser")
	code, stdout, stderr := browserCLI(t, managed, "install")
	require.Equal(t, 0, code, stdout+stderr)
	assert.Equal(t, "installed in "+managed+": Playwright 1.65.2, chromium\nDART uses it by default; dart browser check says what browser steps will use\n", stdout)
	m, err := browser.ReadBundle(managed)
	require.NoError(t, err)
	assert.Equal(t, "1.65.2", m.Playwright)
	assert.Equal(t, []string{"chromium"}, m.Engines)
	assert.Equal(t, version, m.DART)

	dir := filepath.Join(t.TempDir(), "dart-browser")
	require.NoError(t, os.WriteFile(log, nil, 0o644))
	code, stdout, stderr = browserCLI(t, managed, "install", "--dir", dir, "--engine", "chromium,firefox", "--engine", "webkit", "--playwright", "1.65.1")
	require.Equal(t, 0, code, stdout+stderr)
	assert.Contains(t, stdout, "installed in "+dir+": Playwright 1.65.1, chromium, firefox, webkit\nuse it with: export DART_BROWSER_DIR="+dir+"\n")
	data, err := os.ReadFile(log)
	require.NoError(t, err)
	staging := regexp.MustCompile(regexp.QuoteMeta(filepath.Join(filepath.Dir(dir), ".dart-browser-staging-")) + `[0-9]+`)
	assert.Equal(t, "npm install --no-audit --no-fund --save-exact playwright@1.65.1\n"+
		"node cli.js install chromium firefox webkit browsers=<staging>/browsers\n", staging.ReplaceAllString(string(data), "<staging>"))
	left, err := filepath.Glob(filepath.Join(filepath.Dir(dir), ".dart-browser-staging-*"))
	require.NoError(t, err)
	assert.Empty(t, left, "a staging directory is left beside the bundle")

	require.NoError(t, os.WriteFile(log, nil, 0o644))
	code, stdout, _ = browserCLI(t, managed, "install", "--dir", dir, "--engine", "webkit", "--playwright", "1.65.1")
	require.Equal(t, 0, code)
	assert.True(t, strings.HasPrefix(stdout, "up to date in "+dir+": Playwright 1.65.1, chromium, firefox, webkit\n"), stdout)
	data, err = os.ReadFile(log)
	require.NoError(t, err)
	assert.Empty(t, string(data), "nothing runs")

	// check: DART_BROWSER_DIR's bundle, with its browsers
	t.Setenv("DART_BROWSER_DIR", dir)
	t.Setenv("FAKE_PW_DIR", dir)
	code, stdout, stderr = browserCLI(t, managed, "check")
	require.Equal(t, 0, code, stdout+stderr)
	nodePath := strings.TrimSpace(firstLine(t, stdout))
	assert.Regexp(t, `^node:\s+/\S+/node 22\.6\.0 \(from PATH\)$`, nodePath)
	assert.Contains(t, stdout, "playwright:  playwright 1.65.2 in "+dir+"/node_modules/playwright (from env, DART_BROWSER_DIR)\n")
	assert.Contains(t, stdout, "bundle:      "+dir+"\n")
	assert.Contains(t, stdout, "browsers:    "+filepath.Join(dir, "browsers")+"\n")
	assert.Contains(t, stdout, "  chromium   installed  /b/chrome\n  firefox    missing\n")
	assert.True(t, strings.HasSuffix(stdout, "browser steps can run\n"), stdout)

	code, stdout, _ = browserCLI(t, managed, "check", "--json")
	require.Equal(t, 0, code)
	var r checkReport
	require.NoError(t, json.Unmarshal([]byte(stdout), &r))
	assert.True(t, r.Usable)
	assert.Equal(t, "env", r.Playwright.Source)
	assert.Equal(t, "DART_BROWSER_DIR", r.Playwright.EnvVar)
	assert.Equal(t, dir, r.Bundle)
	assert.Equal(t, map[string]checkEngine{"chromium": {Installed: true, Executable: "/b/chrome"}, "firefox": {Executable: "/b/firefox"}}, r.Engines)

	// Without DART_BROWSER_DIR, the managed directory
	require.NoError(t, os.Unsetenv("DART_BROWSER_DIR"))
	t.Setenv("FAKE_PW_DIR", managed)
	code, stdout, _ = browserCLI(t, managed, "check", "--json")
	require.Equal(t, 0, code, stdout)
	require.NoError(t, json.Unmarshal([]byte(stdout), &r))
	assert.Equal(t, "managed", r.Playwright.Source)
	assert.Equal(t, filepath.Join(managed, "browsers"), r.BrowsersPath)
}

func firstLine(t *testing.T, s string) string {
	t.Helper()
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// check exits 5, with a hint, when browser steps could not run: no
// browser installed, or no Node that can run the helper.
func TestBrowserCheckUnusable(t *testing.T) {
	fakeTools(t)
	dir := t.TempDir()
	t.Setenv("FAKE_PW_DIR", dir)
	t.Setenv("FAKE_CHROMIUM", "false")
	code, stdout, _ := browserCLI(t, "", "check")
	assert.Equal(t, exitcode.Infrastructure, code)
	assert.Contains(t, stdout, "hint:        no browser is installed for Playwright 1.65.2: run dart browser install, or npx playwright install chromium\n")
	assert.True(t, strings.HasSuffix(stdout, "browser steps cannot run\n"), stdout)

	t.Setenv("FAKE_NODE_VERSION", "v18.20.0")
	code, stdout, _ = browserCLI(t, "", "check", "--json")
	assert.Equal(t, exitcode.Infrastructure, code)
	var r checkReport
	require.NoError(t, json.Unmarshal([]byte(stdout), &r))
	assert.False(t, r.Usable)
	assert.Contains(t, r.Error, "browser steps need Node 20 or later")
	assert.Equal(t, []string{"dart browser install installs Playwright and its browsers where DART finds them, with --node to bring Node too"}, r.Hints)
}

// Without npm, install is an infrastructure error that says what to do.
func TestBrowserInstallWithoutNPM(t *testing.T) {
	fakeTools(t)
	bin := t.TempDir()
	require.NoError(t, os.Symlink("/bin/sh", filepath.Join(bin, "sh")))
	t.Setenv("PATH", bin)
	code, _, stderr := browserCLI(t, "", "install", "--dir", filepath.Join(t.TempDir(), "b"))
	assert.Equal(t, exitcode.Infrastructure, code)
	assert.Equal(t, "dart browser install: node was not found on PATH; install Node 20 or later, or give --node <version> to download Node into the directory\n", stderr)
}

// A Playwright older than DART supports is a usage error, before
// anything is installed.
func TestBrowserInstallTooOld(t *testing.T) {
	log := fakeTools(t)
	dir := filepath.Join(t.TempDir(), "dart-browser")
	for _, v := range []string{"1.64.1", "1.65.0-alpha"} {
		t.Run(v, func(t *testing.T) {
			code, _, stderr := browserCLI(t, "", "install", "--dir", dir, "--playwright", v)
			if v == "1.65.0-alpha" {
				// a pre-release counts as its release, as the driver's check does
				assert.Equal(t, exitcode.Passed, code, stderr)
				return
			}
			assert.Equal(t, exitcode.Usage, code)
			assert.Contains(t, stderr, "dart browser: --playwright 1.64.1 is older than 1.65.0, the oldest DART supports\n")
			_, err := os.Stat(log)
			assert.True(t, os.IsNotExist(err), "nothing ran")
			_, err = os.Stat(dir)
			assert.True(t, os.IsNotExist(err), "nothing was made")
		})
	}
}
