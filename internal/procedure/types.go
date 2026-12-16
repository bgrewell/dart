// Package procedure reads and statically validates DART's versioned
// definition files: procedures (kind: procedure) and the suites that run
// them (kind: suite). It parses strictly, reports every problem with its
// file, line and column, and executes nothing.
//
// The package imports no other internal package, so its types can later be
// exposed to an SDK without dragging the legacy engine along.
package procedure

import (
	"time"

	"gopkg.in/yaml.v3"
)

// Version is the definition format version this package reads.
const Version = 1

// DefaultDecideTimeout is how long a decision point waits when neither the
// step nor the procedure's defaults set a timeout.
const DefaultDecideTimeout = 30 * time.Second

// DefaultOutcomeName is the outcome a procedure without an outcomes block
// ends with when it runs to completion.
const DefaultOutcomeName = "success"

// Kind is the kind of definition a file holds.
type Kind string

// The kinds of definition file.
const (
	KindProcedure   Kind = "procedure"
	KindSuite       Kind = "suite"
	KindEnvironment Kind = "environment"
)

// Position is a 1-based line and column in a definition file. The zero
// value means the position is unknown.
type Position struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

// posOf returns the position of a YAML node.
func posOf(n *yaml.Node) Position {
	if n == nil {
		return Position{}
	}
	return Position{Line: n.Line, Column: n.Column}
}

// Ref is a string that names something defined elsewhere, such as an
// outcome or a procedure, kept with its position for error messages.
type Ref struct {
	Value string
	Pos   Position
}

// Document is one parsed definition file.
type Document struct {
	Path        string
	Kind        Kind
	Procedure   *Procedure
	Suite       *Suite
	Environment *Environment
}

// ID returns the ID of the procedure or suite the document defines.
func (d *Document) ID() string {
	switch {
	case d.Procedure != nil:
		return d.Procedure.ID
	case d.Suite != nil:
		return d.Suite.ID
	case d.Environment != nil:
		return d.Environment.ID
	}
	return ""
}

// idPos returns the position of the document's ID.
func (d *Document) idPos() Position {
	switch {
	case d.Procedure != nil:
		return d.Procedure.IDPos
	case d.Suite != nil:
		return d.Suite.IDPos
	case d.Environment != nil:
		return d.Environment.IDPos
	}
	return Position{}
}

// Procedure is an operation: typed inputs, ordered steps and the named
// outcomes it can end with.
type Procedure struct {
	ID          string
	Title       string
	Description string
	Tags        []string
	// Inputs are in declaration order.
	Inputs []*Input
	// Requires names prerequisites: procedure IDs, or conditions defined
	// elsewhere.
	Requires []Ref
	// Covers lists the capabilities the procedure exercises; free text.
	Covers   []string
	Defaults Defaults
	// Sessions are the named sessions the procedure declares, in
	// declaration order. The default HTTP session is not among them
	// unless the procedure declares it.
	Sessions []*Session
	// Outcomes are in declaration order. Without an outcomes block this
	// holds the implicit default outcome "success".
	Outcomes []*Outcome
	Steps    []*Step

	Pos   Position
	IDPos Position
	// OutcomesPos is where the outcomes block is, when there is one.
	OutcomesPos Position
	root        *yaml.Node
}

// Session returns the declared session called name, or nil.
func (p *Procedure) Session(name string) *Session {
	for _, s := range p.Sessions {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// Input returns the declared input called name, or nil.
func (p *Procedure) Input(name string) *Input {
	for _, in := range p.Inputs {
		if in.Name == name {
			return in
		}
	}
	return nil
}

// Outcome returns the outcome called name, or nil.
func (p *Procedure) Outcome(name string) *Outcome {
	for _, o := range p.Outcomes {
		if o.Name == name {
			return o
		}
	}
	return nil
}

// DefaultOutcome returns the outcome reached when the procedure runs to the
// end, or nil when the definition does not have exactly one.
func (p *Procedure) DefaultOutcome() *Outcome {
	var found *Outcome
	for _, o := range p.Outcomes {
		if o.Default {
			if found != nil {
				return nil
			}
			found = o
		}
	}
	return found
}

// DecideTimeout returns how long a decision point at step waits: the
// step's own timeout, else the procedure default, else
// DefaultDecideTimeout.
func (p *Procedure) DecideTimeout(step *Step) time.Duration {
	if step != nil && step.Decide != nil && step.Decide.Timeout > 0 {
		return step.Decide.Timeout
	}
	if p.Defaults.DecideTimeout > 0 {
		return p.Defaults.DecideTimeout
	}
	return DefaultDecideTimeout
}

// Defaults holds procedure-wide settings.
type Defaults struct {
	// DecideTimeout is zero when not set.
	DecideTimeout time.Duration
}

// InputType is the type of a procedure input.
type InputType string

// The input types.
const (
	TypeString  InputType = "string"
	TypeInteger InputType = "integer"
	TypeNumber  InputType = "number"
	TypeBoolean InputType = "boolean"
	TypeSecret  InputType = "secret"
)

// Input is a declared procedure input.
type Input struct {
	Name        string
	Type        InputType
	Description string
	Default     any
	HasDefault  bool
	Example     any
	HasExample  bool
	// Required is true when the input must be given; it defaults to true
	// when there is no default.
	Required bool
	Enum     []any

	Pos Position
}

// StepKind says what a step does.
type StepKind string

// The step kinds; a step is exactly one of them.
const (
	StepAction StepKind = "action"
	StepManual StepKind = "manual"
	StepScript StepKind = "script"
	// StepCheckpoint snapshots nodes, so a later run can resume after it.
	StepCheckpoint StepKind = "checkpoint"
)

// Step is one step of a procedure, or of an outcome's then: list.
type Step struct {
	ID          string
	Title       string
	Description string
	// Exactly one of Action, Manual, Script and Checkpoint is set.
	Action     *Call
	Manual     *Manual
	Script     *Script
	Checkpoint *Checkpoint
	Assert     []*Call
	Decide     *Decide
	// Outputs map names to JSONPath expressions, in declaration order.
	Outputs       []Output
	Capture       *Capture
	Documentation *Documentation

	Pos   Position
	IDPos Position
	node  *yaml.Node
}

// Kind returns what the step does, or "" for a step that failed to parse.
func (s *Step) Kind() StepKind {
	switch {
	case s.Action != nil:
		return StepAction
	case s.Manual != nil:
		return StepManual
	case s.Script != nil:
		return StepScript
	case s.Checkpoint != nil:
		return StepCheckpoint
	}
	return ""
}

// Definition returns the step as written, decoded from YAML into maps,
// lists and scalars, for comparing one definition of a step with
// another; nil for a step that was not parsed from YAML.
func (s *Step) Definition() any {
	if s.node == nil {
		return nil
	}
	return decode(s.node)
}

// Output returns the step's output called name and whether it exists.
func (s *Step) Output(name string) (Output, bool) {
	for _, o := range s.Outputs {
		if o.Name == name {
			return o, true
		}
	}
	return Output{}, false
}

// Call is an action or an assertion: a dotted type name and its
// parameters, kept raw. What the parameters mean, target: included, is up
// to the type.
type Call struct {
	Type string
	// Params holds every key but type, decoded.
	Params map[string]any
	// Node is the call's mapping, for the positions of its parameters.
	Node *yaml.Node

	Pos     Position
	TypePos Position
}

// ParamPos returns the position of the parameter called name, or of the
// call when it has no such parameter.
func (c *Call) ParamPos(name string) Position {
	if c.Node != nil && c.Node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(c.Node.Content); i += 2 {
			if c.Node.Content[i].Value == name {
				return posOf(c.Node.Content[i])
			}
		}
	}
	return c.Pos
}

// Output is a named value a step extracts from its result.
type Output struct {
	Name string
	// Path is a JSONPath expression.
	Path string
	// From names the view of the result Path reads: empty for the
	// action's JSON document, or OutputFromResponse.
	From    string
	FromPos Position
	Pos     Position
}

// OutputFromResponse is the output view of an http.request step's whole
// response: {"status": ..., "headers": {...}, "body": ...}.
const OutputFromResponse = "response"

// OutputViews are the values an output's from: can take, beside the
// default, and the kind of result each reads.
var OutputViews = map[string]string{OutputFromResponse: "http"}

// Session declares a named session that steps share, such as an HTTP
// client whose cookie jar lasts from one step to the next. Its type says
// what kind of session it is; its other keys are that type's parameters.
type Session struct {
	Name string
	Type string
	// Params holds every key but type, decoded.
	Params map[string]any
	// Node is the session's mapping, for the positions of its
	// parameters.
	Node *yaml.Node

	Pos     Position
	TypePos Position
}

// ParamPos returns the position of the session's parameter called name,
// or of the session when it has no such parameter.
func (s *Session) ParamPos(name string) Position {
	c := Call{Node: s.Node, Pos: s.Pos}
	return c.ParamPos(name)
}

// DefaultSession is the name of the HTTP session every procedure has
// without declaring it, with the http type's defaults. A procedure may
// declare it to configure it, as an http session.
const DefaultSession = "http"

// SessionTypeHTTP is the type of an HTTP session.
const SessionTypeHTTP = "http"

// DefaultBrowserSession is the name of the browser session every
// procedure has without declaring it: the one a browser action or
// assertion uses when it names none.
const DefaultBrowserSession = "browser"

// SessionTypeBrowser is the type of a browser session.
const SessionTypeBrowser = "browser"

// SessionTypeConsole is the type of a console session: the text console
// of an environment's virtual machine. It has no default session, as it
// needs a node.
const SessionTypeConsole = "console"

// DefaultSessions maps the name of each session a procedure has without
// declaring it to its type.
var DefaultSessions = map[string]string{DefaultSession: SessionTypeHTTP, DefaultBrowserSession: SessionTypeBrowser}

// defaultSessionLabel is how messages name each default session.
var defaultSessionLabel = map[string]string{SessionTypeHTTP: "HTTP", SessionTypeBrowser: "browser"}

// SessionParam is the parameter an action takes to name the session it
// runs in.
const SessionParam = "session"

// Decide lists the outcomes that can occur at a step.
type Decide struct {
	Outcomes []Ref
	// Timeout is zero when the step does not set one.
	Timeout time.Duration
	Pos     Position
}

// Outcome is a named, terminal result of a procedure.
type Outcome struct {
	Name        string
	Description string
	Default     bool
	// Assert identifies the outcome; on the default outcome it is the
	// procedure's final check.
	Assert []*Call
	// Then verifies what a non-default outcome left behind.
	Then []*Step
	// Implicit is set on the "success" outcome of a procedure without an
	// outcomes block.
	Implicit bool

	Pos Position
}

// Checkpoint is a step that snapshots nodes under a name, saving the
// run's progress so a later run can resume after it: dart run --resume
// restores the snapshots and goes on from the next step.
type Checkpoint struct {
	// Name is the snapshots' name, as legacy checkpoints name theirs.
	Name string
	// Nodes are the environment's nodes it snapshots, in order.
	Nodes []Ref
	// Stateful snapshots memory as well as disk.
	Stateful bool
	Pos      Position
	NamePos  Position
}

// Manual is a step a person carries out.
type Manual struct {
	Instructions string
	Confirm      string
	Evidence     []Evidence
	Timeout      time.Duration
	// Answers map a confirmation answer to an outcome, in declaration
	// order.
	Answers []Answer
	// Mutates and Destructive are nil when not given; a manual step
	// without them counts as mutating.
	Mutates     *bool
	Destructive *bool

	Pos Position
}

// Evidence is something a person can attach when confirming a manual step.
type Evidence struct {
	Type     string
	Required bool
	Pos      Position
}

// Answer maps a confirmation answer to an outcome.
type Answer struct {
	Answer  string
	Outcome Ref
	Pos     Position
}

// Script is a step that runs a program under the JSON stdin/stdout
// contract.
type Script struct {
	// Exactly one of Run and Playwright is set. Run is relative to the
	// procedure file's directory.
	Run           string
	RunPos        Position
	Playwright    string
	PlaywrightPos Position
	// Target names the node a run: script executes on.
	Target    string
	TargetPos Position
	// Session is the browser session a playwright: script runs in: the
	// default browser session when empty.
	Session    string
	SessionPos Position
	Timeout    time.Duration
	Inputs     map[string]any
	// Retries is how many more times a failed run is tried; RetryDelay is
	// the wait between tries, zero when not given (DefaultRetryDelay).
	Retries    int
	RetriesPos Position
	RetryDelay time.Duration
	// The safety flags are required; nil only in a definition that failed
	// validation.
	Idempotent  *bool
	Mutates     *bool
	Destructive *bool

	Pos Position
}

// DefaultRetryDelay is the wait between a script's tries when
// script.retry_delay is not given.
const DefaultRetryDelay = time.Second

// Capture lists what a step records for documentation and evidence.
type Capture struct {
	// Screenshot is the step's screenshot, nil when it takes none.
	Screenshot *Screenshot
	Files      []string
	Pos        Position
}

// Screenshot is a step's capture.screenshot: a picture of a browser
// session's page, taken when the step ends.
type Screenshot struct {
	// Name names the file, screenshots/<step id>-<name>.png.
	Name    string
	NamePos Position
	// Call holds the long form's other keys as parameters, full_page,
	// target and session, with Type CaptureScreenshot; the short form's
	// has none.
	Call *Call
}

// CaptureScreenshot is the capture type a screenshot's parameters are
// checked as.
const CaptureScreenshot = "capture.screenshot"

// ReservedScreenshotNames are the names DART's own browser diagnostics
// use, which a capture.screenshot cannot take.
var ReservedScreenshotNames = []string{"failure", "page"}

// Documentation controls how a step appears in generated documentation.
type Documentation struct {
	// Include is nil when not given, which means included.
	Include *bool
}

// Suite groups cases, each running a procedure with inputs and an expected
// outcome.
type Suite struct {
	ID          string
	Title       string
	Description string
	Tags        []string
	Cases       []*Case

	Pos   Position
	IDPos Position
	root  *yaml.Node
}

// Case is one scenario of a suite.
type Case struct {
	ID        string
	Procedure Ref
	// Inputs are in declaration order.
	Inputs []CaseInput
	// Expect is nil when not given: the procedure's default outcome is
	// expected.
	Expect *Expect

	Pos   Position
	IDPos Position
}

// CaseInput is an input value a case gives its procedure.
type CaseInput struct {
	Name  string
	Value any
	Pos   Position
	node  *yaml.Node
}

// Expect is what a case requires of its run.
type Expect struct {
	Outcome Ref
}

// Environment is what procedures run against: the nodes, and the Docker
// and LXD platforms they need, in the legacy suite format, and values for
// {{env.name}}. This package reads its own keys; the nodes, docker and
// lxd blocks are left as they are for the legacy configuration reader,
// which an EnvironmentChecker applies.
type Environment struct {
	ID          string
	IDPos       Position
	Title       string
	Description string
	// Values are in declaration order. A value may refer to os and secret.
	Values []*EnvValue
	// Blocks are the nodes, docker and lxd blocks given, by key.
	Blocks map[string]*yaml.Node
	// Data is the file as read.
	Data []byte
	Pos  Position
	root *yaml.Node
}

// EnvValue is one value of an environment.
type EnvValue struct {
	Name  string
	Value string
	Pos   Position
	node  *yaml.Node
}

// EnvironmentBlocks are the keys of an environment that hold legacy
// configuration blocks.
var EnvironmentBlocks = []string{"nodes", "docker", "lxd"}

// ReservedEnvValue is the env name that holds node facts,
// env.nodes.<node>.<fact>, which no value can take.
const ReservedEnvValue = "nodes"
