package engine

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/bgrewell/dart/internal/procedure"
)

// Resolver resolves {{namespace.name}} references in parameter values at
// step time:
//
//   - input.X: the bound procedure inputs;
//   - env.X: the environment definition's values, and
//     env.nodes.<node>.<fact> its nodes' facts, through Nodes;
//   - secret.X: Secrets, registered with the Redactor when resolved;
//   - os.X: the process environment, through LookupOS;
//   - steps.ID.outputs.K: outputs recorded by earlier steps.
type Resolver struct {
	Inputs   map[string]any
	Env      map[string]string
	Secrets  *Secrets
	LookupOS func(string) (string, bool)
	Redactor *Redactor
	// Nodes gives env.nodes.<node>.<fact>; nil when the run has no
	// environment.
	Nodes NodeFacts

	outputs map[string]map[string]any
	secrets map[string]bool
}

// SecretNames returns the names of the secrets resolved so far, sorted.
func (r *Resolver) SecretNames() []string {
	names := make([]string, 0, len(r.secrets))
	for n := range r.secrets {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// SetOutputs records a step's outputs for later references.
func (r *Resolver) SetOutputs(step string, outputs map[string]any) {
	if r.outputs == nil {
		r.outputs = map[string]map[string]any{}
	}
	r.outputs[step] = outputs
}

// Resolve returns v with every reference resolved, through maps and
// lists. A string that is exactly one reference becomes the referenced
// value with its type, so an integer input stays an integer; any other
// string has its references replaced by their text.
func (r *Resolver) Resolve(v any) (any, error) {
	switch t := v.(type) {
	case string:
		return r.resolveString(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			resolved, err := r.Resolve(val)
			if err != nil {
				return nil, err
			}
			out[k] = resolved
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			resolved, err := r.Resolve(val)
			if err != nil {
				return nil, err
			}
			out[i] = resolved
		}
		return out, nil
	}
	return v, nil
}

// ResolveParams resolves every parameter.
func (r *Resolver) ResolveParams(params map[string]any) (Params, error) {
	out := make(Params, len(params))
	for k, v := range params {
		resolved, err := r.Resolve(v)
		if err != nil {
			return nil, fmt.Errorf("parameter %s: %w", k, err)
		}
		out[k] = resolved
	}
	return out, nil
}

// resolveString resolves a string with the rules dart validate checks:
// see procedure.ParseTemplate. \{{ becomes a literal {{.
func (r *Resolver) resolveString(s string) (any, error) {
	if !strings.Contains(s, "{{") {
		return s, nil
	}
	parts, err := procedure.ParseTemplate(s)
	if err != nil {
		return nil, err
	}
	if len(parts) == 1 && parts[0].IsRef {
		return r.lookup(parts[0].Ref)
	}
	var b strings.Builder
	for _, p := range parts {
		if !p.IsRef {
			b.WriteString(p.Literal)
			continue
		}
		v, err := r.lookup(p.Ref)
		if err != nil {
			return nil, err
		}
		b.WriteString(text(v))
	}
	return b.String(), nil
}

// lookup resolves one reference expression, such as input.name.
func (r *Resolver) lookup(expr string) (any, error) {
	ns, name, ok := strings.Cut(expr, ".")
	if !ok || name == "" {
		return nil, fmt.Errorf("{{%s}} is not a reference: use {{namespace.name}}", expr)
	}
	switch ns {
	case "input":
		v, ok := r.Inputs[name]
		if !ok {
			return nil, fmt.Errorf("input.%s is not set", name)
		}
		return v, nil
	case "env":
		if rest, ok := strings.CutPrefix(name, procedure.ReservedEnvValue+"."); ok {
			return r.nodeFact(rest)
		}
		v, ok := r.Env[name]
		if !ok {
			return nil, fmt.Errorf("env.%s is not set (pass --env-value %s=... or give it in the environment's values)", name, name)
		}
		return v, nil
	case "secret":
		if r.Secrets == nil {
			return nil, fmt.Errorf("secret.%s is not set: no secrets are available", name)
		}
		v, err := r.Secrets.Get(name)
		if err != nil {
			return nil, err
		}
		r.Redactor.Add(v)
		if r.secrets == nil {
			r.secrets = map[string]bool{}
		}
		r.secrets[name] = true
		return v, nil
	case "os":
		lookup := r.LookupOS
		if lookup == nil {
			return nil, fmt.Errorf("os.%s is not set", name)
		}
		v, ok := lookup(name)
		if !ok {
			return nil, fmt.Errorf("os.%s is not set: the variable %s is not in DART's environment", name, name)
		}
		return v, nil
	case "steps":
		i := strings.LastIndex(name, ".outputs.")
		if i <= 0 {
			return nil, fmt.Errorf("{{%s}}: a steps reference has the form steps.<step id>.outputs.<name>", expr)
		}
		step, key := name[:i], name[i+len(".outputs."):]
		outs, ok := r.outputs[step]
		if !ok {
			return nil, fmt.Errorf("steps.%s.outputs.%s is not available: step %s has not produced outputs", step, key, step)
		}
		v, ok := outs[key]
		if !ok {
			return nil, fmt.Errorf("steps.%s.outputs.%s is not available: step %s has no output %s", step, key, step, key)
		}
		return v, nil
	}
	return nil, fmt.Errorf("{{%s}}: unknown namespace %q", expr, ns)
}

// text renders a value for interpolation into a string: strings as they
// are, numbers without trailing zeros, null as nothing, and mappings and
// lists as JSON.
func text(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int, int64, bool:
		return fmt.Sprint(t)
	}
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(data)
}

// NodeFacts are the facts of an environment's nodes, such as a node's
// address.
type NodeFacts interface {
	// HasNode reports whether the environment defines a node called name.
	HasNode(name string) bool
	// NodeFact returns a fact of a node. It fails before the environment
	// is set up, and for a fact the node does not have.
	NodeFact(node, fact string) (string, error)
}

// splitNodeFact splits <node>.<fact>, where the node's name may itself
// hold dots, into a node the environment defines and the fact. Without
// such a node, node is the text before the first dot.
func (r *Resolver) splitNodeFact(rest string) (node, fact string, found bool) {
	for i := 0; i < len(rest); i++ {
		if rest[i] != '.' || i == 0 || i == len(rest)-1 {
			continue
		}
		if r.Nodes != nil && r.Nodes.HasNode(rest[:i]) {
			return rest[:i], rest[i+1:], true
		}
	}
	node, fact, _ = strings.Cut(rest, ".")
	return node, fact, false
}

// checkNodeFact reports what is wrong with env.nodes.<rest> before the
// environment is set up: no environment, or no such node.
func (r *Resolver) checkNodeFact(rest string) error {
	node, fact, found := r.splitNodeFact(rest)
	switch {
	case fact == "":
		return fmt.Errorf("env.nodes.%s: a node fact has the form env.nodes.<node>.<fact>", rest)
	case r.Nodes == nil:
		return fmt.Errorf("env.nodes.%s is not available: the run has no environment; pass --env with one that defines node %s", rest, node)
	case !found:
		return fmt.Errorf("env.nodes.%s is not available: the environment has no node %s", rest, node)
	}
	return nil
}

// nodeFact resolves env.nodes.<rest>.
func (r *Resolver) nodeFact(rest string) (any, error) {
	if err := r.checkNodeFact(rest); err != nil {
		return nil, err
	}
	node, fact, _ := r.splitNodeFact(rest)
	v, err := r.Nodes.NodeFact(node, fact)
	if err != nil {
		return nil, fmt.Errorf("env.nodes.%s is not available: %w", rest, err)
	}
	return v, nil
}
