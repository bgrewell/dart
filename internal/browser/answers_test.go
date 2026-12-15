//go:build !windows

package browser

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shellHelper is a helper that answers hello and one echo on the fd
// DART names, and then writes on stdout what looks like answers: a
// script's noise, which must not be taken for them. Until its first
// answer on the fd, stdout is read for answers, as a helper that does
// not take the fd answers there; nothing but the helper runs before
// hello.
const shellHelper = `
fd="${DART_HELPER_ANSWERS_FD:?no answers fd}"
read -r hello
printf '%s\n' '{"id":1,"result":{"protocol":1,"node":"22.6.0","playwright":"1.65.2","capabilities":["hello","echo","shutdown"]}}' >&"$fd"
read -r echo
echo '{"id": 2, "result": {"forged": true}}'
echo 'console.log noise'
printf '%s\n' '{"id":2,"result":{"real":true}}' >&"$fd"
read -r shutdown
printf '%s\n' '{"id":3,"result":{}}' >&"$fd"
`

// The helper answers on fd 3 when DART passes it: from its first answer
// there, what it writes on stdout is logged, never taken for an answer.
func TestDriverReadsAnswersOnFD3(t *testing.T) {
	log := &safeLog{}
	d := New(Options{Log: log, KillGrace: 300 * time.Millisecond, Env: os.Environ()})
	d.opts.command = func(string) *exec.Cmd { return exec.Command("sh", "-c", shellHelper) }
	t.Cleanup(func() { _ = d.Close(context.Background()) })

	var out map[string]any
	require.NoError(t, d.Call(context.Background(), "echo", map[string]any{}, time.Second, &out))
	assert.Equal(t, map[string]any{"real": true}, out)
	assert.Equal(t, "22.6.0", d.info.Node)
	require.NoError(t, d.Close(context.Background()))
	assert.Contains(t, log.String(), `dart: stdout: {"id": 2, "result": {"forged": true}}`)
	assert.Contains(t, log.String(), "dart: stdout: console.log noise")
}

// A helper a step stopped answers no more: every later call returns the
// first reason given, as ErrStopped.
func TestDriverStop(t *testing.T) {
	d, _ := fakeDriver(t, "ok")
	require.NoError(t, d.Call(context.Background(), "echo", map[string]any{}, time.Second, nil))
	d.Stop("the browser helper was stopped after step s timed out")
	d.Stop("a second reason is not kept")
	for range 2 {
		err := d.Call(context.Background(), "echo", map[string]any{}, time.Second, nil)
		var stopped *StoppedError
		require.ErrorAs(t, err, &stopped)
		assert.EqualError(t, err, "the browser helper was stopped after step s timed out")
		assert.ErrorIs(t, err, ErrStopped)
	}
	select {
	case <-d.proc.dead:
	case <-time.After(5 * time.Second):
		t.Fatal("the helper is still running")
	}

	// A driver whose helper never started is refused the same way
	idle := New(Options{})
	idle.Stop("stopped before it started")
	assert.EqualError(t, idle.Call(context.Background(), "echo", nil, time.Second, nil), "stopped before it started")
	assert.False(t, idle.Started())
}

func TestTypeScriptArgs(t *testing.T) {
	tests := []struct {
		version string
		args    []string
		err     string
	}{
		{"20.18.0", nil, "TypeScript playwright: scripts need Node 22.6 or later; this is Node 20.18.0; use .js/.mjs or upgrade"},
		{"22.5.1", nil, "TypeScript playwright: scripts need Node 22.6 or later; this is Node 22.5.1; use .js/.mjs or upgrade"},
		{"22.6.0", []string{"--experimental-strip-types"}, ""},
		{"23.5.9", []string{"--experimental-strip-types"}, ""},
		{"23.6.0", nil, ""},
		{"24.1.0", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.version, func(t *testing.T) {
			args, err := TypeScriptArgs(tt.version)
			if tt.err != "" {
				assert.EqualError(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.args, args)
		})
	}
}

func TestNodeVersion(t *testing.T) {
	dir := t.TempDir()
	node := filepath.Join(dir, "node")
	require.NoError(t, os.WriteFile(node, []byte("#!/bin/sh\necho v22.6.0\n"), 0o700))
	v, err := NodeVersion(context.Background(), node)
	require.NoError(t, err)
	assert.Equal(t, "22.6.0", v)

	_, err = NodeVersion(context.Background(), filepath.Join(dir, "missing"))
	assert.ErrorContains(t, err, "running "+filepath.Join(dir, "missing")+" --version")
}

// The node arguments go before the helper's script.
func TestDriverNodeArgs(t *testing.T) {
	dir := t.TempDir()
	node := filepath.Join(dir, "node")
	argsFile := filepath.Join(dir, "args")
	require.NoError(t, os.WriteFile(node, []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then echo v22.7.0; exit 0; fi\necho \"$@\" > "+argsFile+"\nexit 3\n"), 0o700))
	d := New(Options{Node: node, NodeArgs: []string{"--experimental-strip-types"}, KillGrace: 300 * time.Millisecond})
	err := d.Call(context.Background(), "echo", nil, time.Second, nil)
	require.Error(t, err)
	data, err := os.ReadFile(argsFile)
	require.NoError(t, err)
	assert.Regexp(t, `^--experimental-strip-types /\S+/helper\.mjs\n$`, string(data))
}
