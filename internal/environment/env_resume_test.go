package environment

import (
	"context"
	"errors"
	"testing"

	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// resumeFixture is a fixture whose app node resumes from checkpoints.
type resumeFixture struct {
	*fixture
	app *resumableNode
}

func newResumeFixture() *resumeFixture {
	f := newFixture()
	return &resumeFixture{fixture: f, app: &resumableNode{fakeNode{name: "app", j: f.j}}}
}

func (f *resumeFixture) build(*config.Configuration) (map[string]ifaces.Node, []ifaces.PlatformManager, error) {
	f.builds++
	return map[string]ifaces.Node{"app": f.app, "db": f.db}, []ifaces.PlatformManager{f.platform}, nil
}

// cfg is the fixture's, without the fact command the fake app node
// cannot answer.
func (f *resumeFixture) cfg() *config.Configuration {
	c := f.fixture.cfg()
	c.Nodes[0].Facts = nil
	return c
}

func TestEnvNodeTypes(t *testing.T) {
	f := newFixture()
	e := NewEnv("lab", f.cfg(), WithBuilder(f.build))
	types := e.NodeTypes()
	assert.Equal(t, map[string]string{"app": "lxd", "db": "lxd"}, types)
	types["app"] = "changed"
	assert.Equal(t, "lxd", e.NodeTypes()["app"], "a copy")
}

func TestEnvResume(t *testing.T) {
	point := &config.ResumePoint{Name: "base", Nodes: []string{"app"}}

	// Without a checkpoint there is nothing to check, and nothing is built
	f := newResumeFixture()
	e := NewEnv("lab", f.cfg(), WithBuilder(f.build))
	require.NoError(t, e.CheckResume())
	assert.Zero(t, f.builds)

	// The check changes nothing, and Setup uses the nodes it built
	f = newResumeFixture()
	e = NewEnv("lab", f.cfg(), WithBuilder(f.build))
	e.ResumeFrom(point)
	require.NoError(t, e.CheckResume())
	assert.Equal(t, []string{"check app base"}, f.j.lines)
	assert.Same(t, f.app, e.Targets()["app"], "built")
	f.j.lines = nil
	_, err := e.Setup(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, f.builds, "built once")
	assert.Equal(t, []string{"setup lxd", "check app base", "resume app base", "teardown db", "setup db"}, f.j.lines,
		"the platform is adopted, the checkpoint's node restored, and the other recreated")
	assert.True(t, *f.platform.reuse, "an earlier run's resources are adopted")

	// A node that has lost its snapshot is refused before anything changes
	f = newResumeFixture()
	f.app.checkErr = errors.New(`no snapshot "base"`)
	e = NewEnv("lab", f.cfg(), WithBuilder(f.build))
	e.ResumeFrom(point)
	err = e.CheckResume()
	require.Error(t, err)
	assert.Contains(t, err.Error(), `node app cannot resume from checkpoint base: no snapshot "base"`)
	assert.Equal(t, []string{"check app base"}, f.j.lines)

	// A node that cannot resume at all
	f = newResumeFixture()
	e = NewEnv("lab", f.cfg(), WithBuilder(f.build))
	e.ResumeFrom(&config.ResumePoint{Name: "base", Nodes: []string{"db"}})
	assert.ErrorContains(t, e.CheckResume(), "node db cannot resume from a checkpoint")

	// A build that fails is the check's error
	f = newResumeFixture()
	e = NewEnv("lab", f.cfg(), WithBuilder(func(*config.Configuration) (map[string]ifaces.Node, []ifaces.PlatformManager, error) {
		return nil, nil, errors.New("no lxd")
	}))
	e.ResumeFrom(point)
	assert.ErrorContains(t, e.CheckResume(), "no lxd")
}

// Cleanup of an environment that was checked but never set up closes the
// nodes' connections and removes nothing.
func TestEnvCleanupAfterCheckOnly(t *testing.T) {
	f := newFixture()
	f.db.closeErr = errors.New("busy")
	e := NewEnv("lab", f.cfg(), WithBuilder(f.build))
	e.ResumeFrom(&config.ResumePoint{Name: "base", Nodes: []string{"app"}})
	require.Error(t, e.CheckResume(), "app cannot resume")
	st, err := e.Cleanup()
	assert.ErrorContains(t, err, "closing node db: busy")
	assert.Empty(t, st.Items)
	assert.True(t, f.app.closed)
	assert.True(t, f.db.closed)
	assert.Empty(t, f.j.lines, "nothing torn down")

	// Without the check, there is nothing to close
	e = NewEnv("lab", f.cfg(), WithBuilder(f.build))
	_, err = e.Cleanup()
	assert.NoError(t, err)
}

// ownerNode keeps the options it is resumed with.
type ownerNode struct {
	resumableNode
	opts []ifaces.ResumeOptions
}

func (n *ownerNode) ResumeCheck(o ifaces.ResumeOptions) error {
	n.opts = append(n.opts, o)
	return nil
}

// A procedure's checkpoint is named as the procedure's to the node.
func TestEnvResumePassesTheOwner(t *testing.T) {
	f := newResumeFixture()
	node := &ownerNode{resumableNode: resumableNode{fakeNode{name: "app", j: f.j}}}
	e := NewEnv("lab", f.cfg(), WithBuilder(func(*config.Configuration) (map[string]ifaces.Node, []ifaces.PlatformManager, error) {
		return map[string]ifaces.Node{"app": node, "db": f.db}, nil, nil
	}))
	e.ResumeFrom(&config.ResumePoint{Name: "base", Nodes: []string{"app"}, LaterCheckpoints: []string{"later"}, Owner: "procedure"})
	require.NoError(t, e.CheckResume())
	require.Len(t, node.opts, 1)
	assert.Equal(t, "procedure", node.opts[0].Owner)
	assert.Equal(t, []string{"later"}, node.opts[0].LaterCheckpoints)
}
