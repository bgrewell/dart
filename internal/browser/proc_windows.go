//go:build windows

package browser

import (
	"os"
	"os/exec"
)

// setGroup does nothing on Windows, which has no process groups to
// signal; Playwright ends its browsers when the helper's input closes.
func setGroup(*exec.Cmd) {}

// signalGroup kills the helper; Windows cannot ask it to end first.
func signalGroup(cmd *exec.Cmd, _ bool) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill() // it may have ended already
	}
}

// sweep does nothing on Windows.
func sweep(string) []int { return nil }

// alive is never asked on Windows, where sweep kills nothing.
func alive(int) bool { return false }

// answersPipe gives the helper no pipe on Windows, which cannot pass one:
// it answers on stdout, and keeps what a script writes there off it.
func answersPipe(*exec.Cmd) (*os.File, *os.File, error) { return nil, nil, nil }
