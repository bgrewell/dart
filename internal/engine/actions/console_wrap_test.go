package actions

import (
	"context"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/procedure"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A secret that wraps from one row of the screen to the next is cleared
// from everything the run reports: a secret typed on the console, and one
// of the run's own that the guest shows.
func TestConsoleWrappedSecretsAreRedacted(t *testing.T) {
	const runSecret = "R4n-s3cret-value"
	// 40 columns: each secret starts near a row's end and wraps
	row1 := strings.Repeat(".", 36) + "hunt"
	row2 := "er2" + strings.Repeat(" ", 27) + runSecret[:10]
	row3 := runSecret[10:] + " end"
	node := &fakeConsoleNode{screen: fakeScreen{texts: []string{row1 + "\n" + row2 + "\n" + row3}}}

	redactor := &engine.Redactor{}
	redactor.Add(runSecret)
	reg := registry(t, Options{Nodes: map[string]ifaces.Node{"vm1": node}, Environment: "lab",
		ConsoleHost: func(string) error { return nil }, Secrets: redactor.Values})
	doc, issues := procedure.Parse("p.yaml", []byte(consoleHead+`steps:
  - id: password
    title: Type the password
    action: { type: console.type, session: vm, text: "{{secret.pw}}\n" }
    assert:
      - { type: console.text, contains: "$ ", timeout: 1s }
`))
	require.Empty(t, issues)
	plan, issues := engine.Compile(doc, reg)
	require.Empty(t, issues)
	r := &engine.Resolver{Secrets: &engine.Secrets{File: map[string]string{"pw": "hunter2"}}, Redactor: redactor}
	ev := &evidence{files: map[string]string{}}
	res := engine.NewExecutor(r, redactor, engine.WithEvidence(func(string) engine.EvidenceSink { return ev })).Run(context.Background(), plan)
	require.Equal(t, engine.RunFailed, res.Status)

	want := strings.Repeat(".", 36) + "[REDACTED]\n[REDACTED]" + strings.Repeat(" ", 27) + "[REDACTED]\n[REDACTED] end"
	assert.Equal(t, "screen (vt1):\n"+want, res.Steps[0].Assertions[0].Actual)
	assert.Equal(t, map[string]string{"console/password-failure.txt": "screen:" + want + "\n"}, ev.files)
	for _, text := range []string{res.Steps[0].Assertions[0].Actual, ev.files["console/password-failure.txt"]} {
		flat := strings.ReplaceAll(text, "\n", "")
		assert.NotContains(t, flat, "hunter2")
		assert.NotContains(t, flat, runSecret)
		assert.NotContains(t, flat, "hunt")
		assert.NotContains(t, flat, "s3cret")
	}
}

// console.text matches the screen as shown, not as redacted: a secret
// that starts with the text an assertion waits for does not hide it. What
// is reported of the screen is still redacted.
func TestConsoleTextMatchesTheRawScreen(t *testing.T) {
	const pw = "ubuntu@vm-S3cret!"
	tests := []struct {
		name   string
		assert string
		passed bool
	}{
		{name: "the expected text a secret starts with", assert: `{ type: console.text, contains: "ubuntu@vm", timeout: 1s }`, passed: true},
		{name: "a pattern over it", assert: `{ type: console.text, matches: "(?m)^ubuntu@vm$", timeout: 1s }`, passed: true},
		{name: "a failure reports it redacted", assert: `{ type: console.text, contains: "nope", timeout: 1s }`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The last text shown starts the secret: an edge fragment
			node := &fakeConsoleNode{screen: fakeScreen{texts: []string{"Welcome\nubuntu@vm"}}}
			redactor := &engine.Redactor{}
			reg := registry(t, Options{Nodes: map[string]ifaces.Node{"vm1": node}, Environment: "lab",
				ConsoleHost: func(string) error { return nil }, Secrets: redactor.Values})
			doc, issues := procedure.Parse("p.yaml", []byte(consoleHead+`steps:
  - id: login
    title: Log in
    action: { type: console.type, session: vm, text: "{{secret.pw}}\n" }
    assert:
      - `+tt.assert+`
`))
			require.Empty(t, issues)
			plan, issues := engine.Compile(doc, reg)
			require.Empty(t, issues)
			r := &engine.Resolver{Secrets: &engine.Secrets{File: map[string]string{"pw": pw}}, Redactor: redactor}
			ev := &evidence{files: map[string]string{}}
			res := engine.NewExecutor(r, redactor, engine.WithEvidence(func(string) engine.EvidenceSink { return ev })).Run(context.Background(), plan)
			a := res.Steps[0].Assertions[0]
			assert.Equal(t, tt.passed, a.Status == engine.StepPassed, a.Actual+a.Message)
			if tt.passed {
				assert.Equal(t, "on screen", a.Actual)
				assert.Empty(t, ev.files)
				return
			}
			assert.Equal(t, "screen (vt1):\nWelcome\n[REDACTED]", a.Actual)
			assert.Equal(t, "screen:Welcome\n[REDACTED]\n", ev.files["console/login-failure.txt"])
		})
	}
}
