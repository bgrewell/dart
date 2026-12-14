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
	node     ifaces.Snapshotter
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
	snapshotter, ok := node.(ifaces.Snapshotter)
	if !ok {
		return nil, optionError(c, "node %q does not support snapshots, which checkpoints need (supported: %s) in step %q",
			c.Node[0], nodetypes.SupportingTypes(nodetypes.CapabilitySnapshot), c.Name)
	}
	return &CheckpointStep{
		BaseStep: baseFor(c),
		target:   node,
		node:     snapshotter,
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
	if lister, ok := s.node.(ifaces.SnapshotLister); ok {
		existing, err := lister.Snapshots()
		if err != nil {
			updater.Error()
			return fmt.Errorf("checkpoint %q: %w", s.name, err)
		}
		if slices.Contains(existing, s.name) {
			updater.Update("replacing")
			if err := s.node.DeleteSnapshot(s.name); err != nil {
				updater.Error()
				return fmt.Errorf("checkpoint %q: replacing the existing snapshot: %w", s.name, err)
			}
		}
	}

	if !s.stateful {
		updater.Update("flushing")
		if err := s.flush(); err != nil {
			updater.Error()
			return fmt.Errorf("checkpoint %q: could not flush guest filesystems before the checkpoint: %w", s.name, err)
		}
	}

	updater.Update("snapshotting")
	if err := s.node.Snapshot(s.name, s.stateful); err != nil {
		updater.Error()
		return fmt.Errorf("checkpoint %q: %w", s.name, err)
	}
	updater.Complete()
	return nil
}

// flush runs sync in the guest.
func (s *CheckpointStep) flush() error {
	result, err := s.target.Execute(syncCommand)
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
