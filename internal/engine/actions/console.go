package actions

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bgrewell/dart/internal/console"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/procedure"
	"github.com/bgrewell/dart/pkg/ifaces"
)

// The console session's defaults and limits.
const (
	// DefaultConsoleVT is the virtual terminal console.text reads.
	DefaultConsoleVT = 1
	maxConsoleVT     = 63
	// consolePoll is how often console.text reads the screen again. Each
	// read runs a command in the guest, so it is slower than a browser
	// assertion's.
	consolePoll = 500 * time.Millisecond
	// DefaultConsoleTimeout bounds console.type and console.press when the
	// step sets no timeout: keys go out one chord at a time.
	DefaultConsoleTimeout = 60 * time.Second
	// consoleEvidenceTimeout bounds reading the screen for a failed
	// step's evidence.
	consoleEvidenceTimeout = 15 * time.Second
)

// consoleSessionKind is the console session type: the text console of
// an environment's virtual machine, which the console steps naming it
// share.
func consoleSessionKind(t targets, host func(string) error, secrets func() []string) engine.SessionKind {
	return engine.SessionKind{
		Name:        procedure.SessionTypeConsole,
		Description: "The text console of an environment's virtual machine: keys go in over QEMU's QMP socket, and the screen is read from the guest's /dev/vcsa. The node needs console: {qmp: true}.",
		Params: []engine.Param{
			{Name: "node", Type: engine.ParamString, Required: true, Description: "The environment's node whose console it is: an lxd-vm node, or an lxd one with instance_type: virtual-machine, with console: {qmp: true}."},
			{Name: "vt", Type: engine.ParamInt, Description: "The virtual terminal console.text reads and a failed step's evidence shows (1-63, default 1)."},
			{Name: "key_delay", Type: engine.ParamDuration, Description: "The pause between keys (default none, at most 5s)."},
			{Name: "hold", Type: engine.ParamDuration, Description: "How long each key is held down (default 50ms, 10ms to 200ms: a key held longer repeats)."},
		},
		Check: func(p engine.Params) []engine.Problem {
			var out []engine.Problem
			if _, isRef := p["vt"].(string); p.Has("vt") && !isRef {
				if _, err := consoleVT(p); err != nil {
					out = append(out, engine.Problem{Param: "vt", Message: err.Error()})
				}
			}
			for _, k := range []string{"key_delay", "hold"} {
				if s, isString := p[k].(string); p.Has(k) && (!isString || !procedure.HasReferences(s)) {
					if _, err := keyPacing(p, k); err != nil {
						out = append(out, engine.Problem{Param: k, Message: err.Error()})
					}
				}
			}
			return out
		},
		Preflight: func(p engine.Params, pending map[string]bool) []error {
			if pending["node"] {
				return nil
			}
			node, err := p.String("node", "")
			if err != nil {
				return []error{err}
			}
			if err := t.defined(node); err != nil {
				return []error{err}
			}
			if err := consoleHost(t, host, node); err != nil {
				return []error{err}
			}
			return nil
		},
		Open: func(_ context.Context, name string, p engine.Params) (engine.Session, error) {
			return openConsoleSession(t, name, p, secrets)
		},
	}
}

// consoleHost says why node cannot host a console session: the
// environment's answer, or, without an environment, that only an
// environment's virtual machine can.
func consoleHost(t targets, host func(string) error, node string) error {
	if host != nil {
		return host(node)
	}
	return fmt.Errorf("node %s cannot host a console session: it needs an lxd-vm node with console: {qmp: true}, from the run's environment (--env)", node)
}

// consoleVT reads vt: 1 to 63.
func consoleVT(p engine.Params) (int, error) {
	vt, err := p.Int("vt", DefaultConsoleVT)
	if err != nil {
		return 0, err
	}
	if vt < 1 || vt > maxConsoleVT {
		return 0, fmt.Errorf("vt must be between 1 and %d (got %d)", maxConsoleVT, vt)
	}
	return vt, nil
}

// keyPacing reads key_delay or hold, within the limits the legacy
// console step has.
func keyPacing(p engine.Params, name string) (time.Duration, error) {
	switch name {
	case "key_delay":
		d, err := p.Duration(name, 0)
		if err != nil {
			return 0, err
		}
		if d < 0 || d > console.MaxKeyDelay {
			return 0, fmt.Errorf("key_delay must be at most %s (got %s)", console.MaxKeyDelay, d)
		}
		return d, nil
	default:
		d, err := p.Duration(name, console.DefaultHoldTime)
		if err != nil {
			return 0, err
		}
		if d < console.MinHoldTime || d > console.MaxHoldTime {
			return 0, fmt.Errorf("hold must be between %s and %s (got %s): a key held longer than about 250ms starts repeating on the Linux console", console.MinHoldTime, console.MaxHoldTime, d)
		}
		return d, nil
	}
}

// consoleSession is an open console session: one node's console, which
// reconnects to QEMU for each use, so it lasts through a reboot of the
// guest, which gives QEMU a new QMP socket.
type consoleSession struct {
	name, node string
	conn       ifaces.ConsoleSession
	// redactor is the node's record of the secrets typed on its console,
	// which the screen text the session reports is cleared of, with the
	// run's own secrets, which secrets lists; secrets may be nil.
	redactor *console.Redactor
	secrets  func() []string
	vt       int
	keyDelay time.Duration
	hold     time.Duration

	// mu keeps one action at a time on the console.
	mu sync.Mutex
}

func openConsoleSession(t targets, name string, p engine.Params, secrets func() []string) (*consoleSession, error) {
	node, err := p.String("node", "")
	if err != nil {
		return nil, err
	}
	if node == "" {
		return nil, errors.New("node is required")
	}
	s := &consoleSession{name: name, node: node, secrets: secrets}
	if s.vt, err = consoleVT(p); err != nil {
		return nil, err
	}
	if s.keyDelay, err = keyPacing(p, "key_delay"); err != nil {
		return nil, err
	}
	if s.hold, err = keyPacing(p, "hold"); err != nil {
		return nil, err
	}
	n, err := t.node(node)
	if err != nil {
		return nil, err
	}
	capable, ok := n.(ifaces.ConsoleCapable)
	if !ok {
		return nil, fmt.Errorf("node %s cannot host a console session: it needs an lxd-vm node with console: {qmp: true}", node)
	}
	if !capable.ConsoleEnabled() {
		return nil, fmt.Errorf("node %s does not have its console turned on: add console: {qmp: true} to its options", node)
	}
	if s.conn, err = capable.OpenConsole(); err != nil {
		return nil, err
	}
	s.redactor = capable.ConsoleRedactor()
	return s, nil
}

// screen reads the session's virtual terminal. Its text is raw: what an
// assertion matches. Only redacted text, from redacted, may leave the
// process.
func (s *consoleSession) screen(ctx context.Context) (console.Screen, error) {
	return s.conn.ReadScreen(ctx, s.vt)
}

// rawText is the screen's text as shown, rows joined with '\n' and
// trailing empty rows dropped, laid out as redacted lays it out. It is
// for matching only: it may hold a secret.
func rawText(sc console.Screen) string {
	return strings.TrimRight(sc.Text(), "\n")
}

// redacted is the screen's text cleared of the secrets typed on the
// node's console and of the run's secrets: the only form of the screen
// that is reported, recorded or logged.
func (s *consoleSession) redacted(sc console.Screen) string {
	return console.RedactScreen(sc, s.secretValues())
}

// secretValues are the values the session's screen text is cleared of:
// those typed on the node's console, and the run's secrets. A value with
// a line break or tab is never shown whole, so its parts are given.
func (s *consoleSession) secretValues() []string {
	var out []string
	if s.redactor != nil {
		out = append(out, s.redactor.Secrets()...)
	}
	if s.secrets != nil {
		for _, v := range s.secrets() {
			out = append(out, strings.FieldsFunc(v, func(c rune) bool { return c == '\n' || c == '\r' || c == '\t' })...)
		}
	}
	// Longest first, so a value that holds another is cleared whole
	sort.SliceStable(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// Screenshot implements engine.ScreenshotSession, for capture.screenshot:
// the whole display, as QEMU shows it.
func (s *consoleSession) Screenshot(ctx context.Context, req engine.ScreenshotRequest) (*engine.Shot, error) {
	if req.FullPage || req.Target != nil {
		return nil, errors.New("full_page and target are for browser pages: a console's screenshot is of its whole display")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, consoleEvidenceTimeout)
	defer cancel()
	png, err := s.conn.Screenshot(ctx)
	if err != nil {
		return nil, err
	}
	return &engine.Shot{PNG: png}, nil
}

// StepEnded implements engine.StepWatcher: a failed step that used the
// session leaves the text of its screen, console/<stem>-failure.txt,
// redacted.
func (s *consoleSession) StepEnded(ctx context.Context, end engine.StepEnd) ([]engine.StepEvidence, error) {
	if !end.Used || end.Evidence == nil || !failing(end.Status) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, consoleEvidenceTimeout)
	defer cancel()
	sc, err := s.screen(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the screen for the step's evidence: %w", err)
	}
	text := s.redacted(sc)
	path, err := end.Evidence.AddEvidence(fmt.Sprintf("console/%s-failure.txt", end.Stem), []byte(text+"\n"), engine.EvidenceScreen)
	if err != nil {
		return nil, err
	}
	return []engine.StepEvidence{{Kind: engine.EvidenceScreen, Name: "failure", Path: path, Session: s.name}}, nil
}

// Close releases the session's connection to QEMU.
func (s *consoleSession) Close() error {
	return s.conn.Close()
}

var (
	consoleSessionParam = engine.Param{Name: procedure.SessionParam, Type: engine.ParamString, Required: true,
		Description: "The console session the step runs in."}
	consoleTimeoutParam = engine.Param{Name: "timeout", Type: engine.ParamDuration,
		Description: "How long the keys may take to go out (default 60s)."}
)

// consoleActions are console.type and console.press.
func consoleActions() []engine.Action {
	return []engine.Action{
		{
			Name:        "console.type",
			Description: "Types text on the console, as a US keyboard would: a newline presses Enter and a tab Tab. Text from a secret is never recorded, and is cleared from the screen text DART reports.",
			Params: []engine.Param{
				{Name: "text", Type: engine.ParamString, Required: true, Description: "The text to type."},
				consoleSessionParam, consoleTimeoutParam,
			},
			Observes: procedure.SessionTypeConsole,
			Session:  procedure.SessionTypeConsole,
			Check: func(p engine.Params) []engine.Problem {
				if s, ok := p["text"].(string); ok && !procedure.HasReferences(s) {
					if _, err := console.TypeString(s); err != nil {
						return []engine.Problem{{Param: "text", Message: err.Error()}}
					}
				}
				return nil
			},
			Run: runConsoleType,
		},
		{
			Name:        "console.press",
			Description: "Presses keys on the console, one after another: each a key or chord, such as ret, f2, ctrl-c or ctrl-alt-delete.",
			Params: []engine.Param{
				{Name: "keys", Type: engine.ParamAny, Required: true, Description: "A key, or a list of keys, as the console step names them: ret, esc, tab, up, f2, ctrl-c, alt-f2, ctrl-alt-delete."},
				consoleSessionParam, consoleTimeoutParam,
			},
			Observes: procedure.SessionTypeConsole,
			Session:  procedure.SessionTypeConsole,
			Check: func(p engine.Params) []engine.Problem {
				if v, ok := p["keys"]; ok {
					if _, _, err := consoleKeys(v, true); err != nil {
						return []engine.Problem{{Param: "keys", Message: err.Error()}}
					}
				}
				return nil
			},
			Run: runConsolePress,
		},
	}
}

// consoleKeys reads keys: a key spec, or a list of them, as chords. With
// literal set, a reference is left for the run.
func consoleKeys(v any, literal bool) ([]string, [][]string, error) {
	var specs []string
	switch t := v.(type) {
	case string:
		specs = []string{t}
	case []any:
		for _, item := range t {
			s, ok := item.(string)
			if !ok {
				return nil, nil, errors.New("keys must be a key or a list of keys, such as [ctrl-c, ret]")
			}
			specs = append(specs, s)
		}
	case []string:
		specs = t
	default:
		return nil, nil, errors.New("keys must be a key or a list of keys, such as [ctrl-c, ret]")
	}
	if len(specs) == 0 {
		return nil, nil, errors.New("keys must list at least one key")
	}
	chords := make([][]string, 0, len(specs))
	for _, spec := range specs {
		if literal && procedure.HasReferences(spec) {
			continue
		}
		c, err := console.ParseKey(spec)
		if err != nil {
			return nil, nil, fmt.Errorf("key %q: %w", spec, err)
		}
		chords = append(chords, c)
	}
	return specs, chords, nil
}

// stepConsoleSession returns the console session a step names.
func stepConsoleSession(ctx context.Context, step engine.StepContext, p engine.Params) (*consoleSession, error) {
	name, err := p.String(procedure.SessionParam, "")
	if err != nil {
		return nil, err
	}
	if name == "" {
		return nil, errors.New("session is required: name the console session to use")
	}
	if step.Session == nil {
		return nil, fmt.Errorf("session %q: this run has no sessions", name)
	}
	sess, err := step.Session(ctx, name)
	if err != nil {
		return nil, err
	}
	s, ok := sess.(*consoleSession)
	if !ok {
		return nil, fmt.Errorf("session %q is not a console session", name)
	}
	return s, nil
}

// send types chords on the session's console within the step's timeout.
func (s *consoleSession) send(ctx context.Context, p engine.Params, chords [][]string) error {
	timeout, err := p.Duration("timeout", DefaultConsoleTimeout)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn.SendChords(ctx, chords, s.keyDelay, s.hold)
}

func runConsoleType(ctx context.Context, step engine.StepContext, p engine.Params) (*engine.Observation, error) {
	text, err := p.String("text", "")
	if err != nil {
		return nil, err
	}
	s, err := stepConsoleSession(ctx, step, p)
	if err != nil {
		return nil, err
	}
	secret := step.Sensitive != nil && step.Sensitive(text)
	obs := &engine.Observation{Kind: procedure.SessionTypeConsole, Console: &engine.ConsoleRecord{Session: s.name, Node: s.node, Secret: secret}}
	if !secret {
		obs.Console.Text = text
	}
	chords, err := console.TypeString(text)
	if err != nil {
		if secret {
			return obs, errors.New("console.type: the secret has a character a US keyboard cannot type (details withheld)")
		}
		return obs, fmt.Errorf("console.type: %w", err)
	}
	if secret {
		// Recorded before typing: a guest that echoes shows it as it goes.
		// Line breaks and tabs are typed as keys, so each run of text
		// between them is recorded, not the whole, which would take the
		// line breaks of the screen with it
		for _, part := range strings.FieldsFunc(text, func(c rune) bool { return c == '\n' || c == '\r' || c == '\t' }) {
			s.redactor.Add(part)
		}
	}
	start := time.Now()
	err = s.send(ctx, p, chords)
	obs.Console.DurationMS = time.Since(start).Milliseconds()
	if err != nil {
		if secret {
			return obs, fmt.Errorf("console.type: %w", withheld(err))
		}
		return obs, fmt.Errorf("console.type: %w", err)
	}
	return obs, nil
}

// withheld is an error from typing a secret, without its details, which
// could quote it; a timeout or cancellation is still said.
func withheld(err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("typing the secret: %w", context.DeadlineExceeded)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("typing the secret: %w", context.Canceled)
	}
	return errors.New("typing the secret failed (details withheld)")
}

func runConsolePress(ctx context.Context, step engine.StepContext, p engine.Params) (*engine.Observation, error) {
	specs, chords, err := consoleKeys(p["keys"], false)
	if err != nil {
		return nil, err
	}
	s, err := stepConsoleSession(ctx, step, p)
	if err != nil {
		return nil, err
	}
	obs := &engine.Observation{Kind: procedure.SessionTypeConsole, Console: &engine.ConsoleRecord{Session: s.name, Node: s.node, Keys: specs}}
	start := time.Now()
	err = s.send(ctx, p, chords)
	obs.Console.DurationMS = time.Since(start).Milliseconds()
	if err != nil {
		return obs, fmt.Errorf("console.press: %w", err)
	}
	return obs, nil
}

// consoleAssertions is console.text.
func consoleAssertions() []engine.Assertion {
	return []engine.Assertion{{
		Name:        "console.text",
		Description: "The console's screen contains or matches the given text. It reads the live screen, again and again until it passes or its timeout ends, so it also waits, as for a login prompt.",
		Params: []engine.Param{
			{Name: "contains", Type: engine.ParamString, Description: "Text on the screen."},
			{Name: "matches", Type: engine.ParamString, Description: "A regular expression (RE2) the screen's text matches; (?m) makes ^ and $ match at each line."},
			{Name: procedure.SessionParam, Type: engine.ParamString, Description: "The console session whose screen to read: by default the step's own."},
			{Name: "timeout", Type: engine.ParamDuration, Description: "How long to keep looking before it fails (default 5s). At a decision point the decision's own timeout applies instead."},
		},
		OneOf: [][]string{{"contains", "matches"}},
		Check: func(p engine.Params) []engine.Problem {
			if s, ok := p["matches"].(string); ok && !procedure.HasReferences(s) {
				if _, err := regexp.Compile(s); err != nil {
					return []engine.Problem{{Param: "matches", Message: fmt.Sprintf("matches is not a valid regular expression: %v", err)}}
				}
			}
			return nil
		},
		LiveEval: evalConsoleText,
		Session:  procedure.SessionTypeConsole,
	}}
}

// evalConsoleText reads the screen until it shows the text, or, when it
// may not wait or its timeout ends, gives the last read's verdict. Each
// read is bounded by the timeout, so a guest that does not answer cannot
// stretch it.
func evalConsoleText(ctx context.Context, live engine.LiveContext, p engine.Params) engine.Verdict {
	name, err := p.String(procedure.SessionParam, "")
	if err != nil {
		return engine.Verdict{Err: err}
	}
	if name == "" {
		if o := live.Observation; o != nil && o.Console != nil {
			name = o.Console.Session
		}
	}
	if name == "" {
		return engine.Verdict{Err: errors.New("session is required: the step runs in no console session, so name the one to read")}
	}
	sess, err := live.Open(ctx, name)
	if err != nil {
		return engine.Verdict{Err: err}
	}
	s, ok := sess.(*consoleSession)
	if !ok {
		return engine.Verdict{Err: fmt.Errorf("session %q is not a console session", name)}
	}
	timeout, err := p.Duration("timeout", DefaultAssertTimeout)
	if err != nil {
		return engine.Verdict{Err: err}
	}
	var expected string
	var match func(string) bool
	switch {
	case p.Has("contains"):
		want, err := p.String("contains", "")
		if err != nil {
			return engine.Verdict{Err: err}
		}
		expected, match = fmt.Sprintf("screen containing %q", want), func(t string) bool { return strings.Contains(t, want) }
	case p.Has("matches"):
		pat, err := p.String("matches", "")
		if err != nil {
			return engine.Verdict{Err: err}
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return engine.Verdict{Err: fmt.Errorf("matches is not a valid regular expression: %w", err)}
		}
		expected, match = "screen matching "+pat, re.MatchString
	default:
		return engine.Verdict{Err: errors.New("give contains or matches")}
	}
	deadline := time.Now().Add(timeout)
	if !live.Wait {
		// One look, but not one that hangs: the decision polls
		deadline = time.Now().Add(consolePoll * 4)
	}
	var lastErr error
	// The last screen read, raw: it is redacted before it is reported
	var last console.Screen
	read := false
	for {
		readCtx, cancel := context.WithDeadline(ctx, deadline)
		sc, err := s.screen(readCtx)
		cancel()
		if ctx.Err() != nil {
			return engine.Verdict{Err: ctx.Err()}
		}
		switch {
		case err == nil:
			read, last, lastErr = true, sc, nil
			// Matched raw, so a secret that shares text with what is
			// expected does not hide it
			if match(rawText(sc)) {
				return engine.Verdict{Passed: true, Expected: expected, Actual: "on screen"}
			}
		case read && errors.Is(err, context.DeadlineExceeded):
			// A read the timeout cut short says nothing about the screen
			// already read
		default:
			lastErr = err
		}
		if !live.Wait || !time.Now().Add(consolePoll).Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return engine.Verdict{Err: ctx.Err()}
		case <-time.After(consolePoll):
		}
	}
	v := engine.Verdict{Expected: expected}
	if !read {
		v.Actual = "the screen could not be read"
		v.Message = fmt.Sprintf("reading vt%d: %v", s.vt, lastErr)
		return v
	}
	v.Actual = fmt.Sprintf("screen (vt%d):\n%s", s.vt, s.redacted(last))
	if live.Wait {
		v.Message = fmt.Sprintf("still so after %s", timeout)
		if lastErr != nil {
			v.Message += fmt.Sprintf("; the last read failed: %v", lastErr)
		}
	}
	return v
}
