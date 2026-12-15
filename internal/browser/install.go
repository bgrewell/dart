package browser

import (
	"context"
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
}

// Install makes dir a bundle with what req asks for. Rerun with the
// same versions, it changes nothing; another Playwright version replaces
// the installed one, and its browsers, and another Node version replaces
// the bundle's Node.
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

	// Node, when asked for
	nodeVersion := ""
	if isFile(BundleNode(dir, in.GOOS)) {
		nodeVersion = old.Node
	}
	if req.Node != "" {
		release, err := FindNodeRelease(ctx, in.Client, in.NodeDistURL, req.Node, in.GOOS, in.GOARCH)
		if err != nil {
			return nil, &InstallError{Err: err}
		}
		if release.Version != nodeVersion {
			in.say("downloading Node %s (%s), checked against its SHASUMS256.txt", release.Version, release.File)
			if err := InstallNode(ctx, in.Client, release, filepath.Join(dir, BundleNodeDir)); err != nil {
				return nil, &InstallError{Err: err}
			}
			nodeVersion = release.Version
			res.Did = append(res.Did, "node "+release.Version)
		}
	}

	// The tools: the bundle's Node and its npm, else the host's
	env := in.Env
	var node string
	var npm []string
	if bundled := BundleNode(dir, in.GOOS); isFile(bundled) {
		node = bundled
		npm = []string{bundled, bundleNpmCLI(dir, in.GOOS)}
		env = append(withoutVar(env, "PATH"), "PATH="+filepath.Dir(bundled)+string(os.PathListSeparator)+lookupVar(env, "PATH"))
	} else {
		if node, err = in.LookPath("node"); err != nil {
			return nil, &InstallError{Err: errors.New("node was not found on PATH"),
				Hint: "install Node 20 or later, or give --node <version> to download Node into the directory"}
		}
		path, err := in.LookPath("npm")
		if err != nil {
			return nil, &InstallError{Err: errors.New("npm was not found on PATH"),
				Hint: "install npm, which comes with Node, or give --node <version> to download Node, with its npm, into the directory"}
		}
		npm = []string{path}
	}

	// Playwright
	browsers := filepath.Join(dir, BundleBrowsersDir)
	have := installedVersion(filepath.Join(dir, "node_modules", "playwright"))
	if have != req.Playwright || old.Playwright != req.Playwright {
		if have != "" && have != req.Playwright {
			// Another version's browsers are of no use to this one
			in.say("replacing Playwright %s with %s", have, req.Playwright)
			if err := os.RemoveAll(browsers); err != nil {
				return nil, &InstallError{Err: err}
			}
			old.Engines = nil
		}
		if err := ensurePackageJSON(dir); err != nil {
			return nil, &InstallError{Err: err}
		}
		in.say("installing playwright@%s with npm", req.Playwright)
		args := append(append([]string{}, npm[1:]...), "install", "--no-audit", "--no-fund", "--save-exact", "playwright@"+req.Playwright)
		if err := in.run(ctx, npm[0], args, dir, env); err != nil {
			return nil, &InstallError{Err: fmt.Errorf("npm install playwright@%s: %w", req.Playwright, err),
				Hint: "dart browser install needs the npm registry, or a mirror npm is configured for, while it installs"}
		}
		if got := installedVersion(filepath.Join(dir, "node_modules", "playwright")); got != req.Playwright {
			return nil, &InstallError{Err: fmt.Errorf("npm install left Playwright %q in %s, not %s", got, dir, req.Playwright)}
		}
		res.Did = append(res.Did, "playwright "+req.Playwright)
	}

	// Its browsers
	var engines []string
	if old.Playwright == req.Playwright && dirExists(browsers) {
		engines = append(engines, old.Engines...)
	}
	var missing []string
	for _, e := range req.Engines {
		if !slices.Contains(engines, e) {
			missing = append(missing, e)
		}
	}
	if len(missing) > 0 {
		in.say("installing %s into %s", strings.Join(missing, ", "), browsers)
		cli := filepath.Join(dir, "node_modules", "playwright", "cli.js")
		benv := append(withoutVar(env, "PLAYWRIGHT_BROWSERS_PATH"), "PLAYWRIGHT_BROWSERS_PATH="+browsers)
		if err := in.run(ctx, node, append([]string{cli, "install"}, missing...), dir, benv); err != nil {
			return nil, &InstallError{Err: fmt.Errorf("playwright install %s: %w", strings.Join(missing, " "), err),
				Hint: "the browsers are downloaded from Playwright's CDN, or PLAYWRIGHT_DOWNLOAD_HOST"}
		}
		engines = append(engines, missing...)
		res.Did = append(res.Did, strings.Join(missing, ", "))
	}
	sort.Strings(engines)

	res.Changed = len(res.Did) > 0 || old.Node != nodeVersion
	res.Manifest = BundleManifest{Playwright: req.Playwright, Engines: engines, Node: nodeVersion, DART: req.DART,
		InstalledAt: in.Now().UTC().Truncate(time.Second)}
	if !res.Changed {
		res.Manifest = *old
		return res, nil
	}
	data, err := json.MarshalIndent(res.Manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, BundleManifestName), append(data, '\n'), 0o644); err != nil {
		return nil, &InstallError{Err: err}
	}
	return res, nil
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
	if in.Run != nil {
		return in.Run(cmd)
	}
	return cmd.Run()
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
