package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMaskHeader(t *testing.T) {
	tests := []struct {
		name, value, want string
	}{
		{"Authorization", "Bearer t0ken", "***"},
		{"authorization", "Basic YWxhZGRpbjpvcGVu", "***"},
		{"Proxy-Authorization", "Basic x", "***"},
		{"Cookie", "sid=abc; theme=dark", "sid=***; theme=***"},
		{"cookie", "sid=abc", "sid=***"},
		{"Cookie", "lonely", "***"},
		{"Set-Cookie", "sid=abc; Path=/; HttpOnly", "sid=***; Path=/; HttpOnly"},
		{"Set-Cookie", "sid=abc", "sid=***"},
		{"Set-Cookie", "sid=; Max-Age=0", "sid=***; Max-Age=0"},
		{"set-cookie", "a=b=c; Secure", "a=***; Secure"},
		{"Set-Cookie", "", ""},
		{"Content-Type", "application/json", "application/json"},
		{"WWW-Authenticate", "Bearer realm=x", "Bearer realm=x"},
		{"X-Api-Key", "k3y", "k3y"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, MaskHeader(tt.name, tt.value), "%s: %s", tt.name, tt.value)
	}
	assert.Nil(t, MaskHeaders(nil))
	assert.Equal(t, map[string]string{"Set-Cookie": "a=***", "Location": "/x"}, MaskHeaders(map[string]string{"Set-Cookie": "a=1", "Location": "/x"}))
}

// The record of a response, and the response view outputs and
// assertions read, mask credentials in headers; the observation the
// assertions judge keeps them.
func TestHTTPRecordMasksCredentials(t *testing.T) {
	obs := &Observation{Kind: "http", HTTP: &HTTPRecord{Status: 200, Headers: map[string]string{
		"Set-Cookie": "sid=s3cr3t; Path=/", "Authorization": "Bearer t0ken", "Location": "/next", "X-Token": "pl41n"}}}
	red := &Redactor{}
	red.Add("pl41n")
	rec := obs.redacted(red)
	assert.Equal(t, map[string]string{"Set-Cookie": "sid=***; Path=/", "Authorization": "***", "Location": "/next", "X-Token": "***"}, rec.HTTP.Headers)
	assert.Equal(t, "sid=s3cr3t; Path=/", obs.HTTP.Headers["Set-Cookie"], "the observation itself is not changed")

	view, ok := obs.View("response")
	assert.True(t, ok)
	headers := view.(map[string]any)["headers"].(map[string]any)
	assert.Equal(t, "sid=***; Path=/", headers["Set-Cookie"])
	assert.Equal(t, "***", headers["Authorization"])
	assert.Equal(t, "/next", headers["Location"])
}
