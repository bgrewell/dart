package engine

import (
	"fmt"

	"github.com/bgrewell/dart/internal/jsonpath"
	"github.com/bgrewell/dart/internal/procedure"
)

// Plan is a procedure compiled for execution: every step's action and
// assertion types are looked up and its output paths parsed.
type Plan struct {
	Procedure *procedure.Procedure
	Steps     []*PlanStep
}

// PlanStep is a step ready to run. Its parameters are resolved only when
// it runs, as they can refer to earlier steps' outputs.
type PlanStep struct {
	Step    *procedure.Step
	Action  *Action
	Asserts []*Assertion
	Outputs []PlanOutput
	// implicit is false when an assertion turns off the action's implicit
	// check.
	implicit bool
}

// PlanOutput is a step output and its parsed path.
type PlanOutput struct {
	Name string
	Path *jsonpath.Path
}

// Compile turns a validated procedure into a plan. It refuses, before
// anything runs, what this build cannot execute: types it does not
// provide, assertions that cannot read the step's action, and features
// that arrive in later releases. The issues are reported against doc's
// file.
func Compile(doc *procedure.Document, reg *Registry) (*Plan, procedure.Issues) {
	var issues procedure.Issues
	errorf := func(pos procedure.Position, format string, args ...any) {
		issues = append(issues, procedure.Issue{File: doc.Path, Pos: pos, Severity: procedure.SeverityError, Message: fmt.Sprintf(format, args...)})
	}
	proc := doc.Procedure
	if proc == nil {
		errorf(procedure.Position{}, "dart run runs procedures; suites run with dart test, which arrives in Phase 1 PR 5")
		return nil, issues
	}
	for _, o := range proc.Outcomes {
		switch {
		case !o.Default:
			errorf(o.Pos, "outcome %q: outcomes other than the default are supported from Phase 1 PR 5", o.Name)
		case len(o.Assert) > 0:
			errorf(o.Pos, "outcome %q: assertions on the default outcome are supported from Phase 1 PR 5", o.Name)
		}
	}
	plan := &Plan{Procedure: proc}
	for _, s := range proc.Steps {
		ps := &PlanStep{Step: s, implicit: true}
		switch {
		case s.Manual != nil:
			errorf(s.Manual.Pos, "step %q: manual steps arrive in Phase 1 PR 7", s.ID)
		case s.Script != nil:
			errorf(s.Script.Pos, "step %q: script steps arrive in Phase 1 PR 6", s.ID)
		case s.Action != nil:
			a, ok := reg.LookupAction(s.Action.Type)
			if !ok {
				errorf(s.Action.TypePos, "action type %s is not available in this build", s.Action.Type)
			}
			ps.Action = a
		}
		if s.Decide != nil {
			errorf(s.Decide.Pos, "step %q: decide: is supported from Phase 1 PR 5", s.ID)
		}
		for _, call := range s.Assert {
			a, ok := reg.LookupAssertion(call.Type)
			if !ok {
				errorf(call.TypePos, "assertion type %s is not available in this build", call.Type)
				continue
			}
			if ps.Action != nil && a.Requires != "" && a.Requires != ps.Action.Observes {
				errorf(call.TypePos, "assertion %s reads the result of a %s action, but step %q runs %s", call.Type, a.Requires, s.ID, ps.Action.Name)
			}
			if ps.Action != nil && contains(ps.Action.ImplicitUnless, call.Type) {
				ps.implicit = false
			}
			ps.Asserts = append(ps.Asserts, a)
		}
		for _, out := range s.Outputs {
			path, err := jsonpath.Parse(out.Path)
			if err != nil {
				errorf(out.Pos, "output %s of step %q: %v", out.Name, s.ID, err)
				continue
			}
			ps.Outputs = append(ps.Outputs, PlanOutput{Name: out.Name, Path: path})
		}
		plan.Steps = append(plan.Steps, ps)
	}
	if len(issues) > 0 {
		return nil, issues
	}
	return plan, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
