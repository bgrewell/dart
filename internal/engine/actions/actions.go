// Package actions provides the engine's built-in action types: cli.exec,
// which runs a command on a node, http.request, and the browser and
// console actions, with the session types they run in and their live
// assertions.
package actions

import (
	"context"
	"net/http"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/manual"
	"github.com/bgrewell/dart/pkg/ifaces"
)

// Options are what the actions need from the run.
type Options struct {
	// Nodes are the nodes cli.exec and script.run can target, by name. A
	// name whose node is nil is one the environment defines but has not
	// set up yet: pre-flight accepts it, and a step fails on it.
	Nodes map[string]ifaces.Node
	// Environment is the ID of the environment the nodes come from, for
	// messages; empty when the run has none.
	Environment string
	// NodeTypes are the types of the environment's nodes, by name, so
	// pre-flight can refuse a checkpoint on a node that cannot take
	// snapshots; a node not in it is not checked.
	NodeTypes map[string]string
	// Transport, when set, carries http.request's requests, for tests.
	Transport http.RoundTripper
	// KillGrace is how long a timed-out command has between SIGTERM and
	// SIGKILL; zero means DefaultKillGrace.
	KillGrace time.Duration
	// Sleep, when set, waits between a script's tries, for tests.
	Sleep func(context.Context, time.Duration) error
	// Confirmer gets manual steps confirmed; nil means nobody can, and
	// they are blocked.
	Confirmer manual.Confirmer
	// Now, when set, is the clock confirmations are timed by, for tests.
	Now func() time.Time
	// Browser is the run's browser helper; nil where no browser can run,
	// as in dart validate, where opening a browser session fails.
	Browser BrowserDriver
	// ConsoleHost says why a node of the run's environment cannot host a
	// console session, or nil when it can; pre-flight asks it. Nil means
	// the run has no environment, so no node can.
	ConsoleHost func(node string) error
	// Secrets lists the run's secret values, as its redactor holds them,
	// so console screen text is cleared of a secret even where it wraps
	// from one row to the next; nil means none.
	Secrets func() []string
}

// Register adds the built-in actions to reg.
func Register(reg *engine.Registry, opts Options) error {
	k := killer{grace: opts.KillGrace}
	if k.grace <= 0 {
		k.grace = DefaultKillGrace
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	sleep := opts.Sleep
	if sleep == nil {
		sleep = sleepContext
	}
	t := targets{nodes: opts.Nodes, env: opts.Environment}
	for _, a := range []engine.Action{cliExec(t, k), httpRequest(opts.Transport), scriptRun(t, k, sleep), manualConfirm(opts.Confirmer, now), checkpointTake(t, opts.NodeTypes)} {
		if err := reg.AddAction(a); err != nil {
			return err
		}
	}
	if err := reg.AddSessionKind(httpSessionKind(opts.Transport)); err != nil {
		return err
	}
	if err := registerBrowser(reg, opts.Browser); err != nil {
		return err
	}
	if err := registerConsole(reg, t, opts.ConsoleHost, opts.Secrets); err != nil {
		return err
	}
	return reg.AddAction(scriptPlaywright(opts.Browser, sleep))
}

// registerConsole adds the console session type, actions and assertion.
func registerConsole(reg *engine.Registry, t targets, host func(string) error, secrets func() []string) error {
	if err := reg.AddSessionKind(consoleSessionKind(t, host, secrets)); err != nil {
		return err
	}
	for _, a := range consoleActions() {
		if err := reg.AddAction(a); err != nil {
			return err
		}
	}
	for _, a := range consoleAssertions() {
		if err := reg.AddAssertion(a); err != nil {
			return err
		}
	}
	return nil
}

// registerBrowser adds the browser session type, actions and assertions.
func registerBrowser(reg *engine.Registry, d BrowserDriver) error {
	if err := reg.AddSessionKind(browserSessionKind(d)); err != nil {
		return err
	}
	if err := reg.AddCapture(screenshotCapture()); err != nil {
		return err
	}
	for _, a := range browserActions(d) {
		if err := reg.AddAction(a); err != nil {
			return err
		}
	}
	for _, a := range browserAssertions(d) {
		if err := reg.AddAssertion(a); err != nil {
			return err
		}
	}
	return nil
}
