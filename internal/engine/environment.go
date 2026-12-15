package engine

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Environment is what a run executes against: its nodes and platforms,
// set up before the first step and cleaned up after the last, however the
// run ends.
type Environment interface {
	// ID names the environment.
	ID() string
	// CleanupMode is how much Cleanup removes: created, none or all.
	CleanupMode() string
	// Setup sets the environment up, stopping between nodes and platforms
	// when ctx is canceled. The stage lists what it did, even on error.
	Setup(ctx context.Context) (*EnvironmentStage, error)
	// Cleanup removes what Setup created, as the cleanup mode says, even
	// after a failed Setup.
	Cleanup() (*EnvironmentStage, error)
}

// EnvironmentResult is how a run's environment was set up and cleaned up.
type EnvironmentResult struct {
	ID          string            `json:"id"`
	CleanupMode string            `json:"cleanup_mode"`
	Setup       *EnvironmentStage `json:"setup,omitempty"`
	Cleanup     *EnvironmentStage `json:"cleanup,omitempty"`
}

// The statuses of an environment stage and its items.
const (
	EnvPassed   = "passed"
	EnvError    = "error"
	EnvCanceled = "canceled"
	// EnvKept is an item cleanup left in place.
	EnvKept = "kept"
)

// EnvironmentStage is the setup or the cleanup of an environment.
type EnvironmentStage struct {
	// Status is passed, error or canceled.
	Status     string            `json:"status"`
	Error      string            `json:"error,omitempty"`
	DurationMS int64             `json:"duration_ms"`
	Items      []EnvironmentItem `json:"items"`
}

// EnvironmentItem is one platform or node a stage acted on.
type EnvironmentItem struct {
	// Kind is platform or node.
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Action is setup, resume, teardown or keep.
	Action string `json:"action"`
	// Status is passed, error or kept.
	Status string `json:"status"`
}

// The events of an environment's lifecycle.
const (
	EventEnvironmentSetupStarted    EventType = "environment.setup.started"
	EventEnvironmentSetupFinished   EventType = "environment.setup.finished"
	EventEnvironmentCleanupStarted  EventType = "environment.cleanup.started"
	EventEnvironmentCleanupFinished EventType = "environment.cleanup.finished"
)

// SetupEnvironment sets env up, reporting it as events through emit, and
// returns the stage, its status passed, error or canceled. A panic is an
// error. Strings are redacted.
func SetupEnvironment(ctx context.Context, env Environment, r *Redactor, emit func(Event)) *EnvironmentStage {
	return runStage(env, r, emit, EventEnvironmentSetupStarted, EventEnvironmentSetupFinished, func() (*EnvironmentStage, error) {
		st, err := env.Setup(ctx)
		if err == nil && ctx.Err() != nil {
			err = ctx.Err()
		}
		return st, err
	}, ctx)
}

// CleanupEnvironment cleans env up as SetupEnvironment sets it up.
func CleanupEnvironment(env Environment, r *Redactor, emit func(Event)) *EnvironmentStage {
	return runStage(env, r, emit, EventEnvironmentCleanupStarted, EventEnvironmentCleanupFinished, env.Cleanup, context.Background())
}

func runStage(env Environment, r *Redactor, emit func(Event), started, finished EventType, f func() (*EnvironmentStage, error), ctx context.Context) (st *EnvironmentStage) {
	emit(Event{Type: started, Status: "running", Message: r.String(env.ID())})
	start := time.Now()
	var err error
	func() {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("internal error: %v", p)
			}
		}()
		st, err = f()
	}()
	if st == nil {
		st = &EnvironmentStage{}
	}
	if st.Items == nil {
		st.Items = []EnvironmentItem{}
	}
	for i := range st.Items {
		st.Items[i].Name = r.String(st.Items[i].Name)
	}
	st.DurationMS = time.Since(start).Milliseconds()
	switch {
	case err == nil:
		st.Status = EnvPassed
	case errors.Is(err, context.Canceled) && ctx.Err() != nil:
		st.Status, st.Error = EnvCanceled, "canceled"
	default:
		st.Status, st.Error = EnvError, r.String(err.Error())
	}
	d := st.DurationMS
	emit(Event{Type: finished, Status: st.Status, DurationMS: &d, Message: st.Error, Value: st.Items, HasValue: true})
	return st
}
