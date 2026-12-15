package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeEnv is an Environment that records its calls.
type fakeEnv struct {
	calls      []string
	setupErr   error
	cleanupErr error
	panics     bool
	onSetup    func()
	facts      map[string]map[string]string
}

func (f *fakeEnv) ID() string          { return "lab" }
func (f *fakeEnv) CleanupMode() string { return "created" }
func (f *fakeEnv) Setup(ctx context.Context) (*EnvironmentStage, error) {
	f.calls = append(f.calls, "setup")
	if f.onSetup != nil {
		f.onSetup()
	}
	if f.panics {
		panic("bad node")
	}
	return &EnvironmentStage{Items: []EnvironmentItem{{Kind: "node", Name: "app", Action: "setup", Status: EnvPassed}}}, f.setupErr
}
func (f *fakeEnv) Cleanup() (*EnvironmentStage, error) {
	f.calls = append(f.calls, "cleanup")
	return &EnvironmentStage{Items: []EnvironmentItem{{Kind: "node", Name: "app", Action: "teardown", Status: EnvPassed}}}, f.cleanupErr
}
func (f *fakeEnv) HasNode(n string) bool { _, ok := f.facts[n]; return ok }
func (f *fakeEnv) NodeFact(n, fact string) (string, error) {
	v, ok := f.facts[n][fact]
	if !ok {
		return "", errors.New("no such fact")
	}
	return v, nil
}

const envSteps = head + `steps:
  - { id: a, title: A, action: { type: fake.ok } }
  - { id: b, title: B, action: { type: fake.ok } }
`

func runWithEnv(t *testing.T, ctx context.Context, env *fakeEnv, src string) (*RunResult, []string) {
	t.Helper()
	plan, issues := Compile(mustParse(t, src), fakeRegistry(t))
	require.Empty(t, issues)
	var events []string
	r := NewExecutor(&Resolver{Nodes: env}, &Redactor{}, WithEnvironment(env), OnEvent(func(e Event) {
		events = append(events, strings.TrimSpace(string(e.Type)+" "+e.Step+" "+e.Status))
	})).Run(ctx, plan)
	return r, events
}

// The environment is set up after the run starts and cleaned up before it
// finishes, around the steps.
func TestExecutorEnvironmentOrder(t *testing.T) {
	env := &fakeEnv{}
	res, events := runWithEnv(t, context.Background(), env, envSteps)
	assert.Equal(t, RunPassed, res.Status)
	assert.Equal(t, []string{
		"run.started  running",
		"environment.setup.started  running",
		"environment.setup.finished  passed",
		"step.started a", "action.completed a passed", "assertion.completed a passed", "step.finished a passed",
		"step.started b", "action.completed b passed", "assertion.completed b passed", "step.finished b passed",
		"outcome.reached",
		"environment.cleanup.started  running",
		"environment.cleanup.finished  passed",
		"run.finished  passed",
	}, events)
	require.NotNil(t, res.Environment)
	assert.Equal(t, "lab", res.Environment.ID)
	assert.Equal(t, "created", res.Environment.CleanupMode)
	assert.Equal(t, EnvPassed, res.Environment.Setup.Status)
	assert.Equal(t, []EnvironmentItem{{Kind: "node", Name: "app", Action: "teardown", Status: EnvPassed}}, res.Environment.Cleanup.Items)
}

// Cleanup runs however the run ends.
func TestExecutorEnvironmentCleanupAlways(t *testing.T) {
	tests := []struct {
		name    string
		env     *fakeEnv
		src     string
		cancel  bool
		status  RunStatus
		err     string
		steps   string
		cleanup string
	}{
		{name: "setup fails", env: &fakeEnv{setupErr: errors.New("lxd: cannot connect")}, src: envSteps,
			status: RunError, err: "environment setup failed: lxd: cannot connect", steps: "a=skipped b=skipped", cleanup: EnvPassed},
		{name: "setup panics", env: &fakeEnv{panics: true}, src: envSteps,
			status: RunError, err: "environment setup failed: internal error: bad node", steps: "a=skipped b=skipped", cleanup: EnvPassed},
		{name: "a step fails", env: &fakeEnv{}, src: head + "steps:\n  - { id: a, title: A, action: { type: fake.fail } }\n  - { id: b, title: B, action: { type: fake.ok } }\n",
			status: RunError, steps: "a=error b=skipped", cleanup: EnvPassed},
		{name: "a terminal outcome", env: &fakeEnv{}, src: head + `outcomes:
  ok: { default: true }
  stop: { assert: [{ type: fake.check, pass: true }] }
steps:
  - { id: a, title: A, action: { type: fake.ok }, decide: [stop], assert: [{ type: fake.check, pass: false }] }
  - { id: b, title: B, action: { type: fake.ok } }
`, status: RunPassed, steps: "a=passed b=skipped", cleanup: EnvPassed},
		{name: "canceled during setup", env: &fakeEnv{}, cancel: true, src: envSteps,
			status: RunCanceled, err: "the run was canceled", steps: "a=skipped b=skipped", cleanup: EnvPassed},
		{name: "cleanup fails", env: &fakeEnv{cleanupErr: errors.New("busy")}, src: envSteps,
			status: RunPassed, steps: "a=passed b=passed", cleanup: EnvError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.cancel {
				tt.env.onSetup = cancel
			}
			res, _ := runWithEnv(t, ctx, tt.env, tt.src)
			assert.Equal(t, tt.status, res.Status)
			if tt.err != "" {
				assert.Equal(t, tt.err, res.Error)
			}
			assert.Equal(t, tt.steps, statuses(res))
			assert.Equal(t, []string{"setup", "cleanup"}, tt.env.calls, "cleaned up exactly once")
			assert.Equal(t, tt.cleanup, res.Environment.Cleanup.Status)
		})
	}
	// A canceled setup is reported as canceled, not as an error
	ctx, cancel := context.WithCancel(context.Background())
	env := &fakeEnv{onSetup: cancel, setupErr: context.Canceled}
	res, _ := runWithEnv(t, ctx, env, envSteps)
	assert.Equal(t, EnvCanceled, res.Environment.Setup.Status)
	assert.Equal(t, RunCanceled, res.Status)
}

func TestEnvironmentStageRedacts(t *testing.T) {
	r := &Redactor{}
	r.Add("s3cret")
	var got []Event
	st := SetupEnvironment(context.Background(), &fakeEnv{setupErr: errors.New("token s3cret refused")}, r, func(e Event) { got = append(got, e) })
	assert.Equal(t, "token *** refused", st.Error)
	assert.Equal(t, "token *** refused", got[1].Message)
	assert.True(t, got[1].HasValue)
}

// env.nodes.<node>.<fact> reads the environment's facts at step time;
// pre-flight checks only that the node exists.
func TestResolverNodeFacts(t *testing.T) {
	env := &fakeEnv{facts: map[string]map[string]string{"app": {"ipv4": "10.0.0.2", "ipv4.eth0": "10.0.0.3"}, "db.main": {"ipv4": "10.0.0.9"}}}
	r := &Resolver{Nodes: env}
	tests := []struct{ in, want, err string }{
		{in: "http://{{env.nodes.app.ipv4}}:8080", want: "http://10.0.0.2:8080"},
		{in: "{{env.nodes.app.ipv4.eth0}}", want: "10.0.0.3"},
		{in: "{{env.nodes.db.main.ipv4}}", want: "10.0.0.9"},
		{in: "{{env.nodes.app.mac}}", err: "env.nodes.app.mac is not available: no such fact"},
		{in: "{{env.nodes.web.ipv4}}", err: "env.nodes.web.ipv4 is not available: the environment has no node web"},
		{in: "{{env.nodes.app}}", err: "env.nodes.app: a node fact has the form env.nodes.<node>.<fact>"},
	}
	for _, tt := range tests {
		got, err := r.Resolve(tt.in)
		if tt.err != "" {
			assert.EqualError(t, err, tt.err, tt.in)
			continue
		}
		require.NoError(t, err, tt.in)
		assert.Equal(t, tt.want, got)
	}
	_, err := (&Resolver{}).Resolve("{{env.nodes.app.ipv4}}")
	assert.EqualError(t, err, "env.nodes.app.ipv4 is not available: the run has no environment; pass --env with one that defines node app")

	proc := mustParse(t, head+`steps:
  - { id: a, title: A, action: { type: fake.ok, doc: "{{env.nodes.app.ipv4}} {{env.nodes.web.ipv4}}" } }
`).Procedure
	err = Preflight(proc, fakeRegistry(t), &Resolver{Nodes: &fakeEnv{facts: map[string]map[string]string{"app": {}}}})
	assert.EqualError(t, err, "env.nodes.web.ipv4 is not available: the environment has no node web")
}
