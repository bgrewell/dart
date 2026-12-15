package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// In a session, assertions judge the Set-Cookie the sign-in got, as it
// was; the record still leaves it out, names the cookies set, and shows a
// failing assertion's value masked.
func TestRunSessionAssertsSetCookie(t *testing.T) {
	srv := sessionServer(t)
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", "version: 1\nkind: procedure\nid: sessions.cookie\ntitle: Sign in and check the cookie\n"+sessionsBlock+`steps:
  - id: sign-in
    title: Sign in, without following the redirect
    action:
      type: http.request
      session: web
      method: POST
      url: /login
      follow_redirects: false
      headers: { Content-Type: application/x-www-form-urlencoded }
      body: "username=admin&password=pw"
    assert:
      - { type: http.status, value: 303 }
      - { type: http.header, name: Set-Cookie, exists: true }
      - { type: http.header, name: set-cookie, matches: ^fixture_session= }
      - { type: json.matches, from: response, path: "$.headers['Set-Cookie']", pattern: HttpOnly }
  - id: whoami
    title: The session sends it
    action: { type: http.request, session: web, url: /api/whoami }
    assert: [{ type: http.status, value: 200 }]
  - id: wrong
    title: A failing check shows the cookie masked
    action: { type: http.request, session: web, method: POST, url: /login, follow_redirects: false, headers: { Content-Type: application/x-www-form-urlencoded }, body: "username=admin&password=pw" }
    assert:
      - { type: http.header, name: Set-Cookie, equals: "fixture_session=other" }
      - { type: json.equals, from: response, path: "$.headers['Set-Cookie']", value: nope }
`)
	run := filepath.Join(dir, "rec")
	env := localEnv(map[string]string{"DART_SECRET_API_KEY": sessionAPIKey})
	code, stdout, stderr := runCLI(t, env, p, "--env-value", "base="+srv.URL, "--artifacts-dir", run, "-v")
	require.Equal(t, 1, code, stdout+stderr)
	_, res := checkRecord(t, run)
	assert.Equal(t, "passed", string(res.Steps[0].Status), stdout)
	assert.Equal(t, "passed", string(res.Steps[1].Status), stdout)
	assert.Equal(t, "failed", string(res.Steps[2].Status))
	sign := res.Steps[0].Action.Observation.HTTP
	assert.Equal(t, []string{"fixture_session"}, sign.CookiesSet)
	assert.NotContains(t, sign.Headers, "Set-Cookie", "the record leaves a session's Set-Cookie out")
	wrong := res.Steps[2].Assertions
	require.Len(t, wrong, 2)
	assert.Equal(t, `Set-Cookie: "fixture_session=***; Path=/; HttpOnly"`, wrong[0].Actual)
	assert.Contains(t, wrong[1].Actual, "fixture_session=***")
	assert.NotContains(t, stdout+stderr, sessionCookieValue)
	require.NoError(t, filepath.WalkDir(run, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.NotContains(t, string(data), sessionCookieValue, path)
		return nil
	}))
}
