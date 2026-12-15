package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testResolver() *Resolver {
	r := &Resolver{
		Inputs:   map[string]any{"name": "Ada", "count": 3, "on": true},
		Env:      map[string]string{"api_url": "http://api"},
		Secrets:  &Secrets{File: map[string]string{"token": "s3cr3t"}, FilePath: "secrets.yaml"},
		LookupOS: func(k string) (string, bool) { return map[string]string{"HOME": "/home/x"}[k], k == "HOME" },
		Redactor: &Redactor{},
	}
	r.SetOutputs("greet", map[string]any{"msg": "hi", "list": []any{1.0, 2.0}})
	return r
}

func TestResolve(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want any
		err  string
	}{
		{name: "plain text", in: "hello", want: "hello"},
		{name: "a whole reference keeps its type", in: "{{input.count}}", want: 3},
		{name: "a whole reference with spaces", in: "{{ input.on }}", want: true},
		{name: "references in text", in: "{{input.name}} x{{input.count}}", want: "Ada x3"},
		{name: "env", in: "{{env.api_url}}/health", want: "http://api/health"},
		{name: "secret", in: "Bearer {{secret.token}}", want: "Bearer s3cr3t"},
		{name: "os", in: "{{os.HOME}}", want: "/home/x"},
		{name: "a step output", in: "say {{steps.greet.outputs.msg}}", want: "say hi"},
		{name: "a list output in text is JSON", in: "l={{steps.greet.outputs.list}}", want: "l=[1,2]"},
		{name: "escaped braces are literal", in: `\{{.Name}} {{input.name}}`, want: "{{.Name}} Ada"},
		{name: "a lone }} is text", in: "a }}", want: "a }}"},
		{name: "maps and lists", in: map[string]any{"a": []any{"{{input.count}}"}}, want: map[string]any{"a": []any{3}}},
		{name: "non-strings pass through", in: 5, want: 5},
		{name: "unterminated", in: "{{input.name", err: "unterminated {{"},
		{name: "an unknown input", in: "{{input.nope}}", err: "input.nope is not set"},
		{name: "an unset env value", in: "{{env.other}}", err: "env.other is not set (pass --env-value other=... or give it in the environment's values)"},
		{name: "an unset secret names both places", in: "{{secret.other}}", err: "secret.other is not set: it is not in the secrets file secrets.yaml, and DART_SECRET_OTHER is not set"},
		{name: "an unset os variable", in: "{{os.NOPE}}", err: "os.NOPE is not set"},
		{name: "a step that has not run", in: "{{steps.later.outputs.x}}", err: "step later has not produced outputs"},
		{name: "an output the step lacks", in: "{{steps.greet.outputs.x}}", err: "step greet has no output x"},
		{name: "an unknown namespace", in: "{{vars.x}}", err: `unknown namespace "vars"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := testResolver().Resolve(tt.in)
			if tt.err != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestResolveRegistersSecrets(t *testing.T) {
	r := testResolver()
	_, err := r.Resolve("{{secret.token}}")
	require.NoError(t, err)
	assert.Equal(t, "x *** y", r.Redactor.String("x s3cr3t y"))
}

func TestSecretEnvName(t *testing.T) {
	for in, want := range map[string]string{"api_token": "DART_SECRET_API_TOKEN", "db.pass-word": "DART_SECRET_DB_PASS_WORD"} {
		assert.Equal(t, want, SecretEnvName(in))
	}
}

func TestSecretsPrefersTheFile(t *testing.T) {
	env := func(k string) (string, bool) { return "from-env", k == "DART_SECRET_A" || k == "DART_SECRET_B" }
	s := &Secrets{File: map[string]string{"a": "from-file"}, LookupEnv: env}
	a, err := s.Get("a")
	require.NoError(t, err)
	assert.Equal(t, "from-file", a)
	b, err := s.Get("b")
	require.NoError(t, err)
	assert.Equal(t, "from-env", b)
	_, err = s.Get("c")
	assert.EqualError(t, err, "secret.c is not set: no --secrets file was given, and DART_SECRET_C is not set")
}
