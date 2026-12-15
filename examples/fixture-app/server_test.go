package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestApp(t *testing.T, max int, cfg Config) (*App, *Store) {
	t.Helper()
	store, err := OpenStore(filepath.Join(t.TempDir(), "data.json"), max, fixedNow)
	require.NoError(t, err)
	if cfg.Token == "" {
		cfg.Token = "tok"
	}
	if cfg.Passwords == nil {
		cfg.Passwords = map[string]string{"admin": "pw", "disabled": "pw2"}
		cfg.Disabled = map[string]bool{"disabled": true}
	}
	app, err := NewApp(store, cfg)
	require.NoError(t, err)
	return app, store
}

func do(app http.Handler, method, path, body string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec
}

func TestHealth(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	app, _ := newTestApp(t, 0, Config{ReadyAt: now.Add(3 * time.Second), Now: clock})
	rec := do(app, "GET", "/api/health", "", nil)
	assert.Equal(t, 503, rec.Code)
	assert.JSONEq(t, `{"status":"starting"}`, rec.Body.String())
	now = now.Add(3 * time.Second)
	rec = do(app, "GET", "/api/health", "", nil)
	assert.Equal(t, 200, rec.Code)
	assert.JSONEq(t, `{"status":"ok"}`, rec.Body.String())
}

func TestCreateDeploymentAPI(t *testing.T) {
	auth := map[string]string{"Authorization": "Bearer tok", "Content-Type": "application/json"}
	tests := []struct {
		name   string
		header map[string]string
		body   string
		status int
		want   string
	}{
		{name: "created", header: auth, body: `{"name":"campus-1"}`, status: 201, want: `{"id":"dep-0002","name":"campus-1","created_at":"2026-12-01T09:00:00Z"}`},
		{name: "no token", body: `{"name":"campus-1"}`, status: 401, want: `{"error":"A valid bearer token is required"}`},
		{name: "wrong token", header: map[string]string{"Authorization": "Bearer nope"}, body: `{"name":"campus-1"}`, status: 401},
		{name: "not bearer", header: map[string]string{"Authorization": "tok"}, body: `{"name":"campus-1"}`, status: 401},
		{name: "duplicate", header: auth, body: `{"name":"existing"}`, status: 409, want: `{"error":"A deployment with that name already exists"}`},
		{name: "bad body", header: auth, body: `name=x`, status: 400},
		{name: "empty name", header: auth, body: `{"name":"  "}`, status: 400, want: `{"error":"Name must be 1 to 64 characters"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, store := newTestApp(t, 0, Config{})
			_, err := store.Create("existing")
			require.NoError(t, err)
			rec := do(app, "POST", "/api/deployments", tt.body, tt.header)
			assert.Equal(t, tt.status, rec.Code, rec.Body.String())
			assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
			if tt.want != "" {
				assert.JSONEq(t, tt.want, rec.Body.String())
			}
		})
	}
}

// At the quota the API answers 429, and the list shows nothing new.
func TestQuotaLeavesNoPartialDeployment(t *testing.T) {
	app, _ := newTestApp(t, 1, Config{})
	auth := map[string]string{"Authorization": "Bearer tok"}
	require.Equal(t, 201, do(app, "POST", "/api/deployments", `{"name":"campus-1"}`, auth).Code)
	rec := do(app, "POST", "/api/deployments", `{"name":"campus-2"}`, auth)
	assert.Equal(t, 429, rec.Code)
	assert.JSONEq(t, `{"error":"Deployment limit reached"}`, rec.Body.String())
	rec = do(app, "GET", "/api/deployments", "", nil)
	var list []Deployment
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Len(t, list, 1)
	assert.Equal(t, "campus-1", list[0].Name)
}

func TestEmptyTokenRefusesWrites(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "d.json"), 0, fixedNow)
	require.NoError(t, err)
	app, err := NewApp(store, Config{})
	require.NoError(t, err)
	rec := do(app, "POST", "/api/deployments", `{"name":"a"}`, map[string]string{"Authorization": "Bearer "})
	assert.Equal(t, 401, rec.Code)
}

func TestListIsAnArray(t *testing.T) {
	app, _ := newTestApp(t, 0, Config{})
	rec := do(app, "GET", "/api/deployments", "", nil)
	assert.JSONEq(t, `[]`, rec.Body.String(), "an empty store lists [], not null")
}

// browser follows a sign-in through the pages, with a cookie jar.
func TestWhoami(t *testing.T) {
	app, _ := newTestApp(t, 0, Config{})
	login := do(app, "POST", "/login", url.Values{"username": {"admin"}, "password": {"pw"}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	require.Equal(t, 303, login.Code)
	cookies := login.Result().Cookies()
	require.Len(t, cookies, 1)
	tests := []struct {
		name   string
		cookie string
		status int
		body   string
	}{
		{"signed in", sessionCookie + "=" + cookies[0].Value, 200, `{"user":"admin"}`},
		{"no cookie", "", 401, `{"error":"Sign in first"}`},
		{"unknown session", sessionCookie + "=nope", 401, `{"error":"Sign in first"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			header := map[string]string{}
			if tc.cookie != "" {
				header["Cookie"] = tc.cookie
			}
			rec := do(app, "GET", "/api/whoami", "", header)
			assert.Equal(t, tc.status, rec.Code)
			assert.JSONEq(t, tc.body, rec.Body.String())
		})
	}
}

func TestPages(t *testing.T) {
	app, _ := newTestApp(t, 1, Config{})
	srv := httptest.NewServer(app)
	defer srv.Close()
	jar := map[string]*http.Cookie{}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	send := func(method, path string, form url.Values) (int, string, string) {
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, err := http.NewRequest(method, srv.URL+path, body)
		require.NoError(t, err)
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		for _, c := range jar {
			req.AddCookie(c)
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		for _, c := range resp.Cookies() {
			jar[c.Name] = c
		}
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, resp.Header.Get("Location"), string(b)
	}

	code, loc, _ := send("GET", "/deployments", nil)
	assert.Equal(t, 303, code)
	assert.Equal(t, "/login", loc, "signed out, the list sends you to sign in")

	code, _, body := send("GET", "/login", nil)
	assert.Equal(t, 200, code)
	assert.Contains(t, body, `<input id="password" name="password" type="password"`)

	code, _, body = send("POST", "/login", url.Values{"username": {"admin"}, "password": {"wrong"}})
	assert.Equal(t, 401, code)
	assert.Contains(t, body, "Invalid username or password")

	code, _, body = send("POST", "/login", url.Values{"username": {"disabled"}, "password": {"pw2"}})
	assert.Equal(t, 403, code)
	assert.Contains(t, body, "Account disabled")
	assert.Empty(t, jar, "a disabled user gets no session")

	code, loc, _ = send("POST", "/login", url.Values{"username": {"admin"}, "password": {"pw"}})
	assert.Equal(t, 303, code)
	assert.Equal(t, "/deployments", loc)

	_, _, body = send("GET", "/deployments", nil)
	assert.Contains(t, body, "No deployments yet.")

	_, _, body = send("GET", "/deployments/new", nil)
	assert.Contains(t, body, `<input id="name" name="name"`)

	code, loc, _ = send("POST", "/deployments/new", url.Values{"name": {"campus-<1>"}})
	assert.Equal(t, 303, code)
	assert.Equal(t, "/deployments", loc)
	_, _, body = send("GET", "/deployments", nil)
	assert.Contains(t, body, `<td>campus-&lt;1&gt;</td>`, "names are escaped")

	code, _, body = send("POST", "/deployments/new", url.Values{"name": {"campus-2"}})
	assert.Equal(t, 429, code)
	assert.Contains(t, body, "Deployment limit reached")
	assert.Contains(t, body, `value="campus-2"`, "the form keeps what was typed")

	code, loc, _ = send("POST", "/logout", nil)
	assert.Equal(t, 303, code)
	assert.Equal(t, "/login", loc)
	code, _, _ = send("GET", "/deployments", nil)
	assert.Equal(t, 303, code, "signed out again")
}
