package ifaces

// PlatformManager is an interface representing a platform-specific resource manager
// (e.g., Docker, LXD, Incus) that handles the setup and teardown of platform resources
// such as networks, images, and profiles. This abstraction allows the controller to
// manage multiple platforms without being coupled to any specific implementation.
type PlatformManager interface {
	// Configured returns true if the platform manager has been configured
	// with resources that need to be set up and torn down.
	Configured() bool

	// Setup creates and configures platform-specific resources (networks, images, profiles, etc.)
	// This is called before individual node setup.
	Setup() error

	// Teardown removes platform-specific resources created during Setup.
	// This is called after individual node teardown.
	Teardown() error

	// Name returns a human-readable name for this platform manager (e.g., "docker", "lxd")
	Name() string
}

// ResourceOwner is implemented by platform managers that can take over
// resources an earlier run left behind, as a resumed run needs, and keep
// track of which resources they created and which they adopted.
type ResourceOwner interface {
	// SetReuseExisting makes Setup adopt a resource that already exists
	// instead of failing on it. Off by default, so a fresh run never takes
	// over resources it does not own.
	SetReuseExisting(reuse bool)
	// SetRemoveAdopted makes Teardown remove adopted resources as well as
	// created ones. Off by default. It has no effect on a Teardown without
	// a Setup before it, which removes every configured resource.
	SetRemoveAdopted(remove bool)
	// Resources describes what Setup created and what it adopted, such as
	// "project dart-test", in creation order.
	Resources() (created, adopted []string)
}
