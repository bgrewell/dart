package steptypes

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/console"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// consoleNode is a node with a scripted console.
type consoleNode struct {
	*nodetypes.MockNode
	enabled  bool
	redactor console.Redactor
	session  *scriptedSession
	openErr  error
}

func (n *consoleNode) ConsoleEnabled() bool { return n.enabled }

func (n *consoleNode) ConsoleRedactor() *console.Redactor { return &n.redactor }

func (n *consoleNode) OpenConsole() (ifaces.ConsoleSession, error) {
	if n.openErr != nil {
		return nil, n.openErr
	}
	return n.session, nil
}

// scriptedSession returns screens in order (the last repeats) and records
// what was typed.
type scriptedSession struct {
	mu      sync.Mutex
	screens []string
	reads   int
	typed   [][][]string
	sendErr error
	closed  bool
}

func (s *scriptedSession) SendChords(_ context.Context, chords [][]string, _, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.typed = append(s.typed, chords)
	return s.sendErr
}

func (s *scriptedSession) ReadScreen(_ context.Context, vt int) (console.Screen, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	text := s.screens[min(s.reads, len(s.screens)-1)]
	s.reads++
	header := []byte{1, byte(len(text)), 0, 0}
	var cells []byte
	for _, r := range text {
		cells = append(cells, byte(r), byte(r>>8), byte(r>>16), byte(r>>24))
	}
	return console.ParseVCSU(header, cells)
}

func (s *scriptedSession) Screenshot(context.Context) ([]byte, error) {
	return []byte("PNG"), nil
}

func (s *scriptedSession) Close() error {
	s.closed = true
	return nil
}

func newConsoleNode(screens ...string) *consoleNode {
	return &consoleNode{MockNode: nodetypes.NewMockNode(), enabled: true, session: &scriptedSession{screens: screens}}
}

func consoleOpts(extra map[string]interface{}) map[string]interface{} {
	opts := map[string]interface{}{
		"poll_interval": 0.001,
		"actions": []interface{}{
			map[string]interface{}{"wait_for_text": "login:"},
			map[string]interface{}{"type": "ubuntu\n"},
		},
	}
	for k, v := range extra {
		opts[k] = v
	}
	return opts
}

func TestConsoleStepConstructionErrors(t *testing.T) {
	cases := []struct {
		name    string
		node    ifaces.Node
		options map[string]interface{}
		wantErr string
		wantKey string
	}{
		{"node without console", nodetypes.NewMockNode(), consoleOpts(nil), `node "test-node" does not support console (supported: lxd, lxd-vm, with console: {qmp: true})`, ""},
		{"console off", &consoleNode{MockNode: nodetypes.NewMockNode()}, consoleOpts(nil), "does not have the console enabled", ""},
		{"actions missing", newConsoleNode("x"), map[string]interface{}{}, "actions is required", ""},
		{"actions not a list", newConsoleNode("x"), map[string]interface{}{"actions": "keys"}, "actions must be a list", "actions"},
		{"actions empty", newConsoleNode("x"), map[string]interface{}{"actions": []interface{}{}}, "actions must list at least one action", "actions"},
		{"bad action", newConsoleNode("x"), map[string]interface{}{"actions": []interface{}{
			map[string]interface{}{"sleep": 1}, map[string]interface{}{"keys": []interface{}{"ctrl-nope"}},
		}}, `actions entry 2: console: unknown key "nope"`, "actions"},
		{"vt zero", newConsoleNode("x"), consoleOpts(map[string]interface{}{"vt": 0}), "vt must be between 1 and 63", "vt"},
		{"vt 64", newConsoleNode("x"), consoleOpts(map[string]interface{}{"vt": 64}), "vt must be between 1 and 63", "vt"},
		{"vt string", newConsoleNode("x"), consoleOpts(map[string]interface{}{"vt": "1"}), "vt must be an integer", "vt"},
		{"negative key delay", newConsoleNode("x"), consoleOpts(map[string]interface{}{"key_delay_ms": -1}), "key_delay_ms must be between 0 and 5000", "key_delay_ms"},
		{"key delay too long", newConsoleNode("x"), consoleOpts(map[string]interface{}{"key_delay_ms": 5001}), "key_delay_ms must be between 0 and 5000 in step \"console test\" (got 5001)", "key_delay_ms"},
		{"hold zero", newConsoleNode("x"), consoleOpts(map[string]interface{}{"hold_time_ms": 0}), "hold_time_ms must be between 10 and 200", "hold_time_ms"},
		{"hold too short", newConsoleNode("x"), consoleOpts(map[string]interface{}{"hold_time_ms": 9}), "between 10 and 200 in step \"console test\" (got 9)", "hold_time_ms"},
		{"hold autorepeat", newConsoleNode("x"), consoleOpts(map[string]interface{}{"hold_time_ms": 250}), "(got 250): a key held longer than about 250ms starts auto-repeating", "hold_time_ms"},
		{"zero poll", newConsoleNode("x"), consoleOpts(map[string]interface{}{"poll_interval": 0}), "poll_interval must be positive", "poll_interval"},
		{"zero timeout", newConsoleNode("x"), consoleOpts(map[string]interface{}{"timeout": 0}), "timeout must be positive", "timeout"},
		{"unknown option", newConsoleNode("x"), consoleOpts(map[string]interface{}{"evaluate": map[string]interface{}{}}), `unknown option "evaluate"`, "evaluate"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			locs := map[string]config.SourceLocation{}
			for k := range c.options {
				locs[k] = config.SourceLocation{File: "s.yaml", Line: 42}
			}
			_, err := CreateSteps([]*config.StepConfig{{
				Name:       "console test",
				Node:       config.NodeReference{"test-node"},
				Step:       config.StepDetails{Type: TypeConsole, Options: c.options},
				OptionLocs: locs,
			}}, map[string]ifaces.Node{"test-node": c.node})
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.wantErr)
			if strings.Contains(c.name, "short") || strings.Contains(c.name, "zero") {
				assert.NotContains(t, err.Error(), "auto-repeating", "only the upper bound gives the reason")
			}
			var ce *config.ConfigError
			require.True(t, errors.As(err, &ce))
			if c.wantKey != "" {
				assert.Equal(t, 42, ce.Location.Line, "error should point at the %s option", c.wantKey)
			}
		})
	}
}

func buildConsoleStep(t *testing.T, node ifaces.Node, options map[string]interface{}, expanded bool, store artifacts.Store) *ConsoleStep {
	t.Helper()
	steps, err := CreateSteps([]*config.StepConfig{{
		Name:     "login",
		Node:     config.NodeReference{"vm1"},
		Step:     config.StepDetails{Type: TypeConsole, Options: options},
		Expanded: expanded,
		OptionLocs: map[string]config.SourceLocation{
			"actions": {File: "s.yaml", Line: 7},
		},
	}}, map[string]ifaces.Node{"vm1": node}, WithArtifactStore(store))
	require.NoError(t, err)
	require.Len(t, steps, 1)
	return steps[0].(*ConsoleStep)
}

func TestConsoleStepDefaults(t *testing.T) {
	step := buildConsoleStep(t, newConsoleNode("x"), map[string]interface{}{
		"actions": []interface{}{map[string]interface{}{"sleep": 1}},
	}, false, nil)
	assert.Equal(t, 1, step.opts.VT)
	assert.Equal(t, time.Duration(0), step.opts.KeyDelay)
	assert.Equal(t, 50*time.Millisecond, step.opts.HoldTime)
	assert.Equal(t, time.Second, step.opts.PollInterval)
	assert.Equal(t, 60*time.Second, step.opts.Timeout)
}

func TestConsoleStepArtifactRefs(t *testing.T) {
	options := map[string]interface{}{"actions": []interface{}{
		map[string]interface{}{"screenshot": "setup-hostname"},
		map[string]interface{}{"sleep": 1},
		map[string]interface{}{"screenshot": "done"},
	}}
	cases := []struct {
		expanded bool
		want     []string
	}{
		{false, []string{"setup-hostname", "done"}},
		{true, []string{"setup-hostname-vm1", "done-vm1"}},
	}
	for _, c := range cases {
		step := buildConsoleStep(t, newConsoleNode("x"), options, c.expanded, nil)
		var ids []string
		for _, ref := range step.ArtifactRefs() {
			ids = append(ids, ref.ID)
			assert.Equal(t, 7, ref.Loc.Line)
			assert.Equal(t, `step "login"`, ref.Owner)
		}
		assert.Equal(t, c.want, ids)
	}
}

type recordingUpdater struct {
	updates  []string
	complete bool
	errored  bool
}

func (u *recordingUpdater) Update(status string) { u.updates = append(u.updates, status) }
func (u *recordingUpdater) Complete()            { u.complete = true }
func (u *recordingUpdater) Fail()                {}
func (u *recordingUpdater) Error()               { u.errored = true }

func TestConsoleStepRun(t *testing.T) {
	dir := t.TempDir()
	node := newConsoleNode("booting", "vm1 login:")
	options := map[string]interface{}{
		"poll_interval": 0.001,
		"actions": []interface{}{
			map[string]interface{}{"wait_for_text": "login:"},
			map[string]interface{}{"type": "ubuntu\n"},
			map[string]interface{}{"screenshot": "login-screen"},
		},
	}
	step := buildConsoleStep(t, node, options, true, artifacts.NewDirStore(dir))
	u := &recordingUpdater{}
	require.NoError(t, step.Run(u))
	assert.True(t, u.complete)
	assert.True(t, node.session.closed)
	require.Len(t, node.session.typed, 1)
	assert.Len(t, node.session.typed[0], 7)
	assert.Equal(t, []string{`1/3 wait for text "login:"`, `2/3 type "ubuntu\n"`, "3/3 screenshot login-screen"}, u.updates)

	got, err := os.ReadFile(filepath.Join(dir, "login-screen-vm1.png"))
	require.NoError(t, err)
	assert.Equal(t, "PNG", string(got))
}

func TestConsoleStepRunFailures(t *testing.T) {
	cases := []struct {
		name    string
		node    func() *consoleNode
		actions []interface{}
		wantErr []string
	}{
		{
			name: "wait times out",
			node: func() *consoleNode { return newConsoleNode("grub>") },
			actions: []interface{}{
				map[string]interface{}{"wait_for_text": "login:", "timeout": 0.02},
				map[string]interface{}{"type": "never sent"},
			},
			wantErr: []string{`action 1: wait for text "login:": not found`, "last screen (vt1):\ngrub>"},
		},
		{
			name: "send fails",
			node: func() *consoleNode {
				n := newConsoleNode("x")
				n.session.sendErr = errors.New("qmp down")
				return n
			},
			actions: []interface{}{map[string]interface{}{"keys": []interface{}{"ret"}}},
			wantErr: []string{"action 1 (keys ret): qmp down"},
		},
		{
			name: "echoed sensitive value redacted",
			node: func() *consoleNode { return newConsoleNode("Password: hunter2\n\n") },
			actions: []interface{}{
				map[string]interface{}{"type": "hunter2\n", "sensitive": true},
				map[string]interface{}{"wait_for_text": "Welcome", "timeout": 0.02},
			},
			wantErr: []string{"last screen (vt1):\nPassword: [REDACTED]"},
		},
		{
			name: "open fails",
			node: func() *consoleNode {
				n := newConsoleNode("x")
				n.openErr = errors.New("no console")
				return n
			},
			actions: []interface{}{map[string]interface{}{"sleep": 0.001}},
			wantErr: []string{"no console"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			node := c.node()
			step := buildConsoleStep(t, node, map[string]interface{}{"poll_interval": 0.001, "actions": c.actions}, false, nil)
			u := &recordingUpdater{}
			err := step.Run(u)
			require.Error(t, err)
			for _, want := range c.wantErr {
				assert.Contains(t, err.Error(), want)
			}
			assert.NotContains(t, err.Error(), "hunter2")
			assert.False(t, strings.HasSuffix(err.Error(), "\n"), "trailing empty rows trimmed: %q", err.Error())
			assert.True(t, u.errored)
			for _, typed := range node.session.typed {
				assert.NotEqual(t, 10, len(typed), "actions after the failure must not run")
			}
		})
	}
}

func TestConsoleStepSensitiveNeverShown(t *testing.T) {
	node := newConsoleNode("x")
	node.session.sendErr = errors.New("send-key [h u n t e r 2]: hunter2")
	step := buildConsoleStep(t, node, map[string]interface{}{"actions": []interface{}{
		map[string]interface{}{"type": "hunter2", "sensitive": true},
	}}, false, nil)
	u := &recordingUpdater{}
	err := step.Run(u)
	require.Error(t, err)
	for _, text := range append(u.updates, err.Error()) {
		assert.False(t, strings.Contains(text, "hunter2"), "leaked in %q", text)
	}
}

func TestConsoleStepPacingBoundsAccepted(t *testing.T) {
	cases := []map[string]interface{}{
		{"hold_time_ms": 10},
		{"hold_time_ms": 200},
		{"key_delay_ms": 0},
		{"key_delay_ms": 5000},
	}
	for _, extra := range cases {
		opts := map[string]interface{}{"actions": []interface{}{map[string]interface{}{"sleep": 1}}}
		for k, v := range extra {
			opts[k] = v
		}
		step := buildConsoleStep(t, newConsoleNode("x"), opts, false, nil)
		assert.NotNil(t, step, "%v", extra)
	}
}
