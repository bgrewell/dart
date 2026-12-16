package config

import (
	"fmt"
	"regexp"
	"slices"
)

// StepTypeCheckpoint is the setup step type that snapshots its nodes under
// a name a later run can resume from with --resume.
const StepTypeCheckpoint = "checkpoint"

// checkpointNameRe accepts names that are valid LXD snapshot names and
// safe on a command line: a letter or digit, then letters, digits, '.',
// '_' or '-', at most 63 characters. Templates are excluded on purpose: a
// checkpoint must be known before any fact is gathered.
var checkpointNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// CheckpointNameRule says what a checkpoint name may be, for messages.
const CheckpointNameRule = "use letters, digits, '.', '_' and '-', starting with a letter or digit, at most 63 characters"

// ValidCheckpointName reports whether name is a usable checkpoint name:
// a valid snapshot name that is safe on a command line. Procedures' and
// legacy suites' checkpoints follow the same rule.
func ValidCheckpointName(name string) bool {
	return checkpointNameRe.MatchString(name)
}

// CheckpointName returns the checkpoint name of a checkpoint step, and
// false for any other step or a checkpoint without a usable name.
func CheckpointName(step *StepConfig) (string, bool) {
	if step == nil || step.Step.Type != StepTypeCheckpoint {
		return "", false
	}
	name, ok := step.Step.Options["name"].(string)
	return name, ok && name != ""
}

// optionLoc is where an option is written, falling back to the step.
func optionLoc(step *StepConfig, key string) SourceLocation {
	if loc, ok := step.OptionLocs[key]; ok {
		return loc
	}
	return step.Loc
}

// validateCheckpoints applies the rules checkpoints need before anything
// runs: they are setup steps, each has a valid name, and no name is used by
// two setup entries, since --resume picks the entry by name.
func validateCheckpoints(cfg *Configuration) error {
	for _, step := range cfg.Teardown {
		if step.Step.Type == StepTypeCheckpoint {
			return &ConfigError{
				Message:  fmt.Sprintf("teardown step %q is a checkpoint; checkpoint steps belong in setup", step.Name),
				Location: step.Step.TypeLoc,
			}
		}
	}
	for _, test := range cfg.Tests {
		if test.Type == StepTypeCheckpoint {
			return &ConfigError{
				Message:  fmt.Sprintf("test %q has type checkpoint; checkpoint is a setup step type", test.Name),
				Location: test.TypeLoc,
			}
		}
	}

	seen := map[string]string{}
	for _, step := range cfg.Setup {
		if step.Step.Type != StepTypeCheckpoint {
			continue
		}
		raw, present := step.Step.Options["name"]
		name, isString := raw.(string)
		switch {
		case !present || raw == nil || (isString && name == ""):
			return &ConfigError{
				Message:  fmt.Sprintf("checkpoint step %q needs a name option", step.Name),
				Location: step.Loc,
			}
		case !isString:
			return &ConfigError{
				Message:  fmt.Sprintf("checkpoint name must be a string in step %q (got %T)", step.Name, raw),
				Location: optionLoc(step, "name"),
			}
		case !checkpointNameRe.MatchString(name):
			return &ConfigError{
				Message: fmt.Sprintf("checkpoint name %q in step %q is not valid: use letters, digits, '.', '_' and '-', "+
					"starting with a letter or digit, at most 63 characters", name, step.Name),
				Location: optionLoc(step, "name"),
			}
		}
		if raw, ok := step.Step.Options["stateful"]; ok {
			if _, isBool := raw.(bool); !isBool {
				return &ConfigError{
					Message:  fmt.Sprintf("stateful must be a boolean in step %q (got %T)", step.Name, raw),
					Location: optionLoc(step, "stateful"),
				}
			}
		}
		if first, dup := seen[name]; dup {
			return &ConfigError{
				Message: fmt.Sprintf("checkpoint name %q in step %q is already used by step %q; "+
					"each checkpoint needs its own name so --resume can find it", name, step.Name, first),
				Location: optionLoc(step, "name"),
			}
		}
		seen[name] = step.Name
	}
	return nil
}

// ResumePoint describes the setup entry a --resume name refers to.
type ResumePoint struct {
	// Name is the checkpoint name.
	Name string
	// Stateful is the checkpoint's stateful option.
	Stateful bool
	// Nodes are the nodes the entry snapshots, in order.
	Nodes []string
	// LastIndex is the index in Setup of the entry's last expanded copy;
	// setup steps up to and including it are skipped on a resumed run.
	LastIndex int
	// LaterCheckpoints are the names of the checkpoints after this one in
	// setup order.
	LaterCheckpoints []string
	// Owner is what the checkpoints belong to, for messages: "procedure"
	// for a procedure's; empty means a legacy suite's.
	Owner string
}

// FindResumePoint locates the checkpoint called name in expanded setup
// steps. Copies of one entry are contiguous, as expansion leaves them.
// The error lists the checkpoints that exist.
func FindResumePoint(setup []*StepConfig, name string) (*ResumePoint, error) {
	var point *ResumePoint
	var available []string
	for i, step := range setup {
		cp, ok := CheckpointName(step)
		if !ok {
			continue
		}
		if len(available) == 0 || available[len(available)-1] != cp {
			available = append(available, cp)
		}
		if cp != name {
			continue
		}
		if point == nil {
			stateful, _ := step.Step.Options["stateful"].(bool)
			point = &ResumePoint{Name: name, Stateful: stateful}
		}
		point.Nodes = append(point.Nodes, step.Node...)
		point.LastIndex = i
	}
	if point != nil {
		for _, step := range setup[point.LastIndex+1:] {
			if cp, ok := CheckpointName(step); ok && !slices.Contains(point.LaterCheckpoints, cp) {
				point.LaterCheckpoints = append(point.LaterCheckpoints, cp)
			}
		}
		return point, nil
	}
	if len(available) == 0 {
		return nil, fmt.Errorf("--resume %q: the suite has no checkpoint steps; add a checkpoint step to setup and run once with --cleanup none", name)
	}
	return nil, fmt.Errorf("--resume %q: no checkpoint with that name; available checkpoints: %s", name, quotedList(available))
}

func quotedList(items []string) string {
	out := ""
	for i, s := range items {
		if i > 0 {
			out += ", "
		}
		out += fmt.Sprintf("%q", s)
	}
	return out
}
