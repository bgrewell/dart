package steptypes

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/internal/formatters"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func artifactStep(options map[string]interface{}) *config.StepConfig {
	return &config.StepConfig{Name: "s", Node: config.NodeReference{"host"},
		Step: config.StepDetails{Type: TypeExecute, Options: options}}
}

// All of a step's commands share one directory; files are collected after
// the last command, and also when a command fails.
func TestExecuteStepArtifacts(t *testing.T) {
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "a.log"), []byte("a"), 0o644))
	tests := []struct {
		name      string
		options   map[string]interface{}
		wantFiles map[string]string
		wantErr   string
	}{
		{"shared by every command", map[string]interface{}{"command": []interface{}{
			`echo one > "$DART_ARTIFACTS_DIR/out"`, `echo two >> "$DART_ARTIFACTS_DIR/out"`}},
			map[string]string{"s-1/out": "one\ntwo\n"}, ""},
		{"collected when a command fails", map[string]interface{}{"command": `echo why > "$DART_ARTIFACTS_DIR/why"; exit 4`},
			map[string]string{"s-1/why": "why\n"}, "command failed with exit code 4"},
		{"with a workdir", map[string]interface{}{"command": `pwd > "$DART_ARTIFACTS_DIR/pwd"`, "workdir": outside},
			map[string]string{"s-1/pwd": outside + "\n"}, ""},
		{"pattern", map[string]interface{}{"command": "true", "artifacts": []interface{}{filepath.Join(outside, "*.log")}},
			map[string]string{"s-1/a.log": "a"}, ""},
		{"pattern matching nothing", map[string]interface{}{"command": "true", "artifacts": []interface{}{filepath.Join(outside, "*.none")}},
			map[string]string{}, "collecting artifacts: artifacts pattern"},
		{"every match collected before the misses are reported", map[string]interface{}{
			"command":   `echo kept > "$DART_ARTIFACTS_DIR/kept.txt"`,
			"artifacts": []interface{}{filepath.Join(outside, "*.none"), filepath.Join(outside, "*.log"), filepath.Join(outside, "x-*")}},
			map[string]string{"s-1/kept.txt": "kept\n", "s-1/a.log": "a"},
			`collecting artifacts: artifacts patterns "` + filepath.Join(outside, "*.none") + `", "` + filepath.Join(outside, "x-*") + `" matched no files on node host`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			rec := artifacts.NewRecorder(artifacts.NewDirStore(dir), "s", 1, nil)
			steps, err := CreateSteps([]*config.StepConfig{artifactStep(tt.options)},
				map[string]ifaces.Node{"host": nodetypes.NewLocalNode("host", nil, "")}, WithArtifactStore(rec))
			require.NoError(t, err)
			rec.Begin(artifacts.Item{Phase: artifacts.PhaseSetup, Name: "s", Node: "host"})
			updater := formatters.NewMockTaskCompleter()
			err = steps[0].Run(updater)
			rec.End(artifacts.StatusPassed, "")
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			got := map[string]string{}
			for _, e := range rec.Entries() {
				for _, f := range e.Artifacts {
					data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f.Path)))
					require.NoError(t, err)
					got[f.Path] = string(data)
				}
			}
			assert.Equal(t, tt.wantFiles, got)
		})
	}
}

func TestExecuteStepArtifactsOption(t *testing.T) {
	tests := []struct {
		name    string
		value   interface{}
		wantErr string
	}{
		{"patterns", []interface{}{"/var/log/*.log"}, ""},
		{"not a list", "x", `artifacts must be an array of strings in step "s" (got string)`},
		{"empty entry", []interface{}{""}, `artifacts entries must not be empty in step "s"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := CreateSteps([]*config.StepConfig{artifactStep(map[string]interface{}{"command": "true", "artifacts": tt.value})},
				map[string]ifaces.Node{"host": nodetypes.NewMockNode()})
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// Without the run's store a step runs its commands unchanged.
func TestExecuteStepWithoutStore(t *testing.T) {
	node := nodetypes.NewMockNode()
	node.SetResponse("true", 0, "", "")
	steps, err := CreateSteps([]*config.StepConfig{artifactStep(map[string]interface{}{"command": "true"})},
		map[string]ifaces.Node{"host": node})
	require.NoError(t, err)
	require.NoError(t, steps[0].Run(formatters.NewMockTaskCompleter()))

	doc, expanded := steps[0].(interface {
		DocItem() (*config.DocConfig, bool)
	}).DocItem()
	assert.Nil(t, doc)
	assert.False(t, expanded)
}

// mkdirFailsNode answers every capture-wrapped command as a node whose
// /tmp is unwritable would: the prefix prints its marker and exits 125.
type mkdirFailsNode struct {
	*nodetypes.MockNode
	ran []string
}

var markerRe = regexp.MustCompile(`'(dart: cannot create artifacts directory [^']+)'`)

func (n *mkdirFailsNode) Execute(command string, _ ...execution.ExecutionOption) (*execution.ExecutionResult, error) {
	n.ran = append(n.ran, command)
	if m := markerRe.FindStringSubmatch(command); m != nil {
		return &execution.ExecutionResult{ExitCode: 125, Stdout: strings.NewReader(""), Stderr: strings.NewReader(m[1] + "\n")}, nil
	}
	// The listing call: nothing there
	return &execution.ExecutionResult{Stdout: strings.NewReader(""), Stderr: strings.NewReader("")}, nil
}

func TestExecuteStepArtifactsDirectoryFails(t *testing.T) {
	node := &mkdirFailsNode{MockNode: nodetypes.NewMockNode()}
	rec := artifacts.NewRecorder(artifacts.NewDirStore(t.TempDir()), "s", 1, nil)
	steps, err := CreateSteps([]*config.StepConfig{artifactStep(map[string]interface{}{"command": []interface{}{"one", "two"}})},
		map[string]ifaces.Node{"host": node}, WithArtifactStore(rec))
	require.NoError(t, err)
	rec.Begin(artifacts.Item{Phase: artifacts.PhaseSetup, Name: "s", Node: "host"})
	err = steps[0].Run(formatters.NewMockTaskCompleter())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot create a temporary artifacts directory on node host")
	assert.NotContains(t, err.Error(), "exit code 125", "not reported as the command failing")
	assert.Len(t, node.ran, 2, "the second command never runs; one listing call follows")
}
