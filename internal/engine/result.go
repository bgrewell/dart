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
	Steps      []*StepResult  `json:"steps"`
	// RunDir is the run record's directory, when the run keeps one.
	RunDir string `json:"run_dir,omitempty"`
	// Interrupted is set when the run stopped on an internal error rather
	// than ending on its own.
	Interrupted bool `json:"-"`
}

// Counts returns how many steps ended with each status.
func (r *RunResult) Counts() map[StepStatus]int {
	out := map[StepStatus]int{}
	for _, s := range r.Steps {
		out[s.Status]++
	}
	return out
}

// StepResult is the result of one step.
type StepResult struct {
	ID         string             `json:"id"`
	Title      string             `json:"title"`
	Status     StepStatus         `json:"status"`
	Error      string             `json:"error,omitempty"`
	DurationMS int64              `json:"duration_ms"`
	Action     *ActionResult      `json:"action,omitempty"`
	Assertions []*AssertionResult `json:"assertions,omitempty"`
	Outputs    map[string]any     `json:"outputs,omitempty"`
}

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
	Index    int        `json:"index"`
	Type     string     `json:"type"`
	Implicit bool       `json:"implicit,omitempty"`
	Status   StepStatus `json:"status"`
	Expected string     `json:"expected,omitempty"`
	Actual   string     `json:"actual,omitempty"`
	Message  string     `json:"message,omitempty"`
}
