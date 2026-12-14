package lxd

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	lxd "github.com/canonical/lxd/client"
	"github.com/canonical/lxd/shared/api"
)

// fakeLXD is an in-memory LXD server holding projects, profiles and
// networks, enough to exercise project setup and rollback. It mimics the
// LXD behaviour those depend on:
//   - a project created with features.profiles=true gets an empty default
//     profile;
//   - networks live in the default project unless the project has
//     features.networks=true, where a bridge is refused.
//
// failOn makes a call fail; keys are "<Method>:<name>".
type fakeLXD struct {
	mu       sync.Mutex
	projects map[string]map[string]string            // name -> config
	profiles map[string]map[string]*api.Profile      // project -> name -> profile
	networks map[string]map[string]*api.NetworksPost // project -> name -> network
	failOn   map[string]error
	calls    []string
}

func newFakeLXD() *fakeLXD {
	return &fakeLXD{
		projects: map[string]map[string]string{DefaultProject: {}},
		profiles: map[string]map[string]*api.Profile{DefaultProject: {}},
		networks: map[string]map[string]*api.NetworksPost{DefaultProject: {}},
		failOn:   map[string]error{},
	}
}

// notFound is a 404 as the LXD client returns it, so IsNotFound sees it.
func notFound(what string) error {
	return api.StatusErrorf(http.StatusNotFound, "%s not found", what)
}

// view returns a client scoped to project.
func (f *fakeLXD) view(project string) *fakeView { return &fakeView{st: f, project: project} }

// record notes a call and returns its injected failure, if any.
func (f *fakeLXD) record(method, name string) error {
	key := method + ":" + name
	f.calls = append(f.calls, key)
	return f.failOn[key]
}

// networkProject is where a project's networks live.
func (f *fakeLXD) networkProject(project string) string {
	if f.projects[project]["features.networks"] == "true" {
		return project
	}
	return DefaultProject
}

type fakeView struct {
	lxd.InstanceServer
	st      *fakeLXD
	project string
}

type fakeOp struct{ lxd.Operation }

func (fakeOp) Wait() error { return nil }

func (v *fakeView) UseProject(name string) lxd.InstanceServer { return v.st.view(name) }

func (v *fakeView) GetProject(name string) (*api.Project, string, error) {
	v.st.mu.Lock()
	defer v.st.mu.Unlock()
	if err := v.st.record("GetProject", name); err != nil {
		return nil, "", err
	}
	cfg, ok := v.st.projects[name]
	if !ok {
		return nil, "", notFound("project " + name)
	}
	return &api.Project{Name: name, Config: maps.Clone(cfg)}, "etag", nil
}

func (v *fakeView) CreateProject(req api.ProjectsPost) error {
	v.st.mu.Lock()
	defer v.st.mu.Unlock()
	if err := v.st.record("CreateProject", req.Name); err != nil {
		return err
	}
	if _, ok := v.st.projects[req.Name]; ok {
		return fmt.Errorf("project %q already exists", req.Name)
	}
	v.st.projects[req.Name] = maps.Clone(req.Config)
	v.st.profiles[req.Name] = map[string]*api.Profile{}
	v.st.networks[req.Name] = map[string]*api.NetworksPost{}
	if req.Config["features.profiles"] == "true" {
		v.st.profiles[req.Name][DefaultProject] = &api.Profile{Name: DefaultProject}
	}
	return nil
}

func (v *fakeView) DeleteProject(name string, _ bool) (lxd.Operation, error) {
	v.st.mu.Lock()
	defer v.st.mu.Unlock()
	if err := v.st.record("DeleteProject", name); err != nil {
		return nil, err
	}
	if _, ok := v.st.projects[name]; !ok {
		return nil, notFound("project " + name)
	}
	delete(v.st.projects, name)
	delete(v.st.profiles, name)
	delete(v.st.networks, name)
	return fakeOp{}, nil
}

func (v *fakeView) GetProfile(name string) (*api.Profile, string, error) {
	v.st.mu.Lock()
	defer v.st.mu.Unlock()
	p, ok := v.st.profiles[v.project][name]
	if !ok {
		return nil, "", notFound("profile " + name)
	}
	cp := *p
	cp.Config = maps.Clone(p.Config)
	cp.Devices = cloneDevices(p.Devices)
	return &cp, "etag", nil
}

func (v *fakeView) CreateProfile(req api.ProfilesPost) error {
	v.st.mu.Lock()
	defer v.st.mu.Unlock()
	if err := v.st.record("CreateProfile", v.project+"/"+req.Name); err != nil {
		return err
	}
	if _, ok := v.st.profiles[v.project][req.Name]; ok {
		return fmt.Errorf("profile %q already exists", req.Name)
	}
	v.st.profiles[v.project][req.Name] = &api.Profile{Name: req.Name, Description: req.Description, Config: req.Config, Devices: req.Devices}
	return nil
}

func (v *fakeView) UpdateProfile(name string, put api.ProfilePut, _ string) (lxd.Operation, error) {
	v.st.mu.Lock()
	defer v.st.mu.Unlock()
	if err := v.st.record("UpdateProfile", v.project+"/"+name); err != nil {
		return nil, err
	}
	if _, ok := v.st.profiles[v.project][name]; !ok {
		return nil, notFound("profile " + name)
	}
	v.st.profiles[v.project][name] = &api.Profile{Name: name, Description: put.Description, Config: put.Config, Devices: put.Devices}
	return fakeOp{}, nil
}

func (v *fakeView) DeleteProfile(name string) error {
	v.st.mu.Lock()
	defer v.st.mu.Unlock()
	if err := v.st.record("DeleteProfile", v.project+"/"+name); err != nil {
		return err
	}
	if _, ok := v.st.profiles[v.project][name]; !ok {
		return notFound("profile " + name)
	}
	delete(v.st.profiles[v.project], name)
	return nil
}

func (v *fakeView) CreateNetwork(req api.NetworksPost) error {
	v.st.mu.Lock()
	defer v.st.mu.Unlock()
	if err := v.st.record("CreateNetwork", req.Name); err != nil {
		return err
	}
	owner := v.st.networkProject(v.project)
	if owner != DefaultProject && req.Type == "bridge" {
		return fmt.Errorf("Network type does not support non-default projects")
	}
	if _, ok := v.st.networks[owner][req.Name]; ok {
		return fmt.Errorf("network %q already exists", req.Name)
	}
	r := req
	v.st.networks[owner][req.Name] = &r
	return nil
}

func (v *fakeView) GetNetwork(name string) (*api.Network, string, error) {
	v.st.mu.Lock()
	defer v.st.mu.Unlock()
	owner := v.st.networkProject(v.project)
	req, ok := v.st.networks[owner][name]
	if !ok {
		return nil, "", notFound("network " + name)
	}
	return &api.Network{Name: req.Name, Type: req.Type, Status: api.NetworkStatusCreated}, "etag", nil
}

// RawOperation serves the network requests CreateNetwork and DeleteNetwork
// send through it, answering synchronously: no operation, as a server that
// handles them in-request does, so the readiness poll runs next.
func (v *fakeView) RawOperation(method, path string, data any, _ string) (lxd.Operation, string, error) {
	switch {
	case method == http.MethodPost && path == "/networks":
		return nil, "", v.CreateNetwork(data.(api.NetworksPost))
	case method == http.MethodDelete && strings.HasPrefix(path, "/networks/"):
		name, err := url.PathUnescape(strings.TrimPrefix(path, "/networks/"))
		if err != nil {
			return nil, "", err
		}
		return nil, "", v.DeleteNetwork(name)
	}
	panic(fmt.Sprintf("fake LXD: unexpected raw operation %s %s", method, path))
}

func (v *fakeView) DeleteNetwork(name string) error {
	v.st.mu.Lock()
	defer v.st.mu.Unlock()
	if err := v.st.record("DeleteNetwork", name); err != nil {
		return err
	}
	owner := v.st.networkProject(v.project)
	if _, ok := v.st.networks[owner][name]; !ok {
		return notFound("network " + name)
	}
	delete(v.st.networks[owner], name)
	return nil
}

func (v *fakeView) GetInstances(api.InstanceType) ([]api.Instance, error) { return nil, nil }

func cloneDevices(d map[string]map[string]string) map[string]map[string]string {
	if d == nil {
		return nil
	}
	out := make(map[string]map[string]string, len(d))
	for k, v := range d {
		out[k] = maps.Clone(v)
	}
	return out
}

// sortedKeys lists a map's keys in order, for stable assertions.
func sortedKeys[V any](m map[string]V) []string {
	keys := slices.Collect(maps.Keys(m))
	slices.Sort(keys)
	return keys
}

func TestFakeNotFoundIsNotFound(t *testing.T) {
	if !IsNotFound(notFound("network x")) {
		t.Fatal("fake not-found errors must satisfy IsNotFound")
	}
}

// CreateInstance records the call and fails only by injection; the fake
// keeps no instances.
func (v *fakeView) CreateInstance(req api.InstancesPost) (lxd.Operation, error) {
	v.st.mu.Lock()
	defer v.st.mu.Unlock()
	if err := v.st.record("CreateInstance", req.Name); err != nil {
		return nil, err
	}
	return fakeOp{}, nil
}
