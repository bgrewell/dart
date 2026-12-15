package assertions

import (
	"encoding/json"
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// response is an http.request observation of a JSON body, with headers.
func response(t *testing.T, body string, headers map[string]string, ms int64) *engine.Observation {
	t.Helper()
	obs := &engine.Observation{Kind: "http", HTTP: &engine.HTTPRecord{Status: 201, Headers: headers, Body: body, DurationMS: ms}}
	var v any
	if json.Unmarshal([]byte(body), &v) == nil {
		obs.Document, obs.HasDocument = v, true
	}
	return obs
}

const listBody = `{"items":[{"id":1,"name":"campus-1","tags":["a"]},{"id":2,"name":"campus-2","tags":[]}],"total":2,"next":null,"ok":true,"id":"7"}`

func TestStructuredAssertions(t *testing.T) {
	headers := map[string]string{"Content-Type": "application/json", "Location": "/api/deployments/2", "Set-Cookie": "sid=s3cr3t; Path=/; HttpOnly", "Authorization": "Bearer t0ken"}
	obs := response(t, listBody, headers, 120)
	text := response(t, "plain text", map[string]string{}, 5)
	cli := &engine.Observation{Kind: "cli", CLI: &engine.CLIRecord{Stdout: `{"a":1}`}, Document: map[string]any{"a": 1.0}, HasDocument: true}
	tests := []struct {
		name      string
		assertion string
		obs       *engine.Observation
		params    engine.Params
		passed    bool
		err       string
		expected  string
		actual    string
	}{
		// http.header
		{name: "header equals, any case", assertion: "http.header", obs: obs, params: engine.Params{"name": "content-type", "equals": "application/json"}, passed: true,
			expected: `content-type equal to "application/json"`, actual: `Content-Type: "application/json"`},
		{name: "header equals fails", assertion: "http.header", obs: obs, params: engine.Params{"name": "Content-Type", "equals": "text/html"}},
		{name: "header contains", assertion: "http.header", obs: obs, params: engine.Params{"name": "location", "contains": "/deployments/"}, passed: true},
		{name: "header matches", assertion: "http.header", obs: obs, params: engine.Params{"name": "Location", "matches": `^/api/deployments/\d+$`}, passed: true},
		{name: "header exists", assertion: "http.header", obs: obs, params: engine.Params{"name": "LOCATION", "exists": true}, passed: true, actual: "a Location header"},
		{name: "header absent", assertion: "http.header", obs: obs, params: engine.Params{"name": "X-Nope", "exists": false}, passed: true, expected: "no X-Nope header", actual: "no X-Nope header"},
		{name: "a missing header fails equals", assertion: "http.header", obs: obs, params: engine.Params{"name": "X-Nope", "equals": ""}, actual: "no X-Nope header"},
		{name: "a cookie is compared but not shown", assertion: "http.header", obs: obs, params: engine.Params{"name": "set-cookie", "contains": "sid=s3cr3t"}, passed: true,
			actual: `Set-Cookie: "sid=***; Path=/; HttpOnly"`},
		{name: "an authorization value is not shown", assertion: "http.header", obs: obs, params: engine.Params{"name": "Authorization", "equals": "Bearer wrong"},
			expected: `Authorization equal to "***"`, actual: `Authorization: "***"`},
		{name: "header with two operations", assertion: "http.header", obs: obs, params: engine.Params{"name": "Location", "equals": "x", "exists": true}, err: "give exactly one of equals, contains, matches, exists"},
		{name: "header on a cli result", assertion: "http.header", obs: cli, params: engine.Params{"name": "X", "exists": true}, err: "http.header reads the result of http.request"},
		// http.duration
		{name: "duration within", assertion: "http.duration", obs: obs, params: engine.Params{"max": "500ms"}, passed: true, expected: "at most 500ms", actual: "120ms"},
		{name: "duration exactly the max", assertion: "http.duration", obs: obs, params: engine.Params{"max": "120ms"}, passed: true},
		{name: "duration over", assertion: "http.duration", obs: obs, params: engine.Params{"max": "100ms"}, actual: "120ms"},
		{name: "duration on a cli result", assertion: "http.duration", obs: cli, params: engine.Params{"max": "1s"}, err: "http.duration reads the result of http.request"},
		// json.equals
		{name: "equals a singular path's value", assertion: "json.equals", obs: obs, params: engine.Params{"path": "$.items[0]", "value": map[string]any{"id": 1, "name": "campus-1", "tags": []any{"a"}}}, passed: true},
		{name: "equals compares numbers by value", assertion: "json.equals", obs: obs, params: engine.Params{"path": "$.total", "value": 2}, passed: true},
		{name: "equals keeps types apart", assertion: "json.equals", obs: obs, params: engine.Params{"path": "$.id", "value": 7}, expected: `$.id equal to 7`, actual: `"7"`},
		{name: "equals a whole list of matches", assertion: "json.equals", obs: obs, params: engine.Params{"path": "$.items[*].name", "value": []any{"campus-1", "campus-2"}}, passed: true},
		{name: "equals a list in order", assertion: "json.equals", obs: obs, params: engine.Params{"path": "$.items[*].name", "value": []any{"campus-2", "campus-1"}}},
		{name: "equals is not membership", assertion: "json.equals", obs: obs, params: engine.Params{"path": "$.items[*].name", "value": "campus-1"}},
		{name: "equals null", assertion: "json.equals", obs: obs, params: engine.Params{"path": "$.next", "value": nil}, passed: true},
		{name: "equals a missing value", assertion: "json.equals", obs: obs, params: engine.Params{"path": "$.nope", "value": nil}, actual: "no match"},
		{name: "equals an object with another key", assertion: "json.equals", obs: obs, params: engine.Params{"path": "$.items[1]", "value": map[string]any{"id": 2, "name": "campus-2"}}},
		{name: "equals without JSON", assertion: "json.equals", obs: text, params: engine.Params{"path": "$.a", "value": 1}, actual: "response is not JSON"},
		// json.count
		{name: "count equals", assertion: "json.count", obs: obs, params: engine.Params{"path": "$.items[*]", "equals": 2}, passed: true, expected: "2 matches of $.items[*]", actual: "2 matches"},
		{name: "count equals fails", assertion: "json.count", obs: obs, params: engine.Params{"path": "$.items[*]", "equals": 3}},
		{name: "count min", assertion: "json.count", obs: obs, params: engine.Params{"path": "$.items[*]", "min": 1}, passed: true, expected: "at least 1 matches of $.items[*]"},
		{name: "count max", assertion: "json.count", obs: obs, params: engine.Params{"path": "$.items[*]", "max": 1}, expected: "at most 1 matches of $.items[*]"},
		{name: "count range", assertion: "json.count", obs: obs, params: engine.Params{"path": "$.items[*].tags[*]", "min": 0, "max": 1}, passed: true, expected: "0 to 1 matches of $.items[*].tags[*]", actual: "1 matches"},
		{name: "count of nothing", assertion: "json.count", obs: obs, params: engine.Params{"path": "$.nope[*]", "equals": 0}, passed: true},
		{name: "count without a bound", assertion: "json.count", obs: obs, params: engine.Params{"path": "$.items[*]"}, err: "json.count needs equals, min or max"},
		// json.matches
		{name: "matches every match", assertion: "json.matches", obs: obs, params: engine.Params{"path": "$.items[*].name", "pattern": `^campus-\d+$`}, passed: true},
		{name: "matches is unanchored", assertion: "json.matches", obs: obs, params: engine.Params{"path": "$.items[0].name", "pattern": `pus`}, passed: true},
		{name: "matches fails on one", assertion: "json.matches", obs: obs, params: engine.Params{"path": "$.items[*].name", "pattern": `-1$`}},
		{name: "matches a non-string", assertion: "json.matches", obs: obs, params: engine.Params{"path": "$.total", "pattern": `2`}},
		{name: "matches nothing", assertion: "json.matches", obs: obs, params: engine.Params{"path": "$.nope", "pattern": `.`}, actual: "no matches"},
		{name: "matches a bad pattern", assertion: "json.matches", obs: obs, params: engine.Params{"path": "$.id", "pattern": `(`}, err: "pattern"},
		// json.exists
		{name: "exists", assertion: "json.exists", obs: obs, params: engine.Params{"path": "$.items[1].id"}, passed: true},
		{name: "exists null", assertion: "json.exists", obs: obs, params: engine.Params{"path": "$.next"}, passed: true},
		{name: "exists fails", assertion: "json.exists", obs: obs, params: engine.Params{"path": "$.nope"}, expected: "a match of $.nope", actual: "no matches"},
		{name: "does not exist", assertion: "json.exists", obs: obs, params: engine.Params{"path": "$.nope", "value": false}, passed: true, expected: "no match of $.nope"},
		{name: "does not exist fails", assertion: "json.exists", obs: obs, params: engine.Params{"path": "$.total", "value": false}},
		// json.type
		{name: "type number", assertion: "json.type", obs: obs, params: engine.Params{"path": "$.items[*].id", "type": "number"}, passed: true, actual: "2 matches: number"},
		{name: "type string", assertion: "json.type", obs: obs, params: engine.Params{"path": "$.id", "type": "string"}, passed: true, actual: "a string"},
		{name: "type array", assertion: "json.type", obs: obs, params: engine.Params{"path": "$.items", "type": "array"}, passed: true},
		{name: "type object", assertion: "json.type", obs: obs, params: engine.Params{"path": "$.items[0]", "type": "object"}, passed: true},
		{name: "type boolean", assertion: "json.type", obs: obs, params: engine.Params{"path": "$.ok", "type": "boolean"}, passed: true},
		{name: "type null", assertion: "json.type", obs: obs, params: engine.Params{"path": "$.next", "type": "null"}, passed: true},
		{name: "type mismatch", assertion: "json.type", obs: obs, params: engine.Params{"path": "$.items[*]", "type": "array"}, actual: "2 matches: object"},
		{name: "type of nothing", assertion: "json.type", obs: obs, params: engine.Params{"path": "$.nope", "type": "null"}, actual: "no matches"},
		{name: "type unknown", assertion: "json.type", obs: obs, params: engine.Params{"path": "$.id", "type": "integer"}, err: `type "integer" is not one of`},
		// from: response
		{name: "from response status", assertion: "json.equals", obs: obs, params: engine.Params{"path": "$.status", "value": 201, "from": "response"}, passed: true},
		{name: "from response header", assertion: "json.matches", obs: obs, params: engine.Params{"path": "$.headers.Location", "pattern": `/\d+$`, "from": "response"}, passed: true},
		{name: "from response body", assertion: "json.count", obs: obs, params: engine.Params{"path": "$.body.items[*]", "equals": 2, "from": "response"}, passed: true},
		{name: "from response text body", assertion: "json.type", obs: text, params: engine.Params{"path": "$.body", "type": "string", "from": "response"}, passed: true},
		{name: "from response on a cli result", assertion: "json.exists", obs: cli, params: engine.Params{"path": "$.status", "from": "response"}, err: "json.exists with from: response reads the response of an http.request step"},
		{name: "from something else", assertion: "json.exists", obs: obs, params: engine.Params{"path": "$.a", "from": "reply"}, err: `from "reply" must be response`},
		{name: "a cli document", assertion: "json.equals", obs: cli, params: engine.Params{"path": "$.a", "value": 1}, passed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := lookup(t, tt.assertion)
			v := a.Eval(tt.obs, tt.params)
			if tt.err != "" {
				require.Error(t, v.Err)
				assert.Contains(t, v.Err.Error(), tt.err)
				return
			}
			require.NoError(t, v.Err)
			assert.Equal(t, tt.passed, v.Passed, "expected %q, actual %q, %s", v.Expected, v.Actual, v.Message)
			if tt.expected != "" {
				assert.Equal(t, tt.expected, v.Expected)
			}
			if tt.actual != "" {
				assert.Equal(t, tt.actual, v.Actual)
			}
			// A pure function of the observation: the same answer again
			assert.Equal(t, v, a.Eval(tt.obs, tt.params))
		})
	}
}

func TestStructuredAssertionChecks(t *testing.T) {
	reg := engine.NewRegistry()
	require.NoError(t, Register(reg))
	tests := []struct {
		assertion string
		params    map[string]any
		want      string
	}{
		{"http.header", map[string]any{"name": "X"}, "give exactly one of equals, contains, matches, exists"},
		{"http.header", map[string]any{"name": "X", "equals": "a", "contains": "b"}, "give exactly one of"},
		{"http.header", map[string]any{"name": "X", "matches": "("}, "is not a valid regular expression"},
		{"http.header", map[string]any{"name": "X", "exists": "yes"}, "parameter exists must be true or false"},
		{"http.duration", map[string]any{"max": "5"}, "max"},
		{"http.duration", map[string]any{}, "missing parameter max"},
		{"json.count", map[string]any{"path": "$.a", "equals": 1, "min": 0}, "give equals, or min and max, not both"},
		{"json.count", map[string]any{"path": "$.a", "min": 3, "max": 1}, "min 3 is more than max 1"},
		{"json.count", map[string]any{"path": "a", "equals": 1}, "path"},
		{"json.matches", map[string]any{"path": "$.a", "pattern": "("}, "is not a valid regular expression"},
		{"json.type", map[string]any{"path": "$.a", "type": "int"}, `type "int" is not one of string, number, boolean, object, array, null`},
		{"json.exists", map[string]any{"path": "$.a", "from": "reply"}, `from "reply" must be response`},
		{"json.equals", map[string]any{"path": "$.a"}, "missing parameter value"},
	}
	for _, tt := range tests {
		t.Run(tt.assertion+" "+tt.want, func(t *testing.T) {
			check, ok := reg.Assertion(tt.assertion)
			require.True(t, ok)
			problems := check(tt.params)
			require.NotEmpty(t, problems)
			assert.Contains(t, problems[0].Message, tt.want)
		})
	}
	for _, ok := range []struct {
		assertion string
		params    map[string]any
	}{
		{"http.header", map[string]any{"name": "X", "equals": "{{input.v}}"}},
		{"json.count", map[string]any{"path": "$.a", "min": 1, "max": 1}},
		{"json.exists", map[string]any{"path": "$.a", "from": "response"}},
		{"json.type", map[string]any{"path": "$.a", "type": "{{input.t}}"}},
	} {
		check, _ := reg.Assertion(ok.assertion)
		assert.Empty(t, check(ok.params), "%s %v", ok.assertion, ok.params)
	}
}

func TestDeepEqual(t *testing.T) {
	tests := []struct {
		a, b any
		want bool
	}{
		{1.0, 1, true}, {int64(3), 3.0, true}, {"1", 1.0, false}, {nil, nil, true}, {nil, false, false},
		{true, true, true}, {true, "true", false},
		{[]any{1.0, "a"}, []any{1, "a"}, true}, {[]any{1.0}, []any{1.0, 2.0}, false}, {[]any{"a", "b"}, []any{"b", "a"}, false},
		{map[string]any{"a": 1.0}, map[string]any{"a": 1}, true}, {map[string]any{"a": 1.0}, map[string]any{"b": 1.0}, false},
		{map[string]any{"a": 1.0}, map[string]any{"a": 1.0, "b": 2.0}, false}, {map[string]any{}, []any{}, false},
		{struct{}{}, struct{}{}, false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, DeepEqual(tt.a, tt.b), "%#v vs %#v", tt.a, tt.b)
	}
}
