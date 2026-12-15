package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/jsonpath"
	"github.com/bgrewell/dart/internal/procedure"
)

// Plan is a procedure compiled for execution: every step's action and
// assertion types are looked up, its output paths parsed, and its
// decision points tied to their outcomes.
type Plan struct {
	Procedure *procedure.Procedure
	// Steps are the main steps.
	Steps []*PlanStep
	// Outcomes are the procedure's outcomes by name; Default is the one
	// reached when the main steps finish.
	Outcomes map[string]*PlanOutcome
	Default  *PlanOutcome
}

// PlanOutcome is an outcome ready to be decided and run.
type PlanOutcome struct {
	Outcome *procedure.Outcome
	// Asserts parallels Outcome.Assert.
	Asserts []*Assertion
	// Then are the steps that run when the outcome is reached.
	Then []*PlanStep
}

// PlanStep is a step ready to run. Its parameters are resolved only when
// it runs, as they can refer to earlier steps' outputs.
type PlanStep struct {
	Step *procedure.Step
	// Call is the action the step runs: its action: block, or, for a
	// script step, a script.run call built from its script: block.
	Call    *procedure.Call
	Action  *Action
	Asserts []*Assertion
	Outputs []PlanOutput
	// Decide are the outcomes the step decides, in the order listed, and
	// Timeout how long the decision may take.
	Decide  []*PlanOutcome
	Timeout time.Duration
	// Outcome is the outcome a then: step belongs to.
	Outcome string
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
// provide, assertions that cannot read the action they would judge, and
// features that arrive in later releases. The issues are reported against
// doc's file.
func Compile(doc *procedure.Document, reg *Registry) (*Plan, procedure.Issues) {
	c := &compiler{doc: doc, reg: reg}
	proc := doc.Procedure
	if proc == nil {
		c.errorf(procedure.Position{}, "this is a suite: run it with dart test")
		return nil, c.issues
	}
	plan := &Plan{Procedure: proc, Outcomes: map[string]*PlanOutcome{}}
	// Outcomes always holds at least the implicit "success"
	for _, o := range proc.Outcomes {
		po := &PlanOutcome{Outcome: o}
		for _, call := range o.Assert {
			po.Asserts = append(po.Asserts, c.assertion(call))
		}
		for _, s := range o.Then {
			ps := c.step(s)
			ps.Outcome = o.Name
			po.Then = append(po.Then, ps)
		}
		plan.Outcomes[o.Name] = po
		if o.Default {
			plan.Default = po
		}
	}
	for _, s := range proc.Steps {
		ps := c.step(s)
		if s.Decide != nil {
			ps.Timeout = proc.DecideTimeout(s)
			for _, name := range s.Decide.Outcomes {
				po := plan.Outcomes[name.Value]
				if po == nil {
					continue // dart validate reports it
				}
				ps.Decide = append(ps.Decide, po)
				for i, a := range po.Asserts {
					c.reads(a, po.Outcome.Assert[i], ps, fmt.Sprintf("outcome %q, decided by step %q,", po.Outcome.Name, s.ID))
				}
			}
		}
		plan.Steps = append(plan.Steps, ps)
	}
	// The default outcome's assertions judge the last main step's action
	if d := plan.Default; d != nil && len(plan.Steps) > 0 {
		last := plan.Steps[len(plan.Steps)-1]
		for i, a := range d.Asserts {
			c.reads(a, d.Outcome.Assert[i], last, fmt.Sprintf("outcome %q, checked after the last step %q,", d.Outcome.Name, last.Step.ID))
		}
	}
	if len(c.issues) > 0 {
		return nil, c.issues
	}
	return plan, nil
}

type compiler struct {
	doc    *procedure.Document
	reg    *Registry
	issues procedure.Issues
}

func (c *compiler) errorf(pos procedure.Position, format string, args ...any) {
	c.issues = append(c.issues, procedure.Issue{File: c.doc.Path, Pos: pos, Severity: procedure.SeverityError, Message: fmt.Sprintf(format, args...)})
}

// assertion looks up an assertion type, or reports it missing and
// returns nil.
func (c *compiler) assertion(call *procedure.Call) *Assertion {
	a, ok := c.reg.LookupAssertion(call.Type)
	if !ok {
		c.errorf(call.TypePos, "assertion type %s is not available in this build", call.Type)
		return nil
	}
	return a
}

// reads reports an assertion that cannot read the result of ps's action.
func (c *compiler) reads(a *Assertion, call *procedure.Call, ps *PlanStep, owner string) {
	if a == nil || ps.Action == nil || a.Requires == "" || a.Requires == ps.Action.Observes {
		return
	}
	c.errorf(call.TypePos, "assertion %s of %s reads the result of a %s action, but step %q runs %s", call.Type, owner, a.Requires, ps.Step.ID, ps.runs())
}

// step compiles a main or then: step.
func (c *compiler) step(s *procedure.Step) *PlanStep {
	ps := &PlanStep{Step: s, implicit: true}
	switch {
	case s.Manual != nil:
		c.errorf(s.Manual.Pos, "step %q: manual steps arrive in Phase 1 PR 7", s.ID)
	case s.Script != nil && s.Script.Playwright != "":
		c.errorf(s.Script.Pos, "step %q: script.playwright arrives in Phase 2, with the browser actions", s.ID)
	case s.Script != nil:
		ps.Call = c.scriptCall(s)
		a, ok := c.reg.LookupAction(ScriptAction)
		if !ok {
			c.errorf(s.Script.Pos, "script steps are not available in this build")
		}
		ps.Action = a
	case s.Action != nil:
		ps.Call = s.Action
		a, ok := c.reg.LookupAction(s.Action.Type)
		if !ok || a.Internal {
			c.errorf(s.Action.TypePos, "action type %s is not available in this build", s.Action.Type)
			a = nil
		}
		ps.Action = a
	}
	for _, call := range s.Assert {
		a := c.assertion(call)
		if a != nil && ps.Action != nil {
			if a.Requires != "" && a.Requires != ps.Action.Observes {
				c.errorf(call.TypePos, "assertion %s reads the result of a %s action, but step %q runs %s", call.Type, a.Requires, s.ID, ps.runs())
			}
			if contains(ps.Action.ImplicitUnless, call.Type) {
				ps.implicit = false
			}
		}
		ps.Asserts = append(ps.Asserts, a)
	}
	for _, out := range s.Outputs {
		path, err := jsonpath.Parse(out.Path)
		if err != nil {
			c.errorf(out.Pos, "output %s of step %q: %v", out.Name, s.ID, err)
			continue
		}
		ps.Outputs = append(ps.Outputs, PlanOutput{Name: out.Name, Path: path})
	}
	return ps
}

// ScriptAction is the internal action that runs script steps.
const ScriptAction = "script.run"

// ScriptCall is the script.run call a script step runs. dir is the
// procedure file's directory, which the script's path is relative to;
// path is the script's path on this host.
func ScriptCall(s *procedure.Step, path string) *procedure.Call {
	sc := s.Script
	params := map[string]any{"run": sc.Run, "path": path, "retries": sc.Retries}
	if sc.Target != "" {
		params["target"] = sc.Target
	}
	if sc.Timeout > 0 {
		params["timeout"] = sc.Timeout.String()
	}
	delay := sc.RetryDelay
	if delay <= 0 {
		delay = procedure.DefaultRetryDelay
	}
	params["retry_delay"] = delay.String()
	if sc.Inputs != nil {
		params["inputs"] = sc.Inputs
	}
	return &procedure.Call{Type: ScriptAction, Params: params, Pos: sc.Pos, TypePos: sc.Pos}
}

// scriptCall builds a script step's call, finding its script beside the
// procedure. The script must be a regular file inside the procedure's
// directory tree, symbolic links resolved.
func (c *compiler) scriptCall(s *procedure.Step) *procedure.Call {
	sc := s.Script
	rel, err := procedure.ScriptPath(sc.Run)
	if err != nil {
		c.errorf(sc.RunPos, "step %q: %v", s.ID, err)
		return ScriptCall(s, "")
	}
	dir, err := filepath.Abs(filepath.Dir(c.doc.Path))
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		c.errorf(sc.RunPos, "step %q: finding the procedure's directory: %v", s.ID, err)
		return ScriptCall(s, "")
	}
	full, err := filepath.EvalSymlinks(filepath.Join(dir, rel))
	if err != nil {
		c.errorf(sc.RunPos, "step %q runs script %s, which does not exist (it is relative to the procedure's directory)", s.ID, sc.Run)
		return ScriptCall(s, "")
	}
	if inside, err := filepath.Rel(dir, full); err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
		c.errorf(sc.RunPos, "step %q: script %s leads outside the procedure's directory through a symbolic link", s.ID, sc.Run)
		return ScriptCall(s, "")
	}
	if info, err := os.Stat(full); err != nil || !info.Mode().IsRegular() {
		c.errorf(sc.RunPos, "step %q runs script %s, which is not a regular file", s.ID, sc.Run)
	}
	return ScriptCall(s, full)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// runs says what the step runs, for messages.
func (ps *PlanStep) runs() string {
	if ps.Action.Name == ScriptAction {
		return "a script"
	}
	return ps.Action.Name
}
