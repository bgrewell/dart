package assertions

import (
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
)

// docs/procedures.md says $ does not match before stdout's final newline
// without (?m), as in legacy suites.
func TestRegexEndOfLineAsDocumented(t *testing.T) {
	a := lookup(t, "cli.regex")
	obs := cliObs(0, "ready\n", "")
	assert.False(t, a.Eval(obs, engine.Params{"value": "^ready$"}).Passed)
	assert.True(t, a.Eval(obs, engine.Params{"value": "(?m)^ready$"}).Passed)
}
