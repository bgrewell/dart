package procedure

import (
	"fmt"

	"github.com/bgrewell/dart/internal/config"
)

// LocalNode is the node a step runs on when it names none: this host,
// which no checkpoint can snapshot.
const LocalNode = "local"

// checkpoints checks each checkpoint step: a name a snapshot can take,
// as legacy checkpoints' are, used once in the procedure; literal nodes,
// each named once and none of them this host; and nothing a checkpoint
// does not do, as it observes nothing.
func (v *procValidator) checkpoints() {
	names := map[string]string{}
	for _, s := range v.proc.Steps {
		c := s.Checkpoint
		if c == nil {
			continue
		}
		what := fmt.Sprintf("checkpoint of step %q", s.ID)
		switch {
		case c.Name == "":
			// the parser reports it
		case HasReferences(c.Name):
			v.errorf(c.NamePos, "%s: name %q cannot be a reference: a run resumes from it by name, before anything is resolved", what, c.Name)
		case !config.ValidCheckpointName(c.Name):
			v.errorf(c.NamePos, "%s: name %q is not valid: %s", what, c.Name, config.CheckpointNameRule)
		case names[c.Name] != "":
			v.errorf(c.NamePos, "%s: name %q is already used by step %q; each checkpoint needs its own name so --resume can find it", what, c.Name, names[c.Name])
		default:
			names[c.Name] = s.ID
		}
		seen := map[string]bool{}
		for _, n := range c.Nodes {
			switch {
			case HasReferences(n.Value):
				v.errorf(n.Pos, "%s: node %q cannot be a reference: name one of the environment's nodes", what, n.Value)
			case n.Value == LocalNode:
				v.errorf(n.Pos, "%s: node local is this host, which cannot be snapshotted: name the environment's nodes", what)
			case seen[n.Value]:
				v.errorf(n.Pos, "%s names node %q twice", what, n.Value)
			}
			seen[n.Value] = true
		}
		for _, k := range []struct {
			set  bool
			name string
		}{{len(s.Assert) > 0, "assert"}, {s.Decide != nil, "decide"}, {len(s.Outputs) > 0, "outputs"}, {s.Capture != nil, "capture"}} {
			if k.set {
				v.errorf(s.Pos, "step %q is a checkpoint and cannot have %s: a checkpoint observes nothing", s.ID, k.name)
			}
		}
	}
}
