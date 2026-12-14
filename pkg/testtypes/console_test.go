package testtypes

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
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

type consoleNode struct {
	*nodetypes.MockNode
	enabled  bool
	redactor console.Redactor
	session  *scriptedSession
}

func (n *consoleNode) ConsoleEnabled() bool { return n.enabled }

func (n *consoleNode) ConsoleRedactor() *console.Redactor { return &n.redactor }

func (n *consoleNode) OpenConsole() (ifaces.ConsoleSession, error) { return n.session, nil }

type scriptedSession struct {
	mu       sync.Mutex
	screens  []string
	reads    int
	typed    int
	sendErr  error
	shotErr  error
	shots    int
	readErrs bool
	// failFromRead, when > 0, makes that read (1-based) and every later
	// one fail
	failFromRead int
	// sendErrAfter, when > 0, makes sends after that many succeed fail
	sendErrAfter int
}

func (s *scriptedSession) SendChords(context.Context, [][]string, time.Duration, time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.typed++
	if s.sendErrAfter > 0 && s.typed > s.sendErrAfter {
		return errors.New("qmp gone")
	}
	return s.sendErr
}

func (s *scriptedSession) ReadScreen(context.Context, int) (console.Screen, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readErrs || (s.failFromRead > 0 && s.reads+1 >= s.failFromRead) {
		s.reads++
		return console.Screen{}, errors.New("agent gone")
	}
	text := s.screens[min(s.reads, len(s.screens)-1)]
	s.reads++
	var cells []byte
	for _, r := range text {
		cells = append(cells, byte(r), byte(r>>8), byte(r>>16), byte(r>>24))
	}
	return console.ParseVCSU([]byte{1, byte(len([]rune(text))), 0, 0}, cells)
}

func (s *scriptedSession) Screenshot(context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shots++
	return []byte("PNG"), s.shotErr
}

func (s *scriptedSession) Close() error { return nil }

func newConsoleNode(screens ...string) *consoleNode {
	return &consoleNode{MockNode: nodetypes.NewMockNode(), enabled: true, session: &scriptedSession{screens: screens}}
}

func buildConsoleTests(t *testing.T, node ifaces.Node, options map[string]interface{}, mutate func(*config.TestConfig), store artifacts.Store) ([]ifaces.Test, error) {
	t.Helper()
	cfg := &config.TestConfig{
		Name:       "Login Prompt",
		Node:       config.NodeReference{"vm1"},
		Type:       TypeConsole,
		Options:    options,
		Loc:        config.SourceLocation{File: "s.yaml", Line: 3},
		OptionLocs: map[string]config.SourceLocation{"actions": {File: "s.yaml", Line: 9}},
	}
	if mutate != nil {
		mutate(cfg)
	}
	return CreateTests([]*config.TestConfig{cfg}, map[string]ifaces.Node{"vm1": node}, WithArtifactStore(store))
}

func TestConsoleTestConstructionErrors(t *testing.T) {
	good := []interface{}{map[string]interface{}{"wait_for_text": "login:"}}
	cases := []struct {
		name    string
		node    ifaces.Node
		options map[string]interface{}
		mutate  func(*config.TestConfig)
		wantErr string
	}{
		{"node without console", nodetypes.NewMockNode(), map[string]interface{}{"actions": good}, nil, `node "vm1" does not support console`},
		{"console off", &consoleNode{MockNode: nodetypes.NewMockNode()}, map[string]interface{}{"actions": good}, nil, "console: {qmp: true}"},
		{"retry rejected", newConsoleNode("x"), map[string]interface{}{"actions": good},
			func(c *config.TestConfig) { c.Retry = &config.RetryConfig{Timeout: 30, Interval: 5} }, "retry is not supported on console tests"},
		{"actions missing", newConsoleNode("x"), map[string]interface{}{}, nil, "actions is required"},
		{"bad action", newConsoleNode("x"), map[string]interface{}{"actions": []interface{}{map[string]interface{}{"wait_for_text": "x", "bogus": 1}}}, nil, `actions entry 1: unknown key "bogus"`},
		{"vt range", newConsoleNode("x"), map[string]interface{}{"actions": good, "vt": 99}, nil, "vt must be between 1 and 63"},
		{"hold above cap", newConsoleNode("x"), map[string]interface{}{"actions": good, "hold_time_ms": 201}, nil, "hold_time_ms must be between 10 and 200 in test \"Login Prompt\" (got 201): a key held longer than about 250ms"},
		{"hold below floor", newConsoleNode("x"), map[string]interface{}{"actions": good, "hold_time_ms": 5}, nil, "hold_time_ms must be between 10 and 200 in test \"Login Prompt\" (got 5)"},
		{"key delay above cap", newConsoleNode("x"), map[string]interface{}{"actions": good, "key_delay_ms": 6000}, nil, "key_delay_ms must be between 0 and 5000"},
		{"key delay negative", newConsoleNode("x"), map[string]interface{}{"actions": good, "key_delay_ms": -1}, nil, "key_delay_ms must be between 0 and 5000"},
		{"evaluate not accepted", newConsoleNode("x"), map[string]interface{}{"actions": good, "evaluate": map[string]interface{}{}}, nil, `unknown option "evaluate"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := buildConsoleTests(t, c.node, c.options, c.mutate, nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.wantErr)
			if c.name == "hold below floor" {
				assert.NotContains(t, err.Error(), "auto-repeating", "only the upper bound gives the reason")
			}
		})
	}
}

func TestConsoleTestArtifactRefs(t *testing.T) {
	options := map[string]interface{}{"actions": []interface{}{map[string]interface{}{"screenshot": "login-screen"}}}
	cases := []struct {
		expanded bool
		want     []string
	}{
		{false, []string{"login-screen", "login-prompt-failure"}},
		{true, []string{"login-screen-vm1", "login-prompt-failure-vm1"}},
	}
	for _, c := range cases {
		tests, err := buildConsoleTests(t, newConsoleNode("x"), options, func(cfg *config.TestConfig) { cfg.Expanded = c.expanded }, nil)
		require.NoError(t, err)
		refs := tests[0].(*ConsoleTest).ArtifactRefs()
		var ids []string
		for _, r := range refs {
			ids = append(ids, r.ID)
		}
		assert.Equal(t, c.want, ids)
		assert.Equal(t, 9, refs[0].Loc.Line)
		assert.Equal(t, 3, refs[1].Loc.Line)
	}
}

type testUpdater struct {
	passed   []bool
	complete bool
	errored  bool
}

func (u *testUpdater) Update(string)          {}
func (u *testUpdater) Complete(passed []bool) { u.complete = true; u.passed = passed }
func (u *testUpdater) Passed()                {}
func (u *testUpdater) Skip()                  {}
func (u *testUpdater) Fail()                  {}
func (u *testUpdater) Error()                 { u.errored = true }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestConsoleTestRunPasses(t *testing.T) {
	dir := t.TempDir()
	node := newConsoleNode("vm1 login:", "vm1 login: ubuntu")
	options := map[string]interface{}{"poll_interval": 0.001, "actions": []interface{}{
		map[string]interface{}{"wait_for_text": "login:", "timeout": 300},
		map[string]interface{}{"type": "ubuntu"},
		map[string]interface{}{"assert_text": "ubuntu"},
		map[string]interface{}{"screenshot": "login-screen"},
	}}
	tests, err := buildConsoleTests(t, node, options, nil, artifacts.NewDirStore(dir))
	require.NoError(t, err)

	u := &testUpdater{}
	results, err := tests[0].Run(u)
	require.NoError(t, err)
	assert.Equal(t, []string{`01 wait for text "login:"`, `03 assert text "ubuntu"`}, sortedKeys(results))
	for _, r := range results {
		assert.True(t, r.Passed)
	}
	assert.True(t, u.complete)
	assert.Equal(t, []bool{true, true}, u.passed)
	_, err = os.Stat(filepath.Join(dir, "login-screen.png"))
	assert.NoError(t, err)
	_, err = os.Stat(filepath.Join(dir, "login-prompt-failure.png"))
	assert.True(t, os.IsNotExist(err), "no failure screenshot on success")
}

func TestConsoleTestCheckFailureSavesScreenshot(t *testing.T) {
	dir := t.TempDir()
	node := newConsoleNode("grub>")
	options := map[string]interface{}{"poll_interval": 0.001, "actions": []interface{}{
		map[string]interface{}{"wait_for_text": "login:", "timeout": 0.02},
		map[string]interface{}{"type": "never typed"},
	}}
	tests, err := buildConsoleTests(t, node, options, func(c *config.TestConfig) { c.Expanded = true }, artifacts.NewDirStore(dir))
	require.NoError(t, err)

	u := &testUpdater{}
	results, err := tests[0].Run(u)
	require.NoError(t, err, "a failed check is a failure, not an error")
	r := results[`01 wait for text "login:"`]
	require.NotNil(t, r)
	assert.False(t, r.Passed)
	details := r.Details.(string)
	assert.Contains(t, details, "last screen (vt1):\ngrub>")
	assert.Contains(t, details, "failure screenshot: "+filepath.Join(dir, "login-prompt-failure-vm1.png"))
	assert.Equal(t, 0, node.session.typed, "nothing typed after the failure")
	assert.Equal(t, []bool{false}, u.passed)
}

func TestConsoleTestActionErrorIsTestError(t *testing.T) {
	node := newConsoleNode("vm1 login:")
	node.session.sendErr = errors.New("qmp gone")
	options := map[string]interface{}{"actions": []interface{}{
		map[string]interface{}{"assert_text": "login:"},
		map[string]interface{}{"keys": []interface{}{"ret"}},
	}}
	tests, err := buildConsoleTests(t, node, options, nil, nil)
	require.NoError(t, err)

	u := &testUpdater{}
	results, err := tests[0].Run(u)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "action 2 (keys ret): qmp gone")
	assert.Contains(t, err.Error(), "screen (vt1):\nvm1 login:")
	assert.True(t, u.errored)
	assert.True(t, results[`01 assert text "login:"`].Passed, "checks that ran are still reported")
	assert.Equal(t, 0, node.session.shots, "no store, no failure screenshot")
}

func TestConsoleTestFailureScreenshotBestEffort(t *testing.T) {
	node := newConsoleNode("nope")
	node.session.shotErr = errors.New("screendump failed")
	options := map[string]interface{}{"actions": []interface{}{map[string]interface{}{"assert_text": "login:"}}}
	tests, err := buildConsoleTests(t, node, options, nil, artifacts.NewDirStore(t.TempDir()))
	require.NoError(t, err)
	results, err := tests[0].Run(&testUpdater{})
	require.NoError(t, err)
	assert.Contains(t, results[`01 assert text "login:"`].Details, "failure screenshot not saved: screendump failed")
}

func TestConsoleTestSensitiveNeverShown(t *testing.T) {
	node := newConsoleNode("Password:")
	node.session.sendErr = errors.New("send-key failed for hunter2")
	options := map[string]interface{}{"actions": []interface{}{
		map[string]interface{}{"type": "hunter2", "sensitive": true},
	}}
	tests, err := buildConsoleTests(t, node, options, nil, nil)
	require.NoError(t, err)
	_, err = tests[0].Run(&testUpdater{})
	require.Error(t, err)
	assert.False(t, strings.Contains(err.Error(), "hunter2"), "leaked: %v", err)
	assert.Contains(t, err.Error(), "type (sensitive)")
}

func TestConsoleTestSetupAndTeardownCommands(t *testing.T) {
	node := newConsoleNode("ok")
	node.SetResponse("prep", 0, "", "")
	node.SetResponse("clean", 0, "", "")
	options := map[string]interface{}{"actions": []interface{}{map[string]interface{}{"assert_text": "ok"}}}
	tests, err := buildConsoleTests(t, node, options, func(c *config.TestConfig) {
		c.Setup = []string{"prep"}
		c.Teardown = []string{"clean"}
	}, nil)
	require.NoError(t, err)
	_, err = tests[0].Run(&testUpdater{})
	require.NoError(t, err)
}

// A sensitive value the guest echoes must not reach any message, result
// detail or failure screenshot.
func TestConsoleTestSensitiveEchoRedacted(t *testing.T) {
	const secret = "hunter2"
	typeSecret := map[string]interface{}{"type": secret + "\n", "sensitive": true}
	echoed := "vm1 login: ubuntu\nPassword: " + secret + "\n\n\n"
	tests := []struct {
		name string
		// screens are the reads in order; the last repeats
		screens      []string
		failFromRead int
		sendErrAfter bool
		then         map[string]interface{}
		wantErr      bool
		wantShot     bool
		wantNote     string
		wantText     string
	}{
		{
			name:     "wait times out on the echo",
			screens:  []string{echoed},
			then:     map[string]interface{}{"wait_for_text": "Welcome", "timeout": 0.02},
			wantNote: "failure screenshot skipped: screen may show a sensitive value",
			wantText: "Password: [REDACTED]",
		},
		{
			name:     "assert fails on the echo",
			screens:  []string{echoed},
			then:     map[string]interface{}{"assert_text": "Welcome"},
			wantNote: "failure screenshot skipped: screen may show a sensitive value",
			wantText: "Password: [REDACTED]",
		},
		{
			name:         "action error with the echo on screen",
			screens:      []string{echoed},
			sendErrAfter: true,
			then:         map[string]interface{}{"keys": []interface{}{"ret"}},
			wantErr:      true,
			wantNote:     "failure screenshot skipped: screen may show a sensitive value",
			wantText:     "screen (vt1):\nvm1 login: ubuntu\nPassword: [REDACTED]",
		},
		{
			name:     "echo gone by the failure read: screenshot taken",
			screens:  []string{"Password: " + secret, "Login incorrect"},
			then:     map[string]interface{}{"assert_text": "Welcome"},
			wantShot: true,
			wantNote: "failure screenshot: ",
			wantText: "Password: [REDACTED]",
		},
		{
			name:         "screen unreadable at the failure: screenshot skipped",
			screens:      []string{echoed},
			failFromRead: 2,
			then:         map[string]interface{}{"assert_text": "Welcome"},
			wantNote:     "failure screenshot skipped: screen may show a sensitive value",
			wantText:     "Password: [REDACTED]",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := newConsoleNode(tt.screens...)
			node.session.failFromRead = tt.failFromRead
			if tt.sendErrAfter {
				node.session.sendErrAfter = 1
			}
			options := map[string]interface{}{"poll_interval": 0.001, "actions": []interface{}{typeSecret, tt.then}}
			store := artifacts.NewDirStore(t.TempDir())
			tests, err := buildConsoleTests(t, node, options, nil, store)
			require.NoError(t, err)

			results, err := tests[0].Run(&testUpdater{})
			var text string
			if tt.wantErr {
				require.Error(t, err)
				text = err.Error()
			} else {
				require.NoError(t, err)
				for _, r := range results {
					if !r.Passed {
						text = r.Details.(string)
					}
				}
			}
			assert.Contains(t, text, tt.wantText)
			assert.Contains(t, text, tt.wantNote)
			assert.NotContains(t, text, secret)

			// What the JSON and JUnit formatters serialize
			blob, jerr := json.Marshal(results)
			require.NoError(t, jerr)
			assert.NotContains(t, string(blob), secret)

			if tt.wantShot {
				assert.Equal(t, 1, node.session.shots)
			} else {
				assert.Equal(t, 0, node.session.shots, "no failure screenshot may be taken")
			}
		})
	}
}
