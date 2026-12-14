package ifaces

import (
	"context"
	"time"

	"github.com/bgrewell/dart/internal/console"
)

// ConsoleCapable is implemented by node types that can drive their target's
// text console: send keystrokes, read the screen and take screenshots. A
// node may implement the interface yet have the console turned off by its
// options, so callers check ConsoleEnabled too.
type ConsoleCapable interface {
	// ConsoleEnabled reports whether the node's options turn the console
	// on.
	ConsoleEnabled() bool
	// OpenConsole returns a session for the node's console. Opening is
	// cheap; connections are made when the session is first used.
	OpenConsole() (ConsoleSession, error)
	// ConsoleRedactor returns the node's record of values typed with
	// sensitive set. It lasts as long as the node, so a value typed by one
	// step or test is redacted from what every later one on the node
	// reports: the guest may still show it. It is never nil.
	ConsoleRedactor() *console.Redactor
}

// ConsoleSession drives one node's console. It satisfies console.Session.
type ConsoleSession interface {
	// SendChords types chords and returns once every key is released.
	SendChords(ctx context.Context, chords [][]string, keyDelay, holdTime time.Duration) error
	// ReadScreen returns the text of virtual terminal vt.
	ReadScreen(ctx context.Context, vt int) (console.Screen, error)
	// Screenshot returns the display as PNG.
	Screenshot(ctx context.Context) ([]byte, error)
	// Close releases the session's connections.
	Close() error
}

var _ console.Session = ConsoleSession(nil)

// RedactOutput removes the sensitive values typed on node's console from
// text that is about to be reported, such as a command's output in an
// error. Nodes without a console leave text unchanged.
func RedactOutput(node Node, text string) string {
	capable, ok := node.(interface{ ConsoleRedactor() *console.Redactor })
	if !ok {
		return text
	}
	redactor := capable.ConsoleRedactor()
	if redactor == nil {
		return text
	}
	return redactor.Redact(text)
}
