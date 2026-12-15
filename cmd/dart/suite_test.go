package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/engine/actions"
	"github.com/bgrewell/dart/internal/runrecord"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testCLI runs dart test with args, writing its record to a new temporary
// directory unless args name one.
func testCLI(t *testing.T, ctx context.Context, env runEnv, args ...string) (int, string, string) {
	t.Helper()
	if !slices.Contains(args, "--artifacts-dir") && !slices.Contains(args, "-h") {
		args = append(args, "--artifacts-dir", filepath.Join(t.TempDir(), "suite"))
	}
	var out, errOut bytes.Buffer
	code := runSuite(ctx, args, &out, &errOut, env)
	return code, out.String(), errOut.String()
}

// checkSuiteRecord reads a suite record and checks its files parse.
func checkSuiteRecord(t *testing.T, dir string) (*runrecord.Manifest, *engine.SuiteResult, []map[string]any) {
	t.Helper()
	var m runrecord.Manifest
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &m))
	assert.Equal(t, runrecord.RecordSuite, m.Kind)
	assert.Equal(t, 2, m.ManifestVersion)
	var res engine.SuiteResult
	data, err = os.ReadFile(filepath.Join(dir, "results.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &res))
	data, err = os.ReadFile(filepath.Join(dir, "junit.xml"))
	require.NoError(t, err)
	var junit struct {
		Tests     int `xml:"tests,attr"`
		Testcases []struct {
			Name string `xml:"name,attr"`
		} `xml:"testcase"`
	}
	require.NoError(t, xml.Unmarshal(data, &junit))
	assert.Equal(t, len(res.Cases), junit.Tests)
	events := readEvents(t, dir)
	assert.Equal(t, "suite.started", events[0]["type"])
	assert.Equal(t, "suite.finished", events[len(events)-1]["type"])
	return &m, &res, events
}

// The example outcomes procedure, through the testdata suite: a case
// that is created, one over the limit, and one expecting the wrong
// outcome, which fails the suite.
func TestTestOutcomesSuite(t *testing.T) {
	deploys := t.TempDir()
	srv := httptest.NewServer(http.FileServer(http.Dir(deploys)))
	defer srv.Close()
	dir := filepath.Join(t.TempDir(), "suite")
	code, stdout, stderr := testCLI(t, context.Background(), localEnv(map[string]string{"DEPLOY_DIR": deploys}),
		"testdata/outcomes-suite.yaml", "--path", "../../examples/procedures",
		"--env-value", "api_url="+srv.URL, "--artifacts-dir", dir, "--color", "never")
	require.Equal(t, 1, code, stdout+stderr)
	for _, want := range []string{
		"testdata.outcomes Outcomes, including a case that expects the wrong one",
		"✓ within-limit  examples.outcomes  outcome created  passed",
		"✓ over-limit  examples.outcomes  outcome quota-exceeded  passed",
		"✗ wrong-expectation  examples.outcomes  outcome quota-exceeded (expected created)  passed",
		"run record: " + filepath.Join(dir, "cases", "wrong-expectation"),
		"failed in", "2 passed, 1 failed",
	} {
		assert.Contains(t, stdout, want)
	}
	m, res, events := checkSuiteRecord(t, dir)
	assert.Equal(t, engine.RunFailed, res.Status)
	var verdicts []string
	for _, c := range res.Cases {
		verdicts = append(verdicts, c.ID+"="+c.Verdict)
		cm, cres := checkRecord(t, c.RunDir)
		assert.Equal(t, runrecord.RecordProcedure, cm.Kind)
		assert.Equal(t, c.Outcome, cres.Outcome)
		assert.Equal(t, c.Status, cres.Status)
	}
	assert.Equal(t, []string{"within-limit=pass", "over-limit=pass", "wrong-expectation=fail"}, verdicts)
	assert.Equal(t, "created", res.Cases[2].ExpectedOutcome)
	assert.Equal(t, "quota-exceeded", res.Cases[2].Outcome)
	require.Len(t, m.Cases, 3)
	assert.Equal(t, "cases/over-limit", m.Cases[1].RunDir)
	// Definition paths are repo-relative inside a git checkout and relative
	// to the working directory otherwise (a release tarball, a module
	// download), so only their base names are stable.
	var paths []string
	for _, f := range m.Files {
		if strings.HasPrefix(f.Path, "definitions/") {
			paths = append(paths, "definitions/.../"+filepath.Base(f.Path))
			continue
		}
		paths = append(paths, f.Path)
	}
	assert.ElementsMatch(t, []string{"definitions/.../outcomes-suite.yaml", "definitions/.../outcomes.yaml", "events.jsonl", "junit.xml", "results.json"}, paths)
	var types []string
	for _, e := range events {
		types = append(types, e["type"].(string))
	}
	assert.Equal(t, []string{"suite.started", "case.started", "case.finished", "case.started", "case.finished", "case.started", "case.finished", "suite.finished"}, types)
	junit, err := os.ReadFile(filepath.Join(dir, "cases", "over-limit", "junit.xml"))
	require.NoError(t, err)
	assert.Contains(t, string(junit), `name="quota-exceeded/no-partial-deployment: Confirm no partial deployment was left behind"`)
}

// suiteFixture writes procedures whose runs pass, fail, go unclassified,
// error and are refused, and a suite with a case for each.
func suiteFixture(t *testing.T) string {
	dir := t.TempDir()
	proc := func(id, body string) {
		writeFile(t, dir, id+".yaml", "version: 1\nkind: procedure\nid: "+id+"\ntitle: "+id+"\n"+body)
	}
	proc("p.pass", "steps:\n  - { id: a, title: A, action: { type: cli.exec, command: \"echo ok\" } }\n")
	proc("p.fail", "steps:\n  - { id: a, title: A, action: { type: cli.exec, command: \"echo ok\" }, assert: [{ type: cli.contains, value: nope }] }\n")
	proc("p.uncl", `outcomes:
  ok: { default: true }
  full: { assert: [{ type: cli.contains, value: "limit reached" }] }
steps:
  - { id: a, title: A, action: { type: cli.exec, command: "echo something else" }, decide: [full], assert: [{ type: cli.contains, value: created }] }
`)
	proc("p.err", "steps:\n  - { id: a, title: A, action: { type: http.request, url: \"http://127.0.0.1:1/\" } }\n")
	proc("p.needs", "inputs:\n  who: { type: string, default: x }\nsteps:\n  - { id: a, title: A, action: { type: cli.exec, command: \"echo {{input.who}} {{env.region}}\" } }\n")
	writeFile(t, dir, "suite.yaml", `version: 1
kind: suite
id: s.all
title: Every kind of case
cases:
  - { id: pass, procedure: p.pass }
  - { id: fail, procedure: p.fail }
  - { id: uncl, procedure: p.uncl }
  - { id: err, procedure: p.err }
  - { id: refused, procedure: p.needs }
`)
	return dir
}

// The exit code is the first that applies: 5 error or refused, 3
// unclassified, 1 failed, else 0; every case runs whatever the others do.
func TestTestExitCodes(t *testing.T) {
	dir := suiteFixture(t)
	tests := []struct {
		cases    []string
		code     int
		statuses []engine.RunStatus
	}{
		{cases: []string{"pass"}, code: 0, statuses: []engine.RunStatus{engine.RunPassed}},
		{cases: []string{"fail", "pass"}, code: 1, statuses: []engine.RunStatus{engine.RunPassed, engine.RunFailed}},
		{cases: []string{"uncl", "fail"}, code: 3, statuses: []engine.RunStatus{engine.RunFailed, engine.RunUnclassified}},
		{cases: []string{"uncl", "err"}, code: 5, statuses: []engine.RunStatus{engine.RunUnclassified, engine.RunError}},
		{cases: []string{"refused", "pass"}, code: 5, statuses: []engine.RunStatus{engine.RunPassed, engine.RunError}},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.cases, "+"), func(t *testing.T) {
			args := []string{filepath.Join(dir, "suite.yaml"), "--path", dir, "--color", "never"}
			for _, c := range tt.cases {
				args = append(args, "--case", c)
			}
			run := filepath.Join(t.TempDir(), "suite")
			code, stdout, stderr := testCLI(t, context.Background(), runTestEnv(nil), append(args, "--artifacts-dir", run)...)
			assert.Equal(t, tt.code, code, stdout+stderr)
			_, res, _ := checkSuiteRecord(t, run)
			var got []engine.RunStatus
			for _, c := range res.Cases {
				got = append(got, c.Status)
				assert.NotEmpty(t, c.RunDir, "every case is recorded")
				if c.Status != engine.RunPassed {
					assert.Equal(t, engine.VerdictFail, c.Verdict)
				}
			}
			assert.Equal(t, tt.statuses, got, "cases run in the suite's order")
		})
	}

	run := filepath.Join(t.TempDir(), "suite")
	_, stdout, _ := testCLI(t, context.Background(), runTestEnv(nil), filepath.Join(dir, "suite.yaml"), "--path", dir, "--color", "never", "--case", "refused", "--artifacts-dir", run)
	assert.Contains(t, stdout, "! refused  p.needs  no outcome (expected success)  refused")
	assert.Contains(t, stdout, "env.region is not set")

	// An errored case says why on the suite's own output and in its result,
	// not only in its run record.
	errRun := filepath.Join(t.TempDir(), "suite")
	_, errOut, _ := testCLI(t, context.Background(), runTestEnv(nil), filepath.Join(dir, "suite.yaml"), "--path", dir, "--color", "never", "--case", "err", "--artifacts-dir", errRun)
	assert.Contains(t, errOut, `step "a": `)
	_, errRes, _ := checkSuiteRecord(t, errRun)
	require.Len(t, errRes.Cases, 1)
	assert.Contains(t, errRes.Cases[0].Error, `step "a": `)

	_, res, _ := checkSuiteRecord(t, run)
	require.Len(t, res.Cases, 1)
	assert.True(t, res.Cases[0].Refused)
	cm, _ := checkRecord(t, res.Cases[0].RunDir)
	assert.Equal(t, runrecord.Refused, cm.Completion)

	_, stdout, _ = testCLI(t, context.Background(), runTestEnv(nil), filepath.Join(dir, "suite.yaml"), "--path", dir, "--color", "never", "--case", "uncl")
	assert.Contains(t, stdout, `step "a" is unclassified: nothing passed`)
}

// Usage problems, invalid definitions and a suite-level pre-flight
// failure exit 2 before any case runs.
func TestTestRefuses(t *testing.T) {
	dir := suiteFixture(t)
	suite := filepath.Join(dir, "suite.yaml")
	writeFile(t, dir, "secret-suite.yaml", `version: 1
kind: suite
id: s.secret
title: Needs a secret
cases:
  - { id: a, procedure: p.needs, inputs: { who: "{{secret.who}}" } }
  - { id: b, procedure: p.pass }
`)
	tests := []struct {
		name   string
		args   []string
		stderr string
	}{
		{name: "a procedure", args: []string{filepath.Join(dir, "p.pass.yaml"), "--path", dir}, stderr: "dart test needs a suite; use dart run for a procedure"},
		{name: "a procedure by id", args: []string{"p.pass", "--path", dir}, stderr: "dart test needs a suite; use dart run for a procedure"},
		{name: "--input", args: []string{suite, "--path", dir, "--input", "who=x"}, stderr: "case inputs come from the suite"},
		{name: "--expect-outcome", args: []string{suite, "--path", dir, "--expect-outcome", "x"}, stderr: "dart test: -expect-outcome\n"},
		{name: "an unknown case", args: []string{suite, "--path", dir, "--case", "nope"}, stderr: "suite s.all has no case nope (it has pass, fail, uncl, err, refused)"},
		{name: "a missing secret refuses the suite", args: []string{filepath.Join(dir, "secret-suite.yaml"), "--path", dir}, stderr: `case "a", input who: secret.who is not set`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := filepath.Join(t.TempDir(), "suite")
			code, stdout, stderr := testCLI(t, context.Background(), runTestEnv(nil), append(tt.args, "--artifacts-dir", run)...)
			assert.Equal(t, 2, code, stdout+stderr)
			assert.Contains(t, stderr, tt.stderr)
			assert.NotContains(t, stdout, "✓")
		})
	}
	// The refused suite is recorded; its cases did not run
	run := filepath.Join(t.TempDir(), "suite")
	testCLI(t, context.Background(), runTestEnv(nil), filepath.Join(dir, "secret-suite.yaml"), "--path", dir, "--artifacts-dir", run)
	m, res, _ := checkSuiteRecord(t, run)
	assert.Equal(t, runrecord.Refused, m.Completion)
	assert.Equal(t, engine.RunError, res.Status)
	for _, c := range res.Cases {
		assert.Equal(t, engine.VerdictFail, c.Verdict)
		assert.Empty(t, c.RunDir)
	}
	assert.NoDirExists(t, filepath.Join(run, "cases"))

	code, _, stderr := runCLI(t, runTestEnv(nil), suite)
	assert.Equal(t, 2, code)
	assert.Contains(t, stderr, "is a suite: run it with dart test")
}

// A secret given to a case's input is redacted throughout the suite's
// record and its cases'.
func TestTestRedactsCaseSecrets(t *testing.T) {
	dir := suiteFixture(t)
	writeFile(t, dir, "secret-suite.yaml", `version: 1
kind: suite
id: s.secret
title: Uses a secret
cases:
  - { id: a, procedure: p.needs, inputs: { who: "{{secret.who}}" } }
`)
	run := filepath.Join(t.TempDir(), "suite")
	code, stdout, stderr := testCLI(t, context.Background(), runTestEnv(map[string]string{"DART_SECRET_WHO": "hunter2-S3CRET"}),
		filepath.Join(dir, "secret-suite.yaml"), "--path", dir, "--env-value", "region=eu", "--artifacts-dir", run, "-v", "--color", "never")
	require.Equal(t, 0, code, stdout+stderr)
	assert.Contains(t, stdout, "      ✓ a  A  ", "-v shows the case's steps, indented")
	assert.Contains(t, stdout, "          ✓ cli.exit_code")
	assert.NotContains(t, stdout+stderr, "hunter2-S3CRET")
	assertNoSecret(t, run, "hunter2-S3CRET")
	m, _, _ := checkSuiteRecord(t, run)
	assert.Equal(t, []string{"who"}, m.Secrets)
}

// Ctrl-C during a suite cancels the running case; the cases after it are
// recorded as canceled, without a run, and the suite's record is written.
func TestTestCancel(t *testing.T) {
	dir := t.TempDir()
	proc := func(id, cmd string) {
		writeFile(t, dir, id+".yaml", "version: 1\nkind: procedure\nid: "+id+"\ntitle: T\nsteps:\n  - { id: a, title: A, action: { type: cli.exec, command: \""+cmd+"\" } }\n")
	}
	proc("p.quick", "echo quick")
	proc("p.slow", "sleep")
	writeFile(t, dir, "suite.yaml", `version: 1
kind: suite
id: s.cancel
title: Canceled
cases:
  - { id: one, procedure: p.quick }
  - { id: two, procedure: p.slow }
  - { id: three, procedure: p.quick }
`)
	node := blockingNode{started: make(chan struct{}, 1), release: make(chan struct{})}
	defer close(node.release)
	env := runTestEnv(nil)
	env.nodes = map[string]ifaces.Node{actions.LocalTarget: stepOneNode{node}}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-node.started
		cancel()
	}()
	run := filepath.Join(dir, "rec")
	code, stdout, stderr := testCLI(t, ctx, env, filepath.Join(dir, "suite.yaml"), "--path", dir, "--artifacts-dir", run, "--color", "never")
	assert.Equal(t, 5, code, stdout+stderr)
	m, res, _ := checkSuiteRecord(t, run)
	assert.Equal(t, runrecord.Canceled, m.Completion)
	assert.Equal(t, engine.RunCanceled, res.Status)
	require.Len(t, res.Cases, 3)
	assert.Equal(t, engine.RunPassed, res.Cases[0].Status)
	assert.Equal(t, engine.RunCanceled, res.Cases[1].Status)
	assert.NotEmpty(t, res.Cases[1].RunDir, "the running case is recorded")
	assert.Equal(t, engine.RunCanceled, res.Cases[2].Status)
	assert.Equal(t, engine.VerdictFail, res.Cases[2].Verdict)
	assert.Empty(t, res.Cases[2].RunDir)
	assert.NoDirExists(t, filepath.Join(run, "cases", "three"))
}
