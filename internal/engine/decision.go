package engine

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// PollInterval is how often a decision point with a live assertion
// evaluates its sets again.
const PollInterval = 500 * time.Millisecond

// decide evaluates a decision point: the step's own assertions and those
// of every outcome it decides, together, in rounds. The first round in
// which exactly one set passes decides: the step's own mean the run
// continues, an outcome's mean that outcome. More than one set passing in
// the same round is an error in the definition. When nothing passes, a
// decision with a live assertion polls until its timeout; one without
// decides after the first round, as evaluating the same observation again
// gives the same answer. No Phase 1 assertion is live, so in Phase 1 every
// decision point is single-shot. The action never runs again.
func (e *Executor) decide(ctx context.Context, ps *PlanStep, sr *StepResult, obs *Observation) {
	live := ps.live()
	d := &StepDecision{TimeoutMS: ps.Timeout.Milliseconds(), Live: live, Rounds: []DecisionRound{}}
	sr.Decision = d
	names := make([]string, len(ps.Decide))
	for i, o := range ps.Decide {
		names[i] = o.Outcome.Name
	}
	claim, unbacked := "", ""
	if obs != nil {
		claim = obs.Claim
	}
	d.Claimed = claim
	msg := fmt.Sprintf("deciding between continuing and %s", strings.Join(quoteAll(names), ", "))
	switch {
	case claim != "" && obs.Confirmation != nil:
		msg = fmt.Sprintf("the answer %q maps to outcome %q: checking its assertions", obs.Confirmation.Answer, claim)
		unbacked = fmt.Sprintf("the operator answered %s, which maps to %s, but %s's assertions did not pass", obs.Confirmation.Answer, claim, claim)
	case claim != "":
		msg = fmt.Sprintf("the script claimed outcome %q: checking its assertions", claim)
		unbacked = fmt.Sprintf("script claimed %s but %s's assertions did not pass", claim, claim)
	}
	e.emit(Event{Type: EventDecisionStarted, Step: ps.Step.ID, Message: msg})
	start := e.now()
	for n := 1; ; n++ {
		round := DecisionRound{Round: n, AtMS: e.now().Sub(start).Milliseconds(), Sets: e.round(ctx, ps, obs, claim)}
		d.Rounds = append(d.Rounds, round)
		var passed []string
		for _, set := range round.Sets {
			if set.Passed {
				passed = append(passed, set.Set)
			}
		}
		if live {
			e.emit(Event{Type: EventDecisionRound, Step: ps.Step.ID, Message: roundSummary(round)})
		}
		timedOut := e.now().Sub(start) >= ps.Timeout
		if len(passed) == 0 && live && !timedOut && ctx.Err() == nil {
			if err := e.sleep(ctx, PollInterval); err == nil {
				continue
			}
		}
		// The last round's results are the step's
		for _, set := range round.Sets {
			for _, r := range set.Assertions {
				sr.Assertions = append(sr.Assertions, r)
				e.emitAssertion(ps.Step.ID, r)
			}
		}
		e.settle(ctx, ps, sr, round, passed, claim, unbacked)
		return
	}
}

// settle records how a decision ended.
func (e *Executor) settle(ctx context.Context, ps *PlanStep, sr *StepResult, round DecisionRound, passed []string, claim, unbacked string) {
	d := sr.Decision
	switch {
	case claim != "" && len(passed) == 0 && ctx.Err() == nil && roundErr(round) == "":
		d.Result = DecisionUnclassified
		sr.Status = StepUnclassified
		sr.Error = fmt.Sprintf("%s; %s", unbacked, roundSummary(round))
		e.emit(Event{Type: EventUnclassified, Step: ps.Step.ID, Message: sr.Error})
	case len(passed) == 1 && passed[0] == SetHappyPath:
		d.Result = DecisionContinue
		sr.Status = StepPassed
		e.emit(Event{Type: EventDecisionContinued, Step: ps.Step.ID})
	case len(passed) == 1:
		d.Result, d.Outcome = DecisionOutcome, passed[0]
		sr.Status = StepPassed
		e.emit(Event{Type: EventOutcomeReached, Step: ps.Step.ID, Outcome: d.Outcome})
	case len(passed) > 1:
		d.Result = DecisionAmbiguous
		sr.Status = StepError
		sr.Error = fmt.Sprintf("step %q: %s passed in the same round, so the run cannot tell which happened; "+
			"this is an error in the definition: make the assertions of these sets exclusive", ps.Step.ID, joinSets(passed))
		e.emit(Event{Type: EventDecisionAmbiguous, Step: ps.Step.ID, Message: sr.Error})
	case ctx.Err() != nil:
		d.Result = DecisionError
		sr.Status = StepError
		sr.Error = "canceled while deciding"
	case roundErr(round) != "":
		// An assertion that could not be evaluated is not a negative
		// answer: the step errors rather than going unclassified
		d.Result = DecisionError
		sr.Status = StepError
		sr.Error = roundErr(round)
	default:
		d.Result = DecisionUnclassified
		sr.Status = StepUnclassified
		wait := fmt.Sprintf("within %s", ps.Timeout)
		if !d.Live {
			wait = "(none of the assertions can change on another look, so DART decided at once rather than waiting)"
		}
		sr.Error = fmt.Sprintf("step %q is unclassified: nothing passed %s; %s", ps.Step.ID, wait, roundSummary(round))
		e.emit(Event{Type: EventUnclassified, Step: ps.Step.ID, Message: sr.Error})
	}
}

// round evaluates every set a decision weighs, the step's own first.
// When the script claimed an outcome, it evaluates that outcome's alone.
func (e *Executor) round(ctx context.Context, ps *PlanStep, obs *Observation, claim string) []SetEvaluation {
	var sets []SetEvaluation
	if claim == "" {
		sets = append(sets, e.evalSet(ctx, ps.Step.ID, false, SetHappyPath, ps.Step.Assert, ps.Asserts, ps.implicitCheck(), obs))
	}
	for _, o := range ps.Decide {
		if claim != "" && o.Outcome.Name != claim {
			continue
		}
		sets = append(sets, e.evalSet(ctx, ps.Step.ID, false, o.Outcome.Name, o.Outcome.Assert, o.Asserts, nil, obs))
	}
	return sets
}

// live reports whether any assertion a decision weighs is live.
func (ps *PlanStep) live() bool {
	for _, a := range ps.Asserts {
		if a != nil && a.Live {
			return true
		}
	}
	for _, o := range ps.Decide {
		for _, a := range o.Asserts {
			if a != nil && a.Live {
				return true
			}
		}
	}
	return false
}

// roundSummary describes, for each set, which assertions passed and
// which did not.
func roundSummary(round DecisionRound) string {
	parts := make([]string, 0, len(round.Sets))
	for _, set := range round.Sets {
		var ok, bad []string
		for _, r := range set.Assertions {
			if r.Status == StepPassed {
				ok = append(ok, r.Type)
			} else {
				bad = append(bad, r.Type)
			}
		}
		desc := setName(set.Set)
		switch {
		case set.Passed:
			desc += " passed"
		case len(ok) == 0:
			desc += " failed (" + strings.Join(bad, ", ") + ")"
		default:
			desc += " failed (" + strings.Join(bad, ", ") + "; passed: " + strings.Join(ok, ", ") + ")"
		}
		parts = append(parts, desc)
	}
	return strings.Join(parts, "; ")
}

// roundErr returns the first assertion error in a round, or "".
func roundErr(round DecisionRound) string {
	for _, set := range round.Sets {
		for _, r := range set.Assertions {
			if r.Status == StepError {
				return fmt.Sprintf("%s, %s: %s", setName(set.Set), r.Type, r.Message)
			}
		}
	}
	return ""
}

func setName(set string) string {
	if set == SetHappyPath {
		return "the step's own assertions"
	}
	return fmt.Sprintf("outcome %q", set)
}

func joinSets(sets []string) string {
	names := make([]string, len(sets))
	for i, s := range sets {
		names[i] = setName(s)
	}
	if len(names) == 2 {
		return names[0] + " and " + names[1]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

func quoteAll(list []string) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = fmt.Sprintf("%q", s)
	}
	return out
}

// sleepContext waits for d or until ctx is done.
func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// checkClaim checks that the outcome a script claimed is one its step
// decides.
func (ps *PlanStep) checkClaim(claim string) error {
	if len(ps.Decide) == 0 {
		return fmt.Errorf("script claimed outcome %q, but step %q decides no outcomes: give it decide: [%s], or have the script not claim one", claim, ps.Step.ID, claim)
	}
	names := make([]string, len(ps.Decide))
	for i, o := range ps.Decide {
		if o.Outcome.Name == claim {
			return nil
		}
		names[i] = o.Outcome.Name
	}
	return fmt.Errorf("script claimed outcome %q, which step %q does not decide (decides: %s)", claim, ps.Step.ID, strings.Join(names, ", "))
}
