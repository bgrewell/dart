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

// sessions checks the procedure's sessions and the steps that use them.
func (v *procValidator) sessions() {
	sc, _ := v.catalog.(SessionCatalog)
	for _, s := range v.proc.Sessions {
		if s.Type == "" {
			continue // the parser reports it
		}
		if msg, later := laterSessionTypes[s.Type]; later {
			v.errorf(s.TypePos, "session %q: %s", s.Name, msg)
			continue
		}
		if s.Name == DefaultSession && s.Type != SessionTypeHTTP {
			v.errorf(s.TypePos, "session %q is of type %s, but the name %s is the default HTTP session's: declare it as type %s, or use another name", s.Name, s.Type, DefaultSession, SessionTypeHTTP)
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
		if st.Script != nil && st.Script.Session != "" {
			used[st.Script.Session] = true
		}
		c := st.Action
		if c == nil {
			continue
		}
		raw, ok := c.Params[SessionParam]
		if !ok {
			continue
		}
		pos := c.ParamPos(SessionParam)
		name, isString := raw.(string)
		switch {
		case !isString || name == "":
			// The action's own parameter check reports the wrong type,
			// or an action that takes no session
			continue
		case HasReferences(name):
			v.errorf(pos, "step %q: session must name a session the procedure declares; it cannot be a reference", st.ID)
			continue
		}
		used[name] = true
		decl := v.proc.Session(name)
		typ := SessionTypeHTTP // the default session's
		if decl == nil {
			if name != DefaultSession {
				v.errorf(pos, "step %q uses session %q, which the procedure does not declare under sessions: (%s)", st.ID, name, v.sessionNames())
				continue
			}
		} else {
			typ = decl.Type
		}
		if sc == nil || typ == "" {
			continue
		}
		if _, known := sc.SessionType(typ); !known {
			continue // reported with the session
		}
		if want := sc.ActionSession(c.Type); want != "" && want != typ {
			v.errorf(pos, "step %q: action %s runs in %s session, but session %q is of type %s", st.ID, c.Type, article(want), name, typ)
		}
	}
	for _, s := range v.proc.Sessions {
		if !used[s.Name] {
			v.warnf(s.Pos, "session %q is declared but no step uses it", s.Name)
		}
	}
}

// sessionNames lists what a step's session can name, for messages.
func (v *procValidator) sessionNames() string {
	names := []string{}
	hasDefault := false
	for _, s := range v.proc.Sessions {
		names = append(names, s.Name)
		hasDefault = hasDefault || s.Name == DefaultSession
	}
	if !hasDefault {
		names = append(names, DefaultSession)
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
