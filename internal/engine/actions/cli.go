package actions

import (
	"context"
	"encoding/json"
	"errors"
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

func cliExec(nodes map[string]ifaces.Node) engine.Action {
	return engine.Action{
		Name:        "cli.exec",
		Description: "Run a shell command on a node and observe its exit code and output. Its JSON document is stdout, when stdout is JSON.",
		Observes:    "cli",
		Params: []engine.Param{
			{Name: "command", Type: engine.ParamString, Required: true, Description: "The command, run with /bin/sh."},
			{Name: "target", Type: engine.ParamString, Description: "The node to run on (default local)."},
			{Name: "env", Type: engine.ParamStringMap, Description: "Environment variables for the command."},
			{Name: "workdir", Type: engine.ParamString, Description: "The directory to run in."},
			{Name: "timeout", Type: engine.ParamDuration, Description: "How long to wait for the command (default: no limit)."},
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
			return runCommand(ctx, nodes, step, p)
		},
		Preflight: func(p engine.Params, pending map[string]bool) []error {
			if pending["target"] {
				return nil
			}
			target, err := p.String("target", LocalTarget)
			if err != nil {
				return []error{err}
			}
			if _, ok := nodes[target]; !ok {
				return []error{undefinedNode(target)}
			}
			return nil
		},
		Implicit:       exitCodeZero,
		ImplicitType:   "cli.exit_code",
		ImplicitUnless: []string{"cli.exit_code", "cli.exit_code_not"},
	}
}

// undefinedNode is the error for a target with no node.
func undefinedNode(target string) error {
	return fmt.Errorf("node %s is not defined; environment files arrive in Phase 1 PR 8", target)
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
func runCommand(ctx context.Context, nodes map[string]ifaces.Node, step engine.StepContext, p engine.Params) (*engine.Observation, error) {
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
	node, ok := nodes[target]
	if !ok {
		return nil, undefinedNode(target)
	}
	files, err := openFiles(step, node, target, target == LocalTarget)
	if err != nil {
		return nil, err
	}
	full := files.wrap(buildCommand(command, env, workdir))
	obs := &engine.Observation{Kind: "cli", CLI: &engine.CLIRecord{Command: command, Target: target}}

	start := time.Now()
	result, err := execute(ctx, node, full, timeout)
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

// errTimeout is a command that outlived its timeout.
var errTimeout = errors.New("timed out")

// execute runs command on node, waiting until it ends, the timeout passes
// or ctx is canceled. A command that is no longer waited for is not
// killed: no node type can stop a command it has started yet.
func execute(ctx context.Context, node ifaces.Node, command string, timeout time.Duration) (*execution.ExecutionResult, error) {
	type outcome struct {
		result *execution.ExecutionResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		// A panic here would end the process, as no one else can recover it
		defer func() {
			if p := recover(); p != nil {
				done <- outcome{nil, fmt.Errorf("internal error running the command: %v", p)}
			}
		}()
		r, err := node.Execute(command)
		done <- outcome{r, err}
	}()
	var expired <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case o := <-done:
		if o.err != nil {
			return nil, o.err
		}
		if o.result == nil {
			return nil, errors.New("the node returned no result")
		}
		return o.result, nil
	case <-expired:
		return nil, fmt.Errorf("%w after %s; the command was not killed", errTimeout, timeout)
	case <-ctx.Done():
		return nil, fmt.Errorf("%w; the command was not killed", ctx.Err())
	}
}
