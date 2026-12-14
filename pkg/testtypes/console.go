package testtypes

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/console"
	"github.com/bgrewell/dart/internal/eval"
	"github.com/bgrewell/dart/internal/formatters"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
)

var _ ifaces.Test = &ConsoleTest{}
var _ artifacts.Producer = &ConsoleTest{}

// failureShotTimeout bounds the best-effort screenshot taken when a console
// test fails.
const failureShotTimeout = 60 * time.Second

// ConsoleTest drives a VM's console through a list of actions. Each wait
// and assert becomes one check, keyed "NN <description>" in run order;
// keys, type, screenshot and sleep failures are test errors. The run stops
// at the first failure, and a failure screenshot is saved when the run has
// an artifact store.
type ConsoleTest struct {
	BaseTest
	console ifaces.ConsoleCapable
	actions []console.Action
	opts    console.RunOptions
	store   artifacts.Store
}

// newConsoleTest takes the console step's options: vt, key_delay_ms,
// hold_time_ms, poll_interval, timeout and actions.
func newConsoleTest(base BaseTest, opts map[string]interface{}) (ifaces.Test, error) {
	// Retrying would resend every keystroke into a screen already changed
	// by the first attempt
	if base.retryTimeout > 0 {
		return nil, fmt.Errorf("retry is not supported on console tests (test %q): a retry would send the keystrokes again; use wait_for_text with a timeout instead", base.name)
	}

	vt, err := optInt(base.name, opts, "vt", 1)
	if err != nil {
		return nil, err
	}
	if vt < 1 || vt > 63 {
		return nil, fmt.Errorf("vt must be between 1 and 63 in test %q (got %d)", base.name, vt)
	}
	keyDelay, err := optInt(base.name, opts, "key_delay_ms", 0)
	if err != nil {
		return nil, err
	}
	if keyDelay < 0 || keyDelay > int(console.MaxKeyDelay/time.Millisecond) {
		return nil, fmt.Errorf("key_delay_ms must be between 0 and %d in test %q (got %d)",
			console.MaxKeyDelay/time.Millisecond, base.name, keyDelay)
	}
	hold, err := optInt(base.name, opts, "hold_time_ms", int(console.DefaultHoldTime/time.Millisecond))
	if err != nil {
		return nil, err
	}
	if !holdInRange(hold) {
		return nil, fmt.Errorf("hold_time_ms must be between %d and %d in test %q (got %d)%s",
			console.MinHoldTime/time.Millisecond, console.MaxHoldTime/time.Millisecond, base.name, hold, holdReason(hold))
	}
	poll, err := optFloat(base.name, opts, "poll_interval", 1)
	if err != nil {
		return nil, err
	}
	if poll <= 0 {
		return nil, fmt.Errorf("poll_interval must be positive in test %q", base.name)
	}
	timeout, err := optFloat(base.name, opts, "timeout", 60)
	if err != nil {
		return nil, err
	}
	if timeout <= 0 {
		return nil, fmt.Errorf("timeout must be positive in test %q", base.name)
	}

	noteOption("actions")
	raw, ok := opts["actions"]
	if !ok {
		return nil, fmt.Errorf("actions is required in test %q", base.name)
	}
	list, ok := raw.([]interface{})
	if !ok {
		return nil, fmt.Errorf("actions must be a list in test %q (got %T)", base.name, raw)
	}
	actions, err := console.ParseActions(list)
	if err != nil {
		return nil, fmt.Errorf("actions %v in test %q", err, base.name)
	}

	capable, ok := base.node.(ifaces.ConsoleCapable)
	if !ok {
		return nil, fmt.Errorf("node %q does not support console (supported: %s, with console: {qmp: true}) in test %q",
			base.nodeName, nodetypes.SupportingTypes(nodetypes.CapabilityConsole), base.name)
	}
	if !capable.ConsoleEnabled() {
		return nil, fmt.Errorf("node %q does not have the console enabled in test %q: add console: {qmp: true} to the node's options",
			base.nodeName, base.name)
	}

	t := &ConsoleTest{
		BaseTest: base,
		console:  capable,
		actions:  actions,
		opts: console.RunOptions{
			VT:           vt,
			KeyDelay:     time.Duration(keyDelay) * time.Millisecond,
			HoldTime:     time.Duration(hold) * time.Millisecond,
			PollInterval: time.Duration(poll * float64(time.Second)),
			Timeout:      time.Duration(timeout * float64(time.Second)),
		},
	}
	t.opts.ArtifactName = t.artifactName
	return t, nil
}

func (t *ConsoleTest) useArtifactStore(store artifacts.Store) {
	t.store = store
}

func (t *ConsoleTest) artifactName(id string) string {
	return artifacts.Name(id, t.nodeName, t.expanded)
}

// failureShotID is the id of the screenshot saved when the test fails.
func (t *ConsoleTest) failureShotID() string {
	slug := artifacts.Slugify(t.name)
	if slug == "" {
		slug = "test"
	}
	return t.artifactName(slug + "-failure")
}

// ArtifactRefs lists the screenshots the test may save, including its
// failure screenshot, for the suite-wide duplicate check.
func (t *ConsoleTest) ArtifactRefs() []artifacts.Ref {
	owner := fmt.Sprintf("test %q", t.name)
	loc := t.loc
	if l, ok := t.optionLocs["actions"]; ok {
		loc = l
	}
	var refs []artifacts.Ref
	for _, a := range t.actions {
		if a.Kind == console.Screenshot {
			refs = append(refs, artifacts.Ref{ID: t.artifactName(a.ID), Owner: owner, Loc: loc})
		}
	}
	return append(refs, artifacts.Ref{ID: t.failureShotID(), Owner: owner + " (failure screenshot)", Loc: t.loc})
}

// Run runs the test's setup commands, the actions and its teardown
// commands, reporting each wait and assert as a check.
func (t *ConsoleTest) Run(updater formatters.TestCompleter) (map[string]*eval.EvaluateResult, error) {
	updater.Update("preparing")
	for _, cmd := range t.setup {
		if _, err := t.node.Execute(cmd); err != nil {
			updater.Error()
			return nil, err
		}
	}

	results, passed, runErr := t.runActions(updater)

	updater.Update("cleanup")
	var teardownErr error
	for _, cmd := range t.teardown {
		if _, err := t.node.Execute(cmd); err != nil {
			teardownErr = err
			break
		}
	}

	switch {
	case runErr != nil:
		updater.Error()
		return results, runErr
	case teardownErr != nil:
		updater.Error()
		return results, teardownErr
	}
	updater.Complete(passed)
	return results, nil
}

// runActions runs the actions and converts their outcome into checks, or
// an error for an action that could not be carried out.
func (t *ConsoleTest) runActions(updater formatters.TestCompleter) (map[string]*eval.EvaluateResult, []bool, error) {
	session, err := t.console.OpenConsole()
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = session.Close() }()

	opts := t.opts
	opts.OnStart = func(index int, description string) {
		updater.Update(fmt.Sprintf("%d/%d %s", index, len(t.actions), description))
	}
	// The node's redactor: a sensitive value typed by an earlier step or
	// test on this node may still be on screen, and the value this test
	// types must stay hidden from later ones and from the reads below
	redactor := t.console.ConsoleRedactor()
	opts.Redactor = redactor
	ran := console.Run(context.Background(), session, t.store, t.actions, opts)

	width := max(2, len(strconv.Itoa(len(t.actions))))
	results := map[string]*eval.EvaluateResult{}
	var passed []bool
	var failed *console.ActionResult
	for i := range ran {
		r := &ran[i]
		if !r.Passed && failed == nil {
			failed = r
		}
		if !r.Action.IsCheck() {
			continue
		}
		key := fmt.Sprintf("%0*d %s", width, r.Index, r.Description)
		details := r.Detail
		if r.Passed {
			details = "found on screen"
		}
		results[key] = &eval.EvaluateResult{Passed: r.Passed, Details: details}
		passed = append(passed, r.Passed)
	}
	if failed == nil {
		return results, passed, nil
	}

	// The screen is read once more for an action error's message, and to
	// decide whether a failure screenshot is safe to take: it cannot be
	// redacted, so it is skipped when the screen may show a sensitive value
	var screen string
	var screenErr error
	if !failed.Action.IsCheck() || redactor.Active() {
		screen, screenErr = t.screenText(session)
	}
	var note string
	if redactor.Active() && (screenErr != nil || redactor.Contains(screen)) {
		note = failureShotSkipped
	} else {
		note = t.saveFailureShot(session)
	}
	if failed.Action.IsCheck() {
		key := fmt.Sprintf("%0*d %s", width, failed.Index, failed.Description)
		if note != "" {
			results[key].Details = fmt.Sprintf("%s\n%s", results[key].Details, note)
		}
		return results, passed, nil
	}

	// An action that could not be carried out is an error; the screen
	// shows what the console was doing when it happened
	msg := fmt.Sprintf("action %d (%s): %v", failed.Index, failed.Description, failed.Err)
	if shown := console.ReportScreen(redactor, screen); screenErr == nil && shown != "" {
		msg += fmt.Sprintf("\nscreen (vt%d):\n%s", t.opts.VT, shown)
	}
	if note != "" {
		msg += "\n" + note
	}
	return results, passed, errors.New(msg)
}

// saveFailureShot saves a screenshot of the failed state, best effort, and
// returns a line describing where it went or why it did not.
func (t *ConsoleTest) saveFailureShot(session ifaces.ConsoleSession) string {
	if t.store == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), failureShotTimeout)
	defer cancel()
	png, err := session.Screenshot(ctx)
	if err != nil {
		return fmt.Sprintf("failure screenshot not saved: %v", err)
	}
	path, err := artifacts.SaveFailure(t.store, t.failureShotID(), "png", png)
	if err != nil {
		return fmt.Sprintf("failure screenshot not saved: %v", err)
	}
	return "failure screenshot: " + path
}

// failureShotSkipped replaces the failure screenshot note when the screen
// may show a value typed with sensitive set.
const failureShotSkipped = "failure screenshot skipped: screen may show a sensitive value"

// screenText reads the screen once, unredacted. Callers redact it with
// console.ReportScreen before it goes into a message.
func (t *ConsoleTest) screenText(session ifaces.ConsoleSession) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), t.opts.Timeout)
	defer cancel()
	screen, err := session.ReadScreen(ctx, t.opts.VT)
	if err != nil {
		return "", err
	}
	return screen.Text(), nil
}

// holdReason explains the hold_time_ms cap in its error; only a hold over
// the cap needs a reason.
func holdReason(ms int) string {
	if time.Duration(ms)*time.Millisecond <= console.MaxHoldTime {
		return ""
	}
	return ": a key held longer than about 250ms starts auto-repeating on the Linux console"
}

func holdInRange(ms int) bool {
	d := time.Duration(ms) * time.Millisecond
	return d >= console.MinHoldTime && d <= console.MaxHoldTime
}
