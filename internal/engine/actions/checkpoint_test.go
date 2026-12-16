package actions

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// snapNode is a fakeNode that takes snapshots, logging every call.
type snapNode struct {
	fakeNode
	name    string
	log     *[]string
	have    []string
	snapErr error
}

func (n *snapNode) Snapshot(name string, stateful bool) error {
	*n.log = append(*n.log, fmt.Sprintf("snapshot %s %s %v", n.name, name, stateful))
	return n.snapErr
}
func (n *snapNode) RestoreSnapshot(string, bool) error { return nil }
func (n *snapNode) DeleteSnapshot(name string) error {
	*n.log = append(*n.log, "delete "+n.name+" "+name)
	return nil
}
func (n *snapNode) Snapshots() ([]string, error) { return n.have, nil }

// nodesOf is an environment's nodes, none of them set up.
func nodesOf(names ...string) map[string]ifaces.Node {
	out := map[string]ifaces.Node{}
	for _, n := range names {
		out[n] = nil
	}
	return out
}

func checkpointAction(t *testing.T, opts Options) *engine.Action {
	a, ok := registry(t, opts).LookupAction(engine.CheckpointAction)
	require.True(t, ok)
	assert.True(t, a.Internal, "no definition names it in an action: block")
	return a
}

func TestCheckpointTake(t *testing.T) {
	var log []string
	app := &snapNode{name: "app", log: &log, have: []string{"base"}}
	db := &snapNode{name: "db", log: &log}
	broken := &snapNode{name: "broken", log: &log, snapErr: errors.New("no space")}
	nodes := nodesOf("unset")
	nodes["app"], nodes["db"], nodes["broken"], nodes["plain"] = app, db, broken, &fakeNode{}
	a := checkpointAction(t, Options{Environment: "lab", Nodes: nodes})
	obs, err := a.Run(context.Background(), engine.StepContext{}, engine.Params{"name": "base", "nodes": []any{"app", "db"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"delete app base", "snapshot app base false", "snapshot db base false"}, log, "an earlier snapshot of the name is replaced")
	assert.Equal(t, []string{"sync"}, app.commands, "flushed before a disk-only snapshot")
	assert.Equal(t, "checkpoint", obs.Kind)
	assert.Equal(t, map[string]any{"name": "base", "nodes": []any{"app", "db"}, "stateful": false}, obs.Document)

	log = nil
	app.commands = nil
	_, err = a.Run(context.Background(), engine.StepContext{}, engine.Params{"name": "base", "nodes": []any{"app"}, "stateful": true})
	require.NoError(t, err)
	assert.Empty(t, app.commands, "a stateful snapshot keeps the page cache")
	assert.Equal(t, []string{"delete app base", "snapshot app base true"}, log)

	for _, tc := range []struct {
		name   string
		params engine.Params
		ctx    func() context.Context
		want   string
	}{
		{name: "a node that is not set up", params: engine.Params{"name": "x", "nodes": []any{"unset"}}, want: "node unset is not set up"},
		{name: "a node that is not defined", params: engine.Params{"name": "x", "nodes": []any{"nope"}}, want: "node nope is not defined in environment lab"},
		{name: "a node that cannot snapshot", params: engine.Params{"name": "x", "nodes": []any{"plain"}}, want: "node plain: checkpoint \"x\": the node does not support snapshots"},
		{name: "a failed snapshot", params: engine.Params{"name": "x", "nodes": []any{"broken"}}, want: "node broken: checkpoint \"x\": no space"},
		{name: "no nodes", params: engine.Params{"name": "x"}, want: "nodes must be a list of node names"},
		{name: "nodes that are not names", params: engine.Params{"name": "x", "nodes": []any{1}}, want: "nodes must be a list of node names"},
		{name: "canceled", params: engine.Params{"name": "x", "nodes": []any{"app"}}, ctx: func() context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx
		}, want: "context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			if tc.ctx != nil {
				ctx = tc.ctx()
			}
			_, err := a.Run(ctx, engine.StepContext{}, tc.params)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestCheckpointPreflight(t *testing.T) {
	a := checkpointAction(t, Options{Environment: "lab", Nodes: nodesOf("app", "box", "c"),
		NodeTypes: map[string]string{"app": "lxd-vm", "box": "docker", "c": "lxd"}})
	for _, tc := range []struct {
		name  string
		nodes []any
		want  []string
	}{
		{name: "nodes that take snapshots", nodes: []any{"app", "c"}},
		{name: "a node that does not", nodes: []any{"box"}, want: []string{"node box is of type docker, which cannot take snapshots, so it cannot be checkpointed (supported: lxd, lxd-vm)"}},
		{name: "an undefined node", nodes: []any{"nope"}, want: []string{"node nope is not defined in environment lab (its nodes are app, box, c)"}},
		{name: "no nodes", nodes: nil, want: []string{"nodes must be a list of node names"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := engine.Params{"name": "x"}
			if tc.nodes != nil {
				p["nodes"] = tc.nodes
			}
			var got []string
			for _, err := range a.Preflight(p, nil) {
				got = append(got, err.Error())
			}
			assert.Equal(t, tc.want, got)
		})
	}
	// Without an environment, no node is defined
	a = checkpointAction(t, Options{Nodes: nodesOf()})
	errs := a.Preflight(engine.Params{"name": "x", "nodes": []any{"app"}}, nil)
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Error(), "the run has no environment")
}
