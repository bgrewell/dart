// Package actions provides the engine's built-in action types: cli.exec,
// which runs a command on a node, and http.request.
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
	for _, a := range []engine.Action{cliExec(t, k), httpRequest(opts.Transport), scriptRun(t, k, sleep), manualConfirm(opts.Confirmer, now)} {
		if err := reg.AddAction(a); err != nil {
			return err
		}
	}
	return reg.AddSessionKind(httpSessionKind(opts.Transport))
}
