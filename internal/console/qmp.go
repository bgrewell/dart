package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"
)

// ErrClosed is returned by Client methods after Close.
var ErrClosed = errors.New("qmp: client closed")

// QMPError is an error reply from QEMU, such as a CommandNotFound or
// GenericError.
type QMPError struct {
	// Class is the QMP error class, for example "GenericError".
	Class string `json:"class"`
	// Desc is QEMU's human-readable description.
	Desc string `json:"desc"`
}

// Error implements error.
func (e *QMPError) Error() string {
	return "qmp: " + e.Class + ": " + e.Desc
}

// Event is an asynchronous QMP event, such as RESET or SHUTDOWN.
type Event struct {
	// Name is the event name.
	Name string
	// Data is the raw event payload, or nil when the event has none.
	Data json.RawMessage
	// Time is the QEMU host time at which the event was emitted.
	Time time.Time
}

// Version is the QEMU version reported in the QMP greeting.
type Version struct {
	Major   int
	Minor   int
	Micro   int
	Package string
}

// String returns the version as "major.minor.micro".
func (v Version) String() string {
	return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Micro)
}

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithEventHandler registers fn to receive asynchronous QMP events. fn runs
// on the client's read goroutine, so it must return quickly and must not call
// Client methods. Without a handler, events are discarded.
func WithEventHandler(fn func(Event)) ClientOption {
	return func(c *Client) { c.onEvent = fn }
}

// Client is a QMP client over a caller-supplied connection. Its methods are
// safe for concurrent use. Commands are tagged with an id and matched to
// their replies; asynchronous events are never mistaken for replies.
type Client struct {
	conn    io.ReadWriteCloser
	onEvent func(Event)

	writeMu sync.Mutex

	mu      sync.Mutex
	err     error // first terminal error; set once
	nextID  uint64
	pending map[string]chan result
	order   []string // pending ids in send order, for replies without an id

	greeting  chan greetingMsg
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error

	version Version
}

type result struct {
	ret json.RawMessage
	err error
}

type greetingMsg struct {
	Version struct {
		QEMU struct {
			Major int `json:"major"`
			Minor int `json:"minor"`
			Micro int `json:"micro"`
		} `json:"qemu"`
		Package string `json:"package"`
	} `json:"version"`
}

// message is any JSON object QEMU sends.
type message struct {
	QMP       *greetingMsg    `json:"QMP"`
	Event     string          `json:"event"`
	Data      json.RawMessage `json:"data"`
	Timestamp *struct {
		Seconds      int64 `json:"seconds"`
		Microseconds int64 `json:"microseconds"`
	} `json:"timestamp"`
	Return json.RawMessage `json:"return"`
	Error  *QMPError       `json:"error"`
	ID     json.RawMessage `json:"id"`
}

type request struct {
	Execute   string `json:"execute"`
	Arguments any    `json:"arguments,omitempty"`
	ID        string `json:"id"`
}

// NewClient reads the QMP greeting from conn and negotiates capabilities
// with qmp_capabilities. The client owns conn from then on: Close closes it,
// and so does a failed NewClient. ctx bounds only the handshake.
func NewClient(ctx context.Context, conn io.ReadWriteCloser, opts ...ClientOption) (*Client, error) {
	if conn == nil {
		return nil, errors.New("qmp: nil connection")
	}
	c := &Client{
		conn:     conn,
		pending:  make(map[string]chan result),
		greeting: make(chan greetingMsg, 1),
		done:     make(chan struct{}),
	}
	for _, opt := range opts {
		opt(c)
	}
	go c.readLoop()

	select {
	case g := <-c.greeting:
		c.version = Version{
			Major:   g.Version.QEMU.Major,
			Minor:   g.Version.QEMU.Minor,
			Micro:   g.Version.QEMU.Micro,
			Package: g.Version.Package,
		}
	case <-c.done:
		err := c.terminalErr()
		_ = c.Close()
		return nil, fmt.Errorf("qmp: waiting for greeting: %w", err)
	case <-ctx.Done():
		_ = c.Close()
		return nil, fmt.Errorf("qmp: waiting for greeting: %w", ctx.Err())
	}

	if _, err := c.Execute(ctx, "qmp_capabilities", nil); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("qmp: negotiating capabilities: %w", err)
	}
	return c, nil
}

// Version returns the QEMU version from the greeting.
func (c *Client) Version() Version {
	return c.version
}

// Execute runs a QMP command and returns its raw "return" value. args is
// marshalled as the command's arguments and may be nil. A QEMU error reply
// is returned as *QMPError. If ctx ends first, Execute returns ctx.Err() and
// the late reply is discarded; the client stays usable.
func (c *Client) Execute(ctx context.Context, command string, args any) (json.RawMessage, error) {
	ch := make(chan result, 1)

	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return nil, err
	}
	c.nextID++
	id := "dart-" + strconv.FormatUint(c.nextID, 10)
	c.pending[id] = ch
	c.order = append(c.order, id)
	c.mu.Unlock()

	payload, err := json.Marshal(request{Execute: command, Arguments: args, ID: id})
	if err != nil {
		c.forget(id)
		return nil, fmt.Errorf("qmp: encoding %s: %w", command, err)
	}
	payload = append(payload, '\n')

	if err := c.write(payload); err != nil {
		c.forget(id)
		return nil, err
	}

	select {
	case r := <-ch:
		return r.ret, r.err
	case <-ctx.Done():
		c.forget(id)
		return nil, ctx.Err()
	}
}

// write sends one complete request. A failed or short write leaves the
// stream in an unknown state, so it is terminal for the client.
func (c *Client) write(p []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.conn.Write(p); err != nil {
		err = fmt.Errorf("qmp: write: %w", err)
		c.fail(err)
		_ = c.conn.Close()
		return err
	}
	return nil
}

// KeyEvents presses (down) or releases (!down) each qcode, in the order
// given, with one QMP input-send-event command. QEMU applies the events as
// they arrive, unlike send-key, which releases keys from its own timer; so
// the caller decides how long keys stay down.
func (c *Client) KeyEvents(ctx context.Context, qcodes []string, down bool) error {
	if len(qcodes) == 0 {
		return errors.New("qmp: input-send-event: no keys")
	}
	type keyValue struct {
		Type string `json:"type"`
		Data string `json:"data"`
	}
	type keyEvent struct {
		Down bool     `json:"down"`
		Key  keyValue `json:"key"`
	}
	type inputEvent struct {
		Type string   `json:"type"`
		Data keyEvent `json:"data"`
	}
	args := struct {
		Events []inputEvent `json:"events"`
	}{Events: make([]inputEvent, len(qcodes))}
	for i, q := range qcodes {
		args.Events[i] = inputEvent{Type: "key", Data: keyEvent{Down: down, Key: keyValue{Type: "qcode", Data: q}}}
	}
	if _, err := c.Execute(ctx, "input-send-event", args); err != nil {
		action := "press"
		if !down {
			action = "release"
		}
		return fmt.Errorf("qmp: %s %v: %w", action, qcodes, err)
	}
	return nil
}

// Screendump asks QEMU to write the primary display to path on the QEMU
// host, in QEMU's default PPM format. The path is interpreted by QEMU, not
// by this process.
func (c *Client) Screendump(ctx context.Context, path string) error {
	if path == "" {
		return errors.New("qmp: screendump: empty path")
	}
	args := struct {
		Filename string `json:"filename"`
	}{path}
	if _, err := c.Execute(ctx, "screendump", args); err != nil {
		return fmt.Errorf("qmp: screendump: %w", err)
	}
	return nil
}

// Close closes the connection and waits for the read goroutine to exit.
// Pending and later commands fail with ErrClosed. Close is idempotent.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		c.fail(ErrClosed)
		c.closeErr = c.conn.Close()
		<-c.done
	})
	return c.closeErr
}

func (c *Client) readLoop() {
	defer close(c.done)
	dec := json.NewDecoder(c.conn)
	greeted := false
	for {
		var m message
		if err := dec.Decode(&m); err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			c.fail(fmt.Errorf("qmp: read: %w", err))
			return
		}
		switch {
		case m.Event != "":
			if c.onEvent != nil {
				ev := Event{Name: m.Event, Data: m.Data}
				if m.Timestamp != nil {
					ev.Time = time.Unix(m.Timestamp.Seconds, m.Timestamp.Microseconds*1000)
				}
				c.onEvent(ev)
			}
		case m.QMP != nil:
			if greeted {
				c.fail(errors.New("qmp: unexpected second greeting"))
				return
			}
			greeted = true
			c.greeting <- *m.QMP
		case m.Return != nil || m.Error != nil:
			if !greeted {
				c.fail(errors.New("qmp: reply before greeting"))
				return
			}
			r := result{ret: m.Return}
			if m.Error != nil {
				r = result{err: m.Error}
			}
			c.deliver(m.ID, r)
		}
	}
}

// deliver routes a reply to the command with a matching id. A reply without
// a string id, as QEMU sends for requests it could not parse, goes to the
// oldest pending command. Replies for abandoned commands are dropped.
func (c *Client) deliver(rawID json.RawMessage, r result) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var id string
	if len(rawID) == 0 || json.Unmarshal(rawID, &id) != nil {
		if len(c.order) == 0 {
			return
		}
		id = c.order[0]
	}
	ch, ok := c.pending[id]
	if !ok {
		return
	}
	c.removeLocked(id)
	ch <- r
}

func (c *Client) forget(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removeLocked(id)
}

func (c *Client) removeLocked(id string) {
	delete(c.pending, id)
	for i, v := range c.order {
		if v == id {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
}

// fail records the first terminal error and fails every pending command
// with it.
func (c *Client) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = err
	}
	for id, ch := range c.pending {
		ch <- result{err: c.err}
		delete(c.pending, id)
	}
	c.order = nil
}

func (c *Client) terminalErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}
