package actions

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/procedure"
)

// DefaultAssertTimeout is how long a browser assertion polls the page in
// a step's assert:, a then: step or the final check, when it sets no
// timeout. At a decision point it looks once a round, and the decision
// polls.
const DefaultAssertTimeout = 5 * time.Second

// assertPoll is how often a browser assertion looks at the page again.
const assertPoll = 100 * time.Millisecond

// pageQuery is what the helper's query op finds: the page, and the
// target's matches when there is a target.
type pageQuery struct {
	URL       string  `json:"url"`
	Title     string  `json:"title"`
	Count     int     `json:"count"`
	Visible   bool    `json:"visible"`
	Text      *string `json:"text"`
	Value     *string `json:"value"`
	ReadError string  `json:"read_error"`
}

// judge decides a verdict from one look at the page; done says the
// verdict is final even though it did not pass, as for a parameter error.
type judge func(q pageQuery) (v engine.Verdict, done bool)

// browserAssertion is a live browser assertion: what it asks the helper
// for, and how it judges each answer.
type browserAssertion struct {
	name, desc string
	params     []engine.Param
	oneOf      [][]string
	check      func(engine.Params) []engine.Problem
	// target says the assertion looks at a target rather than the page.
	target bool
	want   []string
	// prepare reads the parameters into a judge.
	prepare func(p engine.Params, t map[string]any) (judge, error)
}

var (
	assertTimeoutParam = engine.Param{Name: "timeout", Type: engine.ParamDuration,
		Description: "How long to keep looking before it fails (default 5s). At a decision point the decision's own timeout applies instead."}
	assertSessionParam = engine.Param{Name: procedure.SessionParam, Type: engine.ParamString,
		Description: "The browser session whose page to look at: by default the step's own, or browser."}
)

func browserAssertions(_ BrowserDriver) []engine.Assertion {
	textParams := []engine.Param{
		{Name: "equals", Type: engine.ParamString, Description: "The whole text, leading and trailing space aside."},
		{Name: "contains", Type: engine.ParamString, Description: "Text it contains."},
		{Name: "matches", Type: engine.ParamString, Description: "A regular expression (RE2) it matches somewhere; anchor it with ^ and $ for the whole text."},
	}
	textOneOf := [][]string{{"equals", "contains", "matches"}}
	checkText := func(p engine.Params) []engine.Problem {
		out := checkTargetParam(p)
		if s, ok := p["matches"].(string); ok && !procedure.HasReferences(s) {
			if _, err := regexp.Compile(s); err != nil {
				out = append(out, engine.Problem{Param: "matches", Message: fmt.Sprintf("matches is not a valid regular expression: %v", err)})
			}
		}
		return out
	}
	tp := engine.Param{Name: "target", Type: engine.ParamAny, Required: true, Description: targetParam.Description}
	defs := []browserAssertion{
		{name: "browser.visible", desc: "The target is on the page and visible: exactly one element matches it.",
			params: []engine.Param{tp}, check: checkTargetParam, target: true,
			prepare: func(_ engine.Params, t map[string]any) (judge, error) {
				expected := describeTarget(t) + " visible"
				return func(q pageQuery) (engine.Verdict, bool) {
					v := engine.Verdict{Expected: expected, Passed: q.Count == 1 && q.Visible, Actual: matchState(q)}
					if q.Count > 1 {
						v.Message = ambiguous(q.Count)
					}
					return v, false
				}, nil
			}},
		{name: "browser.hidden", desc: "The target is not visible: no element matches it, or the one that does is hidden.",
			params: []engine.Param{tp}, check: checkTargetParam, target: true,
			prepare: func(_ engine.Params, t map[string]any) (judge, error) {
				expected := describeTarget(t) + " hidden or absent"
				return func(q pageQuery) (engine.Verdict, bool) {
					v := engine.Verdict{Expected: expected, Passed: q.Count == 0 || (q.Count == 1 && !q.Visible), Actual: matchState(q)}
					if q.Count > 1 {
						v.Message = ambiguous(q.Count)
					}
					return v, false
				}, nil
			}},
		{name: "browser.text", desc: "The target's visible text equals, contains or matches the given text.",
			params: append([]engine.Param{tp}, textParams...), oneOf: textOneOf, check: checkText, target: true, want: []string{"text"},
			prepare: func(p engine.Params, t map[string]any) (judge, error) {
				m, err := newTextMatch(p)
				if err != nil {
					return nil, err
				}
				expected := describeTarget(t) + " with text " + m.expected
				return func(q pageQuery) (engine.Verdict, bool) {
					return elementVerdict(q, expected, q.Text, m), false
				}, nil
			}},
		{name: "browser.value", desc: "The target's value, an input's, equals the given text.",
			params: []engine.Param{tp, {Name: "equals", Type: engine.ParamString, Required: true, Description: "The value."}},
			check:  checkTargetParam, target: true, want: []string{"value"},
			prepare: func(p engine.Params, t map[string]any) (judge, error) {
				want, err := p.String("equals", "")
				if err != nil {
					return nil, err
				}
				m := textMatch{expected: fmt.Sprintf("%q", want), match: func(s string) bool { return s == want }}
				expected := describeTarget(t) + " with value " + m.expected
				return func(q pageQuery) (engine.Verdict, bool) {
					return elementVerdict(q, expected, q.Value, m), false
				}, nil
			}},
		{name: "browser.url", desc: "The page's URL equals, contains or matches the given text.",
			params: textParams, oneOf: textOneOf, check: checkText,
			prepare: func(p engine.Params, _ map[string]any) (judge, error) {
				m, err := newTextMatch(p)
				if err != nil {
					return nil, err
				}
				return func(q pageQuery) (engine.Verdict, bool) {
					return engine.Verdict{Expected: "URL " + m.expected, Actual: q.URL, Passed: m.match(q.URL)}, false
				}, nil
			}},
		{name: "browser.title", desc: "The page's title equals, contains or matches the given text.",
			params: textParams, oneOf: textOneOf, check: checkText,
			prepare: func(p engine.Params, _ map[string]any) (judge, error) {
				m, err := newTextMatch(p)
				if err != nil {
					return nil, err
				}
				return func(q pageQuery) (engine.Verdict, bool) {
					return engine.Verdict{Expected: "title " + m.expected, Actual: fmt.Sprintf("%q", q.Title), Passed: m.match(q.Title)}, false
				}, nil
			}},
	}
	out := make([]engine.Assertion, 0, len(defs))
	for _, b := range defs {
		out = append(out, b.assertion())
	}
	return out
}

func (b browserAssertion) assertion() engine.Assertion {
	return engine.Assertion{
		Name:        b.name,
		Description: b.desc + " It looks at the live page, again and again until it passes or its timeout ends.",
		Params:      append(append([]engine.Param{}, b.params...), assertSessionParam, assertTimeoutParam),
		Check:       b.check,
		OneOf:       b.oneOf,
		LiveEval:    b.eval,
		Session:     procedure.SessionTypeBrowser,
	}
}

// eval looks at the page until the assertion passes, or, when it may not
// wait or its timeout ends, gives the last look's verdict.
func (b browserAssertion) eval(ctx context.Context, live engine.LiveContext, p engine.Params) engine.Verdict {
	name := pageSession(live, p)
	sess, ok := live.Session(name)
	if !ok {
		return engine.Verdict{Err: fmt.Errorf("session %s has no page yet: no step has used it", name)}
	}
	s, ok := sess.(*browserSession)
	if !ok {
		return engine.Verdict{Err: fmt.Errorf("session %q is not a browser session", name)}
	}
	timeout, err := p.Duration("timeout", DefaultAssertTimeout)
	if err != nil {
		return engine.Verdict{Err: err}
	}
	var t map[string]any
	if b.target {
		if t, err = target(p, true); err != nil {
			return engine.Verdict{Err: err}
		}
	}
	j, err := b.prepare(p, t)
	if err != nil {
		return engine.Verdict{Err: err}
	}
	req := map[string]any{"session": s.name}
	if t != nil {
		req["target"] = t
		if len(b.want) > 0 {
			req["want"] = b.want
		}
	}
	deadline := time.Now().Add(timeout)
	for {
		var q pageQuery
		if err := s.d.Call(ctx, "query", req, DefaultBrowserTimeout, &q); err != nil {
			return engine.Verdict{Err: fmt.Errorf("looking at the page: %w", err)}
		}
		v, done := j(q)
		if v.Passed || done || !live.Wait || !time.Now().Before(deadline) {
			if !v.Passed && live.Wait && v.Message == "" {
				v.Message = fmt.Sprintf("still so after %s", timeout)
			}
			return v
		}
		select {
		case <-ctx.Done():
			return engine.Verdict{Err: ctx.Err()}
		case <-time.After(assertPoll):
		}
	}
}

// pageSession is the session whose page an assertion looks at: the one
// it names, else the step's own browser session, else the default one.
func pageSession(live engine.LiveContext, p engine.Params) string {
	if name, err := p.String(procedure.SessionParam, ""); err == nil && name != "" {
		return name
	}
	if o := live.Observation; o != nil && o.Browser != nil && o.Browser.Session != "" {
		return o.Browser.Session
	}
	return procedure.DefaultBrowserSession
}

// textMatch is a comparison of text, described for results.
type textMatch struct {
	expected string
	match    func(string) bool
}

// newTextMatch reads equals, contains or matches. equals ignores leading
// and trailing space, as a page's text is laid out with it.
func newTextMatch(p engine.Params) (textMatch, error) {
	switch {
	case p.Has("equals"):
		want, err := p.String("equals", "")
		if err != nil {
			return textMatch{}, err
		}
		want = strings.TrimSpace(want)
		return textMatch{expected: fmt.Sprintf("equal to %q", want), match: func(s string) bool { return strings.TrimSpace(s) == want }}, nil
	case p.Has("contains"):
		want, err := p.String("contains", "")
		if err != nil {
			return textMatch{}, err
		}
		return textMatch{expected: fmt.Sprintf("containing %q", want), match: func(s string) bool { return strings.Contains(s, want) }}, nil
	case p.Has("matches"):
		pat, err := p.String("matches", "")
		if err != nil {
			return textMatch{}, err
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return textMatch{}, fmt.Errorf("matches is not a valid regular expression: %w", err)
		}
		return textMatch{expected: "matching " + pat, match: re.MatchString}, nil
	}
	return textMatch{}, errors.New("give one of equals, contains or matches")
}

// elementVerdict judges a target's text or value.
func elementVerdict(q pageQuery, expected string, got *string, m textMatch) engine.Verdict {
	v := engine.Verdict{Expected: expected}
	switch {
	case q.Count != 1:
		v.Actual = matchState(q)
		if q.Count > 1 {
			v.Message = ambiguous(q.Count)
		}
	case got == nil:
		v.Actual = "nothing to read"
		v.Message = q.ReadError
	default:
		v.Actual = fmt.Sprintf("%q", *got)
		v.Passed = m.match(*got)
	}
	return v
}

// matchState describes what a target matched.
func matchState(q pageQuery) string {
	switch {
	case q.Count == 0:
		return "no element matches"
	case q.Count > 1:
		return fmt.Sprintf("%d elements match", q.Count)
	case q.Visible:
		return "visible"
	}
	return "hidden"
}

func ambiguous(n int) string {
	return fmt.Sprintf("the target matches %d elements: make it match one, with exact: true or another locator", n)
}
