package console

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testGreeting = `{"QMP": {"version": {"qemu": {"micro": 2, "minor": 2, "major": 8}, "package": "Debian 1:8.2.2"}, "capabilities": ["oob"]}}`

// fakeQMP is a scripted QMP server. For each command it calls handle, which
// returns the raw lines to send back; "$ID" in a line is replaced with the
// request's id.
type fakeQMP struct {
	t        *testing.T
	greeting string
	handle   func(cmd string, args json.RawMessage) []string

	mu   sync.Mutex
	reqs []fakeReq
}

type fakeReq struct {
	Execute   string          `json:"execute"`
	Arguments json.RawMessage `json:"arguments"`
	ID        json.RawMessage `json:"id"`
}

func (f *fakeQMP) requests() []fakeReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeReq(nil), f.reqs...)
}

func (f *fakeQMP) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	w := bufio.NewWriter(conn)
	send := func(lines ...string) bool {
		for _, l := range lines {
			if _, err := w.WriteString(l + "\r\n"); err != nil {
				return false
			}
		}
		return w.Flush() == nil
	}
	if f.greeting != "" && !send(f.greeting) {
		return
	}
	dec := json.NewDecoder(conn)
	for {
		var r fakeReq
		if err := dec.Decode(&r); err != nil {
			return
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, r)
		f.mu.Unlock()
		var lines []string
		if r.Execute == "qmp_capabilities" {
			lines = []string{`{"return": {}, "id": $ID}`}
		}
		if f.handle != nil && r.Execute != "qmp_capabilities" {
			lines = f.handle(r.Execute, r.Arguments)
		}
		for i := range lines {
			lines[i] = strings.ReplaceAll(lines[i], "$ID", string(r.ID))
		}
		if !send(lines...) {
			return
		}
	}
}

// pipe starts f on one end of a net.Pipe and returns the other end.
func (f *fakeQMP) pipe() net.Conn {
	client, server := net.Pipe()
	go f.serve(server)
	return client
}

func newTestClient(t *testing.T, f *fakeQMP, opts ...ClientOption) *Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := NewClient(ctx, f.pipe(), opts...)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestNewClientHandshake(t *testing.T) {
	f := &fakeQMP{t: t, greeting: testGreeting}
	c := newTestClient(t, f)
	if got := c.Version(); got != (Version{8, 2, 2, "Debian 1:8.2.2"}) {
		t.Errorf("Version() = %+v", got)
	}
	if c.Version().String() != "8.2.2" {
		t.Errorf("Version().String() = %q", c.Version().String())
	}
	reqs := f.requests()
	if len(reqs) != 1 || reqs[0].Execute != "qmp_capabilities" {
		t.Fatalf("requests = %+v, want qmp_capabilities", reqs)
	}
}

func TestNewClientFailures(t *testing.T) {
	tests := []struct {
		name    string
		server  func(net.Conn)
		timeout time.Duration
		wantErr string
	}{
		{
			name:    "closed before greeting",
			server:  func(c net.Conn) { _ = c.Close() },
			wantErr: "waiting for greeting",
		},
		{
			name: "garbage",
			server: func(c net.Conn) {
				_, _ = io.WriteString(c, "not json\n")
				_, _ = io.Copy(io.Discard, c)
			},
			wantErr: "waiting for greeting",
		},
		{
			name: "reply before greeting",
			server: func(c net.Conn) {
				_, _ = io.WriteString(c, `{"return": {}}`+"\n")
				_, _ = io.Copy(io.Discard, c)
			},
			wantErr: "reply before greeting",
		},
		{
			name:    "greeting timeout",
			server:  func(c net.Conn) { _, _ = io.Copy(io.Discard, c) },
			timeout: 50 * time.Millisecond,
			wantErr: context.DeadlineExceeded.Error(),
		},
		{
			name: "capabilities rejected",
			server: func(c net.Conn) {
				_, _ = io.WriteString(c, testGreeting+"\n")
				var r fakeReq
				_ = json.NewDecoder(c).Decode(&r)
				_, _ = io.WriteString(c, `{"error": {"class": "CommandNotFound", "desc": "nope"}, "id": `+string(r.ID)+"}\n")
				_, _ = io.Copy(io.Discard, c)
			},
			wantErr: "CommandNotFound",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, server := net.Pipe()
			go tt.server(server)
			timeout := tt.timeout
			if timeout == 0 {
				timeout = 5 * time.Second
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			c, err := NewClient(ctx, client)
			if err == nil {
				_ = c.Close()
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
			// The connection must have been closed.
			if _, werr := client.Write([]byte("x")); werr == nil {
				t.Error("connection left open after failed NewClient")
			}
			_ = server.Close()
		})
	}
}

func TestNewClientNilConn(t *testing.T) {
	if _, err := NewClient(context.Background(), nil); err == nil {
		t.Fatal("expected error for nil conn")
	}
}

func TestExecuteSkipsEventsAndMatchesIDs(t *testing.T) {
	var mu sync.Mutex
	var events []Event
	f := &fakeQMP{t: t, greeting: testGreeting, handle: func(cmd string, _ json.RawMessage) []string {
		switch cmd {
		case "query-status":
			return []string{
				`{"timestamp": {"seconds": 1700000000, "microseconds": 5}, "event": "RESET", "data": {"guest": true}}`,
				`{"return": {"running": true}, "id": "stale-id"}`,
				`{"event": "RESUME", "timestamp": {"seconds": 1, "microseconds": 0}}`,
				`{"return": {"status": "running"}, "id": $ID}`,
			}
		default:
			return []string{`{"error": {"class": "CommandNotFound", "desc": "The command ` + cmd + ` has not been found"}, "id": $ID}`}
		}
	}}
	c := newTestClient(t, f, WithEventHandler(func(e Event) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	}))
	ctx := context.Background()

	ret, err := c.Execute(ctx, "query-status", nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(ret) != `{"status": "running"}` {
		t.Errorf("return = %s", ret)
	}

	_, err = c.Execute(ctx, "bogus", map[string]int{"x": 1})
	var qe *QMPError
	if !errors.As(err, &qe) || qe.Class != "CommandNotFound" {
		t.Fatalf("error = %v, want *QMPError CommandNotFound", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 || events[0].Name != "RESET" || events[1].Name != "RESUME" {
		t.Fatalf("events = %+v", events)
	}
	if string(events[0].Data) != `{"guest": true}` || events[0].Time.Unix() != 1700000000 {
		t.Errorf("event 0 = %+v", events[0])
	}
	reqs := f.requests()
	if string(reqs[2].Arguments) != `{"x":1}` {
		t.Errorf("arguments = %s", reqs[2].Arguments)
	}
	if reqs[1].Arguments != nil {
		t.Errorf("nil args were sent as %s", reqs[1].Arguments)
	}
}

func TestExecuteReplyWithoutID(t *testing.T) {
	f := &fakeQMP{t: t, greeting: testGreeting, handle: func(string, json.RawMessage) []string {
		return []string{`{"error": {"class": "GenericError", "desc": "JSON parse error"}}`}
	}}
	c := newTestClient(t, f)
	_, err := c.Execute(context.Background(), "anything", nil)
	var qe *QMPError
	if !errors.As(err, &qe) || qe.Desc != "JSON parse error" {
		t.Fatalf("error = %v", err)
	}
}

func TestKeyEventsAndScreendumpArguments(t *testing.T) {
	f := &fakeQMP{t: t, greeting: testGreeting, handle: func(string, json.RawMessage) []string {
		return []string{`{"return": {}, "id": $ID}`}
	}}
	c := newTestClient(t, f)
	ctx := context.Background()

	tests := []struct {
		name string
		call func() error
		cmd  string
		args string
	}{
		{"press chord in order", func() error { return c.KeyEvents(ctx, []string{"ctrl", "alt", "delete"}, true) },
			"input-send-event", `{"events":[` +
				`{"type":"key","data":{"down":true,"key":{"type":"qcode","data":"ctrl"}}},` +
				`{"type":"key","data":{"down":true,"key":{"type":"qcode","data":"alt"}}},` +
				`{"type":"key","data":{"down":true,"key":{"type":"qcode","data":"delete"}}}]}`},
		{"release single key", func() error { return c.KeyEvents(ctx, []string{"a"}, false) },
			"input-send-event", `{"events":[{"type":"key","data":{"down":false,"key":{"type":"qcode","data":"a"}}}]}`},
		{"screendump", func() error { return c.Screendump(ctx, "/tmp/x.ppm") },
			"screendump", `{"filename":"/tmp/x.ppm"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := len(f.requests())
			if err := tt.call(); err != nil {
				t.Fatal(err)
			}
			reqs := f.requests()
			if len(reqs) != before+1 {
				t.Fatalf("got %d new requests", len(reqs)-before)
			}
			r := reqs[len(reqs)-1]
			if r.Execute != tt.cmd || string(r.Arguments) != tt.args {
				t.Errorf("sent %s %s, want %s %s", r.Execute, r.Arguments, tt.cmd, tt.args)
			}
		})
	}
}

func TestKeyEventsAndScreendumpErrors(t *testing.T) {
	f := &fakeQMP{t: t, greeting: testGreeting, handle: func(cmd string, _ json.RawMessage) []string {
		return []string{`{"error": {"class": "GenericError", "desc": "bad ` + cmd + `"}, "id": $ID}`}
	}}
	c := newTestClient(t, f)
	ctx := context.Background()
	tests := []struct {
		name    string
		call    func() error
		wantErr string
	}{
		{"no keys", func() error { return c.KeyEvents(ctx, nil, true) }, "no keys"},
		{"empty path", func() error { return c.Screendump(ctx, "") }, "empty path"},
		{"press rejected", func() error { return c.KeyEvents(ctx, []string{"nope"}, true) }, "press [nope]: qmp: GenericError: bad input-send-event"},
		{"release rejected", func() error { return c.KeyEvents(ctx, []string{"nope"}, false) }, "release [nope]"},
		{"screendump rejected", func() error { return c.Screendump(ctx, "/x") }, "bad screendump"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call()
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestExecuteContextCancelKeepsClientUsable(t *testing.T) {
	release := make(chan struct{})
	f := &fakeQMP{t: t, greeting: testGreeting, handle: func(cmd string, _ json.RawMessage) []string {
		if cmd == "slow" {
			<-release
		}
		return []string{`{"return": {"cmd": "` + cmd + `"}, "id": $ID}`}
	}}
	c := newTestClient(t, f)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := c.Execute(ctx, "slow", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want DeadlineExceeded", err)
	}
	close(release)

	// The late reply to "slow" must be dropped, not handed to "fast".
	ret, err := c.Execute(context.Background(), "fast", nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(ret) != `{"cmd": "fast"}` {
		t.Fatalf("return = %s", ret)
	}
}

func TestConcurrentExecute(t *testing.T) {
	f := &fakeQMP{t: t, greeting: testGreeting, handle: func(cmd string, _ json.RawMessage) []string {
		return []string{`{"return": "` + cmd + `", "id": $ID}`}
	}}
	c := newTestClient(t, f)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := "cmd-" + string(rune('a'+i))
			ret, err := c.Execute(context.Background(), cmd, nil)
			if err != nil || string(ret) != `"`+cmd+`"` {
				t.Errorf("%s: ret %s err %v", cmd, ret, err)
			}
		}()
	}
	wg.Wait()
}

func TestCloseFailsPendingAndLaterCalls(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	f := &fakeQMP{t: t, greeting: testGreeting, handle: func(string, json.RawMessage) []string {
		<-block
		return nil
	}}
	c := newTestClient(t, f)

	errc := make(chan error, 1)
	go func() {
		_, err := c.Execute(context.Background(), "hang", nil)
		errc <- err
	}()
	// Wait until the request reached the server.
	deadline := time.Now().Add(2 * time.Second)
	for len(f.requests()) < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := <-errc; !errors.Is(err, ErrClosed) {
		t.Fatalf("pending error = %v, want ErrClosed", err)
	}
	if _, err := c.Execute(context.Background(), "after", nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("later error = %v, want ErrClosed", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestServerDisconnectFailsPending(t *testing.T) {
	f := &fakeQMP{t: t, greeting: testGreeting}
	var serverConn net.Conn
	client, server := net.Pipe()
	serverConn = server
	go f.serve(server)
	f.handle = func(string, json.RawMessage) []string {
		_ = serverConn.Close()
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := NewClient(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Execute(ctx, "boom", nil); err == nil || !strings.Contains(err.Error(), "qmp: read") {
		t.Fatalf("error = %v, want read error", err)
	}
}

func TestClientOverUnixSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "qmp.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	defer func() { _ = ln.Close() }()
	f := &fakeQMP{t: t, greeting: testGreeting, handle: func(string, json.RawMessage) []string {
		return []string{`{"event": "X"}`, `{"return": {}, "id": $ID}`}
	}}
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			f.serve(conn)
		}
	}()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := NewClient(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.KeyEvents(ctx, []string{"ret"}, true); err != nil {
		t.Fatal(err)
	}
}
