package runrecord

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteAndReadCheckpoints(t *testing.T) {
	red := &engine.Redactor{}
	red.Add("s3cret")
	r, dir := newRecorder(t, red, nil)
	_, err := ReadCheckpoint(dir, "")
	assert.True(t, errors.Is(err, ErrNoCheckpoint))
	assert.ErrorContains(t, err, "took no checkpoint")

	for i, name := range []string{"late", "early"} {
		require.NoError(t, r.WriteCheckpoint(&engine.CheckpointState{Version: engine.CheckpointVersion, Name: name, Index: 5 - i*3, RunID: "run-1",
			Outputs: map[string]map[string]any{"a": {"note": "has s3cret in it"}}}))
	}
	data, err := os.ReadFile(filepath.Join(dir, "checkpoints", "late.json"))
	require.NoError(t, err)
	assert.NotContains(t, string(data), "s3cret", "redacted, whatever the executor did")

	st, err := ReadCheckpoint(dir, "early")
	require.NoError(t, err)
	assert.Equal(t, 2, st.Index)
	st, err = ReadCheckpoint(dir, "")
	require.NoError(t, err)
	assert.Equal(t, "late", st.Name, "without a name, the last checkpoint the run took")
	names, err := Checkpoints(dir)
	require.NoError(t, err)
	assert.Equal(t, []string{"early", "late"}, names)

	_, err = ReadCheckpoint(dir, "nope")
	assert.True(t, errors.Is(err, ErrNoCheckpoint))
	assert.ErrorContains(t, err, "took no checkpoint nope (it took early, late)")

	// The record lists the files it wrote
	require.NoError(t, r.Finish(&engine.RunResult{RunID: "run-1", Procedure: "demo.p",
		ResumedFrom: &engine.ResumedFrom{RunID: "run-0", Record: "/r/run-0", Checkpoint: "base", Step: "cp"}}, Completed, Meta{}))
	m := readManifest(t, dir)
	var paths []string
	for _, f := range m.Files {
		paths = append(paths, f.Path)
	}
	assert.Contains(t, paths, "checkpoints/late.json")
	require.NotNil(t, m.ResumedFrom)
	assert.Equal(t, "run-0", m.ResumedFrom.RunID)
}

func TestReadCheckpointRefusesBadFiles(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, CheckpointsDir), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, EventsFile), nil, 0o600))
	write := func(name, body string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, CheckpointsDir, name+".json"), []byte(body), 0o600))
	}
	write("junk", "{")
	write("future", `{"version": 99, "name": "future"}`)
	write("misnamed", `{"version": 1, "name": "other"}`)
	for name, want := range map[string]string{
		"junk":     "reading checkpoint junk of",
		"future":   "has version 99; this build reads version 1",
		"misnamed": `names checkpoint "other"`,
	} {
		_, err := ReadCheckpoint(dir, name)
		assert.ErrorContains(t, err, want, name)
	}
	_, err := ReadCheckpoint(dir, "")
	assert.Error(t, err, "a bad file stops finding the last checkpoint")
}
