package procedure

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeFiles writes name -> content under a new directory and returns it.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	}
	return dir
}

// messages renders issues relative to dir, without the directory.
func messages(dir string, issues Issues) []string {
	var out []string
	for _, i := range issues {
		out = append(out, strings.TrimPrefix(i.String(), dir+string(filepath.Separator)))
	}
	return out
}

// procedureWith wraps steps (and anything before them) in a procedure.
func procedureWith(body string) string {
	return "version: 1\nkind: procedure\nid: p\ntitle: P\n" + body
}

// Each rule is checked on a small definition: want lists every issue, as
// path:line:col: severity: message, or is empty for a valid one.
func TestRules(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{
			name: "decide map form with a timeout",
			src: procedureWith(`outcomes:
  ok: { default: true }
  full: { assert: [{ type: browser.visible, target: { text: Full } }] }
steps:
  - id: go
    title: Go
    action: { type: browser.click }
    decide: { outcomes: [full], timeout: 45s }
    assert: [{ type: browser.url, matches: /x }]
`),
		},
		{
			name: "a script may decide an outcome without assertions",
			src: procedureWith(`outcomes:
  ok: { default: true }
  quota-exceeded: {}
steps:
  - id: s
    title: S
    script: { run: ./s.sh, idempotent: true, mutates: false, destructive: false }
    decide: [quota-exceeded]
`),
		},
		{
			name: "a manual step mapping an answer may decide an outcome without assertions",
			src: procedureWith(`outcomes:
  ok: { default: true }
  install-failed:
steps:
  - id: boot
    title: Boot
    manual:
      instructions: Boot it.
      answers: { no: install-failed }
    decide: [install-failed]
`),
		},
		{
			name: "a manual step deciding an outcome without mapping an answer needs assertions",
			src: procedureWith(`outcomes:
  ok: { default: true }
  install-failed: {}
steps:
  - id: boot
    title: Boot
    manual: { instructions: Boot it. }
    decide: [install-failed]
`),
			want: []string{`p.yaml:7:3: error: outcome "install-failed" has no assertions, and manual step "boot" decides it without mapping an answer to it: map an answer to it, or give the outcome assertions`},
		},
		{
			name: "every deciding step must allow an outcome without assertions",
			src: procedureWith(`outcomes:
  ok: { default: true }
  broken: {}
steps:
  - id: s
    title: S
    script: { run: ./s.sh, idempotent: true, mutates: false, destructive: false }
    decide: [broken]
  - id: a
    title: A
    action: { type: http.request }
    decide: [broken]
    assert: [{ type: http.status, value: 200 }]
`),
			want: []string{`p.yaml:7:3: error: outcome "broken" has no assertions, but action step "a" decides it: give the outcome assertions that identify it`},
		},
		{
			name: "an outcome no step decides is a warning",
			src: procedureWith(`outcomes:
  ok: { default: true }
  spare: { assert: [{ type: http.status, value: 500 }] }
steps:
  - id: a
    title: A
    action: { type: http.request }
`),
			want: []string{`p.yaml:7:3: warning: outcome "spare" is never reached: no step's decide lists it`},
		},
		{
			name: "an action step that decides without assertions of its own is an error",
			src: procedureWith(`outcomes:
  ok: { default: true }
  full: { assert: [{ type: browser.visible }] }
steps:
  - id: a
    title: A
    action: { type: browser.click }
    decide: [full]
`),
			want: []string{`p.yaml:12:13: error: step "a" decides outcomes but has no assertions of its own: its assertions define the happy path, which DART tells apart from the outcomes it decides`},
		},
		{
			name: "an outcome identical to the step's own assertions is ambiguous",
			src: procedureWith(`outcomes:
  ok: { default: true }
  full: { assert: [{ type: browser.visible, target: { text: X } }] }
steps:
  - id: a
    title: A
    action: { type: browser.click }
    decide: [full]
    assert: [{ target: { text: "X" }, type: browser.visible }]
`),
			want: []string{`p.yaml:12:14: error: outcome "full" has the same assertions as step "a" itself, so at this decision point both would match at once`},
		},
		{
			name: "assertions that differ in a value are not ambiguous",
			src: procedureWith(`outcomes:
  ok: { default: true }
  a: { assert: [{ type: browser.visible, target: { text: A } }] }
  b: { assert: [{ type: browser.visible, target: { text: B } }] }
steps:
  - id: s
    title: S
    action: { type: browser.click }
    decide: [a, b]
    assert: [{ type: browser.url, matches: /x }]
`),
		},
		{
			name: "the default outcome may assert, as the final check",
			src: procedureWith(`outcomes:
  done:
    default: true
    assert: [{ type: http.status, value: 200 }]
steps:
  - id: a
    title: A
    action: { type: http.request }
`),
		},
		{
			name: "missing safety flags are each named",
			src: procedureWith(`steps:
  - id: s
    title: S
    script: { playwright: ./t.ts#f, session: browser }
`),
			want: []string{
				`p.yaml:8:5: error: script of step "s" is missing the safety flag idempotent: script steps declare idempotent, mutates and destructive, as DART cannot infer them`,
				`p.yaml:8:5: error: script of step "s" is missing the safety flag mutates: script steps declare idempotent, mutates and destructive, as DART cannot infer them`,
				`p.yaml:8:5: error: script of step "s" is missing the safety flag destructive: script steps declare idempotent, mutates and destructive, as DART cannot infer them`,
			},
		},
		{
			name: "a script needs run or playwright, not both",
			src: procedureWith(`steps:
  - id: s
    title: S
    script: { run: ./a.sh, playwright: ./t.ts#f, idempotent: true, mutates: true, destructive: false }
  - id: t
    title: T
    script: { idempotent: true, mutates: true, destructive: false }
`),
			want: []string{
				`p.yaml:8:28: error: script of step "s" has both run and playwright: give exactly one`,
				`p.yaml:11:5: error: script of step "t" needs run or playwright`,
			},
		},
		{
			name: "mutates and destructive are optional on manual steps",
			src: procedureWith(`steps:
  - id: m
    title: M
    manual:
      instructions: Do it.
      confirm: Done?
      mutates: false
`),
		},
		{
			name: "durations need a unit and must be positive",
			src: procedureWith(`steps:
  - id: m
    title: M
    manual: { instructions: Do it., timeout: -5s }
  - id: n
    title: N
    manual: { instructions: Do it., timeout: soon }
`),
			want: []string{
				`p.yaml:8:46: error: manual.timeout "-5s" of step "m" must be longer than zero`,
				`p.yaml:11:46: error: manual.timeout "soon" of step "n" is not a duration: use a number and a unit, such as 30s, 15m or 2h`,
			},
		},
		{
			name: "input types, enums and requiredness",
			src: procedureWith(`inputs:
  size: { type: integer, default: 2, enum: [1, 2, 3] }
  ratio: { type: number, default: 1, enum: [0.5, 1.0] }
  flag: { type: boolean, example: "yes" }
  colour: { type: string, enum: [red, blue], default: green }
  token: { type: secret, example: s3cr3t, enum: [a] }
  kind: { type: list }
steps:
  - id: a
    title: A
    action: { type: http.request }
`),
			want: []string{
				`p.yaml:8:35: error: the example of input "flag" must be true or false (the input's type is boolean), not a string`,
				`p.yaml:9:55: error: the default of input "colour" is not one of its enum values`,
				`p.yaml:10:43: error: input "token" is a secret and cannot have an enum: it would list secret values in plain text`,
				`p.yaml:11:17: error: input "kind" has unknown type "list": use string, integer, number, boolean or secret`,
			},
		},
		{
			name: "references see earlier steps; outcomes see the deciding step and earlier then: steps",
			src: procedureWith(`inputs:
  name: { type: string }
outcomes:
  ok:
    default: true
    assert: [{ type: output.equals, value: "{{steps.b.outputs.id}}" }]
  broken:
    assert: [{ type: http.status, value: "{{steps.a.outputs.code}}" }]
    then:
      - id: t1
        title: T1
        action: { type: http.request, url: "{{steps.a.outputs.code}}" }
        outputs: { left: $.left }
      - id: t2
        title: T2
        action: { type: http.request, url: "{{ steps.t1.outputs.left }}/{{input.name}}" }
steps:
  - id: a
    title: A
    action: { type: http.request, url: "{{env.api_url}}?q={{os.HOME}}&k={{secret.key}}" }
    outputs: { code: $.code }
    decide: [broken]
    assert: [{ type: http.status, value: 200 }]
  - id: b
    title: B
    action: { type: http.request, url: "/{{steps.a.outputs.code}}" }
    outputs: { id: $.id }
`),
		},
		{
			name: "an outcome sees main steps only up to its earliest decision point",
			src: procedureWith(`outcomes:
  ok: { default: true, assert: [{ type: output.equals, value: "{{steps.c.outputs.z}}" }] }
  full:
    assert: [{ type: http.status, value: "{{steps.c.outputs.z}}" }]
    then:
      - id: t
        title: T
        action: { type: http.request, url: "{{steps.a.outputs.x}}/{{steps.b.outputs.y}}" }
  spare:
    assert: [{ type: http.status, value: "{{steps.c.outputs.z}}" }]
steps:
  - id: a
    title: A
    action: { type: http.request }
    outputs: { x: $.x }
  - id: b
    title: B
    action: { type: http.request }
    outputs: { y: $.y }
    decide: [full]
    assert: [{ type: http.status, value: 200 }]
  - id: c
    title: C
    action: { type: http.request }
    outputs: { z: $.z }
    decide: [full]
    assert: [{ type: http.status, value: 201 }]
`),
			want: []string{
				`p.yaml:8:43: error: {{steps.c.outputs.z}} in outcome "full": the steps namespace refers to step "c", which does not run before outcome "full" is reached: its earliest decision point is step "b"`,
				`p.yaml:13:3: warning: outcome "spare" is never reached: no step's decide lists it`,
			},
		},
		{
			name: "a script's path stays in the procedure's directory and exists",
			src: procedureWith(`steps:
  - { id: a, title: A, script: { run: ../x.sh, idempotent: true, mutates: false, destructive: false } }
  - { id: b, title: B, script: { run: /usr/bin/x.sh, idempotent: true, mutates: false, destructive: false } }
  - { id: c, title: C, script: { run: scripts/../../x.sh, idempotent: true, mutates: false, destructive: false } }
  - { id: d, title: D, script: { run: scripts/missing.sh, idempotent: true, mutates: false, destructive: false } }
  - { id: e, title: E, script: { run: ./scripts/../scripts/w.sh, idempotent: true, mutates: false, destructive: false } }
  - { id: f, title: F, script: { run: scripts, idempotent: true, mutates: false, destructive: false } }
`),
			want: []string{
				`p.yaml:6:39: error: step "a": script ../x.sh is outside the procedure's directory: a script must be in the procedure's directory or below it`,
				`p.yaml:7:39: error: step "b": script /usr/bin/x.sh must be relative to the procedure's directory`,
				`p.yaml:8:39: error: step "c": script scripts/../../x.sh is outside the procedure's directory: a script must be in the procedure's directory or below it`,
				`p.yaml:9:39: error: step "d" runs script scripts/missing.sh, which does not exist (it is relative to the procedure's directory)`,
				`p.yaml:11:39: error: step "f" runs script scripts, which is not a regular file`,
			},
		},
		{
			name: "a playwright script's path is checked without its export",
			src: procedureWith(`steps:
  - { id: a, title: A, script: { playwright: t.ts#place, idempotent: true, mutates: false, destructive: false } }
  - { id: b, title: B, script: { playwright: gone.ts#place, idempotent: true, mutates: false, destructive: false } }
  - { id: c, title: C, script: { playwright: ../t.ts#place, idempotent: true, mutates: false, destructive: false } }
`),
			want: []string{
				`p.yaml:7:46: error: step "b" runs script gone.ts, which does not exist (it is relative to the procedure's directory)`,
				`p.yaml:8:46: error: step "c": script ../t.ts is outside the procedure's directory: a script must be in the procedure's directory or below it`,
			},
		},
		{
			name: "retries need an idempotent script",
			src: procedureWith(`steps:
  - { id: a, title: A, script: { run: s.sh, retries: 2, idempotent: false, mutates: false, destructive: false } }
  - { id: b, title: B, script: { run: s.sh, retries: 2, retry_delay: 5s, idempotent: true, mutates: false, destructive: false } }
  - { id: c, title: C, script: { run: s.sh, retries: -1, idempotent: true, mutates: false, destructive: false } }
  - { id: d, title: D, script: { run: s.sh, retries: 0, retry_delay: 2, idempotent: false, mutates: false, destructive: false } }
`),
			want: []string{
				`p.yaml:6:54: error: step "a" retries a script that is not idempotent: retrying it could repeat what it did; mark it idempotent: true, or remove retries`,
				`p.yaml:8:54: error: script.retries of step "c" must be a whole number, 0 or more`,
				`p.yaml:9:70: error: script.retry_delay "2" of step "d" has no unit: use a duration such as 2s, 2m or 2h`,
			},
		},
		{
			name: "capture.files patterns are checked like any other value",
			src: procedureWith(`inputs:
  svc: { type: string }
steps:
  - id: a
    title: A
    action: { type: cli.exec, command: "true" }
    outputs: { x: $.x }
    capture: { files: ["{{os.TMP}}/{{input.svc}}/*.log", "{{input.nope}}", "{{steps.a.outputs.x}}"] }
`),
			want: []string{
				`p.yaml:12:59: error: {{input.nope}} in step "a": the input namespace has no input "nope": the procedure does not declare it`,
				`p.yaml:12:77: error: {{steps.a.outputs.x}} in step "a": a step cannot use its own outputs in the steps namespace`,
			},
		},
		{
			name: "reference errors name the namespace",
			src: procedureWith(`inputs:
  name: { type: string, default: "{{steps.a.outputs.x}}" }
steps:
  - id: a
    title: A
    action: { type: http.request, url: "{{steps.a.outputs.x}}", q: "{{steps.a.outputs}}" }
    outputs: { x: $.x }
  - id: b
    title: B
    action: { type: http.request, url: "{{steps.a.outputs.y}}", u: "{{steps.zz.outputs.y}}", v: "{{input}}", w: "{{ 1 + 2 }}" }
`),
			want: []string{
				`p.yaml:6:35: error: {{steps.a.outputs.x}} in the procedure: the steps namespace can only be used in steps and outcomes, where earlier steps have run`,
				`p.yaml:10:41: error: {{steps.a.outputs.x}} in step "a": a step cannot use its own outputs in the steps namespace`,
				`p.yaml:10:69: error: {{steps.a.outputs}} in step "a": a steps reference has the form steps.<step id>.outputs.<name>`,
				`p.yaml:14:41: error: {{steps.a.outputs.y}} in step "b": the steps namespace refers to output "y" of step "a", which the step does not declare in outputs`,
				`p.yaml:14:69: error: {{steps.zz.outputs.y}} in step "b": the steps namespace refers to step "zz", which does not exist`,
				`p.yaml:14:98: error: {{input}} in step "b": the input namespace needs a name, as in {{input.name}} (write \{{ for a literal {{)`,
				`p.yaml:14:114: error: {{ 1 + 2 }} in step "b": not a reference: use {{namespace.name}}, where the namespace is input, env, secret, os, steps (write \{{ for a literal {{)`,
			},
		},
		{
			name: "x- keys at the top level hold anchors; merge keys resolve",
			src: `version: 1
kind: procedure
id: p
title: P
x-request: &request
  type: http.request
  method: GET
x-check: &check { type: http.status, value: 200 }
steps:
  - id: a
    title: A
    action:
      <<: *request
      url: http://x
    assert: [*check]
`,
		},
		{
			name: "a merge key overridden by an explicit key, and an unknown merged key",
			src: `version: 1
kind: procedure
id: p
title: P
x-base: &base { title: Base, retries: 2 }
steps:
  - id: a
    <<: *base
    title: A
    action: { type: http.request }
`,
			want: []string{`p.yaml:5:30: error: unknown key "retries" in the step (allowed: id, title, description, action, manual, script, checkpoint, assert, decide, outputs, capture, documentation)`},
		},
		{
			name: "an action type must be a dotted lowercase name",
			src: procedureWith(`steps:
  - id: a
    title: A
    action: { type: Click }
    assert: [{ value: 3 }]
`),
			want: []string{
				`p.yaml:8:21: error: action type "Click" must be a dotted lowercase name, such as http.request`,
				`p.yaml:9:14: error: an assertion in assert of step "a" is missing type`,
			},
		},
		{
			name: "outputs are JSONPath and capture names are IDs",
			src: procedureWith(`steps:
  - id: a
    title: A
    action: { type: http.request }
    outputs: { ready_at: ready_at, broken: "$[" }
    capture: { screenshot: "My Shot", files: [a.log, ""] }
    documentation: { include: "no" }
`),
			want: []string{
				`p.yaml:9:26: error: output "ready_at" of step "a" must be a JSONPath expression starting with $, such as $.ready_at`,
				`p.yaml:9:44: error: output "broken" of step "a" is not a valid JSONPath expression: jsonpath: unexpected eof at position 3`,
				`p.yaml:10:28: error: screenshot name "My Shot" must be lowercase letters, digits, ., _ and -, starting with a letter or digit`,
				`p.yaml:10:54: error: capture.files of step "a" has an empty entry`,
				`p.yaml:11:31: error: documentation.include of step "a" must be true or false, not a string`,
			},
		},
		{
			name: "an empty outcomes block",
			src: procedureWith(`outcomes: {}
steps:
  - id: a
    title: A
    action: { type: http.request }
`),
			want: []string{
				`p.yaml:5:11: error: outcomes is empty: leave it out for the single outcome "success", or name one outcome default: true`,
			},
		},
		{
			name: "unsupported version",
			src:  "version: 2\nkind: procedure\n",
			want: []string{`p.yaml:1:10: error: unsupported version 2: this DART reads version 1`},
		},
		{
			name: "invalid YAML",
			src:  "version: 1\nkind: procedure\nsteps: [\n",
			want: []string{`p.yaml:3:1: error: invalid YAML: did not find expected node content`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{"p.yaml": tt.src}
			for _, f := range []string{"s.sh", "a.sh", "scripts/w.sh", "t.ts"} {
				files[f] = "#!/bin/sh\necho '{}'\n"
			}
			dir := writeFiles(t, files)
			_, issues := Check([]string{filepath.Join(dir, "p.yaml")})
			assert.Equal(t, tt.want, messages(dir, issues))
		})
	}
}

// The parsed procedure keeps what the engine will need.
func TestParsedProcedure(t *testing.T) {
	dir := writeFiles(t, map[string]string{"p.yaml": procedureWith(`inputs:
  name: { type: string, example: Campus }
  count: { type: integer, default: 3 }
  token: { type: secret, required: false }
defaults: { decide_timeout: 1m }
outcomes:
  done: { default: true }
  failed:
    assert: [{ type: http.status, value: 500 }]
steps:
  - id: a
    title: A
    action: { type: http.request, method: GET, url: "http://x" }
    decide: { outcomes: [failed], timeout: 5s }
    assert: [{ type: http.status, value: 200 }]
    outputs: { id: $.id }
  - id: m
    title: M
    manual: { instructions: Go., answers: { no: failed, "yes": done-ish }, mutates: false }
  - id: b
    title: B
    action: { type: http.request }
    documentation: { include: false }
`)})
	set, _ := Check([]string{dir})
	p := set.Procedure("p")
	require.NotNil(t, p)

	assert.True(t, p.Input("name").Required)
	assert.Equal(t, "Campus", p.Input("name").Example)
	assert.False(t, p.Input("count").Required, "a default makes an input optional")
	assert.Equal(t, 3, p.Input("count").Default)
	assert.False(t, p.Input("token").Required)

	assert.Equal(t, "done", p.DefaultOutcome().Name)
	assert.Equal(t, 5*time.Second, p.DecideTimeout(p.Steps[0]), "the step's own timeout")
	assert.Equal(t, time.Minute, p.DecideTimeout(p.Steps[2]), "the procedure default")
	assert.Equal(t, DefaultDecideTimeout, (&Procedure{}).DecideTimeout(nil), "the built-in default")

	a := p.Steps[0]
	assert.Equal(t, StepAction, a.Kind())
	assert.Equal(t, "http.request", a.Action.Type)
	assert.Equal(t, map[string]any{"method": "GET", "url": "http://x"}, a.Action.Params)
	assert.Equal(t, 17, a.Action.ParamPos("url").Line)
	out, ok := a.Output("id")
	assert.True(t, ok)
	assert.Equal(t, "$.id", out.Path)

	m := p.Steps[1]
	assert.Equal(t, StepManual, m.Kind())
	require.Len(t, m.Manual.Answers, 2)
	assert.Equal(t, "no", m.Manual.Answers[0].Answer, "an unquoted no is the answer \"no\", not a boolean")
	assert.Equal(t, false, *m.Manual.Mutates)
	assert.Nil(t, m.Manual.Destructive)

	assert.Equal(t, false, *p.Steps[2].Documentation.Include)
}

// A procedure without an outcomes block ends with the implicit "success".
func TestImplicitSuccess(t *testing.T) {
	dir := writeFiles(t, map[string]string{"p.yaml": procedureWith("steps:\n  - id: a\n    title: A\n    action: { type: x.y }\n")})
	set, issues := Check([]string{dir})
	require.Empty(t, issues)
	o := set.Procedure("p").DefaultOutcome()
	require.NotNil(t, o)
	assert.Equal(t, DefaultOutcomeName, o.Name)
	assert.True(t, o.Implicit)
}

const loginProcedure = `version: 1
kind: procedure
id: login
title: Sign in
inputs:
  user: { type: string }
  pass: { type: secret }
  tries: { type: integer, default: 1 }
  mode: { type: string, enum: [ui, api], default: ui }
outcomes:
  ok: { default: true }
  denied: { assert: [{ type: http.status, value: 401 }] }
steps:
  - id: a
    title: A
    action: { type: http.request }
    decide: [denied]
    assert: [{ type: http.status, value: 200 }]
`

func TestSuiteCases(t *testing.T) {
	tests := []struct {
		name  string
		suite string
		want  []string
	}{
		{
			name: "valid cases, with and without expect",
			suite: `version: 1
kind: suite
id: s
cases:
  - id: good
    procedure: login
    inputs: { user: u, pass: "{{secret.pw}}", tries: "{{env.tries}}", mode: api }
  - id: bad
    procedure: login
    inputs: { user: u, pass: wrong }
    expect: { outcome: denied }
`,
		},
		{
			name: "input values are typed and checked against the declaration",
			suite: `version: 1
kind: suite
id: s
cases:
  - id: c
    procedure: login
    inputs: { user: 12, pass: p, tries: "3", mode: cli, extra: 1 }
`,
			want: []string{
				`s.yaml:7:21: error: input "user" of case "c" must be a string (the input's type is string), not an integer`,
				`s.yaml:7:41: error: input "tries" of case "c" must be an integer (the input's type is integer), not a string`,
				`s.yaml:7:52: error: input "mode" of case "c" is not one of its enum values`,
				`s.yaml:7:57: error: case "c" gives input "extra", which procedure "login" does not declare`,
			},
		},
		{
			name: "input and steps references mean nothing in a suite",
			suite: `version: 1
kind: suite
id: s
cases:
  - id: c
    procedure: login
    inputs: { user: "{{input.user}}", pass: "{{steps.a.outputs.x}}" }
`,
			want: []string{
				`s.yaml:7:22: error: {{input.user}} in a suite: the input namespace has no meaning in a suite: give the value itself, or use env, secret or os`,
				`s.yaml:7:46: error: {{steps.a.outputs.x}} in a suite: the steps namespace has no meaning in a suite`,
			},
		},
		{
			name: "a case cannot run a suite",
			suite: `version: 1
kind: suite
id: s
cases:
  - id: c
    procedure: s
`,
			want: []string{`s.yaml:6:16: error: case "c" runs "s", which is a suite, not a procedure`},
		},
		{
			name: "a suite needs cases",
			suite: `version: 1
kind: suite
id: s
cases: []
`,
			want: []string{`s.yaml:4:8: error: cases is empty: a suite has at least one case`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"login.yaml": loginProcedure, "s.yaml": tt.suite})
			_, issues := Check([]string{dir})
			assert.Equal(t, tt.want, messages(dir, issues))
		})
	}
}

// fakeCatalog knows http.request, which needs a url, and http.status.
type fakeCatalog struct{}

func (fakeCatalog) Action(name string) (ParamCheck, bool) {
	if name != "http.request" {
		return nil, false
	}
	return func(params map[string]any) []ParamProblem {
		var out []ParamProblem
		if _, ok := params["url"]; !ok {
			out = append(out, ParamProblem{Message: "url is required"})
		}
		if m, ok := params["method"].(string); ok && m != "GET" && m != "POST" {
			out = append(out, ParamProblem{Param: "method", Message: "method must be GET or POST"})
		}
		return out
	}, true
}

func (fakeCatalog) Assertion(name string) (ParamCheck, bool) {
	return nil, name == "http.status"
}

func TestCatalog(t *testing.T) {
	src := procedureWith(`steps:
  - id: a
    title: A
    action: { type: http.request, method: PUT }
    assert: [{ type: http.status }, { type: browser.visible }]
  - id: b
    title: B
    action: { type: browser.click }
`)
	dir := writeFiles(t, map[string]string{"p.yaml": src})

	_, issues := Check([]string{dir})
	assert.Empty(t, issues, "without a catalog types are only checked for shape")

	_, issues = Check([]string{dir}, WithCatalog(fakeCatalog{}))
	assert.Equal(t, []string{
		`p.yaml:8:13: error: action http.request: url is required`,
		`p.yaml:8:35: error: action http.request: method must be GET or POST`,
		`p.yaml:9:45: warning: unknown assertion type "browser.visible": this build of DART cannot run it`,
		`p.yaml:12:21: warning: unknown action type "browser.click": this build of DART cannot run it`,
	}, messages(dir, issues))
	assert.Equal(t, 2, issues.Count(SeverityError))
	assert.Equal(t, 2, issues.Count(SeverityWarning))
}

func TestLoad(t *testing.T) {
	valid := procedureWith("steps:\n  - id: a\n    title: A\n    action: { type: x.y }\n")
	tests := []struct {
		name  string
		files map[string]string
		// paths are relative to the directory; empty means the directory
		paths []string
		want  []string
		procs int
	}{
		{
			name: "a directory skips other YAML, hidden directories and non-YAML files",
			files: map[string]string{
				"p.yaml":            valid,
				"legacy.yaml":       "suite: Legacy\nnodes: []\n",
				"deploy.yml":        "apiVersion: apps/v1\nkind: Deployment\n",
				"notes.txt":         "kind: procedure\n",
				".hidden/p.yaml":    "kind: procedure\n",
				"nested/deep/q.yml": strings.Replace(valid, "id: p", "id: q", 1),
			},
			procs: 2,
		},
		{
			name:  "an empty file in a directory is skipped with a warning",
			files: map[string]string{"p.yaml": valid, "empty.yaml": "# nothing yet\n"},
			want:  []string{"empty.yaml: warning: the file is empty; skipped"},
			procs: 1,
		},
		{
			name:  "an empty file named explicitly is an error",
			files: map[string]string{"empty.yaml": "\n"},
			paths: []string{"empty.yaml"},
			want:  []string{"empty.yaml: error: the file is empty"},
		},
		{
			name:  "a legacy suite named explicitly is an error",
			files: map[string]string{"legacy.yaml": "suite: Legacy\n"},
			paths: []string{"legacy.yaml"},
			want:  []string{"legacy.yaml: error: not a procedure or suite; legacy suites are checked with dart -c LEGACY --check"},
		},
		{
			name:  "a directory with no definitions is a warning",
			files: map[string]string{"legacy.yaml": "suite: Legacy\n"},
			want:  []string{": warning: no procedures or suites found"},
		},
		{
			name:  "a directory whose only definition has errors does not also warn",
			files: map[string]string{"v2.yaml": "version: 2\nkind: procedure\nid: p\n"},
			want:  []string{"v2.yaml:1:10: error: unsupported version 2: this DART reads version 1"},
		},
		{
			name:  "a missing path",
			paths: []string{"nope"},
			want:  []string{"nope: error: no such file or directory"},
		},
		{
			name:  "a file given twice is read once",
			files: map[string]string{"p.yaml": valid},
			paths: []string{"p.yaml", "./p.yaml", ""},
			procs: 1,
		},
		{
			name: "a definition kind with a quoted version is reported in a directory",
			files: map[string]string{
				"p.yaml":       valid,
				"quoted.yaml":  "version: \"1\"\nkind: suite\nid: s\ncases: []\n",
				"compose.yaml": "version: \"3\"\nservices: {}\n",
				"cm.yaml":      "apiVersion: v1\nkind: ConfigMap\n",
			},
			want:  []string{"quoted.yaml:1:10: error: version must be the number 1"},
			procs: 1,
		},
		{
			name:  "invalid YAML in a directory is reported",
			files: map[string]string{"bad.yaml": "kind: procedure\nsteps: [\n"},
			want:  []string{"bad.yaml:2:1: error: invalid YAML: did not find expected node content"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeFiles(t, tt.files)
			paths := []string{dir}
			if tt.paths != nil {
				paths = nil
				for _, p := range tt.paths {
					paths = append(paths, filepath.Join(dir, p))
				}
			}
			set, issues := Check(paths)
			got := messages(dir, issues)
			for i := range got {
				got[i] = strings.ReplaceAll(strings.TrimPrefix(got[i], dir), filepath.Join(dir, "legacy.yaml"), "LEGACY")
			}
			assert.Equal(t, tt.want, got)
			procs, _ := set.Count()
			assert.Equal(t, tt.procs, procs)
		})
	}
}

func TestIssues(t *testing.T) {
	issues := Issues{
		{File: "b.yaml", Pos: Position{Line: 1, Column: 1}, Severity: SeverityWarning, Message: "w"},
		{File: "a.yaml", Pos: Position{Line: 9, Column: 2}, Severity: SeverityError, Message: "late"},
		{File: "a.yaml", Pos: Position{Line: 2, Column: 5}, Severity: SeverityError, Message: "early"},
		{File: "a.yaml", Severity: SeverityError, Message: "whole file"},
	}
	issues.Sort()
	var got []string
	for _, i := range issues {
		got = append(got, i.String())
	}
	assert.Equal(t, []string{
		"a.yaml: error: whole file",
		"a.yaml:2:5: error: early",
		"a.yaml:9:2: error: late",
		"b.yaml:1:1: warning: w",
	}, got)
	assert.True(t, issues.HasErrors())
	assert.Equal(t, 3, issues.Count(SeverityError))
	assert.False(t, issues[3:].HasErrors())
}
