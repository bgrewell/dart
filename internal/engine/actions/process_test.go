//go:build !windows

package actions

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func localNode() ifaces.Node {
	return nodetypes.NewLocalNode(LocalTarget, nil, "")
}

// The wrapper that makes a command killable changes nothing the cli.*
// assertions read: the exit code, stdout and stderr are byte for byte
// those of the command run as it is.
func TestKillableWrapperIsTransparent(t *testing.T) {
	// Pid files go to a directory of the test's own, so other tests'
	// commands cannot be mistaken for leftovers
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	node := localNode()
	commands := []string{
		"true",
		"false",
		"exit 42",
		"echo hello",
		"printf 'no newline'",
		"printf 'a\\nb\\n\\n'",
		"echo out; echo err >&2; exit 3",
		"echo 'it'\"'\"'s quoted' \"$((1+2))\"",
		`printf '%s\n' "$0" >/dev/null; echo $#`,
		"for i in 1 2 3; do echo $i; done | wc -l",
		"cat",
		"sh -c 'exit 7'",
		"(sleep 0.1 && echo late) & wait",
		"printf '\\000\\001binary' | od -c | head -1",
		"echo '{\"a\": [1, 2]}'",
	}
	for _, cmd := range commands {
		t.Run(cmd, func(t *testing.T) {
			plain, err := node.Execute(cmd)
			require.NoError(t, err)
			wrapped, err := killer{grace: time.Second}.execute(context.Background(), node, cmd, 0, true)
			require.NoError(t, err)
			assert.Equal(t, plain.ExitCode, wrapped.ExitCode, "exit code")
			ps, _ := plain.StdoutBytes()
			ws, _ := wrapped.StdoutBytes()
			assert.Equal(t, string(ps), string(ws), "stdout")
			pe, _ := plain.StderrBytes()
			we, _ := wrapped.StderrBytes()
			assert.Equal(t, string(pe), string(we), "stderr")
		})
	}
	// No pid file is left behind
	left, err := filepath.Glob(filepath.Join(tmp, "dart-pid-*"))
	require.NoError(t, err)
	assert.Empty(t, left, "pid files were left")
}

// alive reports whether the process with pid exists.
func alive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// startedPIDs waits for the command to write its children's pids.
func startedPIDs(t *testing.T, file string, n int) []int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(file)
		if fields := strings.Fields(string(data)); err == nil && len(fields) >= n {
			var pids []int
			for _, f := range fields {
				p, err := strconv.Atoi(f)
				require.NoError(t, err)
				pids = append(pids, p)
			}
			return pids
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the command did not start")
	return nil
}

func gone(t *testing.T, pids []int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for _, p := range pids {
		for alive(p) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		assert.False(t, alive(p), "process %d is still running", p)
	}
}

// A command that runs past its timeout, or whose run is canceled, is
// killed with every process it started.
func TestCLIExecKillsTheProcessGroup(t *testing.T) {
	a, _ := registry(t, Options{Nodes: map[string]ifaces.Node{LocalTarget: localNode()}, KillGrace: 500 * time.Millisecond}).LookupAction("cli.exec")
	pids := filepath.Join(t.TempDir(), "pids")
	command := `sleep 30 & echo $! > ` + pids + `.tmp; sleep 31 & echo $! >> ` + pids + `.tmp; mv ` + pids + `.tmp ` + pids + `; wait`

	start := time.Now()
	_, err := a.Run(context.Background(), engine.StepContext{}, engine.Params{"command": command, "timeout": "300ms"})
	require.Error(t, err)
	assert.Equal(t, "timed out after 300ms; the process group was killed", err.Error())
	gone(t, startedPIDs(t, pids, 2))
	assert.Less(t, time.Since(start), 10*time.Second)

	require.NoError(t, os.Remove(pids))
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		startedPIDs(t, pids, 2)
		cancel()
	}()
	_, err = a.Run(ctx, engine.StepContext{}, engine.Params{"command": command})
	require.Error(t, err)
	assert.Equal(t, "context canceled; the process group was killed", err.Error())
	gone(t, startedPIDs(t, pids, 2))
}

// A command that ignores SIGTERM is sent SIGKILL after the grace period.
func TestCLIExecKillsWhatIgnoresTERM(t *testing.T) {
	a, _ := registry(t, Options{Nodes: map[string]ifaces.Node{LocalTarget: localNode()}, KillGrace: 400 * time.Millisecond}).LookupAction("cli.exec")
	pids := filepath.Join(t.TempDir(), "pids")
	command := `trap '' TERM; sh -c 'trap "" TERM; sleep 30' & echo $! > ` + pids + `.tmp; mv ` + pids + `.tmp ` + pids + `; wait`
	start := time.Now()
	_, err := a.Run(context.Background(), engine.StepContext{}, engine.Params{"command": command, "timeout": "200ms"})
	require.Error(t, err)
	assert.Equal(t, "timed out after 200ms; the process group was killed", err.Error())
	gone(t, startedPIDs(t, pids, 1))
	assert.GreaterOrEqual(t, time.Since(start), 600*time.Millisecond, "it waited for the grace period")
}

// The one difference: a command a signal ends exits 128 plus the
// signal, where the node reports -1, and the shell's notice is not
// printed.
func TestKillableWrapperSignalExit(t *testing.T) {
	r, err := killer{grace: time.Second}.execute(context.Background(), localNode(), "echo before; kill -TERM $$; echo after", 0, true)
	require.NoError(t, err)
	assert.Equal(t, 143, r.ExitCode)
	out, _ := r.StdoutBytes()
	errOut, _ := r.StderrBytes()
	assert.Equal(t, "before\n", string(out))
	assert.Empty(t, string(errOut))
}

// A command that ends on SIGTERM while a process it started ignores it:
// the kill waits out the grace period and kills what is left, though
// the wrapper is gone with its pid file.
func TestCLIExecKillsChildrenThatOutliveTheCommand(t *testing.T) {
	a, _ := registry(t, Options{Nodes: map[string]ifaces.Node{LocalTarget: localNode()}, KillGrace: 400 * time.Millisecond}).LookupAction("cli.exec")
	pids := filepath.Join(t.TempDir(), "pids")
	command := `sh -c 'trap "" TERM; sleep 30' & echo $! > ` + pids + `.tmp; mv ` + pids + `.tmp ` + pids + `; sleep 31`
	start := time.Now()
	_, err := a.Run(context.Background(), engine.StepContext{}, engine.Params{"command": command, "timeout": "200ms"})
	require.Error(t, err)
	assert.Equal(t, "timed out after 200ms; the process group was killed", err.Error())
	gone(t, startedPIDs(t, pids, 1))
	assert.GreaterOrEqual(t, time.Since(start), 600*time.Millisecond, "it waited for the grace period")
}

func TestUnwrapCommand(t *testing.T) {
	for _, cmd := range []string{"echo hi", "echo 'it''s'", `a'b'\''c`, ""} {
		c, err := wrapKillable(cmd, "/tmp")
		require.NoError(t, err)
		got, ok := UnwrapCommand(c.command)
		assert.True(t, ok)
		assert.Equal(t, cmd, got)
		assert.False(t, IsKillCommand(c.command))
	}
	_, ok := UnwrapCommand("echo hi")
	assert.False(t, ok)
}
