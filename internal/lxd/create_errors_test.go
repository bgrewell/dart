package lxd

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each create failure names its resource once: the wrapper passes the
// error from the create helper on unchanged.
func TestCreateErrorsNameTheResourceOnce(t *testing.T) {
	injected := errors.New("injected failure")
	tests := []struct {
		name    string
		failOn  string
		run     func(w *Wrapper) error
		wantErr string
	}{
		{"project", "CreateProject:proj", (*Wrapper).Setup,
			"failed to create project proj: injected failure"},
		{"network", "CreateNetwork:net1", (*Wrapper).Setup,
			"failed to create network net1: injected failure"},
		{"profile", "CreateProfile:proj/p1", (*Wrapper).Setup,
			"failed to create profile p1: injected failure"},
		{"network outside setup", "CreateNetwork:solo",
			func(w *Wrapper) error {
				return w.CreateNetwork("solo", "10.30.0.0/24", "10.30.0.1", true, BridgeIPv6{})
			},
			"failed to create network solo: injected failure"},
		{"network config rejected", "",
			func(w *Wrapper) error { return w.CreateNetwork("bad", "10.30.0.0", "10.30.0.1", true, BridgeIPv6{}) },
			`network bad: subnet "10.30.0.0" is not valid CIDR notation: invalid CIDR address: 10.30.0.0`},
		{"instance", "CreateInstance:vm1",
			func(w *Wrapper) error { return w.CreateInstance("vm1", "ubuntu/24.04", InstanceTypeContainer) },
			"failed to create instance vm1: injected failure"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeLXD()
			f.profiles[DefaultProject][DefaultProject] = hostDefaultProfile()
			if tt.failOn != "" {
				f.failOn[tt.failOn] = injected
			}
			err := tt.run(newTestWrapper(f, projectSuite()))
			require.Error(t, err)
			assert.Equal(t, tt.wantErr, err.Error())
		})
	}
}
