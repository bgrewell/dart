package actions

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// liveIn is a live context whose open sessions are those given.
func liveIn(wait bool, obs *engine.Observation, open map[string]engine.Session) engine.LiveContext {
	return engine.LiveContext{Step: "s", Wait: wait, Observation: obs, Session: func(name string) (engine.Session, bool) {
		s, ok := open[name]
		return s, ok
	}}
}

func evalAssertion(t *testing.T, name string, f *fakeBrowser, live engine.LiveContext, p engine.Params) engine.Verdict {
	t.Helper()
	a, ok := browserRegistry(t, f).LookupAssertion(name)
	require.True(t, ok, name)
	require.NotNil(t, a.LiveEval)
	assert.True(t, a.Live)
	assert.Equal(t, "browser", a.Session)
	return a.LiveEval(context.Background(), live, p)
}

func TestBrowserAssertionVerdicts(t *testing.T) {
	text := func(s string) *string { return &s }
	tests := []struct {
		name      string
		assertion string
		params    engine.Params
		page      pageQuery
		pass      bool
		expected  string
		actual    string
		message   string
	}{
		{"visible", "browser.visible", engine.Params{"target": map[string]any{"role": "button", "name": "Save"}},
			pageQuery{Count: 1, Visible: true}, true, `role button "Save" visible`, "visible", ""},
		{"visible, but hidden", "browser.visible", engine.Params{"target": map[string]any{"text": "Saved", "exact": true}},
			pageQuery{Count: 1}, false, `text "Saved" (exact) visible`, "hidden", ""},
		{"visible, but absent", "browser.visible", engine.Params{"target": map[string]any{"css": "#x"}},
			pageQuery{}, false, "css #x visible", "no element matches", ""},
		{"visible, but several", "browser.visible", engine.Params{"target": map[string]any{"text": "a"}},
			pageQuery{Count: 3, Visible: true}, false, `text "a" visible`, "3 elements match", "the target matches 3 elements: make it match one, with exact: true or another locator"},
		{"hidden, absent", "browser.hidden", engine.Params{"target": map[string]any{"testid": "spinner"}},
			pageQuery{}, true, `testid "spinner" hidden or absent`, "no element matches", ""},
		{"hidden, hidden", "browser.hidden", engine.Params{"target": map[string]any{"testid": "spinner"}},
			pageQuery{Count: 1}, true, `testid "spinner" hidden or absent`, "hidden", ""},
		{"hidden, but visible", "browser.hidden", engine.Params{"target": map[string]any{"testid": "spinner"}},
			pageQuery{Count: 1, Visible: true}, false, `testid "spinner" hidden or absent`, "visible", ""},
		{"text equals, space aside", "browser.text", engine.Params{"target": map[string]any{"css": "#who"}, "equals": "Hello ada"},
			pageQuery{Count: 1, Visible: true, Text: text("  Hello ada\n")}, true, `css #who with text equal to "Hello ada"`, `"  Hello ada\n"`, ""},
		{"text contains", "browser.text", engine.Params{"target": map[string]any{"css": "#who"}, "contains": "ada"},
			pageQuery{Count: 1, Text: text("Hello ada")}, true, `css #who with text containing "ada"`, `"Hello ada"`, ""},
		{"text matches", "browser.text", engine.Params{"target": map[string]any{"css": "#who"}, "matches": "^Hello [a-z]+$"},
			pageQuery{Count: 1, Text: text("Hello Ada")}, false, "css #who with text matching ^Hello [a-z]+$", `"Hello Ada"`, ""},
		{"text, but absent", "browser.text", engine.Params{"target": map[string]any{"css": "#who"}, "equals": "x"},
			pageQuery{}, false, `css #who with text equal to "x"`, "no element matches", ""},
		{"text, but unreadable", "browser.text", engine.Params{"target": map[string]any{"css": "#who"}, "equals": "x"},
			pageQuery{Count: 1, ReadError: "element is detached"}, false, `css #who with text equal to "x"`, "nothing to read", "element is detached"},
		{"value", "browser.value", engine.Params{"target": map[string]any{"label": "Name"}, "equals": "ada"},
			pageQuery{Count: 1, Value: text("ada")}, true, `label "Name" with value "ada"`, `"ada"`, ""},
		{"value differs", "browser.value", engine.Params{"target": map[string]any{"label": "Name"}, "equals": "ada"},
			pageQuery{Count: 1, Value: text("ad")}, false, `label "Name" with value "ada"`, `"ad"`, ""},
		{"url equals", "browser.url", engine.Params{"equals": "http://app/x"}, pageQuery{URL: "http://app/x"}, true, `URL equal to "http://app/x"`, "http://app/x", ""},
		{"url matches", "browser.url", engine.Params{"matches": "/deployments$"}, pageQuery{URL: "http://app/login"}, false, "URL matching /deployments$", "http://app/login", ""},
		{"title contains", "browser.title", engine.Params{"contains": "Sign in"}, pageQuery{Title: "Sign in · Fixture"}, true, `title containing "Sign in"`, `"Sign in · Fixture"`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeBrowser{answer: func(op string, _ map[string]any) (any, error) { return tt.page, nil }}
			ui := &browserSession{name: "ui", d: f}
			v := evalAssertion(t, tt.assertion, f, liveIn(false, nil, map[string]engine.Session{"ui": ui}), withSession(tt.params, "ui"))
			require.NoError(t, v.Err)
			assert.Equal(t, tt.pass, v.Passed)
			assert.Equal(t, tt.expected, v.Expected)
			assert.Equal(t, tt.actual, v.Actual)
			assert.Equal(t, tt.message, v.Message)
			assert.Equal(t, []string{"query"}, f.ops(), "one look when it may not wait")
		})
	}
}

func withSession(p engine.Params, name string) engine.Params {
	out := engine.Params{"session": name}
	for k, v := range p {
		out[k] = v
	}
	return out
}

// With Wait, an assertion looks until it passes; without, once.
func TestBrowserAssertionPolls(t *testing.T) {
	var looks atomic.Int32
	f := &fakeBrowser{answer: func(op string, req map[string]any) (any, error) {
		n := looks.Add(1)
		return pageQuery{Count: 1, Visible: n >= 3}, nil
	}}
	open := map[string]engine.Session{"browser": &browserSession{name: "browser", d: f}}
	params := engine.Params{"target": map[string]any{"text": "Done"}}

	v := evalAssertion(t, "browser.visible", f, liveIn(true, nil, open), params)
	assert.True(t, v.Passed)
	assert.Equal(t, int32(3), looks.Load())
	assert.Equal(t, map[string]any{"session": "browser", "target": map[string]any{"text": "Done"}}, f.last().req, "the default session")

	looks.Store(0)
	v = evalAssertion(t, "browser.visible", f, liveIn(false, nil, open), params)
	assert.False(t, v.Passed)
	assert.Equal(t, int32(1), looks.Load())
	assert.Empty(t, v.Message)

	// Never true: it gives up after its timeout, saying so
	never := &fakeBrowser{answer: func(string, map[string]any) (any, error) { return pageQuery{}, nil }}
	open["browser"] = &browserSession{name: "browser", d: never}
	start := time.Now()
	v = evalAssertion(t, "browser.visible", never, liveIn(true, nil, open), engine.Params{"target": map[string]any{"text": "Done"}, "timeout": "300ms"})
	assert.False(t, v.Passed)
	assert.Equal(t, "still so after 300ms", v.Message)
	assert.GreaterOrEqual(t, time.Since(start), 300*time.Millisecond)
	assert.Less(t, time.Since(start), 2*time.Second)
	assert.Greater(t, len(never.ops()), 1)
}

func TestBrowserAssertionCancel(t *testing.T) {
	f := &fakeBrowser{answer: func(string, map[string]any) (any, error) { return pageQuery{}, nil }}
	a, _ := browserRegistry(t, f).LookupAssertion("browser.visible")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	v := a.LiveEval(ctx, liveIn(true, nil, map[string]engine.Session{"browser": &browserSession{name: "browser", d: f}}),
		engine.Params{"target": map[string]any{"text": "x"}, "timeout": "1m"})
	assert.ErrorIs(t, v.Err, context.Canceled)
}

// The page an assertion looks at: the session it names, else the step's
// own browser session, else the default one. A session not open yet is
// an error, and is never opened.
func TestBrowserAssertionPage(t *testing.T) {
	f := &fakeBrowser{answer: func(string, map[string]any) (any, error) { return pageQuery{Title: "T"}, nil }}
	open := map[string]engine.Session{
		"ui":      &browserSession{name: "ui", d: f},
		"admin":   &browserSession{name: "admin", d: f},
		"browser": &browserSession{name: "browser", d: f},
		"api":     fakeSession{},
	}
	onUI := &engine.Observation{Kind: "browser", Browser: &engine.BrowserRecord{Session: "ui"}}
	tests := []struct {
		name   string
		obs    *engine.Observation
		params engine.Params
		want   string
	}{
		{"the step's own", onUI, engine.Params{"contains": "T"}, "ui"},
		{"the one named, over the step's", onUI, engine.Params{"contains": "T", "session": "admin"}, "admin"},
		{"the default on another kind of step", &engine.Observation{Kind: "cli"}, engine.Params{"contains": "T"}, "browser"},
		{"the default for the final check of no step", nil, engine.Params{"contains": "T"}, "browser"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := evalAssertion(t, "browser.title", f, liveIn(false, tt.obs, open), tt.params)
			require.NoError(t, v.Err)
			assert.Equal(t, tt.want, f.last().req["session"])
		})
	}
	v := evalAssertion(t, "browser.title", f, liveIn(false, nil, open), engine.Params{"contains": "T", "session": "later"})
	assert.EqualError(t, v.Err, "session later has no page yet: no step has used it")
	v = evalAssertion(t, "browser.title", f, liveIn(false, nil, open), engine.Params{"contains": "T", "session": "api"})
	assert.EqualError(t, v.Err, `session "api" is not a browser session`)

	failing := &fakeBrowser{answer: func(string, map[string]any) (any, error) { return nil, context.DeadlineExceeded }}
	v = evalAssertion(t, "browser.title", failing, liveIn(false, nil, map[string]engine.Session{"browser": &browserSession{name: "browser", d: failing}}), engine.Params{"contains": "T"})
	assert.ErrorContains(t, v.Err, "looking at the page")
}

func TestBrowserAssertionChecks(t *testing.T) {
	reg := browserRegistry(t, nil)
	tests := []struct {
		assertion string
		params    map[string]any
		want      string
	}{
		{"browser.text", map[string]any{"target": map[string]any{"css": "a"}}, "give exactly one of equals, contains, matches"},
		{"browser.text", map[string]any{"target": map[string]any{"css": "a"}, "equals": "x", "contains": "y"}, "give exactly one of equals, contains, matches"},
		{"browser.url", map[string]any{"matches": "("}, "matches is not a valid regular expression"},
		{"browser.visible", map[string]any{}, "missing parameter target"},
		{"browser.visible", map[string]any{"target": map[string]any{"label": "a", "role": "b"}}, "give exactly one locator"},
		{"browser.value", map[string]any{"target": map[string]any{"label": "a"}}, "missing parameter equals"},
		{"browser.title", map[string]any{"equals": "x", "timeout": 5}, "timeout"},
	}
	for _, tt := range tests {
		check, ok := reg.Assertion(tt.assertion)
		require.True(t, ok)
		var msgs []string
		for _, p := range check(tt.params) {
			msgs = append(msgs, p.Message)
		}
		assert.Contains(t, strings.Join(msgs, "\n"), tt.want, "%s %v", tt.assertion, tt.params)
	}
	assert.True(t, reg.LiveAssertion("browser.visible"))
	assert.False(t, reg.LiveAssertion("http.status"))
}
