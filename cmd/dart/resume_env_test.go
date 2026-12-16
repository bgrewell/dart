package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/runrecord"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A resume is refused when the environment's definition of a node the
// checkpoint restores has changed, or an env value an earlier step used
// has; other nodes, and values only later steps use, may change.
func TestResumeRefusesAChangedEnvironment(t *testing.T) {
	dir, envFile, _, marker := resumeFiles(t)
	p := writeFile(t, dir, "p.yaml", strings.Replace(resumeProc(marker), `echo {{input.greeting}} >>`, `echo {{input.greeting}} {{env.region}} >>`, 1))
	s := newSnapLab()
	first := filepath.Join(t.TempDir(), "first")
	code, stdout, stderr := runCLI(t, labSecretEnv(s), p, "--env", envFile, "--cleanup", "none", "--artifacts-dir", first)
	require.Equal(t, 0, code, stdout+stderr)
	st, err := runrecord.ReadCheckpoint(first, "base")
	require.NoError(t, err)
	require.Contains(t, st.NodeDefinitions, "app")
	require.NotEmpty(t, st.Values)
	data, err := os.ReadFile(filepath.Join(first, "checkpoints", "base.json"))
	require.NoError(t, err)
	assert.NotContains(t, string(data), "t0ken-S3cret")

	appChanged := writeFile(t, dir, "app.yaml", strings.Replace(labEnv, "  - name: app\n    type: lxd\n    options: { image: \"ubuntu:noble\" }", "  - name: app\n    type: lxd\n    options: { image: \"ubuntu:jammy\" }", 1))
	dbChanged := writeFile(t, dir, "db.yaml", strings.Replace(labEnv, "  - name: db\n    type: lxd\n    options: { image: \"ubuntu:noble\" }", "  - name: db\n    type: lxd\n    options: { image: \"ubuntu:jammy\" }", 1))
	require.NotEqual(t, labEnv, mustRead(t, appChanged))
	require.NotEqual(t, labEnv, mustRead(t, dbChanged))

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"the checkpointed node's definition", []string{"--env", appChanged}, `node app's definition in environment lab has changed since checkpoint base was taken (changed: options.image)`},
		{"an env value a step before used", []string{"--env", envFile, "--env-value", "region=us"}, "step configure used env.region, which has changed since checkpoint base was taken"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.reset()
			code, stdout, stderr := runCLI(t, labSecretEnv(s), append([]string{p, "--resume", first + "#base"}, tc.args...)...)
			assert.Equal(t, 2, code, stdout+stderr)
			assert.Contains(t, stderr, tc.want)
			assert.Contains(t, stderr, "nothing ran")
			assert.Empty(t, s.callsOf("setup"))
			assert.Empty(t, s.callsOf("resume"))
			assert.Equal(t, 1, lines(t, marker))
		})
	}

	// Another node may change, and the run lists the resumed steps'
	// outputs
	s.reset()
	again := filepath.Join(t.TempDir(), "again")
	code, stdout, stderr = runCLI(t, labSecretEnv(s), p, "--env", dbChanged, "--resume", first+"#base", "--artifacts-dir", again)
	require.Equal(t, 0, code, stdout+stderr)
	_, res := checkRecord(t, again)
	assert.Equal(t, engine.StepResumed, res.Steps[1].Status)
	assert.Equal(t, map[string]any{"at": "42"}, res.Steps[1].Outputs)
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	require.NoError(t, err)
	return string(data)
}

// A directory that holds no run record says so.
func TestResumeFromANonRecord(t *testing.T) {
	_, envFile, p, _ := resumeFiles(t)
	empty := t.TempDir()
	code, _, stderr := runCLI(t, labSecretEnv(newSnapLab()), p, "--env", envFile, "--resume", empty+"#base")
	assert.Equal(t, 2, code)
	assert.Contains(t, stderr, "no run record at "+empty)
}

// The suite's own record says which case resumed, and from where.
func TestSuiteRecordNamesTheResumedCase(t *testing.T) {
	dir, envFile, _, _ := resumeFiles(t)
	writeFile(t, dir, "suite.yaml", "version: 1\nkind: suite\nid: s.lab\ntitle: Lab\ncases:\n  - { id: one, procedure: demo.p }\n")
	s := newSnapLab()
	env := labSecretEnv(s)
	first := filepath.Join(t.TempDir(), "suite")
	code, stdout, stderr := testCLI(t, context.Background(), env, filepath.Join(dir, "suite.yaml"), "--path", dir, "--env", envFile, "--cleanup", "none", "--case", "one", "--artifacts-dir", first)
	require.Equal(t, 0, code, stdout+stderr)
	m, res, _ := checkSuiteRecord(t, first)
	assert.Nil(t, m.ResumedFrom)
	assert.Nil(t, res.ResumedFrom)

	again := filepath.Join(t.TempDir(), "again")
	code, stdout, stderr = testCLI(t, context.Background(), env, filepath.Join(dir, "suite.yaml"), "--path", dir, "--env", envFile, "--case", "one", "--resume", first+"#base", "--artifacts-dir", again)
	require.Equal(t, 0, code, stdout+stderr)
	m, res, _ = checkSuiteRecord(t, again)
	require.NotNil(t, m.ResumedFrom)
	assert.Equal(t, "one", m.ResumedFrom.Case)
	assert.Equal(t, "base", m.ResumedFrom.Checkpoint)
	abs, _ := filepath.Abs(filepath.Join(first, runrecord.CasesDir, "one"))
	assert.Equal(t, abs, m.ResumedFrom.Record)
	require.NotNil(t, res.ResumedFrom)
	assert.Equal(t, "one", res.ResumedFrom.Case)
	data, err := os.ReadFile(filepath.Join(again, "results.json"))
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))
	assert.Contains(t, raw, "resumed_from")
}
