package internal

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateRunModes(t *testing.T) {
	tests := []struct {
		name    string
		modes   RunModes
		want    CleanupMode
		wantErr string
	}{
		{"default is created", RunModes{Iterations: 1}, CleanupCreated, ""},
		{"created", RunModes{Cleanup: "created", Iterations: 1}, CleanupCreated, ""},
		{"none", RunModes{Cleanup: "none", Iterations: 1}, CleanupNone, ""},
		{"all", RunModes{Cleanup: "all", Iterations: 1}, CleanupAll, ""},
		{"resume with cleanup", RunModes{Resume: "cp", Cleanup: "none", Iterations: 1}, CleanupNone, ""},
		{"resume with iterations", RunModes{Resume: "cp", Iterations: 3}, CleanupCreated, ""},
		{"setup-only without cleanup", RunModes{SetupOnly: true, Iterations: 1}, CleanupCreated, ""},
		{"teardown-only without cleanup", RunModes{TeardownOnly: true, Iterations: 1}, CleanupCreated, ""},
		{"invalid value", RunModes{Cleanup: "some", Iterations: 1}, "",
			`cleanup must be "created", "none" or "all" (got "some")`},
		{"value is case sensitive", RunModes{Cleanup: "None", Iterations: 1}, "", `(got "None")`},
		{"resume with teardown-only", RunModes{Resume: "cp", TeardownOnly: true, Iterations: 1}, "",
			"--resume cannot be combined with --teardown-only"},
		{"cleanup with teardown-only", RunModes{Cleanup: "all", TeardownOnly: true, Iterations: 1}, "",
			"--cleanup does not apply to --teardown-only"},
		{"explicit created with teardown-only", RunModes{Cleanup: "created", TeardownOnly: true, Iterations: 1}, "",
			"--cleanup does not apply to --teardown-only"},
		{"cleanup with setup-only", RunModes{Cleanup: "none", SetupOnly: true, Iterations: 1}, "",
			"--cleanup does not apply to --setup-only"},
		{"none with iterations", RunModes{Cleanup: "none", Iterations: 2}, "",
			"--cleanup none cannot be used with --iterations above 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ValidateRunModes(tt.modes)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func checkpointConfig(title, name string, nodes ...string) *config.StepConfig {
	return &config.StepConfig{Name: title, Node: nodes,
		Step: config.StepDetails{Type: config.StepTypeCheckpoint, Options: map[string]interface{}{"name": name}}}
}

func execStepConfig(title, command string, nodes ...string) *config.StepConfig {
	return &config.StepConfig{Name: title, Node: nodes,
		Step: config.StepDetails{Type: "execute", Options: map[string]interface{}{"command": command}}}
}

func TestPlanResume(t *testing.T) {
	nodes := []*config.NodeConfig{
		{Name: "vm", Type: "lxd-vm"}, {Name: "ct", Type: "lxd"}, {Name: "box", Type: "docker"},
	}
	setup := []*config.StepConfig{
		checkpointConfig("lxd checkpoint", "installed", "vm"),
		checkpointConfig("lxd checkpoint", "installed", "ct"),
		checkpointConfig("docker checkpoint", "docker-cp", "box"),
	}
	tests := []struct {
		name    string
		cfg     *config.Configuration
		resume  string
		want    *config.ResumePoint
		wantErr string
	}{
		{"no resume", &config.Configuration{}, "", nil, ""},
		{"lxd nodes", &config.Configuration{Nodes: nodes, Setup: setup}, "installed",
			&config.ResumePoint{Name: "installed", Nodes: []string{"vm", "ct"}, LastIndex: 1, LaterCheckpoints: []string{"docker-cp"}}, ""},
		{"unknown checkpoint", &config.Configuration{Nodes: nodes, Setup: setup}, "nope", nil,
			`no checkpoint with that name; available checkpoints: "installed", "docker-cp"`},
		{"node without resume", &config.Configuration{Nodes: nodes, Setup: setup}, "docker-cp", nil,
			`--resume "docker-cp": node "box" is a docker node, which cannot resume from a checkpoint (supported: lxd, lxd-vm)`},
		{"docker block", &config.Configuration{Nodes: nodes, Setup: setup, Docker: &config.DockerConfig{}}, "installed", nil,
			"resume supports LXD platforms only; remove the docker: block or run without --resume"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := PlanResume(tt.cfg, tt.resume)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// resumableNode is a trackingNode that can snapshot and resume, as an lxd
// node can.
type resumableNode struct {
	trackingNode
	resumeErr error
	checkErr  error
}

var _ ifaces.Resumer = &resumableNode{}

func (n *resumableNode) ResumeCheck(opts ifaces.ResumeOptions) error {
	n.log("check:" + n.name + ":" + opts.Snapshot)
	return n.checkErr
}

func (n *resumableNode) log(event string) {
	n.mu.Lock()
	*n.events = append(*n.events, event)
	n.mu.Unlock()
}

func (n *resumableNode) Resume(opts ifaces.ResumeOptions) error {
	n.log(fmt.Sprintf("resume:%s:%s:%v:%v", n.name, opts.Snapshot, opts.Stateful, opts.LaterCheckpoints))
	if opts.Note != nil {
		opts.Note("resumed")
	}
	return n.resumeErr
}
func (n *resumableNode) Snapshot(name string, _ bool) error {
	n.log("snapshot:" + n.name + ":" + name)
	return nil
}
func (n *resumableNode) RestoreSnapshot(string, bool) error { return nil }
func (n *resumableNode) DeleteSnapshot(string) error        { return nil }

// ownerPlatform is a platform that adopts resources, as the lxd wrapper
// does.
type ownerPlatform struct {
	fakePlatform
	reuse            bool
	removeAdopted    bool
	created, adopted []string
	// teardownRemovedAdopted records removeAdopted at each Teardown
	teardownRemovedAdopted []bool
}

func (p *ownerPlatform) SetReuseExisting(reuse bool)     { p.reuse = reuse }
func (p *ownerPlatform) SetRemoveAdopted(remove bool)    { p.removeAdopted = remove }
func (p *ownerPlatform) Resources() ([]string, []string) { return p.created, p.adopted }
func (p *ownerPlatform) Teardown() error {
	p.teardownRemovedAdopted = append(p.teardownRemovedAdopted, p.removeAdopted)
	return p.fakePlatform.Teardown()
}

var _ ifaces.ResourceOwner = &ownerPlatform{}

// resumeFixture is a suite with two resumable nodes and a plain one, a
// checkpoint fanned out over vm and ct, a step on each side of it, and a
// teardown step.
type resumeFixture struct {
	*controllerFixture
	platform *ownerPlatform
	setup    []*config.StepConfig
	teardown []*config.StepConfig
}

func newResumeFixture() *resumeFixture {
	f := &resumeFixture{controllerFixture: &controllerFixture{nodes: map[string]ifaces.Node{}, formatter: &recordingFormatter{}}}
	for _, name := range []string{"vm", "ct", "plain"} {
		mock := nodetypes.NewMockNode()
		mock.SetResponse("true", 0, "", "")
		mock.SetResponse("false", 1, "", "")
		mock.SetResponse("sync", 0, "", "")
		base := trackingNode{MockNode: mock, name: name, events: &f.events, mu: &f.mu}
		if name == "plain" {
			f.nodes[name] = &base
		} else {
			f.nodes[name] = &resumableNode{trackingNode: base}
		}
		f.configs = append(f.configs, &config.NodeConfig{Name: name})
	}
	f.platform = &ownerPlatform{fakePlatform: fakePlatform{name: "lxd", configured: true},
		created: []string{"network extra"}, adopted: []string{"project proj"}}
	f.setup = []*config.StepConfig{
		execStepConfig("before", "true", "vm"),
		execStepConfig("before", "true", "ct"),
		checkpointConfig("checkpoint", "installed", "vm"),
		checkpointConfig("checkpoint", "installed", "ct"),
		execStepConfig("after", "true", "vm"),
		checkpointConfig("final checkpoint", "final", "vm"),
	}
	f.teardown = []*config.StepConfig{execStepConfig("user teardown", "true", "plain")}
	return f
}

func (f *resumeFixture) controller(resume bool, mode CleanupMode, tests []*config.TestConfig) *TestController {
	tc := NewTestController("suite", []ifaces.PlatformManager{f.platform}, f.nodes, f.configs,
		f.setup, f.teardown, tests, false, false, false, false, false, false, "", "", f.formatter)
	tc.SetCleanup(mode)
	if !resume {
		// A fresh run adopts nothing
		f.platform.created = append(f.platform.created, f.platform.adopted...)
		f.platform.adopted = nil
	}
	if resume {
		point, err := config.FindResumePoint(f.setup, "installed")
		if err != nil {
			panic(err)
		}
		tc.SetResume(point)
	}
	return tc
}

func (f *resumeFixture) eventsWithPrefix(prefix string) []string {
	var out []string
	for _, e := range f.events {
		if strings.HasPrefix(e, prefix) {
			out = append(out, e)
		}
	}
	return out
}

func (f *resumeFixture) notesContaining(s string) []string {
	var out []string
	for _, n := range f.formatter.notes {
		if strings.Contains(n, s) {
			out = append(out, n)
		}
	}
	return out
}

func TestControllerResumedRun(t *testing.T) {
	f := newResumeFixture()
	tc := f.controller(true, CleanupCreated, []*config.TestConfig{execTest("t", "vm", "true", nil)})
	require.NoError(t, tc.Run())

	// The checkpoint's nodes are resumed, the other node is recreated
	// Every checkpoint node is checked before any node is changed
	assert.Equal(t, []string{"check:vm:installed", "check:ct:installed",
		"resume:vm:installed:false:[final]", "resume:ct:installed:false:[final]",
		"teardown:plain", "setup:plain"}, f.events[:6])
	assert.Empty(t, f.eventsWithPrefix("setup:vm"))
	assert.Empty(t, f.eventsWithPrefix("setup:ct"))
	assert.Len(t, f.notesContaining("recreating plain (not part of checkpoint installed)"), 1)
	// Resume's notes are reported against the node
	assert.Equal(t, []string{"vm: resumed", "ct: resumed"}, f.notesContaining(": resumed"))
	assert.Contains(t, f.formatter.tasks, nodeResumeMsg+"@vm")

	// Every copy up to and including the checkpoint is skipped; later
	// steps run
	assert.Equal(t, []string{"before", "before", "checkpoint", "checkpoint"}, f.formatter.skips)
	assert.Contains(t, f.formatter.tasks, "after@vm")
	assert.Equal(t, []string{"snapshot:vm:final"}, f.eventsWithPrefix("snapshot:"),
		"the skipped checkpoint takes no snapshot; the later one runs")

	// Platform adopted; resumed nodes and adopted resources kept
	assert.True(t, f.platform.reuse)
	assert.Equal(t, []bool{false}, f.platform.teardownRemovedAdopted)
	assert.Equal(t, []string{"teardown:plain", "teardown:plain"}, f.eventsWithPrefix("teardown:"))
	kept := f.notesContaining("kept (--cleanup created)")
	require.Len(t, kept, 1)
	assert.Contains(t, kept[0], "node vm, node ct, lxd project proj")
	assert.NotContains(t, kept[0], "network extra")
	assert.Empty(t, f.notesContaining("checkpoint snapshots were deleted"), "no note on a resumed run")
}

func TestControllerResumeSkipReason(t *testing.T) {
	f := newResumeFixture()
	tc := f.controller(true, CleanupCreated, nil)
	assert.Equal(t, "resumed from checkpoint installed", tc.resumeSkipReason())
}

func TestControllerFreshRunCheckpoints(t *testing.T) {
	tests := []struct {
		name          string
		mode          CleanupMode
		wantTeardowns []string
		wantRemoveAll []bool
		wantKept      string
		wantNote      bool
	}{
		{"created removes everything", CleanupCreated,
			[]string{"teardown:vm", "teardown:ct", "teardown:plain"}, []bool{false}, "", true},
		{"all removes everything", CleanupAll,
			[]string{"teardown:vm", "teardown:ct", "teardown:plain"}, []bool{true}, "", true},
		{"none keeps everything", CleanupNone, nil, nil,
			"kept (--cleanup none): node vm, node ct, node plain, lxd network extra, lxd project proj", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newResumeFixture()
			tc := f.controller(false, tt.mode, []*config.TestConfig{execTest("t", "vm", "true", nil)})
			require.NoError(t, tc.Run())

			assert.False(t, f.platform.reuse, "a fresh run adopts nothing")
			assert.Equal(t, []string{"snapshot:vm:installed", "snapshot:ct:installed", "snapshot:vm:final"}, f.eventsWithPrefix("snapshot:"))
			assert.Empty(t, f.formatter.skips)
			assert.Equal(t, tt.wantTeardowns, f.eventsWithPrefix("teardown:"))
			assert.Equal(t, tt.wantRemoveAll, f.platform.teardownRemovedAdopted)
			// User teardown steps run whatever the mode
			assert.Contains(t, f.formatter.tasks, "user teardown@plain")
			if tt.wantKept != "" {
				assert.Equal(t, []string{tt.wantKept}, f.notesContaining("kept"))
			} else {
				assert.Empty(t, f.notesContaining("kept"))
			}
			if tt.wantNote {
				assert.Equal(t, []string{"checkpoint snapshots were deleted with their nodes; use --cleanup none to keep them for --resume"},
					f.notesContaining("checkpoint snapshots"))
			} else {
				assert.Empty(t, f.notesContaining("checkpoint snapshots"))
			}
		})
	}
}

// A run without a checkpoint step gets no note about snapshots.
func TestControllerNoCheckpointNoNote(t *testing.T) {
	f := newResumeFixture()
	f.setup = []*config.StepConfig{execStepConfig("only", "true", "vm")}
	require.NoError(t, f.controller(false, CleanupCreated, nil).Run())
	assert.Empty(t, f.notesContaining("checkpoint snapshots"))
}

// The cleanup after an error follows the cleanup mode too.
func TestControllerErrorCleanupFollowsMode(t *testing.T) {
	tests := []struct {
		name          string
		resume        bool
		mode          CleanupMode
		wantTeardowns []string
		wantRemoveAll []bool
		wantKept      string
	}{
		{"fresh, created", false, CleanupCreated,
			[]string{"teardown:vm", "teardown:ct", "teardown:plain"}, []bool{false}, ""},
		{"fresh, none", false, CleanupNone, nil, nil,
			"kept (--cleanup none): node vm, node ct, node plain, lxd network extra, lxd project proj"},
		{"resumed, created", true, CleanupCreated,
			// plain's first teardown is the one before it is recreated
			[]string{"teardown:plain", "teardown:plain"}, []bool{false},
			"kept (--cleanup created): node vm, node ct, lxd project proj"},
		{"resumed, all", true, CleanupAll,
			[]string{"teardown:plain", "teardown:vm", "teardown:ct", "teardown:plain"}, []bool{true}, ""},
		{"resumed, none", true, CleanupNone, []string{"teardown:plain"}, nil,
			"kept (--cleanup none): node vm, node ct, node plain, lxd network extra, lxd project proj"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newResumeFixture()
			// A setup step after the checkpoint fails, so the run aborts
			f.setup = append(f.setup, execStepConfig("breaks", "false", "vm"))
			tc := f.controller(tt.resume, tt.mode, nil)
			require.Error(t, tc.Run())

			assert.Contains(t, f.formatter.headers, "cleaning up after error")
			assert.Equal(t, tt.wantTeardowns, f.eventsWithPrefix("teardown:"))
			assert.Equal(t, tt.wantRemoveAll, f.platform.teardownRemovedAdopted)
			if tt.wantKept != "" {
				assert.Equal(t, []string{tt.wantKept}, f.notesContaining("kept"))
			} else {
				assert.Empty(t, f.notesContaining("kept"))
			}
		})
	}
}

func TestControllerResumeFailureIsASetupError(t *testing.T) {
	f := newResumeFixture()
	// The check passed, but the instance went away before the resume
	f.nodes["ct"].(*resumableNode).resumeErr = errors.New(`instance "ct" not found in project "p"`)
	err := f.controller(true, CleanupCreated, nil).Run()
	require.Error(t, err)
	assert.Contains(t, err.Error(), `resuming node ct from checkpoint installed: instance "ct" not found`)
	// vm resumed before the failure and is kept, as resumed nodes are;
	// ct is neither removed nor listed as kept, since it may not exist
	assert.Empty(t, f.eventsWithPrefix("teardown:vm"))
	assert.Empty(t, f.eventsWithPrefix("teardown:ct"))
	assert.Equal(t, []string{"kept (--cleanup created): node vm, lxd project proj"}, f.notesContaining("kept"))
}

// Resume is all or nothing: every checkpoint node is checked first, and a
// failed check changes no node at all.
func TestControllerResumeCheckedBeforeAnyChange(t *testing.T) {
	tests := []struct {
		name     string
		vmErr    error
		ctErr    error
		wantErrs []string
	}{
		{"second node fails", nil, errors.New(`snapshot "two" is newer and not a later checkpoint`),
			[]string{`node ct cannot resume from checkpoint installed: snapshot "two" is newer`}},
		{"both fail: both reported", errors.New(`instance "vm" not found`), errors.New("no snapshot installed"),
			[]string{`node vm cannot resume from checkpoint installed: instance "vm" not found`,
				"node ct cannot resume from checkpoint installed: no snapshot installed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newResumeFixture()
			f.nodes["vm"].(*resumableNode).checkErr = tt.vmErr
			f.nodes["ct"].(*resumableNode).checkErr = tt.ctErr
			err := f.controller(true, CleanupCreated, nil).Run()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "cannot resume from checkpoint installed; nothing was changed")
			for _, want := range tt.wantErrs {
				assert.Contains(t, err.Error(), want)
			}

			// Only the checks ran: no resume, no recreate, no node teardown
			assert.Equal(t, []string{"check:vm:installed", "check:ct:installed"}, f.events)
			for _, want := range tt.wantErrs {
				found := false
				for _, printed := range f.formatter.errors {
					found = found || strings.Contains(printed, want)
				}
				assert.True(t, found, "every failed check is printed: %s", want)
			}
			// The platform was set up; the error cleanup removes only what
			// this run created
			assert.Equal(t, 1, f.platform.setups)
			assert.Equal(t, []bool{false}, f.platform.teardownRemovedAdopted)
			assert.Empty(t, f.notesContaining("kept (--cleanup created): node"), "no node is listed as kept")
		})
	}
}

// A resumed run with --until on a skipped step stops there.
func TestControllerResumeUntilSkippedStep(t *testing.T) {
	f := newResumeFixture()
	tc := f.controller(true, CleanupCreated, nil)
	tc.until = "checkpoint"
	tc.untilBehavior = "exit"
	require.NoError(t, tc.Run())
	assert.NotContains(t, f.formatter.tasks, "after@vm")
}

// A platform that cannot list its resources is reported as a whole.
func TestControllerKeptPlainPlatform(t *testing.T) {
	f := newFixture("n1")
	docker := &fakePlatform{name: "docker", configured: true}
	tc := NewTestController("suite", []ifaces.PlatformManager{docker}, f.nodes, f.configs,
		nil, nil, []*config.TestConfig{execTest("t", "n1", "echo ok", nil)},
		false, false, false, false, false, false, "", "", f.formatter)
	tc.SetCleanup(CleanupNone)
	require.NoError(t, tc.Run())
	assert.Equal(t, 0, docker.teardowns)
	assert.Equal(t, []string{"kept (--cleanup none): node n1, docker environment"}, f.formatter.notes)
	assert.NotContains(t, f.events, "teardown:n1")
}
