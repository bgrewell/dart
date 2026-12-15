package browser

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// snapshot is every file and directory under dir, with its mode and,
// for files, its content.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		v := info.Mode().String()
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			v += " " + string(data)
		}
		out[rel] = v
		return nil
	}))
	return out
}

// A failed or cancelled install leaves the bundle as it was, and no
// staging directory beside it: changing Playwright, adding an engine to
// the same Playwright, or downloading another Node.
func TestInstallFailureKeepsBundle(t *testing.T) {
	tests := []struct {
		name     string
		req      InstallRequest
		fail     string
		cancelOn string
		want     string
	}{
		{name: "npm fails", req: InstallRequest{Engines: []string{"chromium"}, Playwright: "9.9.9"},
			fail: "playwright@9.9.9", want: "npm install playwright@9.9.9: exit status 1"},
		{name: "the browsers fail", req: InstallRequest{Engines: []string{"chromium"}, Playwright: "9.9.9"},
			fail: "cli.js install", want: "playwright install chromium: exit status 1"},
		{name: "another engine fails", req: InstallRequest{Engines: []string{"chromium", "firefox"}, Playwright: "1.64.1"},
			fail: "cli.js install", want: "playwright install firefox: exit status 1"},
		{name: "cancelled in npm", req: InstallRequest{Engines: []string{"chromium"}, Playwright: "9.9.9"},
			cancelOn: "playwright@9.9.9", want: "npm install playwright@9.9.9: interrupted: context canceled"},
		{name: "cancelled in the browsers", req: InstallRequest{Engines: []string{"chromium"}, Playwright: "9.9.9"},
			cancelOn: "cli.js install", want: "playwright install chromium: interrupted: context canceled"},
		{name: "cancelled adding an engine", req: InstallRequest{Engines: []string{"firefox"}, Playwright: "1.64.1"},
			cancelOn: "cli.js install", want: "playwright install firefox: interrupted: context canceled"},
		{name: "Node fails", req: InstallRequest{Engines: []string{"chromium"}, Playwright: "1.64.1", Node: "22"},
			want: "SHASUMS256.txt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "bundle")
			f := &fakeTools{}
			in := fakeInstaller(f, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
			_, err := in.Install(context.Background(), InstallRequest{Dir: dir, Engines: []string{"chromium"}, Playwright: "1.64.1"})
			require.NoError(t, err)
			before := snapshot(t, dir)
			require.Contains(t, before, filepath.Join(BundleBrowsersDir, "chromium-1"))

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.fail, f.cancelOn, f.cancel = tt.fail, tt.cancelOn, cancel
			// Node's index cannot be had, so asking for Node fails
			in.NodeDistURL = "http://127.0.0.1:1"
			req := tt.req
			req.Dir = dir
			_, err = in.Install(ctx, req)
			var ie *InstallError
			require.ErrorAs(t, err, &ie)
			assert.Contains(t, err.Error(), tt.want)
			assert.Equal(t, before, snapshot(t, dir), "the bundle is as it was")
			assertNoStaging(t, dir)
		})
	}
}

// A cancel after the last command, before anything is moved into the
// bundle, still leaves it as it was.
func TestInstallCancelledBeforeCommit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bundle")
	f := &fakeTools{}
	in := fakeInstaller(f, time.Now())
	_, err := in.Install(context.Background(), InstallRequest{Dir: dir, Engines: []string{"chromium"}, Playwright: "1.64.1"})
	require.NoError(t, err)
	before := snapshot(t, dir)

	ctx, cancel := context.WithCancel(context.Background())
	in.Run = func(cmd *exec.Cmd) error {
		err := f.run(cmd)
		if filepath.Base(cmd.Args[1]) == "cli.js" {
			cancel()
		}
		return err
	}
	_, err = in.Install(ctx, InstallRequest{Dir: dir, Engines: []string{"chromium"}, Playwright: "1.65.2"})
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, before, snapshot(t, dir))
	assertNoStaging(t, dir)
}

// Moving a staged install in, a move that fails undoes those made, so
// the bundle is as it was.
func TestStagedCommitUndoes(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory that cannot be written to")
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "bundle")
	staging := filepath.Join(parent, ".bundle-staging-1")
	for _, p := range []string{
		filepath.Join(dir, "node_modules", "playwright", "package.json"),
		filepath.Join(dir, BundleManifestName),
		filepath.Join(staging, "node_modules", "playwright", "package.json"),
	} {
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(p), 0o644))
	}
	// The bundle's browsers cannot be written to, so the new engine
	// cannot be moved in, after node_modules has been
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "browsers"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(staging, "browsers"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(staging, "browsers", "new"), nil, 0o644))
	require.NoError(t, os.Chmod(filepath.Join(dir, "browsers"), 0o555))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "browsers"), 0o755) })
	before := snapshot(t, dir)

	st := &staged{dir: dir, staging: staging, replace: []string{"node_modules"}, merge: "browsers", say: t.Logf}
	err := st.commit(BundleManifest{Playwright: "1.65.2"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "moving the install into "+dir)
	assert.Equal(t, before, snapshot(t, dir))
	assertNoStaging(t, dir)
}

// Links Playwright keeps to the packages that use its browsers, naming a
// package in the staging directory, are made to name the one in the
// bundle; others are left alone.
func TestRelink(t *testing.T) {
	parent := t.TempDir()
	dir, staging := filepath.Join(parent, "bundle"), filepath.Join(parent, ".bundle-staging-1")
	links := filepath.Join(staging, "browsers", ".links")
	require.NoError(t, os.MkdirAll(links, 0o755))
	name := func(p string) string { s := sha1.Sum([]byte(p)); return hex.EncodeToString(s[:]) }
	stagedPkg := filepath.Join(staging, "node_modules", "playwright-core")
	other := "/elsewhere/node_modules/playwright-core"
	require.NoError(t, os.WriteFile(filepath.Join(links, name(stagedPkg)), []byte(stagedPkg), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(links, name(other)), []byte(other), 0o644))

	require.NoError(t, relink(filepath.Join(staging, "browsers"), staging, dir))
	pkg := filepath.Join(dir, "node_modules", "playwright-core")
	assert.Equal(t, map[string]string{
		".":         "drwxr-xr-x",
		name(pkg):   "-rw-r--r-- " + pkg,
		name(other): "-rw-r--r-- " + other,
	}, snapshot(t, links))

	assert.NoError(t, relink(filepath.Join(parent, "none"), staging, dir), "no browsers, no links")
}
