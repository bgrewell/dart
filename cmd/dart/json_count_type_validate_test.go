package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// json.count needs equals, min or max, which dart validate checks, a
// reference included; json.type's is: null may be YAML's null.
func TestValidateJSONCountAndTypeNull(t *testing.T) {
	tests := []struct {
		name string
		src  string
		code int
		want []string
	}{
		{
			name: "json.count with no bound",
			src: `steps:
  - { id: a, title: A, action: { type: http.request, url: "http://x/" }, assert: [{ type: json.count, path: $.items }] }
`,
			code: 2,
			want: []string{`assertion json.count: give at least one of equals, min, max`},
		},
		{
			name: "json.count bounded, by a reference too",
			src: `inputs: { n: { type: integer } }
steps:
  - { id: a, title: A, action: { type: http.request, url: "http://x/" }, assert: [{ type: json.count, path: $.items, equals: "{{input.n}}" }, { type: json.count, path: $.items, min: 1, max: 3 }] }
`,
			code: 0,
		},
		{
			name: "json.type null, unquoted and quoted",
			src: `steps:
  - { id: a, title: A, action: { type: http.request, url: "http://x/" }, assert: [{ type: json.type, path: $.a, is: null }, { type: json.type, path: $.b, is: "null" }, { type: json.type, path: $.c, is: ~ }] }
`,
			code: 0,
		},
		{
			name: "json.type with a type that is not one",
			src: `steps:
  - { id: a, title: A, action: { type: http.request, url: "http://x/" }, assert: [{ type: json.type, path: $.a, is: 5 }, { type: json.type, path: $.b, is: [string] }, { type: json.type, path: $.c, is: text }] }
`,
			code: 2,
			want: []string{
				`assertion json.type: type 5 must be one of string, number, boolean, object, array, null`,
				`assertion json.type: type [string] must be one of string, number, boolean, object, array, null`,
				`assertion json.type: type "text" is not one of string, number, boolean, object, array, null`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, "p.yaml", procHead+tt.src)
			var out, errOut strings.Builder
			code := runValidate([]string{dir}, &out, &errOut)
			text := out.String() + errOut.String()
			assert.Equal(t, tt.code, code, text)
			for _, w := range tt.want {
				assert.Contains(t, text, w)
			}
		})
	}
}
