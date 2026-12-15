package browser

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// BundleManifestName is the file dart browser install writes in the
// directory it installs into, which makes that directory a bundle: its
// own Playwright, its browsers in browsers/, and its Node in node/ when
// one was installed.
const BundleManifestName = "dart-browser.json"

// BundleBrowsersDir is where a bundle keeps its browsers, which the
// helper is told with PLAYWRIGHT_BROWSERS_PATH.
const BundleBrowsersDir = "browsers"

// BundleNodeDir is where a bundle keeps its Node, when it has one.
const BundleNodeDir = "node"

// BundleManifest is what dart-browser.json says of a bundle.
type BundleManifest struct {
	// Playwright is the playwright package's version, in node_modules.
	Playwright string `json:"playwright"`
	// Engines are the browser engines installed in browsers/.
	Engines []string `json:"engines"`
	// Node is the version of the Node in node/, when there is one.
	Node string `json:"node,omitempty"`
	// DART is the version of DART that installed it.
	DART        string    `json:"dart_version"`
	InstalledAt time.Time `json:"installed_at"`
}

// ReadBundle reads a directory's dart-browser.json. A directory without
// one is not a bundle: the error is fs.ErrNotExist.
func ReadBundle(dir string) (*BundleManifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, BundleManifestName))
	if err != nil {
		return nil, err
	}
	m := &BundleManifest{}
	if err := json.Unmarshal(data, m); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, BundleManifestName), err)
	}
	return m, nil
}

// BundleNode is the node binary in a bundle's node/ directory, for the
// operating system goos.
func BundleNode(dir, goos string) string {
	if goos == "windows" {
		return filepath.Join(dir, BundleNodeDir, "node.exe")
	}
	return filepath.Join(dir, BundleNodeDir, "bin", "node")
}

// ManagedDir is the directory dart browser install uses when given no
// --dir: $XDG_CACHE_HOME/dart/browser, else ~/.cache/dart/browser, on
// Linux and the other Unix systems; on macOS and Windows, dart/browser
// in the user's cache directory (os.UserCacheDir). It is "" when none can
// be found.
func ManagedDir(getenv func(string) string, home, userCache func() (string, error), goos string) string {
	if goos == "darwin" || goos == "windows" {
		if dir, err := userCache(); err == nil && dir != "" {
			return filepath.Join(dir, "dart", "browser")
		}
		return ""
	}
	if xdg := getenv("XDG_CACHE_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "dart", "browser")
	}
	if h, err := home(); err == nil && h != "" {
		return filepath.Join(h, ".cache", "dart", "browser")
	}
	return ""
}

// DefaultManagedDir is ManagedDir for this process.
func DefaultManagedDir() string {
	return ManagedDir(os.Getenv, os.UserHomeDir, os.UserCacheDir, runtime.GOOS)
}

// The sources of the Playwright a run uses, for the record: a directory
// an environment variable names (DART_PLAYWRIGHT_DIR or DART_BROWSER_DIR),
// the managed directory dart browser install fills by default, or Node's
// own resolution from the procedure's or the working directory.
const (
	SourceEnv            = "env"
	SourceManaged        = "managed"
	SourceNodeResolution = "node-resolution"
)

// place is a directory the helper looks for Playwright in.
type place struct {
	dir, source, envVar string
	exact               bool
}

// places are where the helper looks for Playwright, in order:
// DART_PLAYWRIGHT_DIR, DART_BROWSER_DIR, the managed directory, each a
// directory whose own node_modules must hold it, then the search
// directories, from which Node's resolution walks up. Without the two
// new ones, the order is what it always was.
func (o Options) places() []place {
	var out []place
	if o.PlaywrightDir != "" {
		out = append(out, place{dir: o.PlaywrightDir, source: SourceEnv, envVar: "DART_PLAYWRIGHT_DIR", exact: true})
	}
	if o.BrowserDir != "" {
		out = append(out, place{dir: o.BrowserDir, source: SourceEnv, envVar: "DART_BROWSER_DIR", exact: true})
	}
	if o.ManagedDir != "" {
		out = append(out, place{dir: o.ManagedDir, source: SourceManaged, exact: true})
	}
	seen := map[string]bool{}
	for _, dir := range o.SearchDirs {
		if dir == "" || seen[dir] {
			continue
		}
		seen[dir] = true
		out = append(out, place{dir: dir, source: SourceNodeResolution})
	}
	return out
}

// Resolution is what a run's helper would use, as far as DART can tell
// before it starts: the node binary, and the bundle, the first directory
// DART names that holds Playwright, when it is one.
type Resolution struct {
	// Node is the node binary: DART_NODE, else the bundle's node, else
	// node on PATH.
	Node string
	// NodeSource says which: DART_NODE, bundle or PATH.
	NodeSource string
	// Bundle is the bundle's directory, and BrowsersPath its browsers,
	// which the helper gets as PLAYWRIGHT_BROWSERS_PATH; both "" when
	// the Playwright found first is not a bundle's.
	Bundle       string
	BrowsersPath string
	Manifest     *BundleManifest
}

// hasPlaywright reports whether dir's own node_modules holds Playwright,
// as the helper checks an exact place.
func hasPlaywright(dir string) bool {
	for _, name := range []string{"playwright", "playwright-core"} {
		if _, err := os.Stat(filepath.Join(dir, "node_modules", name)); err == nil {
			return true
		}
	}
	return false
}

// Resolve says what the helper would use: the first of the directories
// DART names whose node_modules holds Playwright, and, when it has a
// dart-browser.json, its browsers and its Node.
func (o Options) Resolve() Resolution {
	r := Resolution{Node: o.Node, NodeSource: "DART_NODE"}
	for _, p := range o.places() {
		if !p.exact || !hasPlaywright(p.dir) {
			continue
		}
		if m, err := ReadBundle(p.dir); err == nil {
			r.Bundle, r.Manifest = p.dir, m
			r.BrowsersPath = filepath.Join(p.dir, BundleBrowsersDir)
			if r.Node == "" {
				if node := BundleNode(p.dir, runtime.GOOS); isFile(node) {
					r.Node, r.NodeSource = node, "bundle"
				}
			}
		}
		break
	}
	if r.Node == "" {
		r.Node, r.NodeSource = "node", "PATH"
	}
	return r
}

// sourceOf says where the Playwright the helper found in dir came from.
func (o Options) sourceOf(dir string) (source, envVar string) {
	for _, p := range o.places() {
		if p.dir == dir {
			return p.source, p.envVar
		}
	}
	return SourceNodeResolution, ""
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
