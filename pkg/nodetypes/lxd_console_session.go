package nodetypes

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bgrewell/dart/internal/console"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/pkg/ifaces"
)

const (
	defaultRedialMin = 250 * time.Millisecond
	defaultRedialMax = 5 * time.Second
	// cleanupTimeout bounds the screenshot cleanup, which runs even after
	// the caller's context has ended.
	cleanupTimeout = 10 * time.Second
	maxVT          = 63
)

// guestExec runs a shell command inside the guest.
type guestExec func(command string) (*execution.ExecutionResult, error)

// consoleSession drives one VM's console. The QMP connection is opened on
// first use and closed after each operation. LXD restarts QEMU when the
// guest reboots, which recreates the socket, so a long-lived connection
// would go stale.
type consoleSession struct {
	sockPath string
	shotsDir string
	qemuUser string
	dial     qmpDialer
	run      hostRunner
	exec     guestExec

	redialMin time.Duration
	redialMax time.Duration
	randName  func() string

	mu     sync.Mutex
	client *console.Client
}

var _ ifaces.ConsoleSession = (*consoleSession)(nil)

func newConsoleSession(c *lxdConsole, exec guestExec) *consoleSession {
	return &consoleSession{
		sockPath:  c.socketPath(),
		shotsDir:  c.shotsDir(),
		qemuUser:  c.qemuUser,
		dial:      c.dial,
		run:       c.run,
		exec:      exec,
		redialMin: defaultRedialMin,
		redialMax: defaultRedialMax,
		randName:  randomName,
	}
}

func randomName() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// SendChords types chords over QMP: press, hold, release, one chord at a
// time, on one connection that is closed afterwards. A press or release
// that fails on a broken connection is retried on a new one; see KeyEvents.
func (s *consoleSession) SendChords(ctx context.Context, chords [][]string, keyDelay, holdTime time.Duration) error {
	defer s.dropClient()
	return console.SendChords(ctx, sessionKeys{s}, chords, keyDelay, holdTime)
}

// sessionKeys sends key events through the session's reconnecting client.
type sessionKeys struct{ s *consoleSession }

// KeyEvents sends the events, redialing when the connection breaks. When a
// press is retried on a new connection, the same keys are released first:
// the lost press may have reached QEMU, and resending it on top of a key
// still held down would type it with the wrong state. Releasing a key that
// is already up is harmless. A failed release is simply sent again.
func (k sessionKeys) KeyEvents(ctx context.Context, qcodes []string, down bool) error {
	attempt := 0
	return k.s.withClient(ctx, func(c *console.Client) error {
		attempt++
		if down && attempt > 1 {
			release := slices.Clone(qcodes)
			slices.Reverse(release)
			if err := c.KeyEvents(ctx, release, false); err != nil {
				return err
			}
		}
		return c.KeyEvents(ctx, qcodes, down)
	})
}

// Screenshot asks QEMU for a screendump in a root-owned directory QEMU can
// write, reads it back through the privileged runner and converts it to
// PNG. The dump file and, if it is then empty, the directory are removed
// whatever happens.
func (s *consoleSession) Screenshot(ctx context.Context) (png []byte, err error) {
	defer s.dropClient()
	file := path.Join(s.shotsDir, s.randName()+".ppm")
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		if _, rmErr := s.run.Run(cleanupCtx, "rm", "-f", file); rmErr != nil && err == nil {
			err = fmt.Errorf("removing %s: %w", file, rmErr)
		}
		// An empty shots directory left behind keeps LXD from removing the
		// instance's devices directory on delete. Best effort: another
		// screenshot may be using it, and install -d recreates it next time.
		_, _ = s.run.Run(cleanupCtx, "rmdir", s.shotsDir)
	}()

	if _, err := s.run.Run(ctx, "install", "-d", "-o", s.qemuUser, "-g", s.qemuUser, "-m", "0750", s.shotsDir); err != nil {
		return nil, fmt.Errorf("creating screenshot directory: %w", err)
	}
	if err := s.withClient(ctx, func(c *console.Client) error { return c.Screendump(ctx, file) }); err != nil {
		return nil, err
	}
	ppm, err := s.run.Run(ctx, "cat", file)
	if err != nil {
		return nil, fmt.Errorf("reading screendump: %w", err)
	}
	var out bytes.Buffer
	if err := console.ConvertPPMToPNG(&out, bytes.NewReader(ppm)); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// readScreenCommand prints the vcsa header, then "u" and the vcsu cells,
// or "a" and the vcsa cells on kernels before 4.19 that have no vcsu.
func readScreenCommand(vt int) string {
	return fmt.Sprintf("head -c4 /dev/vcsa%[1]d | base64 -w0; echo; "+
		"if [ -e /dev/vcsu%[1]d ]; then echo u; base64 -w0 /dev/vcsu%[1]d; "+
		"else echo a; base64 -w0 /dev/vcsa%[1]d; fi", vt)
}

// ReadScreen reads virtual terminal vt's text through one guest command.
// Errors from running the command are returned unchanged; deciding what
// they mean (a rebooting guest, say) is the caller's job.
func (s *consoleSession) ReadScreen(ctx context.Context, vt int) (console.Screen, error) {
	if vt < 1 || vt > maxVT {
		return console.Screen{}, fmt.Errorf("vt must be between 1 and %d (got %d)", maxVT, vt)
	}
	type outcome struct {
		res *execution.ExecutionResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := s.exec(readScreenCommand(vt))
		done <- outcome{res, err}
	}()
	var o outcome
	select {
	case o = <-done:
	case <-ctx.Done():
		return console.Screen{}, ctx.Err()
	}
	if o.err != nil {
		return console.Screen{}, o.err
	}
	stdout, _ := o.res.StdoutBytes()
	if o.res.ExitCode != 0 {
		stderr, _ := o.res.StderrBytes()
		return console.Screen{}, fmt.Errorf("reading /dev/vcsa%d exited %d: %s", vt, o.res.ExitCode, strings.TrimSpace(string(stderr)))
	}
	return parseScreenOutput(stdout)
}

// parseScreenOutput decodes readScreenCommand's output.
func parseScreenOutput(out []byte) (console.Screen, error) {
	lines := strings.SplitN(strings.TrimRight(string(out), "\n"), "\n", 3)
	if len(lines) < 2 {
		return console.Screen{}, fmt.Errorf("unexpected screen read output %q", truncate(string(out), 80))
	}
	header, err := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[0]))
	if err != nil {
		return console.Screen{}, fmt.Errorf("decoding vcsa header: %w", err)
	}
	var data []byte
	if len(lines) == 3 {
		if data, err = base64.StdEncoding.DecodeString(strings.TrimSpace(lines[2])); err != nil {
			return console.Screen{}, fmt.Errorf("decoding screen cells: %w", err)
		}
	}
	switch strings.TrimSpace(lines[1]) {
	case "u":
		if len(data) > 0 {
			return console.ParseVCSU(header, data)
		}
		return console.Screen{}, errors.New("/dev/vcsu was empty")
	case "a":
		return console.ParseVCSA(data)
	default:
		return console.Screen{}, fmt.Errorf("unexpected screen read marker %q", lines[1])
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// withClient runs fn on a QMP client, dialing first if needed. When fn
// fails because the connection broke, the client is dropped and fn is
// retried on a fresh connection, backing off until ctx ends. Errors QEMU
// itself returns are not retried.
func (s *consoleSession) withClient(ctx context.Context, fn func(*console.Client) error) error {
	backoff := s.redialMin
	var lastErr error
	for {
		c, err := s.getClient(ctx)
		if err == nil {
			err = fn(c)
			if err == nil {
				return nil
			}
			var qe *console.QMPError
			if errors.As(err, &qe) {
				return err
			}
			s.dropClient()
		}
		if ctx.Err() != nil {
			if lastErr == nil {
				lastErr = err
			}
			return fmt.Errorf("console %s: %w (last error: %v)", s.sockPath, ctx.Err(), lastErr)
		}
		lastErr = err

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("console %s: %w (last error: %v)", s.sockPath, ctx.Err(), lastErr)
		case <-timer.C:
		}
		backoff = min(backoff*2, s.redialMax)
	}
}

func (s *consoleSession) getClient(ctx context.Context) (*console.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil {
		return s.client, nil
	}
	conn, err := s.dial(ctx, s.sockPath)
	if err != nil {
		return nil, fmt.Errorf("connecting to %s: %w", s.sockPath, err)
	}
	c, err := console.NewClient(ctx, conn)
	if err != nil {
		return nil, err
	}
	s.client = c
	return c, nil
}

func (s *consoleSession) dropClient() {
	s.mu.Lock()
	c := s.client
	s.client = nil
	s.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}

// Close closes any open QMP connection.
func (s *consoleSession) Close() error {
	s.dropClient()
	return nil
}
