package nodetypes

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/execution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// qmpRecord is one command a fake QMP server received.
type qmpRecord struct {
	conn    int
	command string
	args    json.RawMessage
}

// fakeQMPHost hands out net.Pipe connections to scripted QMP servers. For
// each command, reply decides what to send back: a raw reply line, or ""
// to drop the connection without answering.
type fakeQMPHost struct {
	mu       sync.Mutex
	dials    int
	dialErrs int // the first dialErrs dials fail
	conns    int
	records  []qmpRecord
	reply    func(conn int, command string) string
	closed   int
}

func (h *fakeQMPHost) dial(_ context.Context, _ string) (io.ReadWriteCloser, error) {
	h.mu.Lock()
	h.dials++
	if h.dials <= h.dialErrs {
		h.mu.Unlock()
		return nil, errors.New("socket does not exist yet")
	}
	h.conns++
	n := h.conns
	h.mu.Unlock()

	client, server := net.Pipe()
	go h.serve(n, server)
	return client, nil
}

func (h *fakeQMPHost) serve(n int, conn net.Conn) {
	defer func() {
		_ = conn.Close()
		h.mu.Lock()
		h.closed++
		h.mu.Unlock()
	}()
	if _, err := io.WriteString(conn, `{"QMP": {"version": {"qemu": {"major": 8, "minor": 2, "micro": 2}, "package": ""}, "capabilities": []}}`+"\n"); err != nil {
		return
	}
	dec := json.NewDecoder(conn)
	for {
		var req struct {
			Execute   string          `json:"execute"`
			Arguments json.RawMessage `json:"arguments"`
			ID        json.RawMessage `json:"id"`
		}
		if err := dec.Decode(&req); err != nil {
			return
		}
		reply := fmt.Sprintf(`{"return": {}, "id": %s}`, req.ID)
		if req.Execute != "qmp_capabilities" {
			h.mu.Lock()
			h.records = append(h.records, qmpRecord{conn: n, command: req.Execute, args: req.Arguments})
			h.mu.Unlock()
			if h.reply != nil {
				reply = h.reply(n, req.Execute)
				if reply == "" {
					return
				}
				reply = strings.ReplaceAll(reply, "$ID", string(req.ID))
			}
		}
		if _, err := io.WriteString(conn, reply+"\n"); err != nil {
			return
		}
	}
}

func (h *fakeQMPHost) snapshot() (records []qmpRecord, dials, closed int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]qmpRecord(nil), h.records...), h.dials, h.closed
}

func newTestSession(host *fakeQMPHost, run hostRunner, exec guestExec) *consoleSession {
	return &consoleSession{
		sockPath:  "/lxd/logs/vm1/qmp-ext.sock",
		shotsDir:  "/lxd/devices/vm1/shots",
		qemuUser:  "lxd",
		dial:      host.dial,
		run:       run,
		exec:      exec,
		redialMin: time.Millisecond,
		redialMax: 5 * time.Millisecond,
		randName:  func() string { return "r4nd" },
	}
}

// keyLog renders the input-send-event records as "<conn>:+a" / "<conn>:-a".
func keyLog(t *testing.T, records []qmpRecord) []string {
	t.Helper()
	var out []string
	for _, r := range records {
		require.Equal(t, "input-send-event", r.command)
		var args struct {
			Events []struct {
				Type string `json:"type"`
				Data struct {
					Down bool `json:"down"`
					Key  struct {
						Type string `json:"type"`
						Data string `json:"data"`
					} `json:"key"`
				} `json:"data"`
			} `json:"events"`
		}
		require.NoError(t, json.Unmarshal(r.args, &args))
		var parts []string
		for _, e := range args.Events {
			require.Equal(t, "key", e.Type)
			require.Equal(t, "qcode", e.Data.Key.Type)
			sign := "-"
			if e.Data.Down {
				sign = "+"
			}
			parts = append(parts, sign+e.Data.Key.Data)
		}
		out = append(out, fmt.Sprintf("%d:%s", r.conn, strings.Join(parts, " ")))
	}
	return out
}

func TestSessionSendChordsClosesConnection(t *testing.T) {
	host := &fakeQMPHost{}
	s := newTestSession(host, &fakeRunner{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	require.NoError(t, s.SendChords(ctx, [][]string{{"shift", "h"}, {"i"}}, 0, 10*time.Millisecond))
	records, dials, _ := host.snapshot()
	assert.Equal(t, []string{"1:+shift +h", "1:-h -shift", "1:+i", "1:-i"}, keyLog(t, records))
	assert.Equal(t, 1, dials, "one connection per SendChords")

	s.mu.Lock()
	assert.Nil(t, s.client, "connection must be closed after SendChords")
	s.mu.Unlock()

	// A second call dials again: QEMU may have restarted in between
	require.NoError(t, s.SendChords(ctx, [][]string{{"ctrl", "alt", "delete"}}, 0, 10*time.Millisecond))
	records, dials, _ = host.snapshot()
	assert.Equal(t, []string{"2:+ctrl +alt +delete", "2:-delete -alt -ctrl"}, keyLog(t, records)[4:])
	assert.Equal(t, 2, dials)
	assert.NoError(t, s.Close())
}

// dropOnNth drops the connection, without replying, on the nth command
// received on connection 1.
func dropOnNth(n int) func(int, string) string {
	seen := 0
	return func(conn int, _ string) string {
		if conn == 1 {
			seen++
			if seen == n {
				return ""
			}
		}
		return `{"return": {}, "id": $ID}`
	}
}

func TestSessionRetryAfterDroppedConnection(t *testing.T) {
	cases := []struct {
		name   string
		dropOn int // command on connection 1 whose reply is lost
		want   []string
	}{
		{
			// The press of b is lost: on the new connection b is released
			// first, then pressed again, so it is typed once and not left
			// held. a is not resent.
			name:   "press lost",
			dropOn: 3,
			want:   []string{"1:+a", "1:-a", "1:+b", "2:-b", "2:+b", "2:-b", "2:+c", "2:-c"},
		},
		{
			// The release of a is lost: only the release is sent again
			name:   "release lost",
			dropOn: 2,
			want:   []string{"1:+a", "1:-a", "2:-a", "2:+b", "2:-b", "2:+c", "2:-c"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			host := &fakeQMPHost{}
			host.reply = dropOnNth(c.dropOn)
			s := newTestSession(host, &fakeRunner{}, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			require.NoError(t, s.SendChords(ctx, [][]string{{"a"}, {"b"}, {"c"}}, 0, time.Millisecond))
			records, _, _ := host.snapshot()
			assert.Equal(t, c.want, keyLog(t, records))
		})
	}
}

func TestSessionRedialsUntilSocketReturns(t *testing.T) {
	host := &fakeQMPHost{dialErrs: 3}
	s := newTestSession(host, &fakeRunner{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, s.SendChords(ctx, [][]string{{"ret"}}, 0, time.Millisecond))
	records, dials, _ := host.snapshot()
	assert.Equal(t, []string{"1:+ret", "1:-ret"}, keyLog(t, records))
	assert.Equal(t, 4, dials)
}

func TestSessionDoesNotRetryQMPErrors(t *testing.T) {
	host := &fakeQMPHost{reply: func(int, string) string {
		return `{"error": {"class": "GenericError", "desc": "Invalid parameter 'bogus'"}, "id": $ID}`
	}}
	s := newTestSession(host, &fakeRunner{}, nil)
	err := s.SendChords(context.Background(), [][]string{{"bogus"}}, 0, time.Millisecond)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Invalid parameter")
	records, dials, _ := host.snapshot()
	assert.Equal(t, 1, dials)
	// The failed press is followed by a best-effort release
	assert.Equal(t, []string{"1:+bogus", "1:-bogus"}, keyLog(t, records))
}

func TestSessionGivesUpWhenContextEnds(t *testing.T) {
	host := &fakeQMPHost{dialErrs: 1 << 30}
	s := newTestSession(host, &fakeRunner{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	err := s.SendChords(ctx, [][]string{{"a"}}, 0, time.Millisecond)
	require.Error(t, err)
	assert.True(t, errors.Is(err, context.DeadlineExceeded), "err = %v", err)
	assert.Contains(t, err.Error(), "socket does not exist yet")
	assert.Contains(t, err.Error(), "/lxd/logs/vm1/qmp-ext.sock")
	_, dials, _ := host.snapshot()
	assert.Greater(t, dials, 1, "should have redialed")
}

const tinyPPM = "P6\n1 1\n255\n\xff\x00\x00"

func TestSessionScreenshot(t *testing.T) {
	const file = "/lxd/devices/vm1/shots/r4nd.ppm"
	install := "install -d -o lxd -g lxd -m 0750 /lxd/devices/vm1/shots"
	rmdir := "rmdir /lxd/devices/vm1/shots"
	cases := []struct {
		name       string
		answer     func(cmd string) ([]byte, error)
		qmpReply   string
		wantErr    string
		wantCalls  []string
		wantDump   bool
		wantPixels bool
	}{
		{
			name: "success",
			answer: func(cmd string) ([]byte, error) {
				if strings.HasPrefix(cmd, "cat ") {
					return []byte(tinyPPM), nil
				}
				return nil, nil
			},
			wantCalls:  []string{install, "cat " + file, "rm -f " + file, rmdir},
			wantDump:   true,
			wantPixels: true,
		},
		{
			name: "install fails",
			answer: func(cmd string) ([]byte, error) {
				if strings.HasPrefix(cmd, "install") {
					return nil, errors.New("permission denied")
				}
				return nil, nil
			},
			wantErr:   "creating screenshot directory: permission denied",
			wantCalls: []string{install, "rm -f " + file, rmdir},
		},
		{
			name:      "screendump rejected",
			qmpReply:  `{"error": {"class": "GenericError", "desc": "Could not open '` + file + `': Permission denied"}, "id": $ID}`,
			wantErr:   "Permission denied",
			wantCalls: []string{install, "rm -f " + file, rmdir},
			wantDump:  true,
		},
		{
			name: "cat fails",
			answer: func(cmd string) ([]byte, error) {
				if strings.HasPrefix(cmd, "cat ") {
					return nil, errors.New("no such file")
				}
				return nil, nil
			},
			wantErr:   "reading screendump: no such file",
			wantCalls: []string{install, "cat " + file, "rm -f " + file, rmdir},
			wantDump:  true,
		},
		{
			name: "bad ppm",
			answer: func(cmd string) ([]byte, error) {
				if strings.HasPrefix(cmd, "cat ") {
					return []byte("P3\n"), nil
				}
				return nil, nil
			},
			wantErr:   "P3",
			wantCalls: []string{install, "cat " + file, "rm -f " + file, rmdir},
			wantDump:  true,
		},
		{
			name: "rm fails after success",
			answer: func(cmd string) ([]byte, error) {
				switch {
				case strings.HasPrefix(cmd, "cat "):
					return []byte(tinyPPM), nil
				case strings.HasPrefix(cmd, "rm "):
					return nil, errors.New("read-only")
				}
				return nil, nil
			},
			wantErr:   "removing " + file,
			wantCalls: []string{install, "cat " + file, "rm -f " + file, rmdir},
			wantDump:  true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			host := &fakeQMPHost{}
			if c.qmpReply != "" {
				host.reply = func(int, string) string { return c.qmpReply }
			}
			runner := &fakeRunner{answer: c.answer}
			s := newTestSession(host, runner, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			out, err := s.Screenshot(ctx)
			if c.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), c.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, c.wantCalls, runner.calls)

			records, _, _ := host.snapshot()
			if c.wantDump {
				require.Len(t, records, 1)
				assert.Equal(t, "screendump", records[0].command)
				assert.JSONEq(t, `{"filename":"`+file+`"}`, string(records[0].args))
			} else {
				assert.Empty(t, records)
			}
			if c.wantPixels {
				img, err := png.Decode(bytes.NewReader(out))
				require.NoError(t, err)
				r, g, b, _ := img.At(0, 0).RGBA()
				assert.Equal(t, []uint32{0xffff, 0, 0}, []uint32{r, g, b})
			}
		})
	}
}

func TestSessionScreenshotCleansUpAfterCancel(t *testing.T) {
	host := &fakeQMPHost{dialErrs: 1 << 30}
	runner := &fakeRunner{}
	s := newTestSession(host, runner, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := s.Screenshot(ctx)
	require.Error(t, err)
	n := len(runner.calls)
	require.GreaterOrEqual(t, n, 2)
	assert.Equal(t, []string{"rm -f /lxd/devices/vm1/shots/r4nd.ppm", "rmdir /lxd/devices/vm1/shots"}, runner.calls[n-2:])
}

func vcsuCells(cols int, rows ...string) []byte {
	var b []byte
	for _, row := range rows {
		r := []rune(row)
		for i := 0; i < cols; i++ {
			c := ' '
			if i < len(r) {
				c = r[i]
			}
			b = append(b, byte(c), byte(c>>8), byte(c>>16), byte(c>>24))
		}
	}
	return b
}

func vcsaCells(cols int, rows ...string) []byte {
	b := []byte{byte(len(rows)), byte(cols), 0, 0}
	for _, row := range rows {
		for i := 0; i < cols; i++ {
			c := byte(' ')
			if i < len(row) {
				c = row[i]
			}
			b = append(b, c, 7)
		}
	}
	return b
}

func screenOutput(header []byte, kind string, data []byte) string {
	b64 := base64.StdEncoding.EncodeToString
	return b64(header) + "\n" + kind + "\n" + b64(data)
}

func TestSessionReadScreen(t *testing.T) {
	execErr := errors.New("Failed to retrieve PID of executing child process")
	cases := []struct {
		name      string
		vt        int
		stdout    string
		stderr    string
		exitCode  int
		err       error
		wantLines []string
		wantErr   string
		wantIs    error
	}{
		{
			name:      "vcsu",
			vt:        1,
			stdout:    screenOutput([]byte{2, 6, 1, 1}, "u", vcsuCells(6, "╔═╗", "login:")) + "\n",
			wantLines: []string{"╔═╗", "login:"},
		},
		{
			name:      "vcsa fallback",
			vt:        2,
			stdout:    screenOutput([]byte{1, 6, 0, 0}, "a", vcsaCells(6, "login:")),
			wantLines: []string{"login:"},
		},
		{name: "exec error unchanged", vt: 1, err: execErr, wantIs: execErr},
		{name: "non-zero exit", vt: 1, exitCode: 1, stderr: "head: cannot open '/dev/vcsa1'", wantErr: "exited 1: head: cannot open"},
		{name: "vt too low", vt: 0, wantErr: "vt must be between 1 and 63"},
		{name: "vt too high", vt: 64, wantErr: "vt must be between 1 and 63"},
		{name: "garbage", vt: 1, stdout: "nope", wantErr: "unexpected screen read output"},
		{name: "bad marker", vt: 1, stdout: screenOutput([]byte{1, 1, 0, 0}, "x", []byte{1}), wantErr: "unexpected screen read marker"},
		{name: "bad header", vt: 1, stdout: "!!!\nu\nAAAA", wantErr: "decoding vcsa header"},
		{name: "empty vcsu", vt: 1, stdout: screenOutput([]byte{1, 1, 0, 0}, "u", nil), wantErr: "/dev/vcsu was empty"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var ran string
			exec := func(cmd string) (*execution.ExecutionResult, error) {
				ran = cmd
				if c.err != nil {
					return nil, c.err
				}
				return &execution.ExecutionResult{
					ExitCode: c.exitCode,
					Stdout:   strings.NewReader(c.stdout),
					Stderr:   strings.NewReader(c.stderr),
				}, nil
			}
			s := newTestSession(&fakeQMPHost{}, &fakeRunner{}, exec)
			screen, err := s.ReadScreen(context.Background(), c.vt)
			switch {
			case c.wantIs != nil:
				assert.Same(t, c.wantIs, err)
			case c.wantErr != "":
				require.Error(t, err)
				assert.Contains(t, err.Error(), c.wantErr)
			default:
				require.NoError(t, err)
				assert.Equal(t, c.wantLines, screen.Lines())
				assert.Contains(t, ran, fmt.Sprintf("/dev/vcsa%d", c.vt))
				assert.Contains(t, ran, fmt.Sprintf("/dev/vcsu%d", c.vt))
			}
		})
	}
}

func TestSessionReadScreenHonoursContext(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	exec := func(string) (*execution.ExecutionResult, error) {
		<-block
		return nil, errors.New("late")
	}
	s := newTestSession(&fakeQMPHost{}, &fakeRunner{}, exec)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := s.ReadScreen(ctx, 1)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestOpenConsole(t *testing.T) {
	node := &LxdNode{name: "vm1"}
	assert.False(t, node.ConsoleEnabled())
	_, err := node.OpenConsole()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "console: {qmp: true}")

	node.console = testConsole(LxdNodeOpts{Console: &LxdConsoleOpts{QMP: true}}, 0)
	assert.True(t, node.ConsoleEnabled())
	session, err := node.OpenConsole()
	require.NoError(t, err)
	assert.NoError(t, session.Close())
}
