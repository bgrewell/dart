package engine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRegistryChecksParams(t *testing.T) {
	reg := NewRegistry()
	noop := func(context.Context, StepContext, Params) (*Observation, error) { return nil, nil }
	require.NoError(t, reg.AddAction(Action{
		Name: "x.do", Run: noop,
		Params: []Param{
			{Name: "s", Type: ParamString, Required: true},
			{Name: "n", Type: ParamInt},
			{Name: "b", Type: ParamBool},
			{Name: "d", Type: ParamDuration},
			{Name: "m", Type: ParamStringMap},
			{Name: "l", Type: ParamIntList},
		},
		Check: func(p Params) []Problem {
			if p["s"] == "bad" {
				return []Problem{{Param: "s", Message: "s is bad"}}
			}
			return nil
		},
	}))
	assert.Error(t, reg.AddAction(Action{Name: "x.do", Run: noop}), "a duplicate")
	assert.Error(t, reg.AddAction(Action{Name: "x.norun"}), "no Run")
	check, ok := reg.Action("x.do")
	require.True(t, ok)
	_, ok = reg.Action("x.nope")
	assert.False(t, ok)

	tests := []struct {
		name   string
		params map[string]any
		want   []string
	}{
		{name: "valid", params: map[string]any{"s": "a", "n": 2, "b": true, "d": "5s", "m": map[string]any{"k": "v"}, "l": []any{200, 201}}},
		{name: "references are not checked", params: map[string]any{"s": "{{input.a}}", "n": "{{input.n}}", "d": "{{input.d}}"}},
		{name: "missing", params: map[string]any{}, want: []string{"missing parameter s (string)"}},
		{name: "unknown", params: map[string]any{"s": "a", "zz": 1}, want: []string{`unknown parameter "zz" (allowed: s, n, b, d, m, l)`}},
		{name: "wrong types", params: map[string]any{"s": 1, "n": "two", "b": "yes"}, want: []string{"parameter b must be true or false", "parameter n must be an integer", "parameter s must be a string"}},
		{name: "a bare number duration", params: map[string]any{"s": "a", "d": 5}, want: []string{"parameter d "}},
		{name: "the extra check", params: map[string]any{"s": "bad"}, want: []string{"s is bad"}},
		{name: "the extra check skips references", params: map[string]any{"s": "{{input.bad}}"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems := check(tt.params)
			require.Len(t, problems, len(tt.want), "%v", problems)
			for i, w := range tt.want {
				assert.Contains(t, problems[i].Message, w)
			}
		})
	}
}

func TestBindInputs(t *testing.T) {
	doc := mustParse(t, head+`inputs:
  name: { type: string, required: true }
  n: { type: integer, default: 2 }
  f: { type: number }
  on: { type: boolean }
  color: { type: string, enum: [red, blue] }
  pw: { type: secret }
steps:
  - { id: a, title: A, action: { type: fake.ok } }
`)
	tests := []struct {
		name string
		raw  map[string]string
		want map[string]any
		err  []string
	}{
		{name: "coerced, with defaults", raw: map[string]string{"name": "x", "f": "1.5", "on": "true", "color": "red", "pw": "hunter2"},
			want: map[string]any{"name": "x", "n": int64(2), "f": 1.5, "on": true, "color": "red", "pw": "hunter2"}},
		{name: "a given value beats the default", raw: map[string]string{"name": "x", "n": "7", "f": "1", "on": "false", "color": "blue", "pw": "p=q=r"},
			want: map[string]any{"name": "x", "n": int64(7), "f": 1.0, "on": false, "color": "blue", "pw": "p=q=r"}},
		{name: "booleans are true or false only", raw: map[string]string{"name": "x", "on": "1"}, err: []string{`input on: "1" is not true or false`}},
		{name: "every problem at once", raw: map[string]string{"n": "two", "zz": "1", "color": "green", "on": "maybe"},
			err: []string{`input color: "green" is not one of [red blue]`, `input n: "two" is not an integer`, `input on: "maybe" is not true or false`, `input "zz" is not declared by procedure p`, "input name is required (string): pass --input name=<value>"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			red := &Redactor{}
			got, err := BindInputs(doc.Procedure, tt.raw, red)
			if tt.err != nil {
				require.Error(t, err)
				for _, e := range tt.err {
					assert.Contains(t, err.Error(), e)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, "x *** y", red.String("x "+tt.raw["pw"]+" y"), "secret inputs are redacted")
		})
	}
}

func TestLooselyEqual(t *testing.T) {
	assert.True(t, LooselyEqual(1, 1.0))
	assert.True(t, LooselyEqual("a", "a"))
	assert.True(t, LooselyEqual(true, true))
	assert.False(t, LooselyEqual(1, "1x"))
	assert.False(t, LooselyEqual("a", "b"))
}
