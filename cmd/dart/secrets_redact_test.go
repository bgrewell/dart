package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every secret a run could read is redacted, referenced or not: one from
// the secrets file used as the operator's name, and one from a
// DART_SECRET_ variable that a command prints from its environment.
func TestUnreferencedSecretsAreRedacted(t *testing.T) {
	const fileSecret, envSecret = "op-Fi1e-S3cret", "env-V4r-S3cret"
	t.Setenv("DART_SECRET_UNUSED_TOKEN", envSecret)
	dir := t.TempDir()
	secrets := writeFile(t, dir, "secrets.yaml", "never_used: "+fileSecret+"\n")
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: m, title: M, manual: { instructions: Check it } }
  - id: leak
    title: Leak
    action: { type: cli.exec, command: "echo token=$DART_SECRET_UNUSED_TOKEN by `+fileSecret+`" }
    assert: [{ type: cli.contains, value: token= }]
`)
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			env := interactive("yes\n")
			env.lookupEnv = os.LookupEnv
			env.environ = os.Environ
			run := filepath.Join(t.TempDir(), "rec")
			code, stdout, stderr := runCLI(t, env, p, "--secrets", secrets, "--operator", fileSecret,
				"--artifacts-dir", run, "--format", format, "--color", "never")
			require.Equal(t, 0, code, stdout+stderr)
			for _, s := range []string{fileSecret, envSecret} {
				assert.NotContains(t, stdout, s)
				assert.NotContains(t, stderr, s)
				assertNoSecret(t, run, s)
			}
			_, res := checkRecord(t, run)
			assert.Equal(t, "***", res.Steps[0].Confirmation.Operator)
			found := false
			require.NoError(t, filepath.WalkDir(run, func(path string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					data, readErr := os.ReadFile(path)
					found = found || (readErr == nil && strings.Contains(string(data), "token=*** by ***"))
				}
				return err
			}))
			assert.True(t, found, "the command's output is recorded, redacted")
		})
	}
}
