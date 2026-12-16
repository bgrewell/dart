package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/bgrewell/dart/internal/procedure"
)

// Executor runs plans. The zero value is not usable; build one with
// NewExecutor.
type Executor struct {
	resolver *Resolver
	redactor *Redactor
	now      func() time.Time
	sleep    func(context.Context, time.Duration) error
	runID    string
	logs     func(stepID string) LogSink
	files    func(stepID string) FileSink
	api      func(stepID string) APISink
	evidence func(stepID string) EvidenceSink
	started  func(*PlanStep)
	finished func(*StepResult)
	event    func(Event)
	// env is the environment the run executes against; nil for none.
	env Environment
	// sessions are the run's sessions, while it runs.
	sessions *sessionSet
	// saveCheckpoint saves the run's state at a checkpoint; nil saves
	// nothing.
	saveCheckpoint func(*CheckpointState) error
	// resume is the checkpoint the run resumes from; nil runs from the
	// first step.
	resume *Resume
}

// Resume is where a run resumes: after the checkpoint step at Index of
// the main steps, with the outputs the run it resumes from saved there.
type Resume struct {
	From  ResumedFrom
	Index int
	// Outputs are the earlier steps' outputs, by step.
	Outputs map[string]map[string]any
	// Observation is the checkpoint step's, for the default outcome's
	// final check when the checkpoint is the last main step.
	Observation *Observation
}

// WithResume makes the run resume after a checkpoint: the main steps up
// to and including it are recorded as resumed, not run, and their
// outputs are the ones given. The environment must have restored the
// checkpoint's snapshots.
func WithResume(r *Resume) ExecutorOption {
	return func(e *Executor) { e.resume = r }
}

// ExecutorOption configures an Executor.
type ExecutorOption func(*Executor)

// WithClock sets the clock, for tests.
func WithClock(now func() time.Time) ExecutorOption {
	return func(e *Executor) { e.now = now }
}

// WithSleep sets how a polling decision point waits between rounds, for
// tests.
func WithSleep(sleep func(context.Context, time.Duration) error) ExecutorOption {
	return func(e *Executor) { e.sleep = sleep }
}

// WithRunID sets the run's ID, which is otherwise made up when it starts.
func WithRunID(id string) ExecutorOption {
	return func(e *Executor) { e.runID = id }
}

// WithLogs gives each step somewhere to store its logs.
func WithLogs(f func(stepID string) LogSink) ExecutorOption {
	return func(e *Executor) { e.logs = f }
}

// WithFiles gives each step somewhere to store the files it produces.
func WithFiles(f func(stepID string) FileSink) ExecutorOption {
	return func(e *Executor) { e.files = f }
}

// WithAPI gives each step somewhere to store the HTTP exchanges it makes.
func WithAPI(f func(stepID string) APISink) ExecutorOption {
	return func(e *Executor) { e.api = f }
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

// WithEnvironment sets the environment the run executes against: set up
// after the run starts, before its first step, and cleaned up after its
// last, however it ends. A setup that fails skips every step and ends the
// run with status error, or canceled.
func WithEnvironment(env Environment) ExecutorOption {
	return func(e *Executor) { e.env = env }
}

// OnEvent calls f with each event of the run, in order.
func OnEvent(f func(Event)) ExecutorOption {
	return func(e *Executor) { e.event = f }
}

// NewExecutor returns an executor that resolves references with resolver
// and redacts everything it reports with redactor.
func NewExecutor(resolver *Resolver, redactor *Redactor, opts ...ExecutorOption) *Executor {
	e := &Executor{resolver: resolver, redactor: redactor, now: time.Now, sleep: sleepContext}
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

// Run executes the plan. The main steps run in order; the first that
// fails, errors or cannot be classified ends them, and the steps after it
// are skipped. A decision point that reaches an outcome ends the main
// steps too: the outcome's then: steps run, under the same rule, and the
// run ends with that outcome. When the main steps all pass, the default
// outcome's assertions run once, as the final check, against the last
// step's observation, and the run ends with the default outcome.
// Canceling ctx stops the run with status canceled. A panic in a step
// ends the run with status error and is reported as that step's error.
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
	var (
		stopped, panicked bool
		reached           *PlanOutcome
		last              *Observation
		setupFailed       bool
	)
	if e.env != nil {
		res.Environment = &EnvironmentResult{ID: e.env.ID(), CleanupMode: e.env.CleanupMode()}
		// Whatever was set up is cleaned up, even if the run panics
		defer func() {
			if res.Environment.Cleanup == nil {
				res.Environment.Cleanup = CleanupEnvironment(e.env, e.redactor, e.emit)
			}
		}()
		res.Environment.Setup = SetupEnvironment(ctx, e.env, e.redactor, e.emit)
		setupFailed = res.Environment.Setup.Status != EnvPassed
		stopped = setupFailed
	}
	// Sessions close after the steps and before the environment is
	// cleaned up; this deferred close, registered after the
	// environment's, runs first when the run panics
	e.sessions = newSessionSet(plan.Sessions, e.resolver, e.redactor, e.emit)
	defer func() {
		if res.Sessions == nil {
			res.Sessions = e.closeSessions()
		}
	}()
	run := func(ps *PlanStep) *StepResult {
		if stopped || ctx.Err() != nil {
			e.skip(res, ps)
			return nil
		}
		sr, obs, p := e.runStepSafely(ctx, ps)
		if !p && sr.Status == StepPassed && ps.Step.Checkpoint != nil {
			e.save(plan, ps, sr)
		}
		if !p {
			e.stepEvidence(ctx, ps, sr, obs)
		}
		e.finish(res, sr)
		panicked = panicked || p
		if sr.Status != StepPassed {
			stopped = true
		}
		last = obs
		return sr
	}
	main := plan.Steps
	if r := e.resume; r != nil {
		res.ResumedFrom = &r.From
		main = plan.Steps[r.Index+1:]
		for _, ps := range plan.Steps[:r.Index+1] {
			e.resolver.SetOutputs(ps.Step.ID, r.Outputs[ps.Step.ID])
			e.resumed(res, ps, stopped)
		}
		last = r.Observation
	}
	for _, ps := range main {
		sr := run(ps)
		if sr == nil {
			continue
		}
		switch d := sr.Decision; {
		case d == nil:
		case sr.Status == StepPassed && d.Result == DecisionOutcome:
			reached = plan.Outcomes[d.Outcome]
			res.Decision = &RunDecision{Result: DecisionOutcome, Step: sr.ID, Outcome: d.Outcome}
			stopped = true
		case d.Result == DecisionUnclassified || d.Result == DecisionAmbiguous || d.Result == DecisionError:
			res.Decision = &RunDecision{Result: d.Result, Step: sr.ID, Message: sr.Error}
		}
	}
	switch {
	case reached != nil:
		res.Outcome = reached.Outcome.Name
		stopped = false
		for _, ps := range reached.Then {
			run(ps)
		}
	case !stopped && ctx.Err() == nil && plan.Default != nil:
		res.Outcome = plan.Default.Outcome.Name
		res.Decision = &RunDecision{Result: DecisionCompleted, Outcome: res.Outcome}
		res.Assertions = e.finalCheck(ctx, plan.Default, last)
		e.emit(Event{Type: EventOutcomeReached, Outcome: res.Outcome})
	}
	res.Sessions = e.closeSessions()
	if e.env != nil {
		res.Environment.Cleanup = CleanupEnvironment(e.env, e.redactor, e.emit)
	}
	res.Ended = e.now()
	res.DurationMS = res.Ended.Sub(res.Started).Milliseconds()
	res.Status = runStatus(ctx, res)
	if setupFailed && res.Status != RunCanceled {
		res.Status = RunError
	}
	switch {
	case res.Status == RunCanceled:
		res.Error = "the run was canceled"
	case setupFailed:
		res.Error = "environment setup failed: " + res.Environment.Setup.Error
	case panicked:
		res.Error = "the run stopped on an internal error"
		res.Interrupted = true
	case res.Decision != nil && res.Decision.Message != "":
		res.Error = res.Decision.Message
	case res.Status == RunIncomplete:
		for _, sr := range res.Steps {
			if sr.Status == StepBlocked {
				res.Error = fmt.Sprintf("step %q is blocked: %s", sr.ID, sr.Error)
				break
			}
		}
	}
	d := res.DurationMS
	e.emit(Event{Type: EventRunFinished, Status: string(res.Status), DurationMS: &d, Message: res.Error, Outcome: res.Outcome})
	return res
}

// closeSessions closes the run's sessions and returns those it opened, or
// an empty list when it opened none.
func (e *Executor) closeSessions() []*SessionResult {
	opened := e.sessions.closeAll()
	if len(opened) == 0 {
		return []*SessionResult{}
	}
	return opened
}

// skip records a step that does not run.
func (e *Executor) skip(res *RunResult, ps *PlanStep) {
	sr := &StepResult{ID: ps.Step.ID, Title: ps.Step.Title, Outcome: ps.Outcome, Status: StepSkipped}
	res.Steps = append(res.Steps, sr)
	e.emit(Event{Type: EventStepFinished, Step: sr.ID, Status: string(sr.Status), Outcome: sr.Outcome})
	e.notifyFinished(sr)
}

// resumed records a step before the checkpoint a run resumes from:
// skipped, when the environment could not be set up, as every step is.
func (e *Executor) resumed(res *RunResult, ps *PlanStep, skipped bool) {
	if skipped {
		e.skip(res, ps)
		return
	}
	// Its outputs are the run's it resumed from, as the checkpoint saved
	// them, redacted
	sr := &StepResult{ID: ps.Step.ID, Title: ps.Step.Title, Status: StepResumed, Outputs: e.resume.Outputs[ps.Step.ID]}
	res.Steps = append(res.Steps, sr)
	e.emit(Event{Type: EventStepFinished, Step: sr.ID, Status: string(sr.Status)})
	e.notifyFinished(sr)
}

// save saves the run's state at the checkpoint step ps, whose snapshots
// are taken; a state that cannot be saved is the step's error, as a
// later run could not resume from it.
func (e *Executor) save(plan *Plan, ps *PlanStep, sr *StepResult) {
	if e.saveCheckpoint == nil {
		return
	}
	index := -1
	for i, p := range plan.Steps {
		if p == ps {
			index = i
		}
	}
	nodes := make([]string, 0, len(ps.Step.Checkpoint.Nodes))
	for _, n := range ps.Step.Checkpoint.Nodes {
		nodes = append(nodes, n.Value)
	}
	st, err := e.checkpointState(plan, index, nodes)
	if err == nil {
		err = e.saveCheckpoint(st)
	}
	if err != nil {
		sr.Status = StepError
		sr.Error = e.redactor.String(fmt.Sprintf("the snapshots are taken, but the checkpoint's state could not be saved: %v", err))
	}
}

// finish records a step that ran.
func (e *Executor) finish(res *RunResult, sr *StepResult) {
	res.Steps = append(res.Steps, sr)
	d := sr.DurationMS
	e.emit(Event{Type: EventStepFinished, Step: sr.ID, Status: string(sr.Status), DurationMS: &d, Message: sr.Error, Outcome: sr.Outcome})
	e.notifyFinished(sr)
}

// finalCheck runs the default outcome's assertions against the last main
// step's observation.
func (e *Executor) finalCheck(ctx context.Context, po *PlanOutcome, obs *Observation) []*AssertionResult {
	set := e.evalSet(ctx, "", true, po.Outcome.Name, po.Outcome.Assert, po.Asserts, nil, obs)
	for _, r := range set.Assertions {
		e.emitAssertion("", r)
	}
	return set.Assertions
}

func (e *Executor) emit(ev Event) {
	if e.event != nil {
		e.event(ev)
	}
}

// runStepSafely runs a step, turning a panic into a step error.
func (e *Executor) runStepSafely(ctx context.Context, ps *PlanStep) (sr *StepResult, obs *Observation, panicked bool) {
	start := e.now()
	defer func() {
		if p := recover(); p != nil {
			sr = &StepResult{ID: ps.Step.ID, Title: ps.Step.Title, Outcome: ps.Outcome, Status: StepError,
				Error:      e.redactor.String(fmt.Sprintf("internal error: %v", p)),
				DurationMS: e.now().Sub(start).Milliseconds()}
			obs, panicked = nil, true
		}
	}()
	if e.started != nil {
		e.started(ps)
	}
	e.emit(Event{Type: EventStepStarted, Step: ps.Step.ID, Message: e.redactor.String(ps.Step.Title), Outcome: ps.Outcome})
	sr, obs = e.runStep(ctx, ps)
	return sr, obs, false
}

func (e *Executor) notifyFinished(sr *StepResult) {
	if e.finished != nil {
		e.finished(sr)
	}
}

// runStatus derives the run status: canceled, then error, then
// incomplete (a blocked manual step), then unclassified, then failed,
// else passed. The default outcome's final
// check counts like a step's assertions.
func runStatus(ctx context.Context, res *RunResult) RunStatus {
	if ctx.Err() != nil {
		return RunCanceled
	}
	status := RunPassed
	worse := func(s RunStatus) {
		rank := map[RunStatus]int{RunPassed: 0, RunFailed: 1, RunUnclassified: 2, RunIncomplete: 3, RunError: 4}
		if rank[s] > rank[status] {
			status = s
		}
	}
	for _, s := range res.Steps {
		switch s.Status {
		case StepError:
			worse(RunError)
		case StepUnclassified:
			worse(RunUnclassified)
		case StepBlocked:
			worse(RunIncomplete)
		case StepFailed:
			worse(RunFailed)
		}
	}
	for _, a := range res.Assertions {
		switch a.Status {
		case StepError:
			worse(RunError)
		case StepFailed:
			worse(RunFailed)
		}
	}
	return status
}

// runStep runs one step: its action, its assertions or decision, then
// its outputs. It returns the action's observation, for the default
// outcome's final check.
func (e *Executor) runStep(ctx context.Context, ps *PlanStep) (*StepResult, *Observation) {
	start := e.now()
	sr := &StepResult{ID: ps.Step.ID, Title: ps.Step.Title, Outcome: ps.Outcome}
	defer func() { sr.DurationMS = e.now().Sub(start).Milliseconds() }()

	call := ps.Call
	ar := &ActionResult{Type: call.Type}
	sr.Action = ar
	params, err := e.resolver.ResolveParams(call.Params)
	if err != nil {
		e.stepError(sr, ar, fmt.Errorf("resolving the action's parameters: %w", err))
		e.emitAction(ps, ar)
		return sr, nil
	}
	if m := ps.Step.Manual; m != nil {
		sr.Mutates, sr.Destructive = m.Mutates, m.Destructive
	}
	step := StepContext{RunID: e.runID, StepID: ps.Step.ID, Attempt: e.attemptEvent(ps),
		Sensitive: func(s string) bool { return s != "" && e.redactor.String(s) != s }}
	if sessions := e.sessions; sessions != nil {
		step.Session = func(ctx context.Context, name string) (Session, error) {
			return sessions.get(ctx, ps.Step.ID, name)
		}
	}
	if ps.Step.Capture != nil {
		patterns, err := e.capturePatterns(ps.Step.Capture.Files)
		if err != nil {
			e.stepError(sr, ar, fmt.Errorf("resolving capture.files: %w", err))
			e.emitAction(ps, ar)
			return sr, nil
		}
		step.Capture = patterns
	}
	if e.files != nil {
		step.Files = e.files(ps.Step.ID)
	}
	if e.logs != nil {
		step.Logs = e.logs(ps.Step.ID)
	}
	if e.api != nil {
		step.API = e.api(ps.Step.ID)
	}
	actionStart := e.now()
	obs, err := ps.Action.Run(ctx, step, params)
	ar.DurationMS = e.now().Sub(actionStart).Milliseconds()
	ar.Observation = obs.redacted(e.redactor)
	if o := ar.Observation; o != nil && o.Script != nil {
		sr.Attempts = o.Script.Attempts
	}
	if o := ar.Observation; o != nil {
		for _, w := range o.Warnings {
			e.warn(ps.Step.ID, w)
		}
	}
	var blocked *BlockedError
	if errors.As(err, &blocked) {
		msg := e.redactor.String(blocked.Reason)
		ar.Status, ar.Error = StepBlocked, msg
		sr.Status, sr.Error = StepBlocked, msg
		e.emitAction(ps, ar)
		e.emit(Event{Type: EventManualBlocked, Step: ps.Step.ID, Status: string(StepBlocked), Message: msg})
		return sr, obs
	}
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("canceled: %w", err)
		}
		e.stepError(sr, ar, err)
		e.emitAction(ps, ar)
		return sr, obs
	}
	ar.Status = StepPassed
	e.emitAction(ps, ar)
	if c := ar.Observation.Confirmation; c != nil {
		sr.Confirmation = c
		e.emit(Event{Type: EventManualConfirmed, Step: ps.Step.ID, Message: fmt.Sprintf("answered %s by %s (%s)", c.Answer, c.Operator, c.ConfirmedBy), Value: c, HasValue: true})
	}

	var outputs map[string]any
	var outputsErr error
	if obs != nil && obs.Claim != "" {
		if err := ps.checkClaim(obs.Claim); err != nil {
			sr.Status = StepError
			sr.Error = e.redactor.String(err.Error())
			return sr, obs
		}
	}
	// A manual step decides only through an answer mapped to an
	// outcome; otherwise its own assertions judge the answer
	if len(ps.Decide) > 0 && (ps.Step.Manual == nil || obs.Claim != "") {
		// The outcomes a step decides can read its outputs, so they are
		// extracted first. An outcome's observation may not hold them:
		// failing to extract them is an error only on the happy path.
		outputs, outputsErr = extractOutputs(ps, obs)
		if outputsErr == nil && len(outputs) > 0 {
			e.resolver.SetOutputs(ps.Step.ID, outputs)
		}
		e.decide(ctx, ps, sr, obs)
		if sr.Decision.Result == DecisionOutcome {
			outputsErr = nil
		}
	} else {
		set := e.evalSet(ctx, ps.Step.ID, true, SetHappyPath, ps.Step.Assert, ps.Asserts, ps.implicitCheck(), obs)
		sr.Assertions = set.Assertions
		for _, r := range set.Assertions {
			e.emitAssertion(ps.Step.ID, r)
		}
		sr.Status = setStatus(set)
	}
	if obs != nil && obs.CaptureMissed != "" {
		r := &AssertionResult{Index: -1, Type: CaptureCheck, Status: StepFailed,
			Expected: "every capture.files pattern matches a file", Actual: "no match",
			Message: e.redactor.String(obs.CaptureMissed)}
		sr.Assertions = append(sr.Assertions, r)
		e.emitAssertion(ps.Step.ID, r)
		if sr.Status == StepPassed {
			sr.Status = StepFailed
		}
	}
	if sr.Status != StepPassed {
		return sr, obs
	}
	if len(ps.Decide) == 0 || ps.Step.Manual != nil && obs.Claim == "" {
		outputs, outputsErr = extractOutputs(ps, obs)
	}
	if outputsErr != nil {
		sr.Status = StepError
		sr.Error = e.redactor.String(outputsErr.Error())
		return sr, obs
	}
	if len(outputs) > 0 {
		e.resolver.SetOutputs(ps.Step.ID, outputs)
		redacted, _ := e.redactor.Value(anyMap(outputs)).(map[string]any)
		sr.Outputs = redacted
		for _, o := range ps.Outputs {
			if _, ok := redacted[o.Name]; !ok {
				continue
			}
			ev := Event{Type: EventOutputExtracted, Step: ps.Step.ID, Output: o.Name}
			if data, err := json.Marshal(redacted[o.Name]); err == nil && len(data) <= maxEventValue {
				ev.Value, ev.HasValue = redacted[o.Name], true
			}
			e.emit(ev)
		}
	}
	return sr, obs
}

// implicitCheck is the step's action's implicit check, or nil when it has
// none or an assertion turns it off.
func (ps *PlanStep) implicitCheck() *Action {
	if ps.implicit && ps.Action != nil && ps.Action.Implicit != nil {
		return ps.Action
	}
	return nil
}

// evalSet evaluates a set of assertions against obs: the step's own,
// with its action's implicit check when implicit is not nil, or an
// outcome's. Its results are tagged with the outcome they belong to.
// step is the step whose observation it is, and wait says live
// assertions may poll until their own timeouts.
func (e *Executor) evalSet(ctx context.Context, step string, wait bool, name string, calls []*procedure.Call, asserts []*Assertion, implicit *Action, obs *Observation) SetEvaluation {
	set := SetEvaluation{Set: name, Passed: true, Assertions: []*AssertionResult{}}
	outcome := name
	if name == SetHappyPath {
		outcome = ""
	}
	add := func(r *AssertionResult) {
		r.Outcome = outcome
		set.Assertions = append(set.Assertions, r)
		if r.Status != StepPassed {
			set.Passed = false
		}
	}
	if implicit != nil {
		r := e.assertionResult(-1, implicit.ImplicitType, implicit.Implicit(obs))
		r.Implicit = true
		add(r)
	}
	for i, call := range calls {
		var v Verdict
		params, err := e.resolver.ResolveParams(call.Params)
		switch {
		case err != nil:
			v = Verdict{Err: fmt.Errorf("resolving parameters: %w", err)}
		case asserts[i] == nil:
			v = Verdict{Err: fmt.Errorf("assertion type %s is not available", call.Type)}
		case asserts[i].LiveEval != nil:
			v = e.liveEval(ctx, asserts[i], LiveContext{Step: step, Observation: obs, Wait: wait}, params)
		default:
			v = asserts[i].Eval(obs, params)
		}
		add(e.assertionResult(i, call.Type, v))
	}
	return set
}

// setStatus is the status a set's results give a step: error when one
// errored, else failed when one failed, else passed.
func setStatus(set SetEvaluation) StepStatus {
	status := StepPassed
	for _, r := range set.Assertions {
		switch r.Status {
		case StepError:
			return StepError
		case StepFailed:
			status = StepFailed
		}
	}
	return status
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

// attemptEvent emits a script's try as it ends. A try that will be
// retried has status retry; the last has the action's.
func (e *Executor) attemptEvent(ps *PlanStep) func(Attempt, bool) {
	return func(a Attempt, retry bool) {
		d := a.DurationMS
		status := string(StepPassed)
		switch {
		case retry:
			status = "retry"
		case a.Error != "":
			status = string(StepError)
		}
		e.emit(Event{Type: EventScriptAttempt, Step: ps.Step.ID, Action: ps.Call.Type, Attempt: a.Attempt, Status: status, DurationMS: &d, Message: e.redactor.String(a.Error)})
	}
}

func (e *Executor) emitAction(ps *PlanStep, ar *ActionResult) {
	d := ar.DurationMS
	e.emit(Event{Type: EventActionCompleted, Step: ps.Step.ID, Action: ar.Type, Status: string(ar.Status), DurationMS: &d, Message: ar.Error})
}

func (e *Executor) emitAssertion(step string, r *AssertionResult) {
	i := r.Index
	msg := r.Message
	if r.Status == StepFailed && msg == "" {
		msg = fmt.Sprintf("expected %s, got %s", r.Expected, r.Actual)
	}
	e.emit(Event{Type: EventAssertionCompleted, Step: step, Assertion: r.Type, Index: &i, Implicit: r.Implicit, Status: string(r.Status), Message: msg, Outcome: r.Outcome})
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
		doc, ok := obs.view(o.From)
		if !ok {
			if o.From != "" {
				errs = append(errs, fmt.Errorf("output %s: %s produced no %s to read %s from", o.Name, ps.Action.Name, o.From, o.Path))
				continue
			}
			errs = append(errs, fmt.Errorf("output %s: %s produced no JSON document to read %s from", o.Name, ps.Action.Name, o.Path))
			continue
		}
		matches := o.Path.Select(doc)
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

// liveEval runs a live assertion, with the run's open sessions; a panic
// is the assertion's error.
func (e *Executor) liveEval(ctx context.Context, a *Assertion, live LiveContext, params Params) (v Verdict) {
	defer func() {
		if p := recover(); p != nil {
			v = Verdict{Err: fmt.Errorf("internal error in assertion %s: %v", a.Name, p)}
		}
	}()
	live.Session = func(string) (Session, bool) { return nil, false }
	live.Open = func(_ context.Context, name string) (Session, error) {
		return nil, fmt.Errorf("session %q: this run has no sessions", name)
	}
	if sessions := e.sessions; sessions != nil {
		live.Session = func(name string) (Session, bool) {
			sess, ok := sessions.peek(name)
			if ok {
				sessions.touch(live.Step, name)
			}
			return sess, ok
		}
		live.Open = func(ctx context.Context, name string) (Session, error) {
			return sessions.get(ctx, live.Step, name)
		}
	}
	return a.LiveEval(ctx, live, params)
}
