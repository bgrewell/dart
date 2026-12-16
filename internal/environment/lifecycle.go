// Package environment sets up and removes the platforms and nodes a run
// executes against: platform setup in order, node setup with resume from a
// checkpoint, and cleanup by mode, nodes first, then platforms in reverse.
// Both the legacy controller and the procedure engine use it.
package environment

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/pkg/ifaces"
)

// CleanupMode says which nodes and platform resources a run removes at its
// end.
type CleanupMode string

const (
	// CleanupCreated removes what this run created. Nodes resumed from a
	// checkpoint and platform resources adopted from an earlier run are
	// kept. On a fresh run that is everything. The default.
	CleanupCreated CleanupMode = "created"
	// CleanupNone removes nothing, so a later run can --resume from the
	// nodes' checkpoints.
	CleanupNone CleanupMode = "none"
	// CleanupAll removes resumed nodes and adopted resources too.
	CleanupAll CleanupMode = "all"
)

// Task messages for node lifecycle steps.
const (
	NodeSetupMsg    = "running setup"
	NodeResumeMsg   = "resuming checkpoint"
	NodeTeardownMsg = "running teardown"
)

// Task is one lifecycle task as it is shown: it ends complete or in error.
type Task interface {
	Complete()
	Error()
}

// Reporter shows the lifecycle's progress.
type Reporter interface {
	// StartTask starts a task, against node when it has one.
	StartTask(task, node, status string) Task
	PrintError(err error)
	PrintNote(message string)
	PrintHeader(header string)
}

// SetupErrorHandler decides what happens after a setup stage fails: retry
// it, continue without it, or (both false) stop.
type SetupErrorHandler func(stage string, err error) (retry, cont bool)

// origin is where a run's node came from.
type origin int

const (
	originCreated origin = iota
	// originResumed is a node whose Resume succeeded.
	originResumed
	// originResumeFailed is a checkpoint node whose Resume failed. Like a
	// resumed node it is the earlier run's, so --cleanup created keeps it,
	// but whether its instance is still usable is unknown, so it is not
	// listed as kept.
	originResumeFailed
)

// Lifecycle sets up and removes one run's platforms and nodes. It is used
// for one run: what it set up is what it cleans up.
type Lifecycle struct {
	nodes        map[string]ifaces.Node
	order        []string
	platforms    []ifaces.PlatformManager
	resume       *config.ResumePoint
	cleanup      CleanupMode
	report       Reporter
	onSetupError SetupErrorHandler
	ctx          context.Context

	origin map[string]origin
	// attempted are the nodes whose setup was attempted, in order. A node
	// whose Setup failed part-way may still have created its instance,
	// such as an LXD instance that was created but failed to start, so it
	// is cleaned up too; node Teardown treats an instance that was never
	// created as already removed.
	attempted []string
	// setUp are the platforms set up, in order.
	setUp []ifaces.PlatformManager
	// checkpointTaken is set once a checkpoint step has run.
	checkpointTaken bool
	// kept is what the last cleanup left in place.
	kept []string
}

// Option configures a Lifecycle.
type Option func(*Lifecycle)

// WithResume makes the lifecycle resume from a checkpoint: the
// checkpoint's nodes are resumed instead of set up, and platform resources
// an earlier run left are adopted. Nil runs fresh.
func WithResume(point *config.ResumePoint) Option {
	return func(l *Lifecycle) { l.resume = point }
}

// WithCleanup sets the cleanup mode; empty means CleanupCreated.
func WithCleanup(mode CleanupMode) Option {
	return func(l *Lifecycle) { l.cleanup = mode }
}

// WithReporter sets where progress is shown. Without one nothing is.
func WithReporter(r Reporter) Option {
	return func(l *Lifecycle) { l.report = r }
}

// WithSetupErrorHandler sets what happens after a setup stage fails.
// Without one, setup stops at the first failure.
func WithSetupErrorHandler(h SetupErrorHandler) Option {
	return func(l *Lifecycle) { l.onSetupError = h }
}

// WithContext stops setup between platforms and nodes once ctx is done;
// the platform or node being set up finishes first. Without it, setup
// runs to the end.
func WithContext(ctx context.Context) Option {
	return func(l *Lifecycle) { l.ctx = ctx }
}

// New returns the lifecycle of nodes, set up in order, and platforms.
func New(nodes map[string]ifaces.Node, order []string, platforms []ifaces.PlatformManager, opts ...Option) *Lifecycle {
	l := &Lifecycle{
		nodes:     nodes,
		order:     order,
		platforms: platforms,
		report:    quiet{},
		ctx:       context.Background(),
		origin:    make(map[string]origin, len(nodes)),
	}
	for _, opt := range opts {
		opt(l)
	}
	if l.onSetupError == nil {
		l.onSetupError = func(string, error) (bool, bool) { return false, false }
	}
	return l
}

// OrderedNodeNames returns node names in config-file order, so setup and
// teardown are deterministic; nodes without a config entry (not expected)
// are appended in sorted order.
func OrderedNodeNames(nodes map[string]ifaces.Node, configs []*config.NodeConfig) []string {
	names := make([]string, 0, len(nodes))
	seen := make(map[string]bool, len(nodes))
	for _, cfg := range configs {
		if _, ok := nodes[cfg.Name]; ok && !seen[cfg.Name] {
			names = append(names, cfg.Name)
			seen[cfg.Name] = true
		}
	}
	var rest []string
	for name := range nodes {
		if !seen[name] {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	return append(names, rest...)
}

// Mode is the effective cleanup mode.
func (l *Lifecycle) Mode() CleanupMode {
	if l.cleanup == "" {
		return CleanupCreated
	}
	return l.cleanup
}

// Order is the nodes' setup order.
func (l *Lifecycle) Order() []string { return l.order }

// Attempted are the nodes whose setup was attempted, in order.
func (l *Lifecycle) Attempted() []string { return l.attempted }

// SetUp are the platforms set up so far, in order.
func (l *Lifecycle) SetUp() []ifaces.PlatformManager { return l.setUp }

// Configured are the platforms that have something to set up, in order.
func (l *Lifecycle) Configured() []ifaces.PlatformManager {
	var configured []ifaces.PlatformManager
	for _, platform := range l.platforms {
		if platform.Configured() {
			configured = append(configured, platform)
		}
	}
	return configured
}

// CheckpointTaken records that a checkpoint step ran, so cleanup can say
// its snapshots went with the nodes.
func (l *Lifecycle) CheckpointTaken() { l.checkpointTaken = true }

// Resumes reports whether node is one the run resumes.
func (l *Lifecycle) Resumes(node string) bool {
	return l.resume != nil && slices.Contains(l.resume.Nodes, node)
}

// resumeOptions are the options every resumed node gets; Note reports
// against node.
func (l *Lifecycle) resumeOptions(node string) ifaces.ResumeOptions {
	return ifaces.ResumeOptions{
		Snapshot:         l.resume.Name,
		Stateful:         l.resume.Stateful,
		LaterCheckpoints: l.resume.LaterCheckpoints,
		Owner:            l.resume.Owner,
		Note: func(message string) {
			l.report.PrintNote(fmt.Sprintf("%s: %s", node, message))
		},
	}
}

// SetupPlatforms sets up every configured platform in order. A resumed run
// adopts what the run it resumes from left behind. A failure goes to the
// setup error handler; the error is returned when it says stop.
func (l *Lifecycle) SetupPlatforms() error {
	for _, platform := range l.platforms {
		if owner, ok := platform.(ifaces.ResourceOwner); ok {
			owner.SetReuseExisting(l.resume != nil)
		}
	}
	for _, platform := range l.platforms {
		if !platform.Configured() {
			continue
		}
		if err := l.ctx.Err(); err != nil {
			return err
		}
		stage := fmt.Sprintf("setting up %s environment", platform.Name())
		for {
			t := l.report.StartTask(stage, "", "running")
			err := platform.Setup()
			if err == nil {
				l.setUp = append(l.setUp, platform)
				t.Complete()
				break
			}
			t.Error()
			l.report.PrintError(err)
			retry, cont := l.onSetupError(stage, err)
			if retry {
				continue
			}
			if cont {
				break
			}
			return err
		}
	}
	return nil
}

// CheckResume runs ResumeCheck on every node the run resumes, before any
// node is changed, so a problem with one node never leaves another rolled
// back or a kept node recreated. Every failure is printed and the errors
// are returned joined.
func (l *Lifecycle) CheckResume() error {
	if l.resume == nil {
		return nil
	}
	var errs []error
	for _, name := range l.order {
		if !l.Resumes(name) {
			continue
		}
		resumer, ok := l.nodes[name].(ifaces.Resumer)
		if !ok {
			errs = append(errs, fmt.Errorf("node %s cannot resume from a checkpoint", name))
			continue
		}
		if err := resumer.ResumeCheck(l.resumeOptions(name)); err != nil {
			errs = append(errs, fmt.Errorf("node %s cannot resume from checkpoint %s: %w", name, l.resume.Name, err))
		}
	}
	for _, err := range errs {
		l.report.PrintError(err)
	}
	if len(errs) > 0 {
		return fmt.Errorf("cannot resume from checkpoint %s; nothing was changed: %w", l.resume.Name, errors.Join(errs...))
	}
	return nil
}

// SetupNodes sets up, or resumes, every node in order. A failure goes to
// the setup error handler; the error is returned when it says stop.
func (l *Lifecycle) SetupNodes() error {
	for _, name := range l.order {
		if err := l.ctx.Err(); err != nil {
			return err
		}
		if err := l.SetupNode(name); err != nil {
			return err
		}
	}
	return nil
}

// SetupNode sets up, or resumes, one node, as SetupNodes does.
func (l *Lifecycle) SetupNode(name string) error {
	l.attempted = append(l.attempted, name)
	for {
		msg := NodeSetupMsg
		if l.Resumes(name) {
			msg = NodeResumeMsg
		}
		c := l.report.StartTask(msg, name, "running")
		err := l.setupNode(name)
		if err == nil {
			c.Complete()
			return nil
		}
		c.Error()
		l.report.PrintError(err)
		retry, cont := l.onSetupError(fmt.Sprintf("node '%s' setup", name), err)
		if retry {
			continue
		}
		if cont {
			return nil
		}
		return err
	}
}

// setupNode brings one node up: resumed from the checkpoint when it is one
// of the checkpoint's nodes, otherwise set up. On a resumed run a node that
// is not part of the checkpoint is torn down first, so one an earlier run
// kept is recreated rather than failing on the existing instance.
func (l *Lifecycle) setupNode(name string) error {
	node := l.nodes[name]
	if l.Resumes(name) {
		resumer, ok := node.(ifaces.Resumer)
		if !ok {
			return fmt.Errorf("node %s cannot resume from a checkpoint", name)
		}
		// Recorded first: a resume that fails part-way still leaves the
		// earlier run's instance, which --cleanup created keeps
		l.origin[name] = originResumeFailed
		if err := resumer.Resume(l.resumeOptions(name)); err != nil {
			return fmt.Errorf("resuming node %s from checkpoint %s: %w", name, l.resume.Name, err)
		}
		l.origin[name] = originResumed
		return nil
	}
	// Recorded first: a Setup that fails part-way may have created the
	// instance, which is this run's to remove
	l.origin[name] = originCreated
	if l.resume != nil {
		l.report.PrintNote(fmt.Sprintf("recreating %s (not part of checkpoint %s)", name, l.resume.Name))
		if err := node.Teardown(); err != nil {
			return fmt.Errorf("removing node %s before recreating it: %w", name, err)
		}
	}
	return node.Setup()
}

// CleanupAfterError removes what the run set up so far, as the cleanup
// mode says. Every removal is attempted, and failures are printed.
func (l *Lifecycle) CleanupAfterError() {
	// Best effort: the error is printed, and every removal the cleanup
	// mode allows is attempted
	_ = l.Cleanup(l.attempted, l.setUp, false)
}

// Cleanup removes the run's nodes and platform resources as the cleanup
// mode says, nodes first, then platforms in reverse order. With
// stopOnError the first failure is returned at once, as normal teardown
// does; otherwise every removal is attempted, as the cleanup after an
// error does, and failures are printed.
func (l *Lifecycle) Cleanup(nodes []string, platforms []ifaces.PlatformManager, stopOnError bool) error {
	mode := l.Mode()
	if mode == CleanupNone {
		l.reportKept(nodes, platforms, mode)
		return nil
	}

	var keptNodes []string
	for _, name := range nodes {
		if mode == CleanupCreated {
			switch l.origin[name] {
			case originResumed:
				keptNodes = append(keptNodes, name)
				continue
			case originResumeFailed:
				continue
			}
		}
		c := l.report.StartTask(NodeTeardownMsg, name, "running")
		if err := l.nodes[name].Teardown(); err != nil {
			c.Error()
			if stopOnError {
				return err
			}
			l.report.PrintError(fmt.Errorf("cleaning up node %s: %w", name, err))
			continue
		}
		c.Complete()
	}

	for i := len(platforms) - 1; i >= 0; i-- {
		platform := platforms[i]
		if owner, ok := platform.(ifaces.ResourceOwner); ok {
			owner.SetRemoveAdopted(mode == CleanupAll)
		}
		t := l.report.StartTask(fmt.Sprintf("tearing down %s environment", platform.Name()), "", "running")
		if err := platform.Teardown(); err != nil {
			t.Error()
			l.report.PrintError(fmt.Errorf("cleaning up %s environment: %w", platform.Name(), err))
			if stopOnError {
				return err
			}
			continue
		}
		t.Complete()
	}

	l.reportKept(keptNodes, platforms, mode)
	if l.checkpointTaken && l.resume == nil {
		l.report.PrintNote("checkpoint snapshots were deleted with their nodes; use --cleanup none to keep them for --resume")
	}
	return nil
}

// reportKept says which nodes and platform resources the run left in
// place: everything under --cleanup none, the resumed nodes and adopted
// resources under --cleanup created.
func (l *Lifecycle) reportKept(nodes []string, platforms []ifaces.PlatformManager, mode CleanupMode) {
	kept := l.Kept(nodes, platforms, mode)
	l.kept = kept
	if len(kept) == 0 {
		return
	}
	l.report.PrintNote(fmt.Sprintf("kept (--cleanup %s): %s", mode, strings.Join(kept, ", ")))
}

// Kept lists what cleanup in mode leaves of nodes and platforms, such as
// "node web" or "lxd network br0".
func (l *Lifecycle) Kept(nodes []string, platforms []ifaces.PlatformManager, mode CleanupMode) []string {
	var kept []string
	for _, name := range nodes {
		// A node whose resume failed may have no instance at all
		if l.origin[name] == originResumeFailed {
			continue
		}
		kept = append(kept, "node "+name)
	}
	for _, platform := range platforms {
		if mode == CleanupAll {
			// Everything the platform set up or adopted was removed
			break
		}
		owner, ok := platform.(ifaces.ResourceOwner)
		if !ok {
			if mode == CleanupNone {
				kept = append(kept, platform.Name()+" environment")
			}
			continue
		}
		created, adopted := owner.Resources()
		if mode == CleanupNone {
			adopted = append(created, adopted...)
		}
		for _, r := range adopted {
			kept = append(kept, platform.Name()+" "+r)
		}
	}
	return kept
}

// LastKept is what the last Cleanup left in place, as Kept lists it.
func (l *Lifecycle) LastKept() []string { return l.kept }

// TeardownNodes tears every node down in order, whatever the cleanup mode,
// as --teardown-only does. Each failure goes to fail and the rest still
// run.
func (l *Lifecycle) TeardownNodes(fail func(error)) {
	for _, name := range l.order {
		c := l.report.StartTask(NodeTeardownMsg, name, "running")
		if err := l.nodes[name].Teardown(); err != nil {
			c.Error()
			fail(fmt.Errorf("cleaning up node %s: %w", name, err))
			continue
		}
		c.Complete()
	}
}

// TeardownPlatforms tears every configured platform down in reverse order,
// as --teardown-only does. Each failure goes to fail and the rest still
// run.
func (l *Lifecycle) TeardownPlatforms(fail func(error)) {
	for i := len(l.platforms) - 1; i >= 0; i-- {
		platform := l.platforms[i]
		if !platform.Configured() {
			continue
		}
		t := l.report.StartTask(fmt.Sprintf("tearing down %s environment", platform.Name()), "", "running")
		if err := platform.Teardown(); err != nil {
			t.Error()
			fail(fmt.Errorf("cleaning up %s environment: %w", platform.Name(), err))
			continue
		}
		t.Complete()
	}
}

// quiet is the Reporter that shows nothing.
type quiet struct{}

func (quiet) StartTask(string, string, string) Task { return quietTask{} }
func (quiet) PrintError(error)                      {}
func (quiet) PrintNote(string)                      {}
func (quiet) PrintHeader(string)                    {}

type quietTask struct{}

func (quietTask) Complete() {}
func (quietTask) Error()    {}
