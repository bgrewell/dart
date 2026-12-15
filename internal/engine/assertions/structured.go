package assertions

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/jsonpath"
	"github.com/bgrewell/dart/internal/procedure"
)

// The structured assertions: http.header and http.duration judge an
// http.request's response; json.equals, json.count, json.matches,
// json.exists and json.type judge the matches of a JSONPath query in the
// action's JSON document or, with from: response, in an http.request's
// whole response. Each is a pure function of the observation, so a
// decision point can evaluate it again and get the same answer.

// structuredAssertions returns the assertions this file defines.
func structuredAssertions() []engine.Assertion {
	out := []engine.Assertion{httpHeader(), httpDuration(), jsonEquals(), jsonCount(), jsonMatches(), jsonExists(), jsonType()}
	for i := range out {
		out[i].Eval = masked(out[i].Eval)
	}
	return out
}

// masked judges with eval, then masks in the verdict the credentials of
// an http.request's response, which an assertion judges as they were
// but which a run never records: a session's Set-Cookie shows as
// sid=***.
func masked(eval engine.AssertionFunc) engine.AssertionFunc {
	return func(obs *engine.Observation, p engine.Params) engine.Verdict {
		v := eval(obs, p)
		if obs != nil && obs.HTTP != nil {
			v.Expected, v.Actual, v.Message = obs.HTTP.MaskText(v.Expected), obs.HTTP.MaskText(v.Actual), obs.HTTP.MaskText(v.Message)
		}
		return v
	}
}

// fromParam is the parameter that reads a view of the result rather
// than its JSON document.
var fromParam = engine.Param{Name: "from", Type: engine.ParamString, Description: "response: read an http.request step's whole response, {status, headers, body}, rather than its JSON document."}

var pathParam = engine.Param{Name: "path", Type: engine.ParamPath, Required: true, Description: "A JSONPath query into the action's JSON document, or into the response with from: response."}

// checkFrom checks a literal from.
func checkFrom(p engine.Params) []engine.Problem {
	if f, ok := p["from"].(string); ok && f != procedure.OutputFromResponse {
		return []engine.Problem{{Param: "from", Message: fmt.Sprintf("from %q must be %s, or left out to read the action's JSON document", f, procedure.OutputFromResponse)}}
	}
	return nil
}

// exactlyOne checks that exactly one of names is given.
func exactlyOne(p engine.Params, names ...string) []engine.Problem {
	n := 0
	for _, name := range names {
		if p.Has(name) {
			n++
		}
	}
	if n != 1 {
		return []engine.Problem{{Message: "give exactly one of " + strings.Join(names, ", ")}}
	}
	return nil
}

// jsonTypeParam reads json.type's is: one of jsonTypes, or a YAML null,
// which is the type null.
func jsonTypeParam(p engine.Params) (string, error) {
	switch v := p["is"].(type) {
	case nil:
		return "null", nil
	case string:
		if !contains(jsonTypes, v) {
			return "", fmt.Errorf("type %q is not one of %s", v, strings.Join(jsonTypes, ", "))
		}
		return v, nil
	default:
		return "", fmt.Errorf("type %v must be one of %s", v, strings.Join(jsonTypes, ", "))
	}
}

// selectFrom evaluates path against the document from: names. ok is
// false, with the verdict to return, when there is nothing to evaluate.
func selectFrom(name string, obs *engine.Observation, p engine.Params) (*jsonpath.Path, []any, engine.Verdict, bool) {
	raw, err := p.String("path", "")
	if err != nil {
		return nil, nil, engine.Verdict{Err: err}, false
	}
	query, err := jsonpath.Parse(raw)
	if err != nil {
		return nil, nil, engine.Verdict{Err: err}, false
	}
	from, err := p.String("from", "")
	if err != nil {
		return nil, nil, engine.Verdict{Err: err}, false
	}
	if from != "" && from != procedure.OutputFromResponse {
		return nil, nil, engine.Verdict{Err: fmt.Errorf("from %q must be %s", from, procedure.OutputFromResponse)}, false
	}
	doc, ok := obs.JudgedView(from)
	if !ok {
		if from != "" {
			return nil, nil, engine.Verdict{Err: fmt.Errorf("%s with from: %s reads the response of an http.request step", name, from)}, false
		}
		what := "response"
		if obs != nil && obs.CLI != nil {
			what = "stdout"
		}
		return nil, nil, engine.Verdict{
			Expected: fmt.Sprintf("a JSON document with %s", raw),
			Actual:   what + " is not JSON",
			Message:  fmt.Sprintf("%s reads the action's JSON document: a cli.exec stdout or http.request body that is JSON", name),
		}, false
	}
	return query, query.Select(doc), engine.Verdict{}, true
}

// httpHeader is http.header: a response header exists, or not, or its
// value equals, contains or matches the one given.
func httpHeader() engine.Assertion {
	ops := []string{"equals", "contains", "matches", "exists"}
	return engine.Assertion{
		Name:        "http.header",
		Description: "A response header, named in any case, equals, contains or matches a value, or exists or not.",
		Requires:    "http",
		Params: []engine.Param{
			{Name: "name", Type: engine.ParamString, Required: true, Description: "The header's name, in any case."},
			{Name: "equals", Type: engine.ParamString, Description: "The value it must have."},
			{Name: "contains", Type: engine.ParamString, Description: "Text its value must contain."},
			{Name: "matches", Type: engine.ParamString, Description: "An RE2 regular expression its value must match."},
			{Name: "exists", Type: engine.ParamBool, Description: "true: the response has the header; false: it does not."},
		},
		OneOf: [][]string{ops},
		Check: func(p engine.Params) []engine.Problem {
			if m, ok := p["matches"].(string); ok {
				if _, err := regexp.Compile(m); err != nil {
					return []engine.Problem{{Param: "matches", Message: "is not a valid regular expression: " + err.Error()}}
				}
			}
			return nil
		},
		Eval: func(obs *engine.Observation, p engine.Params) engine.Verdict {
			if obs == nil || obs.HTTP == nil {
				return engine.Verdict{Err: fmt.Errorf("http.header reads the result of http.request")}
			}
			name, err := p.String("name", "")
			if err != nil {
				return engine.Verdict{Err: err}
			}
			if probs := exactlyOne(p, ops...); probs != nil {
				return engine.Verdict{Err: fmt.Errorf("http.header: %s", probs[0].Message)}
			}
			key, value, found := "", "", false
			for k, v := range obs.HTTP.JudgedHeaders() {
				if strings.EqualFold(k, name) {
					key, value, found = k, v, true
					break
				}
			}
			// What the verdict shows of a header that holds credentials is
			// masked, as in the record; the comparison uses the real value
			shown := fmt.Sprintf("%s: %q", key, engine.MaskHeader(key, value))
			if !found {
				shown = "no " + name + " header"
			}
			v := engine.Verdict{Actual: shown}
			switch {
			case p.Has("exists"):
				want, err := p.Bool("exists", true)
				if err != nil {
					return engine.Verdict{Err: err}
				}
				v.Passed = found == want
				v.Expected = "a " + name + " header"
				if !want {
					v.Expected = "no " + name + " header"
				}
				if found {
					v.Actual = "a " + key + " header"
				}
			case p.Has("equals"):
				want, err := p.String("equals", "")
				if err != nil {
					return engine.Verdict{Err: err}
				}
				v.Expected = fmt.Sprintf("%s equal to %q", name, engine.MaskHeader(name, want))
				v.Passed = found && value == want
			case p.Has("contains"):
				want, err := p.String("contains", "")
				if err != nil {
					return engine.Verdict{Err: err}
				}
				v.Expected = fmt.Sprintf("%s containing %q", name, want)
				v.Passed = found && strings.Contains(value, want)
			default:
				pattern, err := p.String("matches", "")
				if err != nil {
					return engine.Verdict{Err: err}
				}
				re, err := regexp.Compile(pattern)
				if err != nil {
					return engine.Verdict{Err: fmt.Errorf("matches: %w", err)}
				}
				v.Expected = fmt.Sprintf("%s matching %s", name, pattern)
				v.Passed = found && re.MatchString(value)
			}
			return v
		},
	}
}

// httpDuration is http.duration: the request took no longer than max,
// from sending it to reading the whole response.
func httpDuration() engine.Assertion {
	return engine.Assertion{
		Name:        "http.duration",
		Description: "The request, from sending it to reading the whole response, took at most max.",
		Requires:    "http",
		Params:      []engine.Param{{Name: "max", Type: engine.ParamDuration, Required: true, Description: "The longest it may take, such as 500ms."}},
		Eval: func(obs *engine.Observation, p engine.Params) engine.Verdict {
			if obs == nil || obs.HTTP == nil {
				return engine.Verdict{Err: fmt.Errorf("http.duration reads the result of http.request")}
			}
			limit, err := p.Duration("max", 0)
			if err != nil {
				return engine.Verdict{Err: err}
			}
			took := time.Duration(obs.HTTP.DurationMS) * time.Millisecond
			return engine.Verdict{Passed: took <= limit, Expected: "at most " + limit.String(), Actual: took.String()}
		},
	}
}

// jsonEquals is json.equals: what path matches is deeply equal to value.
// A singular path compares the one value it matches; any other path
// compares the list of everything it matches, in document order.
func jsonEquals() engine.Assertion {
	return engine.Assertion{
		Name:        "json.equals",
		Description: "What path matches is deeply equal to value: the one value of a singular path, such as $.a[0], or the list of every match of any other path, such as $.items[*].id.",
		Params:      []engine.Param{pathParam, {Name: "value", Type: engine.ParamAny, Required: true, Description: "The value; types must agree, except that numbers compare by value."}, fromParam},
		Check:       checkFrom,
		Eval: func(obs *engine.Observation, p engine.Params) engine.Verdict {
			query, matches, v, ok := selectFrom("json.equals", obs, p)
			if !ok {
				return v
			}
			want := p["value"]
			v.Expected = fmt.Sprintf("%s equal to %s", query, show(want))
			if query.Singular() {
				if len(matches) == 0 {
					v.Actual = "no match"
					return v
				}
				v.Actual = show(matches[0])
				v.Passed = DeepEqual(matches[0], want)
				return v
			}
			v.Actual = show(matches)
			v.Passed = DeepEqual(matches, want)
			return v
		},
	}
}

// countBoundsGiven checks that json.count has equals, or min and max,
// not both.
func countBoundsGiven(p engine.Params) []engine.Problem {
	if p.Has("equals") && (p.Has("min") || p.Has("max")) {
		return []engine.Problem{{Param: "equals", Message: "give equals, or min and max, not both"}}
	}
	return nil
}

// jsonCount is json.count: how many values path matches.
func jsonCount() engine.Assertion {
	return engine.Assertion{
		Name:        "json.count",
		Description: "Path matches equals values, or at least min and at most max.",
		Params: []engine.Param{pathParam,
			{Name: "equals", Type: engine.ParamInt, Description: "The exact number of matches."},
			{Name: "min", Type: engine.ParamInt, Description: "The fewest matches."},
			{Name: "max", Type: engine.ParamInt, Description: "The most matches."},
			fromParam},
		AnyOf: [][]string{{"equals", "min", "max"}},
		// A bound given as a reference counts: it is resolved when the
		// assertion is judged
		Given: countBoundsGiven,
		Check: func(p engine.Params) []engine.Problem {
			if probs := checkFrom(p); probs != nil {
				return probs
			}
			min, minErr := p.Int("min", 0)
			max, maxErr := p.Int("max", math.MaxInt)
			if minErr == nil && maxErr == nil && p.Has("min") && p.Has("max") && min > max {
				return []engine.Problem{{Param: "min", Message: fmt.Sprintf("min %d is more than max %d", min, max)}}
			}
			return nil
		},
		Eval: func(obs *engine.Observation, p engine.Params) engine.Verdict {
			if !p.Has("equals") && !p.Has("min") && !p.Has("max") {
				return engine.Verdict{Err: fmt.Errorf("json.count needs equals, min or max")}
			}
			if probs := countBoundsGiven(p); probs != nil {
				return engine.Verdict{Err: fmt.Errorf("json.count: %s", probs[0].Message)}
			}
			query, matches, v, ok := selectFrom("json.count", obs, p)
			if !ok {
				return v
			}
			n := len(matches)
			v.Actual = fmt.Sprintf("%d matches", n)
			if p.Has("equals") {
				want, err := p.Int("equals", 0)
				if err != nil {
					return engine.Verdict{Err: err}
				}
				v.Expected = fmt.Sprintf("%d matches of %s", want, query)
				v.Passed = n == want
				return v
			}
			min, err := p.Int("min", 0)
			if err != nil {
				return engine.Verdict{Err: err}
			}
			max, err := p.Int("max", math.MaxInt)
			if err != nil {
				return engine.Verdict{Err: err}
			}
			switch {
			case p.Has("min") && p.Has("max"):
				v.Expected = fmt.Sprintf("%d to %d matches of %s", min, max, query)
			case p.Has("min"):
				v.Expected = fmt.Sprintf("at least %d matches of %s", min, query)
			default:
				v.Expected = fmt.Sprintf("at most %d matches of %s", max, query)
			}
			v.Passed = n >= min && n <= max
			return v
		},
	}
}

// jsonMatches is json.matches: path matches at least one value, and every
// value it matches is a string the pattern matches.
func jsonMatches() engine.Assertion {
	return engine.Assertion{
		Name:        "json.matches",
		Description: "Path matches at least one value, and every match is a string that pattern, an RE2 regular expression, matches.",
		Params:      []engine.Param{pathParam, {Name: "pattern", Type: engine.ParamString, Required: true, Description: "An RE2 regular expression; it matches anywhere in the string unless anchored with ^ and $."}, fromParam},
		Check: func(p engine.Params) []engine.Problem {
			if probs := checkFrom(p); probs != nil {
				return probs
			}
			if s, ok := p["pattern"].(string); ok {
				if _, err := regexp.Compile(s); err != nil {
					return []engine.Problem{{Param: "pattern", Message: "is not a valid regular expression: " + err.Error()}}
				}
			}
			return nil
		},
		Eval: func(obs *engine.Observation, p engine.Params) engine.Verdict {
			query, matches, v, ok := selectFrom("json.matches", obs, p)
			if !ok {
				return v
			}
			pattern, err := p.String("pattern", "")
			if err != nil {
				return engine.Verdict{Err: err}
			}
			re, err := regexp.Compile(pattern)
			if err != nil {
				return engine.Verdict{Err: fmt.Errorf("pattern: %w", err)}
			}
			v.Expected = fmt.Sprintf("every match of %s matching %s", query, pattern)
			v.Actual = describeMatches(matches)
			if len(matches) == 0 {
				return v
			}
			for _, m := range matches {
				s, isString := m.(string)
				if !isString {
					v.Message = fmt.Sprintf("%s is a %s, not a string", show(m), typeOf(m))
					return v
				}
				if !re.MatchString(s) {
					v.Message = fmt.Sprintf("%s does not match", show(s))
					return v
				}
			}
			v.Passed = true
			return v
		},
	}
}

// jsonExists is json.exists: path matches something, or, with value:
// false, nothing.
func jsonExists() engine.Assertion {
	return engine.Assertion{
		Name:        "json.exists",
		Description: "Path matches at least one value; with value: false, it matches none.",
		Params:      []engine.Param{pathParam, {Name: "value", Type: engine.ParamBool, Description: "true (default): something matches; false: nothing does."}, fromParam},
		Check:       checkFrom,
		Eval: func(obs *engine.Observation, p engine.Params) engine.Verdict {
			query, matches, v, ok := selectFrom("json.exists", obs, p)
			if !ok {
				return v
			}
			want, err := p.Bool("value", true)
			if err != nil {
				return engine.Verdict{Err: err}
			}
			v.Expected = fmt.Sprintf("a match of %s", query)
			if !want {
				v.Expected = fmt.Sprintf("no match of %s", query)
			}
			v.Actual = describeMatches(matches)
			v.Passed = (len(matches) > 0) == want
			return v
		},
	}
}

// jsonTypes are the types json.type knows, as JSON names them.
var jsonTypes = []string{"string", "number", "boolean", "object", "array", "null"}

// jsonType is json.type: path matches at least one value, and every
// value it matches is of the JSON type its parameter is names. The
// parameter cannot be called type, the key that names the assertion.
func jsonType() engine.Assertion {
	return engine.Assertion{
		Name:        "json.type",
		Description: "Path matches at least one value, and every match is of the JSON type is names: string, number, boolean, object, array or null.",
		// is: null, unquoted, is YAML's null: the type null
		Params: []engine.Param{pathParam, {Name: "is", Type: engine.ParamAny, Required: true, Description: "The JSON type: string, number, boolean, object, array or null. (It is not called type, which names the assertion.)"}, fromParam},
		Check: func(p engine.Params) []engine.Problem {
			if probs := checkFrom(p); probs != nil {
				return probs
			}
			if v, ok := p["is"]; ok {
				if _, err := jsonTypeParam(engine.Params{"is": v}); err != nil {
					return []engine.Problem{{Param: "is", Message: err.Error()}}
				}
			}
			return nil
		},
		Eval: func(obs *engine.Observation, p engine.Params) engine.Verdict {
			query, matches, v, ok := selectFrom("json.type", obs, p)
			if !ok {
				return v
			}
			want, err := jsonTypeParam(p)
			if err != nil {
				return engine.Verdict{Err: err}
			}
			v.Expected = fmt.Sprintf("every match of %s %s", query, withArticle(want))
			types := make([]string, 0, len(matches))
			v.Passed = len(matches) > 0
			for _, m := range matches {
				t := typeOf(m)
				types = append(types, t)
				if t != want {
					v.Passed = false
				}
			}
			switch len(types) {
			case 0:
				v.Actual = "no matches"
			case 1:
				v.Actual = withArticle(types[0])
			default:
				v.Actual = fmt.Sprintf("%d matches: %s", len(types), strings.Join(uniq(types), ", "))
			}
			return v
		},
	}
}

// withArticle puts a or an before a type's name: an array, a string.
func withArticle(t string) string {
	if t != "" && strings.ContainsRune("aeiou", rune(t[0])) {
		return "an " + t
	}
	return "a " + t
}

// typeOf names the JSON type of a decoded value.
func typeOf(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	case float64, float32, int, int64, int32, uint, uint64:
		return "number"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	}
	return fmt.Sprintf("%T", v)
}

// DeepEqual reports whether two decoded JSON values are equal: numbers
// by value, so 2 equals 2.0, and everything else by type and content,
// so "2" does not equal 2, objects compare key by key and arrays in
// order.
func DeepEqual(a, b any) bool {
	if x, ok := number(a); ok {
		y, ok := number(b)
		return ok && x == y
	}
	switch x := a.(type) {
	case nil:
		return b == nil
	case string:
		y, ok := b.(string)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, xv := range x {
			yv, ok := y[k]
			if !ok || !DeepEqual(xv, yv) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !DeepEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	}
	return false
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case uint:
		return float64(n), true
	}
	return 0, false
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func uniq(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range list {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
