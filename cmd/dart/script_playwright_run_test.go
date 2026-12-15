//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/browser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const playwrightScripts = `
export async function claims({ inputs }) { return { outcome: inputs.outcome }; }
export async function throws({ inputs }) { throw new Error('the map would not load for ' + inputs.who); }
export async function noisy({ page, log }) {
  console.log('{"id": 2, "result": {}}');
  process.stdout.write('more noise\n');
  console.error('on stderr');
  log('logged');
  return { url: page.url() };
}
export async function hangs({ log }) { log('about to hang'); await new Promise(() => {}); }
`

// What a playwright script does wrong fails its step, exit 5: a claim of
// an outcome the step does not decide, a throw, whose message is
// redacted, and a function that does not end in time, which stops the
// helper and leaves nothing running. What it writes on stdout breaks
// nothing.
func TestRunPlaywrightScriptFailures(t *testing.T) {
	pwDir := needBrowser(t)
	const secret = "S3CRET-thrown-5"
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "flow.mjs"), []byte(playwrightScripts), 0o600))
	env := localEnv(map[string]string{"DART_PLAYWRIGHT_DIR": pwDir, "DART_SECRET_WHO": secret})
	head := procHead + `outcomes:
  done: { default: true }
  stuck: {}
`
	flags := `idempotent: true, mutates: false, destructive: false`
	tests := []struct {
		name  string
		steps string
		code  int
		want  []string
	}{
		{
			name:  "a claim the step does not decide",
			steps: `  - { id: s, title: S, script: { playwright: ./flow.mjs#claims, inputs: { outcome: other }, ` + flags + ` }, decide: [stuck] }`,
			code:  5,
			want:  []string{`script claimed outcome "other", which step "s" does not decide (decides: stuck)`},
		},
		{
			name:  "a claim it decides",
			steps: `  - { id: s, title: S, script: { playwright: ./flow.mjs#claims, inputs: { outcome: stuck }, ` + flags + ` }, decide: [stuck] }`,
			code:  1,
			want:  []string{"ended with outcome stuck (expected done)"},
		},
		{
			name:  "a throw",
			steps: `  - { id: s, title: S, script: { playwright: ./flow.mjs#throws, inputs: { who: "{{secret.who}}" }, ` + flags + `, retries: 1, retry_delay: 10ms } }`,
			code:  5,
			want:  []string{"script ./flow.mjs#throws threw: the map would not load for *** (after 2 tries)"},
		},
		{
			name:  "noise",
			steps: `  - { id: s, title: S, script: { playwright: ./flow.mjs#noisy, ` + flags + ` }, assert: [{ type: json.equals, path: $.url, value: about:blank }] }`,
			code:  0,
		},
		{
			name: "a timeout",
			steps: `  - { id: s, title: S, script: { playwright: ./flow.mjs#hangs, timeout: 1s, ` + flags + `, retries: 2 } }
  - { id: after, title: After, action: { type: browser.goto, url: "about:blank" } }`,
			code: 5,
			want: []string{"script ./flow.mjs#hangs timed out after 1s: the browser helper was stopped"},
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := writeFile(t, dir, "p.yaml", head+"steps:\n"+tt.steps+"\n")
			run := filepath.Join(dir, "run", string(rune('a'+i)))
			code, stdout, stderr := runCLI(t, env, p, "--artifacts-dir", run)
			require.Equal(t, tt.code, code, stdout+stderr)
			for _, w := range tt.want {
				assert.Contains(t, stdout+stderr, w)
			}
			assertNoSecretInRecord(t, run, secret)
			assertNoHelperLeft(t)
		})
	}

	// The noisy script's log has what it logged and wrote on stdout; the
	// timed-out one's reached the helper's log before it was stopped,
	// and its session closed without error
	log, err := os.ReadFile(filepath.Join(dir, "run", "d", "logs", "s.stderr.log"))
	require.NoError(t, err)
	assert.Equal(t, "{\"id\": 2, \"result\": {}}\nmore noise\nlogged\n", string(log))
	helperLog, err := os.ReadFile(filepath.Join(dir, "run", "e", "logs", "browser-helper.log"))
	require.NoError(t, err)
	assert.Contains(t, string(helperLog), "script: about to hang")
	var closed []string
	for _, e := range readEvents(t, filepath.Join(dir, "run", "e")) {
		if e["type"] == "session.closed" {
			closed = append(closed, e["status"].(string))
		}
	}
	assert.Equal(t, []string{"closed"}, closed)
	_, res := checkRecord(t, filepath.Join(dir, "run", "e"))
	assert.Equal(t, "skipped", string(res.Steps[1].Status))
}

// A TypeScript script runs where Node strips types.
func TestRunPlaywrightTypeScript(t *testing.T) {
	pwDir := needBrowser(t)
	version, err := browser.NodeVersion(context.Background(), os.Getenv("DART_NODE"))
	require.NoError(t, err)
	if _, err := browser.TypeScriptArgs(version); err != nil {
		t.Skipf("Node %s cannot run TypeScript: %v", version, err)
	}
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "typed.ts"), []byte(`
import type { Page } from 'playwright';
export default async function ({ page, inputs }: { page: Page; inputs: { n: number } }): Promise<Record<string, unknown>> {
  const doubled: number = inputs.n * 2;
  return { doubled, url: page.url() };
}
`), 0o600))
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - id: s
    title: S
    script: { playwright: ./typed.ts, inputs: { n: 21 }, idempotent: true, mutates: false, destructive: false }
    assert: [{ type: json.equals, path: $.doubled, value: 42 }]
`)
	code, stdout, stderr := runCLI(t, localEnv(map[string]string{"DART_PLAYWRIGHT_DIR": pwDir}), p, "--artifacts-dir", filepath.Join(dir, "rec"))
	require.Equal(t, 0, code, stdout+stderr)
	assertNoHelperLeft(t)
}

// Pre-flight refuses a TypeScript script on a Node too old to strip its
// types, before anything runs; JavaScript is not asked about.
func TestRunPlaywrightTypeScriptNeedsNode(t *testing.T) {
	dir := t.TempDir()
	node := filepath.Join(dir, "node")
	require.NoError(t, os.WriteFile(node, []byte("#!/bin/sh\necho v20.18.0\n"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "typed.ts"), []byte("export default async () => ({})\n"), 0o600))
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: s, title: S, script: { playwright: ./typed.ts, idempotent: true, mutates: false, destructive: false } }
`)
	code, stdout, stderr := runCLI(t, localEnv(map[string]string{"DART_NODE": node}), p, "--artifacts-dir", filepath.Join(dir, "rec"))
	assert.Equal(t, 2, code, stdout+stderr)
	assert.Contains(t, strings.ReplaceAll(stdout+stderr, "\n", " "), "TypeScript playwright: scripts need Node 22.6 or later; this is Node 20.18.0; use .js/.mjs or upgrade")
}
