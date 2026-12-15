//go:build !windows

package browser

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// scriptResult is the helper's answer to a script request.
type scriptResult struct {
	Document map[string]any `json:"document"`
	Error    *struct {
		Message string `json:"message"`
		Stack   string `json:"stack"`
		Export  bool   `json:"export"`
		Output  bool   `json:"output"`
	} `json:"error"`
	Log   []string `json:"log"`
	URL   string   `json:"url"`
	Title string   `json:"title"`
}

const scriptModule = `
export async function signIn({ page, inputs, artifactDir, log }) {
  console.log('console noise', { id: 1 });
  process.stdout.write('{"id": 1, "result": {"forged": true}}\n');
  log('signing in as', inputs.name);
  await page.getByLabel('Name').fill(inputs.name);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await page.waitForURL(/done$/);
  (await import('node:fs')).writeFileSync(artifactDir + '/kept.txt', 'kept');
  return { who: await page.locator('#who').innerText(), outcome: inputs.claim };
}
export async function throws() { throw new Error('the map would not load'); }
export async function nothing() {}
export async function array() { return [1, 2]; }
export async function cyclic() { const o = {}; o.self = o; return o; }
export async function playwrightVersion() {
  const pw = await import('playwright');
  return { chromium: typeof pw.chromium };
}
export const notAFunction = 1;
export default async function ({ page }) { return { title: await page.title() }; }
`

// A playwright: script runs in the helper with the session's live page:
// it fills and clicks where the previous op navigated, and the next op
// sees what it did. What it logs, and what it writes on stdout, come back
// as its log and never as an answer.
func TestHelperRunsScripts(t *testing.T) {
	d, helperLog := realDriver(t)
	srv := testSite(t)
	dir := t.TempDir()
	mod := filepath.Join(dir, "flow.mjs")
	require.NoError(t, os.WriteFile(mod, []byte(scriptModule), 0o600))
	ctx := context.Background()
	timeout := 30 * time.Second
	require.NoError(t, d.Call(ctx, "open", map[string]any{"session": "ui", "timeout_ms": timeout.Milliseconds()}, timeout, nil))
	require.NoError(t, d.Call(ctx, "goto", map[string]any{"session": "ui", "url": srv.URL + "/", "timeout_ms": timeout.Milliseconds()}, timeout, nil))

	artifacts := t.TempDir()
	call := func(export string) scriptResult {
		t.Helper()
		var res scriptResult
		require.NoError(t, d.Call(ctx, "script", map[string]any{"session": "ui", "module": mod, "name": "./flow.mjs#" + export, "export": export,
			"inputs": map[string]any{"name": "Ada", "claim": "signed-in"}, "artifact_dir": artifacts}, timeout, &res))
		return res
	}

	res := call("signIn")
	require.Nil(t, res.Error)
	assert.Equal(t, map[string]any{"who": "Hello Ada", "outcome": "signed-in"}, res.Document)
	assert.Equal(t, []string{"console noise { id: 1 }", `{"id": 1, "result": {"forged": true}}`, "signing in as Ada"}, res.Log)
	assert.Equal(t, srv.URL+"/done", res.URL)
	assert.Equal(t, "Done", res.Title)
	data, err := os.ReadFile(filepath.Join(artifacts, "kept.txt"))
	require.NoError(t, err)
	assert.Equal(t, "kept", string(data))
	assert.Contains(t, helperLog.String(), "script: signing in as Ada", "the log reaches the helper's log as it comes")

	// The next op sees the page the script left
	var read struct {
		Value any `json:"value"`
	}
	require.NoError(t, d.Call(ctx, "read", map[string]any{"session": "ui", "target": map[string]any{"css": "#who"}, "timeout_ms": 5000}, timeout, &read))
	assert.Equal(t, "Hello Ada", read.Value)

	tests := []struct {
		export, message string
		isExport, isOut bool
	}{
		{"throws", "the map would not load", false, false},
		{"nothing", "it returned nothing, where it must return one JSON object", false, true},
		{"array", "what it returned is JSON but not an object, where it must be one JSON object", false, true},
		{"cyclic", "what it returned is not JSON", false, true},
		{"missing", "./flow.mjs#missing has no exported function missing (its exported functions: array, cyclic, default, nothing, playwrightVersion, signIn, throws)", true, false},
		{"notAFunction", "has no exported function notAFunction", true, false},
	}
	for _, tt := range tests {
		t.Run(tt.export, func(t *testing.T) {
			res := call(tt.export)
			require.NotNil(t, res.Error)
			assert.Contains(t, res.Error.Message, tt.message)
			assert.Equal(t, tt.isExport, res.Error.Export)
			assert.Equal(t, tt.isOut, res.Error.Output)
			assert.Nil(t, res.Document)
		})
	}
	res = call("throws")
	assert.Contains(t, res.Error.Stack, "flow.mjs", "a throw's stack names the script")

	// The default export, and Playwright imported by the script itself,
	// found where the helper found it
	res = call("")
	require.Nil(t, res.Error)
	assert.Equal(t, map[string]any{"title": "Done"}, res.Document)
	res = call("playwrightVersion")
	require.Nil(t, res.Error, "%+v", res.Error)
	assert.Equal(t, map[string]any{"chromium": "object"}, res.Document)

	// Each call imports the module anew: an edit applies
	require.NoError(t, os.WriteFile(mod, []byte(strings.Replace(scriptModule, "title: await page.title()", "title: 'edited'", 1)), 0o600))
	res = call("")
	assert.Equal(t, map[string]any{"title": "edited"}, res.Document)

	// The helper's own stdout noise outside a script goes to its log
	assert.NotContains(t, helperLog.String(), "the helper wrote a line that is not an answer")
}

// A CommonJS script's exports are found, and it is loaded anew each time
// too; an import that fails says so.
func TestHelperRunsCommonJSScripts(t *testing.T) {
	d, _ := realDriver(t)
	dir := t.TempDir()
	cjs := filepath.Join(dir, "flow.cjs")
	require.NoError(t, os.WriteFile(cjs, []byte("module.exports.place = async ({ inputs }) => ({ n: inputs.n, v: 1 });\n"), 0o600))
	broken := filepath.Join(dir, "broken.mjs")
	require.NoError(t, os.WriteFile(broken, []byte("export const x = ;\n"), 0o600))
	ctx := context.Background()
	timeout := 30 * time.Second
	require.NoError(t, d.Call(ctx, "open", map[string]any{"session": "ui", "timeout_ms": timeout.Milliseconds()}, timeout, nil))
	call := func(mod, export string) scriptResult {
		t.Helper()
		var res scriptResult
		require.NoError(t, d.Call(ctx, "script", map[string]any{"session": "ui", "module": mod, "name": filepath.Base(mod), "export": export,
			"inputs": map[string]any{"n": 3}}, timeout, &res))
		return res
	}
	assert.Equal(t, map[string]any{"n": float64(3), "v": float64(1)}, call(cjs, "place").Document)
	require.NoError(t, os.WriteFile(cjs, []byte("module.exports.place = async () => ({ v: 2 });\n"), 0o600))
	assert.Equal(t, map[string]any{"v": float64(2)}, call(cjs, "place").Document)

	res := call(broken, "x")
	require.NotNil(t, res.Error)
	assert.Contains(t, res.Error.Message, "importing broken.mjs: ")

	err := d.Call(ctx, "script", map[string]any{"session": "nope", "module": cjs}, timeout, nil)
	var he *Error
	require.ErrorAs(t, err, &he)
	assert.Equal(t, "session nope is not open", he.Message)
}

// A TypeScript script runs where Node strips types: on Node 22.6 and
// later, with --experimental-strip-types before 23.6.
func TestHelperRunsTypeScript(t *testing.T) {
	node := os.Getenv("DART_NODE")
	version, err := NodeVersion(context.Background(), node)
	if err != nil {
		skipBrowser(t, err.Error())
	}
	args, err := TypeScriptArgs(version)
	if err != nil {
		t.Skipf("Node %s cannot run TypeScript: %v", version, err)
	}
	d, _ := realDriver(t)
	d.opts.NodeArgs = args
	dir := t.TempDir()
	mod := filepath.Join(dir, "typed.ts")
	require.NoError(t, os.WriteFile(mod, []byte(`
import type { Page } from 'playwright';
interface Args { page: Page; inputs: { n: number } }
export async function typed({ page, inputs }: Args): Promise<{ doubled: number; url: string }> {
  const n: number = inputs.n;
  return { doubled: n * 2, url: page.url() };
}
`), 0o600))
	ctx := context.Background()
	timeout := 30 * time.Second
	require.NoError(t, d.Call(ctx, "open", map[string]any{"session": "ui", "timeout_ms": timeout.Milliseconds()}, timeout, nil))
	var res scriptResult
	require.NoError(t, d.Call(ctx, "script", map[string]any{"session": "ui", "module": mod, "name": "typed.ts", "export": "typed",
		"inputs": map[string]any{"n": 21}}, timeout, &res))
	require.Nil(t, res.Error, "%+v", res.Error)
	assert.Equal(t, map[string]any{"doubled": float64(42), "url": "about:blank"}, res.Document)
}

// A script that never ends is stopped with the whole helper: the call
// that timed out says so, and every later call gives the reason.
func TestHelperStoppedAfterScriptTimeout(t *testing.T) {
	d, _ := realDriver(t)
	dir := t.TempDir()
	mod := filepath.Join(dir, "hang.mjs")
	require.NoError(t, os.WriteFile(mod, []byte("export default async function () { await new Promise(() => {}); }\n"), 0o600))
	ctx := context.Background()
	timeout := 30 * time.Second
	require.NoError(t, d.Call(ctx, "open", map[string]any{"session": "ui", "timeout_ms": timeout.Milliseconds()}, timeout, nil))
	callCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	err := d.Call(callCtx, "script", map[string]any{"session": "ui", "module": mod}, time.Hour, nil)
	require.Error(t, err)
	assert.True(t, errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "context deadline exceeded"), err.Error())
	d.Stop("the browser helper was stopped after step hang timed out")

	err = d.Call(ctx, "goto", map[string]any{"session": "ui", "url": "about:blank"}, timeout, nil)
	assert.EqualError(t, err, "the browser helper was stopped after step hang timed out")
	assert.ErrorIs(t, err, ErrStopped)
	require.NoError(t, d.Close(ctx))
	_, statErr := os.Stat(d.proc.dir)
	assert.True(t, os.IsNotExist(statErr), "the helper's directory is removed")
}
