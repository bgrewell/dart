package procedure

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sessionCatalog knows http.request, which runs in an http session,
// ws.send, which runs in a ws session, cli.exec, and the http and ws
// session types; http sessions take base_url and cookies.
type sessionCatalog struct{}

func (sessionCatalog) Action(name string) (ParamCheck, bool) {
	switch name {
	case "http.request", "ws.send", "cli.exec":
		return nil, true
	}
	return nil, false
}

func (sessionCatalog) Assertion(name string) (ParamCheck, bool) { return nil, name == "http.status" }

func (sessionCatalog) SessionType(name string) (ParamCheck, bool) {
	switch name {
	case "http":
		return func(p map[string]any) []ParamProblem {
			var out []ParamProblem
			for k := range p {
				if k != "base_url" && k != "cookies" {
					out = append(out, ParamProblem{Param: k, Message: "unknown parameter " + quote(k)})
				}
			}
			return out
		}, true
	case "ws":
		return nil, true
	}
	return nil, false
}

func (sessionCatalog) SessionTypes() []string { return []string{"http", "ws"} }

func (sessionCatalog) ActionSession(action string) string {
	switch action {
	case "http.request":
		return "http"
	case "ws.send":
		return "ws"
	}
	return ""
}

func (sessionCatalog) Requires(string) string { return "" }

func (sessionCatalog) Observes(s *Step) (string, string) {
	if s.Action == nil {
		return "", ""
	}
	switch s.Action.Type {
	case "http.request":
		return "http", "http.request"
	case "cli.exec":
		return "cli", "cli.exec"
	}
	return "", ""
}

func TestSessionRules(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{
			name: "a declared session and the default one",
			src: procedureWith(`sessions:
  api: { type: http, base_url: "{{env.url}}", cookies: false }
steps:
  - { id: a, title: A, action: { type: http.request, url: /x, session: api } }
  - { id: b, title: B, action: { type: http.request, url: "http://h/", session: http } }
  - { id: c, title: C, action: { type: http.request, url: "http://h/" } }
`),
		},
		{
			name: "the default session declared to configure it",
			src: procedureWith(`sessions:
  http: { type: http, base_url: "http://h/" }
steps:
  - { id: a, title: A, action: { type: http.request, url: /x, session: http } }
`),
		},
		{
			name: "an undeclared session",
			src: procedureWith(`sessions:
  api: { type: http }
steps:
  - { id: a, title: A, action: { type: http.request, url: /x, session: api } }
  - { id: b, title: B, action: { type: http.request, url: /x, session: apl } }
`),
			want: []string{`p.yaml:9:63: error: step "b" uses session "apl", which the procedure does not declare under sessions: (it can name api, http)`},
		},
		{
			name: "a session named by a reference",
			src: procedureWith(`inputs:
  s: { type: string, default: api }
sessions:
  api: { type: http }
steps:
  - { id: a, title: A, action: { type: http.request, url: /x, session: "{{input.s}}" } }
`),
			want: []string{
				`p.yaml:8:3: warning: session "api" is declared but no step uses it`,
				`p.yaml:10:63: error: step "a": session must name a session the procedure declares; it cannot be a reference`,
			},
		},
		{
			name: "the browser type arrives later",
			src: procedureWith(`sessions:
  ui: { type: browser }
steps:
  - { id: a, title: A, action: { type: cli.exec }, }
`),
			want: []string{
				`p.yaml:6:3: warning: session "ui" is declared but no step uses it`,
				`p.yaml:6:15: error: session "ui": the browser session type arrives in a later Phase 2 PR, with the browser actions`,
			},
		},
		{
			name: "an unknown type",
			src: procedureWith(`sessions:
  api: { type: grpc }
steps:
  - { id: a, title: A, action: { type: http.request, url: /x, session: api } }
`),
			want: []string{`p.yaml:6:16: error: session "api" has unknown type "grpc" (this build provides http, ws)`},
		},
		{
			name: "the default name as another type",
			src: procedureWith(`sessions:
  http: { type: ws }
steps:
  - { id: a, title: A, action: { type: ws.send, session: http } }
`),
			want: []string{`p.yaml:6:17: error: session "http" is of type ws, but the name http is the default HTTP session's: declare it as type http, or use another name`},
		},
		{
			name: "a session of the wrong type for the action",
			src: procedureWith(`sessions:
  sock: { type: ws }
steps:
  - { id: a, title: A, action: { type: http.request, url: /x, session: sock } }
`),
			want: []string{`p.yaml:8:63: error: step "a": action http.request runs in an http session, but session "sock" is of type ws`},
		},
		{
			name: "the session type's parameters are checked",
			src: procedureWith(`sessions:
  api: { type: http, jar: true }
steps:
  - { id: a, title: A, action: { type: http.request, url: /x, session: api } }
`),
			want: []string{`p.yaml:6:22: error: session "api" (http): unknown parameter "jar"`},
		},
		{
			name: "a session cannot refer to step outputs",
			src: procedureWith(`sessions:
  api: { type: http, base_url: "{{steps.a.outputs.url}}" }
steps:
  - { id: a, title: A, action: { type: http.request, url: "http://h/", session: api }, outputs: { url: $.u } }
`),
			want: []string{`p.yaml:6:33: error: {{steps.a.outputs.url}} in the procedure: the steps namespace can only be used in steps and outcomes, where earlier steps have run`},
		},
		{
			name: "a script's session counts as a use",
			src: procedureWith(`sessions:
  api: { type: http }
steps:
  - id: a
    title: A
    script: { run: ./s.sh, session: api, idempotent: true, mutates: false, destructive: false }
`),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"p.yaml": tt.src, "s.sh": "#!/bin/sh\n"})
			_, issues := Check([]string{filepath.Join(dir, "p.yaml")}, WithCatalog(sessionCatalog{}))
			assert.Equal(t, tt.want, messages(dir, issues))
		})
	}
}

func TestSessionShapes(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []string
	}{
		{"not a mapping", "sessions: [api]\n", []string{`p.yaml:5:11: error: sessions must be a mapping of session names to sessions, such as {api: {type: http, base_url: ...}}`}},
		{"a session that is not a mapping", "sessions:\n  api: http\n", []string{`p.yaml:6:8: error: session "api" must be a mapping with a type, such as {type: http, base_url: ...}`}},
		{"a missing type", "sessions:\n  api: { base_url: x }\n", []string{`p.yaml:6:3: error: session "api" is missing type`}},
		{"a bad name", "sessions:\n  9api: { type: http }\n", []string{`p.yaml:6:3: error: session name "9api" must start with a letter or _ and hold only letters, digits, _ and -`}},
		{"a bad type", "sessions:\n  api: { type: Http.X }\n", []string{`p.yaml:6:16: error: session "api" type "Http.X" must be a lowercase name, such as http`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"p.yaml": procedureWith(tt.body + "steps:\n  - { id: a, title: A, action: { type: http.request, url: /x, session: api } }\n")})
			doc, issues := Parse(filepath.Join(dir, "p.yaml"), []byte(procedureWith(tt.body+"steps:\n  - { id: a, title: A, action: { type: http.request, url: /x, session: api } }\n")))
			require.NotNil(t, doc)
			got := messages(dir, issues)
			for i := range got {
				got[i] = filepath.Base(got[i])
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// A parsed session keeps its type, parameters and positions.
func TestParsedSession(t *testing.T) {
	doc, issues := Parse("p.yaml", []byte(procedureWith(`sessions:
  api:
    type: http
    base_url: "{{env.url}}"
    headers: { X-Team: qa }
steps:
  - { id: a, title: A, action: { type: http.request, url: /x, session: api } }
`)))
	require.Empty(t, issues)
	s := doc.Procedure.Session("api")
	require.NotNil(t, s)
	assert.Equal(t, "http", s.Type)
	assert.Equal(t, map[string]any{"base_url": "{{env.url}}", "headers": map[string]any{"X-Team": "qa"}}, s.Params)
	assert.Equal(t, Position{Line: 6, Column: 3}, s.Pos)
	assert.Equal(t, Position{Line: 7, Column: 11}, s.TypePos)
	assert.Equal(t, Position{Line: 9, Column: 5}, s.ParamPos("headers"))
	assert.Equal(t, s.Pos, s.ParamPos("nope"))
	assert.Nil(t, doc.Procedure.Session("nope"))
}

func TestOutputViews(t *testing.T) {
	tests := []struct {
		name string
		step string
		want []string
	}{
		{"response on an http.request", "action: { type: http.request, url: /x }\n    outputs: { code: { path: $.status, from: response }, id: $.id }", nil},
		{"response on a cli.exec", "action: { type: cli.exec }\n    outputs: { code: { from: response, path: $.status } }",
			[]string{`p.yaml:9:30: error: output "code" of step "a" reads the response of an http action, but the step runs cli.exec`}},
		{"an unknown view", "action: { type: http.request, url: /x }\n    outputs: { code: { path: $.status, from: reply } }",
			[]string{`p.yaml:9:46: error: from of output "code" of step "a" must be response, or left out to read the action's JSON document`}},
		{"a missing path", "action: { type: http.request, url: /x }\n    outputs: { code: { from: response } }",
			[]string{`p.yaml:9:22: error: output "code" of step "a" is missing path`}},
		{"an unknown key", "action: { type: http.request, url: /x }\n    outputs: { code: { path: $.status, form: response } }",
			[]string{`p.yaml:9:40: error: unknown key "form" in output "code" of step "a" (allowed: path, from)`}},
		{"a path that is not JSONPath", "action: { type: http.request, url: /x }\n    outputs: { code: { path: status, from: response } }",
			[]string{`p.yaml:9:30: error: output "code" of step "a" must be a JSONPath expression starting with $, such as $.ready_at`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"p.yaml": procedureWith("steps:\n  - id: a\n    title: A\n    " + tt.step + "\n")})
			_, issues := Check([]string{filepath.Join(dir, "p.yaml")}, WithCatalog(sessionCatalog{}))
			assert.Equal(t, tt.want, messages(dir, issues))
		})
	}
	doc, issues := Parse("p.yaml", []byte(procedureWith("steps:\n  - id: a\n    title: A\n    action: { type: http.request, url: /x }\n    outputs: { code: { path: $.status, from: response } }\n")))
	require.Empty(t, issues)
	o, ok := doc.Procedure.Steps[0].Output("code")
	require.True(t, ok)
	assert.Equal(t, Output{Name: "code", Path: "$.status", From: "response", FromPos: Position{Line: 9, Column: 46}, Pos: Position{Line: 9, Column: 16}}, o)
}

// Without a session catalog, only what needs no types is checked.
func TestSessionsWithoutACatalog(t *testing.T) {
	dir := writeFiles(t, map[string]string{"p.yaml": procedureWith(`sessions:
  api: { type: grpc }
  ui: { type: browser }
steps:
  - { id: a, title: A, action: { type: http.request, url: /x, session: api } }
  - { id: b, title: B, action: { type: http.request, url: /x, session: nope } }
`)})
	_, issues := Check([]string{filepath.Join(dir, "p.yaml")})
	assert.Equal(t, []string{
		`p.yaml:7:3: warning: session "ui" is declared but no step uses it`,
		`p.yaml:7:15: error: session "ui": the browser session type arrives in a later Phase 2 PR, with the browser actions`,
		`p.yaml:10:63: error: step "b" uses session "nope", which the procedure does not declare under sessions: (it can name api, http, ui)`,
	}, messages(dir, issues))
}
