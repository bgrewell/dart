package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/bgrewell/dart/internal/browser"
	"github.com/bgrewell/dart/internal/engine/actions"
	"github.com/bgrewell/dart/internal/runrecord"
)

// maxHelperLog bounds the browser helper's log kept for the record.
const maxHelperLog = 4 << 20

// helperLogName is the browser helper's log in the record's logs/.
const helperLogName = "browser-helper"

// browserHost gives the browser actions the run's browser helper: each
// run, a case of dart test included, gets a driver of its own, which
// starts the helper only if a step needs a browser.
type browserHost struct {
	node, playwrightDir string
	// browserDir is DART_BROWSER_DIR; managedDir the directory dart
	// browser install fills by default, "" when it does not exist.
	browserDir, managedDir string
	environ                []string

	mu  sync.Mutex
	d   *browser.Driver
	log *capLog
	// console and network are the run's browser logs, as JSON lines, and
	// traces the sessions' traces to keep, by session.
	console, network *capLog
	traces           []keptTrace
	// nodeArgs go to node before the helper, for TypeScript playwright
	// scripts; nodeVersion is node's, once asked, for them.
	nodeArgs    []string
	nodeVersion func() (string, error)
	versionOnce sync.Once
	version     string
	versionErr  error
}

// keptTrace is a session's trace, in the helper's directory.
type keptTrace struct{ session, path string }

// newBrowserHost reads DART_NODE and DART_PLAYWRIGHT_DIR from env.
func newBrowserHost(env runEnv) *browserHost {
	h := &browserHost{environ: env.environment()}
	if env.lookupEnv != nil {
		h.node, _ = env.lookupEnv("DART_NODE")
		h.playwrightDir, _ = env.lookupEnv("DART_PLAYWRIGHT_DIR")
		h.browserDir, _ = env.lookupEnv("DART_BROWSER_DIR")
	}
	if env.managedDir != nil {
		h.managedDir = existingDir(env.managedDir())
	}
	h.nodeVersion = func() (string, error) {
		return browser.NodeVersion(context.Background(), h.options(nil).Resolve().Node)
	}
	return h
}

// existingDir is dir, when it is a directory, else "".
func existingDir(dir string) string {
	if dir == "" {
		return ""
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return ""
	}
	return dir
}

// options are the driver's options, with search dirs dirs.
func (h *browserHost) options(dirs []string) browser.Options {
	return browser.Options{Node: h.node, PlaywrightDir: h.playwrightDir, BrowserDir: h.browserDir, ManagedDir: h.managedDir,
		SearchDirs: dirs, Env: h.environ, NodeArgs: h.nodeArgs}
}

// PrepareTypeScript implements actions.TypeScriptPreparer: pre-flight
// asks it for a run with a TypeScript playwright script. It refuses a
// Node too old to strip types, and has node started with
// --experimental-strip-types where Node needs it. A node that cannot be
// run is left for the first browser step to report.
func (h *browserHost) PrepareTypeScript() error {
	h.versionOnce.Do(func() { h.version, h.versionErr = h.nodeVersion() })
	if h.versionErr != nil {
		return nil
	}
	args, err := browser.TypeScriptArgs(h.version)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nodeArgs = args
	return nil
}

// StopHelper implements actions.HelperStopper.
func (h *browserHost) StopHelper(reason string) {
	if d := h.driver(); d != nil {
		d.Stop(reason)
	}
}

// Call implements actions.BrowserDriver.
func (h *browserHost) Call(ctx context.Context, op string, params any, timeout time.Duration, out any) error {
	d := h.driver()
	if d == nil {
		return errors.New("browser sessions are not available here")
	}
	return d.Call(ctx, op, params, timeout, out)
}

// AddBrowser implements actions.BrowserDriver.
func (h *browserHost) AddBrowser(b browser.BrowserVersion) {
	if d := h.driver(); d != nil {
		d.AddBrowser(b)
	}
}

func (h *browserHost) driver() *browser.Driver {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.d
}

// begin gives a run a driver of its own. Playwright is looked for in
// DART_PLAYWRIGHT_DIR, then from procDir, then from the working
// directory.
func (h *browserHost) begin(procDir string) {
	dirs := []string{procDir}
	if wd, err := os.Getwd(); err == nil {
		dirs = append(dirs, wd)
	}
	for i, d := range dirs {
		if abs, err := filepath.Abs(d); err == nil {
			dirs[i] = abs
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log, h.console, h.network, h.traces = &capLog{}, &capLog{jsonl: true}, &capLog{jsonl: true}, nil
	opts := h.options(dirs)
	opts.Log = h.log
	h.d = browser.New(opts)
}

// start starts the run's helper and checks its hello, for pre-flight;
// begin must have given the run its driver.
func (h *browserHost) start() error {
	d := h.driver()
	if d == nil {
		return errors.New("browser sessions are not available here")
	}
	return d.Start(context.Background())
}

// end stops the run's helper, when it started, after the run's sessions
// have closed; it stores the helper's log in rec and returns the driver
// for the manifest.
func (h *browserHost) end(rec *runrecord.Recorder) ([]runrecord.ManifestDriver, error) {
	h.mu.Lock()
	d, log, console, network, traces := h.d, h.log, h.console, h.network, h.traces
	h.d, h.log, h.console, h.network, h.traces = nil, nil, nil, nil, nil
	h.mu.Unlock()
	if d == nil || !d.Started() {
		return nil, nil
	}
	var errs []error
	// The traces are in the helper's directory, which closing removes
	for _, t := range traces {
		errs = append(errs, keepTrace(d, rec, t))
	}
	errs = append(errs, d.Close(context.Background()))
	if rec != nil {
		if _, err := rec.AddRunLog(helperLogName, log.Bytes()); err != nil {
			errs = append(errs, err)
		}
		for name, l := range map[string]*capLog{"console": console, "network": network} {
			if l.Len() == 0 {
				continue
			}
			if _, err := rec.AddRunEvidence(runrecord.BrowserDir+"/"+name+".jsonl", bytes.NewReader(l.Bytes()), runrecord.EvidenceBrowserLog); err != nil {
				errs = append(errs, err)
			}
		}
	}
	p := d.Provenance()
	if p == nil {
		return nil, errors.Join(errs...)
	}
	md := runrecord.ManifestDriver{Name: p.Name, Version: p.Version, Package: p.Package, Runtime: "node " + p.Node, Protocol: p.Protocol, Helper: p.Helper, Source: p.Source}
	for _, b := range p.Browsers {
		md.Browsers = append(md.Browsers, runrecord.ManifestEngine{Engine: b.Engine, Version: b.Version})
	}
	return []runrecord.ManifestDriver{md}, errors.Join(errs...)
}

// keepTrace moves a session's trace into the record, as
// browser/<session>-trace.zip, or, without a record, removes it.
func keepTrace(d *browser.Driver, rec *runrecord.Recorder, t keptTrace) error {
	f, err := d.TakeFile(t.path)
	if err != nil {
		return fmt.Errorf("the trace of session %s: %w", t.session, err)
	}
	if rec == nil {
		return f.Close()
	}
	_, err = rec.AddRunEvidence(runrecord.BrowserDir+"/"+t.session+"-trace.zip", f, runrecord.EvidenceTrace)
	return errors.Join(err, f.Close())
}

// TakeFile implements actions.BrowserFiles.
func (h *browserHost) TakeFile(path string) (io.ReadCloser, error) {
	d := h.driver()
	if d == nil {
		return nil, errors.New("browser sessions are not available here")
	}
	return d.TakeFile(path)
}

// KeepTrace implements actions.BrowserEvidence.
func (h *browserHost) KeepTrace(session, path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.d != nil {
		h.traces = append(h.traces, keptTrace{session, path})
	}
}

// AddBrowserEvents implements actions.BrowserEvidence: each console
// message and request becomes a line of browser/console.jsonl or
// browser/network.jsonl, with its session and step.
func (h *browserHost) AddBrowserEvents(session, step string, ev actions.BrowserEvents) {
	h.mu.Lock()
	console, network := h.console, h.network
	h.mu.Unlock()
	if console == nil {
		return
	}
	write := func(l *capLog, entries []map[string]any, dropped int) {
		for _, e := range entries {
			line := map[string]any{"session": session, "step": step}
			for k, v := range e {
				if k != "session" && k != "step" {
					line[k] = v
				}
			}
			l.writeJSON(line)
		}
		if dropped > 0 {
			l.writeJSON(map[string]any{"session": session, "step": step, "dropped": dropped})
		}
	}
	write(console, ev.Console, ev.DroppedConsole)
	write(network, ev.Network, ev.DroppedNetwork)
}

// capLog keeps a log up to maxHelperLog bytes, safe for concurrent use.
type capLog struct {
	mu        sync.Mutex
	b         bytes.Buffer
	truncated bool
	// jsonl marks a log of JSON lines, whose cut is noted as one.
	jsonl bool
}

func (l *capLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if room := maxHelperLog - l.b.Len(); room < len(p) {
		if room > 0 {
			l.b.Write(p[:room])
		}
		l.truncated = true
		return len(p), nil
	}
	l.b.Write(p)
	return len(p), nil
}

// writeJSON adds v as a line of JSON, whole or not at all.
func (l *capLog) writeJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.b.Len()+len(data)+1 > maxHelperLog {
		l.truncated = true
		return
	}
	l.b.Write(data)
	l.b.WriteByte('\n')
}

// Len returns the log's length.
func (l *capLog) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Len()
}

// Bytes returns the log, with a note when it was cut.
func (l *capLog) Bytes() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := append([]byte{}, l.b.Bytes()...)
	switch {
	case l.truncated && l.jsonl:
		out = append(out, `{"truncated":"the log was cut at 4 MiB"}`+"\n"...)
	case l.truncated:
		out = append(out, "\n[the log was cut at 4 MiB]\n"...)
	}
	return out
}
