package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The cookie a sign-in sets, and the header a session sends from a
// secret: neither may reach the record.
const (
	sessionCookieValue = "c00kieV4lue-7d1e"
	sessionAPIKey      = "k3y-S3CRET-ab9"
)

// sessionServer signs in with a form POST to /login, which sets a session
// cookie and redirects to /api/whoami; /api/whoami answers who the cookie
// signs in, or 401. Every request must carry the API key header.
func sessionServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != sessionAPIKey {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/login":
			if r.PostFormValue("password") != "pw" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "fixture_session", Value: sessionCookieValue, Path: "/", HttpOnly: true})
			http.Redirect(w, r, "/api/whoami", http.StatusSeeOther)
		case "/api/whoami":
			w.Header().Set("Content-Type", "application/json")
			if c, err := r.Cookie("fixture_session"); err != nil || c.Value != sessionCookieValue {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error":"Sign in first"}`)
				return
			}
			_, _ = io.WriteString(w, `{"user":"admin"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

const sessionsBlock = `sessions:
  web:
    type: http
    base_url: "{{env.base}}"
    headers: { X-Api-Key: "{{secret.api_key}}" }
`

const signInProcedure = "version: 1\nkind: procedure\nid: sessions.sign-in\ntitle: Sign in, then ask who is signed in\n" + sessionsBlock + `steps:
  - id: sign-in
    title: Sign in
    action:
      type: http.request
      session: web
      method: POST
      url: /login
      headers: { Content-Type: application/x-www-form-urlencoded }
      body: "username=admin&password=pw"
    assert: [{ type: http.status, value: 200 }]
  - id: whoami
    title: Ask who is signed in
    action: { type: http.request, session: web, url: /api/whoami }
    assert:
      - { type: http.status, value: 200 }
      - { type: json.contains, path: $.user, value: admin }
    outputs:
      user: $.user
      status: { path: $.status, from: response }
      type: { path: "$.headers['Content-Type']", from: response }
  - id: outside
    title: A request outside the session has no cookie
    action: { type: http.request, url: "{{env.base}}/api/whoami", headers: { X-Api-Key: "{{secret.api_key}}" } }
    assert: [{ type: http.status, value: 401 }]
`

const freshProcedure = "version: 1\nkind: procedure\nid: sessions.fresh\ntitle: A new run starts signed out\n" + sessionsBlock + `steps:
  - id: whoami
    title: Ask who is signed in
    action: { type: http.request, session: web, url: /api/whoami }
    assert: [{ type: http.status, value: 401 }]
`

// A login flow through dart run: the cookie the sign-in sets is sent on
// the next step, the sessions are recorded, and no cookie value or
// secret header reaches the record.
func TestRunHTTPSessionLoginFlow(t *testing.T) {
	srv := sessionServer(t)
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", signInProcedure)
	run := filepath.Join(dir, "rec")
	env := localEnv(map[string]string{"DART_SECRET_API_KEY": sessionAPIKey})
	code, stdout, stderr := runCLI(t, env, p, "--env-value", "base="+srv.URL, "--artifacts-dir", run, "-v")
	require.Equal(t, 0, code, stdout+stderr)

	m, res := checkRecord(t, run)
	require.Len(t, res.Sessions, 1)
	assert.Equal(t, "web", res.Sessions[0].Name)
	assert.Equal(t, "http", res.Sessions[0].Kind)
	assert.Equal(t, "sign-in", res.Sessions[0].Step)
	require.Len(t, m.Sessions, 1)
	assert.Equal(t, "web", m.Sessions[0].Name)
	assert.Equal(t, "http", m.Sessions[0].Kind)
	assert.Equal(t, map[string]any{"user": "admin", "status": float64(200), "type": "application/json"}, res.Steps[1].Outputs)
	// The observed response is the one the redirect led to, which sets
	// no cookie of its own
	assert.Empty(t, res.Steps[0].Action.Observation.HTTP.CookiesSet)
	assert.Equal(t, "web", res.Steps[0].Action.Observation.HTTP.Session)
	assert.Contains(t, m.Secrets, "api_key")

	var types []string
	for _, e := range readEvents(t, run) {
		if s, _ := e["session"].(string); s != "" {
			types = append(types, e["type"].(string)+" "+s+" "+e["status"].(string))
			assert.Equal(t, map[string]any{"kind": "http"}, e["value"])
		}
	}
	assert.Equal(t, []string{"session.opened web open", "session.closed web closed"}, types)

	require.NoError(t, filepath.WalkDir(run, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.NotContains(t, string(data), sessionCookieValue, "%s holds the session cookie", path)
		assert.NotContains(t, string(data), sessionAPIKey, "%s holds the secret header", path)
		return nil
	}))
	assert.NotContains(t, stdout+stderr, sessionCookieValue)
}

// A run that opens no session records none: results.json and the
// manifest have no sessions key, as before sessions existed.
func TestRunWithoutSessionsRecordsNone(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: a, title: A, action: { type: cli.exec, command: "echo a" } }
`)
	run := filepath.Join(dir, "rec")
	code, stdout, stderr := runCLI(t, runTestEnv(nil), p, "--artifacts-dir", run)
	require.Equal(t, 0, code, stdout+stderr)
	for _, f := range []string{"results.json", "manifest.json"} {
		data, err := os.ReadFile(filepath.Join(run, f))
		require.NoError(t, err)
		var v map[string]any
		require.NoError(t, json.Unmarshal(data, &v))
		assert.NotContains(t, v, "sessions", f)
	}
	for _, e := range readEvents(t, run) {
		assert.False(t, strings.HasPrefix(e["type"].(string), "session."))
	}
}

// dart test gives each case sessions of its own: a case that runs after
// one that signed in starts signed out.
func TestTestSessionsArePerCase(t *testing.T) {
	srv := sessionServer(t)
	dir := t.TempDir()
	writeFile(t, dir, "sign-in.yaml", signInProcedure)
	writeFile(t, dir, "fresh.yaml", freshProcedure)
	suite := writeFile(t, dir, "suite.yaml", `version: 1
kind: suite
id: sessions.suite
title: Sessions do not outlive their case
cases:
  - { id: first, procedure: sessions.sign-in }
  - { id: second, procedure: sessions.fresh }
`)
	run := filepath.Join(t.TempDir(), "suite")
	env := localEnv(map[string]string{"DART_SECRET_API_KEY": sessionAPIKey})
	code, stdout, stderr := testCLI(t, context.Background(), env, suite, "--path", dir, "--env-value", "base="+srv.URL, "--artifacts-dir", run)
	require.Equal(t, 0, code, stdout+stderr)
	_, res, _ := checkSuiteRecord(t, run)
	require.Len(t, res.Cases, 2)
	for _, c := range res.Cases {
		assert.Equal(t, "pass", c.Verdict, c.ID)
		_, cres := checkRecord(t, c.RunDir)
		require.Len(t, cres.Sessions, 1, c.ID)
	}
}

// dart validate reports session mistakes at their place.
func TestValidateSessions(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "p.yaml", procHead+`sessions:
  web: { type: http, base_url: /relative }
  ui: { type: browser }
steps:
  - { id: a, title: A, action: { type: http.request, session: web, url: /x } }
  - { id: b, title: B, action: { type: http.request, session: wbe, url: /x } }
  - { id: c, title: C, action: { type: http.request, url: /relative-is-fine-here } }
`)
	var out, errOut strings.Builder
	code := runValidate([]string{dir}, &out, &errOut)
	text := out.String() + errOut.String()
	assert.Equal(t, 2, code, text)
	for _, want := range []string{
		`p.yaml:6:22: error: session "web" (http): base_url "/relative" must be an absolute http or https URL`,
		`p.yaml:7:15: error: session "ui": the browser session type arrives in a later Phase 2 PR, with the browser actions`,
		`p.yaml:10:54: error: step "b" uses session "wbe", which the procedure does not declare under sessions: (it can name http, ui, web)`,
	} {
		assert.Contains(t, text, want)
	}
	assert.NotContains(t, text, "relative-is-fine-here")
}

// A reference in a session's parameters that cannot resolve refuses the
// run in pre-flight, with the other problems, before any step runs; a
// session no step uses is not checked.
func TestRunPreflightResolvesSessionReferences(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "pre")
	p := writeFile(t, dir, "p.yaml", procHead+`sessions:
  web:
    type: http
    base_url: "{{env.base}}"
    headers: { X-Api-Key: "{{secret.missing_xyz}}" }
  idle: { type: http, headers: { X-Other: "{{secret.never_used}}" } }
steps:
  - { id: one, title: One, action: { type: cli.exec, command: "touch `+marker+`" } }
  - { id: two, title: Two, action: { type: http.request, session: web, url: /x } }
`)
	code, stdout, stderr := runCLI(t, runTestEnv(nil), p, "--env-value", "base=http://127.0.0.1:1")
	assert.Equal(t, 2, code, stdout+stderr)
	_, err := os.Stat(marker)
	assert.True(t, os.IsNotExist(err), "no step ran")
	assert.Contains(t, stderr, "secret.missing_xyz")
	assert.Contains(t, stderr, "nothing ran")
	assert.NotContains(t, stderr, "never_used", "an unused session is not checked")

	// Reported together with the other pre-flight problems
	code, _, stderr = runCLI(t, runTestEnv(nil), p)
	assert.Equal(t, 2, code)
	assert.Contains(t, stderr, "env.base is not set")
	assert.Contains(t, stderr, "secret.missing_xyz")
}
