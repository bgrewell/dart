package engine

import "time"

// RunStatus is how a run ended. It is separate from the outcome a run
// reached.
type RunStatus string

// The run statuses.
const (
	RunPassed       RunStatus = "passed"
	RunFailed       RunStatus = "failed"
	RunError        RunStatus = "error"
	RunUnclassified RunStatus = "unclassified"
	RunIncomplete   RunStatus = "incomplete"
	RunCanceled     RunStatus = "canceled"
)

// StepStatus is how a step ended.
type StepStatus string

// The step statuses.
const (
	StepPassed  StepStatus = "passed"
	StepFailed  StepStatus = "failed"
	StepError   StepStatus = "error"
	StepSkipped StepStatus = "skipped"
	// StepUnclassified: a decision point where nothing passed before its
	// timeout.
	StepUnclassified StepStatus = "unclassified"
	// StepBlocked: a manual step nobody confirmed, because the run is
	// not interactive or no answer came in time. The run is incomplete.
	StepBlocked StepStatus = "blocked"
	// StepResumed: a step before the checkpoint a run resumed from. It
	// did not run in this run: the run it resumed from ran it, and its
	// outputs are that run's.
	StepResumed StepStatus = "resumed"
)

// RunResult is the result of running a procedure. Every string in it has
// had the run's secrets redacted.
type RunResult struct {
	RunID      string         `json:"run_id"`
	Procedure  string         `json:"procedure"`
	Title      string         `json:"title"`
	Status     RunStatus      `json:"status"`
	Outcome    string         `json:"outcome,omitempty"`
	Error      string         `json:"error,omitempty"`
	Started    time.Time      `json:"started"`
	Ended      time.Time      `json:"ended"`
	DurationMS int64          `json:"duration_ms"`
	Inputs     map[string]any `json:"inputs"`
	// Steps are the main steps, then the reached outcome's then: steps.
	Steps []*StepResult `json:"steps"`
	// Assertions are the default outcome's, run once as the final check
	// when the main steps finish.
	Assertions []*AssertionResult `json:"assertions,omitempty"`
	// Decision says how the run reached its outcome, or why it reached
	// none.
	Decision *RunDecision `json:"decision,omitempty"`
	// Environment is how the run's environment was set up and cleaned up;
	// nil when the run has none.
	Environment *EnvironmentResult `json:"environment,omitempty"`
	// Sessions are the sessions the run opened, in the order they
	// opened; omitted when it opened none.
	Sessions []*SessionResult `json:"sessions,omitempty"`
	// RunDir is the run record's directory, when the run keeps one.
	RunDir string `json:"run_dir,omitempty"`
	// ResumedFrom is the run this one resumed from, and at which
	// checkpoint; nil for a run from the start.
	ResumedFrom *ResumedFrom `json:"resumed_from,omitempty"`
	// Interrupted is set when the run stopped on an internal error rather
	// than ending on its own.
	Interrupted bool `json:"-"`
}

// ResumedFrom is the run a resumed run resumed from.
type ResumedFrom struct {
	RunID string `json:"run_id"`
	// Record is the directory of that run's record.
	Record     string `json:"record"`
	Checkpoint string `json:"checkpoint"`
	// Step is the checkpoint's step: the run went on from the step after.
	Step string `json:"step"`
	// Case is the suite's case that resumed, in a suite's result; empty
	// in a procedure's.
	Case string `json:"case,omitempty"`
}

// Counts returns how many steps ended with each status.
func (r *RunResult) Counts() map[StepStatus]int {
	out := map[StepStatus]int{}
	for _, s := range r.Steps {
		out[s.Status]++
	}
	return out
}

// The results of a decision.
const (
	// DecisionContinue: the step's own assertions passed, so the run goes
	// on along the happy path.
	DecisionContinue = "continue"
	// DecisionOutcome: an outcome's assertions passed.
	DecisionOutcome = "outcome"
	// DecisionCompleted: the main steps finished, reaching the default
	// outcome. Only a RunDecision has it.
	DecisionCompleted = "completed"
	// DecisionUnclassified: nothing passed before the timeout.
	DecisionUnclassified = "unclassified"
	// DecisionAmbiguous: more than one set passed in the same round, which
	// is an error in the definition.
	DecisionAmbiguous = "ambiguous"
	// DecisionError: the decision could not be made, because an assertion
	// could not be evaluated or the run was canceled.
	DecisionError = "error"
)

// SetHappyPath names a step's own assertions among the sets a decision
// weighs; the others are named by their outcome.
const SetHappyPath = "continue"

// RunDecision is how a run reached its outcome.
type RunDecision struct {
	// Result is outcome, completed, unclassified, ambiguous or error.
	Result string `json:"result"`
	// Step is the decision point, for every result but completed.
	Step    string `json:"step,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	Message string `json:"message,omitempty"`
}

// StepDecision is a decision point's evaluation.
type StepDecision struct {
	// Result is continue, outcome, unclassified, ambiguous or error.
	Result  string `json:"result"`
	Outcome string `json:"outcome,omitempty"`
	// Claimed is the outcome the step's script claimed, if it claimed
	// one; then only that outcome's assertions were evaluated.
	Claimed string `json:"claimed,omitempty"`
	// TimeoutMS is how long the decision could take; Live says whether
	// any assertion could change its answer, which makes it poll.
	TimeoutMS int64           `json:"timeout_ms"`
	Live      bool            `json:"live"`
	Rounds    []DecisionRound `json:"rounds"`
}

// DecisionRound is one evaluation of every set a decision weighs.
type DecisionRound struct {
	Round int `json:"round"`
	// AtMS is how long after the action the round ran.
	AtMS int64           `json:"at_ms"`
	Sets []SetEvaluation `json:"sets"`
}

// SetEvaluation is one set's evaluation in a round: the step's own
// assertions (SetHappyPath) or an outcome's.
type SetEvaluation struct {
	Set        string             `json:"set"`
	Passed     bool               `json:"passed"`
	Assertions []*AssertionResult `json:"assertions"`
}

// StepResult is the result of one step.
type StepResult struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Outcome is set on a then: step: the outcome it belongs to.
	Outcome    string             `json:"outcome,omitempty"`
	Status     StepStatus         `json:"status"`
	Error      string             `json:"error,omitempty"`
	DurationMS int64              `json:"duration_ms"`
	Action     *ActionResult      `json:"action,omitempty"`
	Assertions []*AssertionResult `json:"assertions,omitempty"`
	Outputs    map[string]any     `json:"outputs,omitempty"`
	// Decision is set on a step that decides outcomes.
	Decision *StepDecision `json:"decision,omitempty"`
	// Attempts are a script step's tries, in order; only script steps
	// have them.
	Attempts []Attempt `json:"attempts,omitempty"`
	// Confirmation is how a manual step was confirmed.
	Confirmation *Confirmation `json:"confirmation,omitempty"`
	// Mutates and Destructive are a manual step's flags, as declared;
	// nil when not given.
	Mutates     *bool `json:"mutates,omitempty"`
	Destructive *bool `json:"destructive,omitempty"`
	// Evidence are the screenshots and DOM snapshots the step left.
	Evidence []StepEvidence `json:"evidence,omitempty"`
}

// Confirmation is how a manual step was confirmed: the step's document.
type Confirmation struct {
	Answer string `json:"answer"`
	// ConfirmedBy is person, or agent for an answers file.
	ConfirmedBy string `json:"confirmed_by"`
	Operator    string `json:"operator"`
	// At is when, in RFC 3339.
	At       string           `json:"at"`
	Evidence []EvidenceRecord `json:"evidence"`
}

// EvidenceRecord is a file attached to a manual step's confirmation.
type EvidenceRecord struct {
	Type string `json:"type"`
	// Path is the file's place in the run record, or on this host when
	// the run keeps no record.
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// BlockedError is a step that could not run without a person: it is
// blocked, and the run incomplete.
type BlockedError struct {
	Reason string
}

func (e *BlockedError) Error() string { return e.Reason }

// ActionResult is the result of a step's action.
type ActionResult struct {
	Type        string       `json:"type"`
	Status      StepStatus   `json:"status"`
	Error       string       `json:"error,omitempty"`
	DurationMS  int64        `json:"duration_ms"`
	Observation *Observation `json:"observation,omitempty"`
}

// AssertionResult is the result of one assertion. Index is its position in
// the step's assert list. The assertion an action makes implicitly, such
// as that a command exited 0, has index -1 and Implicit set.
type AssertionResult struct {
	Index    int    `json:"index"`
	Type     string `json:"type"`
	Implicit bool   `json:"implicit,omitempty"`
	// Outcome is set on an assertion of an outcome.
	Outcome  string     `json:"outcome,omitempty"`
	Status   StepStatus `json:"status"`
	Expected string     `json:"expected,omitempty"`
	Actual   string     `json:"actual,omitempty"`
	Message  string     `json:"message,omitempty"`
}
