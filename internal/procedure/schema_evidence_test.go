package procedure

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The schema knows capture.screenshot's long form and the browser
// session's evidence and reproducibility settings.
func TestSchemaBrowserEvidence(t *testing.T) {
	s := compileSchema(t)
	assert.Empty(t, schemaErrors(t, s, "testdata/schema-browser/evidence.yaml"))
	assert.Len(t, schemaErrors(t, s, "testdata/schema-browser/bad-evidence.yaml"), 1)
}
