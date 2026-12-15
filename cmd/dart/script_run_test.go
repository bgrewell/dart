//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
			want:  `script.playwright arrives in Phase 2`,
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
