package console

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/artifacts"
)

// Session is the console surface the action runner drives: keyboard input,
// screen text and screenshots of one guest.
type Session interface {
	// SendChords types chords and returns once every key is released.
	SendChords(ctx context.Context, chords [][]string, keyDelay, holdTime time.Duration) error
	// ReadScreen returns the text of virtual terminal vt.
	ReadScreen(ctx context.Context, vt int) (Screen, error)
	// Screenshot returns the display as PNG.
	Screenshot(ctx context.Context) ([]byte, error)
}

// ActionKind names what an action does. Its value is the YAML verb.
type ActionKind string

// The action verbs.
const (
	WaitForText  ActionKind = "wait_for_text"
	WaitForRegex ActionKind = "wait_for_regex"
	AssertText   ActionKind = "assert_text"
	AssertRegex  ActionKind = "assert_regex"
	Keys         ActionKind = "keys"
	Type         ActionKind = "type"
	Screenshot   ActionKind = "screenshot"
	Sleep        ActionKind = "sleep"
)

// actionModifiers lists the keys each verb accepts besides itself.
var actionModifiers = map[ActionKind][]string{
	WaitForText:  {"timeout"},
	WaitForRegex: {"timeout"},
	AssertText:   nil,
	AssertRegex:  nil,
	Keys:         nil,
	Type:         {"sensitive"},
	Screenshot:   nil,
	Sleep:        nil,
}

// Action is one parsed console action.
type Action struct {
	Kind ActionKind
	// Text is the text to find (wait_for_text, assert_text), the pattern
	// source (wait_for_regex, assert_regex) or the text to type (type).
	Text string
	// Regex is the compiled pattern for the regex verbs.
	Regex *regexp.Regexp
	// Keys are the key specifications of a keys action, as written.
	Keys []string
	// Chords are the qcode chords to send for keys and type.
	Chords [][]string
	// Sensitive hides a type action's text from every description and
	// error.
	Sensitive bool
	// ID is a screenshot action's artifact id.
	ID string
	// Duration is a sleep action's length.
	Duration time.Duration
	// Timeout bounds a wait; zero means RunOptions.Timeout.
	Timeout time.Duration
}

// IsCheck reports whether the action verifies the screen (a wait or an
// assert) rather than acting on the guest.
func (a Action) IsCheck() bool {
	switch a.Kind {
	case WaitForText, WaitForRegex, AssertText, AssertRegex:
		return true
	}
	return false
}

// Description summarizes the action for output. A sensitive type action
// never includes its text.
func (a Action) Description() string {
	switch a.Kind {
	case WaitForText:
		return fmt.Sprintf("wait for text %q", a.Text)
	case WaitForRegex:
		return fmt.Sprintf("wait for regex %q", a.Text)
	case AssertText:
		return fmt.Sprintf("assert text %q", a.Text)
	case AssertRegex:
		return fmt.Sprintf("assert regex %q", a.Text)
	case Keys:
		return "keys " + strings.Join(a.Keys, ", ")
	case Type:
		if a.Sensitive {
			return "type (sensitive)"
		}
		return fmt.Sprintf("type %q", a.Text)
	case Screenshot:
		return "screenshot " + a.ID
	case Sleep:
		return "sleep " + a.Duration.String()
	}
	return string(a.Kind)
}

// ParseActions parses a YAML actions list. Each entry is a map with exactly
// one verb and only the modifiers that verb accepts:
//
//   - wait_for_text: "login:"     # optional timeout: <seconds>
//   - wait_for_regex: "^\\$ $"    # optional timeout: <seconds>
//   - assert_text: "Welcome"
//   - assert_regex: "v[0-9]+"
//   - keys: [ctrl-alt-delete]
//   - type: "ubuntu\n"            # optional sensitive: true
//   - screenshot: login-screen
//   - sleep: 2
//
// Errors name the entry by its 1-based position.
func ParseActions(items []interface{}) ([]Action, error) {
	if len(items) == 0 {
		return nil, errors.New("must list at least one action")
	}
	actions := make([]Action, 0, len(items))
	for i, item := range items {
		a, err := parseAction(item)
		if err != nil {
			return nil, fmt.Errorf("entry %d: %w", i+1, err)
		}
		actions = append(actions, a)
	}
	return actions, nil
}

func parseAction(item interface{}) (Action, error) {
	m, ok := item.(map[string]interface{})
	if !ok {
		return Action{}, fmt.Errorf("must be a map with one action such as wait_for_text or keys (got %T)", item)
	}

	var verbs []string
	for key := range m {
		if _, isVerb := actionModifiers[ActionKind(key)]; isVerb {
			verbs = append(verbs, key)
		}
	}
	sort.Strings(verbs)
	switch len(verbs) {
	case 0:
		return Action{}, fmt.Errorf("no action found (keys: %s; actions: %s)", strings.Join(sortedKeys(m), ", "), verbList())
	case 1:
	default:
		return Action{}, fmt.Errorf("has more than one action (%s); write each as its own entry", strings.Join(verbs, ", "))
	}
	kind := ActionKind(verbs[0])
	for _, key := range sortedKeys(m) {
		if key == string(kind) {
			continue
		}
		allowed := actionModifiers[kind]
		if !slices.Contains(allowed, key) {
			if len(allowed) == 0 {
				return Action{}, fmt.Errorf("unknown key %q: %s takes no other keys", key, kind)
			}
			return Action{}, fmt.Errorf("unknown key %q: %s accepts %s", key, kind, strings.Join(allowed, ", "))
		}
	}

	a := Action{Kind: kind}
	value := m[string(kind)]
	var err error
	switch kind {
	case WaitForText, AssertText:
		a.Text, err = nonEmptyString(kind, value)
	case WaitForRegex, AssertRegex:
		if a.Text, err = nonEmptyString(kind, value); err == nil {
			if a.Regex, err = regexp.Compile(a.Text); err != nil {
				err = fmt.Errorf("%s: invalid regex: %w", kind, err)
			}
		}
	case Keys:
		err = a.parseKeys(value)
	case Type:
		err = a.parseType(value, m)
	case Screenshot:
		if a.ID, err = nonEmptyString(kind, value); err == nil {
			err = artifacts.ValidateID(a.ID)
		}
	case Sleep:
		a.Duration, err = positiveSeconds(string(kind), value)
	}
	if err != nil {
		return Action{}, err
	}

	if raw, ok := m["timeout"]; ok {
		if a.Timeout, err = positiveSeconds("timeout", raw); err != nil {
			return Action{}, err
		}
	}
	return a, nil
}

func (a *Action) parseKeys(value interface{}) error {
	list, ok := value.([]interface{})
	if !ok || len(list) == 0 {
		return fmt.Errorf("keys must be a non-empty list of key names such as [ctrl-alt-delete, ret] (got %T)", value)
	}
	for _, raw := range list {
		spec, ok := raw.(string)
		if !ok {
			return fmt.Errorf("keys entry must be a string (got %T)", raw)
		}
		chord, err := ParseKey(spec)
		if err != nil {
			return err
		}
		a.Keys = append(a.Keys, spec)
		a.Chords = append(a.Chords, chord)
	}
	return nil
}

func (a *Action) parseType(value interface{}, m map[string]interface{}) error {
	if raw, ok := m["sensitive"]; ok {
		b, ok := raw.(bool)
		if !ok {
			return fmt.Errorf("sensitive must be a boolean (got %T)", raw)
		}
		a.Sensitive = b
	}
	text, ok := value.(string)
	if !ok || text == "" {
		return fmt.Errorf("type must be a non-empty string (got %T)", value)
	}
	chords, err := TypeString(text)
	if err != nil {
		if a.Sensitive {
			// The error names the character; a sensitive value must not
			// leak through a config error either
			return errors.New("type: sensitive text contains a character with no US key mapping")
		}
		return err
	}
	a.Text = text
	a.Chords = chords
	return nil
}

func nonEmptyString(kind ActionKind, value interface{}) (string, error) {
	s, ok := value.(string)
	if !ok || s == "" {
		return "", fmt.Errorf("%s must be a non-empty string (got %T)", kind, value)
	}
	return s, nil
}

func positiveSeconds(key string, value interface{}) (time.Duration, error) {
	var f float64
	switch v := value.(type) {
	case int:
		f = float64(v)
	case int64:
		f = float64(v)
	case float64:
		f = v
	default:
		return 0, fmt.Errorf("%s must be a number of seconds (got %T)", key, value)
	}
	if f <= 0 {
		return 0, fmt.Errorf("%s must be positive (got %v)", key, value)
	}
	return time.Duration(f * float64(time.Second)), nil
}

func sortedKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func verbList() string {
	verbs := make([]string, 0, len(actionModifiers))
	for k := range actionModifiers {
		verbs = append(verbs, string(k))
	}
	sort.Strings(verbs)
	return strings.Join(verbs, ", ")
}

// RunOptions configures Run.
type RunOptions struct {
	// VT is the virtual terminal whose text waits and asserts read.
	VT int
	// KeyDelay and HoldTime pace keys and type actions; see SendChords.
	KeyDelay time.Duration
	HoldTime time.Duration
	// PollInterval is the pause between screen reads while waiting.
	PollInterval time.Duration
	// Timeout bounds a wait that sets no timeout of its own.
	Timeout time.Duration
	// ArtifactName maps a screenshot id to the id it is saved under; nil
	// keeps the id.
	ArtifactName func(id string) string
	// OnStart, when set, is called before each action with its 1-based
	// index and description, for progress output.
	OnStart func(index int, description string)
	// Redactor collects the values of sensitive type actions and removes
	// them, and any values it already holds, from every screen text in the
	// results. Callers driving a node pass the node's redactor, so values
	// stay hidden across action lists; nil means Run uses a new one.
	Redactor *Redactor
}

// ActionResult is the outcome of one action.
type ActionResult struct {
	// Index is the action's 1-based position.
	Index int
	// Action is the action that ran.
	Action Action
	// Description is Action.Description().
	Description string
	// Passed is true when the action did what it should.
	Passed bool
	// Detail explains a failed check, including the last screen text, with
	// trailing empty rows dropped and sensitive values redacted.
	Detail string
	// Err is set when the action could not be carried out, as opposed to a
	// check that ran and did not match.
	Err error
	// Screen is the last screen text a check read, when it read one, with
	// sensitive values redacted.
	Screen string
	// Artifact is the path a screenshot was saved to.
	Artifact string
	// Duration is how long the action took.
	Duration time.Duration
}

// Run performs actions in order and returns one result per action run. It
// stops after the first action that fails, so later keystrokes never go to
// a screen in an unexpected state. Waits poll the screen until the text
// matches or their timeout passes; a read error counts as "not ready yet",
// which is what a guest that is rebooting looks like. Asserts read once.
// store may be nil when no action takes a screenshot.
//
// Values typed with sensitive set are redacted from every screen text in
// the results, in Screen and in Detail, from the moment they are typed.
func Run(ctx context.Context, s Session, store artifacts.Store, actions []Action, opts RunOptions) []ActionResult {
	if opts.Redactor == nil {
		opts.Redactor = &Redactor{}
	}
	results := make([]ActionResult, 0, len(actions))
	for i, a := range actions {
		start := time.Now()
		r := ActionResult{Index: i + 1, Action: a, Description: a.Description()}
		if opts.OnStart != nil {
			opts.OnStart(r.Index, r.Description)
		}
		// Everything but waits and sleeps is bounded by the default timeout,
		// so a console that never comes back cannot hang the run
		actx, cancel := ctx, context.CancelFunc(func() {})
		if a.Kind != WaitForText && a.Kind != WaitForRegex && a.Kind != Sleep && opts.Timeout > 0 {
			actx, cancel = context.WithTimeout(ctx, opts.Timeout)
		}
		switch {
		case a.Kind == WaitForText || a.Kind == WaitForRegex:
			runWait(ctx, s, a, opts, &r)
		case a.IsCheck():
			runAssert(actx, s, a, opts, &r)
		case a.Kind == Keys:
			r.Err = s.SendChords(actx, a.Chords, opts.KeyDelay, opts.HoldTime)
		case a.Kind == Type:
			if a.Sensitive {
				// Recorded before sending: a partly typed value may
				// already be echoed when the send fails
				opts.Redactor.Add(a.Text)
			}
			if err := s.SendChords(actx, a.Chords, opts.KeyDelay, opts.HoldTime); err != nil {
				r.Err = err
				if a.Sensitive {
					r.Err = redactedError(err)
				}
			}
		case a.Kind == Screenshot:
			r.Artifact, r.Err = takeScreenshot(actx, s, store, a.ID, opts)
		case a.Kind == Sleep:
			r.Err = sleepFor(ctx, a.Duration)
		default:
			r.Err = fmt.Errorf("unknown action %q", a.Kind)
		}
		cancel()
		if !a.IsCheck() {
			r.Passed = r.Err == nil
		}
		r.Duration = time.Since(start)
		results = append(results, r)
		if !r.Passed {
			break
		}
	}
	return results
}

// redactedError keeps only what is safe to show about a failed sensitive
// type action: send errors name the keys, which spell out the text.
func redactedError(err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("typing sensitive text: %w", context.DeadlineExceeded)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("typing sensitive text: %w", context.Canceled)
	}
	return errors.New("typing sensitive text failed (details withheld)")
}

func (a Action) matches(text string) bool {
	if a.Regex != nil {
		return a.Regex.MatchString(text)
	}
	return strings.Contains(text, a.Text)
}

func runWait(ctx context.Context, s Session, a Action, opts RunOptions, r *ActionResult) {
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = opts.Timeout
	}
	deadline := time.Now().Add(timeout)
	var lastErr error
	haveScreen := false
	var lastRaw string
	for {
		// Each read is bounded by the wait's deadline: a guest command that
		// hangs must not stretch the wait past its timeout
		readCtx, cancel := context.WithDeadline(ctx, deadline)
		screen, err := s.ReadScreen(readCtx, opts.VT)
		cancel()
		if err == nil {
			lastErr = nil
			haveScreen = true
			lastRaw = screen.Text()
			r.Screen = opts.Redactor.Redact(lastRaw)
			if a.matches(lastRaw) {
				r.Passed = true
				return
			}
		} else {
			lastErr = err
		}
		if ctx.Err() != nil {
			r.Err = ctx.Err()
			return
		}
		if !time.Now().Add(opts.PollInterval).Before(deadline) {
			break
		}
		if err := sleepFor(ctx, opts.PollInterval); err != nil {
			r.Err = err
			return
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s: not found within %s", r.Description, timeout)
	if lastErr != nil {
		fmt.Fprintf(&b, "; last read error: %v", lastErr)
	}
	if haveScreen {
		fmt.Fprintf(&b, "\nlast screen (vt%d):\n%s", opts.VT, strings.TrimRight(lastRaw, "\n"))
	} else {
		b.WriteString("; the screen was never read")
	}
	r.Detail = opts.Redactor.Redact(b.String())
}

func runAssert(ctx context.Context, s Session, a Action, opts RunOptions, r *ActionResult) {
	screen, err := s.ReadScreen(ctx, opts.VT)
	if err != nil {
		r.Detail = opts.Redactor.Redact(fmt.Sprintf("%s: reading the screen failed: %v", r.Description, err))
		return
	}
	raw := screen.Text()
	r.Screen = opts.Redactor.Redact(raw)
	if a.matches(raw) {
		r.Passed = true
		return
	}
	r.Detail = opts.Redactor.Redact(fmt.Sprintf("%s: not on screen\nscreen (vt%d):\n%s",
		r.Description, opts.VT, strings.TrimRight(raw, "\n")))
}

func takeScreenshot(ctx context.Context, s Session, store artifacts.Store, id string, opts RunOptions) (string, error) {
	if store == nil {
		return "", errors.New("screenshot: no artifact store is configured")
	}
	if opts.ArtifactName != nil {
		id = opts.ArtifactName(id)
	}
	png, err := s.Screenshot(ctx)
	if err != nil {
		return "", fmt.Errorf("screenshot %s: %w", id, err)
	}
	path, err := store.Save(id, "png", png)
	if err != nil {
		return "", fmt.Errorf("screenshot %s: %w", id, err)
	}
	return path, nil
}
