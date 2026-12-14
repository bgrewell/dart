package nodetypes

import (
	"testing"

	"github.com/bgrewell/dart/internal/lxd"
	"github.com/bgrewell/dart/internal/platform"
	"github.com/bgrewell/dart/pkg/ifaces"
	lxdclient "github.com/canonical/lxd/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// scopedServer stands in for an LXD client. Only UseProject is called
// during node construction; it records the project the client is scoped to.
type scopedServer struct {
	lxdclient.InstanceServer
	project string
}

func (s *scopedServer) UseProject(name string) lxdclient.InstanceServer {
	return &scopedServer{project: name}
}

// fakePlatform stands in for the suite's lxd.Wrapper before Setup: its
// server is not scoped to any project yet.
type fakePlatform struct {
	project string
	server  lxdclient.InstanceServer
}

func (f *fakePlatform) GetServer() lxdclient.InstanceServer { return f.server }
func (f *fakePlatform) GetRuntime() platform.Runtime        { return platform.RuntimeLXD }
func (f *fakePlatform) SocketPath() string                  { return "/var/snap/lxd/common/lxd/unix.socket" }
func (f *fakePlatform) IsRemote() bool                      { return false }
func (f *fakePlatform) ProjectName() string                 { return f.project }

func TestEffectiveProject(t *testing.T) {
	tests := []struct {
		name, node, suite, want string
	}{
		{"suite project fills in", "", "dart-test", "dart-test"},
		{"node project wins", "mine", "dart-test", "mine"},
		{"node default wins over suite", "default", "dart-test", "default"},
		{"no projects", "", "", lxd.DefaultProject},
		{"node project, no suite", "mine", "", "mine"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, effectiveProject(tt.node, tt.suite))
		})
	}
}

func TestLxdNodeUsesSuiteProject(t *testing.T) {
	tests := []struct {
		name         string
		suiteProject string
		nodeOpts     map[string]interface{}
		wantProject  string
		// wantScope is the project the client is scoped to, "" for the
		// unscoped (default project) client
		wantScope   string
		wantInstDir string
	}{
		{
			name:         "suite project, node sets none",
			suiteProject: "dart-test",
			nodeOpts:     map[string]interface{}{"image": "ubuntu:24.04", "instance_type": "virtual-machine", "console": map[string]interface{}{"qmp": true}},
			wantProject:  "dart-test",
			wantScope:    "dart-test",
			wantInstDir:  "dart-test_vm1",
		},
		{
			name:         "explicit node project wins",
			suiteProject: "dart-test",
			nodeOpts:     map[string]interface{}{"image": "ubuntu:24.04", "project": "other", "instance_type": "virtual-machine", "console": map[string]interface{}{"qmp": true}},
			wantProject:  "other",
			wantScope:    "other",
			wantInstDir:  "other_vm1",
		},
		{
			name:         "explicit default beats the suite project",
			suiteProject: "dart-test",
			nodeOpts:     map[string]interface{}{"image": "ubuntu:24.04", "project": "default", "instance_type": "virtual-machine", "console": map[string]interface{}{"qmp": true}},
			wantProject:  "default",
			wantScope:    "",
			wantInstDir:  "vm1",
		},
		{
			name:        "no suite project",
			nodeOpts:    map[string]interface{}{"image": "ubuntu:24.04", "instance_type": "virtual-machine", "console": map[string]interface{}{"qmp": true}},
			wantProject: "default",
			wantScope:   "",
			wantInstDir: "vm1",
		},
		{
			name:         "suite project, container without console",
			suiteProject: "dart-test",
			nodeOpts:     map[string]interface{}{"image": "ubuntu:24.04"},
			wantProject:  "dart-test",
			wantScope:    "dart-test",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &fakePlatform{project: tt.suiteProject, server: &scopedServer{}}
			node, err := newLxdNodeOnPlatform(p, "vm1", ifaces.NodeOptions(&tt.nodeOpts), "")
			require.NoError(t, err)

			assert.Equal(t, tt.wantProject, node.options.Project)
			client, ok := node.client.(*scopedServer)
			require.True(t, ok, "client = %T", node.client)
			assert.Equal(t, tt.wantScope, client.project)
			if tt.wantInstDir != "" {
				require.NotNil(t, node.console)
				assert.Equal(t, tt.wantInstDir, node.console.instDir)
				assert.Equal(t, "/var/snap/lxd/common/lxd/logs/"+tt.wantInstDir+"/qmp-ext.sock", node.console.socketPath())
			}
		})
	}
}

// Without a connected server (as in tests of construction alone) the node
// is still built rather than panicking on a nil client.
func TestLxdNodeNilServerSafe(t *testing.T) {
	opts := map[string]interface{}{"image": "ubuntu:24.04"}
	node, err := newLxdNodeOnPlatform(&fakePlatform{project: "p"}, "c1", ifaces.NodeOptions(&opts), "")
	require.NoError(t, err)
	assert.Equal(t, "p", node.options.Project)
	assert.Nil(t, node.client)
}
