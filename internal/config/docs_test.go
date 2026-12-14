package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loadSuite writes body after a header declaring nodes a and b and loads
// it from a file, so errors carry locations.
func loadSuite(t *testing.T, body string) (*Configuration, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "suite.yaml")
	header := `suite: docs
nodes:
  - name: a
    type: local
  - name: b
    type: local
`
	require.NoError(t, os.WriteFile(path, []byte(header+body), 0o644))
	return LoadConfiguration(path)
}

func TestLoadDocBlocks(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		wantErr  string
		wantLine int
	}{
		{name: "full doc on a step and a test", body: `setup:
  - name: install
    node: a
    doc: {id: install, title: Install, caption: The installer, section: Setup}
    step: {type: execute, options: {command: "true"}}
tests:
  - name: works
    node: a
    type: execute
    doc:
      id: works
    options: {command: "true"}
`},
		{name: "id required", body: `setup:
  - name: install
    node: a
    doc:
      title: Install
    step: {type: execute, options: {command: "true"}}
`, wantErr: `doc of setup step "install" has no id`, wantLine: 11},
		{name: "unknown key rejected at its line", body: `tests:
  - name: works
    node: a
    type: execute
    doc:
      id: works
      captoin: typo
    options: {command: "true"}
`, wantErr: `unknown key "captoin" in doc of test "works" (allowed: id, title, caption, section)`, wantLine: 13},
		{name: "unsafe id", body: `teardown:
  - name: collect
    node: a
    doc: {id: ../escape}
    step: {type: execute, options: {command: "true"}}
`, wantErr: `doc id of teardown step "collect": invalid artifact id "../escape"`, wantLine: 10},
		{name: "duplicate across phases", body: `setup:
  - name: one
    node: a
    doc: {id: shot}
    step: {type: execute, options: {command: "true"}}
teardown:
  - name: two
    node: a
    doc: {id: shot}
    step: {type: execute, options: {command: "true"}}
`, wantErr: `doc id "shot" of teardown step "two" is already used by setup step "one"`, wantLine: 15},
		{name: "expanded ids get the node suffix", body: `setup:
  - name: both
    node: [a, b]
    doc: {id: boot}
    step: {type: execute, options: {command: "true"}}
  - name: plain
    node: a
    doc: {id: boot}
    step: {type: execute, options: {command: "true"}}
`},
		{name: "expanded id clashing with a plain one", body: `setup:
  - name: both
    node: [a, b]
    doc: {id: boot}
    step: {type: execute, options: {command: "true"}}
  - name: plain
    node: a
    doc: {id: boot-b}
    step: {type: execute, options: {command: "true"}}
`, wantErr: `doc id "boot-b" of setup step "plain" is already used by setup step "both"`, wantLine: 14},
		{name: "consistency tests are not expanded", body: `tests:
  - name: same
    node: [a, b]
    type: consistency
    doc: {id: same}
    options: {command: "true"}
  - name: other
    node: a
    type: execute
    doc: {id: same-a}
    options: {command: "true"}
`},
		{name: "reserved id", body: `tests:
  - name: mani
    node: a
    type: execute
    doc: {id: manifest.json, title: M}
    options: {command: "true"}
`, wantErr: `doc id "manifest.json" of test "mani" is reserved: DART writes the run's manifest.json under that name`, wantLine: 11},
		{name: "doc must be a mapping", body: `setup:
  - name: x
    node: a
    doc: just-a-string
    step: {type: execute, options: {command: "true"}}
`, wantErr: "doc must be a mapping", wantLine: 10},
		{name: "field must be a string", body: `setup:
  - name: x
    node: a
    doc: {id: [a, b]}
    step: {type: execute, options: {command: "true"}}
`, wantErr: "doc id must be a string", wantLine: 10},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadSuite(t, tt.body)
			if tt.wantErr == "" {
				require.NoError(t, err)
				require.NotNil(t, cfg)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			var cfgErr *ConfigError
			require.ErrorAs(t, err, &cfgErr)
			assert.Equal(t, tt.wantLine, cfgErr.Location.Line)
		})
	}
}

func TestDocCarriedThroughExpansion(t *testing.T) {
	cfg, err := loadSuite(t, `setup:
  - name: both
    node: [a, b]
    doc: {id: boot, title: Boot}
    step: {type: execute, options: {command: "true"}}
tests:
  - name: t
    node: [a, b]
    type: execute
    doc: {id: t}
    options: {command: "true"}
`)
	require.NoError(t, err)
	require.Len(t, cfg.Setup, 2)
	for _, step := range cfg.Setup {
		require.NotNil(t, step.Doc)
		assert.Equal(t, "Boot", step.Doc.Title)
		assert.True(t, step.Expanded)
	}
	assert.Equal(t, "boot-b", DocID(cfg.Setup[1].Doc, "b", cfg.Setup[1].Expanded))
	require.Len(t, cfg.Tests, 2)
	assert.Equal(t, "t-a", DocID(cfg.Tests[0].Doc, "a", true))
	assert.Equal(t, "", DocID(nil, "a", true))
}
