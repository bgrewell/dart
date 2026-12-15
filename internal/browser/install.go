package browser

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// DefaultPlaywrightVersion is the Playwright dart browser install
// installs unless told otherwise: the version DART is tested with.
const DefaultPlaywrightVersion = "1.65.2"

// Engines are the browser engines Playwright installs.
var Engines = []string{"chromium", "firefox", "webkit"}

var playwrightVersion = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)

// ValidPlaywrightVersion reports whether v is an exact Playwright
// version, such as 1.65.2.
func ValidPlaywrightVersion(v string) bool { return playwrightVersion.MatchString(v) }

// SupportedPlaywrightVersion reports whether v is MinPlaywright or later,
// so that browser steps can use it.
func SupportedPlaywrightVersion(v string) bool { return compareVersions(v, MinPlaywright) >= 0 }

// InstallRequest is what dart browser install is asked for.
type InstallRequest struct {
	Dir        string
	Engines    []string
	Playwright string
	// Node is the Node version to download into the bundle, or "" to use
	// the host's node, or the bundle's own when it has one.
	Node string
	// DART is DART's version, for the manifest.
	DART string
}

// Installer installs a bundle: Playwright, its browsers, and optionally
// Node, in one directory. Every way it reaches outside is a field, for
// tests.
type Installer struct {
	// LookPath finds npm and node; exec.LookPath when nil.
	LookPath func(string) (string, error)
	// Run runs a command, its output going to Out; when nil, it runs it.
	Run func(*exec.Cmd) error
	// Env is the environment commands run with; os.Environ() when nil.
	Env []string
	// Client downloads Node; NodeDistURL is where from (NodeDist when "").
	Client      *http.Client
	NodeDistURL string
	GOOS        string
	GOARCH      string
	Now         func() time.Time
	// Out gets what the installer says, and its commands' output.
	Out io.Writer
}

// InstallError is a failure dart browser install reports as an
// infrastructure error, with a hint when there is one.
type InstallError struct {
	Err  error
	Hint string
}

func (e *InstallError) Error() string {
	if e.Hint == "" {
		return e.Err.Error()
	}
	return e.Err.Error() + "; " + e.Hint
}

func (e *InstallError) Unwrap() error { return e.Err }

// InstallResult says what Install did.
type InstallResult struct {
	Manifest BundleManifest
	// Changed is false when everything asked for was installed already.
	Changed bool
	// Did lists what was installed, for the summary.
	Did []string

	staged *staged
}

// Install makes dir a bundle with what req asks for. Rerun with the
// same versions, it changes nothing; another Playwright version replaces
// the installed one, and its browsers, and another Node version replaces
// the bundle's Node.
//
// Everything new is installed into a staging directory beside dir, and
// moved into dir only once all of it has succeeded, dart-browser.json
// last: when anything fails, or ctx is cancelled, dir is left as it was
// and the staging directory is removed.
func (in *Installer) Install(ctx context.Context, req InstallRequest) (*InstallResult, error) {
	in.defaults()
	dir, err := filepath.Abs(req.Dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, &InstallError{Err: fmt.Errorf("creating %s: %w", dir, err)}
	}
	old, err := ReadBundle(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		in.say("ignoring %v", err)
	}
	if old == nil {
		old = &BundleManifest{}
	}
	res := &InstallResult{}

	// What is to change
	nodeVersion := ""
	if isFile(BundleNode(dir, in.GOOS)) {
		nodeVersion = old.Node
	}
	var release *NodeRelease
	if req.Node != "" {
		r, err := FindNodeRelease(ctx, in.Client, in.NodeDistURL, req.Node, in.GOOS, in.GOARCH)
		if err != nil {
			return nil, &InstallError{Err: err}
		}
		if r.Version != nodeVersion {
			release = r
		}
	}
	browsers := filepath.Join(dir, BundleBrowsersDir)
	have := installedVersion(filepath.Join(dir, "node_modules", "playwright"))
	newPlaywright := have != req.Playwright || old.Playwright != req.Playwright
	// Another version's browsers are of no use to this one
	keepBrowsers := old.Playwright == req.Playwright && dirExists(browsers)
	var engines []string
	if keepBrowsers {
		engines = append(engines, old.Engines...)
	}
	var missing []string
	for _, e := range req.Engines {
		if !slices.Contains(engines, e) {
			missing = append(missing, e)
		}
	}

	if release != nil || newPlaywright || len(missing) > 0 {
		if err := in.stage(ctx, dir, req, stagePlan{release: release, playwright: newPlaywright, replacing: have,
			missing: missing, keepBrowsers: keepBrowsers}, res); err != nil {
			return nil, err
		}
		if release != nil {
			nodeVersion = release.Version
		}
		engines = append(engines, missing...)
	}
	sort.Strings(engines)

	res.Changed = len(res.Did) > 0 || old.Node != nodeVersion
	res.Manifest = BundleManifest{Playwright: req.Playwright, Engines: engines, Node: nodeVersion, DART: req.DART,
		InstalledAt: in.Now().UTC().Truncate(time.Second)}
	if !res.Changed {
		res.Manifest = *old
		return res, nil
	}
	if res.staged != nil {
		// The manifest goes in last, so that it never describes a
		// directory it does not match
		err = res.staged.commit(res.Manifest)
	} else {
		err = writeManifest(dir, res.Manifest)
	}
	if err != nil {
		return nil, &InstallError{Err: err}
	}
	return res, nil
}

// stagePlan is what Install has to install.
type stagePlan struct {
	release      *NodeRelease
	playwright   bool
	replacing    string
	missing      []string
	keepBrowsers bool
}

// stage installs what plan asks for into a staging directory beside dir,
// and leaves res.staged to move it into dir. The staging directory is
// removed when it fails.
func (in *Installer) stage(ctx context.Context, dir string, req InstallRequest, plan stagePlan, res *InstallResult) (err error) {
	staging, err := os.MkdirTemp(filepath.Dir(dir), "."+filepath.Base(dir)+"-staging-")
	if err != nil {
		return &InstallError{Err: fmt.Errorf("creating a staging directory beside %s: %w", dir, err)}
	}
	st := &staged{dir: dir, staging: staging, say: in.say}
	defer func() {
		if err != nil {
			st.cleanup()
		}
	}()

	// Node, when asked for
	if plan.release != nil {
		in.say("downloading Node %s (%s), checked against its SHASUMS256.txt", plan.release.Version, plan.release.File)
		if err := InstallNode(ctx, in.Client, plan.release, filepath.Join(staging, BundleNodeDir)); err != nil {
			return &InstallError{Err: err}
		}
		st.replace = append(st.replace, BundleNodeDir)
		res.Did = append(res.Did, "node "+plan.release.Version)
	}

	// The tools: the bundle's Node and its npm, else the host's
	env := in.Env
	var node string
	var npm []string
	nodeRoot := ""
	switch {
	case plan.release != nil:
		nodeRoot = staging
	case isFile(BundleNode(dir, in.GOOS)):
		nodeRoot = dir
	}
	if nodeRoot != "" {
		node = BundleNode(nodeRoot, in.GOOS)
		npm = []string{node, bundleNpmCLI(nodeRoot, in.GOOS)}
		env = append(withoutVar(env, "PATH"), "PATH="+filepath.Dir(node)+string(os.PathListSeparator)+lookupVar(env, "PATH"))
	} else {
		var err error
		if node, err = in.LookPath("node"); err != nil {
			return &InstallError{Err: errors.New("node was not found on PATH"),
				Hint: "install Node 20 or later, or give --node <version> to download Node into the directory"}
		}
		path, err := in.LookPath("npm")
		if err != nil {
			return &InstallError{Err: errors.New("npm was not found on PATH"),
				Hint: "install npm, which comes with Node, or give --node <version> to download Node, with its npm, into the directory"}
		}
		npm = []string{path}
	}

	// Playwright
	pwRoot := dir
	if plan.playwright {
		pwRoot = staging
		if plan.replacing != "" && plan.replacing != req.Playwright {
			in.say("replacing Playwright %s with %s", plan.replacing, req.Playwright)
		}
		for _, name := range []string{"package.json", "package-lock.json"} {
			if err := copyIfExists(filepath.Join(dir, name), filepath.Join(staging, name)); err != nil {
				return &InstallError{Err: err}
			}
		}
		if err := ensurePackageJSON(staging); err != nil {
			return &InstallError{Err: err}
		}
		in.say("installing playwright@%s with npm", req.Playwright)
		args := append(append([]string{}, npm[1:]...), "install", "--no-audit", "--no-fund", "--save-exact", "playwright@"+req.Playwright)
		if err := in.run(ctx, npm[0], args, staging, env); err != nil {
			return &InstallError{Err: fmt.Errorf("npm install playwright@%s: %w", req.Playwright, err),
				Hint: "dart browser install needs the npm registry, or a mirror npm is configured for, while it installs"}
		}
		if got := installedVersion(filepath.Join(staging, "node_modules", "playwright")); got != req.Playwright {
			return &InstallError{Err: fmt.Errorf("npm install left Playwright %q, not %s", got, req.Playwright)}
		}
		st.replace = append(st.replace, "node_modules", "package.json", "package-lock.json")
		res.Did = append(res.Did, "playwright "+req.Playwright)
	}

	// Its browsers
	if len(plan.missing) > 0 {
		browsers := filepath.Join(staging, BundleBrowsersDir)
		in.say("installing %s", strings.Join(plan.missing, ", "))
		cli := filepath.Join(pwRoot, "node_modules", "playwright", "cli.js")
		benv := append(withoutVar(env, "PLAYWRIGHT_BROWSERS_PATH"), "PLAYWRIGHT_BROWSERS_PATH="+browsers)
		if err := in.run(ctx, node, append([]string{cli, "install"}, plan.missing...), staging, benv); err != nil {
			return &InstallError{Err: fmt.Errorf("playwright install %s: %w", strings.Join(plan.missing, " "), err),
				Hint: "the browsers are downloaded from Playwright's CDN, or PLAYWRIGHT_DOWNLOAD_HOST"}
		}
		if err := relink(browsers, staging, dir); err != nil {
			return &InstallError{Err: err}
		}
		if plan.keepBrowsers {
			st.merge = BundleBrowsersDir
		} else {
			st.replace = append(st.replace, BundleBrowsersDir)
		}
		res.Did = append(res.Did, strings.Join(plan.missing, ", "))
	}

	if err := ctx.Err(); err != nil {
		return &InstallError{Err: fmt.Errorf("interrupted: %w", err)}
	}
	res.staged = st
	return nil
}

// staged is an install waiting in its staging directory to be moved into
// the bundle.
type staged struct {
	dir, staging string
	// replace are the bundle's entries that the staging directory's
	// replace, removing them when it has none
	replace []string
	// merge is a directory whose entries the bundle lacks are added
	merge string
	say   func(string, ...any)
	moves [][2]string
}

// commit moves the staged install into the bundle, taking the old
// manifest out first and putting the new one in last, then removes the staging directory and what was replaced. When a
// move fails, the moves made are undone.
func (st *staged) commit(m BundleManifest) error {
	defer st.cleanup()
	if err := writeManifest(st.staging, m); err != nil {
		return err
	}
	aside := filepath.Join(st.staging, ".replaced")
	if err := os.Mkdir(aside, 0o755); err != nil {
		return err
	}
	err := func() error {
		// The old manifest goes first, so that while the rest is moved
		// there is none, rather than one that may not match
		if err := st.moveIfExists(filepath.Join(st.dir, BundleManifestName), filepath.Join(aside, BundleManifestName)); err != nil {
			return err
		}
		for _, name := range st.replace {
			if err := st.moveIfExists(filepath.Join(st.dir, name), filepath.Join(aside, name)); err != nil {
				return err
			}
			if err := st.moveIfExists(filepath.Join(st.staging, name), filepath.Join(st.dir, name)); err != nil {
				return err
			}
		}
		if st.merge != "" {
			if err := st.mergeDir(filepath.Join(st.staging, st.merge), filepath.Join(st.dir, st.merge)); err != nil {
				return err
			}
		}
		return st.moveIfExists(filepath.Join(st.staging, BundleManifestName), filepath.Join(st.dir, BundleManifestName))
	}()
	if err != nil {
		st.undo()
		return fmt.Errorf("moving the install into %s: %w", st.dir, err)
	}
	return nil
}

// mergeDir moves from's entries that to lacks into to, and so for its
// subdirectories that both have.
func (st *staged) mergeDir(from, to string) error {
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, e := range entries {
		src, dst := filepath.Join(from, e.Name()), filepath.Join(to, e.Name())
		if _, err := os.Lstat(dst); err == nil {
			if e.IsDir() && dirExists(dst) {
				if err := st.mergeDir(src, dst); err != nil {
					return err
				}
			}
			continue
		}
		if err := st.move(src, dst); err != nil {
			return err
		}
	}
	return nil
}

func (st *staged) moveIfExists(from, to string) error {
	if _, err := os.Lstat(from); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return st.move(from, to)
}

func (st *staged) move(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	st.moves = append(st.moves, [2]string{from, to})
	return nil
}

// undo reverses the moves made, newest first.
func (st *staged) undo() {
	for i := len(st.moves) - 1; i >= 0; i-- {
		if err := os.Rename(st.moves[i][1], st.moves[i][0]); err != nil {
			st.say("could not put %s back as %s: %v", st.moves[i][1], st.moves[i][0], err)
		}
	}
	st.moves = nil
}

// cleanup removes the staging directory.
func (st *staged) cleanup() {
	if err := os.RemoveAll(st.staging); err != nil {
		st.say("could not remove %s: %v", st.staging, err)
	}
}

// relink rewrites the links Playwright keeps in a browsers directory's
// .links, each a file named for the SHA-1 of the Playwright package
// that uses the browsers and holding its path, so that those naming a
// package in the staging directory name the one it is moved to.
func relink(browsers, staging, dir string) error {
	links := filepath.Join(browsers, ".links")
	entries, err := os.ReadDir(links)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := filepath.Join(links, e.Name())
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(staging, string(data))
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		target := filepath.Join(dir, rel)
		if err := os.Remove(p); err != nil {
			return err
		}
		sum := sha1.Sum([]byte(target))
		if err := os.WriteFile(filepath.Join(links, hex.EncodeToString(sum[:])), []byte(target), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// writeManifest writes m as dir's dart-browser.json, by renaming a
// complete file into place.
func writeManifest(dir string, m BundleManifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+BundleManifestName+"-")
	if err != nil {
		return err
	}
	_, werr := f.Write(append(data, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(f.Name(), 0o644)
	}
	if werr == nil {
		werr = os.Rename(f.Name(), filepath.Join(dir, BundleManifestName))
	}
	if werr != nil {
		_ = os.Remove(f.Name()) // a partial file is of no use
	}
	return werr
}

// copyIfExists copies the file from to to, when there is one.
func copyIfExists(from, to string) error {
	data, err := os.ReadFile(from)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.WriteFile(to, data, 0o644)
}

func (in *Installer) defaults() {
	if in.LookPath == nil {
		in.LookPath = exec.LookPath
	}
	if in.Env == nil {
		in.Env = os.Environ()
	}
	if in.Client == nil {
		in.Client = &http.Client{Timeout: 10 * time.Minute}
	}
	if in.NodeDistURL == "" {
		in.NodeDistURL = NodeDist
	}
	if in.Now == nil {
		in.Now = time.Now
	}
	if in.Out == nil {
		in.Out = io.Discard
	}
}

func (in *Installer) say(format string, args ...any) {
	_, _ = fmt.Fprintf(in.Out, format+"\n", args...) // progress only
}

// run runs a command in dir, its output going to Out.
func (in *Installer) run(ctx context.Context, name string, args []string, dir string, env []string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, in.Out, in.Out
	var err error
	if in.Run != nil {
		err = in.Run(cmd)
	} else {
		err = cmd.Run()
	}
	if err != nil && ctx.Err() != nil {
		// Killed because the install was interrupted: say so, not how
		return fmt.Errorf("interrupted: %w", ctx.Err())
	}
	return err
}

// bundleNpmCLI is npm's script in a bundle's Node.
func bundleNpmCLI(dir, goos string) string {
	if goos == "windows" {
		return filepath.Join(dir, BundleNodeDir, "node_modules", "npm", "bin", "npm-cli.js")
	}
	return filepath.Join(dir, BundleNodeDir, "lib", "node_modules", "npm", "bin", "npm-cli.js")
}

// installedVersion is the version in a package's package.json, or "".
func installedVersion(pkg string) string {
	data, err := os.ReadFile(filepath.Join(pkg, "package.json"))
	if err != nil {
		return ""
	}
	var p struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(data, &p) != nil {
		return ""
	}
	return p.Version
}

// ensurePackageJSON gives dir a package.json, so that npm installs into
// its node_modules rather than a parent's.
func ensurePackageJSON(dir string) error {
	p := filepath.Join(dir, "package.json")
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	return os.WriteFile(p, []byte(`{"name": "dart-browser", "private": true, "description": "Playwright and its browsers, for DART's browser steps"}`+"\n"), 0o644)
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func lookupVar(env []string, name string) string {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			return v
		}
	}
	return ""
}
