package runrecord

import (
	"bufio"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/procedure"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func clock() func() time.Time {
	t := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	return func() time.Time {
		t = t.Add(1500 * time.Microsecond)
		return t
	}
}

func newRecorder(t *testing.T, red *engine.Redactor, warn *bytes.Buffer) (*Recorder, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "run")
	r, err := New(dir, Options{RunID: "run-1", Procedure: "demo.p", Redactor: red, Now: clock(), Warn: warn,
		Git: func(string) *Git { return &Git{Commit: "abc123", Dirty: true, Path: "procs/p.yaml"} }})
	require.NoError(t, err)
	return r, dir
}

func readLines(t *testing.T, p string) []map[string]any {
	t.Helper()
	f, err := os.Open(p)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m map[string]any
		require.NoError(t, json.Unmarshal(sc.Bytes(), &m), sc.Text())
		out = append(out, m)
	}
	return out
}

func TestNewRefusesAUsedDirectory(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "x"), nil, 0o600))
	_, err := New(dir, Options{})
	assert.ErrorIs(t, err, ErrNotEmpty)
	assert.ErrorContains(t, err, "artifacts dir "+dir+" is not empty")

	blocker := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	_, err = New(filepath.Join(blocker, "run"), Options{})
	assert.ErrorContains(t, err, "cannot create the run directory")

	empty := t.TempDir()
	_, err = New(empty, Options{})
	assert.NoError(t, err, "an empty directory is fine")
}

func TestEvents(t *testing.T) {
	red := &engine.Redactor{}
	red.Add("s3cr3t")
	r, dir := newRecorder(t, red, nil)
	i, d := 0, int64(12)
	r.Event(engine.Event{Type: engine.EventRunStarted, Status: "running"})
	r.Event(engine.Event{Type: engine.EventStepStarted, Step: "a", Message: "Use s3cr3t"})
	_, err := r.StepFiles("a").AddFile("out.txt", strings.NewReader("hi"))
	require.NoError(t, err)
	r.Event(engine.Event{Type: engine.EventActionCompleted, Step: "a", Action: "cli.exec", Status: "passed", DurationMS: &d})
	r.Event(engine.Event{Type: engine.EventAssertionCompleted, Step: "a", Assertion: "cli.contains", Index: &i, Status: "failed", Message: "got s3cr3t"})
	r.Event(engine.Event{Type: engine.EventOutputExtracted, Step: "a", Output: "tok", Value: map[string]any{"k": "s3cr3t"}, HasValue: true})
	r.Event(engine.Event{Type: engine.EventOutputExtracted, Step: "a", Output: "big"})
	require.NoError(t, r.Finish(&engine.RunResult{RunID: "run-1", Steps: []*engine.StepResult{}}, Completed, Meta{}))
	r.Event(engine.Event{Type: engine.EventRunFinished}) // after Finish: dropped

	lines := readLines(t, filepath.Join(dir, EventsFile))
	require.Len(t, lines, 6)
	for n, l := range lines {
		assert.Equal(t, float64(1), l["schema_version"])
		assert.Equal(t, "run-1", l["run_id"])
		assert.Equal(t, "demo.p", l["procedure"])
		assert.Equal(t, float64(n+1), l["seq"])
		_, err := time.Parse(time.RFC3339Nano, l["time"].(string))
		assert.NoError(t, err)
		assert.NotNil(t, l["artifacts"])
	}
	assert.Equal(t, "Use ***", lines[1]["message"])
	assert.Equal(t, []any{"files/a/out.txt"}, lines[2]["artifacts"])
	assert.Equal(t, float64(12), lines[2]["duration_ms"])
	assert.Equal(t, float64(0), lines[3]["index"], "index 0 is kept")
	assert.Equal(t, "got ***", lines[3]["message"])
	assert.Equal(t, map[string]any{"k": "***"}, lines[4]["value"])
	_, hasValue := lines[5]["value"]
	assert.False(t, hasValue)
}

func TestCapturedFiles(t *testing.T) {
	red := &engine.Redactor{}
	red.Add("p@ss/word")
	var warn bytes.Buffer
	r, dir := newRecorder(t, red, &warn)
	sink := r.StepFiles("s")

	_, err := sink.AddFile("logs/a.txt", strings.NewReader("x p@ss/word y p%40ss%2Fword"))
	require.NoError(t, err)
	_, err = sink.AddFile("b.bin", bytes.NewReader([]byte{0, 1, 'p', '@'}))
	require.NoError(t, err)
	_, err = sink.AddFile("logs/a.txt", strings.NewReader("again"))
	assert.ErrorIs(t, err, artifacts.ErrExists)
	for _, bad := range []string{"../x", "/etc/passwd", ""} {
		_, err = sink.AddFile(bad, strings.NewReader("x"))
		assert.Error(t, err, bad)
	}

	data, err := os.ReadFile(filepath.Join(dir, "files", "s", "logs", "a.txt"))
	require.NoError(t, err)
	assert.Equal(t, "x *** y ***", string(data))
	assert.Equal(t, "warning: files/s/b.bin is binary, so any secrets in it were not redacted\n", warn.String())

	require.NoError(t, r.Finish(&engine.RunResult{Steps: []*engine.StepResult{}}, Completed, Meta{}))
	m := readManifest(t, dir)
	byPath := map[string]File{}
	for _, f := range m.Files {
		byPath[f.Path] = f
	}
	assert.Equal(t, SensitivityRedacted, byPath["files/s/logs/a.txt"].Sensitivity)
	assert.Equal(t, "s", byPath["files/s/logs/a.txt"].Step)
	assert.Equal(t, SensitivityUnredactedBinary, byPath["files/s/b.bin"].Sensitivity)
	assert.Equal(t, int64(len("x *** y ***")), byPath["files/s/logs/a.txt"].Size)
}

func TestCapturedFileNamesAreRedacted(t *testing.T) {
	red := &engine.Redactor{}
	red.Add("s3cr3t")
	var warn bytes.Buffer
	r, dir := newRecorder(t, red, &warn)
	_, err := r.StepFiles("s").AddFile("dump-s3cr3t/s3cr3t.txt", strings.NewReader("x"))
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(dir, "files", "s", "dump-***", "***.txt"))
	assert.Contains(t, warn.String(), "had a secret in its name; it is stored as files/s/dump-***/***.txt")
	require.NoError(t, r.Finish(&engine.RunResult{Steps: []*engine.StepResult{}}, Completed, Meta{}))
	data, err := os.ReadFile(filepath.Join(dir, artifacts.ManifestFile))
	require.NoError(t, err)
	assert.NotContains(t, string(data), "s3cr3t")
	assert.Contains(t, string(data), "files/s/dump-***/***.txt")
}

func TestCopyRedacted(t *testing.T) {
	red := &engine.Redactor{}
	red.Add("key")
	big := strings.Repeat("a", 3*sniffSize)
	// A three-byte rune cut by the sniff window
	cut := strings.Repeat("a", sniffSize-1) + "€ key"
	tests := []struct {
		name      string
		in        string
		want      string
		sensitive string
	}{
		{name: "short text", in: "a key", want: "a ***", sensitive: SensitivityRedacted},
		{name: "long text", in: big + "key", want: big + "***", sensitive: SensitivityRedacted},
		{name: "a rune across the sniff window", in: cut, want: strings.Repeat("a", sniffSize-1) + "€ ***", sensitive: SensitivityRedacted},
		{name: "binary at the start", in: "\x00key", want: "\x00key", sensitive: SensitivityUnredactedBinary},
		{name: "binary after the sniff window", in: big + "\x00key", want: big + "\x00key", sensitive: SensitivityUnredactedBinary},
		{name: "invalid UTF-8", in: "\xff\xfekey", want: "\xff\xfekey", sensitive: SensitivityUnredactedBinary},
		{name: "empty", in: "", want: "", sensitive: SensitivityRedacted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			sensitivity, _, err := copyRedacted(&out, strings.NewReader(tt.in), red)
			require.NoError(t, err)
			assert.Equal(t, tt.sensitive, sensitivity)
			assert.Equal(t, tt.want, out.String())
		})
	}
}

func TestBinaryFilesWarnOnlyWhenThereAreSecrets(t *testing.T) {
	var warn bytes.Buffer
	r, _ := newRecorder(t, &engine.Redactor{}, &warn)
	_, err := r.StepFiles("s").AddFile("b.bin", bytes.NewReader([]byte{0, 1}))
	require.NoError(t, err)
	assert.Empty(t, warn.String())
}

func readManifest(t *testing.T, dir string) *Manifest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, artifacts.ManifestFile))
	require.NoError(t, err)
	var m Manifest
	require.NoError(t, json.Unmarshal(data, &m))
	return &m
}

func TestFinish(t *testing.T) {
	red := &engine.Redactor{}
	red.Add("hunter2")
	r, dir := newRecorder(t, red, nil)

	src := filepath.Join(t.TempDir(), "p.yaml")
	require.NoError(t, os.WriteFile(src, []byte("version: 1\nkind: procedure\nid: demo.p\ntitle: P\nsteps: []\n# hunter2\n"), 0o600))
	doc := &procedure.Document{Path: src, Kind: procedure.KindProcedure, Procedure: &procedure.Procedure{ID: "demo.p"}}
	require.NoError(t, r.AddDefinition(doc))
	require.NoError(t, r.AddDefinition(doc), "a second copy is skipped")

	res := &engine.RunResult{RunID: "run-1", Procedure: "demo.p", Status: engine.RunPassed, Outcome: "success",
		Started: time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC), Ended: time.Date(2026, 12, 14, 10, 0, 1, 0, time.UTC),
		Steps: []*engine.StepResult{{ID: "a", Title: "A", Status: engine.StepPassed}}}
	meta := Meta{
		Build:        Build{Version: "v1.2.3", Commit: "abc", BuildDate: "2026.12.14"},
		Inputs:       map[string]any{"name": "x", "pw": "hunter2", "n": int64(3)},
		SecretInputs: []string{"pw"},
		EnvValues:    map[string]string{"url": "http://h/hunter2"},
		Secrets:      []string{"api_token"},
	}
	require.NoError(t, r.Finish(res, Completed, meta))
	require.NoError(t, r.Finish(res, Canceled, meta), "a second Finish does nothing")
	assert.Equal(t, dir, res.RunDir)

	m := readManifest(t, dir)
	assert.Equal(t, 2, m.ManifestVersion)
	assert.Equal(t, "run-1", m.RunID)
	assert.Equal(t, "passed", m.Status)
	assert.Equal(t, "success", m.Outcome)
	assert.Equal(t, Completed, m.Completion)
	assert.Equal(t, meta.Build, m.DART)
	assert.NotEmpty(t, m.Host.OS)
	assert.Equal(t, map[string]any{"name": "x", "pw": "***", "n": float64(3)}, m.Inputs)
	assert.Equal(t, map[string]any{"url": "http://h/***"}, m.EnvValues)
	assert.Equal(t, []string{"api_token"}, m.Secrets)
	require.Len(t, m.Definitions, 1)
	assert.Equal(t, Definition{Path: "procs/p.yaml", ID: "demo.p", Kind: "procedure", SHA256: m.Definitions[0].SHA256,
		Git: &Git{Commit: "abc123", Dirty: true, Path: "procs/p.yaml"}}, m.Definitions[0])
	assert.Len(t, m.Definitions[0].SHA256, 64)

	var paths []string
	for _, f := range m.Files {
		paths = append(paths, f.Path)
		assert.Len(t, f.SHA256, 64, f.Path)
		assert.NotEmpty(t, f.MediaType, f.Path)
	}
	assert.Equal(t, []string{"definitions/procs/p.yaml", "events.jsonl", "junit.xml", "results.json"}, paths)

	copied, err := os.ReadFile(filepath.Join(dir, "definitions", "procs", "p.yaml"))
	require.NoError(t, err)
	assert.Contains(t, string(copied), "# ***")

	var back engine.RunResult
	data, err := os.ReadFile(filepath.Join(dir, ResultsFile))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &back))
	assert.Equal(t, dir, back.RunDir)
	assert.Equal(t, engine.RunPassed, back.Status)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, strings.HasPrefix(e.Name(), "."), "no temporary files are left: %s", e.Name())
	}
}

func TestRecordPath(t *testing.T) {
	assert.Equal(t, "repo/p.yaml", recordPath("/x/p.yaml", &Git{Path: "repo/p.yaml"}))
	assert.Equal(t, "procs/p.yaml", recordPath("procs/./p.yaml", nil))
	assert.Equal(t, "p.yaml", recordPath("../elsewhere/p.yaml", nil))
	assert.Equal(t, "p.yaml", recordPath("/abs/p.yaml", nil))
}

func TestReadGit(t *testing.T) {
	// This file is in the DART repository when tests run from a checkout
	g := ReadGit("record_test.go")
	if g == nil {
		t.Skip("not in a git checkout")
	}
	assert.Equal(t, "internal/runrecord/record_test.go", g.Path)
	assert.Len(t, g.Commit, 40)
	assert.Nil(t, ReadGit(filepath.Join(t.TempDir(), "p.yaml")), "outside a repository")
}

// Dirty means a tracked file has changed: untracked files, such as the
// run's own record, do not count.
func TestReadGitDirty(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	tests := []struct {
		name   string
		change func(t *testing.T, repo string)
		dirty  bool
	}{
		{name: "clean", change: func(*testing.T, string) {}},
		{name: "an untracked file and a run record", dirty: false, change: func(t *testing.T, repo string) {
			writeTestFile(t, filepath.Join(repo, "notes.txt"), "x")
			writeTestFile(t, filepath.Join(repo, "dart-artifacts", "run-1", "manifest.json"), "{}")
		}},
		{name: "a modified tracked file", dirty: true, change: func(t *testing.T, repo string) {
			writeTestFile(t, filepath.Join(repo, "other.yaml"), "changed")
		}},
		{name: "a staged new file", dirty: true, change: func(t *testing.T, repo string) {
			writeTestFile(t, filepath.Join(repo, "new.yaml"), "x")
			runGit(t, repo, "add", "new.yaml")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := t.TempDir()
			runGit(t, repo, "init", "-q")
			writeTestFile(t, filepath.Join(repo, "procs", "p.yaml"), "p")
			writeTestFile(t, filepath.Join(repo, "other.yaml"), "o")
			runGit(t, repo, "add", ".")
			runGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "init")
			tt.change(t, repo)
			g := ReadGit(filepath.Join(repo, "procs", "p.yaml"))
			require.NotNil(t, g)
			assert.Equal(t, tt.dirty, g.Dirty)
			assert.Equal(t, "procs/p.yaml", g.Path)
		})
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

func TestRenderJUnit(t *testing.T) {
	res := &engine.RunResult{Procedure: "demo.p", DurationMS: 1500, Started: time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC),
		Steps: []*engine.StepResult{
			{ID: "a", Title: "A", Status: engine.StepPassed, DurationMS: 250},
			{ID: "b", Title: "B \x1b[31m", Status: engine.StepFailed, Assertions: []*engine.AssertionResult{
				{Type: "cli.exit_code", Implicit: true, Status: engine.StepPassed},
				{Type: "cli.contains", Status: engine.StepFailed, Expected: `output containing "x"`, Actual: "y", Message: "more"},
				{Type: "http.status", Status: engine.StepFailed, Expected: "status 200", Actual: "status 500"},
			}},
			{ID: "c", Title: "C", Status: engine.StepError, Error: "connection refused\ndetail"},
			{ID: "d", Title: "D", Status: engine.StepSkipped},
		}}
	data, err := RenderJUnit(res)
	require.NoError(t, err)
	var suite junitTestsuite
	require.NoError(t, xml.Unmarshal(data, &suite))
	assert.Equal(t, "demo.p", suite.Name)
	assert.Equal(t, []int{4, 1, 1, 1}, []int{suite.Tests, suite.Failures, suite.Errors, suite.Skipped})
	assert.Equal(t, "1.500", suite.Time)
	assert.Equal(t, "2026-12-14T10:00:00Z", suite.Timestamp)
	tc := suite.Testcases
	assert.Equal(t, "a: A", tc[0].Name)
	assert.Equal(t, "demo.p", tc[0].Classname)
	assert.Equal(t, "0.250", tc[0].Time)
	assert.Nil(t, tc[0].Failure)
	assert.Equal(t, "b: B [31m", tc[1].Name, "control characters are dropped")
	require.NotNil(t, tc[1].Failure)
	assert.Equal(t, "checks failed", tc[1].Failure.Message)
	assert.Equal(t, "cli.contains: expected output containing \"x\", got y\n  more\nhttp.status: expected status 200, got status 500", tc[1].Failure.Body)
	require.NotNil(t, tc[2].Error)
	assert.Equal(t, "connection refused", tc[2].Error.Message)
	assert.Equal(t, "connection refused\ndetail", tc[2].Error.Body)
	require.NotNil(t, tc[3].Skipped)
}

// then: steps are named by their outcome, an unclassified step is an
// error, and the default outcome's final check is a testcase of its own.
func TestRenderJUnitOutcomes(t *testing.T) {
	res := &engine.RunResult{Procedure: "demo.p", Outcome: "full",
		Steps: []*engine.StepResult{
			{ID: "a", Title: "A", Status: engine.StepPassed},
			{ID: "b", Title: "B", Status: engine.StepSkipped},
			{ID: "t", Title: "T", Outcome: "full", Status: engine.StepPassed},
		}}
	data, err := RenderJUnit(res)
	require.NoError(t, err)
	var suite junitTestsuite
	require.NoError(t, xml.Unmarshal(data, &suite))
	assert.Equal(t, "full/t: T", suite.Testcases[2].Name)

	res = &engine.RunResult{Procedure: "demo.p", Outcome: "ok",
		Steps:      []*engine.StepResult{{ID: "a", Title: "A", Status: engine.StepUnclassified, Error: "step \"a\" is unclassified: nothing passed"}},
		Assertions: []*engine.AssertionResult{{Type: "cli.contains", Status: engine.StepFailed, Expected: "x", Actual: "y", Outcome: "ok"}}}
	data, err = RenderJUnit(res)
	require.NoError(t, err)
	suite = junitTestsuite{}
	require.NoError(t, xml.Unmarshal(data, &suite))
	assert.Equal(t, []int{2, 1, 1, 0}, []int{suite.Tests, suite.Failures, suite.Errors, suite.Skipped})
	require.NotNil(t, suite.Testcases[0].Error)
	assert.Equal(t, "unclassified", suite.Testcases[0].Error.Message)
	assert.Equal(t, "ok: final check", suite.Testcases[1].Name)
	require.NotNil(t, suite.Testcases[1].Failure)
	assert.Equal(t, "cli.contains: expected x, got y", suite.Testcases[1].Failure.Body)
}

func TestRenderSuiteJUnit(t *testing.T) {
	res := &engine.SuiteResult{Suite: "s", DurationMS: 2000, Cases: []*engine.CaseResult{
		{ID: "ok", ExpectedOutcome: "success", Outcome: "success", Status: engine.RunPassed, Verdict: engine.VerdictPass},
		{ID: "wrong", ExpectedOutcome: "success", Outcome: "full", Status: engine.RunPassed, Verdict: engine.VerdictFail, RunDir: "/r/cases/wrong"},
		{ID: "refused", ExpectedOutcome: "success", Status: engine.RunError, Refused: true, Verdict: engine.VerdictFail, Error: "env.x is not set"},
		{ID: "uncl", ExpectedOutcome: "success", Status: engine.RunUnclassified, Verdict: engine.VerdictFail},
		{ID: "later", ExpectedOutcome: "success", Status: engine.RunCanceled, Verdict: engine.VerdictFail},
	}}
	data, err := RenderSuiteJUnit(res)
	require.NoError(t, err)
	var suite junitTestsuite
	require.NoError(t, xml.Unmarshal(data, &suite))
	assert.Equal(t, []int{5, 1, 2, 1}, []int{suite.Tests, suite.Failures, suite.Errors, suite.Skipped})
	tc := suite.Testcases
	assert.Nil(t, tc[0].Failure)
	require.NotNil(t, tc[1].Failure)
	assert.Equal(t, "ended with outcome full, status passed (expected outcome success, status passed)", tc[1].Failure.Message)
	assert.Equal(t, "run record: /r/cases/wrong", tc[1].Failure.Body)
	require.NotNil(t, tc[2].Error)
	assert.Equal(t, "refused by pre-flight", tc[2].Error.Message)
	assert.Equal(t, "env.x is not set", tc[2].Error.Body)
	require.NotNil(t, tc[3].Error)
	assert.Equal(t, "ended with no outcome, status unclassified (expected outcome success, status passed)", tc[3].Error.Message)
	assert.NotNil(t, tc[4].Skipped)
	assert.Equal(t, "s", tc[0].Classname)
}

func TestSuiteStatus(t *testing.T) {
	c := func(s engine.RunStatus, outcome string) *engine.CaseResult {
		return &engine.CaseResult{Status: s, Outcome: outcome, ExpectedOutcome: "ok"}
	}
	tests := []struct {
		name  string
		cases []*engine.CaseResult
		want  engine.RunStatus
	}{
		{"all passed", []*engine.CaseResult{c(engine.RunPassed, "ok")}, engine.RunPassed},
		{"an unexpected outcome fails", []*engine.CaseResult{c(engine.RunPassed, "ok"), c(engine.RunPassed, "other")}, engine.RunFailed},
		{"unclassified over failed", []*engine.CaseResult{c(engine.RunFailed, "ok"), c(engine.RunUnclassified, "")}, engine.RunUnclassified},
		{"incomplete over unclassified", []*engine.CaseResult{c(engine.RunIncomplete, ""), c(engine.RunUnclassified, "")}, engine.RunIncomplete},
		{"error over incomplete", []*engine.CaseResult{c(engine.RunIncomplete, ""), c(engine.RunError, "")}, engine.RunError},
		{"no cases", nil, engine.RunPassed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, engine.SuiteStatus(tt.cases))
		})
	}
}

// A script step's stderr is stored redacted under logs/ and listed among
// the step's artifacts; the script itself is copied beside its procedure.
func TestLogsAndScripts(t *testing.T) {
	red := &engine.Redactor{}
	red.Add("p@ss/word")
	r, dir := newRecorder(t, red, nil)
	name, err := r.StepLogs("s").AddLog("stderr", strings.NewReader("token p@ss/word\n"))
	require.NoError(t, err)
	assert.Equal(t, "logs/s.stderr.log", name)
	data, err := os.ReadFile(filepath.Join(dir, "logs", "s.stderr.log"))
	require.NoError(t, err)
	assert.Equal(t, "token ***\n", string(data))

	src := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(src, "scripts"), 0o755))
	script := filepath.Join(src, "scripts", "w.sh")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\necho p@ss/word\n"), 0o755))
	proc := filepath.Join(src, "p.yaml")
	require.NoError(t, r.AddScript(proc, "scripts/w.sh", script))
	require.NoError(t, r.AddScript(proc, "scripts/w.sh", script), "a script run twice is copied once")
	r.Event(engine.Event{Type: engine.EventActionCompleted, Step: "s"})

	require.NoError(t, r.Finish(&engine.RunResult{Steps: []*engine.StepResult{}}, Completed, Meta{}))
	m := readManifest(t, dir)
	require.Len(t, m.Definitions, 1)
	d := m.Definitions[0]
	assert.Equal(t, "script", d.Kind)
	assert.Equal(t, "scripts/w.sh", d.ID)
	// The fake git puts the procedure at procs/p.yaml
	assert.Equal(t, "procs/scripts/w.sh", d.Path, "beside the procedure's copy")
	copied, err := os.ReadFile(filepath.Join(dir, "definitions", "procs", "scripts", "w.sh"))
	require.NoError(t, err)
	assert.Equal(t, "#!/bin/sh\necho ***\n", string(copied))
	kinds := map[string]string{}
	for _, f := range m.Files {
		kinds[f.Path] = string(f.Kind)
	}
	assert.Equal(t, "log", kinds["logs/s.stderr.log"])
	assert.Equal(t, "script", kinds["definitions/procs/scripts/w.sh"])
	events, err := os.ReadFile(filepath.Join(dir, EventsFile))
	require.NoError(t, err)
	assert.Contains(t, string(events), `"artifacts":["logs/s.stderr.log"]`)
}
