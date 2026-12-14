package lxd

import (
	"context"
	"fmt"

	lxd "github.com/canonical/lxd/client"
	"github.com/canonical/lxd/shared/api"
)

// ListProjects returns a list of all projects
func ListProjects(ctx context.Context, server lxd.InstanceServer) ([]api.Project, error) {
	projects, err := server.GetProjects()
	if err != nil {
		return nil, fmt.Errorf("failed to list projects: %w", err)
	}
	return projects, nil
}

// GetProject retrieves a specific project by name
func GetProject(ctx context.Context, server lxd.InstanceServer, name string) (*api.Project, string, error) {
	project, etag, err := server.GetProject(name)
	if err != nil {
		return nil, "", fmt.Errorf("failed to get project %s: %w", name, err)
	}
	return project, etag, nil
}

// suiteProjectConfig returns a copy of a suite's project config with
// features.networks defaulted to "false". DART creates its networks as
// bridges, and LXD accepts only OVN networks in a project that has its own
// networks; with "false" the project uses the default project's networks,
// so DART's bridges and the host's default bridge (which the default
// profile's NIC points at) are both usable. "true" is only useful with OVN
// networks set up outside DART, so it is kept only when the suite sets it.
// Keys the suite sets are kept, and the other defaults are left to
// CreateProject.
func suiteProjectConfig(config map[string]string) map[string]string {
	out := make(map[string]string, len(config)+1)
	for k, v := range config {
		out[k] = v
	}
	if _, ok := out["features.networks"]; !ok {
		out["features.networks"] = "false"
	}
	return out
}

// CreateProject creates a new project with the given name and configuration
func CreateProject(ctx context.Context, server lxd.InstanceServer, name string, config map[string]string, description string) error {
	if config == nil {
		config = make(map[string]string)
	}

	// Set default project features if not specified
	if _, ok := config["features.images"]; !ok {
		config["features.images"] = "true"
	}
	if _, ok := config["features.profiles"]; !ok {
		config["features.profiles"] = "true"
	}
	if _, ok := config["features.storage.volumes"]; !ok {
		config["features.storage.volumes"] = "true"
	}
	if _, ok := config["features.networks"]; !ok {
		config["features.networks"] = "true"
	}

	req := api.ProjectsPost{
		Name: name,
		ProjectPut: api.ProjectPut{
			Description: description,
			Config:      config,
		},
	}

	err := server.CreateProject(req)
	if err != nil {
		return fmt.Errorf("failed to create project %s: %w", name, err)
	}

	return nil
}

// UpdateProject updates an existing project configuration
func UpdateProject(ctx context.Context, server lxd.InstanceServer, name string, config map[string]string, description string, etag string) error {
	project, currentEtag, err := server.GetProject(name)
	if err != nil {
		return fmt.Errorf("failed to get project %s for update: %w", name, err)
	}

	if etag != "" {
		currentEtag = etag
	}

	// Merge config
	for k, v := range config {
		project.Config[k] = v
	}

	if description != "" {
		project.Description = description
	}

	err = server.UpdateProject(name, project.Writable(), currentEtag)
	if err != nil {
		return fmt.Errorf("failed to update project %s: %w", name, err)
	}

	return nil
}

// DeleteProject deletes a project
func DeleteProject(ctx context.Context, server lxd.InstanceServer, name string) error {
	// force=false reproduces the pre-upgrade request; DeleteProject is now
	// asynchronous and its operation must be waited on
	op, err := server.DeleteProject(name, false)
	if err != nil {
		return fmt.Errorf("failed to delete project %s: %w", name, err)
	}
	if err := op.Wait(); err != nil {
		return fmt.Errorf("failed to delete project %s: %w", name, err)
	}
	return nil
}

// CopyProfileToProject copies a profile from one project to another
// This is useful for copying the default profile when creating new projects
func CopyProfileToProject(ctx context.Context, server lxd.InstanceServer, sourceProject, targetProject, profileName string) error {
	// Use the target project context to check if profile already exists
	targetServer := server.UseProject(targetProject)
	_, _, err := targetServer.GetProfile(profileName)
	if err == nil {
		// Profile already exists, no need to copy
		return nil
	}

	// Use the source project context to get the profile
	sourceServer := server.UseProject(sourceProject)
	profile, _, err := sourceServer.GetProfile(profileName)
	if err != nil {
		return fmt.Errorf("failed to get profile %s from project %s: %w", profileName, sourceProject, err)
	}

	// Create the profile in the target project
	req := api.ProfilesPost{
		Name: profileName,
		ProfilePut: api.ProfilePut{
			Description: profile.Description,
			Config:      profile.Config,
			Devices:     profile.Devices,
		},
	}

	err = targetServer.CreateProfile(req)
	if err != nil {
		return fmt.Errorf("failed to create profile %s in project %s: %w", profileName, targetProject, err)
	}

	return nil
}

// EnsureDefaultProfile makes sure a project's default profile can create
// instances. A project with features.profiles=true gets its own default
// profile: LXD creates it empty, with no root disk, so every instance would
// fail with "No root disk device found". When the profile is missing or
// empty, it is filled from the default project's default profile. A default
// profile that already has devices or config was set up deliberately and is
// left alone.
func EnsureDefaultProfile(ctx context.Context, server lxd.InstanceServer, projectName string) error {
	projectServer := server.UseProject(projectName)

	current, etag, err := projectServer.GetProfile(DefaultProject)
	exists := err == nil
	if exists && (len(current.Devices) > 0 || len(current.Config) > 0) {
		return nil
	}

	source, _, err := server.UseProject(DefaultProject).GetProfile(DefaultProject)
	if err != nil {
		return fmt.Errorf("failed to get profile %s from project %s: %w", DefaultProject, DefaultProject, err)
	}
	ownNetworks, err := projectHasOwnNetworks(server, projectName)
	if err != nil {
		return err
	}
	put := api.ProfilePut{
		Description: source.Description,
		Config:      source.Config,
		Devices:     profileDevicesForProject(source.Devices, ownNetworks),
	}

	if !exists {
		if err := projectServer.CreateProfile(api.ProfilesPost{Name: DefaultProject, ProfilePut: put}); err != nil {
			return fmt.Errorf("failed to create profile %s in project %s: %w", DefaultProject, projectName, err)
		}
		return nil
	}
	if current.Description != "" {
		put.Description = current.Description
	}
	op, err := projectServer.UpdateProfile(DefaultProject, put, etag)
	if err == nil {
		err = op.Wait()
	}
	if err != nil {
		return fmt.Errorf("failed to populate profile %s in project %s: %w", DefaultProject, projectName, err)
	}
	return nil
}

// projectHasOwnNetworks reports whether a project has features.networks
// enabled, so that networks are looked up in the project rather than in the
// default project.
func projectHasOwnNetworks(server lxd.InstanceServer, projectName string) (bool, error) {
	project, _, err := server.UseProject(DefaultProject).GetProject(projectName)
	if err != nil {
		return false, fmt.Errorf("failed to get project %s: %w", projectName, err)
	}
	return project.Config["features.networks"] == "true", nil
}

// profileDevicesForProject copies profile devices for use in another
// project. In a project with its own networks, a nic device whose network:
// names one of the default project's networks is left out: the name does
// not resolve there, and LXD allows only OVN networks in such projects, so
// the profile could not be saved. Nodes attach their NICs through their
// networks: option instead.
func profileDevicesForProject(devices map[string]map[string]string, ownNetworks bool) map[string]map[string]string {
	out := make(map[string]map[string]string, len(devices))
	for name, dev := range devices {
		if ownNetworks && dev["type"] == "nic" && dev["network"] != "" {
			continue
		}
		copied := make(map[string]string, len(dev))
		for k, v := range dev {
			copied[k] = v
		}
		out[name] = copied
	}
	return out
}
