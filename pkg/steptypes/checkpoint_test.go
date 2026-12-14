package steptypes

import (
	"errors"
	"testing"

	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/pkg/nodetypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// listingSnapshotMock is a snapshotMock that can also list its snapshots,
// as an lxd node can.
type listingSnapshotMock struct {
	snapshotMock
	existing []string
	listErr  error
	// calls records snapshot operations in order
	calls []string
}

func (m *listingSnapshotMock) Snapshots() ([]string, error) { return m.existing, m.listErr }

func (m *listingSnapshotMock) Execute(command string, options ...execution.ExecutionOption) (*execution.ExecutionResult, error) {
	m.calls = append(m.calls, "exec "+command)
	return m.snapshotMock.Execute(command, options...)
}

func (m *listingSnapshotMock) Snapshot(name string, stateful bool) error {
	m.calls = append(m.calls, "create "+name)
	return m.snapshotMock.Snapshot(name, stateful)
}

func (m *listingSnapshotMock) DeleteSnapshot(name string) error {
	m.calls = append(m.calls, "delete "+name)
	return m.snapshotMock.DeleteSnapshot(name)
}

// statusRecorder keeps every status a step reports.
type statusRecorder struct {
	statuses []string
	done     string
}

func (r *statusRecorder) Update(status string) { r.statuses = append(r.statuses, status) }
func (r *statusRecorder) Complete()            { r.done = "complete" }
func (r *statusRecorder) Fail()                { r.done = "fail" }
func (r *statusRecorder) Error()               { r.done = "error" }

func TestCheckpointRun(t *testing.T) {
	tests := []struct {
		name         string
		existing     []string
		listErr      error
		failWith     error
		stateful     bool
		syncExit     int
		syncStderr   string
		syncErr      error
		wantCalls    []string
		wantStatuses []string
		wantErr      string
	}{
		{
			name:         "new checkpoint: guest flushed, then snapshot",
			existing:     []string{"other"},
			wantCalls:    []string{"exec sync", "create post-install"},
			wantStatuses: []string{"flushing", "snapshotting"},
		},
		{
			name:         "existing checkpoint is replaced",
			existing:     []string{"post-install"},
			wantCalls:    []string{"delete post-install", "exec sync", "create post-install"},
			wantStatuses: []string{"replacing", "flushing", "snapshotting"},
		},
		{
			name:         "stateful: memory is captured, no flush",
			stateful:     true,
			wantCalls:    []string{"create post-install"},
			wantStatuses: []string{"snapshotting"},
		},
		{
			name:       "sync exits non-zero: no snapshot",
			syncExit:   1,
			syncStderr: "sync: error syncing\n",
			wantCalls:  []string{"exec sync"},
			wantErr:    `checkpoint "post-install": could not flush guest filesystems before the checkpoint: sync exited 1: sync: error syncing`,
		},
		{
			name:      "agent unavailable: no snapshot",
			syncErr:   errors.New("guest agent not running"),
			wantCalls: []string{"exec sync"},
			wantErr:   `checkpoint "post-install": could not flush guest filesystems before the checkpoint: guest agent not running`,
		},
		{
			name:    "listing fails",
			listErr: errors.New("connection refused"),
			wantErr: `checkpoint "post-install": connection refused`,
		},
		{
			name:      "replacing fails",
			existing:  []string{"post-install"},
			failWith:  errors.New("busy"),
			wantCalls: []string{"delete post-install"},
			wantErr:   `checkpoint "post-install": replacing the existing snapshot: busy`,
		},
		{
			name:      "snapshot fails",
			failWith:  errors.New("no space left"),
			wantCalls: []string{"exec sync", "create post-install"},
			wantErr:   `checkpoint "post-install": no space left`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := nodetypes.NewMockNode()
			if tt.syncErr != nil {
				mock.SetError("sync", tt.syncErr)
			} else {
				mock.SetResponse("sync", tt.syncExit, "", tt.syncStderr)
			}
			node := &listingSnapshotMock{
				snapshotMock: snapshotMock{MockNode: mock, failWith: tt.failWith},
				existing:     tt.existing,
				listErr:      tt.listErr,
			}
			step, err := makeStepOn(t, node, TypeCheckpoint, map[string]interface{}{
				"name": "post-install", "stateful": tt.stateful})
			require.NoError(t, err)

			rec := &statusRecorder{}
			err = step.Run(rec)
			assert.Equal(t, tt.wantCalls, node.calls)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				assert.Equal(t, "error", rec.done)
				if tt.syncExit != 0 || tt.syncErr != nil {
					assert.Empty(t, node.created, "no snapshot after a failed flush")
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "complete", rec.done)
			assert.Equal(t, tt.wantStatuses, rec.statuses)
			assert.Equal(t, tt.stateful, node.stateful)
		})
	}
}

// A node that snapshots but cannot list its snapshots still checkpoints.
func TestCheckpointWithoutLister(t *testing.T) {
	mock := nodetypes.NewMockNode()
	mock.SetResponse("sync", 0, "", "")
	node := &snapshotMock{MockNode: mock}
	step, err := makeStepOn(t, node, TypeCheckpoint, map[string]interface{}{"name": "cp"})
	require.NoError(t, err)
	require.NoError(t, step.Run(&statusRecorder{}))
	assert.Equal(t, []string{"cp"}, node.created)
	assert.Empty(t, node.deleted)
}

func TestCheckpointConstruction(t *testing.T) {
	snap := &snapshotMock{MockNode: nodetypes.NewMockNode()}
	tests := []struct {
		name    string
		node    interface{}
		options map[string]interface{}
		wantErr string
	}{
		{"valid", snap, map[string]interface{}{"name": "cp"}, ""},
		{"name required", snap, map[string]interface{}{}, "checkpoint name is required"},
		{"stateful must be a bool", snap, map[string]interface{}{"name": "cp", "stateful": "yes"}, "stateful"},
		{"node without snapshots", nodetypes.NewMockNode(), map[string]interface{}{"name": "cp"},
			`node "test-node" does not support snapshots, which checkpoints need (supported: lxd, lxd-vm)`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			switch n := tt.node.(type) {
			case *snapshotMock:
				_, err = makeStepOn(t, n, TypeCheckpoint, tt.options)
			case *nodetypes.MockNode:
				_, err = makeStepOn(t, n, TypeCheckpoint, tt.options)
			}
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestCheckpointName(t *testing.T) {
	node := &snapshotMock{MockNode: nodetypes.NewMockNode()}
	step, err := makeStepOn(t, node, TypeCheckpoint, map[string]interface{}{"name": "cp"})
	require.NoError(t, err)
	assert.Equal(t, "cp", step.(*CheckpointStep).CheckpointName())
}
