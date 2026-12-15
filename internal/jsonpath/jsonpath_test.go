package jsonpath

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSelect(t *testing.T) {
	var doc any
	require.NoError(t, json.Unmarshal([]byte(`[{"name":"a","n":1},{"name":"b","n":2.5}]`), &doc))
	tests := []struct {
		expr string
		want []any
	}{
		{"$[*].name", []any{"a", "b"}},
		{"$[1].n", []any{2.5}},
		{"$[?@.n > 1].name", []any{"b"}},
		{"$[5]", []any{}},
		{"$", []any{doc}},
	}
	for _, tt := range tests {
		t.Run(tt.expr, func(t *testing.T) {
			p, err := Parse(tt.expr)
			require.NoError(t, err)
			assert.Equal(t, tt.expr, p.String())
			got := p.Select(doc)
			if len(tt.want) == 0 {
				assert.Empty(t, got)
				return
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseErrors(t *testing.T) {
	for _, expr := range []string{"", "name", "$[", "$..["} {
		_, err := Parse(expr)
		assert.Error(t, err, expr)
	}
}
