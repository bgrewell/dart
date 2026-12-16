package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/bgrewell/dart/internal/procedure"
)

// Session is a named connection that the steps of one run share, such as
// an HTTP client whose cookie jar lasts from step to step. A run opens
// each session the first time a step uses it, and closes every session it
// opened when its steps are done, before its environment is cleaned up,
// however the run ends.
type Session interface {
	// Close releases the session. A run calls it once.
	Close() error
}

// SessionKind is a registered session type, such as http.
type SessionKind struct {
	Name        string
	Description string
	Params      []Param
	// Check adds static checks of literal parameter values; optional.
	Check func(Params) []Problem
	// Open opens a session called name with its resolved parameters.
	Open func(ctx context.Context, name string, params Params) (Session, error)
	// Preflight checks the parameters of a session a step uses, as
	// resolved before the run, against the run's setting, such as the
	// nodes it has, as Action's does; optional.
	Preflight func(p Params, pending map[string]bool) []error
}

// AddSessionKind registers a session type.
func (r *Registry) AddSessionKind(k SessionKind) error {
	if k.Name == "" || k.Open == nil {
		return fmt.Errorf("session type %q needs a name and an Open function", k.Name)
	}
	if _, dup := r.sessions[k.Name]; dup {
		return fmt.Errorf("session type %q is already registered", k.Name)
	}
	r.sessions[k.Name] = &k
	return nil
}

// LookupSessionKind returns the session type called name.
func (r *Registry) LookupSessionKind(name string) (*SessionKind, bool) {
	k, ok := r.sessions[name]
	return k, ok
}

// SessionType implements procedure.SessionCatalog.
func (r *Registry) SessionType(name string) (procedure.ParamCheck, bool) {
	k, ok := r.sessions[name]
	if !ok {
		return nil, false
	}
	return func(p map[string]any) []Problem { return checkParams(k.Params, k.Check, p) }, true
}

// SessionTypes implements procedure.SessionCatalog.
func (r *Registry) SessionTypes() []string {
	out := make([]string, 0, len(r.sessions))
	for name := range r.sessions {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// ActionSession implements procedure.SessionCatalog.
func (r *Registry) ActionSession(action string) string {
	if a, ok := r.actions[action]; ok {
		return a.Session
	}
	return ""
}

// PlanSession is a session a run can open: declared by the procedure, or
// the default HTTP session.
type PlanSession struct {
	Name string
	Kind *SessionKind
	// Params are the declared parameters, resolved when the session
	// opens.
	Params map[string]any
}

// SessionResult is a session a run opened.
type SessionResult struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Step is the step that opened it.
	Step string `json:"step"`
	// Error is why the session failed to close, if it did.
	Error string `json:"error,omitempty"`
}

// The session events.
const (
	EventSessionOpened EventType = "session.opened"
	EventSessionClosed EventType = "session.closed"
)

// sessionSet is a run's sessions: the ones it can open, and those it has.
type sessionSet struct {
	mu       sync.Mutex
	declared map[string]*PlanSession
	open     map[string]Session
	// opened are the sessions opened, in order.
	opened []*SessionResult
	closed bool
	// used are the sessions each step used, in order.
	used     map[string][]string
	resolver *Resolver
	redactor *Redactor
	emit     func(Event)
}

func newSessionSet(declared map[string]*PlanSession, resolver *Resolver, redactor *Redactor, emit func(Event)) *sessionSet {
	return &sessionSet{declared: declared, open: map[string]Session{}, resolver: resolver, redactor: redactor, emit: emit}
}

// get returns the session called name, opening it for step on first use.
// A session that fails to open is not kept, so a later step tries again.
func (s *sessionSet) get(ctx context.Context, step, name string) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, fmt.Errorf("session %q: the run's sessions are closed", name)
	}
	if sess, ok := s.open[name]; ok {
		s.noteUse(step, name)
		return sess, nil
	}
	ps, ok := s.declared[name]
	if !ok {
		return nil, fmt.Errorf("session %q is not declared", name)
	}
	params, err := s.resolver.ResolveParams(ps.Params)
	if err != nil {
		return nil, fmt.Errorf("opening session %q: resolving its parameters: %w", name, err)
	}
	sess, err := ps.Kind.Open(ctx, name, params)
	if err != nil {
		return nil, fmt.Errorf("opening session %q: %w", name, err)
	}
	s.open[name] = sess
	s.noteUse(step, name)
	s.opened = append(s.opened, &SessionResult{Name: name, Kind: ps.Kind.Name, Step: step})
	s.emit(Event{Type: EventSessionOpened, Step: step, Session: name, Status: "open", Value: map[string]any{"kind": ps.Kind.Name}, HasValue: true})
	return sess, nil
}

// closeAll closes every open session, in the reverse of the order they
// opened, and returns what was opened. It does its work once; a session
// that panics while closing is reported as failing to close.
func (s *sessionSet) closeAll() []*SessionResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return s.opened
	}
	s.closed = true
	for i := len(s.opened) - 1; i >= 0; i-- {
		r := s.opened[i]
		err := closeSession(s.open[r.Name])
		ev := Event{Type: EventSessionClosed, Session: r.Name, Status: "closed", Value: map[string]any{"kind": r.Kind}, HasValue: true}
		if err != nil {
			r.Error = s.redactor.String(err.Error())
			ev.Status, ev.Message = "error", r.Error
		}
		s.emit(ev)
	}
	s.open = map[string]Session{}
	return s.opened
}

// closeSession closes sess, turning a panic into an error.
func closeSession(sess Session) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("internal error: %v", p)
		}
	}()
	if sess == nil {
		return errors.New("the session is missing")
	}
	return sess.Close()
}

// peek returns the session called name if it is open, without opening
// it.
func (s *sessionSet) peek(name string) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, false
	}
	sess, ok := s.open[name]
	return sess, ok
}

// noteUse is touch for a caller that holds s.mu.
func (s *sessionSet) noteUse(step, name string) {
	if step == "" {
		return
	}
	if s.used == nil {
		s.used = map[string][]string{}
	}
	if indexOf(s.used[step], name) < 0 {
		s.used[step] = append(s.used[step], name)
	}
}
