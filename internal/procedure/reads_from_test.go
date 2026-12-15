package procedure

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

// An assertion with from: response reads the response of an http action,
// on the step itself, in an outcome it decides and in the final check.
func TestAssertionFromResponseNeedsHTTP(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []string
	}{
		{"on an http.request step", `steps:
  - id: a
    title: A
    action: { type: http.request, url: /x }
    assert: [{ type: json.exists, path: $.status, from: response }]
`, nil},
		{"on a cli.exec step", `steps:
  - id: a
    title: A
    action: { type: cli.exec }
    assert: [{ type: json.exists, path: $.status, from: response }]
`, []string{`p.yaml:9:22: error: assertion json.exists reads the result of an http action, but step "a" runs cli.exec`}},
		{"in an outcome a cli.exec step decides", `outcomes:
  ok: { default: true }
  gone: { assert: [{ type: json.equals, path: $.status, value: 404, from: response }] }
steps:
  - id: a
    title: A
    action: { type: cli.exec }
    decide: [gone]
    assert: [{ type: json.exists, path: $.x }]
`, []string{`p.yaml:7:28: error: assertion json.equals of outcome "gone", decided by step "a", reads the result of an http action, but step "a" runs cli.exec`}},
		{"a plain document assertion on a cli.exec step", `steps:
  - id: a
    title: A
    action: { type: cli.exec }
    assert: [{ type: json.exists, path: $.status }]
`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"p.yaml": procedureWith(tt.body)})
			_, issues := Check([]string{filepath.Join(dir, "p.yaml")}, WithCatalog(sessionCatalog{}))
			var errs Issues
			for _, i := range issues {
				if i.Severity == SeverityError {
					errs = append(errs, i)
				}
			}
			assert.Equal(t, tt.want, messages(dir, errs))
		})
	}
}
