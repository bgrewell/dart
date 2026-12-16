package steptypes

import (
	"testing"

	"github.com/bgrewell/dart/pkg/nodetypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTakeCheckpoint(t *testing.T) {
	err := TakeCheckpoint(nodetypes.NewLocalNode("here", nil, "."), "base", false, nil)
	require.Error(t, err)
	assert.Equal(t, `checkpoint "base": the node does not support snapshots (supported: lxd, lxd-vm)`, err.Error())

	for _, tc := range []struct {
		name     string
		existing []string
		stateful bool
		stages   []string
		calls    []string
	}{
		{name: "a new disk-only snapshot", stages: []string{"flushing", "snapshotting"}, calls: []string{"exec sync", "create base"}},
		{name: "replacing a stateful one", existing: []string{"base"}, stateful: true, stages: []string{"replacing", "snapshotting"}, calls: []string{"delete base", "create base"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := nodetypes.NewMockNode()
			mock.SetResponse("sync", 0, "", "")
			m := &listingSnapshotMock{snapshotMock: snapshotMock{MockNode: mock}, existing: tc.existing}
			var stages []string
			require.NoError(t, TakeCheckpoint(m, "base", tc.stateful, func(s string) { stages = append(stages, s) }))
			assert.Equal(t, tc.stages, stages)
			assert.Equal(t, tc.calls, m.calls)
		})
	}
	// No progress function is needed
	require.NoError(t, TakeCheckpoint(&listingSnapshotMock{snapshotMock: snapshotMock{MockNode: nodetypes.NewMockNode()}}, "base", true, nil))
}
