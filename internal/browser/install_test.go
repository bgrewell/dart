package browser

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeTools stands in for npm and Playwright's installer: it records each
// command and does what the real one would leave behind.
type fakeTools struct {
	commands []string
	envs     [][]string
	fail     string
	// cancel, when set, is called when a command contains cancelOn, which
	// then fails as cancelled after doing half its work
	cancel   context.CancelFunc
	cancelOn string
}

func (f *fakeTools) run(cmd *exec.Cmd) error {
	line := strings.Join(cmd.Args, " ")
	f.commands = append(f.commands, line+" (in "+cmd.Dir+")")
	f.envs = append(f.envs, cmd.Env)
	if f.fail != "" && strings.Contains(line, f.fail) {
		return errors.New("exit status 1")
	}
	if f.cancelOn != "" && strings.Contains(line, f.cancelOn) {
		defer f.cancel()
		f.cancelOn = ""
		if err := f.run(cmd); err != nil {
			return err
		}
		return context.Canceled
	}
	for _, a := range cmd.Args {
		if v, ok := strings.CutPrefix(a, "playwright@"); ok {
			pkg := filepath.Join(cmd.Dir, "node_modules", "playwright")
			if err := os.MkdirAll(pkg, 0o755); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(pkg, "package.json"), []byte(`{"name":"playwright","version":"`+v+`"}`), 0o644)
		}
	}
	if i := indexOf(cmd.Args, "install"); i > 0 && strings.HasSuffix(cmd.Args[i-1], "cli.js") {
		browsers := lookupVar(cmd.Env, "PLAYWRIGHT_BROWSERS_PATH")
		for _, e := range cmd.Args[i+1:] {
			if err := os.MkdirAll(filepath.Join(browsers, e+"-1"), 0o755); err != nil {
				return err
			}
		}
	}
	return nil
}

// unstaged replaces the path of a staging directory beside the bundle
// dir, in each of lines, with <staging>.
func unstaged(dir string, lines ...string) []string {
	staging := regexp.MustCompile(regexp.QuoteMeta(filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+"-staging-")) + `[0-9]+`)
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = staging.ReplaceAllString(l, "<staging>")
	}
	return out
}

// assertNoStaging asserts that no staging directory is left beside the
// bundle dir.
func assertNoStaging(t *testing.T, dir string) {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+"-staging-*"))
	require.NoError(t, err)
	assert.Empty(t, left, "a staging directory is left beside the bundle")
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

func fakeInstaller(f *fakeTools, now time.Time) *Installer {
	return &Installer{
		LookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		Run:      f.run,
		Env:      []string{"PATH=/usr/bin", "PLAYWRIGHT_BROWSERS_PATH=/elsewhere"},
		GOOS:     "linux", GOARCH: "amd64",
		Now: func() time.Time { return now },
	}
}

func readManifest(t *testing.T, dir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, BundleManifestName))
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(data, &m))
	return m
}

// A first install runs npm, then Playwright's installer with the bundle's
// browsers directory, and writes dart-browser.json; again, with the same
// versions, it runs nothing; another engine installs that engine alone;
// another Playwright replaces Playwright and its browsers.
func TestInstall(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bundle")
	f := &fakeTools{}
	in := fakeInstaller(f, time.Date(2026, 12, 15, 10, 0, 0, 500, time.UTC))
	ctx := context.Background()
	req := InstallRequest{Dir: dir, Engines: []string{"chromium"}, Playwright: "1.65.2", DART: "v0.9.0"}

	res, err := in.Install(ctx, req)
	require.NoError(t, err)
	assert.True(t, res.Changed)
	cli := filepath.Join(dir, "node_modules", "playwright", "cli.js")
	assert.Equal(t, []string{
		"/usr/bin/npm install --no-audit --no-fund --save-exact playwright@1.65.2 (in <staging>)",
		"/usr/bin/node <staging>/node_modules/playwright/cli.js install chromium (in <staging>)",
	}, unstaged(dir, f.commands...))
	assert.Equal(t, []string{"<staging>/browsers"}, unstaged(dir, lookupVar(f.envs[1], "PLAYWRIGHT_BROWSERS_PATH")))
	assertNoStaging(t, dir)
	assert.Equal(t, map[string]any{"playwright": "1.65.2", "engines": []any{"chromium"}, "dart_version": "v0.9.0", "installed_at": "2026-12-15T10:00:00Z"}, readManifest(t, dir))
	_, err = os.Stat(filepath.Join(dir, "package.json"))
	assert.NoError(t, err, "npm installs into the bundle's own node_modules")

	f.commands = nil
	res, err = in.Install(ctx, req)
	require.NoError(t, err)
	assert.False(t, res.Changed)
	assert.Empty(t, f.commands, "the same versions again: nothing runs")
	assert.Equal(t, "2026-12-15T10:00:00Z", readManifest(t, dir)["installed_at"], "nor is the manifest rewritten")

	req.Engines = []string{"firefox", "chromium"}
	res, err = in.Install(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, []string{"/usr/bin/node " + cli + " install firefox (in <staging>)"}, unstaged(dir, f.commands...))
	assertNoStaging(t, dir)
	assert.Equal(t, []any{"chromium", "firefox"}, readManifest(t, dir)["engines"])
	assert.Equal(t, []string{"firefox"}, res.Did)

	f.commands = nil
	req.Playwright, req.Engines = "1.66.0", []string{"webkit"}
	_, err = in.Install(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"/usr/bin/npm install --no-audit --no-fund --save-exact playwright@1.66.0 (in <staging>)",
		"/usr/bin/node <staging>/node_modules/playwright/cli.js install webkit (in <staging>)",
	}, unstaged(dir, f.commands...))
	assertNoStaging(t, dir)
	entries, err := os.ReadDir(filepath.Join(dir, BundleBrowsersDir))
	require.NoError(t, err)
	require.Len(t, entries, 1, "the old version's browsers are removed")
	assert.Equal(t, "webkit-1", entries[0].Name())
	m := readManifest(t, dir)
	assert.Equal(t, "1.66.0", m["playwright"])
	assert.Equal(t, []any{"webkit"}, m["engines"])
}

// Missing tools and failing commands are install errors, which say what
// to do.
func TestInstallErrors(t *testing.T) {
	ctx := context.Background()
	req := func(dir string) InstallRequest {
		return InstallRequest{Dir: dir, Engines: []string{"chromium"}, Playwright: "1.65.2"}
	}
	tests := []struct {
		name    string
		missing string
		fail    string
		want    string
	}{
		{"no npm", "npm", "", "npm was not found on PATH; install npm, which comes with Node, or give --node <version> to download Node, with its npm, into the directory"},
		{"no node", "node", "", "node was not found on PATH; install Node 20 or later, or give --node <version> to download Node into the directory"},
		{"npm fails", "", "npm install", "npm install playwright@1.65.2: exit status 1; dart browser install needs the npm registry, or a mirror npm is configured for, while it installs"},
		{"the browsers fail", "", "cli.js install", "playwright install chromium: exit status 1; the browsers are downloaded from Playwright's CDN, or PLAYWRIGHT_DOWNLOAD_HOST"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "bundle")
			f := &fakeTools{fail: tt.fail}
			in := fakeInstaller(f, time.Now())
			in.LookPath = func(name string) (string, error) {
				if name == tt.missing {
					return "", exec.ErrNotFound
				}
				return "/usr/bin/" + name, nil
			}
			_, err := in.Install(ctx, req(dir))
			var ie *InstallError
			require.ErrorAs(t, err, &ie)
			assert.EqualError(t, err, tt.want)
			_, statErr := os.Stat(filepath.Join(dir, BundleManifestName))
			assert.True(t, os.IsNotExist(statErr), "no manifest for a failed install")
		})
	}
}

// With a Node of its own, the bundle's npm and node do the installing,
// with the bundle's node first on PATH.
func TestInstallWithBundledNode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bundle")
	node := BundleNode(dir, "linux")
	require.NoError(t, os.MkdirAll(filepath.Dir(node), 0o755))
	require.NoError(t, os.WriteFile(node, []byte("#!/bin/sh\n"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, BundleManifestName), []byte(`{"node":"22.1.0","engines":[]}`), 0o644))
	f := &fakeTools{}
	in := fakeInstaller(f, time.Now())
	in.LookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	res, err := in.Install(context.Background(), InstallRequest{Dir: dir, Engines: []string{"chromium"}, Playwright: "1.65.2"})
	require.NoError(t, err)
	npmCLI := filepath.Join(dir, "node", "lib", "node_modules", "npm", "bin", "npm-cli.js")
	assert.Equal(t, node+" "+npmCLI+" install --no-audit --no-fund --save-exact playwright@1.65.2 (in <staging>)", unstaged(dir, f.commands[0])[0])
	assert.True(t, strings.HasPrefix(f.commands[1], node+" "), f.commands[1])
	assert.Equal(t, filepath.Dir(node)+string(os.PathListSeparator)+"/usr/bin", lookupVar(f.envs[0], "PATH"))
	assert.Equal(t, "22.1.0", res.Manifest.Node, "the bundle keeps its Node")
}
