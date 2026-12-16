package engine

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/bgrewell/dart/internal/procedure"
)

// ResumeIndex finds where a run of plan, with inputs bound, can resume
// from the checkpoint state st: the index of the checkpoint step among
// the main steps. It refuses, with every reason, a state saved by
// another procedure, a checkpoint the procedure no longer has where it
// had it, a step up to the checkpoint whose definition has changed, an
// input that differs, an env or os value an earlier step refers to that
// differs, and a later step that needs an output the checkpoint could not
// save because it held a secret.
func ResumeIndex(plan *Plan, st *CheckpointState, r *Resolver, red *Redactor) (int, error) {
	inputs := r.Inputs
	proc := plan.Procedure
	if st.Procedure != proc.ID {
		return -1, fmt.Errorf("checkpoint %s was taken by procedure %s, not %s", st.Name, st.Procedure, proc.ID)
	}
	index := -1
	for i, ps := range plan.Steps {
		if ps.Step.Checkpoint != nil && ps.Step.Checkpoint.Name == st.Name {
			index = i
		}
	}
	if index < 0 {
		return -1, fmt.Errorf("procedure %s has no checkpoint %s any more", proc.ID, st.Name)
	}
	var errs []error
	if index != st.Index || plan.Steps[index].Step.ID != st.Step {
		errs = append(errs, fmt.Errorf("checkpoint %s has moved: it was step %d (%s), and is now step %d (%s)",
			st.Name, st.Index+1, st.Step, index+1, plan.Steps[index].Step.ID))
	}
	digests, err := DigestSteps(plan, index, inputs)
	if err != nil {
		return -1, err
	}
	errs = append(errs, changedSteps(st.Steps, digests)...)
	errs = append(errs, changedInputs(proc, st, inputs)...)
	if len(errs) == 0 {
		// Only worth comparing when the steps are the same
		errs = append(errs, changedValues(st, r, red)...)
	}
	errs = append(errs, unrecordedOutputs(plan, index, st.Unrecorded)...)
	if len(errs) > 0 {
		return -1, errors.Join(errs...)
	}
	return index, nil
}

// changedSteps compares the steps up to the checkpoint, as saved and as
// they are now.
func changedSteps(saved, now []StepDigest) []error {
	var errs []error
	for i := 0; i < len(saved) || i < len(now); i++ {
		switch {
		case i >= len(now):
			errs = append(errs, fmt.Errorf("step %s, before the checkpoint, has been removed", saved[i].ID))
		case i >= len(saved):
			errs = append(errs, fmt.Errorf("step %s, before the checkpoint, is new", now[i].ID))
		case saved[i].ID != now[i].ID:
			errs = append(errs, fmt.Errorf("step %d before the checkpoint was %s and is now %s", i+1, saved[i].ID, now[i].ID))
		case saved[i].Digest != now[i].Digest:
			errs = append(errs, fmt.Errorf("step %s, before the checkpoint, has changed since the checkpoint was taken", now[i].ID))
		}
	}
	return errs
}

// changedInputs compares the inputs that are not secrets, by digest,
// and which inputs are secrets.
func changedInputs(proc *procedure.Procedure, st *CheckpointState, inputs map[string]any) []error {
	now, secret := DigestInputs(proc, inputs)
	names := map[string]bool{}
	for n := range now {
		names[n] = true
	}
	for n := range st.Inputs {
		names[n] = true
	}
	var errs []error
	for _, n := range sortedNames(names) {
		was, had := st.Inputs[n]
		is, has := now[n]
		switch {
		case had && !has && slices.Contains(secret, n):
			errs = append(errs, fmt.Errorf("input %s is a secret now, and was not when the checkpoint was taken", n))
		case had && !has:
			errs = append(errs, fmt.Errorf("input %s had a value when the checkpoint was taken, and has none now", n))
		case !had && has && slices.Contains(st.SecretInputs, n):
			errs = append(errs, fmt.Errorf("input %s was a secret when the checkpoint was taken, and is not now", n))
		case !had && has:
			errs = append(errs, fmt.Errorf("input %s has a value now, and had none when the checkpoint was taken", n))
		case was != is:
			errs = append(errs, fmt.Errorf("input %s differs from the run that took the checkpoint", n))
		}
	}
	return errs
}

// changedValues compares the env and os values the steps up to the
// checkpoint referred to, as saved and as they are now.
func changedValues(st *CheckpointState, r *Resolver, red *Redactor) []error {
	var errs []error
	for _, saved := range st.Values {
		now := digestValue(saved.Ref, saved.Step, r, red)
		switch {
		case now.Digest == saved.Digest:
		case saved.Secret != now.Secret && now.Secret:
			errs = append(errs, fmt.Errorf("step %s used %s, which holds a secret now and did not when checkpoint %s was taken", saved.Step, saved.Ref, st.Name))
		case saved.Secret != now.Secret:
			errs = append(errs, fmt.Errorf("step %s used %s, which held a secret when checkpoint %s was taken and does not now", saved.Step, saved.Ref, st.Name))
		default:
			errs = append(errs, fmt.Errorf("step %s used %s, which has changed since checkpoint %s was taken", saved.Step, saved.Ref, st.Name))
		}
	}
	return errs
}

// unrecordedOutputs reports the steps after the checkpoint, and the
// outcomes' then: steps and assertions, that refer to an output the
// checkpoint could not save.
func unrecordedOutputs(plan *Plan, index int, unrecorded []string) []error {
	if len(unrecorded) == 0 {
		return nil
	}
	var errs []error
	check := func(where string, v any) {
		for _, ref := range stepRefs(v) {
			for _, u := range unrecorded {
				id, name, _ := strings.Cut(u, ".")
				full := id + ".outputs." + name
				if ref == full || strings.HasPrefix(ref, full+".") || strings.HasPrefix(ref, full+"[") {
					errs = append(errs, fmt.Errorf("%s needs output %s, which held a secret, so the checkpoint could not save it", where, u))
				}
			}
		}
	}
	for _, ps := range plan.Steps[index+1:] {
		check("step "+ps.Step.ID, ps.Step.Definition())
	}
	for _, o := range plan.Procedure.Outcomes {
		for _, s := range o.Then {
			check("step "+o.Name+"/"+s.ID, s.Definition())
		}
		for _, a := range o.Assert {
			check("outcome "+o.Name, a.Params)
		}
	}
	return errs
}

// stepRefs lists the steps.<id>.<output> references in v's strings,
// without the steps. prefix.
func stepRefs(v any) []string {
	var out []string
	for _, ref := range templateRefs(v) {
		if rest, ok := strings.CutPrefix(ref, "steps."); ok {
			out = append(out, rest)
		}
	}
	return out
}

// templateRefs lists the references in v's strings, in order.
func templateRefs(v any) []string {
	var out []string
	switch t := v.(type) {
	case string:
		if !strings.Contains(t, "{{") {
			return nil
		}
		parts, err := procedure.ParseTemplate(t)
		if err != nil {
			return nil
		}
		for _, p := range parts {
			if p.IsRef {
				out = append(out, p.Ref)
			}
		}
	case map[string]any:
		for _, k := range sortedKeys(t) {
			out = append(out, templateRefs(t[k])...)
		}
	case []any:
		for _, e := range t {
			out = append(out, templateRefs(e)...)
		}
	}
	return out
}

// SessionsAcross lists the sessions that steps both up to and after the
// checkpoint at index use: a resumed run opens them afresh, without what
// the earlier steps did in them, such as signing in.
func SessionsAcross(plan *Plan, index int, reg *Registry) []string {
	before, after := map[string]bool{}, map[string]bool{}
	for i, ps := range plan.Steps {
		into := after
		if i <= index {
			into = before
		}
		for n := range stepSessions(ps.Step, reg) {
			into[n] = true
		}
	}
	for _, o := range plan.Procedure.Outcomes {
		// An outcome's assertions are judged at the end, after the
		// checkpoint, in the session they name or the default one
		for n := range stepSessions(&procedure.Step{Assert: o.Assert}, reg) {
			after[n] = true
		}
		for _, s := range o.Then {
			for n := range stepSessions(s, reg) {
				after[n] = true
			}
		}
	}
	var both []string
	for n := range before {
		if after[n] {
			both = append(both, n)
		}
	}
	sort.Strings(both)
	return both
}

// stepSessions are the sessions a step uses: those its action, script,
// assertions and screenshot name, and the default session of a kind it
// uses without naming one.
func stepSessions(s *procedure.Step, reg *Registry) map[string]bool {
	used := map[string]bool{}
	defaults := map[string]string{}
	for name, kind := range procedure.DefaultSessions {
		defaults[kind] = name
	}
	// The session the step's own action runs in, and its kind: an
	// assertion or screenshot of that kind that names none reads it
	var own, ownKind string
	if s.Action != nil {
		ownKind = reg.ActionSession(s.Action.Type)
		if name, ok := s.Action.Params[procedure.SessionParam].(string); ok && name != "" {
			own = name
		} else if ownKind != "" {
			own = defaults[ownKind]
		}
	}
	call := func(c *procedure.Call, kind string) {
		switch name, ok := c.Params[procedure.SessionParam].(string); {
		case ok && name != "":
			used[name] = true
		case kind == "":
			// It runs in no session
		case own != "" && (kind == anyKind || kind == ownKind):
			used[own] = true
		case kind != "" && defaults[kind] != "":
			used[defaults[kind]] = true
		}
	}
	if s.Action != nil && own != "" {
		used[own] = true
	}
	if s.Script != nil && s.Script.Session != "" {
		used[s.Script.Session] = true
	} else if s.Script != nil && s.Script.Playwright != "" {
		used[procedure.DefaultBrowserSession] = true
	}
	for _, a := range s.Assert {
		call(a, reg.AssertionSession(a.Type))
	}
	if s.Capture != nil && s.Capture.Screenshot != nil {
		// A screenshot takes the step's own session, of any kind, else
		// the browser
		kind := procedure.SessionTypeBrowser
		if own != "" {
			kind = anyKind
		}
		call(s.Capture.Screenshot.Call, kind)
	}
	return used
}

// anyKind is the kind of a call that takes the step's own session, of
// whatever kind it is.
const anyKind = "*"

func sortedNames(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
