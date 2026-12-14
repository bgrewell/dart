package steptypes

import (
	"context"
	"fmt"
	"time"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/console"
	"github.com/bgrewell/dart/internal/formatters"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
)

var _ ifaces.Step = &ConsoleStep{}
var _ artifacts.Producer = &ConsoleStep{}

// ConsoleStep drives a VM's console through a list of actions: waiting for
// and asserting screen text, typing, sending keys, taking screenshots and
// sleeping. It fails on the first action that fails. Supported on nodes
// implementing ifaces.ConsoleCapable with the console turned on.
type ConsoleStep struct {
	BaseStep
	node       ifaces.ConsoleCapable
	actions    []console.Action
	opts       console.RunOptions
	store      artifacts.Store
	expanded   bool
	actionsLoc config.SourceLocation
}

// newConsoleStep parses vt (1-63, default 1), key_delay_ms (0-5000,
// default 0), hold_time_ms (10-200, default 50), poll_interval and timeout
// in seconds (defaults 1 and 60) and the required actions list.
func newConsoleStep(c *config.StepConfig, node ifaces.Node) (ifaces.Step, error) {
	vt, err := optInt(c, "vt", 1)
	if err != nil {
		return nil, err
	}
	if vt < 1 || vt > 63 {
		return nil, optionError(c, "vt must be between 1 and 63 in step %q (got %d)", c.Name, vt)
	}
	keyDelay, err := optInt(c, "key_delay_ms", 0)
	if err != nil {
		return nil, err
	}
	if keyDelay < 0 || keyDelay > int(console.MaxKeyDelay/time.Millisecond) {
		return nil, optionError(c, "key_delay_ms must be between 0 and %d in step %q (got %d)",
			console.MaxKeyDelay/time.Millisecond, c.Name, keyDelay)
	}
	hold, err := optInt(c, "hold_time_ms", int(console.DefaultHoldTime/time.Millisecond))
	if err != nil {
		return nil, err
	}
	if !holdInRange(hold) {
		return nil, optionError(c, "hold_time_ms must be between %d and %d in step %q (got %d)%s",
			console.MinHoldTime/time.Millisecond, console.MaxHoldTime/time.Millisecond, c.Name, hold, holdReason(hold))
	}
	poll, err := optFloat(c, "poll_interval", 1)
	if err != nil {
		return nil, err
	}
	if poll <= 0 {
		return nil, optionError(c, "poll_interval must be positive in step %q", c.Name)
	}
	timeout, err := optFloat(c, "timeout", 60)
	if err != nil {
		return nil, err
	}
	if timeout <= 0 {
		return nil, optionError(c, "timeout must be positive in step %q", c.Name)
	}

	noteOption("actions")
	raw, ok := c.Step.Options["actions"]
	if !ok {
		return nil, optionError(c, "actions is required in step %q", c.Name)
	}
	list, ok := raw.([]interface{})
	if !ok {
		return nil, optionError(c, "actions must be a list in step %q (got %T)", c.Name, raw)
	}
	actions, err := console.ParseActions(list)
	if err != nil {
		return nil, optionError(c, "actions %v in step %q", err, c.Name)
	}

	capable, ok := node.(ifaces.ConsoleCapable)
	if !ok {
		return nil, optionError(c, "node %q does not support console (supported: %s, with console: {qmp: true}) in step %q",
			c.Node[0], nodetypes.SupportingTypes(nodetypes.CapabilityConsole), c.Name)
	}
	if !capable.ConsoleEnabled() {
		return nil, optionError(c, "node %q does not have the console enabled in step %q: add console: {qmp: true} to the node's options",
			c.Node[0], c.Name)
	}

	step := &ConsoleStep{
		BaseStep:   baseFor(c),
		node:       capable,
		actions:    actions,
		expanded:   c.Expanded,
		actionsLoc: optionLoc(c, "actions"),
		opts: console.RunOptions{
			VT:           vt,
			KeyDelay:     time.Duration(keyDelay) * time.Millisecond,
			HoldTime:     time.Duration(hold) * time.Millisecond,
			PollInterval: time.Duration(poll * float64(time.Second)),
			Timeout:      time.Duration(timeout * float64(time.Second)),
		},
	}
	step.opts.ArtifactName = step.artifactName
	return step, nil
}

func (s *ConsoleStep) useArtifactStore(store artifacts.Store) {
	s.store = store
}

func (s *ConsoleStep) artifactName(id string) string {
	return artifacts.Name(id, s.nodeName, s.expanded)
}

// ArtifactRefs lists the screenshots the step saves, for the suite-wide
// duplicate check.
func (s *ConsoleStep) ArtifactRefs() []artifacts.Ref {
	var refs []artifacts.Ref
	for _, a := range s.actions {
		if a.Kind == console.Screenshot {
			refs = append(refs, artifacts.Ref{
				ID:    s.artifactName(a.ID),
				Owner: fmt.Sprintf("step %q", s.title),
				Loc:   s.actionsLoc,
			})
		}
	}
	return refs
}

// Run performs the actions in order.
func (s *ConsoleStep) Run(updater formatters.TaskCompleter) error {
	session, err := s.node.OpenConsole()
	if err != nil {
		updater.Error()
		return err
	}
	defer func() { _ = session.Close() }()

	opts := s.opts
	opts.OnStart = func(index int, description string) {
		updater.Update(fmt.Sprintf("%d/%d %s", index, len(s.actions), description))
	}
	// The node's redactor, so values typed here stay hidden from every
	// later console step and test on the node, and earlier ones from here
	opts.Redactor = s.node.ConsoleRedactor()
	results := console.Run(context.Background(), session, s.store, s.actions, opts)
	for _, r := range results {
		if r.Passed {
			continue
		}
		updater.Error()
		if r.Err != nil {
			return fmt.Errorf("action %d (%s): %w", r.Index, r.Description, r.Err)
		}
		return fmt.Errorf("action %d: %s", r.Index, r.Detail)
	}
	updater.Complete()
	return nil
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
