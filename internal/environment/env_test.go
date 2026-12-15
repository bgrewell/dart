package environment

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/internal/procedure"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// inspectNode is a fake node with network facts and a closed flag.
type inspectNode struct {
	fakeNode
	facts    map[string]string
	closed   bool
	closeErr error
}

func (n *inspectNode) NetworkFacts() (map[string]string, error) { return n.facts, nil }
func (n *inspectNode) Close() error                             { n.closed = true; return n.closeErr }
func (n *inspectNode) Execute(cmd string, _ ...execution.ExecutionOption) (*execution.ExecutionResult, error) {
	n.j.add("exec %s %s", n.name, cmd)
	return &execution.ExecutionResult{ExitCode: 0, Stdout: strings.NewReader("v1\n")}, nil
}

// hookPlatform calls after once it is set up.
type hookPlatform struct {
	*ownerPlatform
	after func()
}

func (p *hookPlatform) Setup() error {
	err := p.ownerPlatform.Setup()
	p.after()
	return err
}

// fixture is an environment of two nodes, app (with a fact command) and
// db, on an LXD-like platform, built by a fake builder.
type fixture struct {
	j        *journal
	app, db  *inspectNode
	platform *ownerPlatform
	buildErr error
	builds   int
}

func newFixture() *fixture {
	j := &journal{}
	return &fixture{
		j:        j,
		app:      &inspectNode{fakeNode: fakeNode{name: "app", j: j}, facts: map[string]string{"ipv4": "10.0.0.2", "ipv4.eth0": "10.0.0.2"}},
		db:       &inspectNode{fakeNode: fakeNode{name: "db", j: j}},
		platform: &ownerPlatform{fakePlatform{name: "lxd", j: j, configured: true, created: []string{"project p"}}},
	}
}

func (f *fixture) cfg() *config.Configuration {
	return &config.Configuration{Nodes: []*config.NodeConfig{
		{Name: "app", Type: "lxd", Facts: map[string]string{"version": "cat /version"}},
		{Name: "db", Type: "lxd"},
	}}
}

func (f *fixture) build(*config.Configuration) (map[string]ifaces.Node, []ifaces.PlatformManager, error) {
	f.builds++
	if f.buildErr != nil {
		return nil, nil, f.buildErr
	}
	return map[string]ifaces.Node{"app": f.app, "db": f.db}, []ifaces.PlatformManager{f.platform}, nil
}

func TestEnvLifecycle(t *testing.T) {
	f := newFixture()
	local := &fakeNode{name: "local", j: f.j}
	e := NewEnv("lab", f.cfg(), WithBuilder(f.build), WithLocal(local))
	assert.Equal(t, "lab", e.ID())
	assert.Equal(t, "created", e.CleanupMode())
	assert.True(t, e.HasNode("app"))
	assert.False(t, e.HasNode("local"), "the implicit local node is a target, not the environment's")

	// Before setup: every target is known, and only local can run
	targets := e.Targets()
	assert.Equal(t, []string{"app", "db", "local"}, sortedKeys(targets))
	assert.Nil(t, targets["app"])
	assert.Same(t, ifaces.Node(local), targets["local"])
	_, err := e.NodeFact("app", "ipv4")
	assert.EqualError(t, err, "the environment is not set up")

	st, err := e.Setup(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []engine.EnvironmentItem{
		{Kind: "platform", Name: "lxd", Action: "setup", Status: engine.EnvPassed},
		{Kind: "node", Name: "app", Action: "setup", Status: engine.EnvPassed},
		{Kind: "node", Name: "db", Action: "setup", Status: engine.EnvPassed},
	}, st.Items)
	assert.Same(t, ifaces.Node(f.app), targets["app"], "the targets map fills in as the environment is set up")

	v, err := e.NodeFact("app", "ipv4")
	require.NoError(t, err)
	assert.Equal(t, "10.0.0.2", v)
	v, err = e.NodeFact("app", "version")
	require.NoError(t, err)
	assert.Equal(t, "v1", v, "configured facts are gathered as legacy gathers them")
	_, err = e.NodeFact("app", "mac")
	assert.EqualError(t, err, "node app has no fact mac (its facts are ipv4, ipv4.eth0, version)")
	_, err = e.NodeFact("db", "ipv4")
	assert.EqualError(t, err, "node db has no fact ipv4 (it has none)")
	_, err = e.NodeFact("nope", "ipv4")
	assert.EqualError(t, err, "the environment has no node nope")
	assert.Equal(t, []NodeInfo{
		{Name: "app", Type: "lxd", Facts: map[string]string{"ipv4": "10.0.0.2", "ipv4.eth0": "10.0.0.2", "version": "v1"}},
		{Name: "db", Type: "lxd"},
	}, e.Nodes())

	f.j.lines = nil
	st, err = e.Cleanup()
	require.NoError(t, err)
	assert.Equal(t, []string{"teardown app", "teardown db", "teardown lxd"}, only(f.j, "teardown"))
	assert.Equal(t, []engine.EnvironmentItem{
		{Kind: "node", Name: "app", Action: "teardown", Status: engine.EnvPassed},
		{Kind: "node", Name: "db", Action: "teardown", Status: engine.EnvPassed},
		{Kind: "platform", Name: "lxd", Action: "teardown", Status: engine.EnvPassed},
	}, st.Items)
	assert.True(t, f.app.closed && f.db.closed)
	_, err = e.NodeFact("app", "ipv4")
	assert.EqualError(t, err, "the environment is not set up", "facts end with the environment")

	// A second cleanup does nothing
	f.j.lines = nil
	_, err = e.Cleanup()
	require.NoError(t, err)
	assert.Empty(t, f.j.lines)
}

func TestEnvSetupFailures(t *testing.T) {
	boom := errors.New("boom")
	t.Run("construction", func(t *testing.T) {
		f := newFixture()
		f.buildErr = errors.New("lxd: cannot connect")
		e := NewEnv("lab", f.cfg(), WithBuilder(f.build))
		_, err := e.Setup(context.Background())
		assert.EqualError(t, err, "lxd: cannot connect")
		st, err := e.Cleanup()
		require.NoError(t, err)
		assert.Empty(t, st.Items, "nothing was created")
	})
	t.Run("a node", func(t *testing.T) {
		f := newFixture()
		f.db.setupErr = boom
		e := NewEnv("lab", f.cfg(), WithBuilder(f.build))
		st, err := e.Setup(context.Background())
		assert.ErrorIs(t, err, boom)
		assert.Equal(t, engine.EnvError, st.Items[2].Status)
		f.j.lines = nil
		_, err = e.Cleanup()
		require.NoError(t, err)
		assert.Equal(t, []string{"teardown app", "teardown db", "teardown lxd"}, only(f.j, "teardown"), "a node that failed part-way is removed too")
	})
	t.Run("canceled between nodes", func(t *testing.T) {
		f := newFixture()
		ctx, cancel := context.WithCancel(context.Background())
		hooked := &hookPlatform{ownerPlatform: f.platform, after: cancel}
		build := func(*config.Configuration) (map[string]ifaces.Node, []ifaces.PlatformManager, error) {
			return map[string]ifaces.Node{"app": f.app, "db": f.db}, []ifaces.PlatformManager{hooked}, nil
		}
		e := NewEnv("lab", f.cfg(), WithBuilder(build))
		_, err := e.Setup(ctx)
		assert.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, []string{"setup lxd"}, only(f.j, "setup"), "no node is set up once canceled")
		f.j.lines = nil
		_, err = e.Cleanup()
		require.NoError(t, err)
		assert.Equal(t, []string{"teardown lxd"}, only(f.j, "teardown"), "what was set up is cleaned up")
	})
	t.Run("canceled before", func(t *testing.T) {
		f := newFixture()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := NewEnv("lab", f.cfg(), WithBuilder(f.build)).Setup(ctx)
		assert.ErrorIs(t, err, context.Canceled)
		assert.Zero(t, f.builds)
	})
}

func TestEnvCleanupModesAndFailures(t *testing.T) {
	f := newFixture()
	e := NewEnv("lab", f.cfg(), WithBuilder(f.build), WithCleanupMode(CleanupNone))
	_, err := e.Setup(context.Background())
	require.NoError(t, err)
	f.j.lines = nil
	st, err := e.Cleanup()
	require.NoError(t, err)
	assert.Empty(t, only(f.j, "teardown"))
	assert.Equal(t, []engine.EnvironmentItem{
		{Kind: "node", Name: "app", Action: "keep", Status: engine.EnvKept},
		{Kind: "node", Name: "db", Action: "keep", Status: engine.EnvKept},
		{Kind: "platform", Name: "lxd project p", Action: "keep", Status: engine.EnvKept},
	}, st.Items)

	f = newFixture()
	f.app.downErr = errors.New("busy")
	f.db.closeErr = errors.New("gone")
	e = NewEnv("lab", f.cfg(), WithBuilder(f.build))
	_, err = e.Setup(context.Background())
	require.NoError(t, err)
	st, err = e.Cleanup()
	assert.EqualError(t, err, "cleaning up node app: busy\nclosing node db: gone")
	assert.Equal(t, []string{"teardown app", "teardown db", "teardown lxd"}, only(f.j, "teardown"), "every removal is attempted")
	assert.Equal(t, engine.EnvError, st.Items[0].Status)
}

// An environment that defines local replaces the implicit one.
func TestEnvOwnLocal(t *testing.T) {
	cfg := &config.Configuration{Nodes: []*config.NodeConfig{{Name: "local", Type: "local"}}}
	implicit := &fakeNode{name: "implicit"}
	e := NewEnv("lab", cfg, WithLocal(implicit))
	assert.Nil(t, e.Targets()["local"])
	assert.True(t, e.HasNode("local"))
}

func TestCheckEnvironment(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
		return p
	}
	head := "version: 1\nkind: environment\nid: lab\ntitle: Lab\n"
	tests := []struct {
		name, body string
		want       []string
	}{
		{name: "valid", body: head + "values: { a: b }\nnodes:\n  - name: app\n    type: local\n"},
		{name: "unknown node type", body: head + "nodes:\n  - name: app\n    type: lxc\n", want: []string{`:7:11: error: unknown node type "lxc"`}},
		{name: "duplicate node", body: head + "nodes:\n  - { name: a, type: local }\n  - { name: a, type: ssh, options: { host: h, user: u } }\n", want: []string{`error: duplicate node name "a"`}},
		{name: "local of another type", body: head + "nodes:\n  - name: local\n    type: ssh\n    options: { host: h, user: u }\n", want: []string{`:7:11: error: node "local" must be of type local`}},
		{name: "references", body: head + "nodes:\n  - name: app\n    type: ssh\n    options: { host: \"{{os.HOST}}\", user: u }\n", want: []string{`error: references are not supported in the nodes block of an environment: use values: for settings; secret-backed node credentials are not supported yet`}},
		{name: "value refers to input", body: head + "values: { a: \"{{input.x}}\" }\n", want: []string{`error: {{input.x}} in value "a": an environment's value can refer only to os and secret`}},
		{name: "reserved value", body: head + "values: { nodes: x }\n", want: []string{`error: value name "nodes" is reserved`}},
		{name: "unknown key", body: head + "setup: []\n", want: []string{`error: unknown key "setup" in the environment`}},
		{name: "lxd block checked", body: head + "lxd:\n  project:\n    name: p\n    config: { features.networks: \"true\" }\n  networks:\n    - { name: br0 }\n", want: []string{"error: "}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := write(strings.ReplaceAll(tt.name, " ", "-")+".yaml", tt.body)
			_, issues := procedure.Check([]string{p}, procedure.WithEnvironmentChecker(Checker{}))
			if len(tt.want) == 0 {
				assert.Empty(t, issues)
				return
			}
			var got []string
			for _, i := range issues {
				got = append(got, i.String())
			}
			for _, w := range tt.want {
				found := false
				for _, g := range got {
					found = found || strings.Contains(g, w)
				}
				assert.True(t, found, "want %q in %q", w, got)
			}
		})
	}
}

// The legacy reader reads the nodes block in place: positions are the
// file's, and !!load_from works.
func TestConfigurationKeepsPositions(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "nodes"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "nodes", "app.yaml"), []byte("- name: app\n  type: local\n"), 0o600))
	body := "# comment\nversion: 1\nkind: environment\nid: lab\ntitle: |\n  A long\n  title\nvalues:\n  a: \"{{os.X}}\"\nnodes:\n  - name: web\n    type: local\n"
	p := filepath.Join(dir, "env.yaml")
	require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	set, issues := procedure.Check([]string{p})
	require.Empty(t, issues)
	cfg, err := Configuration(p, set.Documents[0].Environment)
	require.NoError(t, err)
	require.Len(t, cfg.Nodes, 1)
	assert.Equal(t, 11, cfg.Nodes[0].Loc.Line)

	loaded := "version: 1\nkind: environment\nid: lab2\nnodes: !!load_from(nodes)\n"
	p2 := filepath.Join(dir, "env2.yaml")
	require.NoError(t, os.WriteFile(p2, []byte(loaded), 0o600))
	set, issues = procedure.Check([]string{p2}, procedure.WithEnvironmentChecker(Checker{}))
	require.Empty(t, issues)
	cfg, err = Configuration(p2, set.Documents[0].Environment)
	require.NoError(t, err)
	require.Len(t, cfg.Nodes, 1)
	assert.Equal(t, "app", cfg.Nodes[0].Name)

	_, err = legacyCopy([]byte("{version: 1, kind: environment, id: x}"))
	assert.EqualError(t, err, "write the environment as a block mapping, one top-level key per line")
}

func TestBuildReturnsLXDErrors(t *testing.T) {
	// A socket that does not exist: the LXD platform cannot be reached,
	// and Build says so rather than leaving nodes to connect alone
	cfg := &config.Configuration{Lxd: &config.LxdConfig{Socket: filepath.Join(t.TempDir(), "none.socket")}}
	_, _, err := Build(cfg)
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), "lxd: "), err.Error())
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}
