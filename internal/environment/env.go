package environment

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/facts"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
)

// Builder constructs an environment's nodes and platforms from its
// configuration, without setting anything up.
type Builder func(cfg *config.Configuration) (map[string]ifaces.Node, []ifaces.PlatformManager, error)

// Build is the Builder of a real run. Unlike the legacy LXD provider, it
// returns an LXD platform that cannot be reached as an error.
func Build(cfg *config.Configuration) (map[string]ifaces.Node, []ifaces.PlatformManager, error) {
	dw, err := DockerWrapper(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("docker: %w", err)
	}
	lw, err := LxdWrapper(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("lxd: %w", err)
	}
	nodes, err := Nodes(cfg, dw, lw)
	if err != nil {
		return nil, nil, err
	}
	return nodes, Platforms(dw, lw), nil
}

// Env is an environment a procedure or suite runs against. It implements
// engine.Environment and engine.NodeFacts.
type Env struct {
	id      string
	cfg     *config.Configuration
	cleanup CleanupMode
	build   Builder
	// targets are the nodes steps can target, by name: the environment's,
	// nil until set up, and the implicit local node.
	targets map[string]ifaces.Node
	types   map[string]string

	// resume is the checkpoint the run resumes from; nil sets up fresh.
	resume *config.ResumePoint

	mu        sync.Mutex
	built     map[string]ifaces.Node
	platforms []ifaces.PlatformManager
	lc        *Lifecycle
	facts     facts.FactStore
	isUp      bool
	closed    bool
}

// EnvOption configures an Env.
type EnvOption func(*Env)

// WithCleanupMode sets how much Cleanup removes; empty means created.
func WithCleanupMode(mode CleanupMode) EnvOption {
	return func(e *Env) { e.cleanup = mode }
}

// WithBuilder sets how nodes and platforms are constructed; the default
// is Build.
func WithBuilder(b Builder) EnvOption {
	return func(e *Env) { e.build = b }
}

// WithLocal is the implicit local node, which needs no setup. The
// environment's own node of that name wins over it.
func WithLocal(node ifaces.Node) EnvOption {
	return func(e *Env) {
		if _, defined := e.types[LocalNode]; !defined {
			e.targets[LocalNode] = node
		}
	}
}

// NewEnv returns the environment id, configured by cfg, ready to set up.
func NewEnv(id string, cfg *config.Configuration, opts ...EnvOption) *Env {
	e := &Env{id: id, cfg: cfg, build: Build, targets: map[string]ifaces.Node{}, types: map[string]string{}}
	for _, n := range cfg.Nodes {
		e.targets[n.Name] = nil
		e.types[n.Name] = n.Type
	}
	for _, opt := range opts {
		opt(e)
	}
	return e
}

// ID names the environment.
func (e *Env) ID() string { return e.id }

// ResumeFrom makes Setup resume from a checkpoint, as a legacy suite's
// --resume does: the checkpoint's nodes are restored from its snapshots
// rather than set up, the platforms an earlier run left are adopted, and
// every other node is recreated. Call it before CheckResume and Setup.
func (e *Env) ResumeFrom(point *config.ResumePoint) { e.resume = point }

// NodeTypes are the types of the environment's own nodes, by name.
func (e *Env) NodeTypes() map[string]string {
	out := make(map[string]string, len(e.types))
	for k, v := range e.types {
		out[k] = v
	}
	return out
}

// CheckResume checks, without changing anything, that Setup can resume
// from the checkpoint ResumeFrom gave: each of its nodes still exists
// and has the checkpoint's snapshot. It constructs the nodes, which
// Setup then uses. Without a checkpoint it does nothing.
func (e *Env) CheckResume() error {
	if e.resume == nil {
		return nil
	}
	nodes, platforms, err := e.nodes()
	if err != nil {
		return err
	}
	lc := New(nodes, OrderedNodeNames(nodes, e.cfg.Nodes), platforms, WithResume(e.resume))
	return lc.CheckResume()
}

// nodes constructs the nodes and platforms, once.
func (e *Env) nodes() (map[string]ifaces.Node, []ifaces.PlatformManager, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.built != nil {
		return e.built, e.platforms, nil
	}
	nodes, platforms, err := e.build(e.cfg)
	if err != nil {
		return nil, nil, err
	}
	e.built, e.platforms = nodes, platforms
	for name, n := range nodes {
		e.targets[name] = n
	}
	return nodes, platforms, nil
}

// CleanupMode is how much Cleanup removes.
func (e *Env) CleanupMode() string {
	if e.cleanup == "" {
		return string(CleanupCreated)
	}
	return string(e.cleanup)
}

// Targets are the nodes steps can target, by name. The map is filled in
// as the environment is set up: an environment node is nil until then.
func (e *Env) Targets() map[string]ifaces.Node { return e.targets }

// NodeInfo is one node of an environment, as the run record lists it.
type NodeInfo struct {
	Name  string            `json:"name"`
	Type  string            `json:"type"`
	Facts map[string]string `json:"facts,omitempty"`
}

// Nodes lists the environment's own nodes in its order, with their facts
// once set up.
func (e *Env) Nodes() []NodeInfo {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]NodeInfo, 0, len(e.cfg.Nodes))
	for _, n := range e.cfg.Nodes {
		out = append(out, NodeInfo{Name: n.Name, Type: n.Type, Facts: e.facts[n.Name]})
	}
	return out
}

// HasNode reports whether the environment defines a node called name.
func (e *Env) HasNode(name string) bool {
	_, ok := e.types[name]
	return ok
}

// ConsoleHost returns why the node called name cannot host a console
// session, or nil when it can: it must be of a type with a console, with
// the console turned on in its options. It needs no setup, so pre-flight
// can ask it.
func (e *Env) ConsoleHost(name string) error {
	for _, n := range e.cfg.Nodes {
		if n.Name != name {
			continue
		}
		if !nodetypes.Supports(n.Type, nodetypes.CapabilityConsole) {
			return fmt.Errorf("node %s is of type %s, which cannot host a console session (it needs one of %s, with console: {qmp: true})", name, n.Type, nodetypes.SupportingTypes(nodetypes.CapabilityConsole))
		}
		if !nodetypes.ConsoleOptedIn(n.Type, n.Options) {
			return fmt.Errorf("node %s does not have its console turned on: add console: {qmp: true} to its options in environment %s", name, e.id)
		}
		return nil
	}
	return fmt.Errorf("node %s is not one of environment %s's own nodes, so it cannot host a console session", name, e.id)
}

// NodeFact returns a fact of one of the environment's nodes.
func (e *Env) NodeFact(node, fact string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.isUp {
		return "", errors.New("the environment is not set up")
	}
	if _, ok := e.types[node]; !ok {
		return "", fmt.Errorf("the environment has no node %s", node)
	}
	v, ok := e.facts[node][fact]
	if !ok {
		names := make([]string, 0, len(e.facts[node]))
		for k := range e.facts[node] {
			names = append(names, k)
		}
		sort.Strings(names)
		have := "it has none"
		if len(names) > 0 {
			have = "its facts are " + strings.Join(names, ", ")
		}
		return "", fmt.Errorf("node %s has no fact %s (%s)", node, fact, have)
	}
	return v, nil
}

// Setup constructs the nodes and platforms, sets up the platforms in
// order, then the nodes, then gathers the nodes' facts. It stops between
// platforms and nodes once ctx is done.
func (e *Env) Setup(ctx context.Context) (*engine.EnvironmentStage, error) {
	rec := &recorder{}
	st := &engine.EnvironmentStage{}
	defer func() { st.Items = rec.items }()
	if err := ctx.Err(); err != nil {
		return st, err
	}
	nodes, platforms, err := e.nodes()
	if err != nil {
		return st, err
	}
	e.lc = New(nodes, OrderedNodeNames(nodes, e.cfg.Nodes), platforms,
		WithCleanup(CleanupMode(e.CleanupMode())), WithReporter(rec), WithContext(ctx), WithResume(e.resume))
	if err := e.lc.SetupPlatforms(); err != nil {
		return st, err
	}
	// Checked again now the platforms are up, as legacy suites do, in
	// case a snapshot went between pre-flight and here
	if err := e.lc.CheckResume(); err != nil {
		return st, err
	}
	if err := e.lc.SetupNodes(); err != nil {
		return st, err
	}
	if err := ctx.Err(); err != nil {
		return st, err
	}
	gathered, err := facts.GatherFacts(nodes, e.cfg.Nodes)
	if err != nil {
		return st, fmt.Errorf("gathering node facts: %w", err)
	}
	e.mu.Lock()
	e.facts, e.isUp = gathered, true
	e.mu.Unlock()
	return st, nil
}

// Cleanup removes what Setup created, as the cleanup mode says: every
// node whose setup was attempted, then the platforms set up, in reverse.
// Every removal is attempted; the failures are returned together. The
// nodes' connections are closed last. Cleanup does nothing the second
// time.
func (e *Env) Cleanup() (*engine.EnvironmentStage, error) {
	st := &engine.EnvironmentStage{}
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return st, nil
	}
	e.closed, e.isUp = true, false
	e.mu.Unlock()
	if e.lc == nil {
		// Never set up, though CheckResume may have built the nodes:
		// their connections are closed
		var errs []error
		for _, name := range OrderedNodeNames(e.built, e.cfg.Nodes) {
			if err := e.built[name].Close(); err != nil {
				errs = append(errs, fmt.Errorf("closing node %s: %w", name, err))
			}
		}
		return st, errors.Join(errs...)
	}
	rec := &recorder{}
	l := e.lc
	l.report = rec
	_ = l.Cleanup(l.Attempted(), l.SetUp(), false) // failures are in rec
	for _, k := range l.LastKept() {
		item := engine.EnvironmentItem{Kind: "platform", Name: k, Action: "keep", Status: engine.EnvKept}
		if name, ok := strings.CutPrefix(k, "node "); ok {
			item.Kind, item.Name = "node", name
		}
		rec.items = append(rec.items, item)
	}
	errs := rec.errs
	for _, name := range OrderedNodeNames(e.built, e.cfg.Nodes) {
		if err := e.built[name].Close(); err != nil {
			errs = append(errs, fmt.Errorf("closing node %s: %w", name, err))
		}
	}
	st.Items = rec.items
	return st, errors.Join(errs...)
}

// recorder is the Reporter that lists what the lifecycle did, as the
// items of a stage, and the errors it printed.
type recorder struct {
	items []engine.EnvironmentItem
	errs  []error
}

func (r *recorder) StartTask(task, node, _ string) Task {
	item := engine.EnvironmentItem{Kind: "node", Name: node}
	switch task {
	case NodeSetupMsg:
		item.Action = "setup"
	case NodeResumeMsg:
		item.Action = "resume"
	case NodeTeardownMsg:
		item.Action = "teardown"
	default:
		item.Kind = "platform"
		if name, ok := strings.CutPrefix(task, "setting up "); ok {
			item.Name, item.Action = strings.TrimSuffix(name, " environment"), "setup"
		} else if name, ok := strings.CutPrefix(task, "tearing down "); ok {
			item.Name, item.Action = strings.TrimSuffix(name, " environment"), "teardown"
		} else {
			item.Name, item.Action = task, "setup"
		}
	}
	r.items = append(r.items, item)
	return &recordedTask{r: r, i: len(r.items) - 1}
}

func (r *recorder) PrintError(err error) { r.errs = append(r.errs, err) }
func (r *recorder) PrintNote(string)     {}
func (r *recorder) PrintHeader(string)   {}

type recordedTask struct {
	r *recorder
	i int
}

func (t *recordedTask) Complete() { t.r.items[t.i].Status = engine.EnvPassed }
func (t *recordedTask) Error()    { t.r.items[t.i].Status = engine.EnvError }
