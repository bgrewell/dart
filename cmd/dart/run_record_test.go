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
	"runtime/debug"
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
	code, stdout, stderr := runCLI(t, runTestEnv(nil), p, "--artifacts-dir", filepath.Join(blocker, "run"))
	assert.Equal(t, 5, code, "a directory that cannot be created")
	assert.NotContains(t, stdout, "first-ran")
	assert.Contains(t, stderr, "nothing ran")

	code, stdout, stderr = runCLI(t, runTestEnv(nil), p, "--artifacts-dir", used)
	assert.Equal(t, 2, code, "a directory that is not empty")
	assert.NotContains(t, stdout, "first-ran")
	assert.Contains(t, stderr, "dart run: artifacts dir "+used+" is not empty\nnothing ran")
	entries, err := os.ReadDir(used)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "nothing is written to it")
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
func (b blockingNode) Execute(cmd string, _ ...execution.ExecutionOption) (*execution.ExecutionResult, error) {
	if actions.IsKillCommand(cmd) {
		// The blocked command is a fake one: there is nothing to kill
		return actions.EndedKillResult(cmd), nil
	}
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
      command: 'printf "%s\n%s\n" "$T" "$P" > "$DART_ARTIFACTS_DIR/leak.txt"; echo x > "$DART_ARTIFACTS_DIR/$T_SAFE.txt"; echo "{\"t\": \"$T\"}"'
      env: { T: "{{secret.api_token}}", P: "{{input.password}}", T_SAFE: "{{secret.file_token}}" }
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
	// A secret that can name a file, so the sweep covers file names
	const fileToken = "fileS3CRETname"
	env := localEnv(map[string]string{"DART_SECRET_API_TOKEN": token, "DART_SECRET_FILE_TOKEN": fileToken})
	run := filepath.Join(dir, "rec")
	code, stdout, stderr := runCLI(t, env, p, "--input", "password="+pw, "--env-value", "base="+srv.URL, "--artifacts-dir", run, "-v")
	require.Equal(t, 1, code, stdout+stderr)
	checkRecord(t, run)
	assert.FileExists(t, filepath.Join(run, "files", "cmd", "leak.txt"))

	var forms []string
	assert.FileExists(t, filepath.Join(run, "files", "cmd", "***.txt"))
	for _, s := range []string{token, pw, fileToken} {
		forms = append(forms, s, url.QueryEscape(s), url.PathEscape(s), strings.Trim(jsonString(s), `"`))
		b, _ := json.Marshal(s)
		forms = append(forms, strings.Trim(string(b), `"`))
	}
	files := 0
	require.NoError(t, filepath.WalkDir(run, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		for _, f := range forms {
			assert.NotContains(t, path, f, "a path holds a form of a secret")
		}
		if d.IsDir() {
			return nil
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

// A run that pre-flight refuses leaves a full record, marked refused.
// Usage errors and invalid definitions leave none.
func TestRefusedRunsAreRecorded(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: a, title: A, action: { type: cli.exec, command: "echo first-ran {{env.base}} {{secret.tok}}" } }
  - { id: b, title: B, action: { type: cli.exec, command: "echo b" } }
`)
	run := filepath.Join(dir, "rec")
	env := runTestEnv(map[string]string{"DART_SECRET_TOK": "tok-S3CRET"})
	code, stdout, stderr := runCLI(t, env, p, "--artifacts-dir", run)
	assert.Equal(t, 2, code)
	assert.NotContains(t, stdout, "first-ran")
	assert.Contains(t, stderr, "nothing ran; the refused run is recorded in "+run)
	m, res := checkRecord(t, run)
	assert.Equal(t, runrecord.Refused, m.Completion)
	assert.Equal(t, "error", m.Status)
	assert.Equal(t, engine.RunError, res.Status)
	assert.Contains(t, res.Error, "env.base is not set")
	assert.Equal(t, []string{"tok"}, m.Secrets)
	require.Len(t, res.Steps, 2)
	for _, s := range res.Steps {
		assert.Equal(t, engine.StepSkipped, s.Status)
	}
	assert.FileExists(t, filepath.Join(run, "definitions", "p.yaml"))
	junit, err := os.ReadFile(filepath.Join(run, "junit.xml"))
	require.NoError(t, err)
	assert.Equal(t, 2, strings.Count(string(junit), "<skipped"))
	events := readEvents(t, run)
	require.Len(t, events, 2)
	assert.Equal(t, "run.started", events[0]["type"])
	assert.Equal(t, "run.finished", events[1]["type"])
	assertNoSecret(t, run, "tok-S3CRET")

	for name, args := range map[string][]string{
		"a usage error":         {p, "--input", "noequals"},
		"an invalid definition": {writeFile(t, dir, "bad.yaml", procHead+"steps: []\n")},
	} {
		none := filepath.Join(dir, "none-"+strings.ReplaceAll(name, " ", "-"))
		code, _, _ := runCLI(t, env, append(args, "--artifacts-dir", none)...)
		assert.Equal(t, 2, code, name)
		assert.NoDirExists(t, none, name)
	}
}

// definitions/ holds the procedure and the procedures it requires, not
// everything --path loaded.
func TestRecordedDefinitions(t *testing.T) {
	dir := t.TempDir()
	proc := func(id, extra string) string {
		return "version: 1\nkind: procedure\nid: " + id + "\ntitle: T\n" + extra + "steps:\n  - { id: a, title: A, action: { type: cli.exec, command: \"true\" } }\n"
	}
	writeFile(t, dir, "main.yaml", proc("main", "requires: [base]\n"))
	writeFile(t, dir, "base.yaml", proc("base", "requires: [root]\n"))
	writeFile(t, dir, "root.yaml", proc("root", ""))
	writeFile(t, dir, "other.yaml", proc("other", ""))
	run := filepath.Join(t.TempDir(), "rec")
	code, stdout, stderr := runCLI(t, runTestEnv(nil), "main", "--path", dir, "--artifacts-dir", run)
	require.Equal(t, 0, code, stdout+stderr)
	m, _ := checkRecord(t, run)
	var ids []string
	for _, d := range m.Definitions {
		ids = append(ids, d.ID)
		assert.FileExists(t, filepath.Join(run, "definitions", filepath.FromSlash(d.Path)))
	}
	assert.Equal(t, []string{"main", "base", "root"}, ids)
}

// The checks dart-tester's kit makes of every record.
func TestRecordConsistency(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - id: a
    title: A
    action: { type: cli.exec, command: 'echo x > "$DART_ARTIFACTS_DIR/a.txt"; echo hello' }
    assert: [{ type: cli.contains, value: hello }, { type: cli.exit_code, value: 0 }]
  - id: b
    title: B
    action: { type: cli.exec, command: 'mkdir -p "$DART_ARTIFACTS_DIR/d" && echo y > "$DART_ARTIFACTS_DIR/d/b.txt"; echo bye' }
    assert: [{ type: cli.contains, value: nope }]
`)
	run := filepath.Join(dir, "rec")
	code, stdout, _ := runCLI(t, localEnv(nil), p, "--artifacts-dir", run, "--format", "json")
	require.Equal(t, 1, code)
	m, _ := checkRecord(t, run)

	// results.json is the --format json output
	results, err := os.ReadFile(filepath.Join(run, "results.json"))
	require.NoError(t, err)
	assert.JSONEq(t, stdout, string(results))

	// files/ is exactly the manifest's files under it, and nothing is
	// left behind but the manifest
	var onDisk, listed []string
	require.NoError(t, filepath.WalkDir(run, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(run, path)
		assert.False(t, strings.HasPrefix(d.Name(), "."), "a temporary file is left: %s", rel)
		if rel != "manifest.json" {
			onDisk = append(onDisk, filepath.ToSlash(rel))
		}
		return nil
	}))
	for _, f := range m.Files {
		listed = append(listed, f.Path)
	}
	assert.ElementsMatch(t, onDisk, listed)
	assert.Contains(t, listed, "files/b/d/b.txt")

	// One assertion.completed event per assertion in results.json
	var res engine.RunResult
	require.NoError(t, json.Unmarshal(results, &res))
	assertions := 0
	for _, s := range res.Steps {
		assertions += len(s.Assertions)
	}
	events := 0
	for _, e := range readEvents(t, run) {
		if e["type"] == "assertion.completed" {
			events++
		}
	}
	assert.Equal(t, 4, assertions, "three, and b's implicit exit code")
	assert.Equal(t, assertions, events)
}

// events.jsonl is written as each event happens, so it can be read while
// the run is going.
func TestEventsAreWrittenAsTheRunGoes(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: a, title: A, action: { type: cli.exec, command: "echo a" } }
  - { id: b, title: B, action: { type: cli.exec, command: "sleep" } }
`)
	node := blockingNode{started: make(chan struct{}, 1), release: make(chan struct{})}
	env := runTestEnv(nil)
	env.nodes = map[string]ifaces.Node{actions.LocalTarget: stepOneNode{node}}
	run := filepath.Join(dir, "rec")
	done := make(chan int)
	go func() {
		code := runProcedure(context.Background(), []string{p, "--artifacts-dir", run}, io.Discard, io.Discard, env)
		done <- code
	}()
	<-node.started
	var types []string
	for _, e := range readEvents(t, run) {
		types = append(types, e["type"].(string))
	}
	assert.Equal(t, []string{"run.started", "step.started", "action.completed", "assertion.completed", "step.finished", "step.started"}, types)
	close(node.release)
	assert.Equal(t, 0, <-done)
}

// stepOneNode runs echo commands at once and blocks on the rest.
type stepOneNode struct{ blockingNode }

func (s stepOneNode) Execute(cmd string, opts ...execution.ExecutionOption) (*execution.ExecutionResult, error) {
	if inner, _ := actions.UnwrapCommand(cmd); strings.Contains(inner, "echo") {
		return echoNode{}.Execute(cmd)
	}
	return s.blockingNode.Execute(cmd, opts...)
}

func readEvents(t *testing.T, run string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(run, "events.jsonl"))
	require.NoError(t, err)
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &m), line)
		out = append(out, m)
	}
	return out
}

// assertNoSecret checks that no file in the run directory holds secret,
// in its contents or its name.
func assertNoSecret(t *testing.T, run, secret string) {
	t.Helper()
	require.NoError(t, filepath.WalkDir(run, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		assert.NotContains(t, path, secret)
		if d.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.NotContains(t, string(data), secret, path)
		return nil
	}))
}

// capture.files patterns use references: os, input and secret ones are
// resolved in pre-flight, which refuses a run that lacks one.
func TestRunResolvesCapturePatterns(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "web"), 0o755))
	writeFile(t, filepath.Join(dir, "web"), "a.log", "from web")
	p := writeFile(t, dir, "p.yaml", procHead+`inputs:
  svc: { type: string }
steps:
  - id: s
    title: S
    action: { type: cli.exec, command: "true" }
    capture: { files: ["{{os.REC_TMP}}/{{input.svc}}/*.log"] }
`)
	run := filepath.Join(dir, "rec")
	code, stdout, stderr := runCLI(t, localEnv(map[string]string{"REC_TMP": dir}), p, "--input", "svc=web", "--artifacts-dir", run)
	require.Equal(t, 0, code, stdout+stderr)
	data, err := os.ReadFile(filepath.Join(run, "files", "s", "a.log"))
	require.NoError(t, err)
	assert.Equal(t, "from web", string(data))

	refused := filepath.Join(dir, "refused")
	code, stdout, stderr = runCLI(t, localEnv(nil), p, "--input", "svc=web", "--artifacts-dir", refused)
	assert.Equal(t, 2, code)
	assert.NotContains(t, stdout, "✓")
	assert.Contains(t, stderr, "os.REC_TMP is not set")
	m, _ := checkRecord(t, refused)
	assert.Equal(t, runrecord.Refused, m.Completion)
}

func TestBuildMeta(t *testing.T) {
	info := func(settings ...debug.BuildSetting) func() (*debug.BuildInfo, bool) {
		return func() (*debug.BuildInfo, bool) { return &debug.BuildInfo{Settings: settings}, true }
	}
	yes, no := true, false
	tests := []struct {
		name               string
		version, rev, date string
		read               func() (*debug.BuildInfo, bool)
		want               runrecord.Build
	}{
		{name: "stamped by ldflags", version: "v1.2.0", rev: "abc123", date: "2026-12-01",
			read: info(debug.BuildSetting{Key: "vcs.revision", Value: "zzz"}),
			want: runrecord.Build{Version: "v1.2.0", Commit: "abc123", BuildDate: "2026-12-01"}},
		{name: "unstamped, with vcs details", version: "dev", rev: "dev", date: "dev",
			read: info(debug.BuildSetting{Key: "vcs.revision", Value: "def456"}, debug.BuildSetting{Key: "vcs.modified", Value: "true"}),
			want: runrecord.Build{Version: "dev", Commit: "def456", BuildDate: "dev", Dirty: &yes}},
		{name: "unstamped, clean", version: "dev", rev: "dev", date: "dev",
			read: info(debug.BuildSetting{Key: "vcs.revision", Value: "def456"}, debug.BuildSetting{Key: "vcs.modified", Value: "false"}),
			want: runrecord.Build{Version: "dev", Commit: "def456", BuildDate: "dev", Dirty: &no}},
		{name: "unstamped, no vcs details", version: "dev", rev: "dev", date: "dev",
			read: info(),
			want: runrecord.Build{Version: "dev", Commit: "dev", BuildDate: "dev"}},
		{name: "no build info", version: "dev", rev: "dev", date: "dev",
			read: func() (*debug.BuildInfo, bool) { return nil, false },
			want: runrecord.Build{Version: "dev", Commit: "dev", BuildDate: "dev"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, buildMeta(tt.version, tt.rev, tt.date, tt.read))
		})
	}
}
