package main

import (
	"context"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/runrecord"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// manualProc is a procedure whose manual step asks for a photo, maps
// "no" to cabling-fault and "rebooted" to rebooted, which has an
// assertion of its own, followed by a command.
const manualProc = procHead + `outcomes:
  ready: { default: true }
  cabling-fault:
    then: [{ id: ticket, title: Ticket, action: { type: cli.exec, command: "echo ticket" } }]
  rebooted:
    assert: [{ type: output.equals, path: $.operator, value: night-shift }]
steps:
  - id: inspect
    title: Inspect the rack
    manual:
      instructions: Check the rack.
      confirm: All green?
      evidence: [{ type: photo, required: false }]
      answers: { "no": cabling-fault, rebooted: rebooted }
      mutates: false
      destructive: false
    decide: [cabling-fault, rebooted]
    outputs: { who: $.operator }
    assert: [{ type: json.contains, path: $.confirmed_by, value: person }]
  - id: after
    title: After
    action: { type: cli.exec, command: "echo after {{steps.inspect.outputs.who}}" }
`

// interactive is a run whose stdin and stdout are terminals, answering
// with input.
func interactive(input string) runEnv {
	env := localEnv(nil)
	env.isTTY, env.stdinTTY = true, true
	env.stdin = strings.NewReader(input)
	env.user = func() string { return "os-user" }
	return env
}

// A run that is not interactive cannot confirm a manual step: the step
// is blocked, the steps after it are skipped, and the run is incomplete
// (exit 4), recorded as completed.
func TestRunManualNonInteractive(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", manualProc)
	envs := map[string]runEnv{
		"no terminal": localEnv(nil),
		"stdin not a terminal": func() runEnv {
			e := interactive("yes\n")
			e.stdinTTY = false
			return e
		}(),
		"--non-interactive": interactive("yes\n"),
	}
	for name, env := range envs {
		t.Run(name, func(t *testing.T) {
			run := filepath.Join(t.TempDir(), "rec")
			args := []string{p, "--artifacts-dir", run, "--color", "never"}
			if name == "--non-interactive" {
				args = append(args, "--non-interactive")
			}
			code, stdout, stderr := runCLI(t, env, args...)
			require.Equal(t, 4, code, stdout+stderr)
			assert.Contains(t, stdout, "‖ inspect  Inspect the rack")
			assert.Contains(t, stdout, "incomplete in ")
			assert.Contains(t, stdout, "0 passed, 1 blocked, 1 skipped")
			assert.Contains(t, stdout, `step "inspect" is blocked: manual step needs a person; run interactively or supply --answers`)
			assert.NotContains(t, stdout, "All green?", "nobody was asked")

			m, res := checkRecord(t, run)
			assert.Equal(t, runrecord.Completed, m.Completion)
			assert.Equal(t, engine.RunIncomplete, res.Status)
			assert.Equal(t, engine.StepBlocked, res.Steps[0].Status)
			assert.Equal(t, "manual step needs a person; run interactively or supply --answers", res.Steps[0].Error)
			assert.Equal(t, engine.StepSkipped, res.Steps[1].Status)
			var types []string
			for _, ev := range readEvents(t, run) {
				types = append(types, ev["type"].(string))
			}
			assert.Contains(t, types, "manual.blocked")
			assert.NotContains(t, types, "manual.confirmed")

			data, err := os.ReadFile(filepath.Join(run, "junit.xml"))
			require.NoError(t, err)
			var junit struct {
				Skipped   int `xml:"skipped,attr"`
				Testcases []struct {
					Name    string `xml:"name,attr"`
					Skipped *struct {
						Message string `xml:"message,attr"`
						Body    string `xml:",chardata"`
					} `xml:"skipped"`
				} `xml:"testcase"`
			}
			require.NoError(t, xml.Unmarshal(data, &junit))
			assert.Equal(t, 2, junit.Skipped)
			require.NotNil(t, junit.Testcases[0].Skipped)
			assert.Equal(t, "blocked: needs a person", junit.Testcases[0].Skipped.Message)
			assert.Contains(t, junit.Testcases[0].Skipped.Body, "manual step needs a person")
		})
	}
}

// A person confirms at the terminal: the confirmation, with its
// operator and evidence, is recorded, and the step's assertions and
// outputs read it.
func TestRunManualInteractive(t *testing.T) {
	const secret = "ph0t0-S3CRET"
	dir := t.TempDir()
	photo := writeFile(t, dir, "photo.txt", "a photo of "+secret)
	p := writeFile(t, dir, "p.yaml", strings.Replace(manualProc, "steps:\n", "inputs:\n  key: { type: secret }\nsteps:\n", 1))
	run := filepath.Join(dir, "rec")
	code, stdout, stderr := runCLI(t, interactive(photo+"\nwhat\nYES\n"), p, "--input", "key="+secret, "--operator", "ada", "--artifacts-dir", run, "--color", "never")
	require.Equal(t, 0, code, stdout+stderr)
	assert.Contains(t, stdout, "Manual step inspect: Inspect the rack")
	assert.Contains(t, stdout, "All green? [yes/no/rebooted] ")
	assert.Contains(t, stdout, "Answer yes, no or rebooted.")
	assert.Contains(t, stdout, "answered yes by ada (person); photo evidence files/inspect/evidence/1-photo.txt")

	m, res := checkRecord(t, run)
	c := res.Steps[0].Confirmation
	require.NotNil(t, c)
	assert.Equal(t, "yes", c.Answer)
	assert.Equal(t, "person", c.ConfirmedBy)
	assert.Equal(t, "ada", c.Operator)
	_, err := time.Parse(time.RFC3339, c.At)
	assert.NoError(t, err)
	require.Len(t, c.Evidence, 1)
	assert.Equal(t, "photo", c.Evidence[0].Type)
	assert.Equal(t, "files/inspect/evidence/1-photo.txt", c.Evidence[0].Path)
	assert.Len(t, c.Evidence[0].SHA256, 64)
	stored, err := os.ReadFile(filepath.Join(run, filepath.FromSlash(c.Evidence[0].Path)))
	require.NoError(t, err)
	assert.Equal(t, "a photo of ***", string(stored), "text evidence is redacted")
	found := false
	for _, f := range m.Files {
		if f.Path == c.Evidence[0].Path {
			found = true
			assert.Equal(t, "inspect", f.Step)
			assert.NotEmpty(t, f.MediaType)
		}
	}
	assert.True(t, found, "the manifest lists the evidence")
	f := false
	assert.Equal(t, &f, res.Steps[0].Mutates)
	assert.Equal(t, &f, res.Steps[0].Destructive)
	assert.Equal(t, "ada", res.Steps[0].Outputs["who"])
	assert.Equal(t, engine.StepPassed, res.Steps[1].Status)

	var confirmed map[string]any
	for _, ev := range readEvents(t, run) {
		if ev["type"] == "manual.confirmed" {
			confirmed = ev
		}
	}
	require.NotNil(t, confirmed)
	assert.Equal(t, "inspect", confirmed["step"])
	assert.Equal(t, "yes", confirmed["value"].(map[string]any)["answer"])
	assertNoSecret(t, run, secret)

	// Without --operator, the OS user
	code, _, _ = runCLI(t, interactive("\ny\n"), p, "--input", "key="+secret, "--format", "json")
	assert.Equal(t, 0, code)
}

func TestRunManualAnswers(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", manualProc)
	tests := []struct {
		name, input, expect string
		args                []string
		code                int
		contains            []string
		statuses            []engine.StepStatus
	}{
		{
			name: "a mapped no reaches its outcome", input: "\nno\n", expect: "cabling-fault", code: 0,
			contains: []string{"→ outcome cabling-fault", "outcome cabling-fault"},
			statuses: []engine.StepStatus{engine.StepPassed, engine.StepSkipped, engine.StepPassed},
		},
		{
			name: "an outcome reached is not the default", input: "\nno\n", code: 1,
			contains: []string{"ended with outcome cabling-fault (expected ready)"},
		},
		{
			name: "a mapped answer whose outcome's assertions pass", input: "\nRebooted\n", expect: "rebooted", args: []string{"--operator", "night-shift"}, code: 0,
			statuses: []engine.StepStatus{engine.StepPassed, engine.StepSkipped},
		},
		{
			name: "a mapped answer whose outcome's assertions fail is unclassified", input: "\nrebooted\n", args: []string{"--operator", "ada"}, code: 3,
			contains: []string{`the operator answered rebooted, which maps to rebooted, but rebooted's assertions did not pass`},
			statuses: []engine.StepStatus{engine.StepUnclassified, engine.StepSkipped},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := filepath.Join(t.TempDir(), "rec")
			args := append([]string{p, "--artifacts-dir", run, "--color", "never"}, tt.args...)
			if tt.expect != "" {
				args = append(args, "--expect-outcome", tt.expect)
			}
			code, stdout, stderr := runCLI(t, interactive(tt.input), args...)
			assert.Equal(t, tt.code, code, stdout+stderr)
			for _, s := range tt.contains {
				assert.Contains(t, stdout, s)
			}
			if tt.statuses != nil {
				_, res := checkRecord(t, run)
				var got []engine.StepStatus
				for _, s := range res.Steps {
					got = append(got, s.Status)
				}
				assert.Equal(t, tt.statuses, got)
			}
		})
	}

	// An unmapped no fails the step
	plain := writeFile(t, dir, "plain.yaml", strings.Replace(procHead, "demo.p", "demo.plain", 1)+`steps:
  - { id: m, title: M, manual: { instructions: Do it } }
  - { id: n, title: N, action: { type: cli.exec, command: "true" } }
`)
	code, stdout, stderr := runCLI(t, interactive("no\n"), plain, "--color", "never")
	assert.Equal(t, 1, code, stdout+stderr)
	assert.Contains(t, stdout, "Done? [yes/no] ")
	assert.Contains(t, stdout, "✗ manual.confirmed (implicit, the answer yes): expected the answer yes, got the answer no\n          the operator answered no")
}

func TestRunManualAnswersFile(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", manualProc)
	writeFile(t, dir, "photo.txt", "photo")
	answers := writeFile(t, dir, "answers.yaml", "inspect: { answer: \"no\", evidence: [photo.txt], operator: release-bot }\n")

	code, stdout, stderr := runCLI(t, localEnv(nil), p, "--answers", answers)
	assert.Equal(t, 2, code)
	assert.Equal(t, "dart run: an agent cannot confirm manual steps unless --allow-agent-confirmation is set\n", stderr)
	assert.Empty(t, stdout)

	run := filepath.Join(t.TempDir(), "rec")
	code, stdout, stderr = runCLI(t, localEnv(nil), p, "--answers", answers, "--allow-agent-confirmation", "--expect-outcome", "cabling-fault", "--artifacts-dir", run, "--color", "never")
	require.Equal(t, 0, code, stdout+stderr)
	_, res := checkRecord(t, run)
	c := res.Steps[0].Confirmation
	require.NotNil(t, c)
	assert.Equal(t, "agent", c.ConfirmedBy)
	assert.Equal(t, "release-bot", c.Operator)
	assert.Equal(t, "no", c.Answer)
	assert.Equal(t, "cabling-fault", res.Outcome)

	// The step's own assertion wants a person: an agent's yes fails it
	yes := writeFile(t, dir, "yes.yaml", "inspect: { answer: yes }\n")
	code, stdout, _ = runCLI(t, localEnv(nil), p, "--answers", yes, "--allow-agent-confirmation", "--color", "never")
	assert.Equal(t, 1, code)
	assert.Contains(t, stdout, `✗ json.contains`)

	// A file that answers nothing leaves the step blocked when no one can
	// be asked
	empty := writeFile(t, dir, "empty.yaml", "")
	code, _, _ = runCLI(t, localEnv(nil), p, "--answers", empty, "--allow-agent-confirmation")
	assert.Equal(t, 4, code)

	// A step the file does not answer is asked of the person at the
	// terminal
	code, stdout, _ = runCLI(t, interactive("\nyes\n"), p, "--answers", empty, "--allow-agent-confirmation", "--color", "never")
	assert.Equal(t, 0, code, stdout)
	assert.Contains(t, stdout, "(person)")

	// Problems with the file are found before anything runs
	bad := writeFile(t, dir, "bad.yaml", "inspect: { answer: maybe }\nafter: { answer: yes }\n")
	code, stdout, stderr = runCLI(t, localEnv(nil), p, "--answers", bad, "--allow-agent-confirmation")
	assert.Equal(t, 2, code)
	assert.Contains(t, stderr, `the answers file answers step "inspect" with "maybe", which it does not accept: answer yes, no or rebooted`)
	assert.Contains(t, stderr, `the answers file answers step "after", which is not a manual step of demo.p`)
	assert.NotContains(t, stdout, "Inspect the rack")
}

// Ctrl-C at the prompt cancels the run (exit 5); a manual timeout with
// no answer blocks the step (exit 4).
func TestRunManualCancelAndTimeout(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: m, title: M, manual: { instructions: Do it } }
`)
	r, w := io.Pipe()
	defer func() { _ = w.Close() }()
	env := interactive("")
	env.stdin = r
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	run := filepath.Join(t.TempDir(), "rec")
	var out, errOut strings.Builder
	code := runProcedure(ctx, []string{p, "--artifacts-dir", run, "--color", "never"}, &out, &errOut, env)
	assert.Equal(t, 5, code, out.String()+errOut.String())
	m, res := checkRecord(t, run)
	assert.Equal(t, runrecord.Canceled, m.Completion)
	assert.Equal(t, engine.RunCanceled, res.Status)

	timed := writeFile(t, dir, "t.yaml", strings.Replace(procHead, "demo.p", "demo.t", 1)+`steps:
  - { id: m, title: M, manual: { instructions: Do it, timeout: 200ms } }
`)
	r2, w2 := io.Pipe()
	defer func() { _ = w2.Close() }()
	env = interactive("")
	env.stdin = r2
	code, stdout, stderr := runCLI(t, env, timed, "--color", "never")
	assert.Equal(t, 4, code, stdout+stderr)
	assert.Contains(t, stdout, `step "m" is blocked: no answer within 200ms`)
}

// In a suite, a case that stops at a manual step is incomplete: its
// verdict is fail and the suite exits 4, above unclassified and failed.
func TestTestManualCaseIsIncomplete(t *testing.T) {
	dir := suiteFixture(t)
	writeFile(t, dir, "p.manual.yaml", "version: 1\nkind: procedure\nid: p.manual\ntitle: Manual\nsteps:\n  - { id: m, title: M, manual: { instructions: Do it } }\n")
	writeFile(t, dir, "manual-suite.yaml", `version: 1
kind: suite
id: s.manual
title: Manual
cases:
  - { id: manual, procedure: p.manual }
  - { id: uncl, procedure: p.uncl }
  - { id: fail, procedure: p.fail }
`)
	run := filepath.Join(t.TempDir(), "suite")
	code, stdout, stderr := testCLI(t, context.Background(), runTestEnv(nil), filepath.Join(dir, "manual-suite.yaml"), "--path", dir, "--color", "never", "--artifacts-dir", run)
	assert.Equal(t, 4, code, stdout+stderr)
	assert.Contains(t, stdout, "‖ manual  p.manual  no outcome (expected success)  incomplete")
	assert.Contains(t, stdout, "1 incomplete")
	_, res, _ := checkSuiteRecord(t, run)
	assert.Equal(t, engine.RunIncomplete, res.Cases[0].Status)
	assert.Equal(t, engine.VerdictFail, res.Cases[0].Verdict)
	assert.Contains(t, res.Cases[0].Error, "manual step needs a person")
}

// cli assertions read a command's result, which a manual step does not
// have; validate and run both say so.
func TestManualStepReads(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: m, title: M, manual: { instructions: Do it }, assert: [{ type: cli.exit_code, value: 0 }] }
`)
	want := p + `:6:74: error: assertion cli.exit_code reads the result of a cli action, but step "m" runs a manual step`
	var out, errOut strings.Builder
	assert.Equal(t, 2, runValidate([]string{p}, &out, &errOut))
	assert.Contains(t, out.String(), want)
	code, stdout, stderr := runCLI(t, localEnv(nil), p)
	assert.Equal(t, 2, code)
	assert.Equal(t, 1, strings.Count(stdout+stderr, want), stdout+stderr)
}

// The message reads as it is said: an http action.
func TestReadsMessageArticle(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: c, title: C, action: { type: cli.exec, command: "true" }, assert: [{ type: http.status, value: 200 }] }
`)
	var out, errOut strings.Builder
	assert.Equal(t, 2, runValidate([]string{p}, &out, &errOut))
	assert.Contains(t, out.String(), `error: assertion http.status reads the result of an http action, but step "c" runs cli.exec`)
}
