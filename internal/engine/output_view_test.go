package engine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// httpRegistry adds fake.http, which returns an HTTP record: a JSON body
// when its param json is true, text otherwise.
func httpRegistry(t *testing.T) *Registry {
	reg := fakeRegistry(t)
	require.NoError(t, reg.AddAction(Action{Name: "fake.http", Observes: "http", Params: []Param{{Name: "json", Type: ParamBool}},
		Run: func(_ context.Context, _ StepContext, p Params) (*Observation, error) {
			obs := &Observation{Kind: "http", HTTP: &HTTPRecord{Method: "GET", URL: "http://x/", Status: 201,
				Headers: map[string]string{"Location": "/things/7", "Content-Type": "application/json"}, Body: `{"id":7}`}}
			if j, _ := p.Bool("json", false); j {
				obs.Document, obs.HasDocument = map[string]any{"id": float64(7)}, true
			} else {
				obs.HTTP.Body = "plain"
			}
			return obs, nil
		}}))
	return reg
}

func TestOutputsFromResponse(t *testing.T) {
	tests := []struct {
		name    string
		outputs string
		json    bool
		want    map[string]any
		err     string
	}{
		{name: "status, header and JSON body", json: true,
			outputs: "{ code: { path: $.status, from: response }, where: { path: \"$.headers['Location']\", from: response }, id: { path: $.body.id, from: response }, plain: $.id }",
			want:    map[string]any{"code": float64(201), "where": "/things/7", "id": float64(7), "plain": float64(7)}},
		{name: "a text body", outputs: "{ body: { path: $.body, from: response } }",
			want: map[string]any{"body": "plain"}},
		{name: "the document form still needs JSON", outputs: "{ id: $.id }",
			err: "output id: fake.http produced no JSON document to read $.id from"},
		{name: "a missing header", json: true, outputs: "{ h: { path: $.headers.Nope, from: response } }",
			err: "output h: $.headers.Nope matched nothing in the document"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := head + "steps:\n  - id: a\n    title: A\n    action: { type: fake.http, json: " + map[bool]string{true: "true", false: "false"}[tt.json] + " }\n    outputs: " + tt.outputs + "\n"
			plan, issues := Compile(mustParse(t, src), httpRegistry(t))
			require.Empty(t, issues)
			res := NewExecutor(&Resolver{}, &Redactor{}).Run(context.Background(), plan)
			if tt.err != "" {
				assert.Equal(t, StepError, res.Steps[0].Status)
				assert.Contains(t, res.Steps[0].Error, tt.err)
				return
			}
			require.Equal(t, StepPassed, res.Steps[0].Status, res.Steps[0].Error)
			assert.Equal(t, tt.want, res.Steps[0].Outputs)
		})
	}
}

// The response view exists only for an HTTP result.
func TestObservationView(t *testing.T) {
	var none *Observation
	_, ok := none.view("")
	assert.False(t, ok)
	cli := &Observation{Kind: "cli", CLI: &CLIRecord{}}
	_, ok = cli.view("response")
	assert.False(t, ok)
	_, ok = cli.view("nope")
	assert.False(t, ok)
}
