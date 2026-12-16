package runrecord

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A console's screen text goes to console/, redacted, as screen-text;
// it belongs nowhere else.
func TestConsoleScreenEvidence(t *testing.T) {
	red := &engine.Redactor{}
	red.Add("s3cret")
	r, dir := newRecorder(t, red, &bytes.Buffer{})
	sink := r.StepEvidence("login")

	got, err := sink.AddEvidence("console/login-failure.txt", []byte("Password: s3cret\n"), engine.EvidenceScreen)
	require.NoError(t, err)
	assert.Equal(t, "console/login-failure.txt", got)
	data, err := os.ReadFile(filepath.Join(dir, "console", "login-failure.txt"))
	require.NoError(t, err)
	assert.Equal(t, "Password: ***\n", string(data))

	_, err = sink.AddEvidence("browser/login-failure.txt", []byte("x"), engine.EvidenceScreen)
	assert.EqualError(t, err, "screen evidence belongs under console/, not at browser/login-failure.txt")

	r.Event(engine.Event{Type: engine.EventStepFinished, Step: "login", Status: "failed"})
	require.NoError(t, r.Finish(&engine.RunResult{Steps: []*engine.StepResult{}}, Completed, Meta{}))
	for _, f := range readManifest(t, dir).Files {
		if f.Path != "console/login-failure.txt" {
			continue
		}
		assert.Equal(t, artifacts.KindScreenText, f.Kind)
		assert.Equal(t, "text/plain; charset=utf-8", f.MediaType)
		assert.Equal(t, SensitivityRedacted, f.Sensitivity)
		assert.Equal(t, "login", f.Step)
		return
	}
	t.Fatal("the screen text is not in the manifest")
}
