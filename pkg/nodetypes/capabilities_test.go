package nodetypes

import (
	"testing"

	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// capabilitiesOf reports which capability interfaces a node satisfies.
func capabilitiesOf(node interface{}) map[Capability]bool {
	found := map[Capability]bool{}
	if _, ok := node.(ifaces.Rebooter); ok {
		found[CapabilityReboot] = true
	}
	if _, ok := node.(ifaces.Snapshotter); ok {
		found[CapabilitySnapshot] = true
	}
	if _, ok := node.(ifaces.NetworkInspector); ok {
		found[CapabilityNetworkInspector] = true
	}
	if _, ok := node.(ifaces.ConsoleCapable); ok {
		found[CapabilityConsole] = true
	}
	if _, ok := node.(ifaces.Resumer); ok {
		found[CapabilityResume] = true
	}
	return found
}

// The table must match what the node types actually implement. A node type
// that gains or loses a capability without the table following would put
// --check back out of step with a real run — the defect this replaced.
//
// Zero-value pointers satisfy interfaces without construction, so no daemon
// or connection is needed here.
func TestCapabilityTableMatchesNodeTypes(t *testing.T) {
	real := map[string]interface{}{
		"local":          &LocalNode{},
		"docker":         &DockerNode{},
		"docker-compose": &DockerComposeNode{},
		"ssh":            &SshNode{},
		"lxd":            &LxdNode{},
		"lxd-vm":         &LxdNode{},
	}

	for nodeType, node := range real {
		actual := capabilitiesOf(node)
		for _, capability := range []Capability{CapabilityReboot, CapabilitySnapshot, CapabilityNetworkInspector, CapabilityConsole, CapabilityResume} {
			assert.Equal(t, actual[capability], Supports(nodeType, capability),
				"table and implementation disagree: %s / %s", nodeType, capability)
		}
	}

	// Every type the factory accepts must appear above, or a new node type
	// could ship with its capabilities unrecorded
	for nodeType := range knownNodeTypes {
		_, covered := real[nodeType]
		assert.True(t, covered, "node type %q is missing from the capability table test", nodeType)
	}
}

// A stand-in must implement exactly the capabilities of the type it stands
// for. More would pass a suite the run rejects; fewer would reject a suite
// the run accepts.
func TestCheckNodeMirrorsRealCapabilities(t *testing.T) {
	for nodeType := range knownNodeTypes {
		stand := NewCheckNode(nodeType, nil)
		actual := capabilitiesOf(stand)

		for _, capability := range []Capability{CapabilityReboot, CapabilitySnapshot, CapabilityConsole, CapabilityResume} {
			assert.Equal(t, Supports(nodeType, capability), actual[capability],
				"stand-in for %s: %s", nodeType, capability)
		}
	}
}

// --check validates configuration, not behaviour, so the stand-in accepts
// any command rather than requiring a registered response.
func TestCheckNodeAcceptsAnyCommand(t *testing.T) {
	result, err := NewCheckNode("local", nil).Execute("anything at all")
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
}

func TestSupportingTypesIsSortedAndComplete(t *testing.T) {
	assert.Equal(t, "lxd, lxd-vm, ssh", SupportingTypes(CapabilityReboot))
	assert.Equal(t, "lxd, lxd-vm", SupportingTypes(CapabilitySnapshot))
	assert.Equal(t, "lxd, lxd-vm", SupportingTypes(CapabilityConsole))
	assert.Equal(t, "lxd, lxd-vm", SupportingTypes(CapabilityResume))
}

// The console is opt-in per node, so the stand-in must reflect the node's
// options: a suite using a console step on a node without console.qmp has
// to fail --check exactly as it fails a run.
func TestCheckNodeConsoleFollowsOptions(t *testing.T) {
	on := map[string]interface{}{"console": map[string]interface{}{"qmp": true}}
	off := map[string]interface{}{"console": map[string]interface{}{"qmp": false}}
	cases := []struct {
		name     string
		nodeType string
		options  map[string]interface{}
		capable  bool
		enabled  bool
	}{
		{"lxd-vm opted in", "lxd-vm", on, true, true},
		{"lxd opted in", "lxd", on, true, true},
		{"lxd-vm qmp false", "lxd-vm", off, true, false},
		{"lxd-vm no console block", "lxd-vm", nil, true, false},
		{"ssh never", "ssh", on, false, false},
		{"docker never", "docker", on, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			node := NewCheckNode(c.nodeType, c.options)
			capable, ok := node.(ifaces.ConsoleCapable)
			require.Equal(t, c.capable, ok)
			if ok {
				assert.Equal(t, c.enabled, capable.ConsoleEnabled())
				_, err := capable.OpenConsole()
				assert.Error(t, err)
				require.NotNil(t, capable.ConsoleRedactor())
				assert.Same(t, capable.ConsoleRedactor(), capable.ConsoleRedactor(), "one redactor per node")
			}
			assert.Equal(t, c.enabled, ConsoleOptedIn(c.nodeType, c.options))
		})
	}
}
