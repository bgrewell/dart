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
func (w *Wrapper) Setup() (err error) {
	if w.cfg == nil {
		return nil
	}

	ctx := context.Background()
	unscoped := w.server
	var undo []func() error
	defer func() {
		if err == nil {
			return
		}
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

		// Create the project
		projectConfig := suiteProjectConfig(w.cfg.Project.Config, len(w.cfg.Networks) > 0)
		if err := CreateProject(ctx, w.server, projectName, projectConfig, w.cfg.Project.Description); err != nil {
			return fmt.Errorf("failed to create project %s: %w", projectName, err)
		}
		undo = append(undo, func() error {
			return DeleteProject(ctx, unscoped.UseProject(DefaultProject), projectName)
		})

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
		if err := w.CreateNetwork(net.Name, net.Subnet, net.Gateway, nat,
			BridgeIPv6{Address: net.IPv6, StatefulDHCP: net.StatefulDHCPv6}); err != nil {
			return err
		}
		name := net.Name
		undo = append(undo, func() error { return w.RemoveNetwork(name) })
	}

	// Create the profiles
	for _, profileCfg := range w.cfg.Profiles {
		profile := configToProfile(profileCfg)
		if err := CreateProfile(ctx, w.server, profile); err != nil {
			return err
		}
		name := profile.Name
		undo = append(undo, func() error { return DeleteProfile(ctx, w.server, name) })
	}

	return nil
}

// Teardown removes the profiles and networks created by the wrapper, in
// reverse creation order (profiles may reference networks). Resources that
// no longer exist — a partial setup, or a previous run's cleanup — count
// as already removed rather than failing the remaining teardown.
func (w *Wrapper) Teardown() error {
	if w.cfg == nil {
		return nil
	}

	ctx := context.Background()

	// Remove the profiles first (skip default profiles)
	for _, profile := range w.cfg.Profiles {
		if profile.Name != "default" {
			if err := DeleteProfile(ctx, w.server, profile.Name); err != nil && !IsNotFound(err) {
				return err
			}
		}
	}

	// Remove the networks
	for _, net := range w.cfg.Networks {
		if err := w.RemoveNetwork(net.Name); err != nil && !IsNotFound(err) {
			return err
		}
	}

	// Delete the project if it was created
	if w.projectName != "" {
		// Note: Instances should be deleted by node teardown before this point.
		// If instances remain, project deletion may fail. Callers should ensure
		// all nodes are properly torn down before calling wrapper.Teardown().
		projectServer := w.server.UseProject(w.projectName)
		instances, err := projectServer.GetInstances(api.InstanceTypeAny)
		if err == nil && len(instances) > 0 {
			// Return an error indicating the project is not empty
			// This allows callers to handle the situation appropriately
			return fmt.Errorf("project %s still contains %d instance(s), cannot delete", w.projectName, len(instances))
		}

		// Switch back to default project before deleting
		defaultServer := w.server.UseProject(DefaultProject)
		if err := DeleteProject(ctx, defaultServer, w.projectName); err != nil {
			return fmt.Errorf("failed to delete project %s: %w", w.projectName, err)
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

	if err := CreateInstance(ctx, w.server, cfg); err != nil {
		return fmt.Errorf("could not create instance: %w", err)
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
	if err := CreateBridgeNetwork(ctx, w.server, name, subnet, gateway, nat, ipv6); err != nil {
		return fmt.Errorf("could not create network: %w", err)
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
