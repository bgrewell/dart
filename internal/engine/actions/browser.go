package actions

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bgrewell/dart/internal/browser"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/procedure"
)

// BrowserDriver is what browser sessions need of the run's browser
// helper; *browser.Driver implements it.
type BrowserDriver interface {
	// Call sends op to the helper, starting it on first use, and decodes
	// its result into out.
	Call(ctx context.Context, op string, params any, timeout time.Duration, out any) error
	// AddBrowser records a browser a session opened, for the run record.
	AddBrowser(browser.BrowserVersion)
}

// DefaultBrowserTimeout is how long a browser action waits for its
// target, or a page to load, when the step sets no timeout.
const DefaultBrowserTimeout = 30 * time.Second

// openTimeout bounds launching or connecting to a browser.
const openTimeout = 60 * time.Second

// browserEngines are the engines a browser session can run.
var browserEngines = []string{"chromium", "firefox", "webkit"}

// browserSessionKind is the browser session type: a browser context and
// its page, in the run's browser helper, which the browser steps that
// name it share.
func browserSessionKind(d BrowserDriver) engine.SessionKind {
	return engine.SessionKind{
		Name:        procedure.SessionTypeBrowser,
		Description: "A browser page that the browser steps naming it share, with its own cookies and storage: launched by DART, or in a remote Playwright browser server.",
		Params: []engine.Param{
			{Name: "engine", Type: engine.ParamString, Description: "chromium (default), firefox or webkit."},
			{Name: "headless", Type: engine.ParamBool, Description: "Run the browser without a window (default true)."},
			{Name: "base_url", Type: engine.ParamString, Description: "An absolute http or https URL that browser.goto's relative URLs resolve against, as the http session's does."},
			{Name: "viewport", Type: engine.ParamAny, Description: "The page's size: {width: 1280, height: 720}."},
			{Name: "locale", Type: engine.ParamString, Description: "The browser's locale, such as en-GB."},
			{Name: "timezone", Type: engine.ParamString, Description: "The browser's time zone, such as Europe/London."},
			{Name: "connect", Type: engine.ParamString, Description: "A Playwright browser server's ws:// or wss:// endpoint to run in, instead of launching a browser."},
			{Name: "device_scale_factor", Type: engine.ParamAny, Description: "Device pixels per CSS pixel, such as 2 for a high-density screen (default 1)."},
			{Name: "color_scheme", Type: engine.ParamString, Description: "The color scheme the page sees: light or dark."},
			{Name: "reduced_motion", Type: engine.ParamBool, Description: "Ask the page to reduce its motion, as a person can (default false)."},
			{Name: "diagnostics", Type: engine.ParamString, Description: "When a step that used the session leaves a screenshot and DOM snapshot of its page: on_failure (default), always or never."},
			{Name: "trace", Type: engine.ParamString, Description: "Record a Playwright trace of the session, kept on_failure, always, or never (default)."},
		},
		Check: func(p engine.Params) []engine.Problem {
			var out []engine.Problem
			if e, ok := p["engine"].(string); ok && !procedure.HasReferences(e) && !slices.Contains(browserEngines, e) {
				out = append(out, engine.Problem{Param: "engine", Message: fmt.Sprintf("engine %q must be one of %s", e, strings.Join(browserEngines, ", "))})
			}
			if raw, ok := p["base_url"].(string); ok && !procedure.HasReferences(raw) {
				if _, err := parseBaseURL(raw); err != nil {
					out = append(out, engine.Problem{Param: "base_url", Message: err.Error()})
				}
			}
			if raw, ok := p["connect"].(string); ok && !procedure.HasReferences(raw) {
				if err := checkConnect(raw); err != nil {
					out = append(out, engine.Problem{Param: "connect", Message: err.Error()})
				}
			}
			if v, ok := p["viewport"]; ok {
				if _, err := viewport(v); err != nil {
					out = append(out, engine.Problem{Param: "viewport", Message: err.Error()})
				}
			}
			return append(out, checkEvidenceParams(p)...)
		},
		Open: func(ctx context.Context, name string, p engine.Params) (engine.Session, error) {
			return openBrowserSession(ctx, d, name, p)
		},
	}
}

// browserSession is an open browser session: a page in the helper.
type browserSession struct {
	name string
	d    BrowserDriver
	base *url.URL
	// diagnostics and trace say when the session leaves evidence.
	diagnostics, trace string

	mu sync.Mutex
	// masks are the targets filled with secrets, which the session's
	// screenshots cover.
	masks []map[string]any
	// failed says a step that used the session failed.
	failed bool
}

func openBrowserSession(ctx context.Context, d BrowserDriver, name string, p engine.Params) (*browserSession, error) {
	if d == nil {
		return nil, errors.New("browser sessions are not available here")
	}
	s := &browserSession{name: name, d: d}
	req := map[string]any{"session": name, "timeout_ms": openTimeout.Milliseconds()}
	eng, err := p.String("engine", "chromium")
	if err != nil {
		return nil, err
	}
	if !slices.Contains(browserEngines, eng) {
		return nil, fmt.Errorf("engine %q must be one of %s", eng, strings.Join(browserEngines, ", "))
	}
	req["engine"] = eng
	headless, err := p.Bool("headless", true)
	if err != nil {
		return nil, err
	}
	req["headless"] = headless
	raw, err := p.String("base_url", "")
	if err != nil {
		return nil, err
	}
	if raw != "" {
		if s.base, err = parseBaseURL(raw); err != nil {
			return nil, err
		}
		req["base_url"] = s.base.String()
	}
	for _, k := range []string{"locale", "timezone", "connect"} {
		v, err := p.String(k, "")
		if err != nil {
			return nil, err
		}
		if v != "" {
			req[k] = v
		}
	}
	if c, ok := req["connect"].(string); ok {
		if err := checkConnect(c); err != nil {
			return nil, err
		}
	}
	if v, ok := p["viewport"]; ok {
		vp, err := viewport(v)
		if err != nil {
			return nil, err
		}
		req["viewport"] = vp
	}
	if err := s.evidenceOptions(p, req); err != nil {
		return nil, err
	}
	var opened struct {
		Engine  string `json:"engine"`
		Version string `json:"browser_version"`
	}
	if err := d.Call(ctx, "open", req, openTimeout, &opened); err != nil {
		return nil, err
	}
	d.AddBrowser(browser.BrowserVersion{Engine: opened.Engine, Version: opened.Version})
	return s, nil
}

// resolve returns the URL browser.goto opens: raw itself when it is
// absolute, else raw resolved against the base URL.
func (s *browserSession) resolve(raw string) (string, error) {
	ref, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("url %q: %v", raw, err)
	}
	if ref.IsAbs() {
		return raw, nil
	}
	if s.base == nil {
		return "", fmt.Errorf("url %q is relative, but session %q has no base_url to resolve it against", raw, s.name)
	}
	return s.base.ResolveReference(ref).String(), nil
}

// checkConnect checks a browser server endpoint.
func checkConnect(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Host == "" {
		return fmt.Errorf("connect %q must be a ws:// or wss:// URL, such as ws://browsers:3000/", raw)
	}
	return nil
}

// viewport reads {width, height}, both positive whole numbers.
func viewport(v any) (map[string]int, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("viewport must be a mapping: {width: 1280, height: 720}")
	}
	out := map[string]int{}
	for k, raw := range m {
		if k != "width" && k != "height" {
			return nil, fmt.Errorf("viewport has unknown key %q: it takes width and height", k)
		}
		n, ok := wholeNumber(raw)
		if !ok || n <= 0 {
			if s, isString := raw.(string); isString && procedure.HasReferences(s) {
				continue // checked when the session opens
			}
			return nil, fmt.Errorf("viewport %s must be a positive whole number", k)
		}
		out[k] = n
	}
	if len(m) != 2 {
		return nil, errors.New("viewport needs both width and height")
	}
	return out, nil
}

func wholeNumber(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case uint64:
		return int(n), true
	case float64:
		if n == float64(int(n)) {
			return int(n), true
		}
	case string:
		var i int
		if _, err := fmt.Sscanf(n, "%d", &i); err == nil && fmt.Sprint(i) == n {
			return i, true
		}
	}
	return 0, false
}

// The locators a target can use: exactly one of them.
var locatorKinds = []string{"role", "label", "text", "placeholder", "testid", "css"}

// checkTarget checks a target's literal form: a mapping with exactly one
// locator; name only with role; exact only with role, label, text or
// placeholder.
func checkTarget(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		if s, isString := v.(string); isString && procedure.HasReferences(s) {
			return errors.New("target must be a mapping, such as {role: button, name: Save}; it cannot be a reference, though its values can")
		}
		return errors.New("target must be a mapping, such as {role: button, name: Save} or {label: Name}")
	}
	var kinds []string
	for k := range m {
		switch {
		case slices.Contains(locatorKinds, k):
			kinds = append(kinds, k)
		case k == "name", k == "exact":
		default:
			return fmt.Errorf("target has unknown key %q: it takes one of %s, with name (for role) and exact", k, strings.Join(locatorKinds, ", "))
		}
	}
	sort.Strings(kinds)
	switch {
	case len(kinds) == 0:
		return fmt.Errorf("target needs one of %s", strings.Join(locatorKinds, ", "))
	case len(kinds) > 1:
		return fmt.Errorf("target gives %s: give exactly one locator", strings.Join(kinds, " and "))
	}
	if _, ok := m["name"]; ok && kinds[0] != "role" {
		return fmt.Errorf("target's name goes with role, not %s", kinds[0])
	}
	if _, ok := m["exact"]; ok && (kinds[0] == "testid" || kinds[0] == "css") {
		return fmt.Errorf("target's exact goes with role, label, text or placeholder, not %s", kinds[0])
	}
	if e, ok := m["exact"]; ok {
		if _, isBool := e.(bool); !isBool {
			if s, isString := e.(string); !isString || !procedure.HasReferences(s) {
				return errors.New("target's exact must be true or false")
			}
		}
	}
	for _, k := range append(kinds, "name") {
		if v, ok := m[k]; ok {
			if _, isString := v.(string); !isString {
				return fmt.Errorf("target's %s must be a string", k)
			}
		}
	}
	return nil
}

// target reads a resolved target for the helper.
func target(p engine.Params, required bool) (map[string]any, error) {
	v, ok := p["target"]
	if !ok || v == nil {
		if required {
			return nil, errors.New("target is required")
		}
		return nil, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, checkTarget(v)
	}
	out := make(map[string]any, len(m))
	for k, val := range m {
		// A reference resolves to text: exact: "{{input.exact}}" is "true"
		if s, isString := val.(string); isString && k == "exact" && (s == "true" || s == "false") {
			val = s == "true"
		}
		out[k] = val
	}
	if err := checkTarget(out); err != nil {
		return nil, err
	}
	return out, nil
}

// describeTarget names a target for results: role button "Save",
// label "Name", css #who.
func describeTarget(t map[string]any) string {
	if t == nil {
		return "the page"
	}
	for _, k := range locatorKinds {
		v, ok := t[k]
		if !ok {
			continue
		}
		s := fmt.Sprint(v)
		if k == "css" {
			return "css " + s
		}
		out := fmt.Sprintf("%s %q", k, s)
		if k == "role" {
			out = "role " + s
			if name, ok := t["name"]; ok {
				out += fmt.Sprintf(" %q", fmt.Sprint(name))
			}
		}
		if e, ok := t["exact"].(bool); ok && e {
			out += " (exact)"
		}
		return out
	}
	return "the target"
}

var (
	sessionParam = engine.Param{Name: procedure.SessionParam, Type: engine.ParamString,
		Description: "The browser session the step runs in (default browser)."}
	browserTimeoutParam = engine.Param{Name: "timeout", Type: engine.ParamDuration,
		Description: "How long to wait for the target to be ready, or the page to load (default 30s)."}
	targetParam = engine.Param{Name: "target", Type: engine.ParamAny, Required: true,
		Description: "The element: one of role (with name), label, text, placeholder, testid or css, and exact."}
)

// checkTargetParam is a Check for a call with a target parameter.
func checkTargetParam(p engine.Params) []engine.Problem {
	if v, ok := p["target"]; ok {
		if err := checkTarget(v); err != nil {
			return []engine.Problem{{Param: "target", Message: err.Error()}}
		}
	}
	return nil
}

// browserOp is a browser action: the helper op it sends, and what it
// adds to the request.
type browserOp struct {
	name, op, desc string
	params         []engine.Param
	exclusive      [][]string
	given          func(engine.Params) []engine.Problem
	check          func(engine.Params) []engine.Problem
	// build adds the action's own fields to the request.
	build func(s *browserSession, p engine.Params, req map[string]any) error
}

func browserActions(d BrowserDriver) []engine.Action {
	withTarget := func(s *browserSession, p engine.Params, req map[string]any) error {
		t, err := target(p, true)
		req["target"] = t
		return err
	}
	ops := []browserOp{
		{name: "browser.goto", op: "goto", desc: "Opens a URL in the page; a relative one resolves against the session's base_url.",
			params: []engine.Param{{Name: "url", Type: engine.ParamString, Required: true, Description: "The URL to open."}},
			build: func(s *browserSession, p engine.Params, req map[string]any) error {
				raw, err := p.String("url", "")
				if err != nil {
					return err
				}
				req["url"], err = s.resolve(raw)
				return err
			}},
		{name: "browser.click", op: "click", desc: "Clicks the target, once it is visible, stable and enabled.",
			params: []engine.Param{targetParam}, check: checkTargetParam, build: withTarget},
		{name: "browser.fill", op: "fill", desc: "Fills the target, an input, textarea or editable element, with value.",
			params: []engine.Param{targetParam, {Name: "value", Type: engine.ParamString, Required: true, Description: "The text to fill in; a secret is never recorded."}},
			check:  checkTargetParam,
			build: func(s *browserSession, p engine.Params, req map[string]any) error {
				if err := withTarget(s, p, req); err != nil {
					return err
				}
				v, err := p.String("value", "")
				req["value"] = v
				return err
			}},
		{name: "browser.select", op: "select", desc: "Selects options of the target, a select element, by value or label.",
			params: []engine.Param{targetParam,
				{Name: "value", Type: engine.ParamString, Description: "The option to select."},
				{Name: "values", Type: engine.ParamAny, Description: "The options to select, in a multiple select."}},
			exclusive: [][]string{{"value", "values"}},
			// A value given as a reference counts: it is resolved when the
			// step runs
			given: func(p engine.Params) []engine.Problem {
				if !p.Has("value") && !p.Has("values") {
					return []engine.Problem{{Message: "give value or values"}}
				}
				return nil
			},
			check: func(p engine.Params) []engine.Problem {
				out := checkTargetParam(p)
				if raw, ok := p["values"]; ok {
					if _, err := stringList(raw); err != nil {
						out = append(out, engine.Problem{Param: "values", Message: err.Error()})
					}
				}
				return out
			},
			build: func(s *browserSession, p engine.Params, req map[string]any) error {
				if err := withTarget(s, p, req); err != nil {
					return err
				}
				if raw, ok := p["values"]; ok {
					vs, err := stringList(raw)
					req["values"] = vs
					return err
				}
				if !p.Has("value") {
					return errors.New("give value or values")
				}
				v, err := p.String("value", "")
				req["values"] = []string{v}
				return err
			}},
		{name: "browser.press", op: "press", desc: "Presses a key, such as Enter or Control+A, in the target or the page.",
			params: []engine.Param{{Name: "key", Type: engine.ParamString, Required: true, Description: "The key, as Playwright names keys: Enter, Tab, ArrowDown, Control+A."},
				{Name: "target", Type: engine.ParamAny, Description: "The element to press it in; the page when not given."}},
			check: checkTargetParam,
			build: func(s *browserSession, p engine.Params, req map[string]any) error {
				t, err := target(p, false)
				if err != nil {
					return err
				}
				if t != nil {
					req["target"] = t
				}
				k, err := p.String("key", "")
				req["key"] = k
				return err
			}},
		{name: "browser.check", op: "check", desc: "Checks the target, a checkbox or radio button.",
			params: []engine.Param{targetParam}, check: checkTargetParam, build: withTarget},
		{name: "browser.uncheck", op: "uncheck", desc: "Unchecks the target, a checkbox.",
			params: []engine.Param{targetParam}, check: checkTargetParam, build: withTarget},
		{name: "browser.read", op: "read", desc: "Reads the target's text, value or an attribute into the document {\"value\": ...}, for outputs and json assertions.",
			params: []engine.Param{targetParam,
				{Name: "property", Type: engine.ParamString, Description: "text (default), the element's visible text; or value, an input's value."},
				{Name: "attribute", Type: engine.ParamString, Description: "An attribute to read instead, such as href; null when the element has none."}},
			exclusive: [][]string{{"property", "attribute"}},
			check: func(p engine.Params) []engine.Problem {
				out := checkTargetParam(p)
				if v, ok := p["property"].(string); ok && !procedure.HasReferences(v) && v != "text" && v != "value" {
					out = append(out, engine.Problem{Param: "property", Message: fmt.Sprintf("property %q must be text or value; read an attribute with attribute:", v)})
				}
				return out
			},
			build: func(s *browserSession, p engine.Params, req map[string]any) error {
				if err := withTarget(s, p, req); err != nil {
					return err
				}
				if p.Has("attribute") {
					a, err := p.String("attribute", "")
					req["attribute"] = a
					return err
				}
				prop, err := p.String("property", "text")
				if err != nil {
					return err
				}
				if prop != "text" && prop != "value" {
					return fmt.Errorf("property %q must be text or value", prop)
				}
				req["property"] = prop
				return nil
			}},
	}
	out := make([]engine.Action, 0, len(ops))
	for _, o := range ops {
		out = append(out, o.action(d))
	}
	return out
}

func (o browserOp) action(d BrowserDriver) engine.Action {
	return engine.Action{
		Name:        o.name,
		Description: o.desc,
		Params:      append(append([]engine.Param{}, o.params...), sessionParam, browserTimeoutParam),
		Observes:    procedure.SessionTypeBrowser,
		Session:     procedure.SessionTypeBrowser,
		Check:       o.check,
		Exclusive:   o.exclusive,
		Given:       o.given,
		Run: func(ctx context.Context, step engine.StepContext, p engine.Params) (*engine.Observation, error) {
			return o.run(ctx, step, p)
		},
	}
}

// run sends the action to its session's page and records the page it
// leaves.
func (o browserOp) run(ctx context.Context, step engine.StepContext, p engine.Params) (*engine.Observation, error) {
	s, err := stepBrowserSession(ctx, step, p)
	if err != nil {
		return nil, err
	}
	timeout, err := p.Duration("timeout", DefaultBrowserTimeout)
	if err != nil {
		return nil, err
	}
	req := map[string]any{"session": s.name, "timeout_ms": timeout.Milliseconds()}
	if err := o.build(s, p, req); err != nil {
		return nil, err
	}
	secret := o.op == "fill" && step.Sensitive != nil && step.Sensitive(fmt.Sprint(req["value"]))
	if secret {
		req["secret"] = true
	}
	var res struct {
		URL       string `json:"url"`
		Title     string `json:"title"`
		Value     *any   `json:"value"`
		InputType string `json:"input_type"`
	}
	start := time.Now()
	err = s.d.Call(ctx, o.op, req, timeout, &res)
	obs := &engine.Observation{Kind: procedure.SessionTypeBrowser, Browser: &engine.BrowserRecord{Session: s.name, URL: res.URL, Title: res.Title,
		DurationMS: time.Since(start).Milliseconds()}}
	if secret {
		// Masked even when the fill failed: the field may hold part of it
		t, _ := req["target"].(map[string]any)
		s.mask(t)
		if err == nil && res.InputType != "password" {
			obs.Warnings = append(obs.Warnings, secretFieldWarning(t, res.InputType))
		}
	}
	if err != nil {
		return obs, fmt.Errorf("%s: %w", o.name, err)
	}
	if o.op == "read" {
		var v any
		if res.Value != nil {
			v = *res.Value
		}
		obs.Document, obs.HasDocument = map[string]any{"value": v}, true
	}
	return obs, nil
}

// stepBrowserSession returns the browser session a step names, or the
// default one.
func stepBrowserSession(ctx context.Context, step engine.StepContext, p engine.Params) (*browserSession, error) {
	name, err := p.String(procedure.SessionParam, procedure.DefaultBrowserSession)
	if err != nil {
		return nil, err
	}
	if step.Session == nil {
		return nil, fmt.Errorf("session %q: this run has no sessions", name)
	}
	sess, err := step.Session(ctx, name)
	if err != nil {
		return nil, err
	}
	s, ok := sess.(*browserSession)
	if !ok {
		return nil, fmt.Errorf("session %q is not a browser session", name)
	}
	return s, nil
}

// stringList reads a list of strings.
func stringList(v any) ([]string, error) {
	switch l := v.(type) {
	case []string:
		return l, nil
	case []any:
		out := make([]string, 0, len(l))
		for _, item := range l {
			s, ok := item.(string)
			if !ok {
				return nil, errors.New("values must be a list of strings")
			}
			out = append(out, s)
		}
		return out, nil
	case string:
		if procedure.HasReferences(l) {
			return nil, errors.New("values must be a list; its items can be references")
		}
	}
	return nil, errors.New("values must be a list of strings")
}
