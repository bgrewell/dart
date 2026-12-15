package procedure

import (
	"errors"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// namespaces are the {{namespace.name}} reference namespaces:
//
//   - input: a declared procedure input
//   - env: a value from the environment definition
//   - secret: a secret, resolved at run time and redacted
//   - os: a variable of DART's process environment
//   - steps: an earlier step's output, as steps.<id>.outputs.<name>
var namespaces = []string{"input", "env", "secret", "os", "steps"}

var (
	// namespacedPattern is a reference with a namespace and a name.
	namespacedPattern = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)(?:\.(\S+))?$`)
)

// refScope says what references are valid where a value appears.
type refScope struct {
	// where describes the place, for messages: "step \"x\"", "a suite".
	where string
	// proc is nil in a suite, where input and steps references mean
	// nothing.
	proc *Procedure
	// visible are the steps whose outputs the place can use; nil means
	// steps references are not allowed at all.
	visible map[string]*Step
	// self is the step the value belongs to, if any.
	self *Step
	// decidedAt names the earliest step that decides the outcome a value
	// belongs to, when it is in an outcome; later main steps have not run
	// when the outcome is reached.
	outcome, decidedAt string
	// envValue is set in an environment's values, which can refer only to
	// os and secret.
	envValue bool
}

// references checks every {{...}} reference in the procedure.
func (v *procValidator) references() {
	p := v.proc
	if p.root == nil {
		return
	}
	// Everything outside steps and outcomes: no step outputs exist yet
	for i := 0; i+1 < len(p.root.Content); i += 2 {
		switch p.root.Content[i].Value {
		case "steps", "outcomes":
			continue
		}
		scanReferences(v.reporter, p.root.Content[i+1], refScope{where: "the procedure", proc: p})
	}
	main := map[string]*Step{}
	for _, s := range p.Steps {
		scanReferences(v.reporter, s.node, refScope{where: "step " + quote(s.ID), proc: p, visible: copySteps(main), self: s})
		main[s.ID] = s
	}
	for _, o := range p.Outcomes {
		// An outcome sees the main steps up to and including the earliest
		// step that decides it, whose action has run. One no step decides
		// is unreachable, warned about elsewhere; it sees every main step.
		seen, decidedAt := main, ""
		if first := v.earliestDecider(o.Name); first >= 0 {
			decidedAt = p.Steps[first].ID
			seen = map[string]*Step{}
			for _, s := range p.Steps[:first+1] {
				seen[s.ID] = s
			}
		}
		scope := refScope{where: "outcome " + quote(o.Name), proc: p, visible: copySteps(seen), outcome: o.Name, decidedAt: decidedAt}
		for _, a := range o.Assert {
			scanReferences(v.reporter, a.Node, scope)
		}
		visible := copySteps(seen)
		for _, s := range o.Then {
			scanReferences(v.reporter, s.node, refScope{where: "step " + quote(s.ID), proc: p, visible: copySteps(visible), self: s, outcome: o.Name, decidedAt: decidedAt})
			visible[s.ID] = s
		}
	}
}

// earliestDecider returns the index of the first main step whose decide:
// lists outcome, or -1 when none does.
func (v *procValidator) earliestDecider(outcome string) int {
	for i, s := range v.proc.Steps {
		for _, d := range v.deciders[outcome] {
			if d == s {
				return i
			}
		}
	}
	return -1
}

func copySteps(m map[string]*Step) map[string]*Step {
	out := make(map[string]*Step, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func quote(s string) string { return `"` + s + `"` }

// scanReferences checks the references in every string value under n.
// Mapping keys are names, not values, and are not scanned.
func scanReferences(r reporter, n *yaml.Node, scope refScope) {
	scanNode(r, n, scope, 0)
}

func scanNode(r reporter, n *yaml.Node, scope refScope, depth int) {
	n = resolve(n)
	if n == nil || depth > 64 {
		return
	}
	switch n.Kind {
	case yaml.MappingNode:
		for i := 1; i < len(n.Content); i += 2 {
			scanNode(r, n.Content[i], scope, depth+1)
		}
	case yaml.SequenceNode, yaml.DocumentNode:
		for _, c := range n.Content {
			scanNode(r, c, scope, depth+1)
		}
	case yaml.ScalarNode:
		if !strings.Contains(n.Value, "{{") {
			return
		}
		parts, err := ParseTemplate(n.Value)
		if err != nil {
			var te *TemplateError
			if errors.As(err, &te) {
				r.errorf(referencePos(n, te.Offset), "in %s: %s", scope.where, te.Message)
			}
			return
		}
		for _, part := range parts {
			if !part.IsRef {
				continue
			}
			if msg := checkReference(part.Ref, scope); msg != "" {
				r.errorf(referencePos(n, part.Offset), "%s in %s: %s", part.Raw, scope.where, msg)
			}
		}
	}
}

// referencePos is where a reference starts: exact on a single-line plain
// or simply quoted scalar, else the scalar's own position.
func referencePos(n *yaml.Node, offset int) Position {
	pos := posOf(n)
	if strings.Contains(n.Value, "\n") || strings.Contains(n.Value, `\`) {
		return pos
	}
	switch n.Style {
	case 0, yaml.FlowStyle:
		pos.Column += offset
	case yaml.DoubleQuotedStyle, yaml.SingleQuotedStyle:
		if !strings.Contains(n.Value, `"`) && !strings.Contains(n.Value, `'`) {
			pos.Column += offset + 1
		}
	}
	return pos
}

// checkReference returns what is wrong with a reference expression, or "".
func checkReference(expr string, scope refScope) string {
	m := namespacedPattern.FindStringSubmatch(expr)
	if m == nil {
		return "not a reference: use {{namespace.name}}, where the namespace is " + strings.Join(namespaces, ", ") + " " + EscapeHint
	}
	ns, rest := m[1], m[2]
	if !contains(namespaces, ns) {
		return "unknown namespace " + quote(ns) + ": use " + strings.Join(namespaces, ", ") + " " + EscapeHint
	}
	if rest == "" {
		return "the " + ns + " namespace needs a name, as in {{" + ns + ".name}} " + EscapeHint
	}
	if scope.envValue && ns != "os" && ns != "secret" {
		return "an environment's value can refer only to os and secret"
	}
	switch ns {
	case "env":
		if rest == ReservedEnvValue || strings.HasPrefix(rest, ReservedEnvValue+".") {
			parts := strings.SplitN(rest, ".", 3)
			if len(parts) < 3 || parts[1] == "" || parts[2] == "" {
				return "a node fact has the form env.nodes.<node>.<fact>"
			}
		}
	case "input":
		if scope.proc == nil {
			return "the input namespace has no meaning in a suite: give the value itself, or use env, secret or os"
		}
		if scope.proc.Input(rest) == nil {
			return "the input namespace has no input " + quote(rest) + ": the procedure does not declare it"
		}
	case "steps":
		return checkStepsReference(rest, scope)
	}
	return ""
}

// checkStepsReference checks steps.<id>.outputs.<name>.
func checkStepsReference(rest string, scope refScope) string {
	const form = "a steps reference has the form steps.<step id>.outputs.<name>"
	if scope.proc == nil {
		return "the steps namespace has no meaning in a suite"
	}
	i := strings.LastIndex(rest, ".outputs.")
	if i <= 0 || i+len(".outputs.") == len(rest) {
		return form
	}
	id, name := rest[:i], rest[i+len(".outputs."):]
	if scope.visible == nil {
		return "the steps namespace can only be used in steps and outcomes, where earlier steps have run"
	}
	if scope.self != nil && id == scope.self.ID {
		return "a step cannot use its own outputs in the steps namespace"
	}
	step := scope.visible[id]
	if step == nil {
		if stepExists(scope.proc, id) {
			if scope.decidedAt != "" {
				return "the steps namespace refers to step " + quote(id) + ", which does not run before outcome " +
					quote(scope.outcome) + " is reached: its earliest decision point is step " + quote(scope.decidedAt)
			}
			return "the steps namespace refers to step " + quote(id) + ", which does not run before this point"
		}
		return "the steps namespace refers to step " + quote(id) + ", which does not exist"
	}
	if _, ok := step.Output(name); !ok {
		return "the steps namespace refers to output " + quote(name) + " of step " + quote(id) + ", which the step does not declare in outputs"
	}
	return ""
}

func stepExists(p *Procedure, id string) bool {
	for _, s := range p.Steps {
		if s.ID == id {
			return true
		}
	}
	for _, o := range p.Outcomes {
		for _, s := range o.Then {
			if s.ID == id {
				return true
			}
		}
	}
	return false
}

// validateEnvironment checks an environment's values and that its legacy
// blocks hold no references.
func validateEnvironment(r reporter, e *Environment) {
	for _, v := range e.Values {
		scanReferences(r, v.node, refScope{where: "value " + quote(v.Name), envValue: true})
	}
	for _, k := range EnvironmentBlocks {
		if n := e.Blocks[k]; n != nil {
			noReferences(r, n, k, 0)
		}
	}
}

// noReferences reports each {{ in a legacy block of an environment, which
// the legacy reader would substitute with its own, different, rules.
func noReferences(r reporter, n *yaml.Node, block string, depth int) {
	n = resolve(n)
	if n == nil || depth > 64 {
		return
	}
	switch n.Kind {
	case yaml.MappingNode, yaml.SequenceNode:
		for _, c := range n.Content {
			noReferences(r, c, block, depth+1)
		}
	case yaml.ScalarNode:
		if strings.Contains(n.Value, "{{") {
			r.errorf(posOf(n), "references are not supported in the %s block of an environment: use values: for settings; secret-backed node credentials are not supported yet", block)
		}
	}
}
