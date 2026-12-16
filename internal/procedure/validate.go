package procedure

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// TypeCatalog knows the action and assertion types a build of DART
// provides. Validate uses it, when given one, to warn about unknown types
// and to check the parameters of known ones.
type TypeCatalog interface {
	// Action returns the parameter check for an action type, and whether
	// the type is known.
	Action(name string) (ParamCheck, bool)
	// Assertion returns the parameter check for an assertion type, and
	// whether the type is known.
	Assertion(name string) (ParamCheck, bool)
}

// ParamCheck checks the parameters of an action or assertion. A nil
// ParamCheck accepts anything.
type ParamCheck func(params map[string]any) []ParamProblem

// ParamProblem is something wrong with a call's parameters. Param names
// the parameter at fault, or is empty when the problem is the call as a
// whole, such as a missing parameter.
type ParamProblem struct {
	Param   string
	Message string
}

// Option configures Validate and Check.
type Option func(*options)

type options struct {
	catalog TypeCatalog
	envs    EnvironmentChecker
}

// EnvironmentChecker checks the legacy blocks of an environment: its
// nodes, docker and lxd configuration.
type EnvironmentChecker interface {
	CheckEnvironment(path string, env *Environment) Issues
}

// WithEnvironmentChecker checks environments' nodes, docker and lxd
// blocks with c. Without one, only their shape is checked.
func WithEnvironmentChecker(c EnvironmentChecker) Option {
	return func(o *options) { o.envs = c }
}

// WithCatalog checks action and assertion types against c. Without a
// catalog, types are only checked for their shape.
func WithCatalog(c TypeCatalog) Option {
	return func(o *options) { o.catalog = c }
}

// Validate checks every document in set, and the references between them,
// returning the issues sorted by file and position.
func Validate(set *Set, opts ...Option) Issues {
	o := options{}
	for _, opt := range opts {
		opt(&o)
	}
	var issues Issues
	for _, d := range set.Documents {
		r := reporter{file: d.Path, issues: &issues}
		switch {
		case d.Procedure != nil:
			v := &procValidator{reporter: r, proc: d.Procedure, catalog: o.catalog}
			v.validate()
		case d.Suite != nil:
			validateSuite(r, d.Suite, set)
		case d.Environment != nil:
			validateEnvironment(r, d.Environment)
			if o.envs != nil {
				issues = append(issues, o.envs.CheckEnvironment(d.Path, d.Environment)...)
			}
		}
	}
	validateRequires(set, &issues)
	issues.Sort()
	return issues
}

// procValidator checks one procedure.
type procValidator struct {
	reporter
	proc    *Procedure
	catalog TypeCatalog
	// deciders lists, per outcome, the steps whose decide: names it.
	deciders map[string][]*Step
	// unnamed lists the session types a call needs but names no session
	// of: an error, which may be why a declared session looks unused.
	unnamed map[string]bool
}

func (v *procValidator) validate() {
	v.scripts()
	v.checkpoints()
	v.stepIDs()
	v.outcomes()
	v.decisions()
	v.outcomeAssertions()
	v.calls()
	v.sessions()
	v.liveTimeouts()
	v.outputViews()
	if rc, ok := v.catalog.(ReadCatalog); ok {
		*v.issues = append(*v.issues, ReadIssues(v.file, v.proc, rc)...)
	}
	v.references()
}

// allSteps returns the main steps and then every outcome's then: steps.
func (v *procValidator) allSteps() []*Step {
	return v.proc.AllSteps()
}

// AllSteps returns the main steps and then every outcome's then: steps.
func (p *Procedure) AllSteps() []*Step {
	steps := append([]*Step(nil), p.Steps...)
	for _, o := range p.Outcomes {
		steps = append(steps, o.Then...)
	}
	return steps
}

// stepIDs reports step IDs used twice anywhere in the procedure.
func (v *procValidator) stepIDs() {
	seen := map[string]Position{}
	for _, s := range v.allSteps() {
		if s.ID == "" {
			continue
		}
		if first, dup := seen[s.ID]; dup {
			v.errorf(s.IDPos, "step id %q is already used at line %d: step ids are unique across the procedure, then: steps included", s.ID, first.Line)
			continue
		}
		seen[s.ID] = s.IDPos
	}
}

// outcomes checks there is exactly one default outcome and that it has no
// then: steps.
func (v *procValidator) outcomes() {
	var defaults []*Outcome
	for _, o := range v.proc.Outcomes {
		if o.Default {
			defaults = append(defaults, o)
			if len(o.Then) > 0 {
				v.errorf(o.Pos, "outcome %q is the default and cannot have then: steps: it is reached by finishing the procedure, so there is nothing left behind to verify; use assert for a final check", o.Name)
			}
		}
	}
	switch {
	case len(v.proc.Outcomes) == 0:
	case len(defaults) == 0:
		v.errorf(v.proc.OutcomesPos, "no outcome is the default: mark exactly one outcome default: true, the one reached when the procedure runs to the end")
	case len(defaults) > 1:
		for _, o := range defaults[1:] {
			v.errorf(o.Pos, "outcome %q is a second default (%q is one already): exactly one outcome is the default", o.Name, defaults[0].Name)
		}
	}
}

// decisions checks every decide: entry and manual answer, and records
// which steps decide which outcomes.
func (v *procValidator) decisions() {
	v.deciders = map[string][]*Step{}
	for _, s := range v.proc.Steps {
		listed := map[string]bool{}
		if s.Decide != nil {
			for _, ref := range s.Decide.Outcomes {
				o := v.proc.Outcome(ref.Value)
				switch {
				case listed[ref.Value]:
					v.errorf(ref.Pos, "decide of step %q lists outcome %q twice", s.ID, ref.Value)
					continue
				case o == nil:
					v.errorf(ref.Pos, "decide of step %q names outcome %q, which is not defined (outcomes: %s)", s.ID, ref.Value, v.outcomeNames())
				case o.Default:
					v.errorf(ref.Pos, "decide of step %q names the default outcome %q, which is reached by finishing the procedure, not at a decision point", s.ID, ref.Value)
				default:
					v.deciders[ref.Value] = append(v.deciders[ref.Value], s)
				}
				listed[ref.Value] = true
			}
		}
		if s.Manual != nil {
			for _, a := range s.Manual.Answers {
				if !listed[a.Outcome.Value] {
					v.errorf(a.Outcome.Pos, "answer %q of step %q maps to outcome %q, which the step's decide does not list", a.Answer, s.ID, a.Outcome.Value)
				}
			}
		}
		v.ambiguity(s)
	}
}

// ambiguity reports, for a decision point, outcomes that would match at
// the same time because their assertions are identical, and an action step
// with no happy path to tell them from.
func (v *procValidator) ambiguity(s *Step) {
	if s.Decide == nil {
		return
	}
	if s.Action != nil && len(s.Assert) == 0 && len(s.Decide.Outcomes) > 0 {
		v.errorf(s.Decide.Pos, "step %q decides outcomes but has no assertions of its own: its assertions define the happy path, which DART tells apart from the outcomes it decides", s.ID)
	}
	type seen struct {
		name string
		key  string
	}
	var prior []seen
	if len(s.Assert) > 0 {
		prior = append(prior, seen{name: "", key: canonicalCalls(s.Assert)})
	}
	compared := map[string]bool{}
	for _, ref := range s.Decide.Outcomes {
		o := v.proc.Outcome(ref.Value)
		if o == nil || o.Default || len(o.Assert) == 0 || compared[ref.Value] {
			continue
		}
		compared[ref.Value] = true
		key := canonicalCalls(o.Assert)
		for _, p := range prior {
			if p.key != key {
				continue
			}
			if p.name == "" {
				v.errorf(ref.Pos, "outcome %q has the same assertions as step %q itself, so at this decision point both would match at once", ref.Value, s.ID)
			} else {
				v.errorf(ref.Pos, "outcomes %q and %q have the same assertions, so at the decision point of step %q both would match at once", p.name, ref.Value, s.ID)
			}
			break
		}
		prior = append(prior, seen{name: ref.Value, key: key})
	}
}

// outcomeAssertions checks that each non-default outcome can be
// recognized, and warns about outcomes no step can reach.
func (v *procValidator) outcomeAssertions() {
	for _, o := range v.proc.Outcomes {
		if o.Default {
			continue
		}
		steps := v.deciders[o.Name]
		if len(steps) == 0 {
			v.warnf(o.Pos, "outcome %q is never reached: no step's decide lists it", o.Name)
			continue
		}
		if len(o.Assert) > 0 {
			continue
		}
		for _, s := range steps {
			switch {
			case s.Script != nil:
			case s.Manual != nil && answersTo(s.Manual, o.Name):
			case s.Manual != nil:
				v.errorf(o.Pos, "outcome %q has no assertions, and manual step %q decides it without mapping an answer to it: map an answer to it, or give the outcome assertions", o.Name, s.ID)
			default:
				v.errorf(o.Pos, "outcome %q has no assertions, but action step %q decides it: give the outcome assertions that identify it", o.Name, s.ID)
			}
		}
	}
}

func answersTo(m *Manual, outcome string) bool {
	for _, a := range m.Answers {
		if a.Outcome.Value == outcome {
			return true
		}
	}
	return false
}

func (v *procValidator) outcomeNames() string {
	var names []string
	for _, o := range v.proc.Outcomes {
		if !o.Default {
			names = append(names, o.Name)
		}
	}
	if len(names) == 0 {
		return "none besides the default"
	}
	return strings.Join(names, ", ")
}

// calls checks action and assertion types against the catalog.
func (v *procValidator) calls() {
	if v.catalog == nil {
		return
	}
	check := func(c *Call, action bool) {
		if c == nil || c.Type == "" {
			return
		}
		noun, lookup := "assertion", v.catalog.Assertion
		if action {
			noun, lookup = "action", v.catalog.Action
		}
		paramCheck, known := lookup(c.Type)
		if !known {
			v.warnf(c.TypePos, "unknown %s type %q: this build of DART cannot run it", noun, c.Type)
			return
		}
		if paramCheck == nil {
			return
		}
		for _, p := range paramCheck(c.Params) {
			pos := c.Pos
			if p.Param != "" {
				pos = c.ParamPos(p.Param)
			}
			v.errorf(pos, "%s %s: %s", noun, c.Type, p.Message)
		}
	}
	for _, s := range v.allSteps() {
		check(s.Action, true)
		for _, a := range s.Assert {
			check(a, false)
		}
	}
	for _, o := range v.proc.Outcomes {
		for _, a := range o.Assert {
			check(a, false)
		}
	}
}

// canonicalCalls renders assertions so that semantically equal lists
// compare equal: mapping keys are sorted and scalars compared by their
// text, so key order and quoting do not matter.
func canonicalCalls(calls []*Call) string {
	var b strings.Builder
	for _, c := range calls {
		canonicalNode(&b, c.Node, 0)
		b.WriteByte(';')
	}
	return b.String()
}

func canonicalNode(b *strings.Builder, n *yaml.Node, depth int) {
	n = resolve(n)
	if n == nil || depth > 64 {
		return
	}
	switch n.Kind {
	case yaml.MappingNode:
		type pair struct {
			k string
			v *yaml.Node
		}
		var pairs []pair
		for i := 0; i+1 < len(n.Content); i += 2 {
			pairs = append(pairs, pair{n.Content[i].Value, n.Content[i+1]})
		}
		sort.Slice(pairs, func(i, j int) bool { return pairs[i].k < pairs[j].k })
		b.WriteByte('{')
		for _, p := range pairs {
			fmt.Fprintf(b, "%q:", p.k)
			canonicalNode(b, p.v, depth+1)
			b.WriteByte(',')
		}
		b.WriteByte('}')
	case yaml.SequenceNode:
		b.WriteByte('[')
		for _, c := range n.Content {
			canonicalNode(b, c, depth+1)
			b.WriteByte(',')
		}
		b.WriteByte(']')
	default:
		fmt.Fprintf(b, "%q", n.Value)
	}
}

// validateSuite checks a suite's cases against the procedures they run.
func validateSuite(r reporter, s *Suite, set *Set) {
	seen := map[string]Position{}
	for _, c := range s.Cases {
		if c.ID != "" {
			if first, dup := seen[c.ID]; dup {
				r.errorf(c.IDPos, "case id %q is already used at line %d", c.ID, first.Line)
			} else {
				seen[c.ID] = c.IDPos
			}
		}
		validateCase(r, c, set)
	}
	scanReferences(r, s.root, refScope{where: "a suite"})
}

func validateCase(r reporter, c *Case, set *Set) {
	if c.Procedure.Value == "" {
		return
	}
	what := fmt.Sprintf("case %q", c.ID)
	proc := set.Procedure(c.Procedure.Value)
	if proc == nil {
		if set.Suite(c.Procedure.Value) != nil {
			r.errorf(c.Procedure.Pos, "%s runs %q, which is a suite, not a procedure", what, c.Procedure.Value)
		} else {
			r.errorf(c.Procedure.Pos, "unknown procedure %q in %s: dart validate reads only the paths it is given, so pass the directory that contains it", c.Procedure.Value, what)
		}
		return
	}
	if c.Expect != nil {
		o := proc.Outcome(c.Expect.Outcome.Value)
		if o == nil {
			var names []string
			for _, o := range proc.Outcomes {
				names = append(names, o.Name)
			}
			r.errorf(c.Expect.Outcome.Pos, "%s expects outcome %q, which procedure %q does not define (outcomes: %s)", what, c.Expect.Outcome.Value, proc.ID, strings.Join(names, ", "))
		}
	}
	given := map[string]bool{}
	for _, in := range c.Inputs {
		given[in.Name] = true
		decl := proc.Input(in.Name)
		if decl == nil {
			r.errorf(in.Pos, "%s gives input %q, which procedure %q does not declare", what, in.Name, proc.ID)
			continue
		}
		if decl.Type == "" {
			continue
		}
		if in.node.Kind == yaml.ScalarNode && in.node.Tag == "!!str" && strings.Contains(in.node.Value, "{{") {
			continue
		}
		if err := checkValue(decl.Type, in.node); err != nil {
			r.errorf(posOf(in.node), "input %q of %s %v", in.Name, what, err)
			continue
		}
		if len(decl.Enum) > 0 && !inEnum(decl.Type, decl.Enum, in.Value) {
			r.errorf(posOf(in.node), "input %q of %s is not one of its enum values", in.Name, what)
		}
	}
	for _, decl := range proc.Inputs {
		if decl.Required && !given[decl.Name] {
			r.errorf(c.Pos, "%s does not give input %q, which procedure %q requires", what, decl.Name, proc.ID)
		}
	}
}

// validateRequires reports requires: cycles among loaded procedures, and
// warns about entries that name no loaded procedure.
func validateRequires(set *Set, issues *Issues) {
	const (
		unvisited = iota
		active
		done
	)
	state := map[string]int{}
	var stack []string
	var visit func(d *Document)
	visit = func(d *Document) {
		p := d.Procedure
		state[p.ID] = active
		stack = append(stack, p.ID)
		for _, req := range p.Requires {
			next := set.byID[req.Value]
			if next == nil || next.Procedure == nil {
				continue
			}
			switch state[req.Value] {
			case active:
				start := 0
				for i, id := range stack {
					if id == req.Value {
						start = i
					}
				}
				cycle := append(append([]string(nil), stack[start:]...), req.Value)
				reporter{file: d.Path, issues: issues}.errorf(req.Pos, "requires cycle: %s", strings.Join(cycle, " -> "))
			case unvisited:
				visit(next)
			}
		}
		stack = stack[:len(stack)-1]
		state[p.ID] = done
	}
	for _, d := range set.Documents {
		p := d.Procedure
		if p == nil || p.ID == "" {
			continue
		}
		for _, req := range p.Requires {
			if next := set.byID[req.Value]; next == nil || next.Procedure == nil {
				reporter{file: d.Path, issues: issues}.warnf(req.Pos, "requires %q, which is not a loaded procedure: it is not checked", req.Value)
			}
		}
		if set.byID[p.ID] == d && state[p.ID] == unvisited {
			visit(d)
		}
	}
}

// scripts checks each script step's run path and its retries. The path is
// relative to the procedure file's directory and must name a file inside
// that directory's tree; a script is retried only when it is idempotent
// (plan 10.2).
func (v *procValidator) scripts() {
	for _, s := range v.allSteps() {
		sc := s.Script
		if sc == nil {
			continue
		}
		if sc.Retries > 0 && (sc.Idempotent == nil || !*sc.Idempotent) {
			v.errorf(sc.RetriesPos, "step %q retries a script that is not idempotent: retrying it could repeat what it did; mark it idempotent: true, or remove retries", s.ID)
		}
		name, pos := sc.Run, sc.RunPos
		if name == "" {
			// A playwright script names an export after #, which is not
			// part of the file's path
			name, _, _ = strings.Cut(sc.Playwright, "#")
			pos = sc.PlaywrightPos
			if sc.Playwright != "" {
				v.playwright(s, sc)
			}
		}
		if name == "" {
			continue
		}
		rel, err := ScriptPath(name)
		if err != nil {
			v.errorf(pos, "step %q: %v", s.ID, err)
			continue
		}
		// Whether the script exists is checked only for a definition
		// read from a file
		if info, err := os.Stat(v.file); err != nil || info.IsDir() {
			continue
		}
		full := filepath.Join(filepath.Dir(v.file), rel)
		info, err := os.Stat(full)
		switch {
		case err != nil:
			v.errorf(pos, "step %q runs script %s, which does not exist (it is relative to the procedure's directory)", s.ID, name)
		case !info.Mode().IsRegular():
			v.errorf(pos, "step %q runs script %s, which is not a regular file", s.ID, name)
		}
	}
}

// PlaywrightExtensions are the files a playwright: script can be: Node
// runs JavaScript, and TypeScript from Node 22.6.
var PlaywrightExtensions = []string{".ts", ".js", ".mjs", ".cjs"}

// jsIdentifier is an export name a playwright: script can give after #.
var jsIdentifier = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// playwright checks what is particular to a playwright: script: a
// JavaScript or TypeScript file, an export named literally, and no
// target, as it runs on the DART host, in its browser session.
func (v *procValidator) playwright(s *Step, sc *Script) {
	name, export, hasExport := strings.Cut(sc.Playwright, "#")
	if !slices.Contains(PlaywrightExtensions, strings.ToLower(filepath.Ext(name))) {
		v.errorf(sc.PlaywrightPos, "step %q: playwright script %s must be a .ts, .js, .mjs or .cjs file", s.ID, name)
	}
	switch {
	case !hasExport:
	case HasReferences(export):
		v.errorf(sc.PlaywrightPos, "step %q: the function after # in playwright script %s must be named literally; it cannot be a reference", s.ID, sc.Playwright)
	case !jsIdentifier.MatchString(export):
		v.errorf(sc.PlaywrightPos, "step %q: playwright script %s must name an exported function after #, such as %s#placeGnb, or nothing to call its default export", s.ID, sc.Playwright, name)
	}
	if sc.Target != "" {
		v.errorf(sc.TargetPos, "step %q: a playwright script runs in its browser session, on the DART host: target is for run: scripts", s.ID)
	}
}

// ScriptPath checks a script step's run path and returns it cleaned. It
// must be relative and stay inside the procedure's directory tree.
func ScriptPath(run string) (string, error) {
	if filepath.IsAbs(run) || path.IsAbs(run) || filepath.VolumeName(run) != "" {
		return "", fmt.Errorf("script %s must be relative to the procedure's directory", run)
	}
	clean := filepath.Clean(filepath.FromSlash(run))
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("script %s is outside the procedure's directory: a script must be in the procedure's directory or below it", run)
	}
	if clean == "." {
		return "", fmt.Errorf("script %s names the procedure's directory, not a file", run)
	}
	return clean, nil
}
