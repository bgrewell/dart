package engine

import "time"

// Case verdicts.
const (
	// VerdictPass: the case's run passed and ended with the expected
	// outcome.
	VerdictPass = "pass"
	// VerdictFail: anything else. The case's status says what: failed,
	// error (refused included), unclassified or canceled.
	VerdictFail = "fail"
)

// SuiteResult is the result of running a suite's cases. Every string in
// it has had the run's secrets redacted.
type SuiteResult struct {
	RunID string `json:"run_id"`
	Suite string `json:"suite"`
	Title string `json:"title"`
	// Status is the worst of the cases': error, then incomplete, then
	// unclassified, then failed, else passed. A case that passed with an
	// unexpected outcome counts as failed. Canceled when the suite was.
	Status     RunStatus     `json:"status"`
	Error      string        `json:"error,omitempty"`
	Started    time.Time     `json:"started"`
	Ended      time.Time     `json:"ended"`
	DurationMS int64         `json:"duration_ms"`
	Cases      []*CaseResult `json:"cases"`
	// Environment is how the suite's environment was set up, once for
	// every case, and cleaned up; nil when it has none.
	Environment *EnvironmentResult `json:"environment,omitempty"`
	// ResumedFrom is the run the suite's one case resumed from, naming
	// the case; nil when no case resumed.
	ResumedFrom *ResumedFrom `json:"resumed_from,omitempty"`
	RunDir      string       `json:"run_dir,omitempty"`
}

// CaseResult is how one case of a suite went.
type CaseResult struct {
	ID        string `json:"id"`
	Procedure string `json:"procedure"`
	// ExpectedOutcome is the case's expect.outcome, or the procedure's
	// default outcome when it has none.
	ExpectedOutcome string `json:"expected_outcome"`
	Outcome         string `json:"outcome,omitempty"`
	// Status is the run's status; canceled for a case the suite did not
	// reach before it was canceled, and error for every case of a suite
	// that was refused.
	Status  RunStatus `json:"status"`
	Verdict string    `json:"verdict"`
	// Refused is set when pre-flight refused the case's run.
	Refused    bool   `json:"refused,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	RunID      string `json:"run_id,omitempty"`
	// RunDir is the case's run record.
	RunDir string `json:"run_dir,omitempty"`
}

// Passed reports whether a case meets its expectation: its run passed
// and ended with the expected outcome.
func (c *CaseResult) Passed() bool {
	return c.Status == RunPassed && c.Outcome == c.ExpectedOutcome
}

// SuiteStatus is the status of a suite from its cases'.
func SuiteStatus(cases []*CaseResult) RunStatus {
	rank := map[RunStatus]int{RunPassed: 0, RunFailed: 1, RunUnclassified: 2, RunIncomplete: 3, RunError: 4, RunCanceled: 5}
	status := RunPassed
	for _, c := range cases {
		s := c.Status
		if s == RunPassed && !c.Passed() {
			s = RunFailed
		}
		if rank[s] > rank[status] {
			status = s
		}
	}
	return status
}
