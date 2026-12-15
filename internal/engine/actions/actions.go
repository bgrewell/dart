// Package actions provides the engine's built-in action types: cli.exec,
// which runs a command on a node, and http.request.
package actions

import (
	"net/http"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/pkg/ifaces"
)

// Options are what the actions need from the run.
type Options struct {
	// Nodes are the nodes cli.exec can target, by name.
	Nodes map[string]ifaces.Node
	// Transport, when set, carries http.request's requests, for tests.
	Transport http.RoundTripper
}

// Register adds the built-in actions to reg.
func Register(reg *engine.Registry, opts Options) error {
	for _, a := range []engine.Action{cliExec(opts.Nodes), httpRequest(opts.Transport)} {
		if err := reg.AddAction(a); err != nil {
			return err
		}
	}
	return nil
}
