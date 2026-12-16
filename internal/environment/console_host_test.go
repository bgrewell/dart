package environment

import (
	"testing"

	"github.com/bgrewell/dart/internal/config"
	"github.com/stretchr/testify/assert"
)

// A node can host a console session when its type has a console and its
// options turn it on; the environment answers before it is set up.
func TestEnvConsoleHost(t *testing.T) {
	cfg := &config.Configuration{Nodes: []*config.NodeConfig{
		{Name: "vm", Type: "lxd-vm", Options: map[string]interface{}{"image": "ubuntu:noble", "console": map[string]interface{}{"qmp": true, "sudo": "never"}}},
		{Name: "lxd-as-vm", Type: "lxd", Options: map[string]interface{}{"instance_type": "virtual-machine", "console": map[string]interface{}{"qmp": true}}},
		{Name: "quiet", Type: "lxd-vm", Options: map[string]interface{}{"image": "ubuntu:noble"}},
		{Name: "web", Type: "docker", Options: map[string]interface{}{"image": "nginx"}},
	}}
	e := NewEnv("lab", cfg)
	tests := []struct{ node, want string }{
		{"vm", ""},
		{"lxd-as-vm", ""},
		{"quiet", "node quiet does not have its console turned on: add console: {qmp: true} to its options in environment lab"},
		{"web", "node web is of type docker, which cannot host a console session (it needs one of lxd, lxd-vm, with console: {qmp: true})"},
		{"local", "node local is not one of environment lab's own nodes, so it cannot host a console session"},
	}
	for _, tt := range tests {
		t.Run(tt.node, func(t *testing.T) {
			err := e.ConsoleHost(tt.node)
			if tt.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, tt.want)
		})
	}
}
