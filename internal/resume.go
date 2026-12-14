package internal

import (
	"fmt"

	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/pkg/nodetypes"
)

// CleanupMode says which DART-owned resources, nodes and platform
// resources, a run removes when it ends, normally or after an error. User
// teardown steps run whatever the mode.
type CleanupMode string

const (
	// CleanupCreated removes what this run created. Nodes resumed from a
	// checkpoint and platform resources adopted from an earlier run are
	// kept. On a fresh run that is everything. The default.
	CleanupCreated CleanupMode = "created"
	// CleanupNone removes nothing, so a later run can --resume from the
	// nodes' checkpoints.
	CleanupNone CleanupMode = "none"
	// CleanupAll removes resumed nodes and adopted resources too.
	CleanupAll CleanupMode = "all"
)

// RunModes are the command-line choices that shape a run's lifecycle.
type RunModes struct {
	// Resume is the checkpoint to resume from; empty for a fresh run.
	Resume string
	// Cleanup is the --cleanup value as given; empty when not given.
	Cleanup      string
	SetupOnly    bool
	TeardownOnly bool
	Iterations   int
}

// ValidateRunModes rejects combinations of lifecycle flags that cannot
// mean what they say, and returns the cleanup mode, CleanupCreated when
// --cleanup is not given.
func ValidateRunModes(m RunModes) (CleanupMode, error) {
	mode := CleanupMode(m.Cleanup)
	switch mode {
	case "":
		mode = CleanupCreated
	case CleanupCreated, CleanupNone, CleanupAll:
	default:
		return "", fmt.Errorf("cleanup must be \"created\", \"none\" or \"all\" (got %q)", m.Cleanup)
	}

	switch {
	case m.TeardownOnly && m.Resume != "":
		return "", fmt.Errorf("--resume cannot be combined with --teardown-only, which runs no setup")
	case m.TeardownOnly && m.Cleanup != "":
		return "", fmt.Errorf("--cleanup does not apply to --teardown-only, which removes everything the suite configures")
	case m.SetupOnly && m.Cleanup != "":
		return "", fmt.Errorf("--cleanup does not apply to --setup-only, which keeps every node and resource")
	case mode == CleanupNone && m.Iterations > 1:
		return "", fmt.Errorf("--cleanup none cannot be used with --iterations above 1: " +
			"the second iteration would find the first one's nodes and resources still there")
	}
	return mode, nil
}

// PlanResume finds the checkpoint a --resume name refers to and checks a
// run can resume from it: every node the checkpoint snapshots must be able
// to resume, and the suite must not configure Docker resources, which
// cannot be adopted from an earlier run.
func PlanResume(cfg *config.Configuration, name string) (*config.ResumePoint, error) {
	if name == "" {
		return nil, nil
	}
	point, err := config.FindResumePoint(cfg.Setup, name)
	if err != nil {
		return nil, err
	}
	if cfg.Docker != nil {
		return nil, fmt.Errorf("--resume %q: resume supports LXD platforms only; remove the docker: block or run without --resume", name)
	}
	types := make(map[string]string, len(cfg.Nodes))
	for _, node := range cfg.Nodes {
		types[node.Name] = node.Type
	}
	for _, node := range point.Nodes {
		nodeType, ok := types[node]
		if !ok {
			return nil, fmt.Errorf("--resume %q: checkpoint node %q is not defined", name, node)
		}
		if !nodetypes.Supports(nodeType, nodetypes.CapabilityResume) {
			return nil, fmt.Errorf("--resume %q: node %q is a %s node, which cannot resume from a checkpoint (supported: %s)",
				name, node, nodeType, nodetypes.SupportingTypes(nodetypes.CapabilityResume))
		}
	}
	return point, nil
}
