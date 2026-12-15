package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Pre-flight resolves the references in the parameters of every session
// a step uses, in steps and in outcomes' then: steps, and leaves alone
// sessions no step uses.
func TestPreflightSessions(t *testing.T) {
	doc := mustParse(t, head+`sessions:
  web: { type: http, base_url: "{{env.base}}", headers: { K: "{{secret.key}}" } }
  later: { type: http, headers: { K: "{{os.LATER}}" } }
  idle: { type: http, headers: { K: "{{secret.unused}}" } }
outcomes:
  done: { default: true }
  other:
    assert: [{ type: fake.check, pass: true }]
    then:
      - { id: t, title: T, action: { type: fake.ok, session: later } }
steps:
  - { id: a, title: A, action: { type: fake.ok, session: web }, decide: [other] }
`)
	r := &Resolver{
		Env:      map[string]string{},
		Secrets:  &Secrets{File: map[string]string{}, FilePath: "s.yaml"},
		LookupOS: func(string) (string, bool) { return "", false },
		Redactor: &Redactor{},
	}
	reg := fakeRegistry(t)
	err := Preflight(doc.Procedure, reg, r)
	require.Error(t, err)
	assert.Equal(t, `env.base is not set (pass --env-value base=... or give it in the environment's values)
secret.key is not set: it is not in the secrets file s.yaml, and DART_SECRET_KEY is not set
os.LATER is not set: the variable LATER is not in DART's environment`, err.Error())

	r.Env["base"] = "http://x"
	r.Secrets.File["key"] = "k"
	r.LookupOS = func(string) (string, bool) { return "1", true }
	assert.NoError(t, Preflight(doc.Procedure, reg, r))
}

func TestUsedSessions(t *testing.T) {
	doc := mustParse(t, head+`steps:
  - { id: a, title: A, action: { type: fake.ok, session: web } }
  - { id: b, title: B, action: { type: fake.ok } }
`)
	assert.Equal(t, map[string]bool{"web": true}, usedSessions(doc.Procedure))
}
