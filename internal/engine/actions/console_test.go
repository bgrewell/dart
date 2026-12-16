package actions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/console"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/procedure"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeQMP records key events as QEMU's input-send-event would get them:
// "+a" for a press, "-a" for a release.
type fakeQMP struct {
	mu     sync.Mutex
	events []string
	err    error
}

func (q *fakeQMP) KeyEvents(_ context.Context, qcodes []string, down bool) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return q.err
	}
	sign := "-"
	if down {
		sign = "+"
	}
	q.events = append(q.events, sign+strings.Join(qcodes, sign))
	return nil
}

func (q *fakeQMP) log() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]string(nil), q.events...)
}

// fakeScreen is a guest's screen: each read shows the next of its texts,
// then the last again.
type fakeScreen struct {
	mu    sync.Mutex
	texts []string
	// hang, when set, is a read that hangs until its context ends, as
	// a guest that stops answering does.
	hang   int
	reads  int
	err    error
	vts    []int
	shot   []byte
	closed int
}

// vcsa encodes rows as /dev/vcsa shows them, so reads go through the real
// parser.
func vcsa(cols int, rows ...string) []byte {
	b := []byte{byte(len(rows)), byte(cols), 0, 0}
	for _, r := range rows {
		line := r + strings.Repeat(" ", cols-len(r))
		for i := 0; i < cols; i++ {
			b = append(b, line[i], 0x07)
		}
	}
	return b
}

func (s *fakeScreen) read(ctx context.Context, vt int) (console.Screen, error) {
	s.mu.Lock()
	if s.hang > 0 && s.reads+1 == s.hang {
		s.reads++
		s.mu.Unlock()
		<-ctx.Done()
		return console.Screen{}, ctx.Err()
	}
	defer s.mu.Unlock()
	s.vts = append(s.vts, vt)
	if s.err != nil {
		return console.Screen{}, s.err
	}
	i := min(s.reads, len(s.texts)-1)
	s.reads++
	return console.ParseVCSA(vcsa(40, strings.Split(s.texts[i], "\n")...))
}

// fakeConsole is a node's console session: keys go to a fake QMP, the
// screen comes from a fake screen.
type fakeConsole struct {
	qmp    *fakeQMP
	screen *fakeScreen
}

func (c *fakeConsole) SendChords(ctx context.Context, chords [][]string, keyDelay, hold time.Duration) error {
	return console.SendChords(ctx, c.qmp, chords, keyDelay, hold)
}

func (c *fakeConsole) ReadScreen(ctx context.Context, vt int) (console.Screen, error) {
	return c.screen.read(ctx, vt)
}

func (c *fakeConsole) Screenshot(context.Context) ([]byte, error) {
	if c.screen.shot == nil {
		return nil, errors.New("no display")
	}
	return c.screen.shot, nil
}

func (c *fakeConsole) Close() error {
	c.screen.mu.Lock()
	defer c.screen.mu.Unlock()
	c.screen.closed++
	return nil
}

// fakeConsoleNode is an lxd-vm node with its console on, or off.
type fakeConsoleNode struct {
	fakeNode
	off      bool
	qmp      fakeQMP
	screen   fakeScreen
	opened   int
	redactor console.Redactor
}

func (n *fakeConsoleNode) ConsoleEnabled() bool { return !n.off }

func (n *fakeConsoleNode) OpenConsole() (ifaces.ConsoleSession, error) {
	n.opened++
	return &fakeConsole{qmp: &n.qmp, screen: &n.screen}, nil
}

func (n *fakeConsoleNode) ConsoleRedactor() *console.Redactor { return &n.redactor }

// evidence keeps a step's evidence.
type evidence struct {
	mu    sync.Mutex
	files map[string]string
}

func (e *evidence) AddEvidence(path string, data []byte, kind string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.files[path] = kind + ":" + string(data)
	return path, nil
}

// consoleRun runs src against nodes, with the secret pw, and returns the
// result and its evidence, keyed by path.
func consoleRun(t *testing.T, nodes map[string]ifaces.Node, src string) (*engine.RunResult, map[string]string) {
	t.Helper()
	reg := registry(t, Options{Nodes: nodes, Environment: "lab", ConsoleHost: func(string) error { return nil }})
	doc, issues := procedure.Parse("p.yaml", []byte(src))
	require.Empty(t, issues)
	plan, issues := engine.Compile(doc, reg)
	require.Empty(t, issues)
	redactor := &engine.Redactor{}
	r := &engine.Resolver{Secrets: &engine.Secrets{File: map[string]string{"pw": "hunter2"}}, Redactor: redactor}
	require.NoError(t, engine.Preflight(doc.Procedure, reg, r))
	ev := &evidence{files: map[string]string{}}
	res := engine.NewExecutor(r, redactor, engine.WithEvidence(func(string) engine.EvidenceSink { return ev })).Run(context.Background(), plan)
	return res, ev.files
}

const consoleHead = `version: 1
kind: procedure
id: p
title: P
sessions:
  vm:
    type: console
    node: vm1
`

// A console session opens once, on first use, and drives the node's
// console: console.type types text as a US keyboard does, console.press
// presses keys and chords, and console.text waits for the screen. A
// secret's text is never recorded, and is cleared from the screen text
// DART reports.
func TestConsoleRun(t *testing.T) {
	node := &fakeConsoleNode{screen: fakeScreen{texts: []string{
		"booting", "booting", "vm1 login:", "vm1 login: root\nPassword:", "root@vm1:~# hunter2",
	}}}
	res, files := consoleRun(t, map[string]ifaces.Node{"vm1": node}, consoleHead+`steps:
  - id: wait
    title: Wake the console and wait for the login prompt
    action: { type: console.press, session: vm, keys: ret }
    assert:
      - { type: console.text, contains: "login:", timeout: 10s }
  - id: user
    title: Log in
    action: { type: console.type, session: vm, text: "Root\n" }
  - id: password
    title: Type the password
    action: { type: console.type, session: vm, text: "{{secret.pw}}\n" }
    assert:
      - { type: console.text, matches: "(?m)^root@vm1:~# " }
  - id: keys
    title: Press keys
    action: { type: console.press, session: vm, keys: [ctrl-c, alt-f2] }
`)
	require.Equal(t, engine.RunPassed, res.Status, "%+v", res.Error)
	assert.Equal(t, 1, node.opened, "one session for the run")
	assert.Equal(t, 1, node.screen.closed, "closed when the run ends")
	assert.Equal(t, []string{
		"+ret", "-ret",
		"+shift+r", "-r-shift", "+o", "-o", "+o", "-o", "+t", "-t", "+ret", "-ret",
		"+h", "-h", "+u", "-u", "+n", "-n", "+t", "-t", "+e", "-e", "+r", "-r", "+2", "-2", "+ret", "-ret",
		"+ctrl+c", "-c-ctrl", "+alt+f2", "-f2-alt",
	}, node.qmp.log())

	obs := func(i int) *engine.ConsoleRecord { return res.Steps[i].Action.Observation.Console }
	assert.Equal(t, []string{"ret"}, obs(0).Keys)
	assert.Equal(t, "Root\n", obs(1).Text)
	assert.Equal(t, "vm1", obs(1).Node)
	assert.Equal(t, "", obs(2).Text, "a secret's text is not recorded")
	assert.True(t, obs(2).Secret)
	assert.Equal(t, []string{"ctrl-c", "alt-f2"}, obs(3).Keys)
	assert.True(t, node.redactor.Contains("hunter2"), "the node's console redactor knows the secret")
	assert.Empty(t, files, "no evidence from steps that passed")
	for _, vt := range node.screen.vts {
		assert.Equal(t, DefaultConsoleVT, vt)
	}
}

// A console.text that never sees its text fails once its timeout ends,
// with the last screen, and the failed step leaves the screen's text,
// both cleared of the secrets typed on the console.
func TestConsoleTextFailsWithScreenEvidence(t *testing.T) {
	node := &fakeConsoleNode{screen: fakeScreen{texts: []string{"Password: hunter2\nLogin incorrect"}}}
	start := time.Now()
	res, files := consoleRun(t, map[string]ifaces.Node{"vm1": node}, consoleHead+`    vt: 2
steps:
  - id: password
    title: Type the password
    action: { type: console.type, session: vm, text: "{{secret.pw}}\n" }
    assert:
      - { type: console.text, contains: "$ ", timeout: 1s }
`)
	assert.Less(t, time.Since(start), 5*time.Second, "bounded by its timeout")
	require.Equal(t, engine.RunFailed, res.Status)
	a := res.Steps[0].Assertions[0]
	assert.Equal(t, engine.StepFailed, a.Status)
	assert.Equal(t, `screen containing "$ "`, a.Expected)
	assert.Equal(t, "screen (vt2):\nPassword: [REDACTED]\nLogin incorrect", a.Actual)
	assert.Equal(t, "still so after 1s", a.Message)
	assert.Equal(t, map[string]string{"console/password-failure.txt": "screen:Password: [REDACTED]\nLogin incorrect\n"}, files)
	require.Len(t, res.Steps[0].Evidence, 1)
	assert.Equal(t, engine.StepEvidence{Kind: engine.EvidenceScreen, Name: "failure", Path: "console/password-failure.txt", Session: "vm"}, res.Steps[0].Evidence[0])
	assert.GreaterOrEqual(t, node.screen.reads, 2, "it polled")
	for _, vt := range node.screen.vts {
		assert.Equal(t, 2, vt)
	}
}

// At a decision point console.text looks once a round, and the decision
// polls; it opens the session when no step has, as reading a screen
// changes nothing.
func TestConsoleTextDecides(t *testing.T) {
	node := &fakeConsoleNode{screen: fakeScreen{texts: []string{"Installing", "Installing", "Installing", "Disk full"}}}
	res, _ := consoleRun(t, map[string]ifaces.Node{"vm1": node, "local": &fakeNode{}}, consoleHead+`outcomes:
  done: { default: true }
  disk-full:
    assert: [{ type: console.text, session: vm, contains: "Disk full" }]
steps:
  - id: install
    title: Wait for the installer
    action: { type: cli.exec, command: "true" }
    decide: { outcomes: [disk-full], timeout: 20s }
    assert:
      - { type: console.text, session: vm, contains: "Installed" }
`)
	assert.Equal(t, "disk-full", res.Outcome)
	require.NotNil(t, res.Steps[0].Decision)
	assert.GreaterOrEqual(t, len(res.Steps[0].Decision.Rounds), 2)
	assert.Equal(t, 1, node.opened)
}

// A capture.screenshot of a console step is of its session's display;
// a failed step's evidence is the screen's text alone.
func TestConsoleScreenshot(t *testing.T) {
	node := &fakeConsoleNode{screen: fakeScreen{texts: []string{"login:"}, shot: []byte("PNG")}}
	res, files := consoleRun(t, map[string]ifaces.Node{"vm1": node}, consoleHead+`steps:
  - id: wake
    title: Wake
    action: { type: console.press, session: vm, keys: ret }
    capture: { screenshot: login }
  - id: named
    title: Named
    action: { type: console.press, session: vm, keys: ret }
    capture: { screenshot: { name: again, session: vm } }
`)
	require.Equal(t, engine.RunPassed, res.Status, res.Error)
	assert.Equal(t, map[string]string{
		"screenshots/wake-login.png":  "screenshot:PNG",
		"screenshots/named-again.png": "screenshot:PNG",
	}, files)
	assert.Equal(t, "vm", res.Steps[0].Evidence[0].Session)

	node = &fakeConsoleNode{screen: fakeScreen{texts: []string{"x"}}}
	res, _ = consoleRun(t, map[string]ifaces.Node{"vm1": node}, consoleHead+`steps:
  - id: wake
    title: Wake
    action: { type: console.press, session: vm, keys: ret }
    capture: { screenshot: { name: login, full_page: true } }
`)
	assert.Equal(t, engine.RunError, res.Status)
	assert.Contains(t, res.Steps[0].Error, "full_page and target are for browser pages")
}

// A failure to type a secret withholds the error's details, which could
// quote it; a console that cannot be reached fails the step.
func TestConsoleTypeErrors(t *testing.T) {
	node := &fakeConsoleNode{screen: fakeScreen{texts: []string{""}}}
	node.qmp.err = errors.New("QEMU said: bad key hunter2")
	res, _ := consoleRun(t, map[string]ifaces.Node{"vm1": node}, consoleHead+`steps:
  - id: password
    title: Type the password
    action: { type: console.type, session: vm, text: "{{secret.pw}}" }
`)
	require.Equal(t, engine.RunError, res.Status)
	assert.Equal(t, "console.type: typing the secret failed (details withheld)", res.Steps[0].Error)

	res, _ = consoleRun(t, map[string]ifaces.Node{"vm1": node}, consoleHead+`steps:
  - id: user
    title: Type the user
    action: { type: console.type, session: vm, text: root }
`)
	assert.Contains(t, res.Steps[0].Error, "QEMU said: bad key")

	off := &fakeConsoleNode{off: true}
	res, _ = consoleRun(t, map[string]ifaces.Node{"vm1": off}, consoleHead+`steps:
  - id: user
    title: Type the user
    action: { type: console.type, session: vm, text: root }
`)
	assert.Contains(t, res.Steps[0].Error, "node vm1 does not have its console turned on: add console: {qmp: true} to its options")

	res, _ = consoleRun(t, map[string]ifaces.Node{"vm1": &fakeNode{}}, consoleHead+`steps:
  - id: user
    title: Type the user
    action: { type: console.type, session: vm, text: root }
`)
	assert.Contains(t, res.Steps[0].Error, "node vm1 cannot host a console session")
}

// A guest that stops answering cannot hold console.text past its
// timeout, and a read the timeout cuts short is not reported as the
// reason it failed: the screen it read before is.
func TestConsoleTextHangingRead(t *testing.T) {
	node := &fakeConsoleNode{screen: fakeScreen{texts: []string{"vm login:"}, hang: 2}}
	start := time.Now()
	res, _ := consoleRun(t, map[string]ifaces.Node{"vm1": node}, consoleHead+`steps:
  - id: wake
    title: Wake
    action: { type: console.press, session: vm, keys: ret }
    assert: [{ type: console.text, contains: "Password:", timeout: 2s }]
`)
	assert.Less(t, time.Since(start), 4*time.Second)
	a := res.Steps[0].Assertions[0]
	assert.Equal(t, 3, node.screen.reads, "one read, one cut short, and the failure's evidence")
	assert.Equal(t, engine.StepFailed, a.Status)
	assert.Equal(t, "screen (vt1):\nvm login:", a.Actual)
	assert.Equal(t, "still so after 2s", a.Message)
}

// A guest that cannot be read leaves console.text failing with why; a
// step that fails so still tries to leave its evidence.
func TestConsoleTextUnreadable(t *testing.T) {
	node := &fakeConsoleNode{screen: fakeScreen{err: errors.New("lxc exec: instance is not running")}}
	res, files := consoleRun(t, map[string]ifaces.Node{"vm1": node}, consoleHead+`steps:
  - id: wake
    title: Wake
    action: { type: console.press, session: vm, keys: ret }
    assert: [{ type: console.text, contains: "login:", timeout: 1s }]
`)
	a := res.Steps[0].Assertions[0]
	assert.Equal(t, engine.StepFailed, a.Status)
	assert.Equal(t, "the screen could not be read", a.Actual)
	assert.Equal(t, "reading vt1: lxc exec: instance is not running", a.Message)
	assert.Empty(t, files)
}

// Pre-flight resolves a console session's references, and refuses a node
// the environment does not define, or one that cannot host a console.
func TestConsolePreflight(t *testing.T) {
	src := func(node string) string {
		return strings.Replace(consoleHead, "node: vm1", "node: "+node, 1) + `steps:
  - { id: a, title: A, action: { type: console.press, session: vm, keys: ret } }
`
	}
	host := func(node string) error {
		if node == "web" {
			return errors.New("node web is of type docker, which cannot host a console session")
		}
		return nil
	}
	nodes := map[string]ifaces.Node{"vm1": nil, "web": nil}
	tests := []struct {
		name, node string
		host       func(string) error
		inputs     map[string]any
		want       string
	}{
		{name: "a console node", node: "vm1", host: host},
		{name: "a reference to one", node: "'{{input.vm}}'", host: host, inputs: map[string]any{"vm": "vm1"}},
		{name: "a node that cannot", node: "web", host: host, want: `session "vm": node web is of type docker, which cannot host a console session`},
		{name: "an undefined node", node: "db", host: host, want: `session "vm": node db is not defined in environment lab (its nodes are vm1, web)`},
		{name: "an unresolved reference", node: "'{{os.DART_NO_SUCH_VAR}}'", host: host, want: "DART_NO_SUCH_VAR"},
		{name: "no environment", node: "vm1", want: `session "vm": node vm1 cannot host a console session: it needs an lxd-vm node with console: {qmp: true}, from the run's environment (--env)`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := registry(t, Options{Nodes: nodes, Environment: "lab", ConsoleHost: tt.host})
			doc, issues := procedure.Parse("p.yaml", []byte(src(tt.node)))
			require.Empty(t, issues)
			r := &engine.Resolver{Inputs: tt.inputs, LookupOS: func(string) (string, bool) { return "", false }}
			err := engine.Preflight(doc.Procedure, reg, r)
			if tt.want == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

// dart validate checks console sessions, actions and assertions as it
// checks the browser's.
func TestConsoleValidate(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{name: "valid", src: consoleHead + `    vt: 2
    key_delay: 20ms
    hold: 30ms
steps:
  - id: a
    title: A
    action: { type: console.type, session: vm, text: "root\n" }
    assert: [{ type: console.text, matches: "^x" }]
    capture: { screenshot: { name: a, session: vm } }
`},
		{name: "no node", src: strings.Replace(consoleHead, "    node: vm1\n", "", 1) + `steps:
  - { id: a, title: A, action: { type: console.press, session: vm, keys: ret } }
`, want: []string{`session "vm" (console): missing parameter node (string)`}},
		{name: "bad session parameters", src: consoleHead + `    vt: 64
    hold: 1s
    key_delay: 6s
steps:
  - { id: a, title: A, action: { type: console.press, session: vm, keys: ret } }
`, want: []string{
			`session "vm" (console): vt must be between 1 and 63 (got 64)`,
			`session "vm" (console): hold must be between 10ms and 200ms (got 1s)`,
			`session "vm" (console): key_delay must be at most 5s (got 6s)`,
		}},
		{name: "bad keys and text", src: consoleHead + `steps:
  - { id: a, title: A, action: { type: console.press, session: vm, keys: [ret, hyper-x] } }
  - { id: b, title: B, action: { type: console.type, session: vm, text: "café" } }
  - { id: c, title: C, action: { type: console.press, session: vm, keys: 3 } }
`, want: []string{`key "hyper-x"`, `cannot type`, "keys must be a key or a list of keys"}},
		{name: "no session", src: consoleHead + `steps:
  - { id: a, title: A, action: { type: console.press, keys: ret } }
`, want: []string{`action console.press: missing parameter session (string)`}},
		{name: "an undeclared session", src: consoleHead + `steps:
  - { id: a, title: A, action: { type: console.press, session: vmx, keys: ret } }
`, want: []string{`step "a" uses session "vmx", which the procedure does not declare under sessions: (it can name vm)`}},
		{name: "no sessions declared", src: "version: 1\nkind: procedure\nid: p\ntitle: P\n" + `steps:
  - { id: a, title: A, action: { type: console.press, session: vm, keys: ret } }
`, want: []string{`step "a" uses session "vm", which the procedure does not declare under sessions: (it declares none)`}},
		{name: "a screenshot of an undeclared console session", src: consoleHead + `steps:
  - id: a
    title: A
    action: { type: console.press, session: vm, keys: ret }
    capture: { screenshot: { name: a, session: vmx } }
`, want: []string{`capture.screenshot of step "a" uses session "vmx", which the procedure does not declare under sessions: (it can name browser, vm)`}},
		{name: "a browser session", src: consoleHead + `steps:
  - { id: a, title: A, action: { type: console.press, session: browser, keys: ret } }
`, want: []string{`action console.press runs in a console session, but session "browser" is of type browser`}},
		{name: "bad assertion", src: consoleHead + `steps:
  - id: a
    title: A
    action: { type: console.press, session: vm, keys: ret }
    assert: [{ type: console.text, matches: "(" }, { type: console.text, session: vm }]
`, want: []string{"matches is not a valid regular expression", "give exactly one of contains, matches"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "p.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tt.src), 0o644))
			_, issues := procedure.Check([]string{path}, procedure.WithCatalog(registry(t, Options{})))
			var errs []string
			for _, i := range issues {
				if i.Severity == procedure.SeverityError {
					errs = append(errs, i.Message)
				}
			}
			if len(tt.want) == 0 {
				assert.Empty(t, errs)
				return
			}
			all := strings.Join(errs, "\n")
			for _, w := range tt.want {
				assert.Contains(t, all, w)
			}
			assert.Len(t, errs, len(tt.want), all)
		})
	}
}

func TestConsoleKeys(t *testing.T) {
	specs, chords, err := consoleKeys([]any{"ret", "ctrl-alt-delete"}, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"ret", "ctrl-alt-delete"}, specs)
	assert.Equal(t, [][]string{{"ret"}, {"ctrl", "alt", "delete"}}, chords)

	_, chords, err = consoleKeys([]any{"{{input.k}}", "f2"}, true)
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"f2"}}, chords, "a reference is left for the run")

	for _, bad := range []any{[]any{}, []any{1}, 7, nil} {
		_, _, err := consoleKeys(bad, false)
		assert.Error(t, err, fmt.Sprint(bad))
	}
}

// Ensure the fake helpers are what they claim to be.
var (
	_ ifaces.ConsoleCapable  = (*fakeConsoleNode)(nil)
	_ console.KeyEventSender = (*fakeQMP)(nil)
)
