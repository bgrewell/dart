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
// of its own, with its profile under TMPDIR, which is dir. It returns the
// processes it killed. It needs /proc, so it does nothing where there is
// none.
func sweep(dir string) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	self := os.Getpid()
	var killed []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || !strings.Contains(string(data), dir) {
			continue
		}
		if syscall.Kill(pid, syscall.SIGKILL) == nil { // it may have ended meanwhile
			killed = append(killed, pid)
		}
	}
	return killed
}

// alive reports whether the process pid still runs: it is in /proc, and
// not a zombie, which writes nothing more. Without /proc, it says no.
func alive(pid int) bool {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return false
	}
	// The state follows the command name, which is in parentheses and
	// may hold any character
	i := strings.LastIndexByte(string(data), ')')
	if i < 0 || i+2 >= len(data) {
		return false
	}
	switch data[i+2] {
	case 'Z', 'X', 'x':
		return false
	}
	return true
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
