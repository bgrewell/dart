package engine

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/bgrewell/dart/internal/jsonpath"
	"github.com/bgrewell/dart/internal/procedure"
)

// ParamType is the type a parameter of an action or assertion takes.
type ParamType string

// The parameter types.
const (
	ParamString   ParamType = "string"
	ParamInt      ParamType = "integer"
	ParamBool     ParamType = "boolean"
	ParamDuration ParamType = "duration"
	// ParamStringMap is a mapping of names to scalar values.
	ParamStringMap ParamType = "map"
	// ParamIntList is an integer or a list of integers.
	ParamIntList ParamType = "integer or list of integers"
	// ParamBody is a string, or a mapping or list sent as JSON.
	ParamBody ParamType = "string, mapping or list"
	// ParamPath is a JSONPath query.
	ParamPath ParamType = "JSONPath"
	// ParamAny is any value.
	ParamAny ParamType = "any"
)

// Param describes one parameter of an action or assertion.
type Param struct {
	Name        string
	Type        ParamType
	Required    bool
	Description string
}

// Problem is something wrong with a definition's parameters; it is
// procedure.ParamProblem, so the registry can serve as dart validate's
// catalog.
type Problem = procedure.ParamProblem

// ActionFunc performs an action with its resolved parameters.
type ActionFunc func(ctx context.Context, step StepContext, params Params) (*Observation, error)

// FileSink stores the files a step produces in the run record. Its
// method set is artifacts.Collector's, so capture can collect into it.
type FileSink interface {
	// AddFile stores the contents of r as rel, a '/'-separated path
	// relative to the step's directory, and returns the path written.
	AddFile(rel string, r io.Reader) (string, error)
}

// StepContext is what an action knows about the step it runs for.
type StepContext struct {
	// RunID is the run's id, and StepID the step's.
	RunID  string
	StepID string
	// Files stores files the step produces: what its command leaves in
	// DART_ARTIFACTS_DIR and what Capture matches. It is nil when the run
	// keeps no record.
	Files FileSink
	// Capture holds the step's capture.files patterns.
	Capture []string
	// Logs stores the step's logs, such as a script's stderr. It is nil
	// when the run keeps no record.
	Logs LogSink
	// API stores the HTTP exchanges the step makes. It is nil when the
	// run keeps no record.
	API APISink
	// Session returns the run's session called name, opening it on
	// first use. It is nil when the run has no sessions.
	Session func(ctx context.Context, name string) (Session, error)
	// Sensitive reports whether s holds a secret's value, so an action
	// can take care with it, as browser.fill does; nil means none does.
	Sensitive func(s string) bool
	// Attempt, when set, is told of each try of a script as soon as it
	// ends, and whether it will be tried again, so its event is written
	// as the run goes.
	Attempt func(a Attempt, retry bool)
}

// LogSink stores a step's logs in the run record.
type LogSink interface {
	// AddLog stores r as the log called name, redacted, and returns its
	// path in the record.
	AddLog(name string, r io.Reader) (string, error)
}

// Action is a registered action type.
type Action struct {
	// Internal is set on an action no definition names in an action:
	// block, such as script.run, which runs script steps.
	Internal    bool
	Name        string
	Description string
	Params      []Param
	// Observes is the observation kind the action returns, such as "cli",
	// which assertions can require.
	Observes string
	// Session is the session type the action's session parameter names,
	// such as http; empty when the action runs in no session.
	Session string
	Run     ActionFunc
	// Check adds static checks of literal parameter values; optional.
	Check func(Params) []Problem
	// Exclusive lists groups of parameters of which at most one may be
	// given, whether as a literal or a reference; optional.
	Exclusive [][]string
	// Given checks which parameters are given, whether as literals or
	// references, where Check sees literals only: its Params holds every
	// parameter, a reference unresolved, so it may test presence only;
	// optional.
	Given func(Params) []Problem
	// Preflight checks parameters, as resolved before the run, against
	// the run's setting, such as the nodes it has; optional. A parameter
	// that cannot be resolved yet, as it waits for a step's outputs, is
	// in pending rather than in p.
	Preflight func(p Params, pending map[string]bool) []error
	// Implicit, when set, is an assertion every step of this action makes
	// unless it has an assertion of a type in ImplicitUnless, such as
	// cli.exec's check that the command exited 0. It is reported as an
	// assertion of type ImplicitType.
	Implicit       func(*Observation) Verdict
	ImplicitType   string
	ImplicitUnless []string
}

// AssertionFunc judges an observation with resolved parameters.
type AssertionFunc func(obs *Observation, params Params) Verdict

// LiveAssertionFunc judges the system as it is now, such as a browser
// page, rather than the step's observation alone.
type LiveAssertionFunc func(ctx context.Context, live LiveContext, params Params) Verdict

// LiveContext is what a live assertion can look at.
type LiveContext struct {
	// Step is the step whose assertions are evaluated; "" for the default
	// outcome's final check.
	Step string
	// Observation is the step's, or for the final check the last step's;
	// it can be nil.
	Observation *Observation
	// Wait says the assertion may poll until its own timeout: in a step's
	// assert:, a then: step and the final check. At a decision point it
	// is false: the assertion looks once, and the decision polls.
	Wait bool
	// Session returns the run's session called name if it is open,
	// without opening it.
	Session func(name string) (Session, bool)
	// Open returns the run's session called name, opening it on first
	// use, for an assertion whose session opening changes nothing it
	// looks at, as a console's does.
	Open func(ctx context.Context, name string) (Session, error)
}

// Assertion is a registered assertion type.
type Assertion struct {
	Name        string
	Description string
	Params      []Param
	// Requires is the observation kind the assertion reads, or "" for any
	// action that returns a JSON document.
	Requires string
	Eval     AssertionFunc
	// Check adds static checks of literal parameter values; optional.
	Check func(Params) []Problem
	// OneOf lists groups of parameters of which exactly one must be
	// given, whether as a literal or a reference; optional.
	OneOf [][]string
	// AnyOf lists groups of parameters of which at least one must be
	// given, whether as a literal or a reference; optional.
	AnyOf [][]string
	// Given checks which parameters are given, as Action's does; optional.
	Given func(Params) []Problem
	// Live is set on an assertion that reads the system rather than the
	// step's observation, such as one that looks at a browser page, so
	// evaluating it again can give another answer. A decision point with a
	// live assertion polls until one set passes or it times out; one
	// without decides in a single round. No Phase 1 assertion is live, so
	// Phase 1 decision points are single-shot. An assertion with LiveEval
	// is live.
	Live bool
	// LiveEval, when set, judges in place of Eval, with a context and
	// access to the run's open sessions.
	LiveEval LiveAssertionFunc
	// Session is the session type the assertion's session parameter
	// names, such as browser; empty when it reads no session.
	Session string
}

// Verdict is the result of judging an observation.
type Verdict struct {
	Passed bool
	// Expected and Actual describe the check and what was found; Message
	// explains a failure or error further.
	Expected string
	Actual   string
	Message  string
	// Err is set when the assertion could not be evaluated at all, such as
	// for a parameter of the wrong type.
	Err error
}

// Registry holds the action and assertion types a run can use. It
// implements procedure.TypeCatalog, so dart validate checks parameters
// against it.
type Registry struct {
	actions    map[string]*Action
	assertions map[string]*Assertion
	sessions   map[string]*SessionKind
	captures   map[string]*Capture
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{actions: map[string]*Action{}, assertions: map[string]*Assertion{}, sessions: map[string]*SessionKind{}}
}

// AddAction registers an action type.
func (r *Registry) AddAction(a Action) error {
	if a.Name == "" || a.Run == nil {
		return fmt.Errorf("action %q needs a name and a Run function", a.Name)
	}
	if _, dup := r.actions[a.Name]; dup {
		return fmt.Errorf("action %q is already registered", a.Name)
	}
	r.actions[a.Name] = &a
	return nil
}

// AddAssertion registers an assertion type.
func (r *Registry) AddAssertion(a Assertion) error {
	if a.Name == "" || (a.Eval == nil && a.LiveEval == nil) {
		return fmt.Errorf("assertion %q needs a name and an Eval or LiveEval function", a.Name)
	}
	if a.LiveEval != nil {
		a.Live = true
	}
	if _, dup := r.assertions[a.Name]; dup {
		return fmt.Errorf("assertion %q is already registered", a.Name)
	}
	r.assertions[a.Name] = &a
	return nil
}

// LookupAction returns the action type called name.
func (r *Registry) LookupAction(name string) (*Action, bool) {
	a, ok := r.actions[name]
	return a, ok
}

// LookupAssertion returns the assertion type called name.
func (r *Registry) LookupAssertion(name string) (*Assertion, bool) {
	a, ok := r.assertions[name]
	return a, ok
}

// Actions returns the registered action types, sorted by name.
func (r *Registry) Actions() []*Action {
	out := make([]*Action, 0, len(r.actions))
	for _, a := range r.actions {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Assertions returns the registered assertion types, sorted by name.
func (r *Registry) Assertions() []*Assertion {
	out := make([]*Assertion, 0, len(r.assertions))
	for _, a := range r.assertions {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Action implements procedure.TypeCatalog.
func (r *Registry) Action(name string) (procedure.ParamCheck, bool) {
	a, ok := r.actions[name]
	if !ok || a.Internal {
		return nil, false
	}
	return func(p map[string]any) []Problem {
		return append(append(checkExclusive(a.Exclusive, p), checkGiven(a.Given, p)...), checkParams(a.Params, a.Check, p)...)
	}, true
}

// AssertionSession implements procedure.AssertionSessionCatalog.
func (r *Registry) AssertionSession(assertion string) string {
	if a, ok := r.assertions[assertion]; ok {
		return a.Session
	}
	return ""
}

// LiveAssertion implements procedure.LiveCatalog.
func (r *Registry) LiveAssertion(assertion string) bool {
	a, ok := r.assertions[assertion]
	return ok && a.Live
}

// Requires implements procedure.ReadCatalog: the kind of result an
// assertion type reads.
func (r *Registry) Requires(assertion string) string {
	if a, ok := r.assertions[assertion]; ok {
		return a.Requires
	}
	return ""
}

// Observes implements procedure.ReadCatalog: the kind of result a step's
// action produces, and what it runs, for messages.
func (r *Registry) Observes(s *procedure.Step) (kind, runs string) {
	name := ""
	switch {
	case s.Action != nil:
		name, runs = s.Action.Type, s.Action.Type
	case s.Script != nil && s.Script.Run != "":
		name, runs = ScriptAction, "a script"
	case s.Script != nil && s.Script.Playwright != "":
		name, runs = PlaywrightAction, "a playwright script"
	case s.Manual != nil:
		name, runs = ManualAction, "a manual step"
	case s.Checkpoint != nil:
		name, runs = CheckpointAction, "a checkpoint"
	}
	a, ok := r.actions[name]
	if !ok || (s.Action != nil && a.Internal) {
		return "", ""
	}
	return a.Observes, runs
}

// Assertion implements procedure.TypeCatalog.
func (r *Registry) Assertion(name string) (procedure.ParamCheck, bool) {
	a, ok := r.assertions[name]
	if !ok {
		return nil, false
	}
	return func(p map[string]any) []Problem {
		problems := append(checkOneOf(a.OneOf, p), checkAnyOf(a.AnyOf, p)...)
		return append(append(problems, checkGiven(a.Given, p)...), checkParams(a.Params, a.Check, p)...)
	}, true
}

// checkGiven runs a Given check on every parameter, references
// included.
func checkGiven(given func(Params) []Problem, params map[string]any) []Problem {
	if given == nil {
		return nil
	}
	return given(Params(params))
}

// checkExclusive checks that at most one parameter of each group is
// given.
func checkExclusive(groups [][]string, params map[string]any) []Problem {
	var problems []Problem
	for _, g := range groups {
		var given []string
		for _, name := range g {
			if _, ok := params[name]; ok {
				given = append(given, name)
			}
		}
		if len(given) > 1 {
			problems = append(problems, Problem{Param: given[1], Message: "give " + strings.Join(g, " or ") + ", not more than one"})
		}
	}
	return problems
}

// checkOneOf checks that exactly one parameter of each group is given.
func checkOneOf(groups [][]string, params map[string]any) []Problem {
	var problems []Problem
	for _, g := range groups {
		n := 0
		for _, name := range g {
			if _, ok := params[name]; ok {
				n++
			}
		}
		if n != 1 {
			problems = append(problems, Problem{Message: "give exactly one of " + strings.Join(g, ", ")})
		}
	}
	return problems
}

// checkAnyOf checks that at least one parameter of each group is given.
func checkAnyOf(groups [][]string, params map[string]any) []Problem {
	var problems []Problem
	for _, g := range groups {
		given := false
		for _, name := range g {
			if _, ok := params[name]; ok {
				given = true
			}
		}
		if !given {
			problems = append(problems, Problem{Message: "give at least one of " + strings.Join(g, ", ")})
		}
	}
	return problems
}

// checkParams checks parameters against their specs: unknown and missing
// parameters, and the type of every literal value. A string holding a
// {{...}} reference is resolved at run time and not checked here.
func checkParams(specs []Param, extra func(Params) []Problem, params map[string]any) []Problem {
	var problems []Problem
	known := map[string]Param{}
	var names []string
	for _, s := range specs {
		known[s.Name] = s
		names = append(names, s.Name)
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		spec, ok := known[k]
		if !ok {
			allowed := "none"
			if len(names) > 0 {
				allowed = strings.Join(names, ", ")
			}
			problems = append(problems, Problem{Param: k, Message: fmt.Sprintf("unknown parameter %q (allowed: %s)", k, allowed)})
			continue
		}
		if isTemplate(params[k]) {
			continue
		}
		if msg := checkType(spec.Type, params[k]); msg != "" {
			problems = append(problems, Problem{Param: k, Message: fmt.Sprintf("parameter %s %s", k, msg)})
		}
	}
	for _, s := range specs {
		if _, ok := params[s.Name]; s.Required && !ok {
			problems = append(problems, Problem{Message: fmt.Sprintf("missing parameter %s (%s)", s.Name, s.Type)})
		}
	}
	if extra != nil && len(problems) == 0 {
		// Extra checks see literal values only
		literal := Params{}
		for k, v := range params {
			if !isTemplate(v) {
				literal[k] = v
			}
		}
		problems = append(problems, extra(literal)...)
	}
	return problems
}

// isTemplate reports whether v is a string with a {{...}} reference,
// whose value is only known at run time.
func isTemplate(v any) bool {
	s, ok := v.(string)
	return ok && procedure.HasReferences(s)
}

// checkType returns what is wrong with a literal value of type t, or "".
func checkType(t ParamType, v any) string {
	switch t {
	case ParamString:
		if _, ok := v.(string); !ok {
			return "must be a string"
		}
	case ParamInt:
		if _, ok := asInt(v); !ok {
			return "must be an integer"
		}
	case ParamBool:
		if _, ok := v.(bool); !ok {
			return "must be true or false"
		}
	case ParamDuration:
		if _, err := asDuration(v); err != nil {
			return err.Error()
		}
	case ParamStringMap:
		m, ok := v.(map[string]any)
		if !ok {
			return "must be a mapping"
		}
		for k, val := range m {
			switch val.(type) {
			case string, int, int64, float64, bool:
			default:
				return fmt.Sprintf("must map names to single values; %s is not one", k)
			}
		}
	case ParamIntList:
		if _, err := asIntList(v); err != nil {
			return err.Error()
		}
	case ParamBody:
		switch v.(type) {
		case string, map[string]any, []any:
		default:
			return "must be a string, a mapping or a list"
		}
	case ParamPath:
		s, ok := v.(string)
		if !ok {
			return "must be a JSONPath string such as $.name"
		}
		if _, err := jsonpath.Parse(s); err != nil {
			return "is not valid: " + err.Error()
		}
	}
	return ""
}
