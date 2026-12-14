package testtypes

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/internal/formatters"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every retry attempt writes into the same directory, and it is collected
// once, after the last attempt.
func TestExecuteTestArtifactsAcrossRetries(t *testing.T) {
	node := nodetypes.NewLocalNode("host", nil, "")
	dir := t.TempDir()
	rec := artifacts.NewRecorder(artifacts.NewDirStore(dir), "s", 1, nil)
	tests, err := CreateTests([]*config.TestConfig{{
		Name: "converges", Node: config.NodeReference{"host"}, Type: TypeExecute,
		Retry: &config.RetryConfig{Timeout: 10, Interval: 0.01},
		Options: map[string]interface{}{
			// Passes on the third attempt, counting attempts in the directory
			"command":  `echo x >> "$DART_ARTIFACTS_DIR/attempts"; wc -l < "$DART_ARTIFACTS_DIR/attempts"`,
			"evaluate": map[string]interface{}{"match": "3"},
		},
	}}, map[string]ifaces.Node{"host": node}, WithArtifactStore(rec))
	require.NoError(t, err)

	rec.Begin(artifacts.Item{Phase: artifacts.PhaseTest, Name: "converges", Node: "host"})
	results, err := tests[0].Run(formatters.NewMockTestCompleter())
	rec.End(artifacts.StatusPassed, "")
	require.NoError(t, err)
	allPassed(t, results)

	entries := rec.Entries()
	require.Len(t, entries, 1)
	require.Len(t, entries[0].Artifacts, 1, "collected once")
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(entries[0].Artifacts[0].Path)))
	require.NoError(t, err)
	assert.Equal(t, "x\nx\nx\n", string(data), "one directory shared by all attempts")
}

// A failing test's files are still collected. Patterns that match nothing
// fail the test's artifacts check, like a failed evaluation, after
// everything that did match has been collected; they are not an error.
func TestExecuteTestArtifactsOnFailureAndPatterns(t *testing.T) {
	node := nodetypes.NewLocalNode("host", nil, "")
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "hostname"), []byte("h"), 0o644))
	missA := filepath.Join(outside, "*.none")
	missB := filepath.Join(outside, "nothing-*.zzz")
	tests := []struct {
		name       string
		options    map[string]interface{}
		wantFiles  []string
		wantFailed map[string]string
	}{
		{"failing test keeps its files", map[string]interface{}{
			"command": `echo log > "$DART_ARTIFACTS_DIR/app.log"; exit 1`, "evaluate": map[string]interface{}{"exit_code": 0}},
			[]string{"t-1/app.log"}, map[string]string{"exit_code": ""}},
		{"missed patterns fail the check after collecting the rest", map[string]interface{}{
			"command":   `echo kept > "$DART_ARTIFACTS_DIR/kept.txt"`,
			"artifacts": []interface{}{missA, filepath.Join(outside, "hostname"), missB},
			"evaluate":  map[string]interface{}{"exit_code": 0}},
			[]string{"t-1/kept.txt", "t-1/hostname"},
			map[string]string{"artifacts": `artifacts patterns "` + missA + `", "` + missB + `" matched no files on node host`}},
		{"no evaluations: the artifacts check alone fails it", map[string]interface{}{
			"command": "true", "artifacts": []interface{}{missA}},
			nil, map[string]string{"artifacts": `artifacts pattern "` + missA + `" matched no files on node host`}},
		{"all patterns match: no artifacts check", map[string]interface{}{
			"command": "true", "artifacts": []interface{}{filepath.Join(outside, "host*")}, "evaluate": map[string]interface{}{"exit_code": 0}},
			[]string{"t-1/hostname"}, map[string]string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := artifacts.NewRecorder(artifacts.NewDirStore(t.TempDir()), "s", 1, func() time.Time { return time.Unix(0, 0) })
			created, err := CreateTests([]*config.TestConfig{{Name: "t", Node: config.NodeReference{"host"}, Type: TypeExecute,
				Options: tt.options}}, map[string]ifaces.Node{"host": node}, WithArtifactStore(rec))
			require.NoError(t, err)
			rec.Begin(artifacts.Item{Phase: artifacts.PhaseTest, Name: "t", Node: "host"})
			updater := formatters.NewMockTestCompleter()
			results, err := created[0].Run(updater)
			rec.End(artifacts.StatusFailed, "")
			require.NoError(t, err, "never a test error")

			failed := map[string]string{}
			for name, r := range results {
				if !r.Passed {
					failed[name] = ""
					if name == "artifacts" {
						failed[name] = fmt.Sprint(r.Details)
					}
				}
			}
			assert.Equal(t, tt.wantFailed, failed)
			_, hasCheck := results["artifacts"]
			assert.Equal(t, tt.wantFailed["artifacts"] != "", hasCheck)

			var files []string
			for _, e := range rec.Entries() {
				for _, f := range e.Artifacts {
					files = append(files, f.Path)
				}
			}
			assert.Equal(t, tt.wantFiles, files)
		})
	}
}

func TestExecuteTestArtifactsOption(t *testing.T) {
	tests := []struct {
		name    string
		value   interface{}
		wantErr string
	}{
		{"list of patterns", []interface{}{"/var/log/*.log", "/tmp/out.txt"}, ""},
		{"not a list", "/var/log/*.log", `artifacts must be an array of strings in test "t" (got string)`},
		{"not strings", []interface{}{5}, `artifacts entry is not a string in test "t" (got int)`},
		{"empty entry", []interface{}{" "}, `artifacts entries must not be empty in test "t"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := CreateTests([]*config.TestConfig{{Name: "t", Node: config.NodeReference{"n"}, Type: TypeExecute,
				Options: map[string]interface{}{"command": "true", "artifacts": tt.value}}},
				map[string]ifaces.Node{"n": nodetypes.NewMockNode()})
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}

	// Without a run's store, patterns cannot be honoured
	created, err := CreateTests([]*config.TestConfig{{Name: "t", Node: config.NodeReference{"n"}, Type: TypeExecute,
		Options: map[string]interface{}{"command": "true", "artifacts": []interface{}{"x"}}}},
		map[string]ifaces.Node{"n": nodetypes.NewMockNode()})
	require.NoError(t, err)
	_, err = created[0].Run(formatters.NewMockTestCompleter())
	assert.ErrorContains(t, err, "needs an artifacts directory")
}

// The doc block reaches the test.
func TestDocItem(t *testing.T) {
	doc := &config.DocConfig{ID: "d"}
	created, err := CreateTests([]*config.TestConfig{{Name: "t", Node: config.NodeReference{"n"}, Type: TypeExecute,
		Doc: doc, Expanded: true, Options: map[string]interface{}{"command": "true"}}},
		map[string]ifaces.Node{"n": nodetypes.NewMockNode()})
	require.NoError(t, err)
	got, expanded := created[0].(interface {
		DocItem() (*config.DocConfig, bool)
	}).DocItem()
	assert.Same(t, doc, got)
	assert.True(t, expanded)
}

// mkdirFailsNode answers capture-wrapped commands as a node whose /tmp is
// unwritable would.
type mkdirFailsNode struct {
	*nodetypes.MockNode
}

var markerRe = regexp.MustCompile(`'(dart: cannot create artifacts directory [^']+)'`)

func (n *mkdirFailsNode) Execute(command string, _ ...execution.ExecutionOption) (*execution.ExecutionResult, error) {
	if m := markerRe.FindStringSubmatch(command); m != nil {
		return &execution.ExecutionResult{ExitCode: 125, Stdout: strings.NewReader(""), Stderr: strings.NewReader(m[1] + "\n")}, nil
	}
	return &execution.ExecutionResult{Stdout: strings.NewReader(""), Stderr: strings.NewReader("")}, nil
}

// A directory that cannot be made is a test error, not a failed check on
// exit code 125.
func TestExecuteTestArtifactsDirectoryFails(t *testing.T) {
	rec := artifacts.NewRecorder(artifacts.NewDirStore(t.TempDir()), "s", 1, nil)
	created, err := CreateTests([]*config.TestConfig{{Name: "t", Node: config.NodeReference{"n"}, Type: TypeExecute,
		Options: map[string]interface{}{"command": "true", "evaluate": map[string]interface{}{"exit_code": 125}}}},
		map[string]ifaces.Node{"n": &mkdirFailsNode{MockNode: nodetypes.NewMockNode()}}, WithArtifactStore(rec))
	require.NoError(t, err)
	rec.Begin(artifacts.Item{Phase: artifacts.PhaseTest, Name: "t", Node: "n"})
	results, err := created[0].Run(formatters.NewMockTestCompleter())
	assert.Nil(t, results)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot create a temporary artifacts directory on node n")
}
