package procedure

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseTemplate(t *testing.T) {
	ref := func(expr, raw string, at int) TemplatePart {
		return TemplatePart{Ref: expr, IsRef: true, Raw: raw, Offset: at}
	}
	lit := func(s string, at int) TemplatePart { return TemplatePart{Literal: s, Offset: at} }
	tests := []struct {
		in   string
		want []TemplatePart
		err  string
	}{
		{in: "plain", want: []TemplatePart{lit("plain", 0)}},
		{in: "", want: nil},
		{in: "{{input.a}}", want: []TemplatePart{ref("input.a", "{{input.a}}", 0)}},
		{in: "x {{ env.b }}y", want: []TemplatePart{lit("x ", 0), ref("env.b", "{{ env.b }}", 2), lit("y", 13)}},
		{in: `\{{.State}}`, want: []TemplatePart{lit("{{.State}}", 0)}},
		{in: `a \{{x}} {{os.H}}`, want: []TemplatePart{lit("a {{x}} ", 0), ref("os.H", "{{os.H}}", 9)}},
		{in: `\\{{input.name}}`, want: []TemplatePart{lit(`\{{input.name}}`, 0)}},
		{in: "a }} b", want: []TemplatePart{lit("a }} b", 0)}},
		{in: "echo {{input.name", err: "unterminated {{"},
		{in: "{{a}} {{", err: "unterminated {{"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseTemplate(tt.in)
			if tt.err != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.err)
				assert.Contains(t, err.Error(), EscapeHint)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestHasReferencesAndUnescape(t *testing.T) {
	assert.True(t, HasReferences("{{input.a}}"))
	assert.True(t, HasReferences("{{broken"))
	assert.False(t, HasReferences(`\{{.Name}}`))
	assert.False(t, HasReferences("plain"))
	assert.Equal(t, "{{.Name}} {{x}}", Unescape(`\{{.Name}} \{{x}}`))
}
