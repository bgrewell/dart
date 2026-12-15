package engine

import (
	"errors"
	"sort"
	"strings"

	"github.com/bgrewell/dart/internal/procedure"
)

// Preflight resolves every input, env, secret and os reference in the
// procedure, in its steps, assertions and outcomes, before anything runs,
// and returns every one that cannot be resolved. Secrets it reads are
// registered with the resolver's redactor. References to step outputs are
// left for the steps, which produce them.
func Preflight(proc *procedure.Procedure, r *Resolver) error {
	var errs []error
	seen := map[string]bool{}
	var visit func(v any)
	visit = func(v any) {
		switch t := v.(type) {
		case string:
			parts, err := procedure.ParseTemplate(t)
			if err != nil {
				errs = append(errs, err)
				return
			}
			for _, p := range parts {
				if !p.IsRef || seen[p.Ref] || strings.HasPrefix(p.Ref, "steps.") {
					continue
				}
				seen[p.Ref] = true
				if _, err := r.lookup(p.Ref); err != nil {
					errs = append(errs, err)
				}
			}
		case map[string]any:
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				visit(t[k])
			}
		case []any:
			for _, e := range t {
				visit(e)
			}
		}
	}
	calls := func(cs ...*procedure.Call) {
		for _, c := range cs {
			if c != nil {
				visit(c.Params)
			}
		}
	}
	steps := func(list []*procedure.Step) {
		for _, s := range list {
			calls(s.Action)
			calls(s.Assert...)
		}
	}
	steps(proc.Steps)
	for _, o := range proc.Outcomes {
		calls(o.Assert...)
		steps(o.Then)
	}
	return errors.Join(errs...)
}
