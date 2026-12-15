package procedure

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

// browserCatalog is sessionCatalog with the browser session type.
type browserCatalog struct{ sessionCatalog }

func (c browserCatalog) SessionType(name string) (ParamCheck, bool) {
	if name == SessionTypeBrowser {
		return nil, true
	}
	return c.sessionCatalog.SessionType(name)
}

func (browserCatalog) SessionTypes() []string { return []string{"browser", "http", "ws"} }

// A playwright script is a JavaScript or TypeScript file, names its
// function literally, runs in a browser session, the default one when it
// names none, and has no target.
func TestPlaywrightScripts(t *testing.T) {
	const flags = `idempotent: false, mutates: true, destructive: false`
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{
			name: "valid: each extension, with and without a function, in the default session or a declared one",
			src: procedureWith(`sessions:
  ui: { type: browser }
steps:
  - { id: a, title: A, script: { playwright: ./s/flow.ts#placeGnb, ` + flags + ` } }
  - { id: b, title: B, script: { playwright: s/flow.js, session: ui, ` + flags + ` } }
  - { id: c, title: C, script: { playwright: s/flow.mjs#$x_1, session: browser, ` + flags + ` } }
  - { id: d, title: D, script: { playwright: s/flow.cjs#_, ` + flags + `, retries: 0 } }
`),
		},
		{
			name: "extensions",
			src: procedureWith(`steps:
  - { id: a, title: A, script: { playwright: s/run.sh#x, ` + flags + ` } }
  - { id: b, title: B, script: { playwright: s/flow.mts, ` + flags + ` } }
`),
			want: []string{
				`p.yaml:6:46: error: step "a": playwright script s/run.sh must be a .ts, .js, .mjs or .cjs file`,
				`p.yaml:7:46: error: step "b": playwright script s/flow.mts must be a .ts, .js, .mjs or .cjs file`,
			},
		},
		{
			name: "the function's name",
			src: procedureWith(`inputs: { fn: { type: string } }
steps:
  - { id: a, title: A, script: { playwright: "s/flow.js#{{input.fn}}", ` + flags + ` } }
  - { id: b, title: B, script: { playwright: "s/flow.js#", ` + flags + ` } }
  - { id: c, title: C, script: { playwright: "s/flow.js#place-gnb", ` + flags + ` } }
  - { id: d, title: D, script: { playwright: "s/flow.js#a#b", ` + flags + ` } }
`),
			want: []string{
				`p.yaml:7:46: error: step "a": the function after # in playwright script s/flow.js#{{input.fn}} must be named literally; it cannot be a reference`,
				`p.yaml:8:46: error: step "b": playwright script s/flow.js# must name an exported function after #, such as s/flow.js#placeGnb, or nothing to call its default export`,
				`p.yaml:9:46: error: step "c": playwright script s/flow.js#place-gnb must name an exported function after #, such as s/flow.js#placeGnb, or nothing to call its default export`,
				`p.yaml:10:46: error: step "d": playwright script s/flow.js#a#b must name an exported function after #, such as s/flow.js#placeGnb, or nothing to call its default export`,
			},
		},
		{
			name: "no target",
			src: procedureWith(`steps:
  - { id: a, title: A, script: { playwright: s/flow.js, target: web, ` + flags + ` } }
`),
			want: []string{`p.yaml:6:65: error: step "a": a playwright script runs in its browser session, on the DART host: target is for run: scripts`},
		},
		{
			name: "a browser session",
			src: procedureWith(`sessions:
  api: { type: http }
steps:
  - { id: a, title: A, script: { playwright: s/flow.js, session: api, ` + flags + ` } }
  - { id: b, title: B, script: { playwright: s/flow.js, session: web, ` + flags + ` } }
  - { id: c, title: C, script: { playwright: s/flow.js, session: http, ` + flags + ` } }
  - { id: d, title: D, script: { playwright: s/flow.js, session: "{{input.x}}", ` + flags + ` } }
`),
			want: []string{
				`p.yaml:8:66: error: step "a": a playwright script runs in a browser session, but session "api" is of type http`,
				`p.yaml:9:66: error: step "b" uses session "web", which the procedure does not declare under sessions: (it can name api, browser)`,
				`p.yaml:10:66: error: step "c": a playwright script runs in a browser session, but session "http" is of type http`,
				`p.yaml:11:66: error: step "d": session must name a session the procedure declares; it cannot be a reference`,
				`p.yaml:11:67: error: {{input.x}} in step "d": the input namespace has no input "x": the procedure does not declare it`,
			},
		},
		{
			name: "a script's session counts as a use, the default one included",
			src: procedureWith(`sessions:
  ui: { type: browser }
  browser: { type: browser }
steps:
  - { id: a, title: A, script: { playwright: s/flow.js, session: ui, ` + flags + ` } }
  - { id: b, title: B, script: { playwright: s/flow.js, ` + flags + ` } }
`),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"p.yaml": tt.src, "s/flow.ts": "", "s/flow.js": "", "s/flow.mjs": "", "s/flow.cjs": "", "s/run.sh": "", "s/flow.mts": ""})
			_, issues := Check([]string{filepath.Join(dir, "p.yaml")}, WithCatalog(browserCatalog{}))
			assert.Equal(t, tt.want, messages(dir, issues))
		})
	}
}
