package actions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/internal/helpers"
	"github.com/bgrewell/dart/pkg/ifaces"
)

// DefaultKillGrace is how long a command has to end after SIGTERM before
// it is sent SIGKILL.
const DefaultKillGrace = 5 * time.Second

// killCallTimeout bounds each command the kill path runs on a node, so a
// node that stopped answering cannot hold the run up.
const killCallTimeout = 10 * time.Second

// killPoll is how often the kill path checks whether the command ended.
const killPoll = 200 * time.Millisecond

// The exit codes of the kill path's commands.
const (
	killEnded    = 4 // the command already ended
	killPIDOnly  = 5 // signaled the command alone: it has no group of its own
	killGroupOne = 0 // signaled the command's process group
)

// killer stops commands that run past their timeout or whose run is
// canceled. Every command it runs on a node is an ordinary Execute call,
// so it works the same on every node type.
type killer struct {
	grace time.Duration
}

// killable is a command wrapped so it can be killed, with its process
// group, from a second Execute on the same node.
type killable struct {
	command string
	pidFile string
}

// wrapKillable wraps command so it runs in a session, and so a process
// group, of its own, whose ID it writes to a pid file on the node; the
// wrapper waits for it and exits with its status, so the exit code,
// stdout and stderr are the command's. Without setsid on the node, the
// command runs in the background as it is, and only it can be killed.
// One thing differs from running the command as it is: a command that a
// signal ends exits 128 plus the signal's number, as a shell reports it,
// where the node would report -1. The shell's own "Terminated" notice is
// not printed.
// tmp is the node's temporary directory.
func wrapKillable(command, tmp string) (*killable, error) {
	random := make([]byte, 12)
	if _, err := rand.Read(random); err != nil {
		return nil, fmt.Errorf("cannot name a pid file: %w", err)
	}
	pidFile := path.Join(tmp, "dart-pid-"+hex.EncodeToString(random))
	q, pf := helpers.ShellQuote(command), helpers.ShellQuote(pidFile)
	wrapped := fmt.Sprintf(wrapperPrefix+`%s & else sh -c %s & fi; echo $! > %s; wait $! 2>/dev/null; dart_rc=$?; rm -f %s; exit $dart_rc`, q, q, pf, pf)
	return &killable{command: wrapped, pidFile: pidFile}, nil
}

// wrapperPrefix starts every command wrapKillable wraps.
const wrapperPrefix = `if command -v setsid >/dev/null 2>&1; then setsid sh -c `

// killMarker starts every command the kill path runs.
const killMarker = ": dart-kill; "

// UnwrapCommand returns the command a kill wrapper runs, and whether cmd
// is one; for fake nodes in tests, which act on the command itself.
func UnwrapCommand(cmd string) (string, bool) {
	rest, ok := strings.CutPrefix(cmd, wrapperPrefix)
	if !ok || !strings.HasPrefix(rest, "'") {
		return cmd, false
	}
	// A single-quoted word, in which ' is written '\''
	var b strings.Builder
	for i := 1; i < len(rest); i++ {
		if rest[i] != '\'' {
			b.WriteByte(rest[i])
			continue
		}
		if strings.HasPrefix(rest[i:], `'\''`) {
			b.WriteByte('\'')
			i += 3
			continue
		}
		return b.String(), true
	}
	return cmd, false
}

// IsKillCommand reports whether cmd is one the kill path runs to stop a
// timed-out or canceled command; for fake nodes in tests.
func IsKillCommand(cmd string) bool {
	return strings.HasPrefix(cmd, killMarker)
}

// EndedKillResult is how a node answers the kill path's cmd when the
// command it would kill has already ended; for fake nodes in tests,
// whose commands are not real processes.
func EndedKillResult(cmd string) *execution.ExecutionResult {
	code, out := killEnded, ""
	if strings.Contains(cmd, "dart-pid-") && strings.Contains(cmd, "cat ") {
		code, out = 0, "4242"
	}
	return &execution.ExecutionResult{ExitCode: code, Stdout: strings.NewReader(out), Stderr: strings.NewReader("")}
}

// nodeTmp is where pid files go on a node: this host's temporary
// directory for the local node, /tmp on any other.
func nodeTmp(local bool) string {
	if local {
		return os.TempDir()
	}
	return "/tmp"
}

// kill sends the command's process group SIGTERM, then SIGKILL if
// anything in it is still running after the grace period. It says what
// it did, for the step's error: "the process group was killed", or why
// it could not be. The pid file is read once: the wrapper removes it
// when the command it started ends, though what that started may run
// on.
func (k killer) kill(node ifaces.Node, c *killable) string {
	pf := helpers.ShellQuote(c.pidFile)
	run := func(cmd string) (int, string, error) {
		r, err := ifaces.ExecuteWithTimeout(node, killMarker+cmd, killCallTimeout)
		if err != nil {
			return 0, "", err
		}
		if r == nil {
			return 0, "", errors.New("the node returned no result")
		}
		out, _ := r.StdoutBytes()
		return r.ExitCode, strings.TrimSpace(string(out)), nil
	}
	defer func() { _, _, _ = run("rm -f " + pf) }()

	// The pid file is written as the command starts; a timeout that
	// fires at once can be there first
	var pid int
	for tries := 0; ; tries++ {
		code, out, err := run(fmt.Sprintf(`p=$(cat %s 2>/dev/null) && [ -n "$p" ] && echo "$p"`, pf))
		if err != nil {
			return "killing the command failed: " + err.Error()
		}
		if n, convErr := strconv.Atoi(out); code == 0 && convErr == nil && n > 1 {
			pid = n
			break
		}
		if tries >= 10 {
			return errNoPID
		}
		time.Sleep(killPoll)
	}
	signal := func(sig string) (int, error) {
		code, _, err := run(fmt.Sprintf(`if kill -0 -%[1]d 2>/dev/null; then kill -%[2]s -%[1]d 2>/dev/null; exit %[3]d; fi; if kill -0 %[1]d 2>/dev/null; then kill -%[2]s %[1]d 2>/dev/null; exit %[4]d; fi; exit %[5]d`,
			pid, sig, killGroupOne, killPIDOnly, killEnded))
		return code, err
	}
	alive := fmt.Sprintf(`kill -0 -%[1]d 2>/dev/null || kill -0 %[1]d 2>/dev/null`, pid)

	code, err := signal("TERM")
	switch {
	case err != nil:
		return "killing the command failed: " + err.Error()
	case code == killEnded:
		return "the command had already ended"
	case code != killGroupOne && code != killPIDOnly:
		return fmt.Sprintf("killing the command failed: the kill exited %d", code)
	}
	group := code == killGroupOne
	killed := func() string {
		if group {
			return "the process group was killed"
		}
		return "the command was killed, but setsid is missing on the node, so processes it started may still run"
	}
	for waited := time.Duration(0); waited < k.grace; waited += killPoll {
		if code, _, err := run(alive); err == nil && code != 0 {
			return killed()
		}
		time.Sleep(killPoll)
	}
	if code, err = signal("KILL"); err != nil {
		return "killing the command failed: " + err.Error()
	}
	if code == killEnded {
		return killed()
	}
	for tries := 0; tries < 10; tries++ {
		time.Sleep(killPoll)
		if code, _, err := run(alive); err == nil && code != 0 {
			return killed()
		}
	}
	return "killing the command failed: it is still running after SIGKILL"
}

// errNoPID is the kill path's report when the command's process ID was
// never recorded.
const errNoPID = "killing the command failed: its process ID was never recorded"

// errTimeout is a command that outlived its timeout.
var errTimeout = errors.New("timed out")

// execute runs command on node, waiting until it ends, the timeout passes
// or ctx is canceled. A command that is no longer waited for is killed
// with its process group, and the error says whether that worked. local
// says the node is this host.
func (k killer) execute(ctx context.Context, node ifaces.Node, command string, timeout time.Duration, local bool) (*execution.ExecutionResult, error) {
	// The local shell on Windows is cmd, which cannot run the wrapper
	unkillable := local && runtime.GOOS == "windows"
	c := &killable{command: command}
	if !unkillable {
		var err error
		if c, err = wrapKillable(command, nodeTmp(local)); err != nil {
			return nil, err
		}
	}
	type outcome struct {
		result *execution.ExecutionResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		// A panic here would end the process, as no one else can recover it
		defer func() {
			if p := recover(); p != nil {
				done <- outcome{nil, fmt.Errorf("internal error running the command: %v", p)}
			}
		}()
		r, err := node.Execute(c.command)
		done <- outcome{r, err}
	}()
	stop := func() string {
		if unkillable {
			return "the command was not killed: DART cannot kill a command on Windows"
		}
		msg := k.kill(node, c)
		if msg == errNoPID && len(done) > 0 {
			// It ended, and removed its pid file, before it could be killed
			return "the command had already ended"
		}
		return msg
	}
	var expired <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case o := <-done:
		if o.err != nil {
			return nil, o.err
		}
		if o.result == nil {
			return nil, errors.New("the node returned no result")
		}
		return o.result, nil
	case <-expired:
		return nil, fmt.Errorf("%w after %s; %s", errTimeout, timeout, stop())
	case <-ctx.Done():
		return nil, fmt.Errorf("%w; %s", ctx.Err(), stop())
	}
}
