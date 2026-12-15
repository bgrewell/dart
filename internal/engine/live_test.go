package engine

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A live assertion gets a context, the step, its observation, whether it
// may wait, and the run's open sessions, which it can look at but never
// opens: it may wait in a step's assert:, a then: step and the final
// check, and looks once in each round of a decision point, which polls.
func TestLiveEval(t *testing.T) {
	h := newSessionHarness(t)
	var calls []string
	passFrom := map[string]int{}
	seen := map[string]int{}
	require.NoError(t, h.reg.AddAssertion(Assertion{
		Name:   "fake.page",
		Params: []Param{{Name: "key", Type: ParamString, Required: true}, {Name: "from", Type: ParamInt}},
		LiveEval: func(ctx context.Context, live LiveContext, p Params) Verdict {
			key, _ := p.String("key", "")
			from, _ := p.Int("from", 1)
			passFrom[key] = int(from)
			seen[key]++
			_, open := live.Session("api")
			calls = append(calls, fmt.Sprintf("%s step=%s wait=%t obs=%t api-open=%t ctx=%t", key, live.Step, live.Wait, live.Observation != nil, open, ctx != nil))
			return Verdict{Passed: from > 0 && seen[key] >= int(from), Expected: "page", Actual: fmt.Sprint(seen[key])}
		},
	}))
	a, ok := h.reg.LookupAssertion("fake.page")
	require.True(t, ok)
	assert.True(t, a.Live, "an assertion with LiveEval is live")

	res, _ := h.run(t, sessionsHead+`outcomes:
  done:
    default: true
    assert: [{ type: fake.page, key: final }]
  later:
    assert: [{ type: fake.page, key: later, from: 3 }]
    then:
      - { id: t, title: T, action: { type: fake.ok }, assert: [{ type: fake.page, key: then }] }
steps:
  - { id: a, title: A, action: { type: fake.ok }, assert: [{ type: fake.page, key: before }] }
  - { id: b, title: B, action: { type: fake.use, session: api }, assert: [{ type: fake.page, key: after }] }
  - id: c
    title: C
    action: { type: fake.ok }
    decide: { outcomes: [later], timeout: 10s }
    assert: [{ type: fake.page, key: own, from: 0 }]
`, nil, nil)
	assert.Equal(t, "later", res.Outcome)
	assert.Equal(t, []string{
		"before step=a wait=true obs=true api-open=false ctx=true",
		"after step=b wait=true obs=true api-open=true ctx=true",
		"own step=c wait=false obs=true api-open=true ctx=true",
		"later step=c wait=false obs=true api-open=true ctx=true",
		"own step=c wait=false obs=true api-open=true ctx=true",
		"later step=c wait=false obs=true api-open=true ctx=true",
		"own step=c wait=false obs=true api-open=true ctx=true",
		"later step=c wait=false obs=true api-open=true ctx=true",
		"then step=t wait=true obs=true api-open=true ctx=true",
	}, calls)
	assert.Equal(t, []string{"open api"}, h.log[:1], "looking never opens a session")
	require.NotNil(t, res.Steps[2].Decision)
	assert.Len(t, res.Steps[2].Decision.Rounds, 3)
	assert.True(t, res.Steps[2].Decision.Live)
}

// The default outcome's final check may wait, and a panicking live
// assertion is its error.
func TestLiveEvalFinalCheckAndPanic(t *testing.T) {
	h := newSessionHarness(t)
	var waits []bool
	require.NoError(t, h.reg.AddAssertion(Assertion{
		Name: "fake.page",
		LiveEval: func(_ context.Context, live LiveContext, _ Params) Verdict {
			waits = append(waits, live.Wait)
			return Verdict{Passed: true}
		},
	}))
	require.NoError(t, h.reg.AddAssertion(Assertion{
		Name:     "fake.panics",
		LiveEval: func(context.Context, LiveContext, Params) Verdict { panic("no page") },
	}))
	res, _ := h.run(t, head+`outcomes:
  done: { default: true, assert: [{ type: fake.page }] }
steps:
  - { id: a, title: A, action: { type: fake.ok } }
`, nil, nil)
	assert.Equal(t, []bool{true}, waits)
	assert.Equal(t, RunPassed, res.Status)

	res, _ = h.run(t, head+`steps:
  - { id: a, title: A, action: { type: fake.ok }, assert: [{ type: fake.panics }] }
`, nil, nil)
	require.Len(t, res.Steps[0].Assertions, 2)
	assert.Equal(t, StepError, res.Steps[0].Status)
	assert.Contains(t, res.Steps[0].Assertions[1].Message, "internal error in assertion fake.panics: no page")
}

func TestAddAssertionNeedsEvalOrLiveEval(t *testing.T) {
	reg := NewRegistry()
	assert.Error(t, reg.AddAssertion(Assertion{Name: "x"}))
	assert.NoError(t, reg.AddAssertion(Assertion{Name: "y", LiveEval: func(context.Context, LiveContext, Params) Verdict { return Verdict{} }}))
}
