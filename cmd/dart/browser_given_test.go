package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A parameter given as a reference is given: dart validate counts it
// when it asks for one of several parameters, or refuses two together,
// though its value is only known when the step runs.
func TestValidateReferencesAreGiven(t *testing.T) {
	tests := []struct {
		name string
		src  string
		code int
		want []string
	}{
		{
			name: "browser.select's value or values, as references",
			src: `inputs:
  c: { type: string, default: Blue }
steps:
  - { id: a, title: A, action: { type: browser.select, target: { label: Color }, value: "{{input.c}}" } }
  - { id: b, title: B, action: { type: browser.select, target: { label: Color }, values: "{{input.c}}" } }
`,
			code: 0,
			want: []string{"0 errors, 0 warnings"},
		},
		{
			name: "browser.select's value and values, one a reference",
			src: `inputs:
  c: { type: string, default: Blue }
steps:
  - { id: a, title: A, action: { type: browser.select, target: { label: Color }, value: Red, values: "{{input.c}}" } }
  - { id: b, title: B, action: { type: browser.select, target: { label: Color }, value: "{{input.c}}", values: "{{input.c}}" } }
  - { id: c, title: C, action: { type: browser.select, target: { label: Color } } }
`,
			code: 2,
			want: []string{
				`p.yaml:8:94: error: action browser.select: give value or values, not more than one`,
				`p.yaml:9:104: error: action browser.select: give value or values, not more than one`,
				`p.yaml:10:32: error: action browser.select: give value or values`,
				"3 errors",
			},
		},
		{
			name: "json.count's equals as a reference, with min",
			src: `inputs:
  n: { type: integer, default: 1 }
steps:
  - id: a
    title: A
    action: { type: cli.exec, command: "echo []" }
    assert:
      - { type: json.count, path: "$[*]", equals: "{{input.n}}" }
      - { type: json.count, path: "$[*]", equals: "{{input.n}}", min: 0 }
`,
			code: 2,
			want: []string{`assertion json.count: give equals, or min and max, not both`, "1 error"},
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

// browser.select with its value from an input selects that option.
func TestRunBrowserSelectReference(t *testing.T) {
	pwDir := needBrowser(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!DOCTYPE html><title>Colors</title><label for="c">Color</label>
<select id="c"><option value="r">Red</option><option value="b">Blue</option></select>`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`inputs:
  c: { type: string, default: Blue }
steps:
  - { id: open, title: Open, action: { type: browser.goto, url: "{{env.app_url}}" } }
  - id: pick
    title: Pick
    action: { type: browser.select, target: { label: Color }, value: "{{input.c}}" }
    assert: [{ type: browser.value, target: { label: Color }, equals: b }]
`)
	env := localEnv(map[string]string{"DART_PLAYWRIGHT_DIR": pwDir})
	code, stdout, stderr := runCLI(t, env, p, "--env-value", "app_url="+srv.URL, "--artifacts-dir", filepath.Join(dir, "rec"))
	require.Equal(t, 0, code, stdout+stderr)
	assert.Contains(t, stdout, `✓ browser.value (label "Color" with value "b")`)
	assertNoHelperLeft(t)
}
