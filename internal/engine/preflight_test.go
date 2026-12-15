package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPreflight(t *testing.T) {
	src := head + `inputs:
  who: { type: string, default: x }
outcomes:
  success: { default: true }
  other:
    assert: [{ type: fake.check, pass: "{{os.IN_OUTCOME}}" }]
    then:
      - { id: t, title: T, action: { type: fake.ok, doc: "{{env.in_then}}", node: nowhere } }
steps:
  - id: a
    title: A
    action: { type: fake.ok, doc: { u: "{{env.url}}/{{secret.tok}}", n: ["{{input.who}}", "{{os.EMPTY}}"] } }
    assert: [{ type: fake.check, pass: "{{secret.missing}} {{env.url}}" }]
    outputs: { o: $.u }
    decide: [other]
  - id: b
    title: B
    action: { type: fake.ok, doc: "{{steps.a.outputs.o}} \\{{env.literal}}" }
`
	doc := mustParse(t, src)
	os := map[string]string{"EMPTY": ""}
	r := &Resolver{
		Inputs:   map[string]any{"who": "x"},
		Env:      map[string]string{},
		Secrets:  &Secrets{File: map[string]string{"tok": "s3cr3t"}, FilePath: "s.yaml"},
		LookupOS: func(k string) (string, bool) { v, ok := os[k]; return v, ok },
		Redactor: &Redactor{},
	}
	err := Preflight(doc.Procedure, fakeRegistry(t), r)
	require.Error(t, err)
	assert.Equal(t, `env.url is not set (pass --env-value url=... or give it in the environment's values)
secret.missing is not set: it is not in the secrets file s.yaml, and DART_SECRET_MISSING is not set
os.IN_OUTCOME is not set: the variable IN_OUTCOME is not in DART's environment
env.in_then is not set (pass --env-value in_then=... or give it in the environment's values)
step "t" of outcome "other": node nowhere is not defined`, err.Error())
	assert.Equal(t, "***", r.Redactor.String("s3cr3t"), "secrets read in pre-flight are redacted")

	r.Env = map[string]string{"url": "u", "in_then": "t"}
	doc.Procedure.Outcome("other").Then[0].Action.Params["node"] = "here"
	r.Secrets.File["missing"] = "m"
	os["IN_OUTCOME"] = "1"
	assert.NoError(t, Preflight(doc.Procedure, fakeRegistry(t), r))
}

// capture.files patterns are resolved in pre-flight like any other value,
// except those that wait for a step's outputs.
func TestPreflightCaptureFiles(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		os      map[string]string
		wantErr string
	}{
		{name: "resolvable", pattern: "{{os.REC_TMP}}/{{input.svc}}/*.log", os: map[string]string{"REC_TMP": "/tmp"}},
		{name: "a missing os variable", pattern: "{{os.REC_TMP}}/*.log", wantErr: "os.REC_TMP is not set"},
		{name: "a missing secret", pattern: "/x/{{secret.dir}}/*", wantErr: "secret.dir is not set"},
		{name: "a step output waits for the step", pattern: "{{steps.a.outputs.o}}/*.log"},
		{name: "a literal", pattern: "/var/log/*.log"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := mustParse(t, head+`inputs:
  svc: { type: string }
steps:
  - { id: a, title: A, action: { type: fake.ok, doc: {} }, outputs: { o: $.o } }
  - id: b
    title: B
    action: { type: fake.ok, doc: {} }
    capture: { files: ["`+tt.pattern+`"] }
`)
			r := &Resolver{
				Inputs:   map[string]any{"svc": "web"},
				Secrets:  &Secrets{LookupEnv: func(string) (string, bool) { return "", false }},
				LookupOS: func(k string) (string, bool) { v, ok := tt.os[k]; return v, ok },
				Redactor: &Redactor{},
			}
			err := Preflight(doc.Procedure, fakeRegistry(t), r)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
