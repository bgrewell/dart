// Package browser runs DART's browser helper, a small Node program that
// drives Playwright, and talks to it over stdin and stdout in
// line-delimited JSON. A run starts at most one helper, the first time a
// step needs a browser, and every browser session of the run lives in
// it. Nothing here starts Node until then, so DART needs neither Node
// nor Playwright for anything but browser steps.
package browser

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed helper.mjs
var helperScript []byte

// Protocol is the helper protocol version this build speaks.
const Protocol = 1

// MinNode is the oldest Node major version the helper runs on, as
// Playwright needs it.
const MinNode = 20

// MinPlaywright is the oldest Playwright version DART accepts: the
// oldest its browser tests run against. TestedPlaywright is the minor
// version they run against; a newer one is used, with a note in the log.
const (
	MinPlaywright    = "1.65.0"
	TestedPlaywright = "1.65"
)

// DefaultKillGrace is how long the helper has to close its browsers and
// end after SIGTERM before it is sent SIGKILL.
const DefaultKillGrace = 5 * time.Second

// callSlack is how much longer than its own timeout DART waits for an
// answer before it takes the helper for hung and stops it.
const callSlack = 10 * time.Second

// SetupHint says how to make browser steps work.
const SetupHint = "browser steps need Node and Playwright: install with `npm i playwright` and `npx playwright install chromium`, or set DART_PLAYWRIGHT_DIR"

// Options configure a Driver.
type Options struct {
	// Node is the node binary: DART_NODE, else node on PATH.
	Node string
	// PlaywrightDir, when set, is a directory whose node_modules holds
	// playwright or playwright-core, looked in first: DART_PLAYWRIGHT_DIR.
	PlaywrightDir string
	// BrowserDir is a bundle dart browser install made, looked in after
	// PlaywrightDir: DART_BROWSER_DIR.
	BrowserDir string
	// ManagedDir is the directory dart browser install fills by default,
	// looked in after BrowserDir; "" when it does not exist, which leaves
	// the order as it was.
	ManagedDir string
	// SearchDirs are where Node's resolution looks for Playwright after
	// those, in order: the procedure's directory, then the working
	// directory.
	SearchDirs []string
	// Log receives what the helper writes on stderr, and DART's own notes
	// on it; it must be safe for concurrent use. Redacting it is the
	// writer's job.
	Log io.Writer
	// KillGrace is DefaultKillGrace when zero.
	KillGrace time.Duration
	// Env is the helper's environment; the process's own when nil.
	Env []string
	// NodeArgs go to node before the helper's script, such as
	// --experimental-strip-types for TypeScript playwright: scripts.
	NodeArgs []string
	// command, for tests, replaces node <helper>.
	command func(script string) *exec.Cmd
}

// Info is what the helper's hello says of it.
type Info struct {
	Protocol          int      `json:"protocol"`
	Node              string   `json:"node"`
	Playwright        string   `json:"playwright"`
	PlaywrightPackage string   `json:"playwright_package"`
	PlaywrightDir     string   `json:"playwright_dir"`
	PlaywrightFrom    string   `json:"playwright_from"`
	PlaywrightError   string   `json:"playwright_error"`
	Capabilities      []string `json:"capabilities"`
}

// BrowserVersion is a browser a session ran in.
type BrowserVersion struct {
	Engine  string `json:"engine"`
	Version string `json:"version"`
}

// Provenance is what the run record says of the browser driver.
type Provenance struct {
	Name       string           `json:"name"`
	Version    string           `json:"version"`
	Package    string           `json:"package,omitempty"`
	Node       string           `json:"node"`
	Protocol   int              `json:"protocol"`
	Helper     string           `json:"helper_sha256"`
	Browsers   []BrowserVersion `json:"browsers"`
	Executable string           `json:"-"`
	// Source says where Playwright came from: env, managed or
	// node-resolution.
	Source string `json:"source,omitempty"`
}

// Error is an error the helper reported for a request.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

// Driver is a run's browser helper, started on first use.
type Driver struct {
	opts Options
	res  Resolution

	startOnce sync.Once
	startErr  error
	proc      *process
	info      *Info

	mu       sync.Mutex
	browsers []BrowserVersion
	// stopped says why the helper was stopped, when a step stopped it.
	stopped string
}

// ErrStopped is the error of a call to a helper a step stopped.
var ErrStopped = errors.New("the browser helper was stopped")

// StoppedError is a call to a helper a step stopped: it says why.
type StoppedError struct{ Reason string }

func (e *StoppedError) Error() string { return e.Reason }

// Is makes a StoppedError ErrStopped.
func (e *StoppedError) Is(target error) bool { return target == ErrStopped }

// Stop stops the helper, with its browsers, for reason, which every later
// call returns, as a StoppedError: a step does so when what it runs in
// the helper cannot be stopped on its own, such as a playwright script
// that timed out. The first reason is kept.
func (d *Driver) Stop(reason string) {
	d.mu.Lock()
	if d.stopped == "" {
		d.stopped = reason
	}
	d.mu.Unlock()
	if d.proc != nil {
		d.proc.stop()
	}
}

func (d *Driver) stoppedErr() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped == "" {
		return nil
	}
	return &StoppedError{Reason: d.stopped}
}

// New returns a driver that starts its helper on first use.
func New(opts Options) *Driver {
	if opts.KillGrace == 0 {
		opts.KillGrace = DefaultKillGrace
	}
	res := opts.Resolve()
	opts.Node = res.Node
	return &Driver{opts: opts, res: res}
}

// Resolution says what the driver runs: its node, and the bundle it uses,
// if any.
func (d *Driver) Resolution() Resolution { return d.res }

// Info is the helper's hello, once it has started; nil before.
func (d *Driver) Info() *Info { return d.info }

// Started reports whether the helper was started.
func (d *Driver) Started() bool {
	return d.proc != nil
}

// Call sends op with params and decodes the result into out, which may
// be nil. timeout is the op's own, which the helper applies; Call waits
// that and callSlack more before it stops a helper that does not answer.
// The helper starts on the first call.
func (d *Driver) Call(ctx context.Context, op string, params any, timeout time.Duration, out any) error {
	if err := d.stoppedErr(); err != nil {
		return err
	}
	if err := d.start(ctx); err != nil {
		return err
	}
	raw, err := d.proc.call(ctx, op, params, timeout+callSlack)
	if err != nil {
		if stopped := d.stoppedErr(); stopped != nil {
			return stopped
		}
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("the browser helper's answer to %s: %w", op, err)
	}
	return nil
}

// Supports reports whether the started helper offers op.
func (d *Driver) Supports(op string) bool {
	if d.info == nil {
		return false
	}
	for _, c := range d.info.Capabilities {
		if c == op {
			return true
		}
	}
	return false
}

// AddBrowser records a browser a session opened, for the provenance.
func (d *Driver) AddBrowser(b BrowserVersion) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, have := range d.browsers {
		if have == b {
			return
		}
	}
	d.browsers = append(d.browsers, b)
}

// Provenance returns what the run record says of the driver, or nil when
// the helper never answered its hello.
func (d *Driver) Provenance() *Provenance {
	if d.info == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	source, _ := d.Source()
	return &Provenance{Name: "playwright", Version: d.info.Playwright, Package: d.info.PlaywrightPackage,
		Node: d.info.Node, Protocol: d.info.Protocol, Helper: HelperSHA256(),
		Browsers: append([]BrowserVersion{}, d.browsers...), Source: source}
}

// Source says where the helper found Playwright, once it has: env,
// managed or node-resolution, and, for env, the variable that named it.
// An older helper that does not say gives "".
func (d *Driver) Source() (source, envVar string) {
	if d.info == nil || d.info.PlaywrightFrom == "" {
		return "", ""
	}
	return d.opts.sourceOf(d.info.PlaywrightFrom)
}

// Close asks the helper to close its browsers and end, and stops it with
// its process group when it does not; it removes the helper's directory.
// It does nothing when the helper never started.
func (d *Driver) Close(ctx context.Context) error {
	if d.proc == nil {
		return nil
	}
	return d.proc.shutdown(ctx)
}

// Start starts the helper and checks its hello, as the first call would:
// that Node runs, that Playwright is found and that its version will do.
// It launches no browser. Calls after the first return its error.
func (d *Driver) Start(ctx context.Context) error {
	return d.start(ctx)
}

// start starts the helper and checks its hello, once.
func (d *Driver) start(ctx context.Context) error {
	d.startOnce.Do(func() { d.startErr = d.launch(ctx) })
	return d.startErr
}

func (d *Driver) launch(ctx context.Context) error {
	if d.opts.command == nil {
		if err := checkNode(ctx, d.opts.Node); err != nil {
			return err
		}
	}
	dir, err := os.MkdirTemp("", "dart-browser-")
	if err != nil {
		return fmt.Errorf("browser helper: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir) // nothing was started
		return fmt.Errorf("browser helper: %w", err)
	}
	script := filepath.Join(dir, "helper.mjs")
	if err := os.WriteFile(script, helperScript, 0o600); err != nil {
		_ = os.RemoveAll(dir) // nothing was started
		return fmt.Errorf("browser helper: %w", err)
	}
	var cmd *exec.Cmd
	if d.opts.command != nil {
		cmd = d.opts.command(script)
	} else {
		cmd = exec.Command(d.opts.Node, append(append([]string{}, d.opts.NodeArgs...), script)...)
	}
	cmd.Dir = dir
	cmd.Env = helperEnv(d.opts.Env, dir)
	if d.res.BrowsersPath != "" {
		// A bundle's Playwright uses the browsers installed beside it
		cmd.Env = append(withoutVar(cmd.Env, "PLAYWRIGHT_BROWSERS_PATH"), "PLAYWRIGHT_BROWSERS_PATH="+d.res.BrowsersPath)
	}
	p, err := startProcess(cmd, dir, d.opts.Log, d.opts.KillGrace)
	if err != nil {
		_ = os.RemoveAll(dir) // nothing was started
		return fmt.Errorf("starting the browser helper with %s: %w; %s", d.opts.Node, err, SetupHint)
	}
	d.proc = p
	info := &Info{}
	raw, err := p.call(ctx, "hello", map[string]any{"protocol": Protocol, "search": d.searchPlaces()}, 30*time.Second)
	if err == nil {
		err = json.Unmarshal(raw, info)
	}
	if err == nil {
		err = checkInfo(info)
	}
	if err != nil {
		_ = p.shutdown(context.Background()) // the hello's error says what is wrong
		return err
	}
	d.info = info
	if newer(info.Playwright) {
		p.logf("Playwright %s is newer than the %s.x DART is tested with", info.Playwright, TestedPlaywright)
	}
	return nil
}

// searchPlaces are where the helper looks for Playwright, in order.
func (d *Driver) searchPlaces() []map[string]any {
	var out []map[string]any
	for _, p := range d.opts.places() {
		if p.exact {
			out = append(out, map[string]any{"dir": p.dir, "exact": true})
		} else {
			out = append(out, map[string]any{"dir": p.dir})
		}
	}
	return out
}

// withoutVar returns env without the variable name.
func withoutVar(env []string, name string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if k, _, _ := strings.Cut(kv, "="); !strings.EqualFold(k, name) {
			out = append(out, kv)
		}
	}
	return out
}

// checkInfo checks the helper's hello.
func checkInfo(info *Info) error {
	if info.Protocol != Protocol {
		return fmt.Errorf("the browser helper speaks protocol %d, not %d", info.Protocol, Protocol)
	}
	if major, ok := nodeMajor(info.Node); !ok || major < MinNode {
		return fmt.Errorf("browser steps need Node %d or later; the helper runs on Node %s", MinNode, info.Node)
	}
	if info.Playwright == "" {
		msg := SetupHint
		if info.PlaywrightError != "" {
			msg = info.PlaywrightError + ": " + msg
		}
		return errors.New(msg)
	}
	if compareVersions(info.Playwright, MinPlaywright) < 0 {
		return fmt.Errorf("browser steps need Playwright %s or later (tested with %s.x); found %s in %s", MinPlaywright, TestedPlaywright, info.Playwright, info.PlaywrightDir)
	}
	return nil
}

// newer reports whether version is newer than the tested minor version.
func newer(version string) bool {
	return compareVersions(version, TestedPlaywright+".999999") > 0
}

// checkNode runs node --version, to say plainly when Node is missing or
// too old rather than leaving the helper to fail on it.
func checkNode(ctx context.Context, node string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "--version").Output()
	if err != nil {
		return fmt.Errorf("running %s --version: %w; %s", node, err, SetupHint)
	}
	v := strings.TrimSpace(string(out))
	if major, ok := nodeMajor(v); !ok || major < MinNode {
		return fmt.Errorf("browser steps need Node %d or later; %s is %s (set DART_NODE to another node)", MinNode, node, v)
	}
	return nil
}

// NodeVersion runs node --version and returns its version, such as
// 22.6.0.
func NodeVersion(ctx context.Context, node string) (string, error) {
	if node == "" {
		node = "node"
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("running %s --version: %w; %s", node, err, SetupHint)
	}
	return strings.TrimPrefix(strings.TrimSpace(string(out)), "v"), nil
}

// TypeScript minimums: Node strips types from 22.6 behind
// --experimental-strip-types, and on its own from 23.6.
const (
	MinTypeScriptNode       = "22.6.0"
	UnflaggedTypeScriptNode = "23.6.0"
)

// TypeScriptArgs says what node arguments a TypeScript playwright script
// needs on Node version, or why it cannot run there.
func TypeScriptArgs(version string) ([]string, error) {
	switch {
	case compareVersions(version, MinTypeScriptNode) < 0:
		return nil, fmt.Errorf("TypeScript playwright: scripts need Node 22.6 or later; this is Node %s; use .js/.mjs or upgrade", version)
	case compareVersions(version, UnflaggedTypeScriptNode) < 0:
		return []string{"--experimental-strip-types"}, nil
	}
	return nil, nil
}

// nodeMajor reads the major version from v20.1.0 or 20.1.0.
func nodeMajor(v string) (int, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	major, _, _ := strings.Cut(v, ".")
	n, err := strconv.Atoi(major)
	return n, err == nil
}

// compareVersions compares dotted versions numerically, ignoring a
// pre-release suffix: 1.65.0-beta counts as 1.65.0.
func compareVersions(a, b string) int {
	pa, pb := versionParts(a), versionParts(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			if pa[i] < pb[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

func versionParts(v string) [3]int {
	var out [3]int
	v, _, _ = strings.Cut(v, "-")
	for i, s := range strings.SplitN(v, ".", 3) {
		n, err := strconv.Atoi(s)
		if err != nil {
			break
		}
		out[i] = n
	}
	return out
}

// helperEnv is the helper's environment: the given one without the
// variables that make Node or Playwright print what they do, requests'
// values included, and with TMPDIR in the helper's own directory, so the
// browsers' profiles are there and nothing of them outlives the run.
func helperEnv(env []string, dir string) []string {
	if env == nil {
		env = os.Environ()
	}
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(name) {
		case "DEBUG", "PWDEBUG", "NODE_DEBUG", "TMPDIR", "DEBUG_FILE":
			continue
		}
		out = append(out, kv)
	}
	return append(out, "TMPDIR="+dir)
}

// HelperSHA256 is the embedded helper's digest, for the provenance.
func HelperSHA256() string {
	return sha256Hex(helperScript)
}

// lastLines keeps the last lines the helper logged, for errors.
type lastLines struct {
	mu    sync.Mutex
	lines []string
	part  bytes.Buffer
}

const keepLines = 8

func (l *lastLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.part.Write(p)
	for {
		line, err := l.part.ReadString('\n')
		if err != nil {
			l.part.Reset()
			l.part.WriteString(line)
			break
		}
		l.lines = append(l.lines, strings.TrimRight(line, "\r\n"))
		if len(l.lines) > keepLines {
			l.lines = l.lines[len(l.lines)-keepLines:]
		}
	}
	return len(p), nil
}

func (l *lastLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// scanLines reads the helper's answers, one per line.
func scanLines(r io.Reader, fn func([]byte)) error {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 64*1024), 64*1024*1024)
	for s.Scan() {
		fn(s.Bytes())
	}
	return s.Err()
}
