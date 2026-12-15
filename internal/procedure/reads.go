package procedure

import "fmt"

// ReadCatalog is implemented by a TypeCatalog that knows what each
// assertion reads and what each step's action produces. Validation and
// the engine both check assertions with ReadIssues against it, so they
// report the same problems.
type ReadCatalog interface {
	// Requires names the kind of result an assertion type reads, such as
	// cli; empty when it reads any step's document, or is not known.
	Requires(assertion string) string
	// Observes names the kind of result step's action produces, and what
	// messages say the step runs; empty when it is not known.
	Observes(step *Step) (kind, runs string)
}

// ReadIssues reports the assertions that cannot read the result they
// would judge: a step's own, against its action; an outcome's, against
// each step that decides it; and the default outcome's, against the last
// main step, whose result its final check reads. file is the
// procedure's file, for the issues.
func ReadIssues(file string, proc *Procedure, c ReadCatalog) Issues {
	var issues Issues
	r := reporter{file: file, issues: &issues}
	check := func(call *Call, s *Step, owner string) {
		need := c.Requires(call.Type)
		// An assertion that reads a view of the result, such as from:
		// response, needs the action that has it
		if from, ok := call.Params["from"].(string); ok {
			if kind, known := OutputViews[from]; known {
				need = kind
			}
		}
		if need == "" {
			return
		}
		kind, runs := c.Observes(s)
		if kind == "" || kind == need {
			return
		}
		if owner == "" {
			r.errorf(call.TypePos, "assertion %s reads the result of %s action, but step %q runs %s", call.Type, article(need), s.ID, runs)
			return
		}
		r.errorf(call.TypePos, "assertion %s of %s reads the result of %s action, but step %q runs %s", call.Type, owner, article(need), s.ID, runs)
	}
	for _, s := range proc.AllSteps() {
		for _, a := range s.Assert {
			check(a, s, "")
		}
	}
	for _, s := range proc.Steps {
		if s.Decide == nil {
			continue
		}
		for _, ref := range s.Decide.Outcomes {
			if o := proc.Outcome(ref.Value); o != nil {
				for _, a := range o.Assert {
					check(a, s, fmt.Sprintf("outcome %q, decided by step %q,", o.Name, s.ID))
				}
			}
		}
	}
	if len(proc.Steps) > 0 {
		last := proc.Steps[len(proc.Steps)-1]
		for _, o := range proc.Outcomes {
			if !o.Default {
				continue
			}
			for _, a := range o.Assert {
				check(a, last, fmt.Sprintf("outcome %q, checked after the last step %q,", o.Name, last.ID))
			}
		}
	}
	return issues
}

// article puts a or an before a kind of action, as it is said: an http
// action, a cli action.
func article(kind string) string {
	if kind == "" {
		return "a"
	}
	switch kind[0] {
	case 'a', 'e', 'i', 'o', 'h':
		// h, as kinds are initialisms, said letter by letter: an http
		return "an " + kind
	}
	return "a " + kind
}
