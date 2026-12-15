package environment

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// journal records every lifecycle call and what was shown, in order.
type journal struct{ lines []string }

func (j *journal) add(format string, args ...any) {
	j.lines = append(j.lines, fmt.Sprintf(format, args...))
}

func (j *journal) StartTask(task, node, _ string) Task {
	j.add("task %s@%s", task, node)
	return journalTask{j, task + "@" + node}
}
func (j *journal) PrintError(err error)      { j.add("error %v", err) }
func (j *journal) PrintNote(message string)  { j.add("note %s", message) }
func (j *journal) PrintHeader(header string) { j.add("header %s", header) }

type journalTask struct {
	j    *journal
	name string
}

func (t journalTask) Complete() { t.j.add("done %s", t.name) }
func (t journalTask) Error()    { t.j.add("failed %s", t.name) }

type fakeNode struct {
	name                string
	j                   *journal
	setupErr, downErr   error
	resumeErr, checkErr error
}

func (n *fakeNode) Setup() error    { n.j.add("setup %s", n.name); return n.setupErr }
func (n *fakeNode) Teardown() error { n.j.add("teardown %s", n.name); return n.downErr }
func (n *fakeNode) Execute(string, ...execution.ExecutionOption) (*execution.ExecutionResult, error) {
	return nil, nil
}
func (n *fakeNode) Close() error { return nil }

type resumableNode struct{ fakeNode }

func (n *resumableNode) ResumeCheck(o ifaces.ResumeOptions) error {
	n.j.add("check %s %s", n.name, o.Snapshot)
	return n.checkErr
}
func (n *resumableNode) Resume(o ifaces.ResumeOptions) error {
	n.j.add("resume %s %s", n.name, o.Snapshot)
	o.Note("restored")
	return n.resumeErr
}

type fakePlatform struct {
	name                 string
	j                    *journal
	configured           bool
	setupErr, downErr    error
	reuse, removeAdopted *bool
	created, adopted     []string
}

func (p *fakePlatform) Configured() bool { return p.configured }
func (p *fakePlatform) Setup() error     { p.j.add("setup %s", p.name); return p.setupErr }
func (p *fakePlatform) Teardown() error  { p.j.add("teardown %s", p.name); return p.downErr }
func (p *fakePlatform) Name() string     { return p.name }

type ownerPlatform struct{ fakePlatform }

func (p *ownerPlatform) SetReuseExisting(r bool)                { p.reuse = &r }
func (p *ownerPlatform) SetRemoveAdopted(r bool)                { p.removeAdopted = &r }
func (p *ownerPlatform) Resources() (created, adopted []string) { return p.created, p.adopted }

// world is two nodes, a and b, on a plain platform and one that owns its
// resources.
func world(j *journal) (map[string]ifaces.Node, []string, *fakePlatform, *ownerPlatform) {
	plain := &fakePlatform{name: "docker", j: j, configured: true}
	owner := &ownerPlatform{fakePlatform{name: "lxd", j: j, configured: true, created: []string{"network br0"}, adopted: []string{"project p"}}}
	nodes := map[string]ifaces.Node{"a": &fakeNode{name: "a", j: j}, "b": &resumableNode{fakeNode{name: "b", j: j}}}
	return nodes, []string{"b", "a"}, plain, owner
}

// only keeps the journal lines that start with one of prefixes.
func only(j *journal, prefixes ...string) []string {
	var out []string
	for _, l := range j.lines {
		for _, p := range prefixes {
			if strings.HasPrefix(l, p) {
				out = append(out, l)
				break
			}
		}
	}
	return out
}

func TestOrderedNodeNames(t *testing.T) {
	nodes := map[string]ifaces.Node{"z": nil, "a": nil, "m": nil, "q": nil}
	configs := []*config.NodeConfig{{Name: "m"}, {Name: "gone"}, {Name: "z"}, {Name: "m"}}
	assert.Equal(t, []string{"m", "z", "a", "q"}, OrderedNodeNames(nodes, configs))
}

func TestSetupAndCleanupOrder(t *testing.T) {
	j := &journal{}
	nodes, order, plain, owner := world(j)
	unconfigured := &fakePlatform{name: "off", j: j}
	l := New(nodes, order, []ifaces.PlatformManager{plain, unconfigured, owner}, WithReporter(j))
	require.NoError(t, l.SetupPlatforms())
	require.NoError(t, l.CheckResume())
	require.NoError(t, l.SetupNodes())
	assert.False(t, *owner.reuse, "a fresh run adopts nothing")
	assert.Equal(t, []string{"b", "a"}, l.Attempted())
	assert.Equal(t, []ifaces.PlatformManager{plain, owner}, l.SetUp())
	assert.Equal(t, []ifaces.PlatformManager{plain, owner}, l.Configured())

	require.NoError(t, l.Cleanup(l.Order(), l.Configured(), true))
	assert.Equal(t, []string{
		"task setting up docker environment@", "setup docker", "done setting up docker environment@",
		"task setting up lxd environment@", "setup lxd", "done setting up lxd environment@",
		"task running setup@b", "setup b", "done running setup@b",
		"task running setup@a", "setup a", "done running setup@a",
		"task running teardown@b", "teardown b", "done running teardown@b",
		"task running teardown@a", "teardown a", "done running teardown@a",
		"task tearing down lxd environment@", "teardown lxd", "done tearing down lxd environment@",
		"task tearing down docker environment@", "teardown docker", "done tearing down docker environment@",
		"note kept (--cleanup created): lxd project p",
	}, j.lines)
	assert.False(t, *owner.removeAdopted)
}

func TestSetupFailures(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name      string
		break_    func(*fakePlatform, *ownerPlatform, map[string]ifaces.Node)
		attempted []string
		setUp     []string
	}{
		{name: "first platform", break_: func(p *fakePlatform, _ *ownerPlatform, _ map[string]ifaces.Node) { p.setupErr = boom }},
		{name: "second platform", break_: func(_ *fakePlatform, o *ownerPlatform, _ map[string]ifaces.Node) { o.setupErr = boom }, setUp: []string{"docker"}},
		{name: "first node", break_: func(_ *fakePlatform, _ *ownerPlatform, n map[string]ifaces.Node) {
			n["b"].(*resumableNode).setupErr = boom
		}, attempted: []string{"b"}, setUp: []string{"docker", "lxd"}},
		{name: "second node", break_: func(_ *fakePlatform, _ *ownerPlatform, n map[string]ifaces.Node) {
			n["a"].(*fakeNode).setupErr = boom
		}, attempted: []string{"b", "a"}, setUp: []string{"docker", "lxd"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			j := &journal{}
			nodes, order, plain, owner := world(j)
			tt.break_(plain, owner, nodes)
			l := New(nodes, order, []ifaces.PlatformManager{plain, owner}, WithReporter(j))
			err := l.SetupPlatforms()
			if err == nil {
				err = l.SetupNodes()
			}
			require.ErrorIs(t, err, boom)
			assert.Equal(t, tt.attempted, l.Attempted())
			var setUp []string
			for _, p := range l.SetUp() {
				setUp = append(setUp, p.Name())
			}
			assert.Equal(t, tt.setUp, setUp)
			assert.Contains(t, j.lines, "error boom")

			// After an error, what was attempted is cleaned up, nodes first,
			// then platforms in reverse
			j.lines = nil
			l.CleanupAfterError()
			var want []string
			for _, n := range tt.attempted {
				want = append(want, "teardown "+n)
			}
			for i := len(tt.setUp) - 1; i >= 0; i-- {
				want = append(want, "teardown "+tt.setUp[i])
			}
			assert.Equal(t, want, only(j, "teardown"))
		})
	}
}

func TestSetupErrorHandler(t *testing.T) {
	boom := errors.New("boom")
	j := &journal{}
	nodes, order, plain, owner := world(j)
	plain.setupErr = boom
	nodes["b"].(*resumableNode).setupErr = boom
	var stages []string
	tries := 0
	l := New(nodes, order, []ifaces.PlatformManager{plain, owner}, WithReporter(j),
		WithSetupErrorHandler(func(stage string, err error) (bool, bool) {
			stages = append(stages, stage)
			tries++
			if tries == 1 {
				return true, false // retry docker once
			}
			return false, true // then continue past each failure
		}))
	require.NoError(t, l.SetupPlatforms())
	require.NoError(t, l.SetupNodes())
	assert.Equal(t, []string{"setting up docker environment", "setting up docker environment", "node 'b' setup"}, stages)
	assert.Equal(t, []string{"setup docker", "setup docker", "setup lxd", "setup b", "setup a"}, only(j, "setup"))
	assert.Equal(t, []ifaces.PlatformManager{owner}, l.SetUp(), "a platform continued past is not set up")
	assert.Equal(t, []string{"b", "a"}, l.Attempted(), "a node continued past is still cleaned up")
}

func TestCleanupModes(t *testing.T) {
	point := &config.ResumePoint{Name: "cp", Nodes: []string{"b"}}
	tests := []struct {
		mode      CleanupMode
		resume    bool
		teardowns []string
		kept      string
		remove    bool
	}{
		{mode: "", teardowns: []string{"teardown b", "teardown a", "teardown lxd", "teardown docker"}, kept: "note kept (--cleanup created): lxd project p"},
		{mode: CleanupCreated, resume: true, teardowns: []string{"teardown a", "teardown lxd", "teardown docker"}, kept: "note kept (--cleanup created): node b, lxd project p"},
		{mode: CleanupNone, kept: "note kept (--cleanup none): node b, node a, docker environment, lxd network br0, lxd project p"},
		{mode: CleanupAll, resume: true, teardowns: []string{"teardown b", "teardown a", "teardown lxd", "teardown docker"}, remove: true},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s resume=%v", tt.mode, tt.resume), func(t *testing.T) {
			j := &journal{}
			nodes, order, plain, owner := world(j)
			opts := []Option{WithReporter(j), WithCleanup(tt.mode)}
			if tt.resume {
				opts = append(opts, WithResume(point))
			}
			l := New(nodes, order, []ifaces.PlatformManager{plain, owner}, opts...)
			require.NoError(t, l.SetupPlatforms())
			require.NoError(t, l.CheckResume())
			require.NoError(t, l.SetupNodes())
			assert.Equal(t, tt.resume, *owner.reuse)
			j.lines = nil
			require.NoError(t, l.Cleanup(l.Order(), l.Configured(), true))
			assert.Equal(t, tt.teardowns, only(j, "teardown"))
			if tt.kept == "" {
				assert.Empty(t, only(j, "note kept"))
			} else {
				assert.Equal(t, []string{tt.kept}, only(j, "note kept"))
			}
			if tt.mode != CleanupNone {
				assert.Equal(t, tt.remove, *owner.removeAdopted)
			}
		})
	}
}

func TestResume(t *testing.T) {
	point := &config.ResumePoint{Name: "cp", Nodes: []string{"b"}}
	j := &journal{}
	nodes, order, plain, owner := world(j)
	l := New(nodes, order, []ifaces.PlatformManager{plain, owner}, WithReporter(j), WithResume(point))
	require.NoError(t, l.CheckResume())
	require.NoError(t, l.SetupNodes())
	assert.Equal(t, []string{
		"check b cp",
		"task resuming checkpoint@b", "resume b cp", "note b: restored", "done resuming checkpoint@b",
		"task running setup@a", "note recreating a (not part of checkpoint cp)", "teardown a", "setup a", "done running setup@a",
	}, j.lines)

	// A node that cannot resume is found before anything changes
	j2 := &journal{}
	nodes2, order2, _, _ := world(j2)
	bad := &config.ResumePoint{Name: "cp", Nodes: []string{"a", "b"}}
	nodes2["b"].(*resumableNode).checkErr = errors.New("no snapshot")
	err := New(nodes2, order2, nil, WithReporter(j2), WithResume(bad)).CheckResume()
	assert.EqualError(t, err, "cannot resume from checkpoint cp; nothing was changed: node b cannot resume from checkpoint cp: no snapshot\nnode a cannot resume from a checkpoint")
	assert.Equal(t, []string{"check b cp", "error node b cannot resume from checkpoint cp: no snapshot", "error node a cannot resume from a checkpoint"}, j2.lines)

	// A resume that fails is kept by --cleanup created but not listed
	j3 := &journal{}
	nodes3, order3, _, _ := world(j3)
	nodes3["b"].(*resumableNode).resumeErr = errors.New("restore failed")
	l3 := New(nodes3, order3, nil, WithReporter(j3), WithResume(point))
	assert.EqualError(t, l3.SetupNodes(), "resuming node b from checkpoint cp: restore failed")
	j3.lines = nil
	l3.CleanupAfterError()
	assert.Empty(t, only(j3, "teardown", "note kept"))
}

func TestCleanupStopsOrContinues(t *testing.T) {
	boom := errors.New("boom")
	j := &journal{}
	nodes, order, plain, owner := world(j)
	nodes["b"].(*resumableNode).downErr = boom
	owner.downErr = boom
	l := New(nodes, order, []ifaces.PlatformManager{plain, owner}, WithReporter(j))
	assert.ErrorIs(t, l.Cleanup(order, l.Configured(), true), boom)
	assert.Equal(t, []string{"teardown b"}, only(j, "teardown"), "normal teardown stops at the first failure")

	j.lines = nil
	l.CheckpointTaken()
	require.NoError(t, l.Cleanup(order, l.Configured(), false))
	assert.Equal(t, []string{"teardown b", "teardown a", "teardown lxd", "teardown docker"}, only(j, "teardown"))
	assert.Equal(t, []string{"error cleaning up node b: boom", "error cleaning up lxd environment: boom"}, only(j, "error"))
	assert.Equal(t, []string{"note checkpoint snapshots were deleted with their nodes; use --cleanup none to keep them for --resume"}, only(j, "note checkpoint"))
}

func TestTeardownOnly(t *testing.T) {
	boom := errors.New("boom")
	j := &journal{}
	nodes, order, plain, owner := world(j)
	nodes["b"].(*resumableNode).downErr = boom
	plain.downErr = boom
	off := &fakePlatform{name: "off", j: j}
	l := New(nodes, order, []ifaces.PlatformManager{plain, off, owner}, WithReporter(j))
	var failed []string
	fail := func(err error) { failed = append(failed, err.Error()) }
	l.TeardownNodes(fail)
	l.TeardownPlatforms(fail)
	assert.Equal(t, []string{"teardown b", "teardown a", "teardown lxd", "teardown docker"}, only(j, "teardown"))
	assert.Equal(t, []string{"cleaning up node b: boom", "cleaning up docker environment: boom"}, failed)
}

// Without a reporter or handler, the lifecycle shows nothing and stops at
// the first failure.
func TestDefaults(t *testing.T) {
	j := &journal{}
	nodes, order, plain, _ := world(j)
	plain.setupErr = errors.New("boom")
	l := New(nodes, order, []ifaces.PlatformManager{plain})
	assert.Error(t, l.SetupPlatforms())
	assert.Equal(t, CleanupCreated, l.Mode())
	assert.Equal(t, []string{"setup docker"}, j.lines)
}
