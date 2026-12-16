package actions

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bgrewell/dart/internal/procedure"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// checkIssues validates src with the built-in types and returns every
// issue's severity and message.
func checkIssues(t *testing.T, src string) []string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "p.yaml")
	require.NoError(t, os.WriteFile(path, []byte(src), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(path), "s.sh"), []byte("#!/bin/sh\necho '{}'\n"), 0o755))
	_, issues := procedure.Check([]string{path}, procedure.WithCatalog(registry(t, Options{})))
	var out []string
	for _, i := range issues {
		out = append(out, string(i.Severity)+": "+i.Message)
	}
	return out
}

// console.text reads the session its step's console action runs in; on
// any other step, and in an outcome, it must name one. A capture of a
// console session takes the whole display, so the browser-only options
// are refused. A session such a mistake leaves unused is not also warned
// about.
func TestConsoleSessionRules(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{name: "on its console step", src: consoleHead + `steps:
  - id: a
    title: A
    action: { type: console.press, session: vm, keys: ret }
    assert: [{ type: console.text, contains: "$" }]
`},
		{name: "naming its session on another step", src: consoleHead + `steps:
  - id: a
    title: A
    action: { type: cli.exec, command: "true" }
    assert: [{ type: console.text, session: vm, contains: "$" }]
`},
		{name: "without a session on another step", src: consoleHead + `steps:
  - id: a
    title: A
    action: { type: cli.exec, command: "true" }
    assert: [{ type: console.text, contains: "$" }]
`, want: []string{`error: step "a": assertion console.text needs session: the step's action runs in no console session, so name the one to read (it can name vm)`}},
		{name: "without a session on a script step", src: consoleHead + `steps:
  - id: a
    title: A
    script: { run: ./s.sh, idempotent: true, mutates: false, destructive: false }
    assert: [{ type: console.text, contains: "$" }]
`, want: []string{`error: step "a": assertion console.text needs session: the step's action runs in no console session, so name the one to read (it can name vm)`}},
		{name: "without a session in an outcome", src: consoleHead + `outcomes:
  ok: { default: true, assert: [{ type: console.text, contains: "$" }] }
steps:
  - { id: a, title: A, action: { type: console.press, session: vm, keys: ret } }
`, want: []string{`error: outcome "ok": assertion console.text needs session: an outcome runs in no console session, so name the one to read (it can name vm)`}},
		{name: "naming its session in an outcome", src: consoleHead + `outcomes:
  ok: { default: true, assert: [{ type: console.text, session: vm, contains: "$" }] }
steps:
  - { id: a, title: A, action: { type: cli.exec, command: "true" } }
`},
		{name: "a console action without a session: no unused warning", src: consoleHead + `steps:
  - { id: a, title: A, action: { type: console.press, keys: ret } }
`, want: []string{`error: action console.press: missing parameter session (string)`}},
		{name: "an unused session is still warned about", src: consoleHead + `steps:
  - { id: a, title: A, action: { type: cli.exec, command: "true" } }
`, want: []string{`warning: session "vm" is declared but no step uses it`}},
		{name: "full_page and target of a console screenshot", src: consoleHead + `steps:
  - id: a
    title: A
    action: { type: console.press, session: vm, keys: ret }
    capture: { screenshot: { name: a, target: { text: x } } }
  - id: b
    title: B
    action: { type: cli.exec, command: "true" }
    capture: { screenshot: { name: b, session: vm, full_page: true } }
`, want: []string{
			`error: capture.screenshot of step "a": target is for a browser page; a console session's screenshot is always its whole display`,
			`error: capture.screenshot of step "b": full_page is for a browser page; a console session's screenshot is always its whole display`,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := checkIssues(t, tt.src)
			assert.ElementsMatch(t, tt.want, got)
		})
	}
}
