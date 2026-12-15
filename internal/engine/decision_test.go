package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// liveRegistry adds fake.live, a live assertion that passes from the
// round given by from, counting rounds by its own evaluations.
func liveRegistry(t *testing.T) *Registry {
	reg := fakeRegistry(t)
	evals := map[string]int{}
	require.NoError(t, reg.AddAssertion(Assertion{
		Name: "fake.live", Live: true,
		Params: []Param{{Name: "from", Type: ParamInt, Required: true}, {Name: "key", Type: ParamString}},
		Eval: func(_ *Observation, p Params) Verdict {
			key := p.text("key")
			evals[key]++
			from, _ := p.Int("from", 0)
			return Verdict{Passed: from > 0 && evals[key] >= int(from), Expected: "live", Actual: text(evals[key])}
		},
	}))
	return reg
}

// The semantics of outcomes (plan 8.3, 8.5 and 21.3), each on a small
// procedure. pass: true or false makes a fake.check pass or fail.
func TestOutcomeSemantics(t *testing.T) {
	type stepWant struct {
		id, status, outcome string
	}
	tests := []struct {
		name       string
		src        string
		status     RunStatus
		outcome    string
		decision   *RunDecision
		steps      []stepWant
		rounds     int
		final      []StepStatus
		errContain string
		slept      time.Duration
	}{
		{
			name: "no outcomes block: the implicit success",
			src: `steps:
  - { id: a, title: A, action: { type: fake.ok } }
`,
			status: RunPassed, outcome: "success",
			decision: &RunDecision{Result: DecisionCompleted, Outcome: "success"},
			steps:    []stepWant{{"a", "passed", ""}},
		},
		{
			name: "the happy path passes a decision point and continues",
			src: `outcomes:
  ok: { default: true }
  full: { assert: [{ type: fake.check, pass: false }], then: [{ id: t, title: T, action: { type: fake.ok } }] }
steps:
  - { id: a, title: A, action: { type: fake.ok }, decide: [full], assert: [{ type: fake.check, pass: true }] }
  - { id: b, title: B, action: { type: fake.ok } }
`,
			status: RunPassed, outcome: "ok", rounds: 1,
			decision: &RunDecision{Result: DecisionCompleted, Outcome: "ok"},
			steps:    []stepWant{{"a", "passed", ""}, {"b", "passed", ""}},
		},
		{
			name: "an outcome ends the main steps and runs its then: steps",
			src: `outcomes:
  ok: { default: true }
  full:
    assert: [{ type: fake.check, pass: true }]
    then:
      - { id: t1, title: T1, action: { type: fake.ok } }
      - { id: t2, title: T2, action: { type: fake.ok }, assert: [{ type: fake.check, pass: true }] }
steps:
  - { id: a, title: A, action: { type: fake.ok }, decide: [full], assert: [{ type: fake.check, pass: false }] }
  - { id: b, title: B, action: { type: fake.ok } }
`,
			status: RunPassed, outcome: "full", rounds: 1,
			decision: &RunDecision{Result: DecisionOutcome, Step: "a", Outcome: "full"},
			steps:    []stepWant{{"a", "passed", ""}, {"b", "skipped", ""}, {"t1", "passed", "full"}, {"t2", "passed", "full"}},
		},
		{
			name: "a failing then: step: the outcome is reached and the run fails",
			src: `outcomes:
  ok: { default: true }
  full:
    assert: [{ type: fake.check, pass: true }]
    then:
      - { id: t1, title: T1, action: { type: fake.ok }, assert: [{ type: fake.check, pass: false }] }
      - { id: t2, title: T2, action: { type: fake.ok } }
steps:
  - { id: a, title: A, action: { type: fake.ok }, decide: [full], assert: [{ type: fake.check, pass: false }] }
`,
			status: RunFailed, outcome: "full", rounds: 1,
			decision: &RunDecision{Result: DecisionOutcome, Step: "a", Outcome: "full"},
			steps:    []stepWant{{"a", "passed", ""}, {"t1", "failed", "full"}, {"t2", "skipped", "full"}},
		},
		{
			name: "a then: step whose action errors: the run errors with the outcome",
			src: `outcomes:
  ok: { default: true }
  full:
    assert: [{ type: fake.check, pass: true }]
    then: [{ id: t1, title: T1, action: { type: fake.fail, msg: boom } }]
steps:
  - { id: a, title: A, action: { type: fake.ok }, decide: [full], assert: [{ type: fake.check, pass: false }] }
`,
			status: RunError, outcome: "full", rounds: 1,
			decision: &RunDecision{Result: DecisionOutcome, Step: "a", Outcome: "full"},
			steps:    []stepWant{{"a", "passed", ""}, {"t1", "error", "full"}},
		},
		{
			name: "nothing passes: unclassified, decided at once as nothing is live",
			src: `outcomes:
  ok: { default: true }
  full: { assert: [{ type: fake.check, pass: false }] }
  gone: { assert: [{ type: fake.check, pass: false }, { type: fake.check, pass: true }] }
steps:
  - { id: a, title: A, action: { type: fake.ok }, decide: [full, gone], assert: [{ type: fake.check, pass: false }] }
  - { id: b, title: B, action: { type: fake.ok } }
`,
			status: RunUnclassified, rounds: 1,
			decision:   &RunDecision{Result: DecisionUnclassified, Step: "a"},
			steps:      []stepWant{{"a", "unclassified", ""}, {"b", "skipped", ""}},
			errContain: `step "a" is unclassified: nothing passed (none of the assertions can change on another look, so DART decided at once rather than waiting); the step's own assertions failed (fake.check); outcome "full" failed (fake.check); outcome "gone" failed (fake.check; passed: fake.check)`,
		},
		{
			name: "a claimed outcome whose assertions pass is reached, without the own set",
			src: `outcomes:
  ok: { default: true }
  degraded: { assert: [{ type: fake.check, pass: true }] }
  full: { assert: [{ type: fake.check, pass: true }] }
steps:
  - { id: a, title: A, action: { type: fake.ok, claim: degraded }, decide: [degraded, full], assert: [{ type: fake.check, pass: true }] }
  - { id: b, title: B, action: { type: fake.ok } }
`,
			status: RunPassed, outcome: "degraded", rounds: 1,
			decision: &RunDecision{Result: DecisionOutcome, Step: "a", Outcome: "degraded"},
			steps:    []stepWant{{"a", "passed", ""}, {"b", "skipped", ""}},
		},
		{
			name: "a claimed outcome without assertions is reached",
			src: `outcomes:
  ok: { default: true }
  degraded: {}
steps:
  - { id: a, title: A, action: { type: fake.ok, claim: degraded }, decide: [degraded], assert: [{ type: fake.check, pass: false }] }
`,
			status: RunPassed, outcome: "degraded", rounds: 1,
			decision: &RunDecision{Result: DecisionOutcome, Step: "a", Outcome: "degraded"},
			steps:    []stepWant{{"a", "passed", ""}},
		},
		{
			name: "a claimed outcome whose assertions fail is unclassified",
			src: `outcomes:
  ok: { default: true }
  degraded: { assert: [{ type: fake.check, pass: false }] }
steps:
  - { id: a, title: A, action: { type: fake.ok, claim: degraded }, decide: [degraded], assert: [{ type: fake.check, pass: true }] }
`,
			status: RunUnclassified, rounds: 1,
			decision:   &RunDecision{Result: DecisionUnclassified, Step: "a"},
			steps:      []stepWant{{"a", "unclassified", ""}},
			errContain: `script claimed degraded but degraded's assertions did not pass; outcome "degraded" failed (fake.check)`,
		},
		{
			name: "a claim of an outcome the step does not decide is an error",
			src: `outcomes:
  ok: { default: true }
  degraded: { assert: [{ type: fake.check, pass: true }] }
  full: { assert: [{ type: fake.check, pass: true }] }
  gone: { assert: [{ type: fake.check, pass: true }] }
steps:
  - { id: a, title: A, action: { type: fake.ok, claim: gone }, decide: [degraded, full], assert: [{ type: fake.check, pass: true }] }
`,
			status:     RunError,
			steps:      []stepWant{{"a", "error", ""}},
			errContain: `script claimed outcome "gone", which step "a" does not decide (decides: degraded, full)`,
		},
		{
			name: "a claim on a step that decides nothing is an error",
			src: `outcomes:
  ok: { default: true }
  degraded: { assert: [{ type: fake.check, pass: true }] }
steps:
  - { id: a, title: A, action: { type: fake.ok, claim: degraded }, assert: [{ type: fake.check, pass: true }] }
`,
			status:     RunError,
			steps:      []stepWant{{"a", "error", ""}},
			errContain: `script claimed outcome "degraded", but step "a" decides no outcomes`,
		},
		{
			name: "the happy path and an outcome pass together: a definition error",
			src: `outcomes:
  ok: { default: true }
  full: { assert: [{ type: fake.check, pass: true }] }
steps:
  - { id: a, title: A, action: { type: fake.ok }, decide: [full], assert: [{ type: fake.check, pass: true }] }
  - { id: b, title: B, action: { type: fake.ok } }
`,
			status: RunError, rounds: 1,
			decision:   &RunDecision{Result: DecisionAmbiguous, Step: "a"},
			steps:      []stepWant{{"a", "error", ""}, {"b", "skipped", ""}},
			errContain: `step "a": the step's own assertions and outcome "full" passed in the same round`,
		},
		{
			name: "two outcomes pass together: a definition error",
			src: `outcomes:
  ok: { default: true }
  full: { assert: [{ type: fake.check, pass: true }] }
  gone: { assert: [{ type: fake.check, pass: "true" }] }
steps:
  - { id: a, title: A, action: { type: fake.ok }, decide: [full, gone], assert: [{ type: fake.check, pass: false }] }
`,
			status: RunError, rounds: 1,
			decision:   &RunDecision{Result: DecisionAmbiguous, Step: "a"},
			steps:      []stepWant{{"a", "error", ""}},
			errContain: `outcome "full" and outcome "gone" passed in the same round`,
		},
		{
			name: "the default outcome's assertions are the final check, and pass",
			src: `outcomes:
  ok: { default: true, assert: [{ type: fake.check, pass: true }] }
steps:
  - { id: a, title: A, action: { type: fake.ok } }
`,
			status: RunPassed, outcome: "ok", final: []StepStatus{StepPassed},
			decision: &RunDecision{Result: DecisionCompleted, Outcome: "ok"},
			steps:    []stepWant{{"a", "passed", ""}},
		},
		{
			name: "a failing final check: the default outcome, failed",
			src: `outcomes:
  ok: { default: true, assert: [{ type: fake.check, pass: true }, { type: fake.check, pass: false }] }
steps:
  - { id: a, title: A, action: { type: fake.ok } }
`,
			status: RunFailed, outcome: "ok", final: []StepStatus{StepPassed, StepFailed},
			decision: &RunDecision{Result: DecisionCompleted, Outcome: "ok"},
			steps:    []stepWant{{"a", "passed", ""}},
		},
		{
			name: "a main step that fails reaches no outcome and skips the final check",
			src: `outcomes:
  ok: { default: true, assert: [{ type: fake.check, pass: true }] }
  full: { assert: [{ type: fake.check, pass: true }] }
steps:
  - { id: a, title: A, action: { type: fake.ok }, assert: [{ type: fake.check, pass: false }] }
  - { id: b, title: B, action: { type: fake.ok }, decide: [full], assert: [{ type: fake.check, pass: false }] }
`,
			status: RunFailed,
			steps:  []stepWant{{"a", "failed", ""}, {"b", "skipped", ""}},
		},
		{
			name: "the implicit check belongs to the happy path only",
			src: `outcomes:
  ok: { default: true }
  broken: { assert: [{ type: fake.check, pass: true }] }
steps:
  - { id: a, title: A, action: { type: fake.ok, code: 3 }, decide: [broken], assert: [{ type: cli.nothing }] }
`,
			status: RunPassed, outcome: "broken", rounds: 1,
			decision: &RunDecision{Result: DecisionOutcome, Step: "a", Outcome: "broken"},
			steps:    []stepWant{{"a", "passed", ""}},
		},
		{
			name: "an assertion that cannot be evaluated errors the step",
			src: `outcomes:
  ok: { default: true }
  full: { assert: [{ type: fake.check, pass: "{{steps.zz.outputs.x}}" }] }
steps:
  - { id: a, title: A, action: { type: fake.ok }, decide: [full], assert: [{ type: fake.check, pass: false }] }
`,
			status: RunError, rounds: 1,
			decision:   &RunDecision{Result: DecisionError, Step: "a"},
			steps:      []stepWant{{"a", "error", ""}},
			errContain: `outcome "full", fake.check: resolving parameters`,
		},
		{
			name: "a live assertion polls until a set passes, without running the action again",
			src: `outcomes:
  ok: { default: true }
  full: { assert: [{ type: fake.live, from: 3 }] }
steps:
  - { id: a, title: A, action: { type: fake.ok }, decide: [full], assert: [{ type: fake.check, pass: false }] }
`,
			status: RunPassed, outcome: "full", rounds: 3, slept: time.Second,
			decision: &RunDecision{Result: DecisionOutcome, Step: "a", Outcome: "full"},
			steps:    []stepWant{{"a", "passed", ""}},
		},
		{
			name: "a live decision that times out is unclassified: the step's own timeout",
			src: `outcomes:
  ok: { default: true }
  full: { assert: [{ type: fake.live, from: 0 }] }
steps:
  - { id: a, title: A, action: { type: fake.ok }, decide: { outcomes: [full], timeout: 2s }, assert: [{ type: fake.check, pass: false }] }
`,
			status: RunUnclassified, rounds: 5, slept: 2 * time.Second,
			decision:   &RunDecision{Result: DecisionUnclassified, Step: "a"},
			steps:      []stepWant{{"a", "unclassified", ""}},
			errContain: `nothing passed within 2s`,
		},
		{
			name: "a live decision falls back to defaults.decide_timeout",
			src: `defaults: { decide_timeout: 1s }
outcomes:
  ok: { default: true }
  full: { assert: [{ type: fake.live, from: 0 }] }
steps:
  - { id: a, title: A, action: { type: fake.ok }, decide: [full], assert: [{ type: fake.check, pass: false }] }
`,
			status: RunUnclassified, rounds: 3, slept: time.Second,
			decision: &RunDecision{Result: DecisionUnclassified, Step: "a"},
			steps:    []stepWant{{"a", "unclassified", ""}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := liveRegistry(t)
			require.NoError(t, reg.AddAssertion(Assertion{Name: "cli.nothing", Eval: func(*Observation, Params) Verdict { return Verdict{Passed: false} }}))
			// cli.nothing turns off fake.ok's implicit check in one case only
			if strings.Contains(tt.src, "cli.nothing") {
				a, _ := reg.LookupAction("fake.ok")
				a.ImplicitUnless = nil
			}
			plan, issues := Compile(mustParse(t, head+tt.src), reg)
			require.Empty(t, issues)
			now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
			var slept time.Duration
			actions := 0
			res := NewExecutor(&Resolver{}, &Redactor{},
				WithClock(func() time.Time { return now }),
				WithSleep(func(_ context.Context, d time.Duration) error { now = now.Add(d); slept += d; return nil }),
				OnStepStarted(func(*PlanStep) { actions++ }),
			).Run(context.Background(), plan)

			assert.Equal(t, tt.status, res.Status)
			assert.Equal(t, tt.outcome, res.Outcome)
			if tt.decision == nil {
				assert.Nil(t, res.Decision)
				if tt.errContain != "" {
					assert.Contains(t, res.Steps[0].Error, tt.errContain)
				}
			} else if assert.NotNil(t, res.Decision) {
				msg := res.Decision.Message
				res.Decision.Message = ""
				assert.Equal(t, *tt.decision, *res.Decision)
				if tt.errContain != "" {
					assert.Contains(t, msg, tt.errContain)
					assert.Equal(t, msg, res.Error)
				}
			}
			var got []stepWant
			for _, s := range res.Steps {
				got = append(got, stepWant{s.ID, string(s.Status), s.Outcome})
			}
			assert.Equal(t, tt.steps, got)
			var ran int
			for _, s := range res.Steps {
				if s.Status != StepSkipped {
					ran++
				}
			}
			assert.Equal(t, ran, actions, "each step's action runs once")
			if tt.rounds > 0 {
				require.NotNil(t, res.Steps[0].Decision)
				assert.Len(t, res.Steps[0].Decision.Rounds, tt.rounds)
			}
			assert.Equal(t, tt.slept, slept)
			var final []StepStatus
			for _, a := range res.Assertions {
				final = append(final, a.Status)
				assert.Equal(t, res.Outcome, a.Outcome)
			}
			assert.Equal(t, tt.final, final)
		})
	}
}
