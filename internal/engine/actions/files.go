package actions

import (
	"errors"
	"fmt"

	"github.com/bgrewell/dart/internal/capture"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/pkg/ifaces"
)

// AliasEnvVar is the second name the artifacts directory is exported
// under, beside capture.EnvVar (DART_ARTIFACTS_DIR), the canonical one.
const AliasEnvVar = "DART_ARTIFACT_DIR"

// stepFiles is the file capture around one step's action: the directory
// its command writes into, collected with the capture.files patterns
// into the step's files once the action ends.
type stepFiles struct {
	capture *capture.Capture
	step    engine.StepContext
}

// openFiles starts the capture for a step running on node, or returns
// nil when the run keeps no record. A step with capture.files patterns
// and no record is an error, as they cannot be honoured.
func openFiles(step engine.StepContext, node ifaces.Node, nodeName string, local bool) (*stepFiles, error) {
	if step.Files == nil {
		if len(step.Capture) > 0 {
			return nil, errors.New("capture.files needs a run record, and this run keeps none")
		}
		return nil, nil
	}
	c, err := capture.Start(node, nodeName, local)
	if err != nil {
		return nil, err
	}
	return &stepFiles{capture: c, step: step}, nil
}

// wrap exports the artifacts directory to command under both names.
func (f *stepFiles) wrap(command string) string {
	if f == nil {
		return command
	}
	return f.capture.Wrap(fmt.Sprintf(`%s="$%s"; export %s; %s`, AliasEnvVar, capture.EnvVar, AliasEnvVar, command))
}

// finish collects the files into the step's directory and removes the
// temporary one. Patterns that matched nothing are returned as missed,
// for the step's capture check; any other problem is the error.
func (f *stepFiles) finish() (missed string, err error) {
	if f == nil {
		return "", nil
	}
	_, err = f.capture.Collect(f.step.Files, f.step.Capture)
	closeErr := f.capture.Close()
	if m, ok := capture.OnlyMissed(err); ok {
		missed, err = m.Error(), nil
	}
	if err != nil {
		err = fmt.Errorf("collecting the step's files: %w", err)
	}
	return missed, errors.Join(err, closeErr)
}
