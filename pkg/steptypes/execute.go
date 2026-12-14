package steptypes

import (
	"time"

	"fmt"
	"strings"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/capture"
	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/formatters"
	"github.com/bgrewell/dart/internal/helpers"
	"github.com/bgrewell/dart/pkg/ifaces"
)

var _ ifaces.Step = &ExecuteStep{}

// ExecuteStep runs shell commands on a node. The commands find an empty
// directory in DART_ARTIFACTS_DIR, shared by all of them; whatever they
// leave there, and the files the artifacts option names, is collected into
// the run's artifacts directory after the last command, even when a
// command fails.
type ExecuteStep struct {
	BaseStep
	node     ifaces.Node
	commands []string
	timeout  time.Duration
	patterns []string
	local    bool
	store    artifacts.Store
}

// newExecuteStep accepts a single command string or an array of commands.
func newExecuteStep(c *config.StepConfig, node ifaces.Node) (ifaces.Step, error) {
	var commands []string
	noteOption("command")
	switch cmd := c.Step.Options["command"].(type) {
	case string:
		commands = []string{cmd}
	case []interface{}:
		commands = make([]string, len(cmd))
		for i, v := range cmd {
			s, ok := v.(string)
			if !ok {
				return nil, optionError(c, "command entry is not a string in step %q", c.Name)
			}
			commands[i] = s
		}
	default:
		return nil, optionError(c, "command must be a string or array of strings in step %q", c.Name)
	}

	workdir, _, err := optString(c, "workdir")
	if err != nil {
		return nil, err
	}

	patterns, err := artifactPatterns(c)
	if err != nil {
		return nil, err
	}

	timeoutSeconds, err := optFloat(c, "timeout", 0)
	if err != nil {
		return nil, err
	}
	if timeoutSeconds < 0 {
		return nil, optionError(c, "timeout must be non-negative in step %q", c.Name)
	}

	if workdir != "" {
		// Applied as a shell prefix rather than an executor setting so it
		// works the same on every node type: the directory belongs to the
		// node, and every node runs commands through a shell.
		for i, command := range commands {
			commands[i] = fmt.Sprintf("cd -- %s && %s", helpers.ShellQuote(workdir), command)
		}
	}

	return &ExecuteStep{
		BaseStep: baseFor(c),
		node:     node,
		commands: commands,
		timeout:  time.Duration(timeoutSeconds * float64(time.Second)),
		patterns: patterns,
		local:    isLocal(node),
	}, nil
}

// artifactPatterns reads the artifacts option: paths or glob patterns of
// files on the node to collect besides those in DART_ARTIFACTS_DIR.
func artifactPatterns(c *config.StepConfig) ([]string, error) {
	patterns, _, err := optStringList(c, "artifacts")
	if err != nil {
		return nil, err
	}
	for _, p := range patterns {
		if strings.TrimSpace(p) == "" {
			return nil, optionError(c, "artifacts entries must not be empty in step %q", c.Name)
		}
	}
	return patterns, nil
}

func (s *ExecuteStep) useArtifactStore(store artifacts.Store) {
	s.store = store
}

// Run executes the commands sequentially and evaluates success, then
// collects the artifacts they produced.
func (s *ExecuteStep) Run(updater formatters.TaskCompleter) error {
	session, err := capture.Open(s.store, s.node, s.nodeName, s.local, s.patterns)
	if err != nil {
		updater.Error()
		return err
	}
	runErr := s.runCommands(session)
	// Collected even after a failure: the files often explain it
	collectErr := session.Finish()
	if runErr != nil {
		updater.Error()
		return runErr
	}
	if collectErr != nil {
		updater.Error()
		return fmt.Errorf("collecting artifacts: %w", collectErr)
	}
	updater.Complete()
	return nil
}

func (s *ExecuteStep) runCommands(session *capture.Session) error {
	for _, command := range s.commands {
		result, err := ifaces.ExecuteWithTimeout(s.node, session.Wrap(command), s.timeout)
		if err != nil {
			return err
		}
		if err := session.SetupError(result); err != nil {
			return err
		}
		if result.ExitCode != 0 {
			stderr, _ := result.StderrBytes()
			return fmt.Errorf("command failed with exit code %d: %s",
				result.ExitCode, strings.TrimSpace(string(stderr)))
		}
	}
	return nil
}
