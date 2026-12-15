package procedure

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The schema knows the browser session type: its parameters, and the
// browser example.
func TestSchemaBrowserSessions(t *testing.T) {
	s := compileSchema(t)
	assert.Empty(t, schemaErrors(t, s, "testdata/schema-browser/full.yaml"))
	assert.Empty(t, schemaErrors(t, s, "../../examples/procedures/browser-signin.yaml"))
	assert.Len(t, schemaErrors(t, s, filepath.Join("testdata/schema-browser", "bad-session.yaml")), 1)
}
