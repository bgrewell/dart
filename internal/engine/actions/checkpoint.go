package actions

import (
	"context"
	"errors"
	"fmt"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/pkg/nodetypes"
	"github.com/bgrewell/dart/pkg/steptypes"
)

// checkpointTake is the internal action a checkpoint step runs: it
// snapshots each of its nodes, in order, as a legacy checkpoint does.
func checkpointTake(t targets, types map[string]string) engine.Action {
	return engine.Action{
		Name:        engine.CheckpointAction,
		Internal:    true,
		Description: "Snapshot nodes under a checkpoint's name, so a later run can resume after it.",
		Observes:    "checkpoint",
		Params: []engine.Param{
			{Name: "name", Type: engine.ParamString, Required: true, Description: "The snapshots' name."},
			{Name: "nodes", Type: engine.ParamAny, Required: true, Description: "The nodes to snapshot."},
			{Name: "stateful", Type: engine.ParamBool, Description: "Snapshot memory as well as disk (default false)."},
		},
		Preflight: func(p engine.Params, _ map[string]bool) []error {
			nodes, err := checkpointNodes(p)
			if err != nil {
				return []error{err}
			}
			var errs []error
			for _, n := range nodes {
				if err := t.defined(n); err != nil {
					errs = append(errs, err)
					continue
				}
				typ, ok := types[n]
				if ok && !nodetypes.Supports(typ, nodetypes.CapabilitySnapshot) {
					errs = append(errs, fmt.Errorf("node %s is of type %s, which cannot take snapshots, so it cannot be checkpointed (supported: %s)",
						n, typ, nodetypes.SupportingTypes(nodetypes.CapabilitySnapshot)))
				}
			}
			return errs
		},
		Run: func(ctx context.Context, _ engine.StepContext, p engine.Params) (*engine.Observation, error) {
			name, err := p.String("name", "")
			if err != nil {
				return nil, err
			}
			stateful, err := p.Bool("stateful", false)
			if err != nil {
				return nil, err
			}
			nodes, err := checkpointNodes(p)
			if err != nil {
				return nil, err
			}
			for _, n := range nodes {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				node, err := t.node(n)
				if err != nil {
					return nil, err
				}
				if err := steptypes.TakeCheckpoint(node, name, stateful, nil); err != nil {
					return nil, fmt.Errorf("node %s: %w", n, err)
				}
			}
			return engine.CheckpointObservation(name, nodes, stateful), nil
		},
	}
}

// checkpointNodes reads the nodes parameter: a list of node names.
func checkpointNodes(p engine.Params) ([]string, error) {
	raw, ok := p["nodes"].([]any)
	if !ok || len(raw) == 0 {
		return nil, errors.New("nodes must be a list of node names")
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		s, ok := v.(string)
		if !ok || s == "" {
			return nil, fmt.Errorf("nodes must be a list of node names, not %v", raw)
		}
		out = append(out, s)
	}
	return out, nil
}
