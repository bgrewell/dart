package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const valuesProc = head + `steps:
  - id: s1
    title: S1
    action: { type: fake.ok, doc: "{{env.region}} {{env.nodes.app.ipv4}} {{os.HOME}}" }
  - id: s2
    title: S2
    action: { type: fake.ok, doc: "{{env.region}} {{env.token}} {{env.missing}}" }
  - id: cp
    title: CP
    checkpoint: { name: base, nodes: [app] }
  - id: after
    title: After
    action: { type: fake.ok, doc: "{{env.later}}" }
`

func TestDigestValues(t *testing.T) {
	var taken []string
	plan, _ := cpPlan(t, valuesProc, &taken)
	red := &Redactor{}
	red.Add("t0ken")
	os := map[string]string{"HOME": "/home/ada"}
	resolver := func(env map[string]string, home string) *Resolver {
		o := map[string]string{"HOME": home}
		return &Resolver{Env: env, LookupOS: func(k string) (string, bool) { v, ok := o[k]; return v, ok }}
	}
	base := map[string]string{"region": "eu", "token": "t0ken", "later": "x"}
	vals := DigestValues(plan, 2, resolver(base, os["HOME"]), red)
	var refs []string
	for _, v := range vals {
		refs = append(refs, v.Step+":"+v.Ref)
		if v.Ref == "env.token" {
			assert.True(t, v.Secret, "a value that holds a secret is hashed as its reference")
		}
	}
	assert.Equal(t, []string{"s1:env.region", "s1:os.HOME", "s2:env.token", "s2:env.missing"}, refs,
		"node facts and values only later steps use are left out")
	st := &CheckpointState{Name: "base", Values: vals}

	for _, tc := range []struct {
		name string
		env  map[string]string
		home string
		want string
	}{
		{name: "the same", env: base, home: "/home/ada"},
		{name: "a value only a later step uses", env: map[string]string{"region": "eu", "token": "t0ken", "later": "y"}, home: "/home/ada"},
		{name: "an env value", env: map[string]string{"region": "us", "token": "t0ken"}, home: "/home/ada", want: "step s1 used env.region, which has changed since checkpoint base was taken"},
		{name: "an os value", env: base, home: "/root", want: "step s1 used os.HOME, which has changed since checkpoint base was taken"},
		{name: "a value now set", env: map[string]string{"region": "eu", "token": "t0ken", "missing": "m"}, home: "/home/ada", want: "step s2 used env.missing, which has changed"},
		{name: "a value no longer a secret", env: map[string]string{"region": "eu", "token": "plain"}, home: "/home/ada", want: "step s2 used env.token, which held a secret when checkpoint base was taken and does not now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errs := changedValues(st, resolver(tc.env, tc.home), red)
			if tc.want == "" {
				assert.Empty(t, errs)
				return
			}
			require.Len(t, errs, 1)
			assert.Contains(t, errs[0].Error(), tc.want)
		})
	}

	// A secret's new value is not a change: its value is never hashed
	red2 := &Redactor{}
	red2.Add("n3w-t0ken")
	assert.Empty(t, changedValues(st, resolver(map[string]string{"region": "eu", "token": "n3w-t0ken"}, "/home/ada"), red2))
	// Nor does a secret's value reach the state
	for _, v := range vals {
		assert.NotContains(t, v.Digest, "t0ken")
	}
	// A plain value that became a secret
	red3 := &Redactor{}
	red3.Add("t0ken")
	red3.Add("eu")
	errs := changedValues(st, resolver(base, "/home/ada"), red3)
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Error(), "step s1 used env.region, which holds a secret now and did not when checkpoint base was taken")
}

// The executor saves the values, and a resume that finds one changed is
// refused.
func TestResumeRefusesChangedValues(t *testing.T) {
	var taken []string
	// Without a node fact, which needs a set-up environment to resolve
	plan, _ := cpPlan(t, strings.Replace(valuesProc, " {{env.nodes.app.ipv4}}", "", 1), &taken)
	env := map[string]string{"region": "eu", "token": "t", "later": "x", "missing": "m"}
	r := &Resolver{Env: env, LookupOS: func(string) (string, bool) { return "/h", true }}
	var st *CheckpointState
	res := NewExecutor(r, &Redactor{}, WithCheckpoints(func(s *CheckpointState) error { st = s; return nil })).Run(context.Background(), plan)
	require.NotNil(t, st, statuses(res))
	require.Len(t, st.Values, 4)
	_, err := ResumeIndex(plan, st, r, &Redactor{})
	require.NoError(t, err)
	changed := &Resolver{Env: map[string]string{"region": "us", "token": "t", "missing": "m"}, LookupOS: r.LookupOS}
	_, err = ResumeIndex(plan, st, changed, &Redactor{})
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "step s1 used env.region, which has changed since checkpoint base was taken"), err.Error())
}

// A resumed step lists the outputs the checkpoint saved for it.
func TestResumedStepsListOutputs(t *testing.T) {
	var taken []string
	plan, _ := cpPlan(t, cpProc, &taken)
	res := NewExecutor(&Resolver{Inputs: map[string]any{"who": "ann", "pw": "x"}}, &Redactor{},
		WithResume(&Resume{Index: 1, Outputs: map[string]map[string]any{"one": {"name": "bob", "token": RedactedMarker}}})).Run(context.Background(), plan)
	require.Equal(t, RunPassed, res.Status, statuses(res))
	assert.Equal(t, map[string]any{"name": "bob", "token": RedactedMarker}, res.Steps[0].Outputs)
	assert.Nil(t, res.Steps[1].Outputs, "the checkpoint has none")
}
