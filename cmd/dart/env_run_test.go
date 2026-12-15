package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/runrecord"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lab is a fake environment: its nodes run commands on this machine, and
// it records what was set up and torn down.
type lab struct {
	mu       sync.Mutex
	calls    []string
	setupErr map[string]error
	downErr  map[string]error
	buildErr error
	onSetup  func(name string)
}

func (l *lab) record(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, s)
}

func (l *lab) callsOf(prefix string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, c := range l.calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

type labNode struct {
	ifaces.Node
	name string
	l    *lab
}

func (n *labNode) Setup() error {
	n.l.record("setup " + n.name)
	if n.l.onSetup != nil {
		n.l.onSetup(n.name)
	}
	return n.l.setupErr[n.name]
}
func (n *labNode) Teardown() error { n.l.record("teardown " + n.name); return n.l.downErr[n.name] }
func (n *labNode) NetworkFacts() (map[string]string, error) {
	return map[string]string{"ipv4": "127.0.0.1", "secret_fact": "f4ct-S3cret"}, nil
}

type labPlatform struct{ l *lab }

func (p *labPlatform) Configured() bool { return true }
func (p *labPlatform) Setup() error     { p.l.record("setup platform"); return p.l.setupErr["platform"] }
func (p *labPlatform) Teardown() error {
	p.l.record("teardown platform")
	return p.l.downErr["platform"]
}
func (p *labPlatform) Name() string { return "lxd" }

func (l *lab) build(cfg *config.Configuration) (map[string]ifaces.Node, []ifaces.PlatformManager, error) {
	l.record("build")
	if l.buildErr != nil {
		return nil, nil, l.buildErr
	}
	nodes := map[string]ifaces.Node{}
	for _, n := range cfg.Nodes {
		nodes[n.Name] = &labNode{Node: nodetypes.NewLocalNode(n.Name, nil, "."), name: n.Name, l: l}
	}
	return nodes, []ifaces.PlatformManager{&labPlatform{l: l}}, nil
}

func (l *lab) env() runEnv {
	e := localEnv(nil)
	e.buildEnv = l.build
	return e
}

const labEnv = `version: 1
kind: environment
id: lab
title: The lab
nodes:
  - name: app
    type: lxd
    options: { image: "ubuntu:noble" }
  - name: db
    type: lxd
    options: { image: "ubuntu:noble" }
values:
  region: eu
  token: "{{secret.api_token}}"
`

const labProc = procHead + `steps:
  - id: on-app
    title: On app
    action: { type: cli.exec, target: app, command: "echo region={{env.region}} token={{env.token}}" }
    assert: [{ type: cli.contains, value: "region=" }]
  - id: reach
    title: Reach app
    action: { type: cli.exec, command: "echo {{env.nodes.app.ipv4}} {{env.nodes.app.secret_fact}}" }
    assert: [{ type: cli.contains, value: "127.0.0.1" }]
`

// labSecret is DART's environment for the lab: the api_token secret.
func labSecret(k string) (string, bool) {
	if k == "DART_SECRET_API_TOKEN" {
		return "t0ken-S3cret", true
	}
	return "", false
}

func labFiles(t *testing.T) (dir, env, proc string) {
	dir = t.TempDir()
	return dir, writeFile(t, dir, "lab.yaml", labEnv), writeFile(t, dir, "p.yaml", labProc)
}

func TestRunAgainstEnvironment(t *testing.T) {
	_, envFile, p := labFiles(t)
	l := &lab{}
	env := l.env()
	env.lookupEnv = func(k string) (string, bool) {
		if k == "DART_SECRET_API_TOKEN" {
			return "t0ken-S3cret", true
		}
		return "", false
	}
	run := filepath.Join(t.TempDir(), "rec")
	code, stdout, stderr := runCLI(t, env, p, "--env", envFile, "--env-value", "region=us", "--artifacts-dir", run, "--color", "never")
	require.Equal(t, 0, code, stdout+stderr)
	assert.Equal(t, []string{"build", "setup platform", "setup app", "setup db", "teardown app", "teardown db", "teardown platform"}, l.calls)
	assert.Contains(t, stdout, "environment set up: ✓ lxd platform, ✓ app, ✓ db")
	assert.Contains(t, stdout, "environment cleaned up: ✓ app, ✓ db, ✓ lxd platform")
	assert.NotContains(t, stdout, "kept")

	m, res := checkRecord(t, run)
	require.NotNil(t, res.Environment)
	assert.Equal(t, engine.EnvPassed, res.Environment.Setup.Status)
	assert.Equal(t, engine.EnvPassed, res.Environment.Cleanup.Status)
	require.NotNil(t, m.Environment)
	assert.Equal(t, "lab", m.Environment.ID)
	assert.Equal(t, "created", m.Environment.CleanupMode)
	assert.Equal(t, []runrecord.ManifestNode{{Name: "app", Type: "lxd"}, {Name: "db", Type: "lxd"}}, m.Environment.Nodes)
	assert.Len(t, m.Environment.SHA256, 64)
	var kinds []string
	for _, d := range m.Definitions {
		kinds = append(kinds, d.Kind+":"+d.ID)
	}
	assert.Contains(t, kinds, "environment:lab")
	_, err := os.Stat(filepath.Join(run, "definitions", m.Environment.Path))
	assert.NoError(t, err, "the environment file is copied into definitions/")
	assert.Equal(t, map[string]any{"region": "us", "token": "***"}, m.EnvValues, "--env-value wins over the file's value")

	var ef environmentFile
	data, err := os.ReadFile(filepath.Join(run, "environment.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &ef))
	assert.Equal(t, "lab", ef.ID)
	assert.Equal(t, "127.0.0.1", ef.Nodes[0].Facts["ipv4"])

	assertNoSecret(t, run, "t0ken-S3cret")

	var types []string
	for _, ev := range readEvents(t, run) {
		if s, _ := ev["type"].(string); strings.HasPrefix(s, "environment.") || strings.HasPrefix(s, "run.") {
			types = append(types, s)
		}
	}
	assert.Equal(t, []string{"run.started", "environment.setup.started", "environment.setup.finished",
		"environment.cleanup.started", "environment.cleanup.finished", "run.finished"}, types)
}

func TestRunEnvironmentFailures(t *testing.T) {
	boom := errors.New("instance would not start")
	tests := []struct {
		name     string
		lab      *lab
		args     []string
		code     int
		stdout   []string
		stderr   []string
		calls    []string
		status   engine.RunStatus
		resError string
	}{
		{
			name: "construction fails", lab: &lab{buildErr: errors.New("lxd: cannot connect")}, code: 5,
			stdout: []string{"environment not set up", "lxd: cannot connect", "- on-app  On app  skipped"},
			calls:  []string{"build"}, status: engine.RunError, resError: "environment setup failed: lxd: cannot connect",
		},
		{
			name: "a node fails", lab: &lab{setupErr: map[string]error{"db": boom}}, code: 5,
			stdout: []string{"environment not set up: ✓ lxd platform, ✓ app, ✗ db"},
			calls:  []string{"build", "setup platform", "setup app", "setup db", "teardown app", "teardown db", "teardown platform"},
			status: engine.RunError, resError: "environment setup failed: instance would not start",
		},
		{
			name: "cleanup fails after a pass", lab: &lab{downErr: map[string]error{"app": boom}}, code: 5,
			stderr: []string{"dart run: environment cleanup failed: cleaning up node app: instance would not start"},
			calls:  []string{"build", "setup platform", "setup app", "setup db", "teardown app", "teardown db", "teardown platform"},
			status: engine.RunPassed,
		},
		{
			name: "cleanup none keeps everything", lab: &lab{}, args: []string{"--cleanup", "none"}, code: 0,
			stdout: []string{"kept app, kept db, kept lxd environment"},
			calls:  []string{"build", "setup platform", "setup app", "setup db"}, status: engine.RunPassed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, envFile, p := labFiles(t)
			run := filepath.Join(t.TempDir(), "rec")
			env := tt.lab.env()
			env.lookupEnv = labSecret
			code, stdout, stderr := runCLI(t, env, append([]string{p, "--env", envFile, "--artifacts-dir", run, "--color", "never"}, tt.args...)...)
			assert.Equal(t, tt.code, code, stdout+stderr)
			for _, s := range tt.stdout {
				assert.Contains(t, stdout, s)
			}
			for _, s := range tt.stderr {
				assert.Contains(t, stderr, s)
			}
			assert.Equal(t, tt.calls, tt.lab.calls)
			m, res := checkRecord(t, run)
			assert.Equal(t, runrecord.Completed, m.Completion)
			assert.Equal(t, tt.status, res.Status)
			if tt.resError != "" {
				assert.Equal(t, tt.resError, res.Error)
			}
		})
	}
}

// A failed step, and a canceled run, still clean up.
func TestRunEnvironmentCleansUpHoweverItEnds(t *testing.T) {
	_, envFile, _ := labFiles(t)
	dir := t.TempDir()
	failing := writeFile(t, dir, "f.yaml", procHead+"steps:\n  - { id: a, title: A, action: { type: cli.exec, target: app, command: \"false\" } }\n")
	l := &lab{}
	env := l.env()
	env.lookupEnv = labSecret
	code, _, _ := runCLI(t, env, failing, "--env", envFile)
	assert.Equal(t, 1, code)
	assert.Equal(t, []string{"teardown app", "teardown db", "teardown platform"}, l.callsOf("teardown"))

	// Ctrl-C while app is being set up: db is never set up, what was is
	// cleaned up, and the run is canceled
	l = &lab{}
	ctx, cancel := context.WithCancel(context.Background())
	l.onSetup = func(name string) {
		if name == "app" {
			cancel()
		}
	}
	env = l.env()
	env.lookupEnv = labSecret
	run := filepath.Join(t.TempDir(), "rec")
	p := writeFile(t, dir, "p.yaml", labProc)
	var out, errOut strings.Builder
	code = runProcedure(ctx, []string{p, "--env", envFile, "--artifacts-dir", run, "--color", "never"}, &out, &errOut, env)
	assert.Equal(t, 5, code, out.String()+errOut.String())
	assert.Equal(t, []string{"build", "setup platform", "setup app", "teardown app", "teardown platform"}, l.calls)
	m, res := checkRecord(t, run)
	assert.Equal(t, runrecord.Canceled, m.Completion)
	assert.Equal(t, engine.RunCanceled, res.Status)
	assert.Equal(t, engine.EnvCanceled, res.Environment.Setup.Status)
}

func TestRunEnvironmentUsage(t *testing.T) {
	dir, envFile, p := labFiles(t)
	writeFile(t, dir, "bad-env.yaml", "version: 1\nkind: environment\nid: bad\nnodes:\n  - { name: x, type: lxc }\n")
	sub := filepath.Join(dir, "defs")
	require.NoError(t, os.MkdirAll(sub, 0o700))
	writeFile(t, sub, "lab.yaml", labEnv)
	undefined := writeFile(t, dir, "u.yaml", procHead+"steps:\n  - { id: a, title: A, action: { type: cli.exec, target: web, command: \"true\" } }\n")
	fact := writeFile(t, dir, "f.yaml", procHead+"steps:\n  - { id: a, title: A, action: { type: cli.exec, command: \"echo {{env.nodes.web.ipv4}}\" } }\n")
	tests := []struct {
		name string
		args []string
		code int
		out  string
	}{
		{name: "bad cleanup", args: []string{p, "--env", envFile, "--cleanup", "some"}, code: 2, out: `--cleanup must be created, none or all (got "some")`},
		{name: "cleanup without env", args: []string{p, "--cleanup", "none"}, code: 2, out: "--cleanup applies only to a run with an environment (--env)"},
		{name: "no such file", args: []string{p, "--env", "nope.yaml"}, code: 2, out: "--env nope.yaml: no such file"},
		{name: "no such id", args: []string{p, "--env", "nope", "--path", sub}, code: 2, out: "--env nope: no environment with that id under " + sub},
		{name: "not an environment", args: []string{p, "--env", p}, code: 2, out: "holds a procedure, not an environment"},
		{name: "invalid environment", args: []string{p, "--env", filepath.Join(dir, "bad-env.yaml")}, code: 2, out: `unknown node type "lxc"`},
		{name: "undefined target", args: []string{undefined, "--env", envFile}, code: 2, out: `node web is not defined in environment lab (its nodes are app, db, local)`},
		{name: "undefined fact node", args: []string{fact, "--env", envFile}, code: 2, out: "env.nodes.web.ipv4 is not available: the environment has no node web"},
		{name: "an environment as the procedure", args: []string{envFile}, code: 2, out: "is an environment: run a procedure against it with --env"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &lab{}
			env := l.env()
			env.lookupEnv = labSecret
			code, stdout, stderr := runCLI(t, env, tt.args...)
			assert.Equal(t, tt.code, code, stdout+stderr)
			assert.Contains(t, stdout+stderr, tt.out)
			assert.Empty(t, l.callsOf("setup"), "nothing is set up")
		})
	}

	// An id under --path
	l := &lab{}
	env := l.env()
	env.lookupEnv = labSecret
	code, stdout, stderr := runCLI(t, env, p, "--env", "lab", "--path", sub)
	assert.Equal(t, 0, code, stdout+stderr)
}

// A suite sets its environment up once, runs every case against it, and
// cleans it up once.
func TestTestAgainstEnvironment(t *testing.T) {
	dir, envFile, _ := labFiles(t)
	writeFile(t, dir, "p.yaml", strings.Replace(labProc, "demo.p", "p.lab", 1))
	writeFile(t, dir, "suite.yaml", "version: 1\nkind: suite\nid: s.lab\ntitle: Lab\ncases:\n  - { id: one, procedure: p.lab }\n  - { id: two, procedure: p.lab }\n")
	l := &lab{}
	env := runTestEnv(map[string]string{"DART_SECRET_API_TOKEN": "t0ken-S3cret"})
	env.nodes = localEnv(nil).nodes
	env.buildEnv = l.build
	run := filepath.Join(t.TempDir(), "suite")
	code, stdout, stderr := testCLI(t, context.Background(), env, filepath.Join(dir, "suite.yaml"), "--path", dir, "--env", envFile, "--artifacts-dir", run, "--color", "never")
	require.Equal(t, 0, code, stdout+stderr)
	assert.Equal(t, []string{"build", "setup platform", "setup app", "setup db", "teardown app", "teardown db", "teardown platform"}, l.calls)
	m, res, events := checkSuiteRecord(t, run)
	require.NotNil(t, m.Environment)
	assert.Equal(t, "lab", m.Environment.ID)
	require.NotNil(t, res.Environment)
	assert.Equal(t, engine.EnvPassed, res.Environment.Cleanup.Status)
	var types []string
	for _, ev := range events {
		types = append(types, ev["type"].(string))
	}
	assert.Equal(t, []string{"suite.started", "environment.setup.started", "environment.setup.finished",
		"case.started", "case.finished", "case.started", "case.finished",
		"environment.cleanup.started", "environment.cleanup.finished", "suite.finished"}, types)
	for _, c := range res.Cases {
		cm, cres := checkRecord(t, c.RunDir)
		assert.Equal(t, "lab", cm.Environment.ID, "each case's manifest names the environment")
		assert.Nil(t, cres.Environment, "a case does not set the environment up itself")
	}
	_, err := os.Stat(filepath.Join(run, "environment.json"))
	assert.NoError(t, err)

	// A setup failure fails every case, and nothing runs
	l = &lab{setupErr: map[string]error{"app": errors.New("no image")}}
	env.buildEnv = l.build
	run = filepath.Join(t.TempDir(), "suite")
	code, stdout, _ = testCLI(t, context.Background(), env, filepath.Join(dir, "suite.yaml"), "--path", dir, "--env", envFile, "--artifacts-dir", run, "--color", "never")
	assert.Equal(t, 5, code)
	assert.Contains(t, stdout, "environment not set up")
	_, res, _ = checkSuiteRecord(t, run)
	for _, c := range res.Cases {
		assert.Equal(t, engine.RunError, c.Status)
		assert.Equal(t, "environment setup failed: no image", c.Error)
	}
	assert.Equal(t, []string{"teardown app", "teardown platform"}, l.callsOf("teardown"))
}

func TestValidateEnvironments(t *testing.T) {
	dir, _, _ := labFiles(t)
	var out, errOut strings.Builder
	assert.Equal(t, 0, runValidate([]string{dir}, &out, &errOut), out.String())
	assert.Contains(t, out.String(), "valid: 1 procedure, 0 suites, 1 environment; 0 errors, 0 warnings")
}
