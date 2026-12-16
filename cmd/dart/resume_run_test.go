package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/runrecord"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// snapLab is a lab whose nodes take snapshots and resume from them; the
// snapshots outlive a run, as an LXD instance's do.
type snapLab struct {
	*lab
	snaps map[string][]string
}

func newSnapLab() *snapLab { return &snapLab{lab: &lab{}, snaps: map[string][]string{}} }

type snapNode struct {
	*labNode
	s *snapLab
}

func (n *snapNode) Snapshot(name string, stateful bool) error {
	n.s.record(fmt.Sprintf("snapshot %s %s stateful=%v", n.name, name, stateful))
	n.s.mu.Lock()
	defer n.s.mu.Unlock()
	n.s.snaps[n.name] = append(n.s.snaps[n.name], name)
	return nil
}
func (n *snapNode) RestoreSnapshot(name string, _ bool) error {
	n.s.record("restore " + n.name + " " + name)
	return nil
}
func (n *snapNode) DeleteSnapshot(name string) error {
	n.s.record("delete-snapshot " + n.name + " " + name)
	n.s.mu.Lock()
	defer n.s.mu.Unlock()
	n.s.snaps[n.name] = slices.DeleteFunc(n.s.snaps[n.name], func(s string) bool { return s == name })
	return nil
}
func (n *snapNode) Snapshots() ([]string, error) {
	n.s.mu.Lock()
	defer n.s.mu.Unlock()
	return append([]string{}, n.s.snaps[n.name]...), nil
}
func (n *snapNode) ResumeCheck(o ifaces.ResumeOptions) error {
	n.s.record("check " + n.name + " " + o.Snapshot)
	have, _ := n.Snapshots()
	if !slices.Contains(have, o.Snapshot) {
		return fmt.Errorf("instance %q has no snapshot %q", n.name, o.Snapshot)
	}
	return nil
}
func (n *snapNode) Resume(o ifaces.ResumeOptions) error {
	n.s.record("resume " + n.name + " " + o.Snapshot)
	return nil
}

func (s *snapLab) build(cfg *config.Configuration) (map[string]ifaces.Node, []ifaces.PlatformManager, error) {
	s.record("build")
	nodes := map[string]ifaces.Node{}
	for _, n := range cfg.Nodes {
		nodes[n.Name] = &snapNode{labNode: &labNode{Node: nodetypes.NewLocalNode(n.Name, nil, "."), name: n.Name, l: s.lab}, s: s}
	}
	return nodes, []ifaces.PlatformManager{&labPlatform{l: s.lab}}, nil
}

func (s *snapLab) env() runEnv {
	e := localEnv(nil)
	e.buildEnv = s.build
	return e
}

// reset forgets the calls, keeping the snapshots, as between two runs.
func (s *snapLab) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = nil
}

// resumeProc writes to a file each time configure runs, so a test can
// tell whether it ran again.
func resumeProc(file string) string {
	return procHead + `inputs:
  greeting: { type: string, default: hi }
steps:
  - id: configure
    title: Configure
    action: { type: cli.exec, target: app, command: "echo {{input.greeting}} >> ` + file + `" }
  - id: stamp
    title: Stamp
    action: { type: cli.exec, target: app, command: "printf '{\"at\": \"42\"}'" }
    outputs: { at: $.at }
  - id: cp
    title: Checkpoint
    checkpoint: { name: base, nodes: [app] }
  - id: verify
    title: Verify
    action: { type: cli.exec, target: app, command: "echo at={{steps.stamp.outputs.at}}" }
    assert: [{ type: cli.contains, value: "at=42" }]
`
}

func resumeFiles(t *testing.T) (dir, envFile, proc, marker string) {
	dir = t.TempDir()
	marker = filepath.Join(dir, "configured")
	return dir, writeFile(t, dir, "lab.yaml", labEnv), writeFile(t, dir, "p.yaml", resumeProc(marker)), marker
}

func lines(t *testing.T, file string) int {
	t.Helper()
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	return strings.Count(string(data), "\n")
}

func labSecretEnv(s *snapLab) runEnv {
	env := s.env()
	env.lookupEnv = labSecret
	return env
}

func TestCheckpointAndResume(t *testing.T) {
	_, envFile, p, marker := resumeFiles(t)
	s := newSnapLab()
	first := filepath.Join(t.TempDir(), "first")
	code, stdout, stderr := runCLI(t, labSecretEnv(s), p, "--env", envFile, "--cleanup", "none", "--artifacts-dir", first, "--color", "never")
	require.Equal(t, 0, code, stdout+stderr)
	assert.Equal(t, []string{"snapshot app base stateful=false"}, s.callsOf("snapshot"))
	assert.Equal(t, 1, lines(t, marker))

	st, err := runrecord.ReadCheckpoint(first, "base")
	require.NoError(t, err)
	assert.Equal(t, "cp", st.Step)
	assert.Equal(t, 2, st.Index)
	assert.Equal(t, "lab", st.Environment)
	assert.Equal(t, []string{"app"}, st.Nodes)
	assert.Equal(t, map[string]any{"at": "42"}, st.Outputs["stamp"])
	require.Len(t, st.Steps, 3)
	assert.Equal(t, "configure", st.Steps[0].ID)
	assert.Contains(t, st.Inputs, "greeting")
	m, _ := checkRecord(t, first)
	assert.Nil(t, m.ResumedFrom)
	var listed bool
	for _, f := range m.Files {
		listed = listed || f.Path == "checkpoints/base.json"
	}
	assert.True(t, listed, "the manifest lists the checkpoint's file")

	for _, ref := range []string{first + "#base", first} {
		t.Run(ref, func(t *testing.T) {
			s.reset()
			again := filepath.Join(t.TempDir(), "again")
			code, stdout, stderr := runCLI(t, labSecretEnv(s), p, "--env", envFile, "--cleanup", "none", "--resume", ref, "--artifacts-dir", again, "--color", "never")
			require.Equal(t, 0, code, stdout+stderr)
			assert.Equal(t, 1, lines(t, marker), "configure did not run again")
			assert.Equal(t, []string{"check app base", "check app base"}, s.callsOf("check"), "checked at pre-flight and again before the restore")
			assert.Equal(t, []string{"resume app base"}, s.callsOf("resume"))
			assert.Equal(t, []string{"setup db"}, s.callsOf("setup db"), "a node outside the checkpoint is recreated")
			assert.Contains(t, stdout, "resumed")
			m, res := checkRecord(t, again)
			require.NotNil(t, m.ResumedFrom)
			assert.Equal(t, st.RunID, m.ResumedFrom.RunID)
			assert.Equal(t, "base", m.ResumedFrom.Checkpoint)
			abs, _ := filepath.Abs(first)
			assert.Equal(t, abs, m.ResumedFrom.Record)
			require.NotNil(t, res.ResumedFrom)
			var statuses []engine.StepStatus
			for _, sr := range res.Steps {
				statuses = append(statuses, sr.Status)
			}
			assert.Equal(t, []engine.StepStatus{engine.StepResumed, engine.StepResumed, engine.StepResumed, engine.StepPassed}, statuses)
			assert.Equal(t, engine.RunPassed, res.Status)
			junit, err := os.ReadFile(filepath.Join(again, "junit.xml"))
			require.NoError(t, err)
			assert.Contains(t, string(junit), "resumed: ran in the run this one resumed from")
		})
	}
}

// Anything that makes the resumed run differ from the one that took the
// checkpoint, before it, refuses the run with exit 2 and runs nothing.
func TestResumeRefusals(t *testing.T) {
	dir, envFile, p, marker := resumeFiles(t)
	s := newSnapLab()
	first := filepath.Join(t.TempDir(), "first")
	code, stdout, stderr := runCLI(t, labSecretEnv(s), p, "--env", envFile, "--cleanup", "none", "--artifacts-dir", first)
	require.Equal(t, 0, code, stdout+stderr)

	otherEnv := writeFile(t, dir, "other.yaml", strings.Replace(labEnv, "id: lab", "id: other", 1))
	changed := writeFile(t, dir, "changed.yaml", strings.Replace(resumeProc(marker), "printf '{", "printf  '{", 1))
	later := writeFile(t, dir, "later.yaml", strings.Replace(resumeProc(marker), "echo at=", "echo  at=", 1))
	moved := writeFile(t, dir, "moved.yaml", strings.Replace(resumeProc(marker), "    outputs: { at: $.at }\n", "    outputs: { at: $.at }\n  - id: extra\n    title: Extra\n    action: { type: cli.exec, target: app, command: \"true\" }\n", 1))
	other := writeFile(t, dir, "otherproc.yaml", strings.Replace(resumeProc(marker), "demo.p", "demo.q", 1))
	for _, tc := range []struct {
		name  string
		args  []string
		want  string
		snap  bool
		usage bool
	}{
		{"a step before the checkpoint changed", []string{changed, "--env", envFile, "--resume", first + "#base"}, `step stamp, before the checkpoint, has changed since the checkpoint was taken`, false, false},
		{"an input differs", []string{p, "--env", envFile, "--input", "greeting=yo", "--resume", first + "#base"}, "input greeting differs from the run that took the checkpoint", false, false},
		{"a step was added before the checkpoint", []string{moved, "--env", envFile, "--resume", first + "#base"}, "checkpoint base has moved", false, false},
		{"another procedure", []string{other, "--env", envFile, "--resume", first + "#base"}, "was taken by procedure demo.p, not demo.q", false, false},
		{"no environment", []string{p, "--resume", first + "#base"}, "--resume needs --env", false, true},
		{"another environment", []string{p, "--env", otherEnv, "--resume", first + "#base"}, "it was taken against environment lab, not other", false, false},
		{"no such checkpoint", []string{p, "--env", envFile, "--resume", first + "#nope"}, "took no checkpoint nope (it took base)", false, false},
		{"no record", []string{p, "--env", envFile, "--resume", filepath.Join(dir, "missing") + "#base"}, "no run record at " + filepath.Join(dir, "missing"), false, false},
		{"the snapshot is gone", []string{p, "--env", envFile, "--resume", first + "#base"}, `has no snapshot "base"`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.reset()
			if tc.snap {
				saved := s.snaps["app"]
				s.snaps["app"] = nil
				defer func() { s.snaps["app"] = saved }()
			}
			code, stdout, stderr := runCLI(t, labSecretEnv(s), tc.args...)
			assert.Equal(t, 2, code, stdout+stderr)
			assert.Contains(t, stderr, tc.want)
			if !tc.usage {
				assert.Contains(t, stderr, "nothing ran")
			}
			assert.Equal(t, 1, lines(t, marker), "nothing ran")
			assert.Empty(t, s.callsOf("setup"), "nothing was set up")
			assert.Empty(t, s.callsOf("resume"), "nothing was restored")
		})
	}

	// A change after the checkpoint is what resuming is for
	s.reset()
	code, stdout, stderr = runCLI(t, labSecretEnv(s), later, "--env", envFile, "--resume", first+"#base")
	assert.Equal(t, 0, code, stdout+stderr)
}

func TestParseResume(t *testing.T) {
	for _, tc := range []struct {
		in, dir, cp, err string
	}{
		{in: ""},
		{in: "dart-artifacts/r1", dir: "dart-artifacts/r1"},
		{in: "dart-artifacts/r1#base", dir: "dart-artifacts/r1", cp: "base"},
		{in: "a#b/r1#base", dir: "a#b/r1", cp: "base"},
		{in: "r1#", err: "is not a checkpoint name"},
		{in: "r1#bad name", err: "is not a checkpoint name"},
		{in: "#base", err: "name the run record's directory"},
	} {
		t.Run(tc.in, func(t *testing.T) {
			ref, err := parseResume(tc.in)
			if tc.err != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.err)
				return
			}
			require.NoError(t, err)
			if tc.in == "" {
				assert.Nil(t, ref)
				return
			}
			assert.Equal(t, tc.dir, ref.dir)
			assert.Equal(t, tc.cp, ref.checkpoint)
		})
	}
}

// dart test resumes one case, named by id, from the suite's record.
func TestTestResumesOneCase(t *testing.T) {
	dir, envFile, _, marker := resumeFiles(t)
	writeFile(t, dir, "suite.yaml", "version: 1\nkind: suite\nid: s.lab\ntitle: Lab\ncases:\n  - { id: one, procedure: demo.p }\n  - { id: two, procedure: demo.p }\n")
	s := newSnapLab()
	env := labSecretEnv(s)
	first := filepath.Join(t.TempDir(), "suite")
	code, stdout, stderr := testCLI(t, context.Background(), env, filepath.Join(dir, "suite.yaml"), "--path", dir, "--env", envFile, "--cleanup", "none", "--case", "one", "--artifacts-dir", first)
	require.Equal(t, 0, code, stdout+stderr)
	require.Equal(t, 1, lines(t, marker))

	for _, args := range [][]string{
		{"--resume", first + "#base"},
		{"--case", "one", "--case", "two", "--resume", first + "#base"},
	} {
		code, _, stderr := testCLI(t, context.Background(), env, append([]string{filepath.Join(dir, "suite.yaml"), "--path", dir, "--env", envFile}, args...)...)
		assert.Equal(t, 2, code)
		assert.Contains(t, stderr, "--resume resumes one case: name it with --case <case id>")
	}

	// A case that took no checkpoint refuses the suite, with nothing run
	s.reset()
	code, _, stderr = testCLI(t, context.Background(), env, filepath.Join(dir, "suite.yaml"), "--path", dir, "--env", envFile, "--case", "two", "--resume", first+"#base")
	assert.Equal(t, 2, code)
	assert.Contains(t, stderr, "took no checkpoint")
	assert.Empty(t, s.callsOf("setup"))

	s.reset()
	again := filepath.Join(t.TempDir(), "again")
	code, stdout, stderr = testCLI(t, context.Background(), env, filepath.Join(dir, "suite.yaml"), "--path", dir, "--env", envFile, "--case", "one", "--resume", first+"#base", "--artifacts-dir", again)
	require.Equal(t, 0, code, stdout+stderr)
	assert.Equal(t, 1, lines(t, marker), "configure did not run again")
	assert.Equal(t, []string{"resume app base"}, s.callsOf("resume"))
	_, res, _ := checkSuiteRecord(t, again)
	require.Len(t, res.Cases, 1)
	data, err := os.ReadFile(filepath.Join(res.Cases[0].RunDir, "results.json"))
	require.NoError(t, err)
	var cres engine.RunResult
	require.NoError(t, json.Unmarshal(data, &cres))
	require.NotNil(t, cres.ResumedFrom)
	assert.Equal(t, engine.StepResumed, cres.Steps[0].Status)
	assert.Equal(t, engine.StepPassed, cres.Steps[3].Status)
}

// A checkpoint whose state cannot be saved fails its step: a later run
// could not resume from it.
func TestCheckpointNotSavedWithoutSnapshot(t *testing.T) {
	_, envFile, p, _ := resumeFiles(t)
	l := &lab{}
	env := l.env()
	env.lookupEnv = labSecret
	code, stdout, stderr := runCLI(t, env, p, "--env", envFile)
	assert.Equal(t, 5, code, stdout+stderr)
	assert.Contains(t, stdout, "does not support snapshots")
}
