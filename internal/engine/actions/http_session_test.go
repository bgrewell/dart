package actions

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loginServer signs in with a form POST to /login, which sets a session
// cookie and redirects to /me; /me answers who the cookie signs in, and
// /headers echoes the request's headers.
func loginServer(t *testing.T) *httptest.Server {
	t.Helper()
	const secret = "c00kie-value-9f2"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			if r.PostFormValue("password") != "pw" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: secret, Path: "/", HttpOnly: true})
			http.SetCookie(w, &http.Cookie{Name: "theme", Value: "dark", Path: "/"})
			http.Redirect(w, r, "/me", http.StatusSeeOther)
		case "/me", "/api/me":
			if c, err := r.Cookie("sid"); err != nil || c.Value != secret {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error":"sign in"}`)
				return
			}
			_, _ = io.WriteString(w, `{"user":"admin"}`)
		case "/headers", "/api/headers":
			h := map[string]string{}
			for k := range r.Header {
				h[k] = r.Header.Get(k)
			}
			h["Path"] = r.URL.Path
			_ = json.NewEncoder(w).Encode(h)
		case "/slow":
			time.Sleep(200 * time.Millisecond)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// sessionStep is a step context whose sessions are the ones given,
// opened with the http session type.
func sessionStep(t *testing.T, sessions map[string]engine.Params) (engine.StepContext, map[string]engine.Session) {
	t.Helper()
	kind, ok := registry(t, Options{}).LookupSessionKind("http")
	require.True(t, ok)
	open := map[string]engine.Session{}
	return engine.StepContext{StepID: "s", Session: func(ctx context.Context, name string) (engine.Session, error) {
		if s, ok := open[name]; ok {
			return s, nil
		}
		p, ok := sessions[name]
		if !ok {
			return nil, assert.AnError
		}
		s, err := kind.Open(ctx, name, p)
		if err != nil {
			return nil, err
		}
		open[name] = s
		return s, nil
	}}, open
}

// The cookie jar lasts across the steps of a session: a sign-in, then a
// cookie-authenticated call. Without a session, a request has no cookies.
func TestHTTPSessionKeepsCookies(t *testing.T) {
	srv := loginServer(t)
	a, _ := registry(t, Options{}).LookupAction("http.request")
	step, _ := sessionStep(t, map[string]engine.Params{"web": {"base_url": srv.URL}})
	form := map[string]any{"Content-Type": "application/x-www-form-urlencoded"}

	obs, err := a.Run(context.Background(), step, engine.Params{"session": "web", "url": "/login", "method": "POST", "headers": form, "body": "user=admin&password=pw"})
	require.NoError(t, err)
	assert.Equal(t, 200, obs.HTTP.Status, "the redirect to /me is followed with the new cookie")
	assert.Equal(t, map[string]any{"user": "admin"}, obs.Document)

	obs, err = a.Run(context.Background(), step, engine.Params{"session": "web", "url": "/api/me"})
	require.NoError(t, err)
	assert.Equal(t, 200, obs.HTTP.Status)
	assert.Equal(t, srv.URL+"/api/me", obs.HTTP.URL)
	assert.Equal(t, "web", obs.HTTP.Session)

	obs, err = a.Run(context.Background(), engine.StepContext{}, engine.Params{"url": srv.URL + "/api/me"})
	require.NoError(t, err)
	assert.Equal(t, 401, obs.HTTP.Status, "a request outside the session has no cookie")
	assert.Empty(t, obs.HTTP.Session)
}

// A session with cookies: false keeps none.
func TestHTTPSessionWithoutCookies(t *testing.T) {
	srv := loginServer(t)
	a, _ := registry(t, Options{}).LookupAction("http.request")
	step, _ := sessionStep(t, map[string]engine.Params{"web": {"base_url": srv.URL, "cookies": false}})
	_, err := a.Run(context.Background(), step, engine.Params{"session": "web", "url": "/login", "method": "POST",
		"headers": map[string]any{"Content-Type": "application/x-www-form-urlencoded"}, "body": "password=pw"})
	require.NoError(t, err)
	obs, err := a.Run(context.Background(), step, engine.Params{"session": "web", "url": "/api/me"})
	require.NoError(t, err)
	assert.Equal(t, 401, obs.HTTP.Status)
}

// A session's cookie values never reach the observation: its headers
// leave Set-Cookie out, and it names the cookies set.
func TestHTTPSessionRecordsCookieNamesOnly(t *testing.T) {
	srv := loginServer(t)
	a, _ := registry(t, Options{}).LookupAction("http.request")
	// A sign-in whose redirect is followed: no cookie value anywhere
	step, _ := sessionStep(t, map[string]engine.Params{"web": {"base_url": srv.URL}})
	obs, err := a.Run(context.Background(), step, engine.Params{"session": "web", "url": "/login?x=1", "method": "POST",
		"headers": map[string]any{"Content-Type": "application/x-www-form-urlencoded"}, "body": "password=pw"})
	require.NoError(t, err)
	data, err := json.Marshal(obs)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "c00kie-value-9f2")
	assert.NotContains(t, obs.HTTP.Headers, "Set-Cookie")

	// The response that set the cookies, observed directly
	set := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "c00kie-value-9f2"})
		http.SetCookie(w, &http.Cookie{Name: "a", Value: "1"})
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "again"})
	}))
	defer set.Close()
	step, _ = sessionStep(t, map[string]engine.Params{"web": {}})
	obs, err = a.Run(context.Background(), step, engine.Params{"session": "web", "url": set.URL})
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "sid"}, obs.HTTP.CookiesSet)
	assert.NotContains(t, obs.HTTP.Headers, "Set-Cookie")
	data, err = json.Marshal(obs)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "c00kie-value-9f2")

	// Outside a session, the record is as it always was
	obs, err = a.Run(context.Background(), engine.StepContext{}, engine.Params{"url": set.URL})
	require.NoError(t, err)
	assert.Contains(t, obs.HTTP.Headers, "Set-Cookie")
	assert.Nil(t, obs.HTTP.CookiesSet)
}

// Relative URLs resolve against the session's base_url, as a browser
// resolves links.
func TestHTTPSessionResolvesURLs(t *testing.T) {
	srv := loginServer(t)
	a, _ := registry(t, Options{}).LookupAction("http.request")
	tests := []struct {
		base, url, path string
		err             string
	}{
		{base: srv.URL, url: "/headers", path: "/headers"},
		{base: srv.URL, url: "headers", path: "/headers"},
		{base: srv.URL + "/api/", url: "headers", path: "/api/headers"},
		{base: srv.URL + "/api", url: "headers", path: "/headers"},
		{base: srv.URL + "/api/", url: "/headers", path: "/headers"},
		{base: srv.URL + "/api/", url: srv.URL + "/headers", path: "/headers"},
		{base: "", url: "/headers", err: `url "/headers" is relative, but session "web" has no base_url to resolve it against`},
	}
	for _, tt := range tests {
		t.Run(tt.base+" "+tt.url, func(t *testing.T) {
			p := engine.Params{}
			if tt.base != "" {
				p["base_url"] = tt.base
			}
			step, _ := sessionStep(t, map[string]engine.Params{"web": p})
			obs, err := a.Run(context.Background(), step, engine.Params{"session": "web", "url": tt.url})
			if tt.err != "" {
				assert.EqualError(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.path, obs.Document.(map[string]any)["Path"])
		})
	}
}

// The session's headers go with every request; a step's own override
// them, whatever their case. The session's timeout applies unless the
// step sets its own.
func TestHTTPSessionHeadersAndTimeout(t *testing.T) {
	srv := loginServer(t)
	a, _ := registry(t, Options{}).LookupAction("http.request")
	step, _ := sessionStep(t, map[string]engine.Params{"web": {"base_url": srv.URL, "timeout": "20ms",
		"headers": map[string]any{"authorization": "Bearer s", "X-Team": "qa"}}})
	obs, err := a.Run(context.Background(), step, engine.Params{"session": "web", "url": "/headers", "headers": map[string]any{"Authorization": "Bearer step"}})
	require.NoError(t, err)
	doc := obs.Document.(map[string]any)
	assert.Equal(t, "Bearer step", doc["Authorization"])
	assert.Equal(t, "qa", doc["X-Team"])

	_, err = a.Run(context.Background(), step, engine.Params{"session": "web", "url": "/slow"})
	assert.ErrorContains(t, err, "context deadline exceeded", "the session's timeout")
	_, err = a.Run(context.Background(), step, engine.Params{"session": "web", "url": "/slow", "timeout": "2s"})
	assert.NoError(t, err, "the step's timeout overrides the session's")
}

// insecure_tls on the session accepts a self-signed certificate; a step
// can turn it off again.
func TestHTTPSessionInsecureTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "{}") }))
	defer srv.Close()
	a, _ := registry(t, Options{}).LookupAction("http.request")
	step, _ := sessionStep(t, map[string]engine.Params{"tls": {"base_url": srv.URL, "insecure_tls": true}, "strict": {"base_url": srv.URL}})
	obs, err := a.Run(context.Background(), step, engine.Params{"session": "tls", "url": "/"})
	require.NoError(t, err)
	assert.Equal(t, 200, obs.HTTP.Status)
	_, err = a.Run(context.Background(), step, engine.Params{"session": "tls", "url": "/", "insecure_tls": false})
	assert.ErrorContains(t, err, "certificate")
	_, err = a.Run(context.Background(), step, engine.Params{"session": "strict", "url": "/"})
	assert.ErrorContains(t, err, "certificate")
}

// A request in a session that cannot be had, is of another kind, or is
// closed fails.
func TestHTTPSessionErrors(t *testing.T) {
	a, _ := registry(t, Options{}).LookupAction("http.request")
	_, err := a.Run(context.Background(), engine.StepContext{}, engine.Params{"session": "web", "url": "/x"})
	assert.EqualError(t, err, `session "web": this run has no sessions`)

	other := engine.StepContext{Session: func(context.Context, string) (engine.Session, error) { return otherSession{}, nil }}
	_, err = a.Run(context.Background(), other, engine.Params{"session": "ui", "url": "/x"})
	assert.EqualError(t, err, `session "ui" is not an http session: http.request runs only in an http session`)

	step, open := sessionStep(t, map[string]engine.Params{"web": {"base_url": "http://127.0.0.1:1/"}})
	_, err = a.Run(context.Background(), step, engine.Params{"session": "nope", "url": "/x"})
	assert.Error(t, err)
	_, _ = step.Session(context.Background(), "web")
	require.NoError(t, open["web"].Close())
	_, err = a.Run(context.Background(), step, engine.Params{"session": "web", "url": "/x"})
	assert.EqualError(t, err, `session "web": the session is closed`)
}

type otherSession struct{}

func (otherSession) Close() error { return nil }

// The http session type checks its parameters, statically and when it
// opens.
func TestHTTPSessionParams(t *testing.T) {
	reg := registry(t, Options{})
	check, ok := reg.SessionType("http")
	require.True(t, ok)
	assert.Empty(t, check(map[string]any{"base_url": "http://127.0.0.1:8088/", "headers": map[string]any{"X": "y"}, "cookies": false, "insecure_tls": true, "timeout": "5s"}))
	assert.Empty(t, check(map[string]any{"base_url": "{{env.url}}"}), "a reference is checked when the session opens")
	for _, tt := range []struct {
		params map[string]any
		want   string
	}{
		{map[string]any{"base_url": "/relative"}, `base_url "/relative" must be an absolute http or https URL`},
		{map[string]any{"base_url": "ftp://h/"}, `must be an absolute http or https URL`},
		{map[string]any{"cookies": "yes"}, "parameter cookies must be true or false"},
		{map[string]any{"jar": true}, `unknown parameter "jar"`},
		{map[string]any{"timeout": "5"}, "timeout"},
	} {
		problems := check(tt.params)
		require.NotEmpty(t, problems, "%v", tt.params)
		assert.Contains(t, problems[0].Message, tt.want)
	}
	kind, _ := reg.LookupSessionKind("http")
	_, err := kind.Open(context.Background(), "web", engine.Params{"base_url": "nope"})
	assert.ErrorContains(t, err, "must be an absolute")
	_, err = kind.Open(context.Background(), "web", engine.Params{"base_url": "http://%zz"})
	assert.ErrorContains(t, err, "is not a URL")
	_, err = kind.Open(context.Background(), "web", engine.Params{"cookies": "x"})
	assert.Error(t, err)
	assert.Equal(t, "http", reg.ActionSession("http.request"))
	assert.Equal(t, "", reg.ActionSession("cli.exec"))
}

// The transport given for tests carries a session's requests too.
func TestHTTPSessionUsesTheGivenTransport(t *testing.T) {
	var seen []string
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = append(seen, r.URL.String())
		return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}, Request: r}, nil
	})
	reg := registry(t, Options{Transport: rt})
	kind, _ := reg.LookupSessionKind("http")
	s, err := kind.Open(context.Background(), "web", engine.Params{"base_url": "http://app.test/v1/"})
	require.NoError(t, err)
	a, _ := reg.LookupAction("http.request")
	step := engine.StepContext{Session: func(context.Context, string) (engine.Session, error) { return s, nil }}
	_, err = a.Run(context.Background(), step, engine.Params{"session": "web", "url": "items?q=" + url.QueryEscape("a b")})
	require.NoError(t, err)
	assert.Equal(t, []string{"http://app.test/v1/items?q=a+b"}, seen)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
