package procedure

import (
	"fmt"
	"slices"
	"strings"
)

// CaptureCatalog is implemented by a TypeCatalog that knows the captures
// a build of DART can take, such as capture.screenshot. Validate uses it,
// when the catalog has it, to check a capture's parameters.
type CaptureCatalog interface {
	// Capture returns the parameter check for a capture type, and
	// whether the type is known.
	Capture(name string) (ParamCheck, bool)
}

// screenshots checks each step's capture.screenshot: that its name is
// not one of DART's own, that no two screenshots share a name or a file,
// and its parameters, among them the session it names.
func (v *procValidator) screenshots(sc SessionCatalog, used map[string]bool) {
	type taken struct {
		step string
		pos  Position
	}
	names := map[string]taken{}
	files := map[string]taken{}
	for _, st := range v.allSteps() {
		if st.Capture == nil || st.Capture.Screenshot == nil {
			continue
		}
		shot := st.Capture.Screenshot
		where := fmt.Sprintf("capture.screenshot of step %q", st.ID)
		if shot.Name != "" {
			switch {
			case slices.Contains(ReservedScreenshotNames, shot.Name):
				v.errorf(shot.NamePos, "%s: the name %q is DART's own, for browser diagnostics (%s are taken): choose another", where, shot.Name, strings.Join(ReservedScreenshotNames, ", "))
			case names[shot.Name].step != "":
				v.errorf(shot.NamePos, "%s: the name %q is already used by step %q; screenshot names must be unique in a procedure", where, shot.Name, names[shot.Name].step)
			default:
				names[shot.Name] = taken{st.ID, shot.NamePos}
				file := ScreenshotFile(st.ID, shot.Name)
				if prev, dup := files[file]; dup {
					v.errorf(shot.NamePos, "%s would be saved as %s, as is the screenshot of step %q: rename one", where, file, prev.step)
				} else {
					files[file] = taken{st.ID, shot.NamePos}
				}
			}
		}
		if cc, ok := v.catalog.(CaptureCatalog); ok {
			check, known := cc.Capture(CaptureScreenshot)
			if !known {
				v.errorf(shot.Call.Pos, "%s: this build of DART cannot take screenshots", where)
			} else if check != nil {
				for _, p := range check(shot.Call.Params) {
					pos := shot.Call.Pos
					if p.Param != "" {
						pos = shot.Call.ParamPos(p.Param)
					}
					v.errorf(pos, "%s: %s", where, p.Message)
				}
			}
		}
		// Without a session, the screenshot is of the step's own browser
		// or console session, or the default browser one, as a browser
		// assertion's is
		_, named := shot.Call.Params[SessionParam]
		console := v.sessionType(shot.Call.Params[SessionParam]) == SessionTypeConsole
		if !named && sc != nil && st.Action != nil {
			console = sc.ActionSession(st.Action.Type) == SessionTypeConsole
		}
		if named {
			want := SessionTypeBrowser
			if console {
				want = SessionTypeConsole
			}
			v.callSession(sc, used, shot.Call, want, where, "takes its screenshot of")
		}
		if console {
			// A console's screenshot is its whole display: there is no
			// page to scroll or element to pick
			for _, k := range []string{"full_page", "target"} {
				if _, given := shot.Call.Params[k]; given {
					v.errorf(shot.Call.ParamPos(k), "%s: %s is for a browser page; a console session's screenshot is always its whole display", where, k)
				}
			}
		}
	}
}

// ScreenshotFile is where a step's capture.screenshot is saved in the
// run record.
func ScreenshotFile(step, name string) string {
	return "screenshots/" + step + "-" + name + ".png"
}

// sessionType is the type of the session a literal name names: a
// declared session's, or a default session's; "" when it names none.
func (v *procValidator) sessionType(raw any) string {
	name, ok := raw.(string)
	if !ok {
		return ""
	}
	if decl := v.proc.Session(name); decl != nil {
		return decl.Type
	}
	return DefaultSessions[name]
}
