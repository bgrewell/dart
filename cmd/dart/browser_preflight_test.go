//go:build !windows

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// markerProc is a procedure whose first step leaves a file behind, and
// whose second uses the browser.
func markerProc(t *testing.T, dir, id string) (string, string) {
	t.Helper()
	marker := filepath.Join(dir, id+".ran")
	p := writeFile(t, dir, id+".yaml", "version: 1\nkind: procedure\nid: "+id+"\ntitle: Demo\n"+`steps:
  - { id: first, title: First, action: { type: cli.exec, command: "touch `+marker+`" } }
  - { id: open, title: Open, action: { type: browser.goto, url: "http://127.0.0.1:1/" } }
`)
	return p, marker
}

// Pre-flight starts the browser helper of a run that uses a browser, so
// a missing Node, or a Playwright too old, refuses the run with exit 5
// before its first step runs.
func TestPreflightBrowserHelper(t *testing.T) {
	node, err := exec.LookPath("node")
	oldPW := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(oldPW, "node_modules", "playwright"), 0o755))
	writeFile(t, filepath.Join(oldPW, "node_modules", "playwright"), "package.json", `{"name":"playwright","version":"1.60.0","main":"index.js"}`)
	writeFile(t, filepath.Join(oldPW, "node_modules", "playwright"), "index.js", "module.exports = {};\n")
	tests := []struct {
		name  string
		vars  func(dir string) map[string]string
		needs bool
		want  string
	}{
		{"no node", func(dir string) map[string]string {
			return map[string]string{"DART_NODE": filepath.Join(dir, "no-node")}
		}, false,
			"browser steps need Node and Playwright"},
		{"an old Playwright", func(string) map[string]string {
			return map[string]string{"DART_NODE": node, "DART_PLAYWRIGHT_DIR": oldPW}
		}, true,
			"browser steps need Playwright 1.65.0 or later (tested with 1.65.x); found 1.60.0 in " + filepath.Join(oldPW, "node_modules", "playwright")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.needs && err != nil {
				skipBrowser(t, "needs Node: "+err.Error())
			}
			t.Setenv("TMPDIR", t.TempDir())
			dir := t.TempDir()
			p, marker := markerProc(t, dir, "demo.p")
			run := filepath.Join(dir, "rec")
			code, stdout, stderr := runCLI(t, localEnv(tt.vars(dir)), p, "--artifacts-dir", run)
			assert.Equal(t, 5, code, stdout+stderr)
			assert.Contains(t, stderr, tt.want)
			assert.Contains(t, stderr, "nothing ran; the refused run is recorded in "+run)
			assert.NoFileExists(t, marker, "nothing ran")
			m, res := checkRecord(t, run)
			assert.Empty(t, m.Drivers)
			for _, s := range res.Steps {
				assert.Equal(t, "skipped", string(s.Status), s.ID)
			}
			assertNoHelperLeft(t)
		})
	}
}

// A refusal for the definition's sake as well keeps exit 2.
func TestPreflightBrowserHelperWithUsageError(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	p := writeFile(t, dir, "p.yaml", procHead+`inputs:
  who: { type: string }
steps:
  - { id: first, title: First, action: { type: cli.exec, command: "touch `+marker+` {{input.who}}" } }
  - { id: open, title: Open, action: { type: browser.goto, url: "http://127.0.0.1:1/" } }
`)
	code, stdout, stderr := runCLI(t, localEnv(map[string]string{"DART_NODE": filepath.Join(dir, "no-node")}), p, "--artifacts-dir", filepath.Join(dir, "rec"))
	assert.Equal(t, 2, code, stdout+stderr)
	assert.Contains(t, stderr, "who")
	assert.Contains(t, stderr, "browser steps need Node and Playwright")
	assert.NoFileExists(t, marker)
}

// A run, or a case, that uses no browser never runs node, which here
// would leave a file behind.
func TestPreflightNoBrowserNoNode(t *testing.T) {
	dir := t.TempDir()
	invoked := filepath.Join(dir, "node-ran")
	fake := writeFile(t, dir, "node", "#!/bin/sh\ntouch "+invoked+"\nexit 1\n")
	require.NoError(t, os.Chmod(fake, 0o755))
	p := writeFile(t, dir, "plain.yaml", "version: 1\nkind: procedure\nid: demo.plain\ntitle: Plain\n"+`sessions:
  api: { type: http }
steps:
  - { id: a, title: A, action: { type: cli.exec, command: "echo hi" } }
`)
	env := localEnv(map[string]string{"DART_NODE": fake})
	code, stdout, stderr := runCLI(t, env, p, "--artifacts-dir", filepath.Join(t.TempDir(), "rec"))
	require.Equal(t, 0, code, stdout+stderr)
	assert.NoFileExists(t, invoked)

	// dart test checks per case: the browser case is refused, nothing of
	// it runs, and the other case runs
	markerProc(t, dir, "demo.browser")
	suite := writeFile(t, dir, "suite.yaml", `version: 1
kind: suite
id: demo.suite
title: Demo
cases:
  - { id: plain, procedure: demo.plain }
  - { id: browser, procedure: demo.browser }
`)
	run := filepath.Join(t.TempDir(), "suite-rec")
	code, stdout, stderr = testCLI(t, context.Background(), env, suite, "--path", dir, "--artifacts-dir", run)
	assert.Equal(t, 5, code, stdout+stderr)
	_, res, _ := checkSuiteRecord(t, run)
	require.Len(t, res.Cases, 2)
	assert.Equal(t, "passed", string(res.Cases[0].Status))
	assert.True(t, res.Cases[1].Refused)
	assert.Contains(t, res.Cases[1].Error, "node --version: exit status 1; browser steps need Node and Playwright")
	assert.NoFileExists(t, filepath.Join(dir, "demo.browser.ran"))
	assert.FileExists(t, invoked, "the browser case's pre-flight ran node")
}
