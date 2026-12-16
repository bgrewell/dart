package ifaces

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/bgrewell/dart/internal/execution"
)

// NodeOptions represents configuration options for a node
type NodeOptions *map[string]interface{}

// Node is an interface representing a computing entity (e.g., a server, VM, or container)
// that can be used as a target for test operations, such as executing commands or participating
// in distributed systems for testing purposes.
type Node interface {
	Setup() error
	Teardown() error
	Execute(command string, options ...execution.ExecutionOption) (result *execution.ExecutionResult, err error)
	Close() error
}

// ErrCommandTimeout marks a bounded execution that exceeded its wait; test
// flows convert it into a failing check rather than an infrastructure
// error, so timeouts respect stop-on-error and never skip teardown.
var ErrCommandTimeout = errors.New("command timed out")

type executeOutcome struct {
	result *execution.ExecutionResult
	err    error
}

// ExecuteWithTimeout runs a command on a node, bounding the wait. A zero or
// negative timeout runs unbounded. On timeout the suite-side wait ends with
// an error; the remote command itself may keep running (killing it requires
// per-node-type cancellation, which the clients do not all support), but a
// hung command no longer hangs the whole run. For repeated bounded
// executions of the same command use BoundedCommand, which never overlaps
// invocations.
func ExecuteWithTimeout(node Node, command string, timeout time.Duration) (*execution.ExecutionResult, error) {
	return BoundedCommand(node, command, timeout)()
}

// BoundedCommand returns a producer that executes command with a per-call
// wait bound. A call that times out leaves the command running and returns
// ErrCommandTimeout — but the next call waits on that same in-flight
// invocation instead of launching another, so retry loops never stack
// overlapping executions (or their side effects) against the node, and at
// most one goroutine is ever outstanding per command.
func BoundedCommand(node Node, command string, timeout time.Duration) func() (*execution.ExecutionResult, error) {
	var pending chan executeOutcome
	return func() (*execution.ExecutionResult, error) {
		if timeout <= 0 && pending == nil {
			return node.Execute(command)
		}
		if pending == nil {
			pending = make(chan executeOutcome, 1)
			done := pending
			go func() {
				result, err := node.Execute(command)
				done <- executeOutcome{result, err}
			}()
		}
		select {
		case out := <-pending:
			pending = nil
			return out.result, out.err
		case <-time.After(timeout):
			return nil, fmt.Errorf("%w after %s: %s", ErrCommandTimeout, timeout, command)
		}
	}
}

// NetworkInspector is implemented by node types that can report their own
// addresses without running a command, so suites can reference a node's IP
// ({{ fact "web" "ipv4" }}) without hand-rolling `hostname -I` facts.
type NetworkInspector interface {
	// NetworkFacts returns address facts such as "ipv4", "ipv6", and
	// per-interface entries ("ipv4.eth0").
	NetworkFacts() (map[string]string, error)
}

// Snapshotter is implemented by node types whose targets can be
// snapshotted and rolled back, giving destructive tests cheap isolation:
// snapshot in setup, break things, restore in teardown.
type Snapshotter interface {
	Snapshot(name string, stateful bool) error
	// RestoreSnapshot rolls back to a snapshot and blocks until the target
	// accepts commands again. With stateful set the snapshot's saved
	// memory is restored too; the snapshot must have been taken stateful.
	RestoreSnapshot(name string, stateful bool) error
	DeleteSnapshot(name string) error
}

// SnapshotLister is implemented by node types that can list their target's
// snapshots, so a caller can tell whether a name is already taken.
type SnapshotLister interface {
	// Snapshots returns the names of the target's snapshots.
	Snapshots() ([]string, error)
}

// ResumeOptions says what Resumer.Resume restores.
type ResumeOptions struct {
	// Snapshot is the checkpoint's snapshot name.
	Snapshot string
	// Stateful restores the snapshot's saved memory too.
	Stateful bool
	// LaterCheckpoints are the names of the suite's checkpoints after this
	// one in setup order. Snapshots with these names that are newer than
	// Snapshot describe a run being discarded, and may be deleted so the
	// restore can proceed; no other snapshot is ever deleted.
	LaterCheckpoints []string
	// Owner is what the checkpoints belong to, for messages: "procedure"
	// for a procedure's; empty means a suite's.
	Owner string
	// Note reports what Resume does beyond the restore, such as deleting
	// a later checkpoint. Nil discards the messages.
	Note func(message string)
}

// Resumer is implemented by node types that can take over a target left by
// an earlier run instead of creating one, rolling it back to a snapshot.
// It is what --resume calls in place of Setup.
type Resumer interface {
	// ResumeCheck makes every check Resume would make, changing nothing:
	// the target exists, the snapshot exists, nothing stands in the way of
	// restoring it, and the host can serve the node. A run checks every
	// node this way before resuming any, so a failure on one node never
	// leaves another rolled back.
	ResumeCheck(opts ResumeOptions) error
	// Resume finds the existing target, restores the snapshot, starts the
	// target if it is stopped and blocks until it accepts commands. It
	// never creates a target.
	Resume(opts ResumeOptions) error
}

// Rebooter is implemented by node types that can restart their target and
// block until it accepts commands again. With force set the restart models
// a power cut (no clean shutdown). readyCommand overrides the node's
// default readiness check; a zero timeout uses the node's default.
type Rebooter interface {
	Reboot(force bool, readyCommand string, timeout time.Duration) error
}

// FileReader is implemented by nodes that can stream a file's contents to
// the host directly, rather than through a command's output. Artifact
// collection prefers it, since files such as videos and traces can be large.
type FileReader interface {
	// ReadFile opens the regular file at path on the node. The caller
	// closes the reader.
	ReadFile(path string) (io.ReadCloser, error)
}

// FileWriter is implemented by nodes that can write a file from the host
// directly, rather than through commands. Script steps prefer it to push
// their script and input.
type FileWriter interface {
	// WriteFile writes data to the file at path on the node, created or
	// truncated, with mode as its permissions. The file's directory
	// exists.
	WriteFile(path string, data []byte, mode uint32) error
}
