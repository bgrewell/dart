package capture

import (
	"fmt"
	"io"
	"os"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/pkg/ifaces"
)

// Session is the artifact capture around one execute step or test: one
// directory for all of its commands and attempts, collected once at the
// end.
type Session struct {
	capture  *Capture
	sink     artifacts.Collector
	patterns []string
	warn     io.Writer
}

// Open starts a capture for a step or test saving into store. Capture
// needs a store that collects files, which the run's store does; with any
// other store, such as none in a unit test, Open returns a nil Session,
// whose Wrap leaves commands alone and whose Finish does nothing, unless
// patterns were given, which cannot be honoured.
func Open(store artifacts.Store, node ifaces.Node, nodeName string, local bool, patterns []string) (*Session, error) {
	sink, ok := store.(artifacts.Collector)
	if !ok {
		if len(patterns) > 0 {
			return nil, fmt.Errorf("the artifacts option needs an artifacts directory, and none is configured")
		}
		return nil, nil
	}
	c, err := Start(node, nodeName, local)
	if err != nil {
		return nil, err
	}
	return &Session{capture: c, sink: sink, patterns: patterns, warn: os.Stderr}, nil
}

// Wrap sets DART_ARTIFACTS_DIR for command.
func (s *Session) Wrap(command string) string {
	if s == nil {
		return command
	}
	return s.capture.Wrap(command)
}

// SetupError returns the error for a wrapped command that could not make
// the artifacts directory, and nil for any other result. A nil Session has
// none.
func (s *Session) SetupError(result *execution.ExecutionResult) error {
	if s == nil {
		return nil
	}
	return s.capture.SetupError(result)
}

// Finish collects the files and removes the temporary directory, whatever
// happened before. Only a collection failure is returned: a directory that
// cannot be removed is reported as a warning, since the step itself
// succeeded.
func (s *Session) Finish() error {
	if s == nil {
		return nil
	}
	_, err := s.capture.Collect(s.sink, s.patterns)
	if closeErr := s.capture.Close(); closeErr != nil {
		_, _ = fmt.Fprintf(s.warn, "Warning: %v\n", closeErr) // best effort: a warning that cannot be written has nowhere else to go
	}
	return err
}
