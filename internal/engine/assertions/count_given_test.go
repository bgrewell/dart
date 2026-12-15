package assertions

import (
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// json.count refuses equals with min or max when it is judged too, once
// references are resolved, as dart validate does before.
func TestJSONCountBoundsResolved(t *testing.T) {
	a := jsonCount()
	obs := &engine.Observation{Document: []any{1, 2}, HasDocument: true}
	tests := []struct {
		params engine.Params
		pass   bool
		err    string
	}{
		{engine.Params{"path": "$[*]", "equals": 2}, true, ""},
		{engine.Params{"path": "$[*]", "min": 1, "max": 2}, true, ""},
		{engine.Params{"path": "$[*]", "equals": 2, "max": 3}, false, "json.count: give equals, or min and max, not both"},
	}
	for _, tt := range tests {
		v := a.Eval(obs, tt.params)
		if tt.err != "" {
			require.Error(t, v.Err)
			assert.EqualError(t, v.Err, tt.err)
			continue
		}
		require.NoError(t, v.Err)
		assert.Equal(t, tt.pass, v.Passed)
	}
	assert.Equal(t, []engine.Problem{{Param: "equals", Message: "give equals, or min and max, not both"}}, a.Given(engine.Params{"path": "$", "equals": "{{input.n}}", "min": 0}))
	assert.Nil(t, a.Given(engine.Params{"path": "$", "equals": "{{input.n}}"}))
}
