package browser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// AnswersFDEnv names, in the helper's environment, the file descriptor
// it answers on, when it is not stdout.
const AnswersFDEnv = "DART_HELPER_ANSWERS_FD"

// process is a running helper: its requests in flight, and how to stop
// it with everything it started.
type process struct {
	cmd   *exec.Cmd
	dir   string
	stdin io.WriteCloser
	log   io.Writer
	tail  *lastLines
	grace time.Duration

	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan answer
	// dead is closed when the helper has ended and its output is read;
	// deadErr says how it ended.
	dead    chan struct{}
	deadErr error

	stopOnce sync.Once
	stopErr  error

	// goneWait is how long stop waits for the processes it swept to be
	// gone; removeTries and removeBackoff how often, and how far apart,
	// shutdown tries to remove the helper's directory.
	goneWait      time.Duration
	removeTries   int
	removeBackoff time.Duration

	// onAnswers is set once an answer has come on the answers pipe:
	// from then on, what the helper writes on stdout is logged, not read
	// as answers, as the scripts it runs can write there.
	onAnswers atomic.Bool
}

type answer struct {
	Result json.RawMessage `json:"result"`
	Error  *Error          `json:"error"`
}

type wireAnswer struct {
	ID     *int64          `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// startProcess starts cmd in a process group of its own and reads its
// answers and its log. Where an answers pipe can be passed, the helper
// gets it as fd 3, named by AnswersFDEnv, and answers there; it answers
// on stdout otherwise.
func startProcess(cmd *exec.Cmd, dir string, log io.Writer, grace time.Duration) (*process, error) {
	p := &process{cmd: cmd, dir: dir, log: log, tail: &lastLines{}, grace: grace,
		pending: map[int64]chan answer{}, dead: make(chan struct{}),
		goneWait: 5 * time.Second, removeTries: 5, removeBackoff: 50 * time.Millisecond}
	if p.log == nil {
		p.log = io.Discard
	}
	setGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	answers, answersW, err := answersPipe(cmd)
	if err != nil {
		return nil, err
	}
	err = cmd.Start()
	if answersW != nil {
		_ = answersW.Close() // the helper has its own copy
	}
	if err != nil {
		if answers != nil {
			_ = answers.Close()
		}
		return nil, err
	}
	p.stdin = stdin
	var readers sync.WaitGroup
	readers.Add(2)
	if answers != nil {
		readers.Add(1)
		go func() {
			defer readers.Done()
			defer func() { _ = answers.Close() }() // read to its end
			if err := scanLines(answers, func(line []byte) {
				p.onAnswers.Store(true)
				p.dispatch(line)
			}); err != nil {
				p.logf("reading the helper's answers: %v", err)
			}
		}()
	}
	go func() {
		defer readers.Done()
		_, _ = io.Copy(io.MultiWriter(p.log, p.tail), stderr) // the log ends when the helper does
	}()
	go func() {
		defer readers.Done()
		if err := scanLines(stdout, p.stdoutLine); err != nil {
			p.logf("reading the helper's stdout: %v", err)
		}
	}()
	go func() {
		readers.Wait()
		err := cmd.Wait()
		p.mu.Lock()
		p.deadErr = err
		pending := p.pending
		p.pending = map[int64]chan answer{}
		p.mu.Unlock()
		close(p.dead)
		for _, ch := range pending {
			ch <- answer{Error: &Error{Code: "exited", Message: p.exitMessage()}}
		}
	}()
	return p, nil
}

// stdoutLine reads a line the helper wrote on stdout: an answer, until
// the helper has answered on its answers pipe, and a line for the log
// from then on.
func (p *process) stdoutLine(line []byte) {
	if p.onAnswers.Load() {
		p.logf("stdout: %.2000s", line)
		return
	}
	p.dispatch(line)
}

// dispatch hands an answer to the call waiting for it.
func (p *process) dispatch(line []byte) {
	var w wireAnswer
	if err := json.Unmarshal(line, &w); err != nil || w.ID == nil {
		p.logf("the helper wrote a line that is not an answer: %.200s", line)
		return
	}
	p.mu.Lock()
	ch, ok := p.pending[*w.ID]
	delete(p.pending, *w.ID)
	p.mu.Unlock()
	if !ok {
		p.logf("the helper answered request %d, which is not waiting", *w.ID)
		return
	}
	a := answer{Result: w.Result}
	if w.Error != nil {
		a.Error = &Error{Code: w.Error.Code, Message: w.Error.Message}
	}
	ch <- a
}

// call sends a request and waits for its answer, wait at most. A helper
// that does not answer in time, or a call whose context ends, stops the
// helper: an op cannot be taken back, and the page it leaves cannot be
// trusted.
func (p *process) call(ctx context.Context, op string, params any, wait time.Duration) (json.RawMessage, error) {
	p.mu.Lock()
	select {
	case <-p.dead:
		p.mu.Unlock()
		return nil, &Error{Code: "exited", Message: p.exitMessage()}
	default:
	}
	p.nextID++
	id := p.nextID
	ch := make(chan answer, 1)
	p.pending[id] = ch
	p.mu.Unlock()

	line, err := json.Marshal(map[string]any{"id": id, "op": op, "params": params})
	if err != nil {
		p.forget(id)
		return nil, err
	}
	p.writeMu.Lock()
	_, err = p.stdin.Write(append(line, '\n'))
	p.writeMu.Unlock()
	if err != nil {
		p.forget(id)
		select {
		case <-p.dead:
			return nil, &Error{Code: "exited", Message: p.exitMessage()}
		case <-time.After(time.Second):
		}
		return nil, fmt.Errorf("sending %s to the browser helper: %w", op, err)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case a := <-ch:
		if a.Error != nil {
			return nil, a.Error
		}
		return a.Result, nil
	case <-timer.C:
		p.forget(id)
		msg := p.stop()
		return nil, fmt.Errorf("the browser helper did not answer %s within %s; %s", op, wait, msg)
	case <-ctx.Done():
		p.forget(id)
		msg := p.stop()
		return nil, fmt.Errorf("%s: %w; %s", op, ctx.Err(), msg)
	}
}

func (p *process) forget(id int64) {
	p.mu.Lock()
	delete(p.pending, id)
	p.mu.Unlock()
}

// shutdown asks the helper to close its browsers and end, and stops it
// when it does not; then it removes the helper's directory.
func (p *process) shutdown(ctx context.Context) error {
	select {
	case <-p.dead:
	default:
		// Closing the browsers takes a moment; a helper that takes longer
		// is stopped
		ctx, cancel := context.WithTimeout(ctx, 2*p.grace)
		_, err := p.call(ctx, "shutdown", map[string]any{}, 2*p.grace)
		if err == nil {
			select {
			case <-p.dead:
			case <-time.After(p.grace):
			}
		}
		cancel()
	}
	msg := p.stop()
	var errs []error
	if strings.HasPrefix(msg, "stopping the browser helper failed") {
		errs = append(errs, errors.New(msg))
	}
	if err := removeDir(p.dir, p.removeTries, p.removeBackoff); err != nil {
		// A directory left in TMPDIR is untidy, not a reason to fail
		p.logf("could not remove the browser helper's directory: %v", err)
	}
	return errors.Join(errs...)
}

// removeDir removes dir, trying again, tries times in all, each wait
// twice the last, from backoff: a browser that is dying can still be
// writing its profile there, so that RemoveAll finds a directory not
// empty.
func removeDir(dir string, tries int, backoff time.Duration) error {
	var err error
	for i := 0; i < tries; i++ {
		if i > 0 {
			time.Sleep(backoff << (i - 1))
		}
		if err = os.RemoveAll(dir); err == nil {
			return nil
		}
	}
	return err
}

// waitGone waits for the processes pids to be gone, for at most wait.
func waitGone(pids []int, wait time.Duration) {
	deadline := time.Now().Add(wait)
	for _, pid := range pids {
		for alive(pid) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// stop ends the helper, once: SIGTERM to its process group, then
// SIGKILL to the group after the grace period, then to any process left
// that runs from the helper's directory, as a browser Playwright started
// in a group of its own can, waiting for those to be gone. It says what
// it did.
func (p *process) stop() string {
	p.stopOnce.Do(func() {
		_ = p.stdin.Close() // the helper ends when its input does, too
		select {
		case <-p.dead:
			p.stopErr = nil
			waitGone(sweep(p.dir), p.goneWait)
			return
		default:
		}
		signalGroup(p.cmd, false)
		select {
		case <-p.dead:
		case <-time.After(p.grace):
			signalGroup(p.cmd, true)
			select {
			case <-p.dead:
			case <-time.After(p.grace):
				p.stopErr = errors.New("stopping the browser helper failed: it is still running after SIGKILL")
			}
		}
		waitGone(sweep(p.dir), p.goneWait)
	})
	if p.stopErr != nil {
		return p.stopErr.Error()
	}
	return "the browser helper was stopped"
}

// exitMessage says how the helper ended, with the last lines it logged.
func (p *process) exitMessage() string {
	p.mu.Lock()
	err := p.deadErr
	p.mu.Unlock()
	msg := "the browser helper exited"
	if err != nil {
		msg += ": " + err.Error()
	}
	if tail := p.tail.String(); tail != "" {
		msg += "; it logged:\n" + tail
	}
	return msg
}

// logf adds a line of DART's own to the helper's log.
func (p *process) logf(format string, args ...any) {
	_, _ = fmt.Fprintf(p.log, "%s dart: %s\n", time.Now().UTC().Format(time.RFC3339Nano), fmt.Sprintf(format, args...)) // the log is best effort
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
