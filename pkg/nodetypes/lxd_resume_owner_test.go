package nodetypes

import (
	"testing"

	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A newer snapshot that is not a later checkpoint is named against what
// the checkpoints belong to: a suite by default, or a procedure.
func TestLxdNodeResumeCheckNamesTheOwner(t *testing.T) {
	for owner, want := range map[string]string{
		"":          "not later checkpoints of this suite: manual",
		"procedure": "not later checkpoints of this procedure: manual",
	} {
		server := &resumeServer{exists: true, status: "Running", order: []string{"post-install", "manual"},
			snapshots: map[string]map[string]string{"post-install": {}, "manual": {}}}
		node := &LxdNode{name: "vm1", client: server, options: LxdNodeOpts{Project: "p", Image: "ubuntu:24.04"}}
		err := node.ResumeCheck(ifaces.ResumeOptions{Snapshot: "post-install", Owner: owner})
		require.Error(t, err)
		assert.Contains(t, err.Error(), want)
	}
}
