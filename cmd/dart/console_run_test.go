package main

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

// A run whose console session names a node that cannot host a console is
// refused before anything is set up, as a definition error.
func TestRunConsolePreflight(t *testing.T) {
	dir, envFile, _ := labFiles(t)
	proc := func(node string) string {
		return writeFile(t, dir, node+".yaml", procHead+`sessions:
  vm: { type: console, node: `+node+` }
steps:
  - { id: a, title: A, action: { type: console.press, session: vm, keys: ret } }
`)
	}
	tests := []struct {
		name string
		args []string
		out  string
	}{
		{name: "a node without its console on", args: []string{proc("app"), "--env", envFile},
			out: "session \"vm\": node app does not have its console turned on: add console: {qmp: true} to its options in environment lab"},
		{name: "this host", args: []string{proc("local"), "--env", envFile},
			out: "session \"vm\": node local is not one of environment lab's own nodes, so it cannot host a console session"},
		{name: "no environment", args: []string{proc("local")},
			out: "session \"vm\": node local cannot host a console session: it needs an lxd-vm node with console: {qmp: true}, from the run's environment (--env)"},
		{name: "an undefined node", args: []string{proc("vm1"), "--env", envFile},
			out: "session \"vm\": node vm1 is not defined in environment lab (its nodes are app, db, local)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &lab{}
			env := l.env()
			env.lookupEnv = labSecret
			rec := filepath.Join(t.TempDir(), "rec")
			code, stdout, stderr := runCLI(t, env, append(tt.args, "--artifacts-dir", rec)...)
			assert.Equal(t, 2, code, stdout+stderr)
			assert.Contains(t, stdout+stderr, tt.out)
			assert.Empty(t, l.callsOf("setup"), "nothing is set up")
		})
	}
}
