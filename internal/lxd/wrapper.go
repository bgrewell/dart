package lxd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/platform"
	"github.com/bgrewell/dart/pkg/ifaces"
	lxd "github.com/canonical/lxd/client"
	"github.com/canonical/lxd/shared/api"
)

const (
	// DefaultProject is the default LXD project name
	DefaultProject = "default"
)

// Ensure Wrapper implements the PlatformManager interface
var _ ifaces.PlatformManager = &Wrapper{}

// ConnectionOptions defines options for connecting to an LXD server
type ConnectionOptions struct {
	// UnixSocket is the path to the Unix socket (default: uses system default)
	UnixSocket string
	// HTTPSAddress is the HTTPS address for remote connections
	HTTPSAddress string
	// ClientCert is the path to the client certificate for HTTPS connections
	ClientCert string
	// ClientKey is the path to the client key for HTTPS connections
	ClientKey string
	// ServerCert is the path to the server certificate for HTTPS connections
	ServerCert string
}

// NewWrapper creates a new LXD wrapper instance
func NewWrapper(cfg *config.LxdConfig) (*Wrapper, error) {
	w := &Wrapper{
		cfg:               cfg,
		networkNamesToId:  make(map[string]string),
		instanceNamesToId: make(map[string]string),
	}

	// Determine socket path: explicit config takes precedence, otherwise auto-detect
	var opts *ConnectionOptions
	if cfg != nil && cfg.Socket != "" {
		opts = &ConnectionOptions{
			UnixSocket: cfg.Socket,
		}
		// Infer runtime from explicit socket path
		if cfg.Socket == "/var/lib/incus/unix.socket" {
			w.runtime = platform.RuntimeIncus
		} else {
			w.runtime = platform.RuntimeLXD
		}
	} else {
		// Auto-detect LXD vs Incus
		result, err := platform.DetectRuntime()
		if err != nil {
			return nil, fmt.Errorf("failed to detect container runtime: %w", err)
		}
		opts = &ConnectionOptions{
			UnixSocket: result.SocketPath,
		}
		w.runtime = result.Runtime
	}

	if err := w.Connect(opts); err != nil {
		return nil, err
	}

	return w, nil
}

// NewWrapperWithOptions creates a new LXD wrapper instance with custom connection options
func NewWrapperWithOptions(cfg *config.LxdConfig, opts *ConnectionOptions) (*Wrapper, error) {
	w := &Wrapper{
		cfg:               cfg,
		networkNamesToId:  make(map[string]string),
		instanceNamesToId: make(map[string]string),
	}

	// Connect to the LXD server with options
	if err := w.Connect(opts); err != nil {
		return nil, err
	}

	return w, nil
}

// Wrapper provides high-level operations for LXD management
type Wrapper struct {
	server            lxd.InstanceServer
	cfg               *config.LxdConfig
	networkNamesToId  map[string]string
	instanceNamesToId map[string]string
	projectName       string
	runtime           platform.Runtime
	// socketPath is the unix socket connected to; empty for the client's
	// default socket or a remote connection.
	socketPath string
	// remote is set when the connection is HTTPS rather than a unix socket.
	remote bool

	// reuseExisting makes Setup adopt resources that already exist;
	// removeAdopted makes Teardown remove them too.
	reuseExisting bool
	removeAdopted bool
	// setupRan is set by a successful Setup; resources records what it
	// created or adopted, in creation order, for Teardown.
	setupRan  bool
	resources []platformResource
}

// Resource kinds a Wrapper manages.
const (
	resourceProject = "project"
	resourceNetwork = "network"
	resourceProfile = "profile"
)

// platformResource is a project, network or profile Setup created or, in
// reuse mode, adopted.
type platformResource struct {
	kind    string
	name    string
	created bool
}

func (r platformResource) String() string { return r.kind + " " + r.name }

var _ ifaces.ResourceOwner = &Wrapper{}

// SetReuseExisting makes Setup adopt a project, network or profile that
// already exists instead of failing on it, as a run resuming from a
// checkpoint needs: the earlier run left them behind. Adopted resources are
// recorded as not created by this run.
func (w *Wrapper) SetReuseExisting(reuse bool) {
	w.reuseExisting = reuse
}

// SetRemoveAdopted makes Teardown remove adopted resources as well as the
// ones Setup created.
func (w *Wrapper) SetRemoveAdopted(remove bool) {
	w.removeAdopted = remove
}

// Resources describes what Setup created and what it adopted, in creation
// order.
func (w *Wrapper) Resources() (created, adopted []string) {
	for _, r := range w.resources {
		if r.created {
			created = append(created, r.String())
		} else {
			adopted = append(adopted, r.String())
		}
	}
	return created, adopted
}

// existing reports whether a lookup found its resource: a not-found error
// means it does not exist, any other error is returned.
func existing(err error) (bool, error) {
	switch {
	case err == nil:
		return true, nil
	case IsNotFound(err):
		return false, nil
	default:
		return false, err
	}
}

// Connect establishes a connection to the LXD server
func (w *Wrapper) Connect(opts *ConnectionOptions) error {
	var server lxd.InstanceServer
	var err error

	if opts == nil {
		// Use default Unix socket connection
		server, err = lxd.ConnectLXDUnix("", nil)
	} else if opts.UnixSocket != "" {
		// Use specified Unix socket
		server, err = lxd.ConnectLXDUnix(opts.UnixSocket, nil)
		w.socketPath = opts.UnixSocket
	} else if opts.HTTPSAddress != "" {
		w.remote = true
		// Use HTTPS connection
		args := &lxd.ConnectionArgs{}
		if opts.ClientCert != "" && opts.ClientKey != "" {
			args.TLSClientCert = opts.ClientCert
			args.TLSClientKey = opts.ClientKey
		}
		if opts.ServerCert != "" {
			args.TLSServerCert = opts.ServerCert
		}
		server, err = lxd.ConnectLXD(opts.HTTPSAddress, args)
	} else {
		// Default to Unix socket
		server, err = lxd.ConnectLXDUnix("", nil)
	}

	if err != nil {
		return fmt.Errorf("failed to connect to LXD server: %w", err)
	}

	w.server = server
	return nil
}

// Configured returns true if the wrapper has been configured
func (w *Wrapper) Configured() bool {
	return w.cfg != nil
}

// Name returns the name of this platform manager
func (w *Wrapper) Name() string {
	return "lxd"
}

// ProjectName returns the project named by the suite's lxd: project:
// block, or "" when there is none. It comes from the configuration, so it is
// known before Setup creates the project and scopes the server to it.
func (w *Wrapper) ProjectName() string {
	if w == nil || w.cfg == nil || w.cfg.Project == nil {
		return ""
	}
	return w.cfg.Project.Name
}

// GetServer returns the underlying LXD instance server
func (w *Wrapper) GetServer() lxd.InstanceServer {
	return w.server
}

// SocketPath returns the unix socket the wrapper connected to, or "" when it
// used the client's default socket or a remote connection.
func (w *Wrapper) SocketPath() string {
	return w.socketPath
}

// IsRemote reports whether the wrapper connects over HTTPS rather than a
// local unix socket.
func (w *Wrapper) IsRemote() bool {
	return w.remote
}

// GetRuntime returns the detected container runtime (LXD or Incus)
func (w *Wrapper) GetRuntime() platform.Runtime {
	return w.runtime
}

// Setup creates the suite's project, networks and profiles, in that order.
// If any step fails, everything this call already created is removed again
// in reverse order before the error is returned: the controller tears down
// only platforms whose setup succeeded, so a failed setup would otherwise
// leave a project behind, and a retry would then fail on it.
//
// In reuse mode (SetReuseExisting) a resource that already exists is
// adopted rather than created. An adopted project's default profile is
// still filled in if it is empty. Adopted resources are never removed by
// the rollback.
func (w *Wrapper) Setup() (err error) {
	if w.cfg == nil {
		return nil
	}

	ctx := context.Background()
	unscoped := w.server
	var undo []func() error
	w.resources = nil
	w.setupRan = false
	defer func() {
		if err == nil {
			w.setupRan = true
			return
		}
		w.resources = nil
		var rollbackErrs []error
		for i := len(undo) - 1; i >= 0; i-- {
			if uerr := undo[i](); uerr != nil && !IsNotFound(uerr) {
				rollbackErrs = append(rollbackErrs, uerr)
			}
		}
		w.server = unscoped
		w.projectName = ""
		if len(rollbackErrs) > 0 {
			err = fmt.Errorf("%w (cleanup after the failure also failed: %w)", err, errors.Join(rollbackErrs...))
		}
	}()

	// Create the project if configured
	if w.cfg.Project != nil {
		projectName := w.cfg.Project.Name
		if projectName == "" {
			return fmt.Errorf("project name cannot be empty")
		}

		adopt := false
		if w.reuseExisting {
			_, _, lookupErr := w.server.GetProject(projectName)
			if adopt, err = existing(lookupErr); err != nil {
				return fmt.Errorf("failed to look up project %s: %w", projectName, err)
			}
		}
		if !adopt {
			projectConfig := suiteProjectConfig(w.cfg.Project.Config)
			// CreateProject's error names the project already
			if err := CreateProject(ctx, w.server, projectName, projectConfig, w.cfg.Project.Description); err != nil {
				return err
			}
			undo = append(undo, func() error {
				return DeleteProject(ctx, unscoped.UseProject(DefaultProject), projectName)
			})
		}
		w.resources = append(w.resources, platformResource{kind: resourceProject, name: projectName, created: !adopt})

		// Ensure the default profile exists in the project
		if err := EnsureDefaultProfile(ctx, w.server, projectName); err != nil {
			return fmt.Errorf("failed to ensure default profile in project %s: %w", projectName, err)
		}

		// Set the project name so subsequent operations use this project
		w.projectName = projectName
		// Update server to use the project
		w.server = w.server.UseProject(projectName)
	}

	// Create the networks
	for _, net := range w.cfg.Networks {
		// NAT defaults to true; nat: false yields an air-gapped bridge
		nat := net.Nat == nil || *net.Nat
		adopt := false
		if w.reuseExisting {
			_, _, lookupErr := w.server.GetNetwork(net.Name)
			if adopt, err = existing(lookupErr); err != nil {
				return fmt.Errorf("failed to look up network %s: %w", net.Name, err)
			}
		}
		if adopt {
			w.networkNamesToId[net.Name] = net.Name
		} else {
			if err := w.CreateNetwork(net.Name, net.Subnet, net.Gateway, nat,
				BridgeIPv6{Address: net.IPv6, StatefulDHCP: net.StatefulDHCPv6}); err != nil {
				return err
			}
			name := net.Name
			undo = append(undo, func() error { return w.RemoveNetwork(name) })
		}
		w.resources = append(w.resources, platformResource{kind: resourceNetwork, name: net.Name, created: !adopt})
	}

	// Create the profiles
	for _, profileCfg := range w.cfg.Profiles {
		profile := configToProfile(profileCfg)
		adopt := false
		if w.reuseExisting {
			_, _, lookupErr := w.server.GetProfile(profile.Name)
			if adopt, err = existing(lookupErr); err != nil {
				return fmt.Errorf("failed to look up profile %s: %w", profile.Name, err)
			}
		}
		if !adopt {
			if err := CreateProfile(ctx, w.server, profile); err != nil {
				return err
			}
			name := profile.Name
			undo = append(undo, func() error { return DeleteProfile(ctx, w.server, name) })
		}
		w.resources = append(w.resources, platformResource{kind: resourceProfile, name: profile.Name, created: !adopt})
	}

	return nil
}

// Teardown removes the suite's profiles, networks and project, in that
// order (the reverse of Setup's). Resources that no longer exist count as
// already removed rather than failing the rest of the teardown.
//
// After a Setup it removes what Setup created, and what it adopted only
// when SetRemoveAdopted is on. Without a Setup before it, as under
// --teardown-only, it removes every configured resource, in the suite's
// project.
func (w *Wrapper) Teardown() error {
	if w.cfg == nil {
		return nil
	}
	if !w.setupRan {
		return w.teardownConfigured()
	}

	for i := len(w.resources) - 1; i >= 0; i-- {
		r := w.resources[i]
		if !r.created && !w.removeAdopted {
			continue
		}
		if err := w.removeResource(w.server, r); err != nil {
			return err
		}
	}
	return nil
}

// teardownConfigured removes every configured resource when no Setup ran.
// The profiles live in the suite's project and are deleted there; if the
// project no longer exists they went with it, and the networks, which live
// in the default project unless the project has its own, are deleted
// there.
func (w *Wrapper) teardownConfigured() error {
	server := w.server
	profilesGone := false
	var resources []platformResource
	if w.cfg.Project != nil && w.cfg.Project.Name != "" {
		_, _, lookupErr := w.server.GetProject(w.cfg.Project.Name)
		found, err := existing(lookupErr)
		if err != nil {
			return fmt.Errorf("failed to look up project %s: %w", w.cfg.Project.Name, err)
		}
		if found {
			server = w.server.UseProject(w.cfg.Project.Name)
			resources = append(resources, platformResource{kind: resourceProject, name: w.cfg.Project.Name})
		} else {
			profilesGone = true
		}
	}
	for _, net := range w.cfg.Networks {
		resources = append(resources, platformResource{kind: resourceNetwork, name: net.Name})
	}
	if !profilesGone {
		for _, profile := range w.cfg.Profiles {
			resources = append(resources, platformResource{kind: resourceProfile, name: profile.Name})
		}
	}

	for i := len(resources) - 1; i >= 0; i-- {
		if err := w.removeResource(server, resources[i]); err != nil {
			return err
		}
	}
	return nil
}

// removeResource deletes one resource through server, which is scoped to
// the suite's project. A resource that is already gone counts as removed.
func (w *Wrapper) removeResource(server lxd.InstanceServer, r platformResource) error {
	ctx := context.Background()
	switch r.kind {
	case resourceProfile:
		// The default profile belongs to the project, not the suite
		if r.name == DefaultProject {
			return nil
		}
		if err := DeleteProfile(ctx, server, r.name); err != nil && !IsNotFound(err) {
			return err
		}
	case resourceNetwork:
		if err := DeleteNetwork(ctx, server, r.name); err != nil && !IsNotFound(err) {
			return fmt.Errorf("could not remove network: %w", err)
		}
		delete(w.networkNamesToId, r.name)
	case resourceProject:
		// Instances must be deleted by node teardown before this point;
		// LXD refuses to delete a project that still has any
		instances, err := server.UseProject(r.name).GetInstances(api.InstanceTypeAny)
		if err == nil && len(instances) > 0 {
			return fmt.Errorf("project %s still contains %d instance(s), cannot delete", r.name, len(instances))
		}
		if err := DeleteProject(ctx, server.UseProject(DefaultProject), r.name); err != nil && !IsNotFound(err) {
			return fmt.Errorf("failed to delete project %s: %w", r.name, err)
		}
	}
	return nil
}

// CreateInstance creates a new instance (container or VM)
func (w *Wrapper) CreateInstance(name, image string, instanceType InstanceType, options ...InstanceOption) error {
	ctx := context.Background()

	cfg := &InstanceConfig{
		Name:        name,
		Image:       image,
		Type:        instanceType,
		ImageServer: "https://images.linuxcontainers.org",
		Protocol:    "simplestreams",
	}

	// Apply options
	for _, opt := range options {
		opt(cfg)
	}

	// CreateInstance's error names the instance already
	if err := CreateInstance(ctx, w.server, cfg); err != nil {
		return err
	}

	w.instanceNamesToId[name] = name
	return nil
}

// StartInstance starts an instance
func (w *Wrapper) StartInstance(name string) error {
	ctx := context.Background()
	if err := StartInstance(ctx, w.server, name); err != nil {
		return fmt.Errorf("could not start instance: %w", err)
	}
	return nil
}

// StopInstance stops an instance
func (w *Wrapper) StopInstance(name string, force bool) error {
	ctx := context.Background()
	if err := StopInstance(ctx, w.server, name, force); err != nil {
		return fmt.Errorf("could not stop instance: %w", err)
	}
	return nil
}

// RestartInstance restarts an instance
func (w *Wrapper) RestartInstance(name string, force bool) error {
	ctx := context.Background()
	if err := RestartInstance(ctx, w.server, name, force); err != nil {
		return fmt.Errorf("could not restart instance: %w", err)
	}
	return nil
}

// RemoveInstance removes an instance
func (w *Wrapper) RemoveInstance(name string) error {
	ctx := context.Background()
	if err := DeleteInstance(ctx, w.server, name); err != nil {
		return fmt.Errorf("could not remove instance: %w", err)
	}
	delete(w.instanceNamesToId, name)
	return nil
}

// CreateNetwork creates a new bridge network. nat controls NAT on the bridge;
// pass false for air-gapped networks. ipv6 is the bridge's IPv6 setup, as
// CreateBridgeNetwork takes it.
func (w *Wrapper) CreateNetwork(name string, subnet string, gateway string, nat bool, ipv6 BridgeIPv6) error {
	ctx := context.Background()
	// Every error from CreateBridgeNetwork names the network already
	if err := CreateBridgeNetwork(ctx, w.server, name, subnet, gateway, nat, ipv6); err != nil {
		return err
	}
	w.networkNamesToId[name] = name
	return nil
}

// RemoveNetwork removes a network
func (w *Wrapper) RemoveNetwork(name string) error {
	ctx := context.Background()
	if err := DeleteNetwork(ctx, w.server, name); err != nil {
		return fmt.Errorf("could not remove network: %w", err)
	}
	delete(w.networkNamesToId, name)
	return nil
}

// ConnectInstanceToNetwork connects an instance to a network
func (w *Wrapper) ConnectInstanceToNetwork(instanceName, networkName, deviceName string) error {
	return w.ConnectInstanceToNetworkWithIP(instanceName, networkName, deviceName, "")
}

// ConnectInstanceToNetworkWithIP connects an instance to a network with an optional static IP address
func (w *Wrapper) ConnectInstanceToNetworkWithIP(instanceName, networkName, deviceName, ipAddress string) error {
	ctx := context.Background()
	if deviceName == "" {
		deviceName = "eth-" + networkName
	}
	return AttachNetworkToInstanceWithIP(ctx, w.server, instanceName, networkName, deviceName, ipAddress)
}

// DisconnectInstanceFromNetwork disconnects an instance from a network
func (w *Wrapper) DisconnectInstanceFromNetwork(instanceName, deviceName string) error {
	ctx := context.Background()
	return DetachNetworkFromInstance(ctx, w.server, instanceName, deviceName)
}

// ExecuteInInstance runs a command in an instance
func (w *Wrapper) ExecuteInInstance(instanceName, command string) (exitCode int, stdout, stderr io.Reader, err error) {
	var sout, serr bytes.Buffer

	// Use bash to execute the command
	cmd := []string{"/bin/bash", "-c", command}

	exitCode, err = ExecInInstance(w.server, instanceName, cmd, &sout, &serr)
	if err != nil {
		return -1, nil, nil, err
	}

	return exitCode, &sout, &serr, nil
}

// GetInstanceState returns the current state of an instance
func (w *Wrapper) GetInstanceState(name string) (string, error) {
	ctx := context.Background()
	state, _, err := GetInstanceState(ctx, w.server, name)
	if err != nil {
		return "", err
	}
	return state.Status, nil
}

// ListInstances returns a list of all instances
func (w *Wrapper) ListInstances() ([]string, error) {
	ctx := context.Background()
	instances, err := ListInstances(ctx, w.server, nil)
	if err != nil {
		return nil, err
	}

	names := make([]string, len(instances))
	for i, inst := range instances {
		names[i] = inst.Name
	}
	return names, nil
}

// CreateSnapshot creates a snapshot of an instance
func (w *Wrapper) CreateSnapshot(instanceName, snapshotName string, stateful bool) error {
	ctx := context.Background()
	return CreateInstanceSnapshot(ctx, w.server, instanceName, snapshotName, stateful)
}

// RestoreSnapshot rolls an instance back to a snapshot
func (w *Wrapper) RestoreSnapshot(instanceName, snapshotName string, stateful bool) error {
	ctx := context.Background()
	return RestoreInstanceSnapshot(ctx, w.server, instanceName, snapshotName, stateful)
}

// DeleteSnapshot deletes a snapshot
func (w *Wrapper) DeleteSnapshot(instanceName, snapshotName string) error {
	ctx := context.Background()
	return DeleteInstanceSnapshot(ctx, w.server, instanceName, snapshotName)
}

// InstanceOption is a function type that sets options for creating an instance
type InstanceOption func(*InstanceConfig)

// WithImageServer sets the image server URL
func WithImageServer(server string) InstanceOption {
	return func(c *InstanceConfig) {
		c.ImageServer = server
	}
}

// WithProtocol sets the protocol (lxd or simplestreams)
func WithProtocol(protocol string) InstanceOption {
	return func(c *InstanceConfig) {
		c.Protocol = protocol
	}
}

// WithProfiles sets the profiles to apply to the instance
func WithProfiles(profiles []string) InstanceOption {
	return func(c *InstanceConfig) {
		c.Profiles = profiles
	}
}

// WithConfig sets the instance configuration
func WithConfig(config map[string]string) InstanceOption {
	return func(c *InstanceConfig) {
		c.Config = config
	}
}

// WithDevices sets the devices for the instance
func WithDevices(devices map[string]Device) InstanceOption {
	return func(c *InstanceConfig) {
		c.Devices = devices
	}
}

// WithEphemeral sets whether the instance is ephemeral
func WithEphemeral(ephemeral bool) InstanceOption {
	return func(c *InstanceConfig) {
		c.Ephemeral = ephemeral
	}
}

// configToProfile converts a config.LxdProfileConfig to an lxd.Profile
func configToProfile(cfg *config.LxdProfileConfig) *Profile {
	devices := make(map[string]Device)
	for name, devCfg := range cfg.Devices {
		devices[name] = Device{
			Type: devCfg.Type,
			Path: devCfg.Path,
			Pool: devCfg.Pool,
			Name: devCfg.Name,
			Opts: devCfg.Opts,
		}
	}

	return &Profile{
		Name:        cfg.Name,
		Description: cfg.Description,
		Config:      cfg.Config,
		Devices:     devices,
	}
}
