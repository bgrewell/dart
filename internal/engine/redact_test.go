package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRedactor(t *testing.T) {
	r := &Redactor{}
	r.Add("")
	assert.Equal(t, "nothing to hide", r.String("nothing to hide"))
	r.Add("abc")
	r.Add("abcdef")
	r.Add("abc")
	tests := map[string]string{
		"abcdef":    "***",
		"x abc y":   "x *** y",
		"abcdefabc": "******",
		"no secret": "no secret",
		"":          "",
	}
	for in, want := range tests {
		assert.Equal(t, want, r.String(in), in)
	}
	got := r.Value(map[string]any{"k-abc": []any{"abc", 1, map[string]any{"x": "abcdef"}}})
	assert.Equal(t, map[string]any{"k-***": []any{"***", 1, map[string]any{"x": "***"}}}, got)
	// The forms a secret takes in a URL or a JSON string
	r.Add("p@ss w/\"q\"<&>")
	for _, s := range []string{
		`p@ss w/"q"<&>`,
		"p%40ss+w%2F%22q%22%3C%26%3E",
		"p@ss%20w%2F%22q%22%3C&%3E",
		`p@ss w/\"q\"<&>`,
		`p@ss w/\"q\"\u003c\u0026\u003e`,
	} {
		assert.Equal(t, "[***]", r.String("["+s+"]"), s)
	}
	var none *Redactor
	assert.Equal(t, "abc", none.String("abc"))
}
