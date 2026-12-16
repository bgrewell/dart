package procedure

import (
	"fmt"
	"sort"
	"strings"
)

// SessionCatalog is implemented by a TypeCatalog that knows the session
// types a build of DART provides, and which actions run in a session.
// Validate uses it, when the catalog has it, to check session types,
// their parameters and that each step's session suits its action.
type SessionCatalog interface {
	// SessionType returns the parameter check for a session type, and
	// whether the type is known.
	SessionType(name string) (ParamCheck, bool)
	// SessionTypes returns the known session types, sorted.
	SessionTypes() []string
	// ActionSession returns the session type an action's session
	// parameter names, or "" when the action runs in no session.
	ActionSession(action string) string
}

// AssertionSessionCatalog is implemented by a SessionCatalog whose
// assertions can name a session, as browser assertions name the page they
// look at.
type AssertionSessionCatalog interface {
	// AssertionSession returns the session type an assertion's session
	// parameter names, or "" when the assertion reads no session.
	AssertionSession(assertion string) string
}

// sessions checks the procedure's sessions and the steps that use them.
func (v *procValidator) sessions() {
	sc, _ := v.catalog.(SessionCatalog)
	for _, s := range v.proc.Sessions {
		if s.Type == "" {
			continue // the parser reports it
		}
		if typ, isDefault := DefaultSessions[s.Name]; isDefault && s.Type != typ {
			v.errorf(s.TypePos, "session %q is of type %s, but the name %s is the default %s session's: declare it as type %s, or use another name", s.Name, s.Type, s.Name, defaultSessionLabel[typ], typ)
			continue
		}
		if sc == nil {
			continue
		}
		check, known := sc.SessionType(s.Type)
		if !known {
			v.errorf(s.TypePos, "session %q has unknown type %q (this build provides %s)", s.Name, s.Type, strings.Join(sc.SessionTypes(), ", "))
			continue
		}
		if check == nil {
			continue
		}
		for _, p := range check(s.Params) {
			pos := s.Pos
			if p.Param != "" {
				pos = s.ParamPos(p.Param)
			}
			v.errorf(pos, "session %q (%s): %s", s.Name, s.Type, p.Message)
		}
	}
	used := map[string]bool{}
	for _, st := range v.allSteps() {
		if pw := st.Script; pw != nil && pw.Playwright != "" {
			// A playwright script runs in a browser session, the default
			// one when it names none
			c := &Call{Params: map[string]any{}, Pos: pw.Pos}
			if pw.Session != "" {
				c.Params[SessionParam], c.Pos = pw.Session, pw.SessionPos
			}
			v.callSession(sc, used, c, SessionTypeBrowser, fmt.Sprintf("step %q", st.ID), "a playwright script runs in")
		} else if st.Script != nil && st.Script.Session != "" {
			used[st.Script.Session] = true
		}
		if c := st.Action; c != nil {
			want := ""
			if sc != nil {
				want = sc.ActionSession(c.Type)
			}
			v.callSession(sc, used, c, want, fmt.Sprintf("step %q", st.ID), fmt.Sprintf("action %s runs in", c.Type))
		}
		for _, a := range st.Assert {
			v.assertionSession(sc, used, a, st, fmt.Sprintf("step %q", st.ID))
		}
	}
	for _, o := range v.proc.Outcomes {
		for _, a := range o.Assert {
			v.assertionSession(sc, used, a, nil, fmt.Sprintf("outcome %q", o.Name))
		}
	}
	v.screenshots(sc, used)
	for _, s := range v.proc.Sessions {
		// A call that needed a session of this type and named none is
		// already an error, and is likely the step meant to use it
		if !used[s.Name] && !v.unnamed[s.Type] {
			v.warnf(s.Pos, "session %q is declared but no step uses it", s.Name)
		}
	}
}

// noteUnnamed records that a call needs a session of type typ and
// names none.
func (v *procValidator) noteUnnamed(typ string) {
	if v.unnamed == nil {
		v.unnamed = map[string]bool{}
	}
	v.unnamed[typ] = true
}

// assertionSession checks the session an assertion names, when its type
// reads one. A console assertion that names none reads the console
// session its step's action runs in, so it needs session: on any other
// step, and on an outcome, which has no action of its own. step is nil
// for an outcome's assertion.
func (v *procValidator) assertionSession(sc SessionCatalog, used map[string]bool, c *Call, step *Step, where string) {
	ac, ok := sc.(AssertionSessionCatalog)
	if !ok {
		return
	}
	want := ac.AssertionSession(c.Type)
	if want == "" {
		return
	}
	if _, named := c.Params[SessionParam]; !named && want == SessionTypeConsole {
		switch {
		case step == nil:
			v.noteUnnamed(want)
			v.errorf(c.Pos, "%s: assertion %s needs session: an outcome runs in no console session, so name the one to read (%s)", where, c.Type, v.sessionNames(want))
			return
		case step.Action == nil || sc.ActionSession(step.Action.Type) != SessionTypeConsole:
			v.noteUnnamed(want)
			v.errorf(c.Pos, "%s: assertion %s needs session: the step's action runs in no console session, so name the one to read (%s)", where, c.Type, v.sessionNames(want))
			return
		}
	}
	v.callSession(sc, used, c, want, where, fmt.Sprintf("assertion %s reads", c.Type))
}

// callSession checks the session a call names: a literal name of a
// session the procedure declares, or of a default session, of the type
// the call needs, want. A browser call that names none uses the default
// browser session; any other uses no session.
func (v *procValidator) callSession(sc SessionCatalog, used map[string]bool, c *Call, want, where, verb string) {
	raw, ok := c.Params[SessionParam]
	pos := c.ParamPos(SessionParam)
	if !ok {
		if want != SessionTypeBrowser {
			if want == SessionTypeConsole {
				v.noteUnnamed(want)
			}
			return
		}
		raw, pos = DefaultBrowserSession, c.Pos
	}
	name, isString := raw.(string)
	switch {
	case !isString || name == "":
		// The call's own parameter check reports the wrong type, or a
		// call that takes no session
		return
	case HasReferences(name):
		v.errorf(pos, "%s: session must name a session the procedure declares; it cannot be a reference", where)
		return
	}
	used[name] = true
	decl := v.proc.Session(name)
	typ, isDefault := DefaultSessions[name]
	if decl == nil {
		if !isDefault {
			v.errorf(pos, "%s uses session %q, which the procedure does not declare under sessions: (%s)", where, name, v.sessionNames(want))
			return
		}
	} else {
		typ = decl.Type
	}
	if sc == nil || typ == "" {
		return
	}
	if _, known := sc.SessionType(typ); !known {
		return // reported with the session
	}
	if want != "" && want != typ {
		v.errorf(pos, "%s: %s %s session, but session %q is of type %s", where, verb, article(want), name, typ)
	}
}

// sessionNames lists what a call needing a session of type want can
// name, for messages: the declared sessions, and the default session of
// that type, or the HTTP one when want is "".
func (v *procValidator) sessionNames(want string) string {
	def := DefaultSession
	switch want {
	case SessionTypeBrowser:
		def = DefaultBrowserSession
	case SessionTypeConsole:
		def = "" // a console session needs a node, so there is no default
	}
	names := []string{}
	hasDefault := def == ""
	for _, s := range v.proc.Sessions {
		names = append(names, s.Name)
		hasDefault = hasDefault || s.Name == def
	}
	if !hasDefault {
		names = append(names, def)
	}
	if len(names) == 0 {
		return "it declares none"
	}
	sort.Strings(names)
	return fmt.Sprintf("it can name %s", strings.Join(names, ", "))
}

// outputViews checks that each output's from: names a view of the result
// its step's action produces.
func (v *procValidator) outputViews() {
	rc, _ := v.catalog.(ReadCatalog)
	if rc == nil {
		return
	}
	for _, s := range v.allSteps() {
		for _, o := range s.Outputs {
			if o.From == "" {
				continue
			}
			need, known := OutputViews[o.From]
			if !known {
				continue // the parser reports it
			}
			if kind, runs := rc.Observes(s); kind != "" && kind != need {
				v.errorf(o.FromPos, "output %q of step %q reads the %s of %s action, but the step runs %s", o.Name, s.ID, o.From, article(need), runs)
			}
		}
	}
}
