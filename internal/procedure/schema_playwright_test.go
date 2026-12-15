package procedure

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The schema knows a playwright script's file and function, as dart
// validate checks them, and that it takes no target.
func TestSchemaPlaywrightScripts(t *testing.T) {
	s := compileSchema(t)
	assert.Empty(t, schemaErrors(t, s, "testdata/schema-browser/playwright.yaml"))
	for _, bad := range []string{"bad-pw-ext", "bad-pw-name", "bad-pw-empty-name", "bad-pw-ref", "bad-pw-target"} {
		assert.Len(t, schemaErrors(t, s, "testdata/schema-browser/"+bad+".yaml"), 1, bad)
	}
}
