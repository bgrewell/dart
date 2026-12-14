package lxd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/config"
	"github.com/canonical/lxd/shared/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hostDefaultProfile is a typical default profile in the default project.
func hostDefaultProfile() *api.Profile {
	return &api.Profile{
		Name:        DefaultProject,
		Description: "Default LXD profile",
		Config:      map[string]string{"security.nesting": "true"},
		Devices: map[string]map[string]string{
			"root": {"type": "disk", "path": "/", "pool": "default"},
			"eth0": {"type": "nic", "name": "eth0", "network": "lxdbr0"},
		},
	}
}

func TestEnsureDefaultProfile(t *testing.T) {
	root := map[string]string{"type": "disk", "path": "/", "pool": "default"}
	eth0 := map[string]string{"type": "nic", "name": "eth0", "network": "lxdbr0"}
	tests := []struct {
		name string
		// projectProfile is the project's default profile before; nil
		// means it does not exist
		projectProfile *api.Profile
		ownNetworks    bool
		noSource       bool
		wantDevices    map[string]map[string]string
		wantConfig     map[string]string
		wantDesc       string
		wantCall       string // the write expected, "" for none
		wantErr        string
	}{
		{
			name:           "empty profile is populated",
			projectProfile: &api.Profile{Name: DefaultProject},
			wantDevices:    map[string]map[string]string{"root": root, "eth0": eth0},
			wantConfig:     map[string]string{"security.nesting": "true"},
			wantDesc:       "Default LXD profile",
			wantCall:       "UpdateProfile:proj/default",
		},
		{
			name:           "own networks: nic on a default-project network skipped",
			projectProfile: &api.Profile{Name: DefaultProject},
			ownNetworks:    true,
			wantDevices:    map[string]map[string]string{"root": root},
			wantConfig:     map[string]string{"security.nesting": "true"},
			wantDesc:       "Default LXD profile",
			wantCall:       "UpdateProfile:proj/default",
		},
		{
			name:           "empty profile keeps its own description",
			projectProfile: &api.Profile{Name: DefaultProject, Description: "project default"},
			wantDevices:    map[string]map[string]string{"root": root, "eth0": eth0},
			wantConfig:     map[string]string{"security.nesting": "true"},
			wantDesc:       "project default",
			wantCall:       "UpdateProfile:proj/default",
		},
		{
			name: "profile with devices untouched",
			projectProfile: &api.Profile{Name: DefaultProject, Devices: map[string]map[string]string{
				"root": {"type": "disk", "path": "/", "pool": "fast"},
			}},
			wantDevices: map[string]map[string]string{"root": {"type": "disk", "path": "/", "pool": "fast"}},
		},
		{
			name:           "profile with only config untouched",
			projectProfile: &api.Profile{Name: DefaultProject, Config: map[string]string{"limits.cpu": "1"}},
			wantConfig:     map[string]string{"limits.cpu": "1"},
		},
		{
			name:        "missing profile is created",
			wantDevices: map[string]map[string]string{"root": root, "eth0": eth0},
			wantConfig:  map[string]string{"security.nesting": "true"},
			wantDesc:    "Default LXD profile",
			wantCall:    "CreateProfile:proj/default",
		},
		{
			name:        "missing profile with own networks is created without the nic",
			ownNetworks: true,
			wantDevices: map[string]map[string]string{"root": root},
			wantConfig:  map[string]string{"security.nesting": "true"},
			wantDesc:    "Default LXD profile",
			wantCall:    "CreateProfile:proj/default",
		},
		{
			name:           "default project profile missing",
			projectProfile: &api.Profile{Name: DefaultProject},
			noSource:       true,
			wantErr:        "failed to get profile default from project default",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeLXD()
			if !tt.noSource {
				f.profiles[DefaultProject][DefaultProject] = hostDefaultProfile()
			}
			cfg := map[string]string{"features.profiles": "true", "features.networks": "false"}
			if tt.ownNetworks {
				cfg["features.networks"] = "true"
			}
			f.projects["proj"] = cfg
			f.profiles["proj"] = map[string]*api.Profile{}
			if tt.projectProfile != nil {
				f.profiles["proj"][DefaultProject] = tt.projectProfile
			}

			err := EnsureDefaultProfile(context.Background(), f.view(DefaultProject), "proj")
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)

			got := f.profiles["proj"][DefaultProject]
			require.NotNil(t, got)
			assert.Equal(t, tt.wantDevices, nilIfEmpty(got.Devices))
			assert.Equal(t, tt.wantConfig, nilIfEmpty(got.Config))
			assert.Equal(t, tt.wantDesc, got.Description)

			var writes []string
			for _, c := range f.calls {
				if strings.HasPrefix(c, "UpdateProfile") || strings.HasPrefix(c, "CreateProfile") {
					writes = append(writes, c)
				}
			}
			if tt.wantCall == "" {
				assert.Empty(t, writes, "a customised default profile must not be written")
			} else {
				assert.Equal(t, []string{tt.wantCall}, writes)
			}
			// The source profile is not modified
			if !tt.noSource {
				assert.Equal(t, hostDefaultProfile(), f.profiles[DefaultProject][DefaultProject])
			}
		})
	}
}

func nilIfEmpty[M ~map[string]V, V any](m M) M {
	if len(m) == 0 {
		return nil
	}
	return m
}

func TestProfileDevicesForProject(t *testing.T) {
	devices := map[string]map[string]string{
		"root":    {"type": "disk", "path": "/", "pool": "default"},
		"eth0":    {"type": "nic", "network": "lxdbr0"},
		"bridged": {"type": "nic", "nictype": "bridged", "parent": "br0"},
	}
	assert.Equal(t, []string{"bridged", "eth0", "root"}, sortedKeys(profileDevicesForProject(devices, false)))
	assert.Equal(t, []string{"bridged", "root"}, sortedKeys(profileDevicesForProject(devices, true)),
		"only nics naming a network are skipped")

	// The copy is independent of the source
	out := profileDevicesForProject(devices, false)
	out["root"]["pool"] = "changed"
	assert.Equal(t, "default", devices["root"]["pool"])
}

func boolPtr(b bool) *bool { return &b }

func projectSuite() *config.LxdConfig {
	return &config.LxdConfig{
		// features.networks is left to DART's default for suites with networks
		Project: &config.LxdProjectConfig{Name: "proj"},
		Networks: []*config.LxdNetworkConfig{
			{Name: "net1", Subnet: "10.10.0.0/24", Gateway: "10.10.0.1"},
			{Name: "net2", Subnet: "10.20.0.0/24", Gateway: "10.20.0.1", Nat: boolPtr(false)},
		},
		Profiles: []*config.LxdProfileConfig{{Name: "p1"}, {Name: "p2"}},
	}
}

func newTestWrapper(f *fakeLXD, cfg *config.LxdConfig) *Wrapper {
	return &Wrapper{
		server:            f.view(DefaultProject),
		cfg:               cfg,
		networkNamesToId:  map[string]string{},
		instanceNamesToId: map[string]string{},
	}
}

func TestWrapperSetupRollsBackOnFailure(t *testing.T) {
	tests := []struct {
		name   string
		failOn string
		// wantRollback are the delete calls, in order
		wantRollback []string
		wantErr      string
	}{
		{
			name:         "default profile fails",
			failOn:       "GetProject:proj",
			wantRollback: []string{"DeleteProject:proj"},
			wantErr:      "failed to ensure default profile in project proj",
		},
		{
			name:         "first network fails",
			failOn:       "CreateNetwork:net1",
			wantRollback: []string{"DeleteProject:proj"},
			wantErr:      "failed to create network net1: injected failure",
		},
		{
			name:         "second network fails",
			failOn:       "CreateNetwork:net2",
			wantRollback: []string{"DeleteNetwork:net1", "DeleteProject:proj"},
		},
		{
			name:   "second profile fails",
			failOn: "CreateProfile:proj/p2",
			wantRollback: []string{
				"DeleteProfile:proj/p1", "DeleteNetwork:net2", "DeleteNetwork:net1", "DeleteProject:proj",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeLXD()
			f.profiles[DefaultProject][DefaultProject] = hostDefaultProfile()
			injected := errors.New("injected failure")
			f.failOn[tt.failOn] = injected
			w := newTestWrapper(f, projectSuite())

			err := w.Setup()
			require.Error(t, err)
			assert.ErrorIs(t, err, injected)
			if tt.wantErr != "" {
				assert.Contains(t, err.Error(), tt.wantErr)
			}
			assert.NotContains(t, err.Error(), "cleanup after the failure")

			var deletes []string
			for _, c := range f.calls {
				if strings.HasPrefix(c, "Delete") {
					deletes = append(deletes, c)
				}
			}
			assert.Equal(t, tt.wantRollback, deletes)

			// Nothing is left behind
			assert.Equal(t, []string{DefaultProject}, sortedKeys(f.projects))
			assert.Empty(t, f.networks[DefaultProject])
			assert.Equal(t, "", w.projectName)
			assert.Equal(t, DefaultProject, w.server.(*fakeView).project, "server must be unscoped again")

			// A retry starts clean and succeeds
			delete(f.failOn, tt.failOn)
			require.NoError(t, w.Setup())
			assert.Equal(t, []string{DefaultProject, "proj"}, sortedKeys(f.projects))
		})
	}
}

func TestWrapperSetupSuccessCreatesEverything(t *testing.T) {
	f := newFakeLXD()
	f.profiles[DefaultProject][DefaultProject] = hostDefaultProfile()
	w := newTestWrapper(f, projectSuite())
	require.NoError(t, w.Setup())

	for _, c := range f.calls {
		assert.False(t, strings.HasPrefix(c, "Delete"), "unexpected %s", c)
	}
	assert.Equal(t, "proj", w.projectName)
	assert.Equal(t, "proj", w.server.(*fakeView).project)
	// Bridges live in the default project when features.networks is off
	assert.Equal(t, []string{"net1", "net2"}, sortedKeys(f.networks[DefaultProject]))
	assert.Equal(t, []string{"default", "p1", "p2"}, sortedKeys(f.profiles["proj"]))
	assert.NotEmpty(t, f.profiles["proj"][DefaultProject].Devices, "default profile populated")
}

func TestWrapperSetupRollbackErrorsReported(t *testing.T) {
	f := newFakeLXD()
	f.profiles[DefaultProject][DefaultProject] = hostDefaultProfile()
	setupErr := errors.New("network create failed")
	f.failOn["CreateNetwork:net2"] = setupErr
	f.failOn["DeleteNetwork:net1"] = errors.New("network is in use")
	w := newTestWrapper(f, projectSuite())

	err := w.Setup()
	require.Error(t, err)
	assert.ErrorIs(t, err, setupErr, "the setup failure stays the primary error")
	assert.Contains(t, err.Error(), "cleanup after the failure also failed")
	assert.Contains(t, err.Error(), "network is in use")
	// The rollback continued past the failed delete
	assert.Contains(t, f.calls, "DeleteProject:proj")
}

func TestWrapperSetupRollbackToleratesNotFound(t *testing.T) {
	f := newFakeLXD()
	f.profiles[DefaultProject][DefaultProject] = hostDefaultProfile()
	f.failOn["CreateProfile:proj/p1"] = errors.New("profile create failed")
	f.failOn["DeleteNetwork:net2"] = notFound("network net2")
	w := newTestWrapper(f, projectSuite())

	err := w.Setup()
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "cleanup after the failure", "not-found counts as already removed")
}

func TestSuiteProjectConfig(t *testing.T) {
	tests := []struct {
		name   string
		config map[string]string
		want   string // features.networks after
	}{
		{"absent defaults to false", nil, "false"},
		{"absent among other keys", map[string]string{"limits.instances": "5"}, "false"},
		{"explicit true kept", map[string]string{"features.networks": "true"}, "true"},
		{"explicit false kept", map[string]string{"features.networks": "false"}, "false"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var before map[string]string
			if tt.config != nil {
				before = map[string]string{}
				for k, v := range tt.config {
					before[k] = v
				}
			}
			got := suiteProjectConfig(tt.config)
			assert.Equal(t, tt.want, got["features.networks"])
			assert.Equal(t, before, tt.config, "the suite's config must not be modified")
		})
	}
}

// The project LXD receives: features.networks follows the suite's networks
// unless the suite sets it.
func TestWrapperSetupProjectNetworksFeature(t *testing.T) {
	tests := []struct {
		name     string
		config   map[string]string
		networks bool
		want     string
	}{
		{"absent with networks defaults to false", nil, true, "false"},
		{"absent without networks also defaults to false", nil, false, "false"},
		{"explicit false with networks", map[string]string{"features.networks": "false"}, true, "false"},
		{"explicit true without networks", map[string]string{"features.networks": "true"}, false, "true"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeLXD()
			f.profiles[DefaultProject][DefaultProject] = hostDefaultProfile()
			cfg := &config.LxdConfig{Project: &config.LxdProjectConfig{Name: "proj", Config: tt.config}}
			if tt.networks {
				cfg.Networks = []*config.LxdNetworkConfig{{Name: "net1", Subnet: "10.10.0.0/24", Gateway: "10.10.0.1"}}
			}
			require.NoError(t, newTestWrapper(f, cfg).Setup())
			assert.Equal(t, tt.want, f.projects["proj"]["features.networks"])
			// Without a project of its own networks, the default profile keeps
			// the host's NIC, so instances that join no suite network still
			// get one
			_, hasNIC := f.profiles["proj"][DefaultProject].Devices["eth0"]
			assert.Equal(t, tt.want == "false", hasNIC, "default profile NIC")
			if tt.networks {
				assert.Contains(t, f.networks[DefaultProject], "net1", "bridge created in the default project")
			}
		})
	}
}
