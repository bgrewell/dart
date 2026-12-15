//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The playwright script example creates a deployment on the page the
// browser steps signed in on, and the step after it sees the deployment.
// A second run with the same name: the script claims name-taken, which
// the page confirms. The record keeps the script, its file and its log,
// and never the password.
func TestRunBrowserScriptExample(t *testing.T) {
	pwDir := needBrowser(t)
	const password = "pw-S3CRET-script-3"
	url := startFixtureApp(t, password)
	dir := t.TempDir()
	env := localEnv(map[string]string{"DART_SECRET_FIXTURE_ADMIN_PASSWORD": password, "DART_PLAYWRIGHT_DIR": pwDir})
	const example = "../../examples/procedures/browser-script.yaml"

	one := filepath.Join(dir, "one")
	code, stdout, stderr := runCLI(t, env, example, "--env-value", "app_url="+url, "--input", "name=campus-1", "--artifacts-dir", one)
	require.Equal(t, 0, code, stdout+stderr)
	assert.Contains(t, stdout, "outcome created")
	assert.Contains(t, stdout, `✓ browser.visible (role cell "campus-1" (exact) visible)`)
	_, res := checkRecord(t, one)
	var create, listed = res.Steps[4], res.Steps[5]
	assert.Equal(t, "create", create.ID)
	assert.Regexp(t, `^dep-\d{4}$`, create.Outputs["id"])
	obs := create.Action.Observation
	require.NotNil(t, obs.Script)
	assert.Equal(t, "./scripts/deployments.mjs#createDeployment", obs.Script.Playwright)
	assert.Equal(t, "ui", obs.Script.Session)
	assert.Equal(t, "listed", listed.ID)
	assert.Equal(t, "passed", string(listed.Status))
	for _, f := range []string{"files/create/created.json", "logs/create.stderr.log"} {
		_, err := os.Stat(filepath.Join(one, f))
		assert.NoError(t, err, f)
	}
	// The definitions keep the procedure and its script, under their path
	// in the repository, or another where there is none
	var kept []string
	require.NoError(t, filepath.WalkDir(filepath.Join(one, "definitions"), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			kept = append(kept, filepath.Base(path))
		}
		return err
	}))
	assert.ElementsMatch(t, []string{"browser-script.yaml", "deployments.mjs"}, kept)
	log, err := os.ReadFile(filepath.Join(one, "logs/create.stderr.log"))
	require.NoError(t, err)
	assert.Equal(t, "creating deployment campus-1\n", string(log))

	two := filepath.Join(dir, "two")
	code, stdout, stderr = runCLI(t, env, example, "--env-value", "app_url="+url, "--input", "name=campus-1", "--artifacts-dir", two)
	assert.Equal(t, 1, code, "an outcome other than the one expected exits 1: %s", stdout+stderr)
	assert.Contains(t, stdout, "ended with outcome name-taken (expected created)")
	code, stdout, stderr = runCLI(t, env, example, "--env-value", "app_url="+url, "--input", "name=campus-1", "--expect-outcome", "name-taken",
		"--artifacts-dir", filepath.Join(dir, "three"))
	require.Equal(t, 0, code, stdout+stderr)
	assert.Contains(t, stdout, "outcome name-taken passed")
	for _, run := range []string{one, two, filepath.Join(dir, "three")} {
		assertNoSecretInRecord(t, run, password)
	}
	assertNoHelperLeft(t)
}
