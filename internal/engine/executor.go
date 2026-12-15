package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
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
	runID    string
	files    func(stepID string) FileSink
	started  func(*PlanStep)
	finished func(*StepResult)
	event    func(Event)
}

// ExecutorOption configures an Executor.
type ExecutorOption func(*Executor)

// WithClock sets the clock, for tests.
func WithClock(now func() time.Time) ExecutorOption {
	return func(e *Executor) { e.now = now }
}

// WithRunID sets the run's ID, which is otherwise made up when it starts.
func WithRunID(id string) ExecutorOption {
	return func(e *Executor) { e.runID = id }
}

// WithFiles gives each step somewhere to store the files it produces.
func WithFiles(f func(stepID string) FileSink) ExecutorOption {
	return func(e *Executor) { e.files = f }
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

// OnEvent calls f with each event of the run, in order.
func OnEvent(f func(Event)) ExecutorOption {
	return func(e *Executor) { e.event = f }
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

// NewRunID returns an ID that sorts by time: run-<UTC time>-<random>.
func NewRunID(t time.Time) string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "run-" + t.UTC().Format("20060102T150405Z")
	}
	return "run-" + t.UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:])
}

// Run executes the plan's steps in order. The first step that fails or
// errors ends the run, and the steps after it are skipped. Canceling ctx
// stops the run with status canceled. A panic in a step ends the run with
// status error and is reported as that step's error.
func (e *Executor) Run(ctx context.Context, plan *Plan) *RunResult {
	proc := plan.Procedure
	id := e.runID
	if id == "" {
		id = NewRunID(e.now())
	}
	res := &RunResult{
		RunID:     id,
		Procedure: proc.ID,
		Title:     proc.Title,
		Started:   e.now(),
		Inputs:    e.redactedInputs(),
		Steps:     []*StepResult{},
	}
	e.emit(Event{Type: EventRunStarted, Status: "running"})
	stopped, panicked := false, false
	for _, ps := range plan.Steps {
		if stopped || ctx.Err() != nil {
			sr := &StepResult{ID: ps.Step.ID, Title: ps.Step.Title, Status: StepSkipped}
			res.Steps = append(res.Steps, sr)
			e.emit(Event{Type: EventStepFinished, Step: sr.ID, Status: string(sr.Status)})
			e.notifyFinished(sr)
			continue
		}
		if e.started != nil {
			e.started(ps)
		}
		e.emit(Event{Type: EventStepStarted, Step: ps.Step.ID, Message: e.redactor.String(ps.Step.Title)})
		sr, p := e.runStepSafely(ctx, ps)
		res.Steps = append(res.Steps, sr)
		d := sr.DurationMS
		e.emit(Event{Type: EventStepFinished, Step: sr.ID, Status: string(sr.Status), DurationMS: &d, Message: sr.Error})
		e.notifyFinished(sr)
		if sr.Status != StepPassed {
			stopped = true
		}
		panicked = panicked || p
	}
	res.Ended = e.now()
	res.DurationMS = res.Ended.Sub(res.Started).Milliseconds()
	res.Status = runStatus(ctx, res)
	if res.Status == RunPassed {
		if o := proc.DefaultOutcome(); o != nil {
			res.Outcome = o.Name
		}
	}
	switch {
	case res.Status == RunCanceled:
		res.Error = "the run was canceled"
	case panicked:
		res.Error = "the run stopped on an internal error"
		res.Interrupted = true
	}
	d := res.DurationMS
	e.emit(Event{Type: EventRunFinished, Status: string(res.Status), DurationMS: &d, Message: res.Error})
	return res
}

func (e *Executor) emit(ev Event) {
	if e.event != nil {
		e.event(ev)
	}
}

// runStepSafely runs a step, turning a panic into a step error.
func (e *Executor) runStepSafely(ctx context.Context, ps *PlanStep) (sr *StepResult, panicked bool) {
	start := e.now()
	defer func() {
		if p := recover(); p != nil {
			sr = &StepResult{ID: ps.Step.ID, Title: ps.Step.Title, Status: StepError,
				Error:      e.redactor.String(fmt.Sprintf("internal error: %v", p)),
				DurationMS: e.now().Sub(start).Milliseconds()}
			panicked = true
		}
	}()
	return e.runStep(ctx, ps), false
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
		e.stepError(sr, ar, fmt.Errorf("resolving the action's parameters: %w", err))
		e.emitAction(ps, ar)
		return sr
	}
	step := StepContext{StepID: ps.Step.ID}
	if ps.Step.Capture != nil {
		patterns, err := e.capturePatterns(ps.Step.Capture.Files)
		if err != nil {
			e.stepError(sr, ar, fmt.Errorf("resolving capture.files: %w", err))
			e.emitAction(ps, ar)
			return sr
		}
		step.Capture = patterns
	}
	if e.files != nil {
		step.Files = e.files(ps.Step.ID)
	}
	actionStart := e.now()
	obs, err := ps.Action.Run(ctx, step, params)
	ar.DurationMS = e.now().Sub(actionStart).Milliseconds()
	ar.Observation = obs.redacted(e.redactor)
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("canceled: %w", err)
		}
		e.stepError(sr, ar, err)
		e.emitAction(ps, ar)
		return sr
	}
	ar.Status = StepPassed
	e.emitAction(ps, ar)

	sr.Status = StepPassed
	if ps.implicit && ps.Action.Implicit != nil {
		r := e.assertionResult(-1, ps.Action.ImplicitType, ps.Action.Implicit(obs))
		r.Implicit = true
		sr.Assertions = append(sr.Assertions, r)
		e.emitAssertion(ps, r)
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
		e.emitAssertion(ps, r)
		switch {
		case r.Status == StepError:
			sr.Status = StepError
		case r.Status == StepFailed && sr.Status == StepPassed:
			sr.Status = StepFailed
		}
	}
	if obs != nil && obs.CaptureMissed != "" {
		r := &AssertionResult{Index: -1, Type: CaptureCheck, Status: StepFailed,
			Expected: "every capture.files pattern matches a file", Actual: "no match",
			Message: e.redactor.String(obs.CaptureMissed)}
		sr.Assertions = append(sr.Assertions, r)
		e.emitAssertion(ps, r)
		if sr.Status == StepPassed {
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
		for _, o := range ps.Outputs {
			ev := Event{Type: EventOutputExtracted, Step: ps.Step.ID, Output: o.Name}
			if data, err := json.Marshal(redacted[o.Name]); err == nil && len(data) <= maxEventValue {
				ev.Value, ev.HasValue = redacted[o.Name], true
			}
			e.emit(ev)
		}
	}
	return sr
}

// capturePatterns resolves the references in a step's capture.files
// patterns.
func (e *Executor) capturePatterns(files []string) ([]string, error) {
	out := make([]string, 0, len(files))
	for _, f := range files {
		v, err := e.resolver.Resolve(f)
		if err != nil {
			return nil, err
		}
		out = append(out, text(v))
	}
	return out, nil
}

// CaptureCheck is the assertion type a step's capture.files check is
// reported as when a pattern matches nothing.
const CaptureCheck = "capture.files"

func anyMap(m map[string]any) any { return m }

func (e *Executor) emitAction(ps *PlanStep, ar *ActionResult) {
	d := ar.DurationMS
	e.emit(Event{Type: EventActionCompleted, Step: ps.Step.ID, Action: ar.Type, Status: string(ar.Status), DurationMS: &d, Message: ar.Error})
}

func (e *Executor) emitAssertion(ps *PlanStep, r *AssertionResult) {
	i := r.Index
	msg := r.Message
	if r.Status == StepFailed && msg == "" {
		msg = fmt.Sprintf("expected %s, got %s", r.Expected, r.Actual)
	}
	e.emit(Event{Type: EventAssertionCompleted, Step: ps.Step.ID, Assertion: r.Type, Index: &i, Implicit: r.Implicit, Status: string(r.Status), Message: msg})
}

func (e *Executor) stepError(sr *StepResult, ar *ActionResult, err error) {
	msg := e.redactor.String(err.Error())
	ar.Status = StepError
	ar.Error = msg
	sr.Status = StepError
	sr.Error = msg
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
