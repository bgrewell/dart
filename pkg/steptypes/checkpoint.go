package steptypes

import (
	"fmt"
	"slices"
	"strings"

	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/formatters"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
)

// TypeCheckpoint is the checkpoint step's type name.
const TypeCheckpoint = config.StepTypeCheckpoint

var _ ifaces.Step = &CheckpointStep{}

// CheckpointStep snapshots its node under a name that a later run can
// resume from with --resume, skipping every setup step up to and including
// the checkpoint. A snapshot left by an earlier run under the same name is
// replaced, so the checkpoint always reflects this run's setup.
// Checkpoints are setup steps; the configuration loader rejects them
// anywhere else.
type CheckpointStep struct {
	BaseStep
	target   ifaces.Node
	name     string
	stateful bool
}

// newCheckpointStep parses name (required) and stateful (default false).
// The configuration loader has already checked the name's form and its
// uniqueness; this checks the node can take a snapshot.
func newCheckpointStep(c *config.StepConfig, node ifaces.Node) (ifaces.Step, error) {
	name, err := requiredString(c, "name", "checkpoint name is required")
	if err != nil {
		return nil, err
	}
	stateful, err := optBool(c, "stateful")
	if err != nil {
		return nil, err
	}
	if _, ok := node.(ifaces.Snapshotter); !ok {
		return nil, optionError(c, "node %q does not support snapshots, which checkpoints need (supported: %s) in step %q",
			c.Node[0], nodetypes.SupportingTypes(nodetypes.CapabilitySnapshot), c.Name)
	}
	return &CheckpointStep{
		BaseStep: baseFor(c),
		target:   node,
		name:     name,
		stateful: stateful,
	}, nil
}

// CheckpointName returns the name the step snapshots under.
func (s *CheckpointStep) CheckpointName() string {
	return s.name
}

// syncCommand flushes the guest's page cache to disk.
const syncCommand = "sync"

// Run snapshots the node, replacing a snapshot of the same name.
//
// Unless the checkpoint is stateful, the guest's filesystems are flushed
// first: a disk-only snapshot of a running VM captures the disk without the
// guest's page cache, so files written just before the checkpoint would be
// missing when it is resumed. A stateful snapshot captures the memory, page
// cache included. The flush is harmless for containers, which share the
// host's page cache.
func (s *CheckpointStep) Run(updater formatters.TaskCompleter) error {
	if err := TakeCheckpoint(s.target, s.name, s.stateful, updater.Update); err != nil {
		updater.Error()
		return err
	}
	updater.Complete()
	return nil
}

// TakeCheckpoint snapshots node under name, as a checkpoint step does:
// a snapshot of the same name is replaced, and, unless stateful, the
// guest's filesystems are flushed first. progress, when set, is told of
// each stage. Procedures' checkpoint steps use it too. A node that
// cannot take snapshots is an error.
func TakeCheckpoint(node ifaces.Node, name string, stateful bool, progress func(string)) error {
	if progress == nil {
		progress = func(string) {}
	}
	snapshotter, ok := node.(ifaces.Snapshotter)
	if !ok {
		return fmt.Errorf("checkpoint %q: the node does not support snapshots (supported: %s)", name,
			nodetypes.SupportingTypes(nodetypes.CapabilitySnapshot))
	}
	if lister, ok := node.(ifaces.SnapshotLister); ok {
		existing, err := lister.Snapshots()
		if err != nil {
			return fmt.Errorf("checkpoint %q: %w", name, err)
		}
		if slices.Contains(existing, name) {
			progress("replacing")
			if err := snapshotter.DeleteSnapshot(name); err != nil {
				return fmt.Errorf("checkpoint %q: replacing the existing snapshot: %w", name, err)
			}
		}
	}

	if !stateful {
		progress("flushing")
		if err := flush(node); err != nil {
			return fmt.Errorf("checkpoint %q: could not flush guest filesystems before the checkpoint: %w", name, err)
		}
	}

	progress("snapshotting")
	if err := snapshotter.Snapshot(name, stateful); err != nil {
		return fmt.Errorf("checkpoint %q: %w", name, err)
	}
	return nil
}

// flush runs sync in the guest.
func flush(node ifaces.Node) error {
	result, err := node.Execute(syncCommand)
	if err != nil {
		return err
	}
	if result.ExitCode != 0 {
		stderr, _ := result.StderrBytes()
		if msg := strings.TrimSpace(string(stderr)); msg != "" {
			return fmt.Errorf("sync exited %d: %s", result.ExitCode, msg)
		}
		return fmt.Errorf("sync exited %d", result.ExitCode)
	}
	return nil
}
