package actions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/browser"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeBrowser records what is sent to the helper and answers each op from
// a script: a function, or a fixed result.
type fakeBrowser struct {
	mu       sync.Mutex
	calls    []fakeCall
	answer   func(op string, req map[string]any) (any, error)
	browsers []browser.BrowserVersion
}

type fakeCall struct {
	op  string
	req map[string]any
}

func (f *fakeBrowser) Call(_ context.Context, op string, params any, _ time.Duration, out any) error {
	// The request as the helper would see it
	data, err := json.Marshal(params)
	if err != nil {
		return err
	}
	var req map[string]any
	if err := json.Unmarshal(data, &req); err != nil {
		return err
	}
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{op, req})
	f.mu.Unlock()
	var res any = map[string]any{"url": "http://app/now", "title": "Now"}
	if f.answer != nil {
		if res, err = f.answer(op, req); err != nil {
			return err
		}
	}
	if out == nil {
		return nil
	}
	data, err = json.Marshal(res)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func (f *fakeBrowser) AddBrowser(b browser.BrowserVersion) {
	f.browsers = append(f.browsers, b)
}

func (f *fakeBrowser) ops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = c.op
	}
	return out
}

func (f *fakeBrowser) last() fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func browserRegistry(t *testing.T, d BrowserDriver) *engine.Registry {
	t.Helper()
	reg := engine.NewRegistry()
	require.NoError(t, Register(reg, Options{Browser: d}))
	return reg
}

// openSession opens a browser session called name with params.
func openSession(t *testing.T, d BrowserDriver, name string, params engine.Params) *browserSession {
	t.Helper()
	s, err := openBrowserSession(context.Background(), d, name, params)
	require.NoError(t, err)
	return s
}

// stepIn is a step context whose sessions are those given.
func stepIn(sessions map[string]engine.Session) engine.StepContext {
	return engine.StepContext{StepID: "s", Session: func(_ context.Context, name string) (engine.Session, error) {
		s, ok := sessions[name]
		if !ok {
			return nil, errors.New("session " + name + " is not declared")
		}
		return s, nil
	}}
}

func TestBrowserSessionOpen(t *testing.T) {
	f := &fakeBrowser{answer: func(op string, _ map[string]any) (any, error) {
		return map[string]any{"engine": "firefox", "browser_version": "140.0"}, nil
	}}
	s := openSession(t, f, "ui", engine.Params{"engine": "firefox", "headless": false, "base_url": "http://app/base/",
		"viewport": map[string]any{"width": 800, "height": float64(600)}, "locale": "en-GB", "timezone": "Europe/London"})
	assert.Equal(t, "open", f.last().op)
	assert.Equal(t, map[string]any{"session": "ui", "engine": "firefox", "headless": false, "base_url": "http://app/base/",
		"viewport": map[string]any{"width": float64(800), "height": float64(600)}, "locale": "en-GB", "timezone": "Europe/London",
		"timeout_ms": float64(openTimeout.Milliseconds())}, f.last().req)
	assert.Equal(t, []browser.BrowserVersion{{Engine: "firefox", Version: "140.0"}}, f.browsers)

	require.NoError(t, s.Close())
	assert.Equal(t, fakeCall{"close", map[string]any{"session": "ui"}}, f.last())

	openSession(t, f, "remote", engine.Params{"connect": "ws://browsers:3000/"})
	assert.Equal(t, "ws://browsers:3000/", f.last().req["connect"])
	assert.Equal(t, "chromium", f.last().req["engine"], "the default engine")
	assert.Equal(t, true, f.last().req["headless"], "headless by default")
}

func TestBrowserSessionOpenRefuses(t *testing.T) {
	tests := []struct {
		name   string
		params engine.Params
		want   string
	}{
		{"an unknown engine", engine.Params{"engine": "edge"}, `engine "edge" must be one of chromium, firefox, webkit`},
		{"a relative base_url", engine.Params{"base_url": "/x"}, `base_url "/x" must be an absolute http or https URL`},
		{"an http connect", engine.Params{"connect": "http://b:3000"}, `connect "http://b:3000" must be a ws:// or wss:// URL`},
		{"a viewport without height", engine.Params{"viewport": map[string]any{"width": 800}}, "viewport needs both width and height"},
		{"a viewport of zero", engine.Params{"viewport": map[string]any{"width": 0, "height": 1}}, "viewport width must be a positive whole number"},
		{"a viewport with depth", engine.Params{"viewport": map[string]any{"width": 1, "height": 1, "depth": 1}}, `viewport has unknown key "depth"`},
		{"a viewport that is a string", engine.Params{"viewport": "800x600"}, "viewport must be a mapping"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeBrowser{}
			_, err := openBrowserSession(context.Background(), f, "ui", tt.params)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
			assert.Empty(t, f.ops(), "nothing is sent")
		})
	}
	_, err := openBrowserSession(context.Background(), nil, "ui", engine.Params{})
	assert.EqualError(t, err, "browser sessions are not available here")

	f := &fakeBrowser{answer: func(string, map[string]any) (any, error) {
		return nil, errors.New("Playwright was not found: " + browser.SetupHint)
	}}
	_, err = openBrowserSession(context.Background(), f, "ui", engine.Params{})
	assert.ErrorContains(t, err, "Playwright was not found")
}

func TestBrowserActions(t *testing.T) {
	tests := []struct {
		name   string
		action string
		params engine.Params
		op     string
		want   map[string]any
	}{
		{"goto a relative URL", "browser.goto", engine.Params{"url": "login?next=/x"}, "goto", map[string]any{"url": "http://app/base/login?next=/x"}},
		{"goto an absolute URL", "browser.goto", engine.Params{"url": "https://other/"}, "goto", map[string]any{"url": "https://other/"}},
		{"click by role", "browser.click", engine.Params{"target": map[string]any{"role": "button", "name": "Save", "exact": true}}, "click",
			map[string]any{"target": map[string]any{"role": "button", "name": "Save", "exact": true}}},
		{"exact as a resolved reference", "browser.click", engine.Params{"target": map[string]any{"text": "Save", "exact": "true"}}, "click",
			map[string]any{"target": map[string]any{"text": "Save", "exact": true}}},
		{"fill", "browser.fill", engine.Params{"target": map[string]any{"label": "Name"}, "value": "ada"}, "fill",
			map[string]any{"target": map[string]any{"label": "Name"}, "value": "ada"}},
		{"select a value", "browser.select", engine.Params{"target": map[string]any{"label": "Color"}, "value": "green"}, "select",
			map[string]any{"target": map[string]any{"label": "Color"}, "values": []any{"green"}}},
		{"select values", "browser.select", engine.Params{"target": map[string]any{"css": "#c"}, "values": []any{"a", "b"}}, "select",
			map[string]any{"target": map[string]any{"css": "#c"}, "values": []any{"a", "b"}}},
		{"press in the page", "browser.press", engine.Params{"key": "Enter"}, "press", map[string]any{"key": "Enter"}},
		{"press in a target", "browser.press", engine.Params{"key": "Tab", "target": map[string]any{"placeholder": "you"}}, "press",
			map[string]any{"key": "Tab", "target": map[string]any{"placeholder": "you"}}},
		{"check", "browser.check", engine.Params{"target": map[string]any{"label": "Agree"}}, "check", map[string]any{"target": map[string]any{"label": "Agree"}}},
		{"uncheck", "browser.uncheck", engine.Params{"target": map[string]any{"testid": "agree"}}, "uncheck", map[string]any{"target": map[string]any{"testid": "agree"}}},
		{"read text", "browser.read", engine.Params{"target": map[string]any{"css": "#who"}}, "read", map[string]any{"target": map[string]any{"css": "#who"}, "property": "text"}},
		{"read a value", "browser.read", engine.Params{"target": map[string]any{"label": "Name"}, "property": "value"}, "read",
			map[string]any{"target": map[string]any{"label": "Name"}, "property": "value"}},
		{"read an attribute", "browser.read", engine.Params{"target": map[string]any{"testid": "x"}, "attribute": "href"}, "read",
			map[string]any{"target": map[string]any{"testid": "x"}, "attribute": "href"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeBrowser{answer: func(op string, _ map[string]any) (any, error) {
				return map[string]any{"url": "http://app/after", "title": "After", "value": "read-value"}, nil
			}}
			s := &browserSession{name: "ui", d: f}
			s.base, _ = parseBaseURL("http://app/base/")
			a, ok := browserRegistry(t, f).LookupAction(tt.action)
			require.True(t, ok)
			params := engine.Params{"session": "ui", "timeout": "3s"}
			for k, v := range tt.params {
				params[k] = v
			}
			obs, err := a.Run(context.Background(), stepIn(map[string]engine.Session{"ui": s}), params)
			require.NoError(t, err)
			want := map[string]any{"session": "ui", "timeout_ms": float64(3000)}
			for k, v := range tt.want {
				want[k] = v
			}
			assert.Equal(t, fakeCall{tt.op, want}, f.last())
			assert.Equal(t, "browser", obs.Kind)
			require.NotNil(t, obs.Browser)
			assert.Equal(t, "ui", obs.Browser.Session)
			assert.Equal(t, "http://app/after", obs.Browser.URL)
			assert.Equal(t, "After", obs.Browser.Title)
			if tt.op == "read" {
				assert.True(t, obs.HasDocument)
				assert.Equal(t, map[string]any{"value": "read-value"}, obs.Document)
			} else {
				assert.False(t, obs.HasDocument)
			}
		})
	}
}

func TestBrowserActionsUseTheDefaultSession(t *testing.T) {
	f := &fakeBrowser{}
	a, _ := browserRegistry(t, f).LookupAction("browser.click")
	s := &browserSession{name: "browser", d: f}
	_, err := a.Run(context.Background(), stepIn(map[string]engine.Session{"browser": s}), engine.Params{"target": map[string]any{"text": "Go"}})
	require.NoError(t, err)
	assert.Equal(t, "browser", f.last().req["session"])
	assert.Equal(t, float64(DefaultBrowserTimeout.Milliseconds()), f.last().req["timeout_ms"])
}

func TestBrowserActionErrors(t *testing.T) {
	f := &fakeBrowser{answer: func(op string, _ map[string]any) (any, error) {
		return nil, &browser.Error{Code: "timeout", Message: "locator.click: Timeout 50ms exceeded"}
	}}
	reg := browserRegistry(t, f)
	click, _ := reg.LookupAction("browser.click")
	goTo, _ := reg.LookupAction("browser.goto")
	ui := &browserSession{name: "ui", d: f}
	step := stepIn(map[string]engine.Session{"ui": ui, "api": fakeSession{}})

	obs, err := click.Run(context.Background(), step, engine.Params{"session": "ui", "target": map[string]any{"text": "Go"}})
	assert.EqualError(t, err, "browser.click: locator.click: Timeout 50ms exceeded")
	require.NotNil(t, obs, "a failed action still records the session")
	assert.Equal(t, "ui", obs.Browser.Session)

	_, err = goTo.Run(context.Background(), step, engine.Params{"session": "ui", "url": "/x"})
	assert.EqualError(t, err, `url "/x" is relative, but session "ui" has no base_url to resolve it against`)

	_, err = click.Run(context.Background(), step, engine.Params{"session": "api", "target": map[string]any{"text": "Go"}})
	assert.EqualError(t, err, `session "api" is not a browser session`)

	_, err = click.Run(context.Background(), step, engine.Params{"session": "nope", "target": map[string]any{"text": "Go"}})
	assert.EqualError(t, err, "session nope is not declared")

	_, err = click.Run(context.Background(), engine.StepContext{}, engine.Params{"target": map[string]any{"text": "Go"}})
	assert.EqualError(t, err, `session "browser": this run has no sessions`)

	_, err = click.Run(context.Background(), step, engine.Params{"session": "ui", "target": map[string]any{"text": "Go", "css": "a"}})
	assert.EqualError(t, err, "target gives css and text: give exactly one locator")
}

// fakeSession is a session of another type.
type fakeSession struct{}

func (fakeSession) Close() error { return nil }

func TestCheckTarget(t *testing.T) {
	tests := []struct {
		target any
		want   string
	}{
		{map[string]any{"role": "button", "name": "Save"}, ""},
		{map[string]any{"role": "button"}, ""},
		{map[string]any{"label": "Name", "exact": true}, ""},
		{map[string]any{"text": "Hi", "exact": "{{input.exact}}"}, ""},
		{map[string]any{"placeholder": "you"}, ""},
		{map[string]any{"testid": "x"}, ""},
		{map[string]any{"css": "#x > a"}, ""},
		{map[string]any{"text": "{{input.name}}"}, ""},
		{map[string]any{}, "target needs one of role, label, text, placeholder, testid, css"},
		{map[string]any{"name": "Save"}, "target needs one of"},
		{map[string]any{"role": "button", "label": "Save"}, "target gives label and role: give exactly one locator"},
		{map[string]any{"label": "Name", "name": "x"}, "target's name goes with role, not label"},
		{map[string]any{"css": "a", "exact": true}, "target's exact goes with role, label, text or placeholder, not css"},
		{map[string]any{"text": "a", "exact": "yes"}, "target's exact must be true or false"},
		{map[string]any{"xpath": "//a"}, `target has unknown key "xpath"`},
		{map[string]any{"text": 5}, "target's text must be a string"},
		{"Save", "target must be a mapping"},
		{"{{input.target}}", "it cannot be a reference, though its values can"},
	}
	for _, tt := range tests {
		err := checkTarget(tt.target)
		if tt.want == "" {
			assert.NoError(t, err, "%v", tt.target)
			continue
		}
		if assert.Error(t, err, "%v", tt.target) {
			assert.Contains(t, err.Error(), tt.want)
		}
	}
}

func TestBrowserActionChecks(t *testing.T) {
	reg := browserRegistry(t, nil)
	tests := []struct {
		action string
		params map[string]any
		want   string
	}{
		{"browser.click", map[string]any{}, "missing parameter target"},
		{"browser.click", map[string]any{"target": map[string]any{"text": "a", "css": "b"}}, "give exactly one locator"},
		{"browser.select", map[string]any{"target": map[string]any{"label": "c"}}, "give value or values"},
		{"browser.select", map[string]any{"target": map[string]any{"label": "c"}, "value": "a", "values": []any{"b"}}, "give value or values, not more than one"},
		{"browser.select", map[string]any{"target": map[string]any{"label": "c"}, "values": []any{1}}, "values must be a list of strings"},
		{"browser.read", map[string]any{"target": map[string]any{"label": "c"}, "property": "href"}, `property "href" must be text or value; read an attribute with attribute:`},
		{"browser.read", map[string]any{"target": map[string]any{"label": "c"}, "property": "text", "attribute": "href"}, "give property or attribute, not more than one"},
		{"browser.press", map[string]any{}, "missing parameter key"},
		{"browser.goto", map[string]any{"url": "/x", "timeout": "soon"}, "timeout"},
	}
	for _, tt := range tests {
		check, ok := reg.Action(tt.action)
		require.True(t, ok, tt.action)
		var msgs []string
		for _, p := range check(tt.params) {
			msgs = append(msgs, p.Message)
		}
		assert.Contains(t, strings.Join(msgs, "\n"), tt.want, "%s %v", tt.action, tt.params)
	}
	check, _ := reg.Action("browser.fill")
	assert.Empty(t, check(map[string]any{"target": map[string]any{"label": "Password"}, "value": "{{secret.pw}}", "session": "ui", "timeout": "5s"}))
	sess, ok := reg.SessionType("browser")
	require.True(t, ok)
	assert.Empty(t, sess(map[string]any{"engine": "{{input.engine}}", "base_url": "{{env.url}}", "viewport": map[string]any{"width": "{{input.w}}", "height": 600}}))
	assert.NotEmpty(t, sess(map[string]any{"engine": "edge"}))
	assert.Equal(t, "browser", reg.ActionSession("browser.goto"))
}
