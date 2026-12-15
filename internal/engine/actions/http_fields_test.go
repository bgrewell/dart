package actions

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// echoServer answers with what it got: method, path, raw query, content
// type and body. /moved redirects to /.
func echoServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, "/?from=moved", http.StatusFound)
			return
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.NewEncoder(w).Encode(map[string]string{"method": r.Method, "path": r.URL.Path, "query": r.URL.RawQuery, "type": r.Header.Get("Content-Type"), "body": string(b)})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestHTTPRequestFields(t *testing.T) {
	srv := echoServer(t)
	tests := []struct {
		name   string
		params engine.Params
		want   map[string]any
		url    string
		status int
	}{
		{name: "a form, URL-encoded", params: engine.Params{"url": srv.URL + "/login", "method": "POST", "form": map[string]any{"username": "admin", "password": "p&w=d %+é"}},
			want: map[string]any{"method": "POST", "type": "application/x-www-form-urlencoded", "body": "password=p%26w%3Dd+%25%2B%C3%A9&username=admin"}},
		{name: "a form's content type can be overridden", params: engine.Params{"url": srv.URL, "method": "POST", "form": map[string]any{"a": 1}, "headers": map[string]any{"Content-Type": "application/x-www-form-urlencoded; charset=utf-8"}},
			want: map[string]any{"type": "application/x-www-form-urlencoded; charset=utf-8", "body": "a=1"}},
		{name: "a query", params: engine.Params{"url": srv.URL + "/items", "query": map[string]any{"q": "a b&c", "limit": 10}},
			want: map[string]any{"path": "/items", "query": "limit=10&q=a+b%26c"}, url: srv.URL + "/items?limit=10&q=a+b%26c"},
		{name: "a query merged into the URL's", params: engine.Params{"url": srv.URL + "/items?page=2&limit=5", "query": map[string]any{"limit": 10}},
			want: map[string]any{"query": "limit=10&page=2"}},
		{name: "no query leaves the URL as it is", params: engine.Params{"url": srv.URL + "/items?b=2&a=1"},
			want: map[string]any{"query": "b=2&a=1"}, url: srv.URL + "/items?b=2&a=1"},
		{name: "redirects are followed", params: engine.Params{"url": srv.URL + "/moved"},
			want: map[string]any{"path": "/", "query": "from=moved"}, status: 200},
		{name: "redirects are not followed", params: engine.Params{"url": srv.URL + "/moved", "follow_redirects": false}, status: 302},
	}
	a, _ := registry(t, Options{}).LookupAction("http.request")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obs, err := a.Run(context.Background(), engine.StepContext{}, tt.params)
			require.NoError(t, err)
			if tt.status != 0 {
				assert.Equal(t, tt.status, obs.HTTP.Status)
			}
			if tt.status == 302 {
				assert.Equal(t, "/?from=moved", obs.HTTP.Headers["Location"])
				return
			}
			got := obs.Document.(map[string]any)
			for k, v := range tt.want {
				assert.Equal(t, v, got[k], k)
			}
			if tt.url != "" {
				assert.Equal(t, tt.url, obs.HTTP.URL)
			}
		})
	}
}

// A query applies after a session resolves the URL, and a session does
// not follow redirects when the step says so.
func TestHTTPRequestFieldsInASession(t *testing.T) {
	srv := echoServer(t)
	a, _ := registry(t, Options{}).LookupAction("http.request")
	step, _ := sessionStep(t, map[string]engine.Params{"api": {"base_url": srv.URL + "/v1/"}})
	obs, err := a.Run(context.Background(), step, engine.Params{"session": "api", "url": "items", "query": map[string]any{"q": "x"}})
	require.NoError(t, err)
	assert.Equal(t, srv.URL+"/v1/items?q=x", obs.HTTP.URL)
	obs, err = a.Run(context.Background(), step, engine.Params{"session": "api", "url": "/moved", "follow_redirects": false})
	require.NoError(t, err)
	assert.Equal(t, 302, obs.HTTP.Status)
	obs, err = a.Run(context.Background(), step, engine.Params{"session": "api", "url": "/moved"})
	require.NoError(t, err)
	assert.Equal(t, 200, obs.HTTP.Status, "the session's next request follows redirects again")
}

func TestHTTPRequestFieldChecks(t *testing.T) {
	check, _ := registry(t, Options{}).Action("http.request")
	for _, tt := range []struct {
		params map[string]any
		want   string
	}{
		{map[string]any{"url": "u", "body": "x", "form": map[string]any{"a": "b"}}, "give body or form, not more than one"},
		{map[string]any{"url": "u", "body": "{{input.b}}", "form": "{{input.f}}"}, "give body or form, not more than one"},
		{map[string]any{"url": "u", "form": "a=b"}, "parameter form must be a mapping"},
		{map[string]any{"url": "u", "query": map[string]any{"a": []any{1}}}, "must map names to single values"},
		{map[string]any{"url": "u", "follow_redirects": "no"}, "parameter follow_redirects must be true or false"},
	} {
		problems := check(tt.params)
		require.NotEmpty(t, problems, "%v", tt.params)
		assert.Contains(t, problems[0].Message, tt.want)
	}
	assert.Empty(t, check(map[string]any{"url": "u", "form": map[string]any{"a": "{{secret.pw}}"}, "query": map[string]any{"q": 1}, "follow_redirects": false}))

	a, _ := registry(t, Options{}).LookupAction("http.request")
	_, err := a.Run(context.Background(), engine.StepContext{}, engine.Params{"url": "http://127.0.0.1:1/", "body": "x", "form": map[string]any{"a": "b"}})
	assert.EqualError(t, err, "give body or form, not both")
	_, err = a.Run(context.Background(), engine.StepContext{}, engine.Params{"url": "http://%zz", "query": map[string]any{"a": "b"}})
	assert.ErrorContains(t, err, `url "http://%zz"`)
}
