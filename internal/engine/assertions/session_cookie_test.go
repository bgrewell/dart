package assertions

import (
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
)

// A session's Set-Cookie, which the record leaves out, is judged as it
// was, by http.header and through from: response; what a verdict shows of
// it is masked.
func TestSessionSetCookieIsJudged(t *testing.T) {
	obs := &engine.Observation{Kind: "http", HTTP: &engine.HTTPRecord{Status: 303, Session: "web",
		Headers:    map[string]string{"Location": "/home"},
		Unrecorded: map[string]string{"Set-Cookie": "fixture_session=c00kie-9a1; Path=/; HttpOnly"}}}
	header := lookup(t, "http.header")
	tests := []struct {
		name   string
		a      *engine.Assertion
		params engine.Params
		passed bool
		actual string
	}{
		{"exists", header, engine.Params{"name": "Set-Cookie", "exists": true}, true, "a Set-Cookie header"},
		{"matches", header, engine.Params{"name": "set-cookie", "matches": "^fixture_session=c00kie"}, true, `Set-Cookie: "fixture_session=***; Path=/; HttpOnly"`},
		{"equals, failing", header, engine.Params{"name": "Set-Cookie", "equals": "x"}, false, `Set-Cookie: "fixture_session=***; Path=/; HttpOnly"`},
		{"from: response", lookup(t, "json.equals"), engine.Params{"path": "$.headers['Set-Cookie']", "from": "response", "value": "fixture_session=c00kie-9a1; Path=/; HttpOnly"}, true, ""},
		{"from: response, failing", lookup(t, "json.equals"), engine.Params{"path": "$.headers['Set-Cookie']", "from": "response", "value": "other"}, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := tt.a.Eval(obs, tt.params)
			assert.NoError(t, v.Err)
			assert.Equal(t, tt.passed, v.Passed)
			if tt.actual != "" {
				assert.Equal(t, tt.actual, v.Actual)
			}
			for _, s := range []string{v.Expected, v.Actual, v.Message} {
				assert.NotContains(t, s, "c00kie-9a1")
			}
		})
	}
	// An output's view, which is recorded, has no Set-Cookie
	view, ok := obs.View("response")
	assert.True(t, ok)
	assert.NotContains(t, view.(map[string]any)["headers"], "Set-Cookie")
}

func TestMaskText(t *testing.T) {
	h := &engine.HTTPRecord{Headers: map[string]string{"Authorization": "Bearer t0ken-1", "Cookie": "a=v4lue-a; b=v4lue-b", "X-Plain": "keep"},
		Unrecorded: map[string]string{"Set-Cookie": "sid=s3ss10n; Path=/"}}
	got := h.MaskText(`saw "Bearer t0ken-1", a=v4lue-a; b=v4lue-b, v4lue-b alone, sid=s3ss10n; Path=/ and s3ss10n, keep, Path=/`)
	assert.Equal(t, `saw "***", a=***; b=***, *** alone, sid=***; Path=/ and ***, keep, Path=/`, got)
	assert.Equal(t, "x", (*engine.HTTPRecord)(nil).MaskText("x"))
}
