//go:build !windows

package browser

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nopCloser stands in for the helper's input.
type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// endedProcess is a helper that has ended, leaving dir and whatever runs
// from it.
func endedProcess(dir string, log io.Writer) *process {
	dead := make(chan struct{})
	close(dead)
	return &process{dir: dir, stdin: nopCloser{io.Discard}, log: log, dead: dead,
		goneWait: 5 * time.Second, removeTries: 5, removeBackoff: 50 * time.Millisecond}
}

func needProc(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("the sweep needs /proc")
	}
	if os.Geteuid() == 0 {
		t.Skip("root can remove a directory that cannot be written to")
	}
}

// writer starts a shell writing into dir/profile/Default in a loop, as
// a browser writes its profile, until that directory is gone: it adds to
// a directory, and never makes one again once removed. Named, its
// command line names dir, so the sweep finds it; otherwise it has dir
// only in its environment, as a dying process the sweep missed.
func writer(t *testing.T, dir string, named bool) *exec.Cmd {
	t.Helper()
	script := `i=0; while [ -d "$D/profile/Default" ]; do
  mkdir "$D/profile/Default/d$i" 2>/dev/null && : > "$D/profile/Default/d$i/f" 2>/dev/null; i=$((i+1)); done`
	args := []string{"-c", script}
	if named {
		args = append(args, "browser", "--user-data-dir="+dir)
	}
	cmd := exec.Command("sh", args...)
	cmd.Env = append(os.Environ(), "D="+dir)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(dir, "profile", "Default", "d1", "f"))
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, "the writer is writing")
	return cmd
}

// Stopping a helper that has ended kills the browser it left, waits for
// it to be gone, and removes the directory, though another process is
// still writing into it until it is gone.
func TestShutdownWaitsForTheBrowserAndRemovesItsDirectory(t *testing.T) {
	needProc(t)
	dir, err := os.MkdirTemp("", "dart-browser-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "profile", "Default"), 0o755))
	browser := writer(t, dir, true)
	// Another goes on writing for a moment, as a browser that is dying
	// does, then ends
	dying := writer(t, dir, false)
	time.AfterFunc(300*time.Millisecond, func() { _ = dying.Process.Kill() })

	var log bytes.Buffer
	require.NoError(t, endedProcess(dir, &log).shutdown(context.Background()))
	assert.False(t, alive(browser.Process.Pid), "the browser is gone once stop returns")
	_, err = os.Stat(dir)
	assert.True(t, os.IsNotExist(err), "the directory is removed")
	assert.NotContains(t, log.String(), "could not remove")
}

// A directory that cannot be removed is a note in the helper's log, not
// an error: a run's result does not hang on what TMPDIR keeps.
func TestShutdownLeftoverDirectoryIsANote(t *testing.T) {
	needProc(t)
	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	require.NoError(t, os.MkdirAll(locked, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(locked, "f"), nil, 0o644))
	require.NoError(t, os.Chmod(locked, 0o555))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	var log bytes.Buffer
	p := endedProcess(dir, &log)
	p.removeTries, p.removeBackoff = 2, time.Millisecond
	require.NoError(t, p.shutdown(context.Background()))
	assert.Contains(t, log.String(), "dart: could not remove the browser helper's directory: ")
	assert.Contains(t, log.String(), "permission denied")
}

// removeDir tries again while the directory cannot be removed, and gives
// up after its tries.
func TestRemoveDirRetries(t *testing.T) {
	needProc(t)
	for _, tt := range []struct {
		tries int
		ok    bool
	}{{1, false}, {6, true}} {
		dir := t.TempDir()
		locked := filepath.Join(dir, "locked")
		require.NoError(t, os.MkdirAll(locked, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(locked, "f"), nil, 0o644))
		require.NoError(t, os.Chmod(locked, 0o555))
		unlocked := make(chan struct{})
		go func() {
			defer close(unlocked)
			time.Sleep(100 * time.Millisecond)
			_ = os.Chmod(locked, 0o755)
		}()
		err := removeDir(dir, tt.tries, 20*time.Millisecond) // 20+40+80+160+320ms between tries
		<-unlocked
		if tt.ok {
			assert.NoError(t, err)
			_, err = os.Stat(dir)
			assert.True(t, os.IsNotExist(err))
		} else {
			assert.ErrorIs(t, err, os.ErrPermission)
		}
	}
}

// alive is false for a process that has ended, zombie or reaped.
func TestAlive(t *testing.T) {
	needProc(t)
	assert.True(t, alive(os.Getpid()))
	cmd := exec.Command("sh", "-c", "exit 0")
	require.NoError(t, cmd.Start())
	pid := cmd.Process.Pid
	require.Eventually(t, func() bool { return !alive(pid) }, 5*time.Second, 10*time.Millisecond, "a zombie is not alive")
	require.NoError(t, cmd.Wait())
	assert.False(t, alive(pid))
}
