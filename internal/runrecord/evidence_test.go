package runrecord

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A step's evidence goes to screenshots/ or browser/: a screenshot as it
// is, marked unredacted, a DOM snapshot redacted. A taken name gets a
// number, and the step's end lists the files.
func TestStepEvidence(t *testing.T) {
	red := &engine.Redactor{}
	red.Add("s3cret")
	r, dir := newRecorder(t, red, &bytes.Buffer{})
	sink := r.StepEvidence("sign-in")

	png := []byte("\x89PNG s3cret")
	got, err := sink.AddEvidence("screenshots/sign-in-failure.png", png, engine.EvidenceScreenshot)
	require.NoError(t, err)
	assert.Equal(t, "screenshots/sign-in-failure.png", got)
	again, err := sink.AddEvidence("screenshots/sign-in-failure.png", png, engine.EvidenceScreenshot)
	require.NoError(t, err)
	assert.Equal(t, "screenshots/sign-in-failure-2.png", again)
	dom, err := sink.AddEvidence("browser/sign-in-dom.html", []byte("<p>s3cret</p>"), engine.EvidenceDOM)
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(dir, "screenshots", "sign-in-failure.png"))
	require.NoError(t, err)
	assert.Equal(t, png, data, "a picture cannot be redacted")
	data, err = os.ReadFile(filepath.Join(dir, filepath.FromSlash(dom)))
	require.NoError(t, err)
	assert.Equal(t, "<p>***</p>", string(data))

	r.Event(engine.Event{Type: engine.EventStepFinished, Step: "sign-in", Status: "failed"})
	require.NoError(t, r.Finish(&engine.RunResult{Steps: []*engine.StepResult{}}, Completed, Meta{}))
	lines := readLines(t, filepath.Join(dir, EventsFile))
	assert.Equal(t, []any{"screenshots/sign-in-failure.png", "screenshots/sign-in-failure-2.png", "browser/sign-in-dom.html"}, lines[0]["artifacts"])

	files := map[string]File{}
	for _, f := range readManifest(t, dir).Files {
		files[f.Path] = f
	}
	shot := files["screenshots/sign-in-failure.png"]
	assert.Equal(t, artifacts.KindScreenshot, shot.Kind)
	assert.Equal(t, "image/png", shot.MediaType)
	assert.Equal(t, SensitivityUnredacted, shot.Sensitivity)
	assert.Equal(t, "sign-in", shot.Step)
	assert.NotEmpty(t, shot.SHA256)
	html := files["browser/sign-in-dom.html"]
	assert.Equal(t, KindDOM, html.Kind)
	assert.Equal(t, SensitivityRedacted, html.Sensitivity)
}

// Evidence must be a kind DART knows, in that kind's place, and a secret
// in its name is replaced.
func TestStepEvidenceRefuses(t *testing.T) {
	red := &engine.Redactor{}
	red.Add("s3cret")
	warn := &bytes.Buffer{}
	r, dir := newRecorder(t, red, warn)
	sink := r.StepEvidence("a")
	for _, tc := range []struct{ path, kind, err string }{
		{"screenshots/a.png", "video", `unknown kind of evidence "video"`},
		{"browser/a.png", engine.EvidenceScreenshot, "screenshot evidence belongs under screenshots/, not at browser/a.png"},
		{"screenshots/../manifest.json", engine.EvidenceScreenshot, ""},
	} {
		_, err := sink.AddEvidence(tc.path, nil, tc.kind)
		require.Error(t, err, tc.path)
		if tc.err != "" {
			assert.EqualError(t, err, tc.err)
		}
	}
	got, err := sink.AddEvidence("screenshots/a-s3cret.png", nil, engine.EvidenceScreenshot)
	require.NoError(t, err)
	assert.Equal(t, "screenshots/a-***.png", got)
	assert.Contains(t, warn.String(), "evidence had a secret in its name")
	_, err = os.Stat(filepath.Join(dir, "screenshots", "a-***.png"))
	assert.NoError(t, err)
}

// The run's own browser evidence: a trace copied as it is, a browser log
// redacted, neither listed with a step.
func TestRunEvidence(t *testing.T) {
	red := &engine.Redactor{}
	red.Add("s3cret")
	r, dir := newRecorder(t, red, &bytes.Buffer{})
	_, err := r.AddRunEvidence("browser/ui-trace.zip", strings.NewReader("PK s3cret"), EvidenceTrace)
	require.NoError(t, err)
	_, err = r.AddRunEvidence("browser/console.jsonl", strings.NewReader(`{"text":"s3cret"}`+"\n"), EvidenceBrowserLog)
	require.NoError(t, err)
	require.NoError(t, r.Finish(&engine.RunResult{Steps: []*engine.StepResult{}}, Completed, Meta{}))

	data, err := os.ReadFile(filepath.Join(dir, "browser", "ui-trace.zip"))
	require.NoError(t, err)
	assert.Equal(t, "PK s3cret", string(data), "a trace holds everything, and cannot be redacted")
	data, err = os.ReadFile(filepath.Join(dir, "browser", "console.jsonl"))
	require.NoError(t, err)
	assert.Equal(t, `{"text":"***"}`+"\n", string(data))

	files := map[string]File{}
	for _, f := range readManifest(t, dir).Files {
		files[f.Path] = f
	}
	assert.Equal(t, KindTrace, files["browser/ui-trace.zip"].Kind)
	assert.Equal(t, SensitivityUnredacted, files["browser/ui-trace.zip"].Sensitivity)
	assert.Equal(t, "application/zip", files["browser/ui-trace.zip"].MediaType)
	assert.Empty(t, files["browser/ui-trace.zip"].Step)
	assert.Equal(t, KindLog, files["browser/console.jsonl"].Kind)
	assert.Equal(t, SensitivityRedacted, files["browser/console.jsonl"].Sensitivity)
}
