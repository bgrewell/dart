package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A run without sessions records the response headers with their
// credentials masked: Set-Cookie keeps the cookie's name and attributes,
// Authorization and Proxy-Authorization become ***. Nothing in the
// record holds the values, and the assertions still judge them.
func TestRunMasksCredentialHeaders(t *testing.T) {
	const cookie, auth, proxy = "c00kie-9q7", "Bearer t0ken-4x2", "Basic pr0xy-8z1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Set-Cookie", "sid="+cookie+"; Path=/; HttpOnly")
		w.Header().Set("Authorization", auth)
		w.Header().Set("Proxy-Authorization", proxy)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - id: call
    title: A call whose response sets a cookie
    action: { type: http.request, url: "{{env.base}}/" }
    assert:
      - { type: http.header, name: set-cookie, matches: "^sid=[a-z0-9-]+; Path=/" }
      - { type: http.header, name: Authorization, equals: "wrong" }
`)
	run := filepath.Join(dir, "rec")
	code, stdout, stderr := runCLI(t, runTestEnv(nil), p, "--env-value", "base="+srv.URL, "--artifacts-dir", run, "-v")
	require.Equal(t, 1, code, "the second assertion fails: "+stdout+stderr)
	_, res := checkRecord(t, run)
	h := res.Steps[0].Action.Observation.HTTP.Headers
	assert.Equal(t, "sid=***; Path=/; HttpOnly", h["Set-Cookie"])
	assert.Equal(t, "***", h["Authorization"])
	assert.Equal(t, "***", h["Proxy-Authorization"])
	assert.Equal(t, "application/json", h["Content-Type"])
	assert.Equal(t, "passed", string(res.Steps[0].Assertions[0].Status), "the assertion judged the real value")
	assert.Equal(t, `Authorization: "***"`, res.Steps[0].Assertions[1].Actual)

	files := 0
	require.NoError(t, filepath.WalkDir(run, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		for _, secret := range []string{cookie, "t0ken-4x2", "pr0xy-8z1"} {
			assert.NotContains(t, string(data), secret, path)
		}
		return nil
	}))
	assert.GreaterOrEqual(t, files, 4)
	for _, secret := range []string{cookie, "t0ken-4x2", "pr0xy-8z1"} {
		assert.NotContains(t, stdout+stderr, secret)
	}
}
