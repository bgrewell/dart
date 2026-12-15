//go:build !windows

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/runrecord"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const scriptFlags = "idempotent: true, mutates: false, destructive: false"

// A script step end to end: its object is asserted on and its outputs
// used, its stderr is kept redacted, and the record holds the script.
// A secret it is given and prints appears nowhere in the record.
func TestRunScriptStep(t *testing.T) {
	const secret = "scr1pt-S3CRET"
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "scripts"), 0o755))
	writeFile(t, dir, "scripts/check.sh", `#!/bin/sh
input=$(cat)
echo "got $input" >&2
token=$(printf '%s' "$input" | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
printf '{"pending": 0, "items": ["a", "b"], "token": "%s"}\n' "$token"
`)
	p := writeFile(t, dir, "p.yaml", procHead+`inputs:
  token: { type: secret }
steps:
  - id: check
    title: Check
    script: { run: scripts/check.sh, `+scriptFlags+`, inputs: { token: "{{input.token}}", n: 2 } }
    outputs: { first: "$.items[0]" }
    assert:
      - { type: output.equals, path: $.pending, value: 0 }
      - { type: json.contains, path: "$.items[*]", value: b }
      - { type: json.not_contains, path: "$.items[*]", value: c }
  - id: use
    title: Use
    action: { type: cli.exec, command: "echo first={{steps.check.outputs.first}}" }
    assert: [{ type: cli.contains, value: first=a }]
`)
	run := filepath.Join(dir, "rec")
	code, stdout, stderr := runCLI(t, localEnv(nil), p, "--input", "token="+secret, "--artifacts-dir", run)
	require.Equal(t, 0, code, stdout+stderr)

	m, res := checkRecord(t, run)
	require.Len(t, res.Steps[0].Attempts, 1)
	assert.Equal(t, 0, *res.Steps[0].Attempts[0].ExitCode)
	log, err := os.ReadFile(filepath.Join(run, "logs", "check.stderr.log"))
	require.NoError(t, err)
	assert.Contains(t, string(log), `"token":"***"`)
	assert.Contains(t, string(log), `"n":2`)

	kinds := map[string]string{}
	for _, f := range m.Files {
		kinds[f.Path] = string(f.Kind)
	}
	assert.Equal(t, "log", kinds["logs/check.stderr.log"])
	var script *runrecord.Definition
	for i, d := range m.Definitions {
		if d.Kind == "script" {
			script = &m.Definitions[i]
		}
	}
	require.NotNil(t, script, "the manifest lists the script")
	assert.Equal(t, "scripts/check.sh", script.ID)
	assert.Equal(t, "script", kinds["definitions/"+script.Path])
	assert.Equal(t, "scripts/check.sh", filepath.Base(filepath.Dir(script.Path))+"/"+filepath.Base(script.Path))

	var artifacts []any
	for _, ev := range readEvents(t, run) {
		if ev["type"] == "action.completed" && ev["step"] == "check" {
			artifacts = ev["artifacts"].([]any)
		}
	}
	assert.Equal(t, []any{"logs/check.stderr.log"}, artifacts)
	assertNoSecret(t, run, secret)
	assert.NotContains(t, stdout+stderr, secret)
}

func TestRunScriptRefusals(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "s.sh", "#!/bin/sh\necho '{}'\n")
	tests := []struct {
		name, steps, want string
	}{
		{
			name:  "a missing script",
			steps: `  - { id: s, title: S, script: { run: gone.sh, ` + scriptFlags + ` } }`,
			want:  `runs script gone.sh, which does not exist (it is relative to the procedure's directory)`,
		},
		{
			name:  "a script outside the procedure's directory",
			steps: `  - { id: s, title: S, script: { run: ../s.sh, ` + scriptFlags + ` } }`,
			want:  `script ../s.sh is outside the procedure's directory`,
		},
		{
			name:  "a cli assertion on a script step",
			steps: `  - { id: s, title: S, script: { run: s.sh, ` + scriptFlags + ` }, assert: [{ type: cli.exit_code, value: 0 }] }`,
			want:  `assertion cli.exit_code reads the result of a cli action, but step "s" runs a script`,
		},
		{
			name:  "retries without idempotent",
			steps: `  - { id: s, title: S, script: { run: s.sh, retries: 1, idempotent: false, mutates: false, destructive: false } }`,
			want:  `step "s" retries a script that is not idempotent`,
		},
		{
			name:  "playwright",
			steps: `  - { id: s, title: S, script: { playwright: s.sh#x, ` + scriptFlags + ` } }`,
			want:  `must be a .ts, .js, .mjs or .cjs file`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := writeFile(t, dir, "p.yaml", procHead+"steps:\n"+tt.steps+"\n")
			code, stdout, stderr := runCLI(t, localEnv(nil), p)
			assert.Equal(t, 2, code, stdout+stderr)
			assert.Contains(t, strings.ReplaceAll(stdout+stderr, "\n", " "), tt.want)
		})
	}
}

// dart validate and dart run report the same assertions that cannot read
// their step's result, once each: a cli assertion on an http.request
// step, and cli assertions on a script step, its outcomes' and the
// default outcome's final check.
func TestValidateAndRunAgreeOnWhatAssertionsRead(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "s.sh", "#!/bin/sh\necho '{}'\n")
	p := writeFile(t, dir, "p.yaml", procHead+`outcomes:
  ok: { default: true, assert: [{ type: cli.contains, value: x }] }
  odd: { assert: [{ type: cli.contains, value: y }] }
steps:
  - id: h
    title: H
    action: { type: http.request, url: "http://localhost:1" }
    assert: [{ type: cli.exit_code, value: 0 }]
  - id: s
    title: S
    script: { run: s.sh, `+scriptFlags+` }
    decide: [odd]
    assert: [{ type: cli.contains, value: z }]
`)
	want := []string{
		p + `:6:41: error: assertion cli.contains of outcome "ok", checked after the last step "s", reads the result of a cli action, but step "s" runs a script`,
		p + `:7:27: error: assertion cli.contains of outcome "odd", decided by step "s", reads the result of a cli action, but step "s" runs a script`,
		p + `:12:22: error: assertion cli.exit_code reads the result of a cli action, but step "h" runs http.request`,
		p + `:17:22: error: assertion cli.contains reads the result of a cli action, but step "s" runs a script`,
	}
	errorLines := func(out string) []string {
		var lines []string
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, ": error: ") {
				lines = append(lines, l)
			}
		}
		return lines
	}
	var stdout, stderr strings.Builder
	code := runValidate([]string{p}, &stdout, &stderr)
	assert.Equal(t, 2, code)
	assert.Equal(t, want, errorLines(stdout.String()+stderr.String()))

	code, out, errOut := runCLI(t, localEnv(nil), p)
	assert.Equal(t, 2, code)
	assert.Equal(t, want, errorLines(out+errOut))
}

// Each script.attempt event is written as its try ends, so their times
// are spaced by the retry delay; results.json lists every try with every
// field, error null on success.
func TestScriptAttemptEventsAreLive(t *testing.T) {
	dir := t.TempDir()
	counter := filepath.Join(dir, "n")
	writeFile(t, dir, "flaky.sh", `#!/bin/sh
n=$(cat `+counter+` 2>/dev/null || echo 0); n=$((n+1)); echo $n > `+counter+`
[ $n -ge 3 ] && echo '{"tries": '$n'}' || exit 1
`)
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - id: s
    title: S
    script: { run: flaky.sh, retries: 2, retry_delay: 300ms, `+scriptFlags+` }
`)
	run := filepath.Join(dir, "rec")
	code, stdout, stderr := runCLI(t, localEnv(nil), p, "--artifacts-dir", run)
	require.Equal(t, 0, code, stdout+stderr)

	var times []time.Time
	var statuses []string
	var completed time.Time
	for _, ev := range readEvents(t, run) {
		at, err := time.Parse(time.RFC3339Nano, ev["time"].(string))
		require.NoError(t, err)
		switch ev["type"] {
		case "script.attempt":
			times = append(times, at)
			statuses = append(statuses, ev["status"].(string))
			assert.Equal(t, float64(len(times)), ev["attempt"])
		case "action.completed":
			completed = at
		}
	}
	assert.Equal(t, []string{"retry", "retry", "passed"}, statuses)
	require.Len(t, times, 3)
	for i := 1; i < len(times); i++ {
		assert.GreaterOrEqual(t, times[i].Sub(times[i-1]), 300*time.Millisecond, "attempt %d's event came %s after the one before", i+1, times[i].Sub(times[i-1]))
	}
	assert.GreaterOrEqual(t, completed.Sub(times[0]), 600*time.Millisecond, "the first attempt's event came when it ended, not with the action's")

	data, err := os.ReadFile(filepath.Join(run, "results.json"))
	require.NoError(t, err)
	var raw struct {
		Steps []struct {
			Attempts []map[string]any `json:"attempts"`
		} `json:"steps"`
	}
	require.NoError(t, json.Unmarshal(data, &raw))
	attempts := raw.Steps[0].Attempts
	require.Len(t, attempts, 3)
	for _, a := range attempts {
		for _, k := range []string{"attempt", "exit_code", "duration_ms", "error"} {
			assert.Contains(t, a, k)
		}
	}
	assert.Equal(t, float64(1), attempts[0]["exit_code"])
	assert.NotNil(t, attempts[0]["error"])
	assert.Nil(t, attempts[2]["error"])
	assert.Equal(t, float64(0), attempts[2]["exit_code"])
}
