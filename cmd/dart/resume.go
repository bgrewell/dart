package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/runrecord"
)

// resumeRef is what --resume names: a run record and, optionally, one of
// its checkpoints; without one, the last the run took.
type resumeRef struct {
	dir        string
	checkpoint string
}

// parseResume reads --resume's <record-dir>[#<checkpoint>]. The name is
// what follows the last #, so a directory may hold # itself when a
// checkpoint is named.
func parseResume(v string) (*resumeRef, error) {
	if v == "" {
		return nil, nil
	}
	ref := &resumeRef{dir: v}
	if i := strings.LastIndex(v, "#"); i >= 0 {
		ref.dir, ref.checkpoint = v[:i], v[i+1:]
		if !config.ValidCheckpointName(ref.checkpoint) {
			return nil, fmt.Errorf("--resume %s: %q is not a checkpoint name (%s)", v, ref.checkpoint, config.CheckpointNameRule)
		}
	}
	if ref.dir == "" {
		return nil, fmt.Errorf("--resume %s: name the run record's directory, as in --resume dart-artifacts/<run id>#<checkpoint>", v)
	}
	return ref, nil
}

// planResume checks that the run can resume from the checkpoint ref
// names, and says how: it refuses a run without an environment or
// against another environment, a record without that checkpoint, a
// definition or inputs that changed, and a node that no longer has the
// checkpoint's snapshot. It returns the warnings a person should see,
// such as sessions that start afresh.
func planResume(req runRequest, resolver *engine.Resolver) (*engine.Resume, []string, error) {
	ref := req.resume
	if req.environment == nil {
		return nil, nil, errors.New("--resume needs --env: a checkpoint restores the environment's nodes")
	}
	st, err := runrecord.ReadCheckpoint(ref.dir, ref.checkpoint)
	if err != nil {
		return nil, nil, fmt.Errorf("--resume: %w", err)
	}
	envID := req.environment.env.ID()
	if st.Environment != envID {
		was := "no environment"
		if st.Environment != "" {
			was = "environment " + st.Environment
		}
		return nil, nil, fmt.Errorf("cannot resume from checkpoint %s: it was taken against %s, not %s", st.Name, was, envID)
	}
	index, err := engine.ResumeIndex(req.plan, st, resolver.Inputs)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot resume from checkpoint %s of %s: %w", st.Name, ref.dir, err)
	}
	// The snapshots are checked last: it reaches the nodes' hosts
	later := append([]string{}, st.Later...)
	for _, ps := range req.plan.Steps[index+1:] {
		if c := ps.Step.Checkpoint; c != nil && !containsString(later, c.Name) {
			later = append(later, c.Name)
		}
	}
	env := req.environment.env
	env.ResumeFrom(&config.ResumePoint{Name: st.Name, Stateful: st.Stateful, Nodes: st.Nodes, LaterCheckpoints: later})
	if err := env.CheckResume(); err != nil {
		return nil, nil, err
	}
	record, err := filepath.Abs(ref.dir)
	if err != nil {
		record = ref.dir
	}
	var warnings []string
	for _, s := range engine.SessionsAcross(req.plan, index, req.reg) {
		warnings = append(warnings, fmt.Sprintf("session %s starts afresh: what the steps before checkpoint %s did in it, such as signing in, is not restored", s, st.Name))
	}
	return &engine.Resume{
		From:        engine.ResumedFrom{RunID: st.RunID, Record: record, Checkpoint: st.Name, Step: st.Step},
		Index:       index,
		Outputs:     st.Outputs,
		Observation: engine.CheckpointObservation(st.Name, st.Nodes, st.Stateful),
	}, warnings, nil
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
