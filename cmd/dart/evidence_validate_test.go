package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// dart validate checks capture.screenshot's parameters and the browser
// session's evidence and reproducibility settings.
func TestValidateBrowserEvidence(t *testing.T) {
	tests := []struct {
		name string
		src  string
		code int
		want []string
	}{
		{
			name: "every setting, and both forms of screenshot",
			src: `sessions:
  ui:
    type: browser
    device_scale_factor: 2
    color_scheme: dark
    reduced_motion: true
    diagnostics: always
    trace: on_failure
steps:
  - { id: a, title: A, action: { type: browser.goto, session: ui, url: "http://app/" }, capture: { screenshot: home } }
  - id: b
    title: B
    action: { type: http.request, method: GET, url: "http://app/api" }
    capture: { screenshot: { name: table, session: ui, target: { role: table } } }
  - { id: c, title: C, action: { type: browser.goto, url: "http://app/" }, capture: { screenshot: { name: whole, full_page: true } } }
`,
			code: 0,
			want: []string{"valid: 1 procedure, 0 suites; 0 errors, 0 warnings"},
		},
		{
			name: "mistakes",
			src: `sessions:
  ui: { type: browser, device_scale_factor: 0, color_scheme: blue, diagnostics: sometimes, trace: yes }
  api: { type: http }
steps:
  - { id: a, title: A, action: { type: browser.goto, session: ui, url: "http://app/" }, capture: { screenshot: { name: x, target: { label: Name, css: a } } } }
  - { id: b, title: B, action: { type: http.request, session: api, url: "http://app/" }, capture: { screenshot: { name: y, session: api } } }
  - { id: c, title: C, action: { type: browser.goto, session: ui, url: "http://app/" }, capture: { screenshot: { name: z, full_page: true, target: { text: Hi } } } }
  - { id: d, title: D, action: { type: browser.goto, session: ui, url: "http://app/" }, capture: { screenshot: { name: w, zoom: 2 } } }
`,
			code: 2,
			want: []string{
				`session "ui" (browser): device_scale_factor must be above 0 and at most 4, not 0`,
				`session "ui" (browser): color_scheme "blue" must be light or dark`,
				`session "ui" (browser): diagnostics "sometimes" must be one of on_failure, always, never`,
				`session "ui" (browser): trace "yes" must be one of on_failure, always, never`,
				`capture.screenshot of step "a": target gives css and label: give exactly one locator`,
				`capture.screenshot of step "b": takes its screenshot of a browser session, but session "api" is of type http`,
				`capture.screenshot of step "c": give full_page or target, not both`,
				`capture.screenshot of step "d": unknown parameter "zoom" (allowed: full_page, target, session)`,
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
