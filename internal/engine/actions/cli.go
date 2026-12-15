package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/internal/helpers"
	"github.com/bgrewell/dart/pkg/ifaces"
)

// LocalTarget is the node cli.exec runs on when no target is given.
const LocalTarget = "local"

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func cliExec(nodes targets, k killer) engine.Action {
	return engine.Action{
		Name:        "cli.exec",
		Description: "Run a shell command on a node and observe its exit code and output. Its JSON document is stdout, when stdout is JSON.",
		Observes:    "cli",
		Params: []engine.Param{
			{Name: "command", Type: engine.ParamString, Required: true, Description: "The command, run with /bin/sh."},
			{Name: "target", Type: engine.ParamString, Description: "The node to run on (default local)."},
			{Name: "env", Type: engine.ParamStringMap, Description: "Environment variables for the command."},
			{Name: "workdir", Type: engine.ParamString, Description: "The directory to run in."},
			{Name: "timeout", Type: engine.ParamDuration, Description: "How long to wait for the command, which is then killed with its process group (default: no limit)."},
		},
		Check: func(p engine.Params) []engine.Problem {
			var out []engine.Problem
			if env, ok := p["env"].(map[string]any); ok {
				for k := range env {
					if !envName.MatchString(k) {
						out = append(out, engine.Problem{Param: "env", Message: fmt.Sprintf("env name %q is not a valid variable name", k)})
					}
				}
			}
			return out
		},
		Run: func(ctx context.Context, step engine.StepContext, p engine.Params) (*engine.Observation, error) {
			return runCommand(ctx, nodes, k, step, p)
		},
		Preflight: func(p engine.Params, pending map[string]bool) []error {
			if pending["target"] {
				return nil
			}
			target, err := p.String("target", LocalTarget)
			if err != nil {
				return []error{err}
			}
			if err := nodes.defined(target); err != nil {
				return []error{err}
			}
			return nil
		},
		Implicit:       exitCodeZero,
		ImplicitType:   "cli.exit_code",
		ImplicitUnless: []string{"cli.exit_code", "cli.exit_code_not"},
	}
}

// targets are the nodes a run's steps can target.
type targets struct {
	nodes map[string]ifaces.Node
	// env is the environment's ID; empty when the run has none.
	env string
}

// defined returns an error when the run has no node called name.
func (t targets) defined(name string) error {
	if _, ok := t.nodes[name]; ok {
		return nil
	}
	if t.env == "" {
		return fmt.Errorf("node %s is not defined: the run has no environment; pass --env with one that defines it", name)
	}
	names := make([]string, 0, len(t.nodes))
	for n := range t.nodes {
		names = append(names, n)
	}
	sort.Strings(names)
	return fmt.Errorf("node %s is not defined in environment %s (its nodes are %s)", name, t.env, strings.Join(names, ", "))
}

// node returns the node called name, which must be defined and set up.
func (t targets) node(name string) (ifaces.Node, error) {
	if err := t.defined(name); err != nil {
		return nil, err
	}
	n := t.nodes[name]
	if n == nil {
		return nil, fmt.Errorf("node %s is not set up", name)
	}
	return n, nil
}

// exitCodeZero is the implicit assertion of a step that makes no
// assertion about its command's exit code: the command exited 0.
func exitCodeZero(obs *engine.Observation) engine.Verdict {
	if obs == nil || obs.CLI == nil {
		return engine.Verdict{Err: fmt.Errorf("cli.exit_code reads the result of cli.exec")}
	}
	v := engine.Verdict{Expected: "exit code 0", Actual: fmt.Sprintf("exit code %d", obs.CLI.ExitCode), Passed: obs.CLI.ExitCode == 0}
	if !v.Passed {
		v.Message = execution.ExitFailure(obs.CLI.ExitCode, cliExcerpt(obs.CLI)) + "\n(add a cli.exit_code assertion to accept other codes)"
	}
	return v
}

// cliExcerpt is the end of what a command printed: stderr, or stdout when
// stderr is empty.
func cliExcerpt(c *engine.CLIRecord) string {
	out := strings.TrimSpace(c.Stderr)
	if out == "" {
		out = strings.TrimSpace(c.Stdout)
	}
	return execution.Excerpt(out)
}

// runCommand runs the command with DART_ARTIFACTS_DIR, and its alias
// DART_ARTIFACT_DIR, set to an empty directory on the target, then
// collects what the command left there and the step's capture.files
// matches. The local target's directory is a temporary one on this host,
// so nothing reaches the run record unredacted, even when the run stops
// partway; on other targets it is made by the command itself, as in
// legacy execute steps.
func runCommand(ctx context.Context, nodes targets, k killer, step engine.StepContext, p engine.Params) (*engine.Observation, error) {
	command, err := p.String("command", "")
	if err != nil {
		return nil, err
	}
	target, err := p.String("target", LocalTarget)
	if err != nil {
		return nil, err
	}
	env, err := p.StringMap("env")
	if err != nil {
		return nil, err
	}
	workdir, err := p.String("workdir", "")
	if err != nil {
		return nil, err
	}
	timeout, err := p.Duration("timeout", 0)
	if err != nil {
		return nil, err
	}
	node, err := nodes.node(target)
	if err != nil {
		return nil, err
	}
	files, err := openFiles(step, node, target, target == LocalTarget)
	if err != nil {
		return nil, err
	}
	full := files.wrap(buildCommand(command, env, workdir))
	obs := &engine.Observation{Kind: "cli", CLI: &engine.CLIRecord{Command: command, Target: target}}

	start := time.Now()
	result, err := k.execute(ctx, node, full, timeout, target == LocalTarget)
	obs.CLI.DurationMS = time.Since(start).Milliseconds()
	if err == nil && files != nil {
		err = files.capture.SetupError(result)
	}
	missed, collectErr := files.finish()
	obs.CaptureMissed = missed
	if err != nil {
		return obs, err
	}
	if collectErr != nil {
		return obs, collectErr
	}
	stdout, err := result.StdoutBytes()
	if err != nil {
		return obs, fmt.Errorf("reading stdout: %w", err)
	}
	stderr, err := result.StderrBytes()
	if err != nil {
		return obs, fmt.Errorf("reading stderr: %w", err)
	}
	obs.CLI.ExitCode = result.ExitCode
	obs.CLI.Stdout, obs.CLI.Stderr = string(stdout), string(stderr)
	var doc any
	if trimmed := strings.TrimSpace(string(stdout)); trimmed != "" && json.Unmarshal([]byte(trimmed), &doc) == nil {
		obs.Document, obs.HasDocument = doc, true
	}
	return obs, nil
}

// buildCommand prefixes the command with its environment and directory,
// as shell statements that work on every node type.
func buildCommand(command string, env map[string]string, workdir string) string {
	var b strings.Builder
	names := make([]string, 0, len(env))
	for k := range env {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		fmt.Fprintf(&b, "%s=%s; export %s; ", k, helpers.ShellQuote(env[k]), k)
	}
	if workdir != "" {
		fmt.Fprintf(&b, "cd -- %s || exit 1; ", helpers.ShellQuote(workdir))
	}
	b.WriteString(command)
	return b.String()
}
