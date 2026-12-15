package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/bgrewell/dart/internal/browser"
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
	environ             []string

	mu  sync.Mutex
	d   *browser.Driver
	log *capLog
}

// newBrowserHost reads DART_NODE and DART_PLAYWRIGHT_DIR from env.
func newBrowserHost(env runEnv) *browserHost {
	h := &browserHost{environ: env.environment()}
	if env.lookupEnv != nil {
		h.node, _ = env.lookupEnv("DART_NODE")
		h.playwrightDir, _ = env.lookupEnv("DART_PLAYWRIGHT_DIR")
	}
	return h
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
	h.log = &capLog{}
	h.d = browser.New(browser.Options{Node: h.node, PlaywrightDir: h.playwrightDir, SearchDirs: dirs, Log: h.log, Env: h.environ})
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
	d, log := h.d, h.log
	h.d, h.log = nil, nil
	h.mu.Unlock()
	if d == nil || !d.Started() {
		return nil, nil
	}
	errs := []error{d.Close(context.Background())}
	if rec != nil {
		if _, err := rec.AddRunLog(helperLogName, log.Bytes()); err != nil {
			errs = append(errs, err)
		}
	}
	p := d.Provenance()
	if p == nil {
		return nil, errors.Join(errs...)
	}
	md := runrecord.ManifestDriver{Name: p.Name, Version: p.Version, Package: p.Package, Runtime: "node " + p.Node, Protocol: p.Protocol, Helper: p.Helper}
	for _, b := range p.Browsers {
		md.Browsers = append(md.Browsers, runrecord.ManifestEngine{Engine: b.Engine, Version: b.Version})
	}
	return []runrecord.ManifestDriver{md}, errors.Join(errs...)
}

// capLog keeps a log up to maxHelperLog bytes, safe for concurrent use.
type capLog struct {
	mu        sync.Mutex
	b         bytes.Buffer
	truncated bool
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

// Bytes returns the log, with a note when it was cut.
func (l *capLog) Bytes() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := append([]byte{}, l.b.Bytes()...)
	if l.truncated {
		out = append(out, "\n[the log was cut at 4 MiB]\n"...)
	}
	return out
}
