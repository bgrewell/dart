package console

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Key pacing limits. A key held much past 250ms makes the Linux console start
// auto-repeating it, so holds are capped well below that.
const (
	// DefaultHoldTime is how long each chord is held down by default.
	DefaultHoldTime = 50 * time.Millisecond
	// MinHoldTime and MaxHoldTime bound the hold time.
	MinHoldTime = 10 * time.Millisecond
	MaxHoldTime = 200 * time.Millisecond
	// MaxKeyDelay bounds the pause between chords.
	MaxKeyDelay = 5 * time.Second
)

// releaseTimeout bounds the release sent after a chord was interrupted, so
// no key is left held down when the caller's context has already ended. It
// is short because the release is best effort: a console that is down for
// longer has no keys held anyway.
const releaseTimeout = time.Second

// KeyEventSender presses or releases keys. *Client implements it with QMP
// input-send-event, which QEMU applies immediately, so the caller controls
// exactly when each key goes down and comes up.
type KeyEventSender interface {
	// KeyEvents sends one event per qcode, in order: all presses when down
	// is true, all releases otherwise.
	KeyEvents(ctx context.Context, qcodes []string, down bool) error
}

// SendChords types chords one at a time: each chord's keys are pressed in
// order (modifiers first, as ParseKey and TypeString produce them), held for
// holdTime, then released in reverse order. Consecutive chords are keyDelay
// apart. SendChords returns once the last chord is released.
//
// holdTime <= 0 means DefaultHoldTime. If a chord is interrupted after its
// press, by an error or by ctx ending, its keys are still released so none
// is left held down.
func SendChords(ctx context.Context, ks KeyEventSender, chords [][]string, keyDelay, holdTime time.Duration) error {
	return sendChords(ctx, ks, chords, keyDelay, holdTime, sleepFor)
}

// sendChords is SendChords with the sleep injected, so tests can check the
// exact schedule.
func sendChords(ctx context.Context, ks KeyEventSender, chords [][]string, keyDelay, holdTime time.Duration,
	sleep func(context.Context, time.Duration) error) error {
	if holdTime <= 0 {
		holdTime = DefaultHoldTime
	}
	for i, chord := range chords {
		if i > 0 && keyDelay > 0 {
			if err := sleep(ctx, keyDelay); err != nil {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := pressAndRelease(ctx, ks, chord, holdTime, sleep); err != nil {
			return fmt.Errorf("console: chord %d (%s): %w", i, strings.Join(chord, "+"), err)
		}
	}
	return nil
}

func pressAndRelease(ctx context.Context, ks KeyEventSender, chord []string, hold time.Duration,
	sleep func(context.Context, time.Duration) error) error {
	release := slices.Clone(chord)
	slices.Reverse(release)

	if err := ks.KeyEvents(ctx, chord, true); err != nil {
		// The press may have reached QEMU before the failure: release so
		// nothing stays held, on a context that has not ended
		releaseCleanup(ctx, ks, release)
		return err
	}
	if err := sleep(ctx, hold); err != nil {
		releaseCleanup(ctx, ks, release)
		return err
	}
	return ks.KeyEvents(ctx, release, false)
}

func releaseCleanup(ctx context.Context, ks KeyEventSender, release []string) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	_ = ks.KeyEvents(cctx, release, false)
}

// sleepFor blocks for d or until ctx ends, whichever is first.
func sleepFor(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
