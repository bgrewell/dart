package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/engine/actions"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// echoNode prints each command it is given, to stdout and stderr, and
// exits with 0, or 1 when the command contains "FAIL".
type echoNode struct{}

func (echoNode) Setup() error    { return nil }
func (echoNode) Teardown() error { return nil }
func (echoNode) Close() error    { return nil }
func (echoNode) Execute(cmd string, _ ...execution.ExecutionOption) (*execution.ExecutionResult, error) {
	if actions.IsKillCommand(cmd) {
		return actions.EndedKillResult(cmd), nil
	}
	cmd, _ = actions.UnwrapCommand(cmd)
	// Echo the step's own command, without the artifacts prefix
	if _, rest, ok := strings.Cut(cmd, "export "+actions.AliasEnvVar+"; "); ok {
		cmd = rest
	}
	code := 0
	if strings.Contains(cmd, "FAIL") {
		code = 1
	}
	return &execution.ExecutionResult{ExitCode: code, Stdout: strings.NewReader("ran: " + cmd), Stderr: strings.NewReader("err: " + cmd)}, nil
}

func runTestEnv(env map[string]string) runEnv {
	return runEnv{
		lookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok },
		nodes:     map[string]ifaces.Node{actions.LocalTarget: echoNode{}},
	}
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

// runCLI runs dart run with args, writing its record to a new temporary
// directory unless args name one.
func runCLI(t *testing.T, env runEnv, args ...string) (int, string, string) {
	t.Helper()
	if !slices.Contains(args, "--artifacts-dir") && !slices.Contains(args, "-h") {
		args = append(args, "--artifacts-dir", filepath.Join(t.TempDir(), "run"))
	}
	var out, errOut bytes.Buffer
	code := runProcedure(context.Background(), args, &out, &errOut, env)
	return code, out.String(), errOut.String()
}

const procHead = "version: 1\nkind: procedure\nid: demo.p\ntitle: Demo\n"

func TestRunProcedure(t *testing.T) {
	dir := t.TempDir()
	passing := writeFile(t, dir, "pass.yaml", procHead+`inputs:
  who: { type: string, default: world }
steps:
  - id: hello
    title: Say hello
    action: { type: cli.exec, command: "echo hello {{input.who}}" }
    assert:
      - { type: cli.contains, value: "hello {{input.who}}" }
`)
	failing := writeFile(t, dir, "fail.yaml", procHead+`steps:
  - id: one
    title: One
    action: { type: cli.exec, command: "echo one" }
    assert:
      - { type: cli.contains, value: "two" }
  - id: two
    title: Two
    action: { type: cli.exec, command: "echo two" }
`)
	implicitFail := writeFile(t, dir, "implicit.yaml", procHead+`steps:
  - id: one
    title: One
    action: { type: cli.exec, command: "FAIL" }
`)
	invalid := writeFile(t, dir, "invalid.yaml", procHead+`steps:
  - id: one
    title: One
    action: { type: browser.click }
`)
	sub := filepath.Join(dir, "sub")
	require.NoError(t, os.Mkdir(sub, 0o700))
	writeFile(t, sub, "byid.yaml", strings.Replace(procHead, "demo.p", "demo.byid", 1)+`steps:
  - { id: a, title: A, action: { type: cli.exec, command: "true" } }
`)
	writeFile(t, sub, "broken.yaml", "version: 1\nkind: procedure\nid: other\n")

	tests := []struct {
		name   string
		args   []string
		code   int
		stdout []string
		stderr string
	}{
		{name: "passes", args: []string{passing, "--color", "never"}, code: 0,
			stdout: []string{"demo.p Demo", "✓ hello  Say hello", "✓ cli.contains", "passed in", "1 passed; outcome success"}},
		{name: "an input", args: []string{passing, "--input", "who=Ada"}, code: 0, stdout: []string{"passed"}},
		{name: "fails and skips", args: []string{failing}, code: 1,
			stdout: []string{"✗ one  One", `✗ cli.contains: expected output containing "two", got ran: echo one`, "- two  Two", "skipped", "failed in", "1 failed, 1 skipped"}},
		{name: "the implicit assertion is labelled the same when it fails", args: []string{implicitFail, "--color", "never"}, code: 1,
			stdout: []string{"✗ cli.exit_code (implicit, exit code 0): expected exit code 0, got exit code 1"}},
		{name: "and when it passes", args: []string{passing, "--color", "never"}, code: 0,
			stdout: []string{"✓ cli.exit_code (implicit, exit code 0)\n"}},
		{name: "verbose shows output", args: []string{failing, "-v"}, code: 1, stdout: []string{"stdout:", "ran: echo one", "stderr:", "err: echo one"}},
		{name: "an invalid definition", args: []string{invalid}, code: 2,
			stdout: []string{"invalid.yaml:8:21: error: action type browser.click is not available in this build", "the procedure is not valid; nothing ran"}},
		{name: "by id, ignoring other files", args: []string{"demo.byid", "--path", sub}, code: 0, stdout: []string{"✓ a  A"}},
		{name: "an unknown id", args: []string{"nope", "--path", sub}, code: 2, stderr: `no procedure with id "nope"`},
		{name: "a missing file", args: []string{"nope.yaml"}, code: 2, stderr: "nope.yaml: no such file"},
		{name: "an undeclared input", args: []string{passing, "--input", "x=1"}, code: 2, stderr: `input "x" is not declared by procedure demo.p`},
		{name: "a bad flag value", args: []string{passing, "--input", "noequals"}, code: 2, stderr: "--input takes name=value"},
		{name: "no procedure", args: []string{}, code: 2, stderr: "no procedure given"},
		{name: "two procedures", args: []string{passing, failing}, code: 2, stderr: "one procedure at a time"},
		{name: "a bad format", args: []string{passing, "--format", "xml"}, code: 2, stderr: `unknown format "xml"`},
		{name: "help", args: []string{"-h"}, code: 0, stdout: []string{"Usage: dart run"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runCLI(t, runTestEnv(nil), tt.args...)
			assert.Equal(t, tt.code, code, "stdout:\n%s\nstderr:\n%s", stdout, stderr)
			for _, s := range tt.stdout {
				assert.Contains(t, stdout, s)
			}
			if tt.stderr != "" {
				assert.Contains(t, stderr, tt.stderr)
			}
		})
	}
}

func TestRunProcedureJSON(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - id: a
    title: A
    action: { type: cli.exec, command: "echo a" }
`)
	code, stdout, _ := runCLI(t, runTestEnv(nil), p, "--format", "json")
	require.Equal(t, 0, code)
	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &res))
	assert.Equal(t, "passed", res["status"])
	assert.Equal(t, "success", res["outcome"])
	assert.Equal(t, "demo.p", res["procedure"])
	steps := res["steps"].([]any)
	require.Len(t, steps, 1)
	step := steps[0].(map[string]any)
	assert.Equal(t, "a", step["id"])
	assert.Equal(t, "cli.exec", step["action"].(map[string]any)["type"])

	invalid := writeFile(t, dir, "bad.yaml", procHead+"steps: []\n")
	code, stdout, _ = runCLI(t, runTestEnv(nil), invalid, "--format", "json")
	assert.Equal(t, 2, code)
	require.NoError(t, json.Unmarshal([]byte(stdout), &res))
	assert.Equal(t, false, res["valid"])
}

// A secret used in a command, a header and a URL never appears in any
// output, whether the run passes, fails or errors.
func TestRunRedactsSecrets(t *testing.T) {
	const token, pw, fileSecret = "tok-SECRET-1", "pw-SECRET-2", "file-SECRET-3"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Echo everything back, so the secret is in the response too
		b, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"auth": "`+r.Header.Get("Authorization")+`", "url": "`+r.URL.String()+`", "body": `+string(b)+`}`)
	}))
	defer srv.Close()
	dir := t.TempDir()
	secrets := writeFile(t, dir, "secrets.yaml", "from_file: "+fileSecret+"\n")
	p := writeFile(t, dir, "p.yaml", procHead+`inputs:
  password: { type: secret }
steps:
  - id: cmd
    title: A command with secrets
    action:
      type: cli.exec
      command: "login {{secret.api_token}} {{input.password}} {{secret.from_file}}"
    assert:
      - { type: cli.contains, value: "{{secret.api_token}}" }
    outputs: {}
  - id: call
    title: A request with secrets
    action:
      type: http.request
      method: POST
      url: "{{env.base}}/x?key={{secret.api_token}}"
      headers: { Authorization: "Bearer {{input.password}}" }
      body: { s: "{{secret.from_file}}" }
    assert:
      - { type: json.contains, path: $.auth, value: "nope {{secret.api_token}}" }
  - id: fails
    title: Fails with a secret in the command
    action: { type: cli.exec, command: "FAIL {{secret.api_token}}" }
`)
	env := runTestEnv(map[string]string{"DART_SECRET_API_TOKEN": token})
	for _, format := range []string{"text", "json"} {
		for _, verbose := range []bool{false, true} {
			args := []string{p, "--format", format, "--secrets", secrets, "--input", "password=" + pw, "--env-value", "base=" + srv.URL}
			if verbose {
				args = append(args, "-v")
			}
			code, stdout, stderr := runCLI(t, env, args...)
			assert.Equal(t, 1, code, stdout)
			all := stdout + stderr
			for _, s := range []string{token, pw, fileSecret} {
				assert.NotContains(t, all, s, "format %s, verbose %v", format, verbose)
			}
			assert.Contains(t, all, "***")
		}
	}

	// A step that errors carries the secret in its error message
	errProc := writeFile(t, dir, "err.yaml", procHead+`steps:
  - id: call
    title: Unreachable
    action: { type: http.request, url: "http://127.0.0.1:1/{{secret.api_token}}" }
`)
	for _, format := range []string{"text", "json"} {
		code, stdout, stderr := runCLI(t, env, errProc, "--format", format)
		assert.Equal(t, 5, code)
		assert.NotContains(t, stdout+stderr, token)
		assert.Contains(t, stdout, "***")
	}
}

// Every input, env, secret and os reference resolves before any step
// runs; anything that cannot exits 2 with nothing run.
func TestRunPreflight(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`inputs:
  n: { type: integer, default: 1 }
steps:
  - id: first
    title: First
    action: { type: cli.exec, command: "echo first-ran {{os.EMPTY}}" }
  - id: second
    title: Second
    action: { type: http.request, url: "{{env.base}}/{{secret.tok}}" }
`)
	broken := writeFile(t, dir, "broken.yaml", "tok: [unclosed\n")
	env := runTestEnv(map[string]string{"EMPTY": "", "DART_SECRET_TOK": "tok-SECRET"})
	tests := []struct {
		name   string
		args   []string
		code   int
		stderr []string
	}{
		{name: "an unset env value", args: []string{p}, code: 2, stderr: []string{"env.base is not set", "nothing ran"}},
		{name: "a missing secrets file", args: []string{p, "--env-value", "base=http://x", "--secrets", filepath.Join(dir, "none.yaml")}, code: 2, stderr: []string{"none.yaml"}},
		{name: "a broken secrets file", args: []string{p, "--env-value", "base=http://x", "--secrets", broken}, code: 2, stderr: []string{"broken.yaml"}},
		{name: "the same input twice", args: []string{p, "--input", "n=1", "--input", "n=2"}, code: 2, stderr: []string{"--input n is given twice"}},
		{name: "the same env value twice", args: []string{p, "--env-value", "base=a", "--env-value", "base=b"}, code: 2, stderr: []string{"--env-value base is given twice"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runCLI(t, env, tt.args...)
			assert.Equal(t, tt.code, code, stdout+stderr)
			assert.NotContains(t, stdout, "first-ran", "no step runs")
			for _, s := range tt.stderr {
				assert.Contains(t, stderr, s)
			}
		})
	}
}

// A cli.exec target with no node is refused before anything runs,
// whether or not the target is a reference. Targets in outcomes' then:
// steps are covered by the engine's pre-flight test, as dart run refuses
// those outcomes until Phase 1 PR 5.
func TestRunRefusesUndefinedTargets(t *testing.T) {
	dir := t.TempDir()
	static := writeFile(t, dir, "static.yaml", procHead+`steps:
  - id: one
    title: One
    action: { type: cli.exec, command: "echo first-ran" }
  - id: two
    title: Two
    action: { type: cli.exec, command: "x", target: control-plane }
`)
	templated := writeFile(t, dir, "templated.yaml", procHead+`inputs:
  node: { type: string }
  who: { type: string }
steps:
  - id: one
    title: One
    action: { type: cli.exec, command: "echo first-ran {{env.missing}}" }
    outputs: { x: $.x }
  - id: two
    title: Two
    action: { type: cli.exec, command: "x", target: "{{input.node}}" }
  - id: three
    title: Three
    action: { type: cli.exec, command: "x {{input.who}}", target: "{{steps.one.outputs.x}}" }
`)
	tests := []struct {
		name   string
		args   []string
		stderr []string
	}{
		{name: "a static target", args: []string{static}, stderr: []string{`step "two": node control-plane is not defined: the run has no environment; pass --env with one that defines it`}},
		{name: "a target from an input, in one report with the other problems", args: []string{templated, "--input", "node=db"},
			stderr: []string{"input who is required", "env.missing is not set", `step "two": node db is not defined`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runCLI(t, runTestEnv(nil), tt.args...)
			assert.Equal(t, 2, code, stdout+stderr)
			assert.NotContains(t, stdout, "first-ran")
			assert.Contains(t, stderr, "nothing ran")
			for _, s := range tt.stderr {
				assert.Contains(t, stderr, s)
			}
		})
	}
}

// Go's URL errors echo the URL, so a secret in a URL appears
// percent-encoded; it must be redacted in that form too.
func TestRunRedactsEncodedSecrets(t *testing.T) {
	const secret = "a b/c@d"
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - id: call
    title: Call
    action: { type: http.request, url: "http://127.0.0.1:1/x?k={{secret.tok}}&p={{secret.tok}}" }
`)
	env := runTestEnv(map[string]string{"DART_SECRET_TOK": secret})
	for _, format := range []string{"text", "json"} {
		code, stdout, stderr := runCLI(t, env, p, "--format", format)
		assert.Equal(t, 5, code)
		for _, form := range []string{secret, "a+b%2Fc%40d", "a%20b%2Fc@d", "a%20b/c@d", "b/c@d"} {
			assert.NotContains(t, stdout+stderr, form, format)
		}
	}
}

func TestRunExitCodes(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - id: a
    title: A
    action: { type: http.request, url: "http://127.0.0.1:1/" }
`)
	code, stdout, _ := runCLI(t, runTestEnv(nil), p)
	assert.Equal(t, 5, code)
	assert.Contains(t, stdout, "! a  A")
	assert.Contains(t, stdout, "connection refused")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	assert.Equal(t, 5, runProcedure(ctx, []string{p, "--artifacts-dir", filepath.Join(t.TempDir(), "run")}, &out, io.Discard, runTestEnv(nil)))
	assert.Contains(t, out.String(), "canceled")
}
