package procedure

import (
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
	// referencePattern finds {{...}} references; whitespace inside the
	// braces is allowed.
	referencePattern = regexp.MustCompile(`\{\{(.*?)\}\}`)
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
		scope := refScope{where: "outcome " + quote(o.Name), proc: p, visible: copySteps(main)}
		for _, a := range o.Assert {
			scanReferences(v.reporter, a.Node, scope)
		}
		visible := copySteps(main)
		for _, s := range o.Then {
			scanReferences(v.reporter, s.node, refScope{where: "step " + quote(s.ID), proc: p, visible: copySteps(visible), self: s})
			visible[s.ID] = s
		}
	}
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
		for _, m := range referencePattern.FindAllStringSubmatchIndex(n.Value, -1) {
			ref := n.Value[m[0]:m[1]]
			expr := strings.TrimSpace(n.Value[m[2]:m[3]])
			if msg := checkReference(expr, scope); msg != "" {
				r.errorf(referencePos(n, m[0]), "%s in %s: %s", ref, scope.where, msg)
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
		return "not a reference: use {{namespace.name}}, where the namespace is " + strings.Join(namespaces, ", ")
	}
	ns, rest := m[1], m[2]
	if !contains(namespaces, ns) {
		return "unknown namespace " + quote(ns) + ": use " + strings.Join(namespaces, ", ")
	}
	if rest == "" {
		return "the " + ns + " namespace needs a name, as in {{" + ns + ".name}}"
	}
	switch ns {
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
