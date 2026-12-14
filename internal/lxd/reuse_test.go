package lxd

import (
	"errors"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/config"
	"github.com/canonical/lxd/shared/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// leftBehind fills f with what a run under --cleanup none leaves: the
// suite project (with the empty default profile LXD gives it), and the
// named networks and profiles.
func leftBehind(t *testing.T, f *fakeLXD, networks, profiles []string) {
	t.Helper()
	root := f.view(DefaultProject)
	require.NoError(t, root.CreateProject(api.ProjectsPost{Name: "proj",
		ProjectPut: api.ProjectPut{Config: map[string]string{"features.profiles": "true", "features.networks": "false"}}}))
	for _, n := range networks {
		require.NoError(t, root.CreateNetwork(api.NetworksPost{Name: n, Type: "bridge"}))
	}
	for _, p := range profiles {
		require.NoError(t, f.view("proj").CreateProfile(api.ProfilesPost{Name: p}))
	}
	f.calls = nil
}

func callsWithPrefix(calls []string, prefix string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func TestWrapperReuseSetup(t *testing.T) {
	tests := []struct {
		name         string
		networks     []string // left behind
		profiles     []string // left behind
		project      bool     // project left behind
		wantCreates  []string
		wantCreated  []string
		wantAdopted  []string
		wantFillsDef bool
	}{
		{
			name:        "nothing left: everything created",
			wantCreates: []string{"CreateProject:proj", "CreateNetwork:net1", "CreateNetwork:net2", "CreateProfile:proj/p1", "CreateProfile:proj/p2"},
			wantCreated: []string{"project proj", "network net1", "network net2", "profile p1", "profile p2"},
		},
		{
			name:         "everything left: everything adopted",
			project:      true,
			networks:     []string{"net1", "net2"},
			profiles:     []string{"p1", "p2"},
			wantAdopted:  []string{"project proj", "network net1", "network net2", "profile p1", "profile p2"},
			wantFillsDef: true,
		},
		{
			name:         "some left: the rest created",
			project:      true,
			networks:     []string{"net1"},
			profiles:     []string{"p2"},
			wantCreates:  []string{"CreateNetwork:net2", "CreateProfile:proj/p1"},
			wantCreated:  []string{"network net2", "profile p1"},
			wantAdopted:  []string{"project proj", "network net1", "profile p2"},
			wantFillsDef: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeLXD()
			f.profiles[DefaultProject][DefaultProject] = hostDefaultProfile()
			if tt.project {
				leftBehind(t, f, tt.networks, tt.profiles)
			}
			w := newTestWrapper(f, projectSuite())
			w.SetReuseExisting(true)

			require.NoError(t, w.Setup())
			assert.Equal(t, tt.wantCreates, callsWithPrefix(f.calls, "Create"))
			created, adopted := w.Resources()
			assert.Equal(t, tt.wantCreated, created)
			assert.Equal(t, tt.wantAdopted, adopted)
			assert.Equal(t, "proj", w.ProjectName())
			assert.Equal(t, "proj", w.server.(*fakeView).project)
			// The default profile of an adopted project is still filled
			assert.NotEmpty(t, f.profiles["proj"][DefaultProject].Devices, "default profile populated")
			if tt.wantFillsDef {
				assert.Contains(t, f.calls, "UpdateProfile:proj/default")
			}
		})
	}
}

// Outside reuse mode an existing resource is still an error: a fresh run
// must never take over what it does not own.
func TestWrapperFreshSetupRefusesExisting(t *testing.T) {
	f := newFakeLXD()
	f.profiles[DefaultProject][DefaultProject] = hostDefaultProfile()
	leftBehind(t, f, nil, nil)
	w := newTestWrapper(f, projectSuite())

	err := w.Setup()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create project proj")
	assert.Empty(t, callsWithPrefix(f.calls, "Delete"), "the existing project is not rolled back")
	assert.Contains(t, f.projects, "proj")
}

// A failed reuse Setup rolls back only what it created.
func TestWrapperReuseRollbackKeepsAdopted(t *testing.T) {
	f := newFakeLXD()
	f.profiles[DefaultProject][DefaultProject] = hostDefaultProfile()
	leftBehind(t, f, []string{"net1"}, nil)
	f.failOn["CreateProfile:proj/p2"] = errors.New("injected")
	w := newTestWrapper(f, projectSuite())
	w.SetReuseExisting(true)

	require.Error(t, w.Setup())
	assert.Equal(t, []string{"DeleteProfile:proj/p1", "DeleteNetwork:net2"}, callsWithPrefix(f.calls, "Delete"))
	assert.Contains(t, f.projects, "proj")
	assert.Contains(t, f.networks[DefaultProject], "net1")
	created, adopted := w.Resources()
	assert.Empty(t, created)
	assert.Empty(t, adopted)
}

func TestWrapperTeardownAfterSetup(t *testing.T) {
	tests := []struct {
		name          string
		reuse         bool
		removeAdopted bool
		wantDeletes   []string
	}{
		{
			name:        "fresh run removes everything it created",
			wantDeletes: []string{"DeleteProfile:proj/p2", "DeleteProfile:proj/p1", "DeleteNetwork:net2", "DeleteNetwork:net1", "DeleteProject:proj"},
		},
		{
			name:        "resumed run removes only what it created",
			reuse:       true,
			wantDeletes: []string{"DeleteProfile:proj/p1", "DeleteNetwork:net2"},
		},
		{
			name:          "resumed run with adopted removal removes everything",
			reuse:         true,
			removeAdopted: true,
			wantDeletes:   []string{"DeleteProfile:proj/p2", "DeleteProfile:proj/p1", "DeleteNetwork:net2", "DeleteNetwork:net1", "DeleteProject:proj"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeLXD()
			f.profiles[DefaultProject][DefaultProject] = hostDefaultProfile()
			if tt.reuse {
				// The project, net1 and p2 were left behind; net2 and p1
				// are created by this run
				leftBehind(t, f, []string{"net1"}, []string{"p2"})
			}
			w := newTestWrapper(f, projectSuite())
			w.SetReuseExisting(tt.reuse)
			w.SetRemoveAdopted(tt.removeAdopted)
			require.NoError(t, w.Setup())
			f.calls = nil

			require.NoError(t, w.Teardown())
			assert.Equal(t, tt.wantDeletes, callsWithPrefix(f.calls, "Delete"))
		})
	}
}

// Without a Setup (--teardown-only), Teardown removes every configured
// resource, in the suite's project.
func TestWrapperTeardownWithoutSetup(t *testing.T) {
	tests := []struct {
		name        string
		cfg         *config.LxdConfig
		leave       func(t *testing.T, f *fakeLXD)
		wantDeletes []string
		wantGone    bool
	}{
		{
			name: "project left behind: profiles deleted in it, then networks, then the project",
			cfg:  projectSuite(),
			leave: func(t *testing.T, f *fakeLXD) {
				leftBehind(t, f, []string{"net1", "net2"}, []string{"p1", "p2"})
			},
			wantDeletes: []string{"DeleteProfile:proj/p2", "DeleteProfile:proj/p1", "DeleteNetwork:net2", "DeleteNetwork:net1", "DeleteProject:proj"},
			wantGone:    true,
		},
		{
			name: "project already gone: networks still deleted in the default project",
			cfg:  projectSuite(),
			leave: func(t *testing.T, f *fakeLXD) {
				root := f.view(DefaultProject)
				require.NoError(t, root.CreateNetwork(api.NetworksPost{Name: "net1", Type: "bridge"}))
				f.calls = nil
			},
			wantDeletes: []string{"DeleteNetwork:net2", "DeleteNetwork:net1"},
			wantGone:    true,
		},
		{
			name: "no project: profiles deleted in the default project",
			cfg: &config.LxdConfig{
				Networks: []*config.LxdNetworkConfig{{Name: "net1", Subnet: "10.10.0.0/24", Gateway: "10.10.0.1"}},
				Profiles: []*config.LxdProfileConfig{{Name: "p1"}},
			},
			leave: func(t *testing.T, f *fakeLXD) {
				root := f.view(DefaultProject)
				require.NoError(t, root.CreateNetwork(api.NetworksPost{Name: "net1", Type: "bridge"}))
				require.NoError(t, root.CreateProfile(api.ProfilesPost{Name: "p1"}))
				f.calls = nil
			},
			wantDeletes: []string{"DeleteProfile:default/p1", "DeleteNetwork:net1"},
		},
		{
			name:        "nothing left: nothing fails",
			cfg:         projectSuite(),
			leave:       func(*testing.T, *fakeLXD) {},
			wantDeletes: []string{"DeleteNetwork:net2", "DeleteNetwork:net1"},
			wantGone:    true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeLXD()
			tt.leave(t, f)
			w := newTestWrapper(f, tt.cfg)

			require.NoError(t, w.Teardown())
			assert.Equal(t, tt.wantDeletes, callsWithPrefix(f.calls, "Delete"))
			assert.Empty(t, f.networks[DefaultProject], "no network left")
			if tt.wantGone {
				assert.NotContains(t, f.projects, "proj")
			}
			assert.Empty(t, f.profiles[DefaultProject], "no profile left in the default project")
		})
	}
}
