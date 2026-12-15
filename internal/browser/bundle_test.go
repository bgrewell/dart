package browser

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManagedDir(t *testing.T) {
	env := func(vars map[string]string) func(string) string { return func(k string) string { return vars[k] } }
	home := func(dir string, err error) func() (string, error) { return func() (string, error) { return dir, err } }
	tests := []struct {
		name  string
		vars  map[string]string
		home  func() (string, error)
		cache func() (string, error)
		goos  string
		want  string
	}{
		{"XDG_CACHE_HOME", map[string]string{"XDG_CACHE_HOME": "/xdg"}, home("/home/u", nil), home("/c", nil), "linux", filepath.Join("/xdg", "dart", "browser")},
		{"a relative XDG_CACHE_HOME is ignored", map[string]string{"XDG_CACHE_HOME": "rel"}, home("/home/u", nil), home("/c", nil), "linux", filepath.Join("/home/u", ".cache", "dart", "browser")},
		{"home", nil, home("/home/u", nil), home("/c", nil), "freebsd", filepath.Join("/home/u", ".cache", "dart", "browser")},
		{"no home", nil, home("", errors.New("no home")), home("/c", nil), "linux", ""},
		{"macOS", map[string]string{"XDG_CACHE_HOME": "/xdg"}, home("/Users/u", nil), home("/Users/u/Library/Caches", nil), "darwin", filepath.Join("/Users/u/Library/Caches", "dart", "browser")},
		{"Windows", nil, home(`C:\u`, nil), home(`C:\u\AppData\Local`, nil), "windows", filepath.Join(`C:\u\AppData\Local`, "dart", "browser")},
		{"Windows without a cache dir", nil, home(`C:\u`, nil), home("", errors.New("none")), "windows", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ManagedDir(env(tt.vars), tt.home, tt.cache, tt.goos))
		})
	}
}

// makeBundle makes dir hold Playwright, and, when bundle is set, a
// dart-browser.json, and, with node, a node binary.
func makeBundle(t *testing.T, dir string, bundle, node bool) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "node_modules", "playwright"), 0o755))
	if bundle {
		require.NoError(t, os.WriteFile(filepath.Join(dir, BundleManifestName), []byte(`{"playwright":"1.65.2","engines":["chromium"],"dart_version":"dev","installed_at":"2026-12-15T00:00:00Z"}`), 0o644))
	}
	if node {
		p := BundleNode(dir, runtime.GOOS)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755))
	}
	return dir
}

// The places are DART_PLAYWRIGHT_DIR, DART_BROWSER_DIR and the managed
// directory, then the search directories; without the two new ones, the
// order is what it was.
func TestPlacesOrder(t *testing.T) {
	old := Options{PlaywrightDir: "/pw", SearchDirs: []string{"/p", "/w", "/p"}}
	assert.Equal(t, []map[string]any{{"dir": "/pw", "exact": true}, {"dir": "/p"}, {"dir": "/w"}}, (&Driver{opts: old}).searchPlaces(),
		"no managed dir and no DART_BROWSER_DIR: the order is unchanged")
	assert.Equal(t, []map[string]any{{"dir": "/p"}, {"dir": "/w"}}, (&Driver{opts: Options{SearchDirs: []string{"/p", "/w"}}}).searchPlaces())

	all := Options{PlaywrightDir: "/pw", BrowserDir: "/b", ManagedDir: "/m", SearchDirs: []string{"/p", "/w"}}
	assert.Equal(t, []map[string]any{{"dir": "/pw", "exact": true}, {"dir": "/b", "exact": true}, {"dir": "/m", "exact": true}, {"dir": "/p"}, {"dir": "/w"}},
		(&Driver{opts: all}).searchPlaces())
	for dir, want := range map[string][2]string{"/pw": {SourceEnv, "DART_PLAYWRIGHT_DIR"}, "/b": {SourceEnv, "DART_BROWSER_DIR"}, "/m": {SourceManaged, ""},
		"/p": {SourceNodeResolution, ""}, "/elsewhere": {SourceNodeResolution, ""}} {
		source, envVar := all.sourceOf(dir)
		assert.Equal(t, want, [2]string{source, envVar}, dir)
	}
}

// The first directory DART names that holds Playwright decides: a
// bundle's gives the helper its browsers, and its node unless DART_NODE
// names one.
func TestResolve(t *testing.T) {
	root := t.TempDir()
	bundle := makeBundle(t, filepath.Join(root, "bundle"), true, true)
	bare := makeBundle(t, filepath.Join(root, "bare"), false, false)
	noNode := makeBundle(t, filepath.Join(root, "no-node"), true, false)
	empty := filepath.Join(root, "empty")
	require.NoError(t, os.MkdirAll(empty, 0o755))

	tests := []struct {
		name                       string
		opts                       Options
		node, nodeSource, bundleAt string
	}{
		{"nothing named", Options{SearchDirs: []string{root}}, "node", "PATH", ""},
		{"DART_BROWSER_DIR, a bundle with node", Options{BrowserDir: bundle}, BundleNode(bundle, runtime.GOOS), "bundle", bundle},
		{"DART_NODE wins over the bundle's", Options{Node: "/usr/bin/node22", BrowserDir: bundle}, "/usr/bin/node22", "DART_NODE", bundle},
		{"a bundle without node", Options{BrowserDir: noNode}, "node", "PATH", noNode},
		{"DART_PLAYWRIGHT_DIR first, not a bundle", Options{PlaywrightDir: bare, BrowserDir: bundle}, "node", "PATH", ""},
		{"a DART_PLAYWRIGHT_DIR without Playwright is passed over", Options{PlaywrightDir: empty, BrowserDir: bundle}, BundleNode(bundle, runtime.GOOS), "bundle", bundle},
		{"the managed directory", Options{ManagedDir: bundle}, BundleNode(bundle, runtime.GOOS), "bundle", bundle},
		{"DART_BROWSER_DIR before the managed directory", Options{BrowserDir: noNode, ManagedDir: bundle}, "node", "PATH", noNode},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := tt.opts.Resolve()
			assert.Equal(t, tt.node, r.Node)
			assert.Equal(t, tt.nodeSource, r.NodeSource)
			assert.Equal(t, tt.bundleAt, r.Bundle)
			if tt.bundleAt == "" {
				assert.Empty(t, r.BrowsersPath)
				assert.Nil(t, r.Manifest)
			} else {
				assert.Equal(t, filepath.Join(tt.bundleAt, BundleBrowsersDir), r.BrowsersPath)
				assert.Equal(t, "1.65.2", r.Manifest.Playwright)
			}
		})
	}
}

func TestReadBundle(t *testing.T) {
	dir := t.TempDir()
	_, err := ReadBundle(dir)
	assert.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, os.WriteFile(filepath.Join(dir, BundleManifestName), []byte("{"), 0o644))
	_, err = ReadBundle(dir)
	assert.ErrorContains(t, err, BundleManifestName)
}
