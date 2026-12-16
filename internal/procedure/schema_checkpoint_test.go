package procedure

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The schema knows the checkpoint step, and the checkpoint example.
func TestSchemaCheckpoint(t *testing.T) {
	s := compileSchema(t)
	assert.Empty(t, schemaErrors(t, s, "testdata/schema-checkpoint/ok.yaml"))
	assert.Empty(t, schemaErrors(t, s, "../../examples/procedures/checkpoint-resume.yaml"))
	for _, f := range []string{"bad-name.yaml", "bad-empty-nodes.yaml", "bad-local.yaml", "bad-no-nodes.yaml", "bad-key.yaml", "bad-then.yaml"} {
		assert.Len(t, schemaErrors(t, s, filepath.Join("testdata/schema-checkpoint", f)), 1, f)
	}
}
