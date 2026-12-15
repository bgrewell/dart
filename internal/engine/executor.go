package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// Executor runs plans. The zero value is not usable; build one with
// NewExecutor.
type Executor struct {
	resolver *Resolver
	redactor *Redactor
	now      func() time.Time
	started  func(*PlanStep)
	finished func(*StepResult)
}

// ExecutorOption configures an Executor.
type ExecutorOption func(*Executor)

// WithClock sets the clock, for tests.
func WithClock(now func() time.Time) ExecutorOption {
	return func(e *Executor) { e.now = now }
}

// OnStepStarted calls f as each step starts.
func OnStepStarted(f func(*PlanStep)) ExecutorOption {
	return func(e *Executor) { e.started = f }
}

// OnStepFinished calls f with each step's result, redacted, as the step
// ends, skipped steps included.
func OnStepFinished(f func(*StepResult)) ExecutorOption {
	return func(e *Executor) { e.finished = f }
}

// NewExecutor returns an executor that resolves references with resolver
// and redacts everything it reports with redactor.
func NewExecutor(resolver *Resolver, redactor *Redactor, opts ...ExecutorOption) *Executor {
	e := &Executor{resolver: resolver, redactor: redactor, now: time.Now}
	for _, opt := range opts {
		opt(e)
	}
	if resolver.Redactor == nil {
		resolver.Redactor = redactor
	}
	return e
}

// Run executes the plan's steps in order. The first step that fails or
// errors ends the run, and the steps after it are skipped. Canceling ctx
// stops the run with status canceled.
func (e *Executor) Run(ctx context.Context, plan *Plan) *RunResult {
	proc := plan.Procedure
	res := &RunResult{
		RunID:     newRunID(e.now()),
		Procedure: proc.ID,
		Title:     proc.Title,
		Started:   e.now(),
		Inputs:    e.redactedInputs(),
		Steps:     []*StepResult{},
	}
	stopped := false
	for _, ps := range plan.Steps {
		if stopped || ctx.Err() != nil {
			sr := &StepResult{ID: ps.Step.ID, Title: ps.Step.Title, Status: StepSkipped}
			res.Steps = append(res.Steps, sr)
			e.notifyFinished(sr)
			continue
		}
		if e.started != nil {
			e.started(ps)
		}
		sr := e.runStep(ctx, ps)
		res.Steps = append(res.Steps, sr)
		e.notifyFinished(sr)
		if sr.Status != StepPassed {
			stopped = true
		}
	}
	res.Ended = e.now()
	res.DurationMS = res.Ended.Sub(res.Started).Milliseconds()
	res.Status = runStatus(ctx, res)
	if res.Status == RunPassed {
		if o := proc.DefaultOutcome(); o != nil {
			res.Outcome = o.Name
		}
	}
	if res.Status == RunCanceled {
		res.Error = "the run was canceled"
	}
	return res
}

func (e *Executor) notifyFinished(sr *StepResult) {
	if e.finished != nil {
		e.finished(sr)
	}
}

// runStatus derives the run status from its steps: canceled, then error,
// then failed, else passed.
func runStatus(ctx context.Context, res *RunResult) RunStatus {
	if ctx.Err() != nil {
		return RunCanceled
	}
	status := RunPassed
	for _, s := range res.Steps {
		switch s.Status {
		case StepError:
			return RunError
		case StepFailed:
			status = RunFailed
		}
	}
	return status
}

// runStep runs one step: its action, its assertions, then its outputs.
func (e *Executor) runStep(ctx context.Context, ps *PlanStep) *StepResult {
	start := e.now()
	sr := &StepResult{ID: ps.Step.ID, Title: ps.Step.Title}
	defer func() { sr.DurationMS = e.now().Sub(start).Milliseconds() }()

	call := ps.Step.Action
	ar := &ActionResult{Type: call.Type}
	sr.Action = ar
	params, err := e.resolver.ResolveParams(call.Params)
	if err != nil {
		return e.stepError(sr, ar, fmt.Errorf("resolving the action's parameters: %w", err))
	}
	actionStart := e.now()
	obs, err := ps.Action.Run(ctx, params)
	ar.DurationMS = e.now().Sub(actionStart).Milliseconds()
	ar.Observation = obs.redacted(e.redactor)
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("canceled: %w", err)
		}
		return e.stepError(sr, ar, err)
	}
	ar.Status = StepPassed

	sr.Status = StepPassed
	if ps.implicit && ps.Action.Implicit != nil {
		r := e.assertionResult(-1, ps.Action.ImplicitType, ps.Action.Implicit(obs))
		r.Implicit = true
		sr.Assertions = append(sr.Assertions, r)
		if r.Status != StepPassed {
			sr.Status = StepFailed
		}
	}
	for i, call := range ps.Step.Assert {
		var v Verdict
		params, err := e.resolver.ResolveParams(call.Params)
		if err != nil {
			v = Verdict{Err: fmt.Errorf("resolving parameters: %w", err)}
		} else {
			v = ps.Asserts[i].Eval(obs, params)
		}
		r := e.assertionResult(i, call.Type, v)
		sr.Assertions = append(sr.Assertions, r)
		switch {
		case r.Status == StepError:
			sr.Status = StepError
		case r.Status == StepFailed && sr.Status == StepPassed:
			sr.Status = StepFailed
		}
	}
	if sr.Status != StepPassed {
		return sr
	}
	outputs, err := extractOutputs(ps, obs)
	if err != nil {
		sr.Status = StepError
		sr.Error = e.redactor.String(err.Error())
		return sr
	}
	if len(outputs) > 0 {
		e.resolver.SetOutputs(ps.Step.ID, outputs)
		redacted, _ := e.redactor.Value(anyMap(outputs)).(map[string]any)
		sr.Outputs = redacted
	}
	return sr
}

func anyMap(m map[string]any) any { return m }

func (e *Executor) stepError(sr *StepResult, ar *ActionResult, err error) *StepResult {
	msg := e.redactor.String(err.Error())
	ar.Status = StepError
	ar.Error = msg
	sr.Status = StepError
	sr.Error = msg
	return sr
}

// assertionResult records a verdict, redacted.
func (e *Executor) assertionResult(index int, typ string, v Verdict) *AssertionResult {
	r := &AssertionResult{
		Index:    index,
		Type:     typ,
		Expected: e.redactor.String(v.Expected),
		Actual:   e.redactor.String(v.Actual),
		Message:  e.redactor.String(v.Message),
	}
	switch {
	case v.Err != nil:
		r.Status = StepError
		r.Message = e.redactor.String(v.Err.Error())
	case v.Passed:
		r.Status = StepPassed
	default:
		r.Status = StepFailed
	}
	return r
}

// extractOutputs reads a step's outputs from its action's JSON document.
// Each path must match exactly one value.
func extractOutputs(ps *PlanStep, obs *Observation) (map[string]any, error) {
	if len(ps.Outputs) == 0 {
		return nil, nil
	}
	out := map[string]any{}
	var errs []error
	for _, o := range ps.Outputs {
		if obs == nil || !obs.HasDocument {
			errs = append(errs, fmt.Errorf("output %s: %s produced no JSON document to read %s from", o.Name, ps.Action.Name, o.Path))
			continue
		}
		matches := o.Path.Select(obs.Document)
		switch len(matches) {
		case 0:
			errs = append(errs, fmt.Errorf("output %s: %s matched nothing in the document", o.Name, o.Path))
		case 1:
			out[o.Name] = matches[0]
		default:
			errs = append(errs, fmt.Errorf("output %s matched %d values; an output needs exactly one", o.Name, len(matches)))
		}
	}
	return out, errors.Join(errs...)
}

func (e *Executor) redactedInputs() map[string]any {
	out := map[string]any{}
	for k, v := range e.resolver.Inputs {
		out[k] = e.redactor.Value(v)
	}
	return out
}

// newRunID returns an ID that sorts by time: run-<UTC time>-<random>.
func newRunID(t time.Time) string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "run-" + t.UTC().Format("20060102T150405Z")
	}
	return "run-" + t.UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:])
}
