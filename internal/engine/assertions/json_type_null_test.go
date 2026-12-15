package assertions

import (
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
)

// json.type's is: null, as YAML's null, is the type null.
func TestJSONTypeNull(t *testing.T) {
	a := lookup(t, "json.type")
	obs := &engine.Observation{Kind: "http", HasDocument: true, Document: map[string]any{"a": nil, "b": "x"}}
	v := a.Eval(obs, engine.Params{"path": "$.a", "is": nil})
	assert.NoError(t, v.Err)
	assert.True(t, v.Passed)
	v = a.Eval(obs, engine.Params{"path": "$.b", "is": nil})
	assert.NoError(t, v.Err)
	assert.False(t, v.Passed)
	v = a.Eval(obs, engine.Params{"path": "$.b", "is": 5})
	assert.EqualError(t, v.Err, "type 5 must be one of string, number, boolean, object, array, null")
}
