package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// dart validate checks browser steps, their targets and sessions, and the
// sessions browser assertions read, without Node.
func TestValidateBrowser(t *testing.T) {
	tests := []struct {
		name string
		src  string
		code int
		want []string
		not  []string
	}{
		{
			name: "the default browser session, used implicitly",
			src: `steps:
  - { id: a, title: A, action: { type: browser.goto, url: "http://app/" }, assert: [{ type: browser.title, contains: App }] }
  - { id: b, title: B, action: { type: cli.exec, command: "true" }, assert: [{ type: browser.visible, target: { text: Done } }] }
`,
			code: 0,
			want: []string{"valid: 1 procedure, 0 suites; 0 errors, 0 warnings"},
		},
		{
			name: "mistakes in browser steps",
			src: `sessions:
  ui: { type: browser, engine: edge, base_url: /x, connect: "http://b", viewport: { width: 0, height: 1 } }
steps:
  - { id: a, title: A, action: { type: browser.click, session: ui } }
  - { id: b, title: B, action: { type: browser.click, session: ui, target: { label: Name, role: textbox } } }
  - { id: c, title: C, action: { type: browser.fill, session: ui, target: { label: Name, name: x }, value: v } }
  - { id: d, title: D, action: { type: browser.read, session: ui, target: { css: a }, property: href } }
  - { id: e, title: E, action: { type: browser.select, session: ui, target: { css: a } } }
`,
			code: 2,
			want: []string{
				`engine "edge" must be one of chromium, firefox, webkit`,
				`base_url "/x" must be an absolute http or https URL`,
				`connect "http://b" must be a ws:// or wss:// URL`,
				`viewport width must be a positive whole number`,
				`action browser.click: missing parameter target`,
				`target gives label and role: give exactly one locator`,
				`target's name goes with role, not label`,
				`property "href" must be text or value; read an attribute with attribute:`,
				`give value or values`,
			},
		},
		{
			name: "sessions that do not suit",
			src: `sessions:
  api: { type: http }
  ui: { type: browser }
steps:
  - { id: a, title: A, action: { type: browser.goto, session: api, url: "http://app/" } }
  - { id: b, title: B, action: { type: http.request, session: ui, url: "http://app/" } }
  - id: c
    title: C
    action: { type: browser.goto, session: ui, url: "http://app/" }
    assert:
      - { type: browser.visible, session: api, target: { text: x } }
      - { type: browser.visible, session: nope, target: { text: x } }
      - { type: browser.visible, session: "{{input.s}}", target: { text: x } }
`,
			code: 2,
			want: []string{
				`step "a": action browser.goto runs in a browser session, but session "api" is of type http`,
				`step "b": action http.request runs in an http session, but session "ui" is of type browser`,
				`step "c": assertion browser.visible reads a browser session, but session "api" is of type http`,
				`step "c" uses session "nope", which the procedure does not declare under sessions: (it can name api, browser, ui)`,
				`step "c": session must name a session the procedure declares; it cannot be a reference`,
			},
		},
		{
			name: "the default browser session's name for another type",
			src: `sessions:
  browser: { type: http }
steps:
  - { id: a, title: A, action: { type: http.request, session: browser, url: "http://app/" } }
`,
			code: 2,
			want: []string{`session "browser" is of type http, but the name browser is the default browser session's: declare it as type browser, or use another name`},
		},
		{
			name: "a live assertion's timeout at a decision point",
			src: `outcomes:
  ok: { default: true, assert: [{ type: browser.visible, target: { text: Done }, timeout: 10s }] }
  failed:
    assert: [{ type: browser.visible, target: { text: Failed }, timeout: 10s }]
steps:
  - id: a
    title: A
    action: { type: browser.click, target: { role: button, name: Go } }
    decide: [failed]
    assert: [{ type: browser.visible, target: { text: Done }, timeout: 10s }]
  - { id: b, title: B, action: { type: browser.click, target: { text: Next } }, assert: [{ type: browser.visible, target: { text: Next }, timeout: 10s }] }
`,
			code: 0,
			want: []string{
				`warning: step "a": assertion browser.visible is weighed at a decision point, which polls it until the decision's timeout; its own timeout is ignored there`,
				`warning: outcome "failed": assertion browser.visible is weighed at a decision point`,
				"0 errors, 2 warnings",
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
