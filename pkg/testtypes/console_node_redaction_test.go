package testtypes

import (
	"encoding/json"
	"testing"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/steptypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stepUpdater struct{}

func (stepUpdater) Update(string) {}
func (stepUpdater) Complete()     {}
func (stepUpdater) Fail()         {}
func (stepUpdater) Error()        {}

// A sensitive value typed by a setup step stays on screen with no Enter;
// a later test on the same node must not report it or photograph it.
// The same test on another node has nothing to redact.
func TestConsoleRedactionSpansStepsAndTestsOnANode(t *testing.T) {
	const secret = "S3CRET-SETUP-ZQX"
	screen := "vm1 login: ubuntu\nPassword: " + secret

	cases := []struct {
		name     string
		sameNode bool
		wantText string
		wantNote string
		wantShot int
	}{
		{
			name:     "same node",
			sameNode: true,
			wantText: "Password: [REDACTED]",
			wantNote: "failure screenshot skipped: screen may show a sensitive value",
			wantShot: 0,
		},
		{
			name:     "different node",
			sameNode: false,
			wantText: "Password: " + secret,
			wantNote: "failure screenshot: ",
			wantShot: 1,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			setupNode := newConsoleNode(screen)
			testNode := setupNode
			if !c.sameNode {
				testNode = newConsoleNode(screen)
			}

			steps, err := steptypes.CreateSteps([]*config.StepConfig{{
				Name: "type the secret",
				Node: config.NodeReference{"setup-vm"},
				Step: config.StepDetails{Type: steptypes.TypeConsole, Options: map[string]interface{}{"actions": []interface{}{
					map[string]interface{}{"type": secret, "sensitive": true},
				}}},
			}}, map[string]ifaces.Node{"setup-vm": setupNode})
			require.NoError(t, err)
			require.NoError(t, steps[0].Run(stepUpdater{}))

			tests, err := buildConsoleTests(t, testNode, map[string]interface{}{"poll_interval": 0.001, "actions": []interface{}{
				map[string]interface{}{"wait_for_text": "Welcome", "timeout": 0.02},
			}}, nil, artifacts.NewDirStore(t.TempDir()))
			require.NoError(t, err)
			results, err := tests[0].Run(&testUpdater{})
			require.NoError(t, err)

			details := results[`01 wait for text "Welcome"`].Details.(string)
			assert.Contains(t, details, c.wantText)
			assert.Contains(t, details, c.wantNote)
			assert.Equal(t, c.wantShot, testNode.session.shots)
			blob, err := json.Marshal(results)
			require.NoError(t, err)
			if c.sameNode {
				assert.NotContains(t, details, secret)
				assert.NotContains(t, string(blob), secret)
			}
		})
	}
}
