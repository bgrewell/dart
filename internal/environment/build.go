package environment

import (
	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/docker"
	"github.com/bgrewell/dart/internal/lxd"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
)

// DockerWrapper returns the Docker platform for cfg. It is created whether
// or not cfg configures Docker; Configured says whether it has anything to
// set up.
func DockerWrapper(cfg *config.Configuration) (*docker.Wrapper, error) {
	return docker.NewWrapper(cfg)
}

// LxdWrapper returns the LXD platform for cfg, or nil when cfg does not
// configure LXD.
func LxdWrapper(cfg *config.Configuration) (*lxd.Wrapper, error) {
	if cfg.Lxd == nil {
		return nil, nil
	}
	return lxd.NewWrapper(cfg.Lxd)
}

// Nodes creates cfg's nodes on the platforms given, either of which may be
// nil.
func Nodes(cfg *config.Configuration, dw *docker.Wrapper, lw *lxd.Wrapper) (map[string]ifaces.Node, error) {
	return nodetypes.CreateNodesWithWrappers(cfg.Nodes, dw, lw)
}

// Platforms lists the platforms given, in setup order, leaving out the nil
// ones.
func Platforms(dw *docker.Wrapper, lw *lxd.Wrapper) []ifaces.PlatformManager {
	var platforms []ifaces.PlatformManager
	if dw != nil {
		platforms = append(platforms, dw)
	}
	if lw != nil {
		platforms = append(platforms, lw)
	}
	return platforms
}
