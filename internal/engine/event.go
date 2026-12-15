package engine

// EventType names what an Event reports.
type EventType string

// The event types: a run's, then a suite's.
const (
	EventRunStarted         EventType = "run.started"
	EventStepStarted        EventType = "step.started"
	EventScriptAttempt      EventType = "script.attempt"
	EventManualConfirmed    EventType = "manual.confirmed"
	EventManualBlocked      EventType = "manual.blocked"
	EventActionCompleted    EventType = "action.completed"
	EventAssertionCompleted EventType = "assertion.completed"
	EventOutputExtracted    EventType = "output.extracted"
	EventDecisionStarted    EventType = "decision.started"
	EventDecisionRound      EventType = "decision.round"
	EventDecisionContinued  EventType = "decision.continued"
	EventOutcomeReached     EventType = "outcome.reached"
	EventUnclassified       EventType = "decision.unclassified"
	EventDecisionAmbiguous  EventType = "decision.ambiguous"
	EventStepFinished       EventType = "step.finished"
	EventRunFinished        EventType = "run.finished"

	EventSuiteStarted  EventType = "suite.started"
	EventCaseStarted   EventType = "case.started"
	EventCaseFinished  EventType = "case.finished"
	EventSuiteFinished EventType = "suite.finished"
)

// maxEventValue is the longest output value, as JSON, an event carries.
const maxEventValue = 256

// Event is something that happened during a run, for the run record's
// event stream. Its strings are redacted.
type Event struct {
	Type      EventType
	Step      string
	Action    string
	Assertion string
	// Index is an assertion's position in its step's assert list, -1 for
	// the implicit one; nil for other events.
	Index    *int
	Implicit bool
	Status   string
	// DurationMS is set on the events that end something.
	DurationMS *int64
	Message    string
	// Output is the name of an extracted output; Value its value, when
	// short enough to carry, and HasValue whether it is carried.
	Output   string
	Value    any
	HasValue bool
	// Outcome is the outcome an event concerns: the one reached, or the
	// one an assertion or then: step belongs to.
	Outcome string
	// Case and Procedure are set on a suite's events: the case, and the
	// procedure it runs.
	Case      string
	Procedure string
	// Attempt is a script.attempt event's try, counted from 1.
	Attempt int
	// Session names the session a session event concerns.
	Session string
}
