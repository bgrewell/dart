package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/engine/actions"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/internal/runrecord"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// checkRecord asserts the run directory holds the four record files, each
// parsing, and returns the manifest and results.
func checkRecord(t *testing.T, dir string) (*runrecord.Manifest, *engine.RunResult) {
	t.Helper()
	var m runrecord.Manifest
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &m))
	var res engine.RunResult
	data, err = os.ReadFile(filepath.Join(dir, "results.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &res))
	data, err = os.ReadFile(filepath.Join(dir, "junit.xml"))
	require.NoError(t, err)
	var junit struct{}
	require.NoError(t, xml.Unmarshal(data, &junit))
	f, err := os.Open(filepath.Join(dir, "events.jsonl"))
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	var last map[string]any
	for sc.Scan() {
		last = map[string]any{}
		require.NoError(t, json.Unmarshal(sc.Bytes(), &last), sc.Text())
	}
	require.NotNil(t, last)
	assert.Equal(t, "run.finished", last["type"])
	return &m, &res
}

func TestRunWritesARecord(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: a, title: A, action: { type: cli.exec, command: "echo a" } }
`)
	run := filepath.Join(dir, "rec")
	code, stdout, _ := runCLI(t, runTestEnv(nil), p, "--artifacts-dir", run)
	require.Equal(t, 0, code)
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	assert.Contains(t, lines[len(lines)-1], "recorded in "+run)
	m, res := checkRecord(t, run)
	assert.Equal(t, runrecord.Completed, m.Completion)
	assert.Equal(t, "passed", m.Status)
	assert.Equal(t, run, res.RunDir)
	assert.FileExists(t, filepath.Join(run, "definitions", "p.yaml"))
	_, err := os.Stat(filepath.Join(run, "files"))
	assert.True(t, os.IsNotExist(err), "no empty directories")

	run2 := filepath.Join(dir, "rec2")
	code, stdout, _ = runCLI(t, runTestEnv(nil), p, "--artifacts-dir", run2, "--format", "json")
	require.Equal(t, 0, code)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &out))
	assert.Equal(t, run2, out["run_dir"])
}

func TestRunNeedsItsRecord(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: a, title: A, action: { type: cli.exec, command: "echo first-ran" } }
`)
	blocker := writeFile(t, dir, "blocker", "")
	used := filepath.Join(dir, "used")
	require.NoError(t, os.MkdirAll(used, 0o755))
	writeFile(t, used, "old.txt", "")
	for _, d := range []string{filepath.Join(blocker, "run"), used} {
		code, stdout, stderr := runCLI(t, runTestEnv(nil), p, "--artifacts-dir", d)
		assert.Equal(t, 5, code)
		assert.NotContains(t, stdout, "first-ran")
		assert.Contains(t, stderr, "nothing ran")
	}
}

// blockingNode blocks every command until released, saying when the
// first one starts.
type blockingNode struct {
	started chan struct{}
	release chan struct{}
}

func (blockingNode) Setup() error    { return nil }
func (blockingNode) Teardown() error { return nil }
func (blockingNode) Close() error    { return nil }
func (b blockingNode) Execute(string, ...execution.ExecutionOption) (*execution.ExecutionResult, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-b.release
	return &execution.ExecutionResult{}, nil
}

// A run canceled partway, by Ctrl-C, still leaves a complete record.
func TestRunRecordOnCancel(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: a, title: A, action: { type: cli.exec, command: "sleep" } }
  - { id: b, title: B, action: { type: cli.exec, command: "echo b" } }
`)
	node := blockingNode{started: make(chan struct{}, 1), release: make(chan struct{})}
	defer close(node.release)
	env := runTestEnv(nil)
	env.nodes = map[string]ifaces.Node{actions.LocalTarget: node}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-node.started
		cancel()
	}()
	run := filepath.Join(dir, "rec")
	var out bytes.Buffer
	code := runProcedure(ctx, []string{p, "--artifacts-dir", run}, &out, io.Discard, env)
	assert.Equal(t, 5, code)
	m, res := checkRecord(t, run)
	assert.Equal(t, runrecord.Canceled, m.Completion)
	assert.Equal(t, "canceled", m.Status)
	assert.Equal(t, engine.RunCanceled, res.Status)
	assert.Equal(t, engine.StepSkipped, res.Steps[1].Status)
}

// A panic outside the steps, here in the step callback, still leaves a
// complete record, marked interrupted.
func TestRunRecordOnPanic(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: a, title: A, action: { type: cli.exec, command: "echo a" } }
  - { id: b, title: B, action: { type: cli.exec, command: "echo b" } }
`)
	env := runTestEnv(nil)
	env.stepHook = func(*engine.StepResult) { panic("boom") }
	run := filepath.Join(dir, "rec")
	code, _, stderr := runCLI(t, env, p, "--artifacts-dir", run)
	assert.Equal(t, 5, code)
	assert.Contains(t, stderr, "internal error: boom")
	m, res := checkRecord(t, run)
	assert.Equal(t, runrecord.Interrupted, m.Completion)
	assert.Equal(t, engine.RunError, res.Status)
	require.Len(t, res.Steps, 2)
	assert.Equal(t, engine.StepPassed, res.Steps[0].Status)
	assert.Equal(t, engine.StepSkipped, res.Steps[1].Status)
}

// panicNode panics when it runs a command.
type panicNode struct{ echoNode }

func (panicNode) Execute(string, ...execution.ExecutionOption) (*execution.ExecutionResult, error) {
	panic("node broke")
}

func TestRunSurvivesAPanickingNode(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: a, title: A, action: { type: cli.exec, command: "x" } }
`)
	env := runTestEnv(nil)
	env.nodes = map[string]ifaces.Node{actions.LocalTarget: panicNode{}}
	run := filepath.Join(dir, "rec")
	code, stdout, _ := runCLI(t, env, p, "--artifacts-dir", run)
	assert.Equal(t, 5, code)
	assert.Contains(t, stdout, "internal error running the command: node broke")
	_, res := checkRecord(t, run)
	assert.Equal(t, engine.RunError, res.Status)
}

func localEnv(vars map[string]string) runEnv {
	env := runTestEnv(vars)
	env.nodes = map[string]ifaces.Node{actions.LocalTarget: nodetypes.NewLocalNode(actions.LocalTarget, nil, ".")}
	return env
}

func TestRunCapturesFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "report.txt", "a report")
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - id: make
    title: Make files
    action:
      type: cli.exec
      command: 'echo one > "$DART_ARTIFACTS_DIR/one.txt" && mkdir "$DART_ARTIFACT_DIR/d" && echo two > "$DART_ARTIFACT_DIR/d/two.txt"'
    capture:
      files: ["`+filepath.Join(dir, "*.txt")+`"]
`)
	run := filepath.Join(dir, "rec")
	code, stdout, _ := runCLI(t, localEnv(nil), p, "--artifacts-dir", run)
	require.Equal(t, 0, code, stdout)
	for name, want := range map[string]string{"one.txt": "one\n", "d/two.txt": "two\n", "report.txt": "a report"} {
		data, err := os.ReadFile(filepath.Join(run, "files", "make", filepath.FromSlash(name)))
		require.NoError(t, err, name)
		assert.Equal(t, want, string(data))
	}
	m, _ := checkRecord(t, run)
	var captured []string
	for _, f := range m.Files {
		if f.Step == "make" {
			captured = append(captured, f.Path)
		}
	}
	assert.ElementsMatch(t, []string{"files/make/one.txt", "files/make/d/two.txt", "files/make/report.txt"}, captured)

	missing := writeFile(t, dir, "missing.yaml", strings.Replace(procHead, "demo.p", "demo.m", 1)+`steps:
  - id: s
    title: S
    action: { type: cli.exec, command: "true" }
    capture: { files: ["`+filepath.Join(dir, "*.nothing")+`"] }
`)
	code, stdout, _ = runCLI(t, localEnv(nil), missing, "--color", "never")
	assert.Equal(t, 1, code, "a pattern that matches nothing fails the step")
	assert.Contains(t, stdout, "✗ capture.files: expected every capture.files pattern matches a file, got no match")
	assert.Contains(t, stdout, `artifacts pattern "`+filepath.Join(dir, "*.nothing")+`" matched no files on node local`)
}

// The secret sweep: a secret used in a command, a header, a URL, a body
// and an input, and written by the command into a captured file, appears
// in no form in any file of the run record.
func TestRunRecordHoldsNoSecrets(t *testing.T) {
	const token, pw = "tok/S3CRET&x<y>", "pw S3CRET\"2"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, _ = io.WriteString(w, `{"auth": `+jsonString(r.Header.Get("Authorization"))+`, "url": `+jsonString(r.URL.String())+`, "body": `+jsonString(string(b))+`}`)
	}))
	defer srv.Close()
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`inputs:
  password: { type: secret }
steps:
  - id: cmd
    title: A command with secrets
    action:
      type: cli.exec
      command: 'printf "%s\n%s\n" "$T" "$P" > "$DART_ARTIFACTS_DIR/leak.txt"; echo "{\"t\": \"$T\"}"'
      env: { T: "{{secret.api_token}}", P: "{{input.password}}" }
    outputs: { t: $.t }
  - id: call
    title: A request with secrets
    action:
      type: http.request
      method: POST
      url: "{{env.base}}/x?key={{secret.api_token}}"
      headers: { Authorization: "Bearer {{input.password}}" }
      body: { s: "{{steps.cmd.outputs.t}}" }
    assert:
      - { type: json.contains, path: $.auth, value: "no {{secret.api_token}}" }
`)
	env := localEnv(map[string]string{"DART_SECRET_API_TOKEN": token})
	run := filepath.Join(dir, "rec")
	code, stdout, stderr := runCLI(t, env, p, "--input", "password="+pw, "--env-value", "base="+srv.URL, "--artifacts-dir", run, "-v")
	require.Equal(t, 1, code, stdout+stderr)
	checkRecord(t, run)
	assert.FileExists(t, filepath.Join(run, "files", "cmd", "leak.txt"))

	var forms []string
	for _, s := range []string{token, pw} {
		forms = append(forms, s, url.QueryEscape(s), url.PathEscape(s), strings.Trim(jsonString(s), `"`))
		b, _ := json.Marshal(s)
		forms = append(forms, strings.Trim(string(b), `"`))
	}
	files := 0
	require.NoError(t, filepath.WalkDir(run, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		for _, f := range forms {
			assert.NotContains(t, string(data), f, "%s holds a form of a secret", path)
		}
		return nil
	}))
	assert.GreaterOrEqual(t, files, 6)
	for _, f := range forms {
		assert.NotContains(t, stdout+stderr, f)
	}
}

// jsonString encodes s as JSON without HTML escaping.
func jsonString(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSpace(b.String())
}
