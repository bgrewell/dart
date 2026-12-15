package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/browser"
	"github.com/bgrewell/dart/internal/exitcode"
)

const browserUsage = `Usage: dart browser install [--dir D] [--engine chromium,firefox,webkit] [--playwright V] [--node V]
       dart browser check [--json]

dart browser install installs what browser steps need into one
directory, a bundle: Playwright, with npm, into D/node_modules; its
browsers, with Playwright's installer, into D/browsers; and, with --node,
Node itself into D/node. It needs the network while it installs, and not
afterwards: copy the directory to a machine of the same operating system
and architecture, and DART uses it from there.

  --dir D          the directory (default: dart/browser in the user's cache
                   directory, ~/.cache/dart/browser on Linux, which DART
                   looks in by itself)
  --engine E       the engines, comma-separated or repeated (default chromium)
  --playwright V   the Playwright version, ` + browser.MinPlaywright + ` or later (default
                   ` + browser.DefaultPlaywrightVersion + `)
  --node V         also download Node V, such as 22.12.0, or 22 for the
                   latest 22.x, from nodejs.org, checked against its
                   SHASUMS256.txt; without it, the host's node and npm are used

Run again with the same versions, it changes nothing.

dart browser check says what a browser step would use, and from where:
node, Playwright, and each engine's browser. It looks where dart run
does: DART_PLAYWRIGHT_DIR, DART_BROWSER_DIR, the default directory, then
from the working directory as Node resolves packages.

Exit codes: 0 done, or usable; 2 usage; 5 the install failed, or
browser steps could not run.
`

// browserCmdEnv is what dart browser reaches outside through, for tests.
type browserCmdEnv struct {
	lookupEnv  func(string) (string, bool)
	environ    func() []string
	managedDir func() string
	getwd      func() (string, error)
	installer  *browser.Installer
}

// runBrowser implements dart browser.
func runBrowser(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return browserCommand(ctx, args, stdout, stderr, browserCmdEnv{
		lookupEnv:  os.LookupEnv,
		environ:    os.Environ,
		managedDir: browser.DefaultManagedDir,
		getwd:      os.Getwd,
		installer:  &browser.Installer{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Client: &http.Client{Timeout: 10 * time.Minute}},
	})
}

func browserCommand(ctx context.Context, args []string, stdout, stderr io.Writer, env browserCmdEnv) int {
	if len(args) == 0 {
		return browserUsageError(stderr, "no command given: install or check")
	}
	switch args[0] {
	case "install":
		return browserInstall(ctx, args[1:], stdout, stderr, env)
	case "check":
		return browserCheck(ctx, args[1:], stdout, stderr, env)
	case "-h", "-help", "--help", "help":
		_, _ = fmt.Fprint(stdout, browserUsage)
		return exitcode.Passed
	}
	return browserUsageError(stderr, fmt.Sprintf("unknown command %q: use install or check", args[0]))
}

func browserUsageError(stderr io.Writer, msg string) int {
	_, _ = fmt.Fprintf(stderr, "dart browser: %s\n\n%s", strings.TrimPrefix(msg, "flag provided but not defined: "), browserUsage)
	return exitcode.Usage
}

// engineList is a repeatable, comma-separated --engine.
type engineList []string

func (e *engineList) String() string { return strings.Join(*e, ",") }

func (e *engineList) Set(s string) error {
	for _, name := range strings.Split(s, ",") {
		name = strings.TrimSpace(name)
		if !slices.Contains(browser.Engines, name) {
			return fmt.Errorf("--engine %q must be one of %s", name, strings.Join(browser.Engines, ", "))
		}
		if !slices.Contains(*e, name) {
			*e = append(*e, name)
		}
	}
	return nil
}

func browserInstall(ctx context.Context, args []string, stdout, stderr io.Writer, env browserCmdEnv) int {
	fs := flag.NewFlagSet("browser install", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "")
	var engines engineList
	fs.Var(&engines, "engine", "")
	pw := fs.String("playwright", browser.DefaultPlaywrightVersion, "")
	node := fs.String("node", "", "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprint(stdout, browserUsage)
			return exitcode.Passed
		}
		return browserUsageError(stderr, err.Error())
	}
	if fs.NArg() > 0 {
		return browserUsageError(stderr, fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
	}
	if !browser.ValidPlaywrightVersion(*pw) {
		return browserUsageError(stderr, fmt.Sprintf("--playwright %q is not an exact version, such as %s", *pw, browser.DefaultPlaywrightVersion))
	}
	if !browser.SupportedPlaywrightVersion(*pw) {
		return browserUsageError(stderr, fmt.Sprintf("--playwright %s is older than %s, the oldest DART supports", *pw, browser.MinPlaywright))
	}
	if *node != "" && !browser.ValidNodeVersion(*node) {
		return browserUsageError(stderr, fmt.Sprintf("--node %q is not a Node version, such as 22.12.0, or 22 for the latest 22.x", *node))
	}
	if len(engines) == 0 {
		engines = engineList{"chromium"}
	}
	target := *dir
	if target == "" {
		if target = env.managedDir(); target == "" {
			return browserUsageError(stderr, "no default directory can be found (no cache directory): give --dir")
		}
	}

	in := *env.installer
	in.Out = stderr
	in.Env = env.environ()
	res, err := in.Install(ctx, browser.InstallRequest{Dir: target, Engines: engines, Playwright: *pw, Node: *node, DART: version})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "dart browser install: %v\n", err)
		return exitcode.Infrastructure
	}
	abs, _ := filepath.Abs(target) // Install made it absolute already; this is for the message
	m := res.Manifest
	what := fmt.Sprintf("Playwright %s, %s", m.Playwright, strings.Join(m.Engines, ", "))
	if m.Node != "" {
		what += ", Node " + m.Node
	}
	if res.Changed {
		_, _ = fmt.Fprintf(stdout, "installed in %s: %s\n", abs, what)
	} else {
		_, _ = fmt.Fprintf(stdout, "up to date in %s: %s\n", abs, what)
	}
	if *dir == "" {
		_, _ = fmt.Fprintln(stdout, "DART uses it by default; dart browser check says what browser steps will use")
	} else {
		_, _ = fmt.Fprintf(stdout, "use it with: export DART_BROWSER_DIR=%s\n", abs)
	}
	return exitcode.Passed
}

// checkReport is what dart browser check finds, and its --json output.
type checkReport struct {
	Usable bool `json:"usable"`
	Node   struct {
		Path    string `json:"path"`
		Source  string `json:"source"`
		Version string `json:"version,omitempty"`
	} `json:"node"`
	Playwright struct {
		Version string `json:"version,omitempty"`
		Package string `json:"package,omitempty"`
		Dir     string `json:"dir,omitempty"`
		Source  string `json:"source,omitempty"`
		EnvVar  string `json:"env_var,omitempty"`
	} `json:"playwright"`
	Bundle       string                 `json:"bundle,omitempty"`
	BrowsersPath string                 `json:"browsers_path"`
	Engines      map[string]checkEngine `json:"engines"`
	Error        string                 `json:"error,omitempty"`
	Hints        []string               `json:"hints"`
}

type checkEngine struct {
	Installed  bool   `json:"installed"`
	Executable string `json:"executable,omitempty"`
}

// checkTimeout bounds starting the helper and asking it.
const checkTimeout = 60 * time.Second

func browserCheck(ctx context.Context, args []string, stdout, stderr io.Writer, env browserCmdEnv) int {
	fs := flag.NewFlagSet("browser check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprint(stdout, browserUsage)
			return exitcode.Passed
		}
		return browserUsageError(stderr, err.Error())
	}
	if fs.NArg() > 0 {
		return browserUsageError(stderr, fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
	}

	// What dart run would use, from the working directory
	h := newBrowserHost(runEnv{lookupEnv: env.lookupEnv, environ: env.environ, managedDir: env.managedDir})
	var dirs []string
	if wd, err := env.getwd(); err == nil {
		dirs = append(dirs, wd)
	}
	opts := h.options(dirs)
	opts.Log = &capLog{}
	d := browser.New(opts)
	res := d.Resolution()

	report := checkReport{Engines: map[string]checkEngine{}, Hints: []string{}}
	report.Node.Path, report.Node.Source = res.Node, res.NodeSource
	if res.Node == "node" {
		if p, err := exec.LookPath("node"); err == nil {
			report.Node.Path = p
		}
	}
	report.Bundle = res.Bundle

	cctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var found struct {
		BrowsersPath string                 `json:"browsers_path"`
		Engines      map[string]checkEngine `json:"engines"`
	}
	err := d.Call(cctx, "browsers", map[string]any{}, checkTimeout, &found)
	if info := d.Info(); info != nil {
		report.Node.Version = info.Node
		report.Playwright.Version, report.Playwright.Package, report.Playwright.Dir = info.Playwright, info.PlaywrightPackage, info.PlaywrightDir
		report.Playwright.Source, report.Playwright.EnvVar = d.Source()
	}
	closeErr := d.Close(context.Background())
	switch {
	case err != nil:
		report.Error = err.Error()
		report.Hints = append(report.Hints, "dart browser install installs Playwright and its browsers where DART finds them, with --node to bring Node too")
	default:
		report.BrowsersPath, report.Engines = found.BrowsersPath, found.Engines
		for _, e := range report.Engines {
			report.Usable = report.Usable || e.Installed
		}
		if !report.Usable {
			report.Hints = append(report.Hints, fmt.Sprintf("no browser is installed for Playwright %s: run dart browser install, or npx playwright install chromium", report.Playwright.Version))
		}
	}
	if closeErr != nil && report.Error == "" {
		report.Error = closeErr.Error()
		report.Usable = false
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			_, _ = fmt.Fprintf(stderr, "dart browser check: %v\n", err)
		}
	} else {
		printCheck(stdout, report)
	}
	if !report.Usable {
		return exitcode.Infrastructure
	}
	return exitcode.Passed
}

func printCheck(w io.Writer, r checkReport) {
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format+"\n", args...) } // the report is best effort
	node := r.Node.Path + " (from " + r.Node.Source + ")"
	if r.Node.Version != "" {
		node = r.Node.Path + " " + r.Node.Version + " (from " + r.Node.Source + ")"
	}
	p("node:        %s", node)
	if r.Playwright.Version != "" {
		from := r.Playwright.Source
		if r.Playwright.EnvVar != "" {
			from += ", " + r.Playwright.EnvVar
		}
		p("playwright:  %s %s in %s (from %s)", r.Playwright.Package, r.Playwright.Version, r.Playwright.Dir, from)
	} else {
		p("playwright:  not found")
	}
	if r.Bundle != "" {
		p("bundle:      %s", r.Bundle)
	}
	if r.Error == "" {
		path := r.BrowsersPath
		if path == "" {
			path = "Playwright's default"
		}
		p("browsers:    %s", path)
		for _, e := range browser.Engines {
			eng, ok := r.Engines[e]
			switch {
			case !ok:
			case eng.Installed:
				p("  %-9s  installed  %s", e, eng.Executable)
			default:
				p("  %-9s  missing", e)
			}
		}
	} else {
		p("error:       %s", r.Error)
	}
	for _, h := range r.Hints {
		p("hint:        %s", h)
	}
	if r.Usable {
		p("browser steps can run")
	} else {
		p("browser steps cannot run")
	}
}
