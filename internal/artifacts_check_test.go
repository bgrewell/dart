package internal

import (
	"errors"
	"testing"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/eval"
	"github.com/bgrewell/dart/internal/formatters"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type producingStep struct{ refs []artifacts.Ref }

func (p producingStep) Run(formatters.TaskCompleter) error { return nil }
func (p producingStep) Title() string                      { return "step" }
func (p producingStep) NodeName() string                   { return "vm" }
func (p producingStep) ArtifactRefs() []artifacts.Ref      { return p.refs }

type producingTest struct{ refs []artifacts.Ref }

func (p producingTest) Name() string                      { return "test" }
func (p producingTest) NodeName() string                  { return "vm" }
func (p producingTest) ShouldSkip() (bool, string, error) { return false, "", nil }
func (p producingTest) ArtifactRefs() []artifacts.Ref     { return p.refs }
func (p producingTest) Run(formatters.TestCompleter) (map[string]*eval.EvaluateResult, error) {
	return nil, nil
}

func ref(id, owner string, line int) artifacts.Ref {
	return artifacts.Ref{ID: id, Owner: owner, Loc: config.SourceLocation{File: "s.yaml", Line: line}}
}

func TestCheckArtifactNames(t *testing.T) {
	cases := []struct {
		name     string
		setup    []ifaces.Step
		tests    []ifaces.Test
		teardown []ifaces.Step
		wantErr  string
		wantLine int
	}{
		{name: "nothing"},
		{
			name:  "distinct",
			setup: []ifaces.Step{producingStep{[]artifacts.Ref{ref("a", "step a", 1)}}},
			tests: []ifaces.Test{producingTest{[]artifacts.Ref{ref("b", "test b", 2)}}},
		},
		{
			name:     "test reuses a setup name",
			setup:    []ifaces.Step{producingStep{[]artifacts.Ref{ref("login", `step "s"`, 4)}}},
			tests:    []ifaces.Test{producingTest{[]artifacts.Ref{ref("login", `test "t"`, 20)}}},
			wantErr:  `artifact "login" in test "t" is already saved by step "s"`,
			wantLine: 20,
		},
		{
			name:     "teardown checked after tests",
			tests:    []ifaces.Test{producingTest{[]artifacts.Ref{ref("x", `test "t"`, 5)}}},
			teardown: []ifaces.Step{producingStep{[]artifacts.Ref{ref("x", `step "td"`, 30)}}},
			wantErr:  `in step "td" is already saved by test "t"`,
			wantLine: 30,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := CheckArtifactNames(c.setup, c.tests, c.teardown)
			if c.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			var ce *config.ConfigError
			require.True(t, errors.As(err, &ce), "err = %v", err)
			assert.Contains(t, ce.Message, c.wantErr)
			assert.Equal(t, c.wantLine, ce.Location.Line)
		})
	}
}
