// Package assertions provides the engine's built-in assertion types:
// cli.* for every legacy evaluate check; http.status, http.header and
// http.duration; and json.contains, json.not_contains, output.equals,
// json.equals, json.count, json.matches, json.exists and json.type,
// which read an action's JSON document or, given from: response, an
// http.request's whole response.
package assertions

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/eval"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/internal/jsonpath"
	"github.com/bgrewell/dart/internal/results"
)

// Register adds the built-in assertions to reg.
func Register(reg *engine.Registry) error {
	all := append([]engine.Assertion{httpStatus(), jsonContains(false), jsonContains(true), outputEquals()}, structuredAssertions()...)
	for _, name := range eval.Names() {
		all = append(all, cliCheck(name))
	}
	for _, a := range all {
		if err := reg.AddAssertion(a); err != nil {
			return err
		}
	}
	return nil
}

// cliCheck wraps the legacy evaluate check called name as cli.<name>.
func cliCheck(name string) engine.Assertion {
	return engine.Assertion{
		Name:        "cli." + name,
		Description: fmt.Sprintf("The %s check of a cli.exec result, as in a legacy evaluate block.", name),
		Requires:    "cli",
		Params:      []engine.Param{{Name: "value", Type: engine.ParamAny, Required: true, Description: "The check's value, as in a legacy evaluate block."}},
		Check: func(p engine.Params) []engine.Problem {
			if !p.Has("value") {
				return nil
			}
			if _, err := eval.New(name, p["value"]); err != nil {
				return []engine.Problem{{Param: "value", Message: err.Error()}}
			}
			return nil
		},
		Eval: func(obs *engine.Observation, p engine.Params) engine.Verdict {
			if obs == nil || obs.CLI == nil {
				return engine.Verdict{Err: fmt.Errorf("cli.%s reads the result of cli.exec", name)}
			}
			evaluator, err := eval.New(name, p["value"])
			if err != nil {
				return engine.Verdict{Err: err}
			}
			res := evaluator.Verify(&execution.ExecutionResult{
				ExitCode: obs.CLI.ExitCode,
				Stdout:   strings.NewReader(obs.CLI.Stdout),
				Stderr:   strings.NewReader(obs.CLI.Stderr),
				Duration: time.Duration(obs.CLI.DurationMS) * time.Millisecond,
			})
			v := engine.Verdict{Passed: res.Passed, Err: res.Err, Expected: show(p["value"])}
			if !res.Passed {
				v.Expected, v.Actual, v.Message = describe(res.Details)
			}
			return v
		},
	}
}

// describe turns a legacy failure detail into expected and actual text.
func describe(details any) (expected, actual, message string) {
	switch d := details.(type) {
	case *results.ResultExitCodeFail:
		expected, actual = "exit code "+d.Expected, fmt.Sprintf("exit code %d", d.Actual)
		if d.Output != "" {
			message = "output: " + d.Output
		}
		return expected, actual, message
	case *results.ResultStringMatchFail:
		return d.Expected, d.Actual, ""
	case *results.ResultIntMatchFail:
		return fmt.Sprint(d.Expected), fmt.Sprint(d.Actual), ""
	case nil:
		return "", "", ""
	}
	return "", "", fmt.Sprint(details)
}

func httpStatus() engine.Assertion {
	return engine.Assertion{
		Name:        "http.status",
		Description: "The response status is the value, or one of a list of values.",
		Requires:    "http",
		Params:      []engine.Param{{Name: "value", Type: engine.ParamIntList, Required: true, Description: "A status, or a list of them."}},
		Eval: func(obs *engine.Observation, p engine.Params) engine.Verdict {
			if obs == nil || obs.HTTP == nil {
				return engine.Verdict{Err: fmt.Errorf("http.status reads the result of http.request")}
			}
			want, err := p.IntList("value")
			if err != nil {
				return engine.Verdict{Err: err}
			}
			v := engine.Verdict{Expected: describeInts(want), Actual: fmt.Sprintf("status %d", obs.HTTP.Status)}
			for _, w := range want {
				if obs.HTTP.Status == w {
					v.Passed = true
				}
			}
			return v
		},
	}
}

func describeInts(l []int) string {
	if len(l) == 1 {
		return fmt.Sprintf("status %d", l[0])
	}
	return fmt.Sprintf("status one of %v", l)
}

var documentParams = []engine.Param{
	{Name: "path", Type: engine.ParamPath, Required: true, Description: "A JSONPath query into the action's JSON document."},
	{Name: "value", Type: engine.ParamAny, Required: true, Description: "The value to compare with; numbers compare by value, so 0 equals 0.0."},
}

// jsonContains is json.contains, or json.not_contains when negate is set.
func jsonContains(negate bool) engine.Assertion {
	name, desc := "json.contains", "Some match of path equals value."
	if negate {
		name, desc = "json.not_contains", "No match of path equals value."
	}
	return engine.Assertion{
		Name:        name,
		Description: desc,
		Params:      documentParams,
		Eval: func(obs *engine.Observation, p engine.Params) engine.Verdict {
			path, want, matches, v, ok := selectMatches(name, obs, p)
			if !ok {
				return v
			}
			found := false
			for _, m := range matches {
				if engine.LooselyEqual(m, want) {
					found = true
				}
			}
			v.Passed = found != negate
			if negate {
				v.Expected = fmt.Sprintf("no match of %s equal to %s", path, show(want))
			} else {
				v.Expected = fmt.Sprintf("a match of %s equal to %s", path, show(want))
			}
			v.Actual = describeMatches(matches)
			return v
		},
	}
}

func outputEquals() engine.Assertion {
	return engine.Assertion{
		Name:        "output.equals",
		Description: "Path matches exactly one value, and it equals value.",
		Params:      documentParams,
		Eval: func(obs *engine.Observation, p engine.Params) engine.Verdict {
			path, want, matches, v, ok := selectMatches("output.equals", obs, p)
			if !ok {
				return v
			}
			v.Expected = fmt.Sprintf("%s equal to %s", path, show(want))
			v.Actual = describeMatches(matches)
			v.Passed = len(matches) == 1 && engine.LooselyEqual(matches[0], want)
			if len(matches) > 1 {
				v.Message = fmt.Sprintf("%s matched %d values; output.equals needs exactly one", path, len(matches))
			}
			return v
		},
	}
}

// selectMatches evaluates path against the observation's document. ok is
// false, with the verdict to return, when there is nothing to evaluate.
func selectMatches(name string, obs *engine.Observation, p engine.Params) (string, any, []any, engine.Verdict, bool) {
	path, err := p.String("path", "")
	if err != nil {
		return "", nil, nil, engine.Verdict{Err: err}, false
	}
	query, err := jsonpath.Parse(path)
	if err != nil {
		return "", nil, nil, engine.Verdict{Err: err}, false
	}
	want := p["value"]
	if obs == nil || !obs.HasDocument {
		what := "response"
		if obs != nil && obs.CLI != nil {
			what = "stdout"
		}
		return path, want, nil, engine.Verdict{
			Expected: fmt.Sprintf("a JSON document with %s", path),
			Actual:   what + " is not JSON",
			Message:  fmt.Sprintf("%s reads the action's JSON document: a cli.exec stdout or http.request body that is JSON", name),
		}, false
	}
	return path, want, query.Select(obs.Document), engine.Verdict{}, true
}

// maxShown is how much of a value or match list a message shows.
const maxShown = 300

func show(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	s := string(data)
	if len(s) > maxShown {
		s = s[:maxShown] + "…"
	}
	return s
}

func describeMatches(m []any) string {
	switch len(m) {
	case 0:
		return "no matches"
	case 1:
		return "1 match: " + show(m[0])
	}
	return fmt.Sprintf("%d matches: %s", len(m), show(m))
}
