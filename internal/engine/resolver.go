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
//   - env.X: the environment definition's values;
//   - secret.X: Secrets, registered with the Redactor when resolved;
//   - os.X: the process environment, through LookupOS;
//   - steps.ID.outputs.K: outputs recorded by earlier steps.
type Resolver struct {
	Inputs   map[string]any
	Env      map[string]string
	Secrets  *Secrets
	LookupOS func(string) (string, bool)
	Redactor *Redactor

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
		v, ok := r.Env[name]
		if !ok {
			return nil, fmt.Errorf("env.%s is not set (pass --env-value %s=... or, from PR 8, an environment file)", name, name)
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
