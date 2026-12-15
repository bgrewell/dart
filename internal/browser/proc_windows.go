//go:build windows

package browser

import "os/exec"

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
func sweep(string) {}
