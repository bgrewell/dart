package main

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A run with no browser step never starts Node: a missing one does not
// matter, and the record lists no driver and no helper log.
func TestRunWithoutBrowserNeverStartsNode(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: a, title: A, action: { type: cli.exec, command: "echo hi" } }
`)
	run := filepath.Join(dir, "rec")
	env := runTestEnv(map[string]string{"DART_NODE": filepath.Join(dir, "no-node"), "DART_PLAYWRIGHT_DIR": filepath.Join(dir, "none")})
	code, stdout, stderr := runCLI(t, env, p, "--artifacts-dir", run)
	require.Equal(t, 0, code, stdout+stderr)
	m, _ := checkRecord(t, run)
	assert.Empty(t, m.Drivers)
	for _, f := range m.Files {
		assert.NotEqual(t, "logs/browser-helper.log", f.Path)
	}
}

// A browser step that cannot find Node fails, saying how to set it up.
func TestRunBrowserWithoutNode(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: a, title: A, action: { type: browser.goto, url: "http://127.0.0.1:1/" } }
`)
	run := filepath.Join(dir, "rec")
	env := runTestEnv(map[string]string{"DART_NODE": filepath.Join(dir, "no-node")})
	code, stdout, stderr := runCLI(t, env, p, "--artifacts-dir", run)
	assert.Equal(t, 5, code, stdout+stderr)
	assert.Contains(t, stdout, `opening session "browser": running `+filepath.Join(dir, "no-node")+" --version")
	assert.Contains(t, stdout, "browser steps need Node and Playwright")
	m, _ := checkRecord(t, run)
	assert.Empty(t, m.Drivers, "the helper never answered")
}
