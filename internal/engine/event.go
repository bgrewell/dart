package engine

// EventType names what an Event reports.
type EventType string

// The event types, in the order a step produces them.
const (
	EventRunStarted         EventType = "run.started"
	EventStepStarted        EventType = "step.started"
	EventActionCompleted    EventType = "action.completed"
	EventAssertionCompleted EventType = "assertion.completed"
	EventOutputExtracted    EventType = "output.extracted"
	EventStepFinished       EventType = "step.finished"
	EventRunFinished        EventType = "run.finished"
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
}
