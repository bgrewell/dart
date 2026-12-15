package procedure

// LiveCatalog is implemented by a TypeCatalog that knows which assertion
// types are live: they look at the system, such as a browser page, and
// poll until their own timeout, except at a decision point.
type LiveCatalog interface {
	LiveAssertion(assertion string) bool
}

// liveTimeouts warns of a live assertion's own timeout where it does not
// apply: at a decision point, each round looks once, and the decision's
// timeout is the one that counts. That is a deciding step's own
// assertions, and every non-default outcome's, which are only weighed at
// decision points.
func (v *procValidator) liveTimeouts() {
	lc, ok := v.catalog.(LiveCatalog)
	if !ok {
		return
	}
	warn := func(calls []*Call, where string) {
		for _, c := range calls {
			if _, has := c.Params["timeout"]; has && lc.LiveAssertion(c.Type) {
				v.warnf(c.ParamPos("timeout"), "%s: assertion %s is weighed at a decision point, which polls it until the decision's timeout; its own timeout is ignored there", where, c.Type)
			}
		}
	}
	for _, s := range v.proc.Steps {
		if s.Decide != nil && len(s.Decide.Outcomes) > 0 {
			warn(s.Assert, "step \""+s.ID+"\"")
		}
	}
	for _, o := range v.proc.Outcomes {
		if !o.Default {
			warn(o.Assert, "outcome \""+o.Name+"\"")
		}
	}
}
