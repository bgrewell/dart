package procedure

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// capture.screenshot is a name, or a mapping with a name and the
// screenshot's parameters.
func TestScreenshotForms(t *testing.T) {
	dir := writeFiles(t, map[string]string{"p.yaml": procedureWith(`sessions:
  ui: { type: browser }
steps:
  - id: a
    title: A
    action: { type: browser.goto, url: "http://app/" }
    capture: { screenshot: home }
  - id: b
    title: B
    action: { type: browser.click, target: { text: Go } }
    capture:
      screenshot: { name: list, full_page: true, session: ui, target: { role: table } }
`)})
	set, issues := Check([]string{filepath.Join(dir, "p.yaml")})
	require.Empty(t, messages(dir, issues))
	steps := set.Documents[0].Procedure.Steps
	short := steps[0].Capture.Screenshot
	assert.Equal(t, "home", short.Name)
	assert.Equal(t, CaptureScreenshot, short.Call.Type)
	assert.Empty(t, short.Call.Params)
	long := steps[1].Capture.Screenshot
	assert.Equal(t, "list", long.Name)
	assert.Equal(t, map[string]any{"full_page": true, "session": "ui", "target": map[string]any{"role": "table"}}, long.Call.Params)
	assert.Equal(t, "screenshots/b-list.png", ScreenshotFile("b", "list"))
}

// Screenshot names are unique, not DART's own, and save to files of their
// own; a session a screenshot names is checked as an action's is.
func TestScreenshotRules(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{
			name: "a long form without a name",
			src: `steps:
  - { id: a, title: A, action: { type: http.request }, capture: { screenshot: { full_page: true } } }
`,
			want: []string{`p.yaml:6:79: error: capture.screenshot of step "a" is missing name`},
		},
		{
			name: "a name that is not a name",
			src: `steps:
  - { id: a, title: A, action: { type: http.request }, capture: { screenshot: [x] } }
`,
			want: []string{`p.yaml:6:79: error: capture.screenshot of step "a" must be a string, not a list`},
		},
		{
			name: "DART's own names",
			src: `steps:
  - { id: a, title: A, action: { type: http.request }, capture: { screenshot: failure } }
  - { id: b, title: B, action: { type: http.request }, capture: { screenshot: { name: page } } }
`,
			want: []string{
				`p.yaml:6:79: error: capture.screenshot of step "a": the name "failure" is DART's own, for browser diagnostics (failure, page are taken): choose another`,
				`p.yaml:7:87: error: capture.screenshot of step "b": the name "page" is DART's own, for browser diagnostics (failure, page are taken): choose another`,
			},
		},
		{
			name: "a name used twice, also in a then: step",
			src: `outcomes:
  done: { default: true }
  other:
    assert: [{ type: http.status, equals: 409 }]
    then:
      - { id: c, title: C, action: { type: http.request }, capture: { screenshot: home } }
steps:
  - { id: a, title: A, action: { type: http.request }, capture: { screenshot: home } }
  - id: b
    title: B
    action: { type: http.request }
    assert: [{ type: http.status, equals: 201 }]
    decide: { outcomes: [other] }
    capture: { screenshot: home }
`,
			want: []string{
				`p.yaml:10:83: error: capture.screenshot of step "c": the name "home" is already used by step "a"; screenshot names must be unique in a procedure`,
				`p.yaml:18:28: error: capture.screenshot of step "b": the name "home" is already used by step "a"; screenshot names must be unique in a procedure`,
			},
		},
		{
			name: "two screenshots that would share a file",
			src: `steps:
  - { id: a-b, title: A, action: { type: http.request }, capture: { screenshot: c } }
  - { id: a, title: B, action: { type: http.request }, capture: { screenshot: b-c } }
`,
			want: []string{`p.yaml:7:79: error: capture.screenshot of step "a" would be saved as screenshots/a-b-c.png, as is the screenshot of step "a-b": rename one`},
		},
		{
			name: "a session that is undeclared or a reference",
			src: `inputs: { s: { type: string } }
steps:
  - { id: a, title: A, action: { type: http.request }, capture: { screenshot: { name: x, session: ui } } }
  - { id: b, title: B, action: { type: http.request }, capture: { screenshot: { name: y, session: "{{input.s}}" } } }
`,
			want: []string{
				`p.yaml:7:90: error: capture.screenshot of step "a" uses session "ui", which the procedure does not declare under sessions: (it can name browser)`,
				`p.yaml:8:90: error: capture.screenshot of step "b": session must name a session the procedure declares; it cannot be a reference`,
			},
		},
		{
			name: "the default browser session, and a declared one",
			src: `sessions:
  ui: { type: browser }
steps:
  - { id: a, title: A, action: { type: http.request }, capture: { screenshot: { name: x, session: ui } } }
  - { id: b, title: B, action: { type: http.request }, capture: { screenshot: { name: y, session: browser } } }
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"p.yaml": procedureWith(tt.src)})
			_, issues := Check([]string{filepath.Join(dir, "p.yaml")})
			assert.Equal(t, tt.want, messages(dir, issues))
		})
	}
}
