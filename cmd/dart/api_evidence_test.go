package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readExchange(t *testing.T, path string) engine.APIExchange {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var ex engine.APIExchange
	require.NoError(t, json.Unmarshal(data, &ex))
	return ex
}

// Each http.request writes api/<step>.json: the request as sent and the
// response it got, credentials masked and secrets redacted, listed in
// the manifest and on the step's events.
func TestRunWritesAPIEvidence(t *testing.T) {
	const password = "pw&S3CRET=1 x"
	big := strings.Repeat("z", engine.MaxAPIBody+5)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			_ = r.ParseForm()
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "c00kie-31x", Path: "/"})
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"user":"`+r.PostForm.Get("username")+`"}`)
		case "/big":
			_, _ = io.WriteString(w, big)
		case "/moved":
			http.Redirect(w, r, "/login", http.StatusSeeOther)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`sessions:
  web: { type: http, base_url: "{{env.base}}" }
steps:
  - id: sign-in
    title: Sign in with a form
    action:
      type: http.request
      session: web
      method: POST
      url: /login
      query: { lang: en }
      headers: { Authorization: "Bearer {{secret.token}}" }
      form: { username: admin, password: "{{secret.password}}" }
    assert: [{ type: http.status, value: 200 }]
  - id: again
    title: The cookie goes back
    action: { type: http.request, session: web, url: /moved, follow_redirects: false }
    assert: [{ type: http.status, value: 303 }]
  - id: big
    title: A large body
    action: { type: http.request, url: "{{env.base}}/big" }
  - id: unreachable
    title: A request that gets no response
    action: { type: http.request, url: "http://127.0.0.1:1/nothing" }
`)
	run := filepath.Join(dir, "rec")
	env := localEnv(map[string]string{"DART_SECRET_PASSWORD": password, "DART_SECRET_TOKEN": "t0k3n-77"})
	code, stdout, stderr := runCLI(t, env, p, "--env-value", "base="+srv.URL, "--artifacts-dir", run)
	require.Equal(t, 5, code, "the unreachable step errors: "+stdout+stderr)
	m, _ := checkRecord(t, run)

	ex := readExchange(t, filepath.Join(run, "api", "sign-in.json"))
	assert.Equal(t, "sign-in", ex.Step)
	assert.Equal(t, "web", ex.Session)
	assert.Equal(t, "POST", ex.Request.Method)
	assert.Equal(t, srv.URL+"/login?lang=en", ex.Request.URL)
	assert.Equal(t, []string{"***"}, ex.Request.Headers["Authorization"])
	assert.Equal(t, []string{"application/x-www-form-urlencoded"}, ex.Request.Headers["Content-Type"])
	require.NotNil(t, ex.Request.Body)
	assert.Equal(t, "password=***&username=admin", ex.Request.Body.Text)
	require.NotNil(t, ex.Response)
	assert.Equal(t, 200, ex.Response.Status)
	assert.Equal(t, []string{"sid=***; Path=/"}, ex.Response.Headers["Set-Cookie"])
	assert.Equal(t, `{"user":"admin"}`, ex.Response.Body.Text)
	assert.Empty(t, ex.Response.URL, "no redirect")

	ex = readExchange(t, filepath.Join(run, "api", "again.json"))
	assert.Equal(t, []string{"sid=***"}, ex.Request.Headers["Cookie"], "the session's cookie, masked")
	assert.Equal(t, 303, ex.Response.Status)
	assert.Nil(t, ex.Request.Body)

	ex = readExchange(t, filepath.Join(run, "api", "big.json"))
	assert.True(t, ex.Response.Body.Truncated)
	assert.Equal(t, engine.MaxAPIBody+5, ex.Response.Body.Size)
	assert.Len(t, ex.Response.Body.Text, engine.MaxAPIBody)

	ex = readExchange(t, filepath.Join(run, "api", "unreachable.json"))
	assert.Nil(t, ex.Response)
	assert.Contains(t, ex.Error, "connect")

	byPath := map[string]bool{}
	for _, f := range m.Files {
		if strings.HasPrefix(f.Path, "api/") {
			byPath[f.Path] = true
			assert.Equal(t, "api", string(f.Kind))
			assert.Equal(t, "application/json", f.MediaType)
			assert.Equal(t, "redacted", f.Sensitivity)
			assert.Len(t, f.SHA256, 64)
			assert.Equal(t, strings.TrimSuffix(filepath.Base(f.Path), ".json"), f.Step)
		}
	}
	assert.Equal(t, map[string]bool{"api/sign-in.json": true, "api/again.json": true, "api/big.json": true, "api/unreachable.json": true}, byPath)

	var listed []string
	for _, e := range readEvents(t, run) {
		if e["type"] == "step.finished" && e["step"] == "sign-in" {
			for _, a := range e["artifacts"].([]any) {
				listed = append(listed, a.(string))
			}
		}
	}
	assert.Equal(t, []string{"api/sign-in.json"}, listed)

	require.NoError(t, filepath.WalkDir(run, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		for _, s := range []string{"S3CRET", "t0k3n-77", "c00kie-31x"} {
			assert.NotContains(t, string(data), s, path)
		}
		return nil
	}))
}

// A step that sends nothing, such as one whose parameters do not
// resolve, writes no evidence; nor does a run without http.request.
func TestRunWritesNoAPIEvidenceWithoutARequest(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "p.yaml", procHead+`steps:
  - { id: a, title: A, action: { type: cli.exec, command: "echo a" } }
  - { id: b, title: B, action: { type: http.request, url: "http://h/", session: http, query: { a: "{{secret.missing}}" } } }
`)
	run := filepath.Join(dir, "rec")
	code, stdout, stderr := runCLI(t, runTestEnv(nil), p, "--artifacts-dir", run)
	require.NotEqual(t, 0, code, stdout+stderr)
	_, err := os.Stat(filepath.Join(run, "api"))
	assert.True(t, os.IsNotExist(err))
}
