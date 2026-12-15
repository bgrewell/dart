package actions

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeNode records commands and returns a fixed result.
type fakeNode struct {
	mu       sync.Mutex
	commands []string
	stdout   string
	stderr   string
	code     int
	err      error
	block    chan struct{}
}

func (f *fakeNode) Setup() error    { return nil }
func (f *fakeNode) Teardown() error { return nil }
func (f *fakeNode) Close() error    { return nil }
func (f *fakeNode) Execute(cmd string, _ ...execution.ExecutionOption) (*execution.ExecutionResult, error) {
	if IsKillCommand(cmd) {
		// The command it would kill is a fake one, already gone
		return EndedKillResult(cmd), nil
	}
	cmd, _ = UnwrapCommand(cmd)
	f.mu.Lock()
	f.commands = append(f.commands, cmd)
	f.mu.Unlock()
	if f.block != nil {
		<-f.block
	}
	if f.err != nil {
		return nil, f.err
	}
	return &execution.ExecutionResult{ExitCode: f.code, Stdout: strings.NewReader(f.stdout), Stderr: strings.NewReader(f.stderr)}, nil
}

func registry(t *testing.T, opts Options) *engine.Registry {
	reg := engine.NewRegistry()
	require.NoError(t, Register(reg, opts))
	return reg
}

func TestCLIExec(t *testing.T) {
	tests := []struct {
		name    string
		node    *fakeNode
		params  engine.Params
		command string
		err     string
		check   func(t *testing.T, o *engine.Observation)
	}{
		{
			name: "stdout JSON is the document", node: &fakeNode{stdout: `{"a": 1}` + "\n", stderr: "warn", code: 0},
			params: engine.Params{"command": "echo hi"}, command: "echo hi",
			check: func(t *testing.T, o *engine.Observation) {
				assert.Equal(t, 0, o.CLI.ExitCode)
				assert.Equal(t, "warn", o.CLI.Stderr)
				assert.True(t, o.HasDocument)
				assert.Equal(t, map[string]any{"a": 1.0}, o.Document)
			},
		},
		{
			name: "plain stdout has no document", node: &fakeNode{stdout: "hello", code: 3},
			params: engine.Params{"command": "x"}, command: "x",
			check: func(t *testing.T, o *engine.Observation) {
				assert.False(t, o.HasDocument)
				assert.Equal(t, 3, o.CLI.ExitCode)
			},
		},
		{
			name: "env and workdir are a shell prefix", node: &fakeNode{},
			params:  engine.Params{"command": "run", "env": map[string]any{"B": "it's", "A": 1}, "workdir": "/tmp/a b"},
			command: `A='1'; export A; B='it'\''s'; export B; cd -- '/tmp/a b' || exit 1; run`,
		},
		{
			name: "an unknown target", node: &fakeNode{},
			params: engine.Params{"command": "x", "target": "web"}, err: "node web is not defined: the run has no environment; pass --env with one that defines it",
		},
		{
			name: "a node error", node: &fakeNode{err: errors.New("ssh down")},
			params: engine.Params{"command": "x"}, err: "ssh down",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, _ := registry(t, Options{Nodes: map[string]ifaces.Node{LocalTarget: tt.node}}).LookupAction("cli.exec")
			obs, err := a.Run(context.Background(), engine.StepContext{}, tt.params)
			if tt.err != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.err)
				return
			}
			require.NoError(t, err)
			if tt.command != "" {
				assert.Equal(t, []string{tt.command}, tt.node.commands)
			}
			if tt.check != nil {
				tt.check(t, obs)
			}
		})
	}
}

func TestCLIExecImplicit(t *testing.T) {
	a, _ := registry(t, Options{}).LookupAction("cli.exec")
	assert.Equal(t, "cli.exit_code", a.ImplicitType)
	assert.True(t, a.Implicit(&engine.Observation{CLI: &engine.CLIRecord{ExitCode: 0}}).Passed)
	v := a.Implicit(&engine.Observation{CLI: &engine.CLIRecord{ExitCode: 2, Stderr: "no such file"}})
	assert.False(t, v.Passed)
	assert.Equal(t, "exit code 0", v.Expected)
	assert.Equal(t, "exit code 2", v.Actual)
	assert.Contains(t, v.Message, "no such file")
	assert.Contains(t, v.Message, "cli.exit_code")
	assert.Equal(t, []string{"cli.exit_code", "cli.exit_code_not"}, a.ImplicitUnless)
}

func TestCLIExecPreflightChecksTheTarget(t *testing.T) {
	nodes := map[string]ifaces.Node{LocalTarget: &fakeNode{}}
	a, _ := registry(t, Options{Nodes: nodes}).LookupAction("cli.exec")
	tests := []struct {
		name    string
		params  engine.Params
		pending map[string]bool
		want    string
	}{
		{name: "the default target", params: engine.Params{"command": "x"}},
		{name: "local", params: engine.Params{"command": "x", "target": "local"}},
		{name: "an undefined target", params: engine.Params{"command": "x", "target": "control-plane"}, want: "node control-plane is not defined: the run has no environment; pass --env with one that defines it"},
		{name: "a target that waits for a step", params: engine.Params{"command": "x"}, pending: map[string]bool{"target": true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := a.Preflight(tt.params, tt.pending)
			if tt.want == "" {
				assert.Empty(t, errs)
				return
			}
			require.Len(t, errs, 1)
			assert.EqualError(t, errs[0], tt.want)
		})
	}
}

func TestCLIExecTimeoutAndCancel(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	nodes := map[string]ifaces.Node{LocalTarget: &fakeNode{block: block}}
	a, _ := registry(t, Options{Nodes: nodes}).LookupAction("cli.exec")
	_, err := a.Run(context.Background(), engine.StepContext{}, engine.Params{"command": "sleep", "timeout": "20ms"})
	assert.EqualError(t, err, "timed out after 20ms; the command had already ended")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = a.Run(ctx, engine.StepContext{}, engine.Params{"command": "sleep"})
	assert.EqualError(t, err, "context canceled; the command had already ended")
}

func TestHTTPRequest(t *testing.T) {
	var got struct {
		method, ctype, auth, body string
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got.method, got.ctype, got.auth, got.body = r.Method, r.Header.Get("Content-Type"), r.Header.Get("Authorization"), string(b)
		switch r.URL.Path {
		case "/json":
			w.Header().Set("X-Id", "7")
			_, _ = io.WriteString(w, `{"items": [1, 2]}`)
		case "/slow":
			time.Sleep(200 * time.Millisecond)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "not found")
		}
	}))
	defer srv.Close()
	a, _ := registry(t, Options{}).LookupAction("http.request")

	obs, err := a.Run(context.Background(), engine.StepContext{}, engine.Params{"url": srv.URL + "/json"})
	require.NoError(t, err)
	assert.Equal(t, "GET", got.method)
	assert.Equal(t, 200, obs.HTTP.Status)
	assert.Equal(t, "7", obs.HTTP.Headers["X-Id"])
	assert.Equal(t, map[string]any{"items": []any{1.0, 2.0}}, obs.Document)
	assert.Nil(t, a.Implicit, "http.request has no implicit status check")

	obs, err = a.Run(context.Background(), engine.StepContext{}, engine.Params{"url": srv.URL + "/x", "method": "post", "body": map[string]any{"a": 1}, "headers": map[string]any{"Authorization": "Bearer t"}})
	require.NoError(t, err)
	assert.Equal(t, "POST", got.method)
	assert.Equal(t, "application/json", got.ctype)
	assert.Equal(t, "Bearer t", got.auth)
	assert.JSONEq(t, `{"a": 1}`, got.body)
	assert.Equal(t, 404, obs.HTTP.Status)
	assert.Equal(t, "not found", obs.HTTP.Body)
	assert.False(t, obs.HasDocument)

	_, err = a.Run(context.Background(), engine.StepContext{}, engine.Params{"url": srv.URL, "method": "PUT", "body": "raw text"})
	require.NoError(t, err)
	assert.Equal(t, "raw text", got.body)
	assert.Empty(t, got.ctype)

	_, err = a.Run(context.Background(), engine.StepContext{}, engine.Params{"url": srv.URL + "/slow", "timeout": "20ms"})
	assert.ErrorContains(t, err, "context deadline exceeded")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = a.Run(ctx, engine.StepContext{}, engine.Params{"url": srv.URL + "/json"})
	assert.ErrorContains(t, err, "context canceled")
}

func TestHTTPRequestChecksMethod(t *testing.T) {
	check, _ := registry(t, Options{}).Action("http.request")
	assert.Empty(t, check(map[string]any{"url": "u", "method": "patch"}))
	assert.Empty(t, check(map[string]any{"url": "u", "method": "{{input.m}}"}))
	problems := check(map[string]any{"url": "u", "method": "FETCH"})
	require.Len(t, problems, 1)
	assert.Contains(t, problems[0].Message, `method "FETCH" is not one of GET`)
	check, _ = registry(t, Options{}).Action("cli.exec")
	problems = check(map[string]any{"command": "x", "env": map[string]any{"BAD NAME": "v"}})
	require.Len(t, problems, 1)
	assert.Contains(t, problems[0].Message, `env name "BAD NAME" is not a valid variable name`)
}
