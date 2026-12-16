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
	// Sessions are the sessions the run can open, by name: the declared
	// ones and, unless the procedure declares it, the default HTTP
	// session.
	Sessions map[string]*PlanSession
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
	// From is the view of the result Path reads; empty for the action's
	// JSON document.
	From string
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
	plan := &Plan{Procedure: proc, Outcomes: map[string]*PlanOutcome{}, Sessions: c.sessions(proc)}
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
			}
		}
		plan.Steps = append(plan.Steps, ps)
	}
	// Assertions must read the result they judge; dart validate runs the
	// same check
	c.issues = append(c.issues, procedure.ReadIssues(doc.Path, proc, reg)...)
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

// sessions looks up the kinds of the procedure's sessions, and adds the
// default HTTP session when the procedure does not declare it.
func (c *compiler) sessions(proc *procedure.Procedure) map[string]*PlanSession {
	out := map[string]*PlanSession{}
	for _, s := range proc.Sessions {
		k, ok := c.reg.LookupSessionKind(s.Type)
		if !ok {
			c.errorf(s.TypePos, "session %q: session type %s is not available in this build", s.Name, s.Type)
			continue
		}
		out[s.Name] = &PlanSession{Name: s.Name, Kind: k, Params: s.Params}
	}
	for name, typ := range procedure.DefaultSessions {
		if _, declared := out[name]; declared || proc.Session(name) != nil {
			continue
		}
		if k, ok := c.reg.LookupSessionKind(typ); ok {
			out[name] = &PlanSession{Name: name, Kind: k, Params: map[string]any{}}
		}
	}
	return out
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

// step compiles a main or then: step.
func (c *compiler) step(s *procedure.Step) *PlanStep {
	ps := &PlanStep{Step: s, implicit: true}
	switch {
	case s.Manual != nil:
		ps.Call = ManualCall(s)
		a, ok := c.reg.LookupAction(ManualAction)
		if !ok {
			c.errorf(s.Manual.Pos, "manual steps are not available in this build")
		}
		ps.Action = a
	case s.Script != nil && s.Script.Playwright != "":
		a, ok := c.reg.LookupAction(PlaywrightAction)
		if !ok {
			c.errorf(s.Script.Pos, "playwright scripts are not available in this build")
			ps.Call = PlaywrightCall(s, "")
		} else {
			ps.Call = c.playwrightCall(s)
		}
		ps.Action = a
	case s.Script != nil:
		ps.Call = c.scriptCall(s)
		a, ok := c.reg.LookupAction(ScriptAction)
		if !ok {
			c.errorf(s.Script.Pos, "script steps are not available in this build")
		}
		ps.Action = a
	case s.Checkpoint != nil:
		ps.Call = CheckpointCall(s)
		a, ok := c.reg.LookupAction(CheckpointAction)
		if !ok {
			c.errorf(s.Checkpoint.Pos, "checkpoint steps are not available in this build")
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
		ps.Outputs = append(ps.Outputs, PlanOutput{Name: out.Name, Path: path, From: out.From})
	}
	return ps
}

// ManualAction is the internal action that asks for a manual step's
// confirmation.
const ManualAction = "manual.confirm"

// ManualCall is the manual.confirm call a manual step runs. Its text can
// hold references, resolved like any parameter.
func ManualCall(s *procedure.Step) *procedure.Call {
	m := s.Manual
	params := map[string]any{"title": s.Title, "instructions": m.Instructions}
	if m.Confirm != "" {
		params["confirm"] = m.Confirm
	}
	if m.Timeout > 0 {
		params["timeout"] = m.Timeout.String()
	}
	if len(m.Evidence) > 0 {
		var ev []any
		for _, e := range m.Evidence {
			ev = append(ev, map[string]any{"type": e.Type, "required": e.Required})
		}
		params["evidence"] = ev
	}
	if len(m.Answers) > 0 {
		var answers []any
		for _, a := range m.Answers {
			answers = append(answers, map[string]any{"answer": a.Answer, "outcome": a.Outcome.Value})
		}
		params["answers"] = answers
	}
	return &procedure.Call{Type: ManualAction, Params: params, Pos: m.Pos, TypePos: m.Pos}
}

// ScriptAction is the internal action that runs script steps.
const ScriptAction = "script.run"

// PlaywrightAction is the internal action that runs playwright: script
// steps, in their browser session.
const PlaywrightAction = "script.playwright"

// PlaywrightCall is the script.playwright call a playwright: script step
// runs; path is the script's file on this host. Its session is the
// script's, or the default browser session.
func PlaywrightCall(s *procedure.Step, path string) *procedure.Call {
	sc := s.Script
	session := sc.Session
	if session == "" {
		session = procedure.DefaultBrowserSession
	}
	_, export, _ := strings.Cut(sc.Playwright, "#")
	params := map[string]any{"playwright": sc.Playwright, "path": path, "export": export, procedure.SessionParam: session, "retries": sc.Retries}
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
	return &procedure.Call{Type: PlaywrightAction, Params: params, Pos: sc.Pos, TypePos: sc.Pos}
}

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
	return ScriptCall(s, c.scriptFile(s, s.Script.Run, s.Script.RunPos))
}

// playwrightCall builds a playwright: script step's call, finding its
// file, the part of the playwright: value before #, as scriptCall does.
func (c *compiler) playwrightCall(s *procedure.Step) *procedure.Call {
	name, _, _ := strings.Cut(s.Script.Playwright, "#")
	return PlaywrightCall(s, c.scriptFile(s, name, s.Script.PlaywrightPos))
}

// scriptFile finds a script step's file, name, beside the procedure, or
// reports why it cannot and returns "".
func (c *compiler) scriptFile(s *procedure.Step, name string, pos procedure.Position) string {
	rel, err := procedure.ScriptPath(name)
	if err != nil {
		c.errorf(pos, "step %q: %v", s.ID, err)
		return ""
	}
	dir, err := filepath.Abs(filepath.Dir(c.doc.Path))
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		c.errorf(pos, "step %q: finding the procedure's directory: %v", s.ID, err)
		return ""
	}
	full, err := filepath.EvalSymlinks(filepath.Join(dir, rel))
	if err != nil {
		c.errorf(pos, "step %q runs script %s, which does not exist (it is relative to the procedure's directory)", s.ID, name)
		return ""
	}
	if inside, err := filepath.Rel(dir, full); err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
		c.errorf(pos, "step %q: script %s leads outside the procedure's directory through a symbolic link", s.ID, name)
		return ""
	}
	if info, err := os.Stat(full); err != nil || !info.Mode().IsRegular() {
		c.errorf(pos, "step %q runs script %s, which is not a regular file", s.ID, name)
	}
	return full
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
