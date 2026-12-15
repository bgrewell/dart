//go:build !windows

package browser

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// setGroup starts the helper in a process group of its own, so stopping
// it stops what it started.
func setGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// signalGroup sends the helper's process group SIGTERM, or SIGKILL.
func signalGroup(cmd *exec.Cmd, kill bool) {
	if cmd.Process == nil {
		return
	}
	sig := syscall.SIGTERM
	if kill {
		sig = syscall.SIGKILL
	}
	_ = syscall.Kill(-cmd.Process.Pid, sig) // a group that has ended cannot be signaled, which is fine
}

// sweep kills any process left whose command line names dir, the
// helper's own directory: Playwright starts a browser in a process group
// of its own, with its profile under TMPDIR, which is dir. It needs
// /proc, so it does nothing where there is none.
func sweep(dir string) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	self := os.Getpid()
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || !strings.Contains(string(data), dir) {
			continue
		}
		_ = syscall.Kill(pid, syscall.SIGKILL) // it may have ended meanwhile
	}
}

// answersPipe gives the helper a pipe of its own for its answers, as fd
// 3, so nothing a script it runs writes on stdout can be taken for one.
// It returns the end DART reads and the end to close once the helper has
// started.
func answersPipe(cmd *exec.Cmd) (*os.File, *os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	cmd.ExtraFiles = []*os.File{w}
	cmd.Env = append(cmd.Env, AnswersFDEnv+"=3")
	return r, w, nil
}
