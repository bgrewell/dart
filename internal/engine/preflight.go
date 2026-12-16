package engine

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/bgrewell/dart/internal/procedure"
)

// Preflight checks, before anything runs, everything about the procedure
// that does not depend on its steps: it resolves every input, env, secret
// and os reference, in its steps, capture.files patterns, assertions,
// outcomes and the sessions its steps use, and runs each action's and
// used session's Preflight check on its parameters as resolved, so a
// cli.exec target that is not defined is reported up front. It returns every
// problem together. Secrets it reads are registered with the resolver's
// redactor. Parameters that refer to step outputs are left for the steps,
// which produce them; an input the procedure declares but that has no
// value is left to BindInputs, which reports it.
func Preflight(proc *procedure.Procedure, reg *Registry, r *Resolver) error {
	var errs []error
	seen := map[string]bool{}
	// refs resolves the references in v and reports whether all of them
	// could be: false when one fails or waits for a step
	var refs func(v any) bool
	refs = func(v any) bool {
		ok := true
		switch t := v.(type) {
		case string:
			parts, err := procedure.ParseTemplate(t)
			if err != nil {
				errs = append(errs, err)
				return false
			}
			for _, p := range parts {
				if !p.IsRef {
					continue
				}
				if rest, isFact := strings.CutPrefix(p.Ref, "env."+procedure.ReservedEnvValue+"."); isFact {
					// A node's facts exist once the environment is set up:
					// only the node is checked now
					ok = false
					if err := r.checkNodeFact(rest); err != nil && !seen[p.Ref] {
						errs = append(errs, err)
					}
					seen[p.Ref] = true
					continue
				}
				if strings.HasPrefix(p.Ref, "steps.") || unboundInput(proc, r, p.Ref) {
					ok = false
					continue
				}
				if _, err := r.lookup(p.Ref); err != nil {
					ok = false
					if !seen[p.Ref] {
						errs = append(errs, err)
					}
				}
				seen[p.Ref] = true
			}
		case map[string]any:
			for _, k := range sortedKeys(t) {
				ok = refs(t[k]) && ok
			}
		case []any:
			for _, e := range t {
				ok = refs(e) && ok
			}
		}
		return ok
	}
	// resolve resolves what it can of params: those that wait for a step,
	// or cannot be resolved, are pending
	resolve := func(params map[string]any) (Params, map[string]bool) {
		resolved, pending := Params{}, map[string]bool{}
		for _, k := range sortedKeys(params) {
			if !refs(params[k]) {
				pending[k] = true
				continue
			}
			val, err := r.Resolve(params[k])
			if err != nil {
				pending[k] = true
				continue
			}
			resolved[k] = val
		}
		return resolved, pending
	}
	steps := func(where string, list []*procedure.Step) {
		for _, s := range list {
			c := s.Action
			if s.Script != nil && s.Script.Run != "" {
				c = ScriptCall(s, "")
			}
			if s.Script != nil && s.Script.Playwright != "" {
				c = PlaywrightCall(s, "")
			}
			if s.Manual != nil {
				c = ManualCall(s)
			}
			if s.Checkpoint != nil {
				c = CheckpointCall(s)
			}
			if c != nil {
				resolved, pending := resolve(c.Params)
				if a, ok := reg.LookupAction(c.Type); ok && a.Preflight != nil {
					for _, err := range a.Preflight(resolved, pending) {
						errs = append(errs, fmt.Errorf("step %q%s: %w", s.ID, where, err))
					}
				}
			}
			for _, c := range s.Assert {
				refs(c.Params)
			}
			if s.Capture != nil {
				for _, f := range s.Capture.Files {
					refs(f)
				}
				if sh := s.Capture.Screenshot; sh != nil {
					refs(sh.Call.Params)
				}
			}
		}
	}
	steps("", proc.Steps)
	for _, o := range proc.Outcomes {
		for _, c := range o.Assert {
			refs(c.Params)
		}
		steps(fmt.Sprintf(" of outcome %q", o.Name), o.Then)
	}
	// A session's parameters are applied when it opens, but a reference
	// that cannot resolve must stop the run before anything runs. One no
	// step uses is never opened, so it is not checked.
	used := usedSessions(proc)
	browserSessions(proc, reg, used)
	for _, sess := range proc.Sessions {
		if !used[sess.Name] {
			continue
		}
		resolved, pending := resolve(sess.Params)
		if k, ok := reg.LookupSessionKind(sess.Type); ok && k.Preflight != nil {
			for _, err := range k.Preflight(resolved, pending) {
				errs = append(errs, fmt.Errorf("session %q: %w", sess.Name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// usedSessions names the sessions the procedure's steps use: those their
// actions' session parameters and their scripts name.
func usedSessions(proc *procedure.Procedure) map[string]bool {
	used := map[string]bool{}
	for _, s := range proc.AllSteps() {
		if s.Script != nil && s.Script.Session != "" {
			used[s.Script.Session] = true
		}
		if s.Action != nil {
			if name, ok := s.Action.Params[procedure.SessionParam].(string); ok && name != "" {
				used[name] = true
			}
		}
	}
	return used
}

// UsesBrowser reports whether a run of proc needs the browser helper: a
// step or assertion uses a browser session, or a step runs a playwright:
// script.
func UsesBrowser(proc *procedure.Procedure, reg *Registry) bool {
	for _, s := range proc.AllSteps() {
		if s.Script != nil && s.Script.Playwright != "" {
			return true
		}
	}
	used := usedSessions(proc)
	browserSessions(proc, reg, used)
	declared := map[string]string{}
	for _, s := range proc.Sessions {
		declared[s.Name] = s.Type
	}
	for name := range used {
		kind, ok := declared[name]
		if !ok {
			kind = procedure.DefaultSessions[name]
		}
		if kind == procedure.SessionTypeBrowser {
			return true
		}
	}
	return false
}

// browserSessions adds to used the sessions browser calls use beyond
// those usedSessions finds: the session an assertion names, and the
// default browser session for a browser action or assertion that names
// none.
func browserSessions(proc *procedure.Procedure, reg *Registry, used map[string]bool) {
	call := func(c *procedure.Call, kind string) {
		if kind == "" {
			return
		}
		if name, ok := c.Params[procedure.SessionParam].(string); ok && name != "" {
			used[name] = true
		} else if kind == procedure.SessionTypeBrowser {
			used[procedure.DefaultBrowserSession] = true
		}
	}
	assertions := func(calls []*procedure.Call) {
		for _, c := range calls {
			call(c, reg.AssertionSession(c.Type))
		}
	}
	for _, s := range proc.AllSteps() {
		if s.Action != nil {
			call(s.Action, reg.ActionSession(s.Action.Type))
		}
		if s.Script != nil && s.Script.Playwright != "" {
			call(PlaywrightCall(s, ""), procedure.SessionTypeBrowser)
		}
		assertions(s.Assert)
		if s.Capture != nil && s.Capture.Screenshot != nil {
			if name, ok := s.Capture.Screenshot.Call.Params[procedure.SessionParam].(string); ok && name != "" {
				used[name] = true
			}
		}
	}
	for _, o := range proc.Outcomes {
		assertions(o.Assert)
	}
}

// unboundInput reports whether ref names an input the procedure declares
// but that has no value: BindInputs has reported it already.
func unboundInput(proc *procedure.Procedure, r *Resolver, ref string) bool {
	name, ok := strings.CutPrefix(ref, "input.")
	if !ok {
		return false
	}
	_, bound := r.Inputs[name]
	return !bound && proc.Input(name) != nil
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
