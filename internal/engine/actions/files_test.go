package actions

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// memSink keeps the files stored into it.
type memSink struct {
	mu    sync.Mutex
	files map[string]string
}

func (m *memSink) AddFile(rel string, r io.Reader) (string, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.files == nil {
		m.files = map[string]string{}
	}
	m.files[rel] = string(data)
	return rel, nil
}

func TestCaptureNeedsARecord(t *testing.T) {
	nodes := map[string]ifaces.Node{LocalTarget: &fakeNode{}}
	a, _ := registry(t, Options{Nodes: nodes}).LookupAction("cli.exec")
	_, err := a.Run(context.Background(), engine.StepContext{StepID: "s", Capture: []string{"*.log"}}, engine.Params{"command": "x"})
	assert.EqualError(t, err, "capture.files needs a run record, and this run keeps none")
}

func TestCLIExecExportsBothNames(t *testing.T) {
	node := &fakeNode{}
	a, _ := registry(t, Options{Nodes: map[string]ifaces.Node{LocalTarget: node}}).LookupAction("cli.exec")
	_, err := a.Run(context.Background(), engine.StepContext{StepID: "s", Files: &memSink{}}, engine.Params{"command": "run"})
	require.NoError(t, err)
	require.Len(t, node.commands, 1)
	cmd := node.commands[0]
	assert.Regexp(t, `^DART_ARTIFACTS_DIR='[^']+'; export DART_ARTIFACTS_DIR; DART_ARTIFACT_DIR="\$DART_ARTIFACTS_DIR"; export DART_ARTIFACT_DIR; run$`, cmd)
}

func TestHTTPRequestCapturesOnTheHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.log"), []byte("log"), 0o600))
	a, _ := registry(t, Options{}).LookupAction("http.request")
	sink := &memSink{}
	obs, err := a.Run(context.Background(), engine.StepContext{StepID: "s", Files: sink, Capture: []string{filepath.Join(dir, "*.log"), filepath.Join(dir, "*.none")}}, engine.Params{"url": srv.URL})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"a.log": "log"}, sink.files)
	assert.Contains(t, obs.CaptureMissed, "*.none")
}
