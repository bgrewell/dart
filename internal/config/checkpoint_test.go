package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func checkpointStep(name string, nodes []string, options map[string]interface{}) *StepConfig {
	return &StepConfig{Name: name, Node: nodes, Step: StepDetails{Type: StepTypeCheckpoint, Options: options}}
}

func execStep(name string, nodes ...string) *StepConfig {
	return &StepConfig{Name: name, Node: nodes, Step: StepDetails{Type: "execute", Options: map[string]interface{}{"command": "true"}}}
}

func TestValidateCheckpoints(t *testing.T) {
	n := []string{"n1"}
	tests := []struct {
		name    string
		cfg     *Configuration
		wantErr string
	}{
		{"valid", &Configuration{Setup: []*StepConfig{
			checkpointStep("cp", n, map[string]interface{}{"name": "post-install"}),
			checkpointStep("cp2", n, map[string]interface{}{"name": "v1.2_final", "stateful": true}),
		}}, ""},
		{"no checkpoints", &Configuration{Setup: []*StepConfig{execStep("x", "n1")}}, ""},
		{"in teardown", &Configuration{Teardown: []*StepConfig{
			checkpointStep("cp", n, map[string]interface{}{"name": "x"}),
		}}, `teardown step "cp" is a checkpoint; checkpoint steps belong in setup`},
		{"as a test", &Configuration{Tests: []*TestConfig{{Name: "t", Type: StepTypeCheckpoint}}},
			`test "t" has type checkpoint; checkpoint is a setup step type`},
		{"name missing", &Configuration{Setup: []*StepConfig{checkpointStep("cp", n, map[string]interface{}{})}},
			`checkpoint step "cp" needs a name option`},
		{"name empty", &Configuration{Setup: []*StepConfig{checkpointStep("cp", n, map[string]interface{}{"name": ""})}},
			`checkpoint step "cp" needs a name option`},
		{"name not a string", &Configuration{Setup: []*StepConfig{checkpointStep("cp", n, map[string]interface{}{"name": 5})}},
			`checkpoint name must be a string in step "cp" (got int)`},
		{"name with a space", &Configuration{Setup: []*StepConfig{checkpointStep("cp", n, map[string]interface{}{"name": "post install"})}},
			`checkpoint name "post install" in step "cp" is not valid`},
		{"name with a slash", &Configuration{Setup: []*StepConfig{checkpointStep("cp", n, map[string]interface{}{"name": "a/b"})}},
			`is not valid`},
		{"name starting with a dash", &Configuration{Setup: []*StepConfig{checkpointStep("cp", n, map[string]interface{}{"name": "-x"})}},
			`is not valid`},
		{"name too long", &Configuration{Setup: []*StepConfig{checkpointStep("cp", n, map[string]interface{}{"name": strings.Repeat("a", 64)})}},
			`is not valid`},
		{"name at the length limit", &Configuration{Setup: []*StepConfig{checkpointStep("cp", n, map[string]interface{}{"name": strings.Repeat("a", 63)})}},
			""},
		{"template name", &Configuration{Setup: []*StepConfig{checkpointStep("cp", n, map[string]interface{}{"name": "{{ .x }}"})}},
			`is not valid`},
		{"stateful not a bool", &Configuration{Setup: []*StepConfig{checkpointStep("cp", n, map[string]interface{}{"name": "x", "stateful": "yes"})}},
			`stateful must be a boolean in step "cp" (got string)`},
		{"name used twice", &Configuration{Setup: []*StepConfig{
			checkpointStep("first", n, map[string]interface{}{"name": "x"}),
			execStep("between", "n1"),
			checkpointStep("second", []string{"n2"}, map[string]interface{}{"name": "x"}),
		}}, `checkpoint name "x" in step "second" is already used by step "first"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateCheckpoints(tt.cfg)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			var cfgErr *ConfigError
			require.ErrorAs(t, err, &cfgErr)
			assert.Contains(t, cfgErr.Message, tt.wantErr)
		})
	}
}

func TestCheckpointName(t *testing.T) {
	name, ok := CheckpointName(checkpointStep("cp", nil, map[string]interface{}{"name": "x"}))
	assert.True(t, ok)
	assert.Equal(t, "x", name)
	_, ok = CheckpointName(execStep("e"))
	assert.False(t, ok)
	_, ok = CheckpointName(nil)
	assert.False(t, ok)
}

func TestFindResumePoint(t *testing.T) {
	// As loaded: the fanned-out checkpoint is two contiguous copies
	setup := expandStepConfigs([]*StepConfig{
		execStep("install", "a", "b"),
		checkpointStep("cp1", []string{"a", "b"}, map[string]interface{}{"name": "installed"}),
		execStep("configure", "a"),
		checkpointStep("cp2", []string{"a"}, map[string]interface{}{"name": "configured", "stateful": true}),
		execStep("finish", "b"),
	})

	tests := []struct {
		name    string
		resume  string
		want    *ResumePoint
		wantErr string
	}{
		{"fanned-out checkpoint", "installed",
			&ResumePoint{Name: "installed", Nodes: []string{"a", "b"}, LastIndex: 3, LaterCheckpoints: []string{"configured"}}, ""},
		{"later stateful checkpoint", "configured",
			&ResumePoint{Name: "configured", Stateful: true, Nodes: []string{"a"}, LastIndex: 5}, ""},
		{"unknown name lists the checkpoints", "nope", nil,
			`--resume "nope": no checkpoint with that name; available checkpoints: "installed", "configured"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FindResumePoint(setup, tt.resume)
			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	_, err := FindResumePoint([]*StepConfig{execStep("x", "a")}, "any")
	assert.ErrorContains(t, err, "the suite has no checkpoint steps")
}

func TestLoadRejectsCheckpointInTeardown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "suite.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`suite: cp
nodes:
  - name: n1
    type: local
teardown:
  - name: late checkpoint
    node: n1
    step:
      type: checkpoint
      options:
        name: x
tests:
  - name: t
    node: n1
    type: execute
    options:
      command: "true"
`), 0o644))
	_, err := LoadConfiguration(path)
	var cfgErr *ConfigError
	require.ErrorAs(t, err, &cfgErr)
	assert.Contains(t, cfgErr.Message, "checkpoint steps belong in setup")
	assert.Equal(t, 9, cfgErr.Location.Line, "points at the type")
}
