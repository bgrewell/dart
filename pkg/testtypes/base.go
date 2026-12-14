package testtypes

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/capture"
	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/eval"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/internal/formatters"
	resultdetails "github.com/bgrewell/dart/internal/results"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
)

const (
	TypeExecute       = "execute"
	TypeExists        = "exists"
	TypeFileContent   = "file_content"
	TypeFileHash      = "file_hash"
	TypeHTTPRequest   = "http_request"
	TypePing          = "ping"
	TypePortCheck     = "port_check"
	TypeServiceStatus = "service_status"
	TypeReboot        = "reboot"
	TypeTLSCert       = "tls_cert"
	TypeConsistency   = config.TypeConsistency
	TypeConsole       = "console"
)

// testFactory constructs a test from its base and raw options. Invalid
// options produce a config-time error rather than a runtime failure.
type testFactory func(base BaseTest, opts map[string]interface{}) (ifaces.Test, error)

// testFactories maps test type names, as written in YAML, to their
// factories. New test types register here.
var testFactories = map[string]testFactory{
	TypeExecute:       newExecuteTest,
	TypeExists:        newExistsTest,
	TypeFileContent:   newFileContentTest,
	TypeFileHash:      newFileHashTest,
	TypeHTTPRequest:   newHTTPRequestTest,
	TypePing:          newPingTest,
	TypePortCheck:     newPortCheckTest,
	TypeServiceStatus: newServiceStatusTest,
	TypeReboot:        newRebootTest,
	TypeTLSCert:       newTLSCertTest,
	TypeConsistency:   newConsistencyTest,
	TypeConsole:       newConsoleTest,
}

// CreateOption configures CreateTests.
type CreateOption func(*createOptions)

type createOptions struct {
	artifacts artifacts.Store
}

// WithArtifactStore gives tests that save artifacts, such as console
// screenshots, somewhere to save them.
func WithArtifactStore(store artifacts.Store) CreateOption {
	return func(o *createOptions) { o.artifacts = store }
}

// artifactUser is implemented by tests that save artifacts. CreateTests
// hands them the store after construction, so factories keep one
// signature.
type artifactUser interface {
	useArtifactStore(artifacts.Store)
}

type BaseTest struct {
	name         string
	nodeName     string
	node         ifaces.Node
	testType     string
	setup        []string
	teardown     []string
	skipIf       string
	skipUnless   string
	evaluations  map[string]eval.Evaluate
	captures     *captureStore
	captureSpecs []captureSpec
	// Retry: rerun produce+evaluate until pass or retryTimeout elapses.
	// Zero retryTimeout disables retrying.
	retryTimeout  time.Duration
	retryInterval time.Duration
	// peerNodes/nodeNames serve test types that span nodes (consistency);
	// single-node types use node/nodeName as before.
	peerNodes map[string]ifaces.Node
	nodeNames []string
	// expanded is set when the test entry was fanned out across several
	// nodes, so per-node artifacts get distinct names.
	expanded bool
	// loc and optionLocs locate the test and its options in the suite
	// file, for problems found after construction.
	loc        config.SourceLocation
	optionLocs map[string]config.SourceLocation
	// doc is the test's doc block, or nil.
	doc *config.DocConfig
}

// DocItem returns the test's doc block, nil when it has none, and whether
// the test was expanded from an entry naming several nodes.
func (t *BaseTest) DocItem() (*config.DocConfig, bool) {
	return t.doc, t.expanded
}

func (t *BaseTest) Name() string {
	return t.name
}

func (t *BaseTest) NodeName() string {
	return t.nodeName
}

// ShouldSkip evaluates the test's skip conditions on its node: skip_if
// skips when its command succeeds, skip_unless skips when its command
// fails. An error running a condition command is an error, not a skip —
// a broken condition must never silently pass as green or vanish as
// skipped.
func (t *BaseTest) ShouldSkip() (skip bool, reason string, err error) {
	if t.skipIf != "" {
		cmd, err := t.interpolateCaptures(t.skipIf)
		if err != nil {
			return false, "", err
		}
		result, err := t.node.Execute(cmd)
		if err != nil {
			return false, "", fmt.Errorf("skip_if command failed to run: %w", err)
		}
		if result.ExitCode == 0 {
			return true, fmt.Sprintf("skip_if condition met: %s", cmd), nil
		}
	}
	if t.skipUnless != "" {
		cmd, err := t.interpolateCaptures(t.skipUnless)
		if err != nil {
			return false, "", err
		}
		result, err := t.node.Execute(cmd)
		if err != nil {
			return false, "", fmt.Errorf("skip_unless command failed to run: %w", err)
		}
		if result.ExitCode != 0 {
			return true, fmt.Sprintf("skip_unless condition not met: %s", cmd), nil
		}
	}
	return false, "", nil
}

// runProducer is the shared test flow: run setup commands on the node,
// produce an execution result, always run teardown, then apply the test's
// evaluations. Evaluations run in sorted-name order so reported results are
// deterministic. A teardown failure is surfaced after evaluation so the
// test outcome isn't lost, but it still aborts the run since the system
// state is unknown at that point.
func (t *BaseTest) runProducer(produce func() (*execution.ExecutionResult, error), updater formatters.TestCompleter) (results map[string]*eval.EvaluateResult, err error) {
	return t.runProducerWith(produce, nil, updater)
}

// artifactsCheck is the check a test fails when its artifacts patterns
// matched nothing.
const artifactsCheck = "artifacts"

// runProducerWith is runProducer with collect, when non-nil, run once after
// the last attempt and before the teardown commands. A check collect
// returns is added to the results, so a failed collection fails the test
// as a failed evaluation does; an error from it is an error of the test.
func (t *BaseTest) runProducerWith(produce func() (*execution.ExecutionResult, error),
	collect func() (*eval.EvaluateResult, error), updater formatters.TestCompleter) (results map[string]*eval.EvaluateResult, err error) {

	// Run pre-execute commands; a failure here fails the test before it runs
	updater.Update("preparing")
	for _, cmd := range t.setup {
		if _, err = t.node.Execute(cmd); err != nil {
			updater.Error()
			return nil, err
		}
	}

	// The attempt loop reruns produce+evaluate for eventually-consistent
	// tests: a produce error, capture failure, or failing evaluation all
	// count as a retryable attempt until the retry timeout elapses. Setup
	// and teardown commands run once, outside the loop.
	var passed []bool
	var attemptErr error
	deadline := time.Now().Add(t.retryTimeout)
	attempt := 0
	for {
		attempt++
		if attempt == 1 {
			updater.Update("running")
		} else {
			updater.Update(fmt.Sprintf("retrying (attempt %d)", attempt))
		}
		results, passed, attemptErr = t.attempt(produce)
		if attemptErr == nil && allChecksPassed(passed) {
			break
		}
		if t.retryTimeout <= 0 || !time.Now().Add(t.retryInterval).Before(deadline) {
			break
		}
		time.Sleep(t.retryInterval)
	}

	var collected *eval.EvaluateResult
	if collect != nil {
		updater.Update("collecting artifacts")
		check, collectErr := collect()
		collected = check
		if collectErr != nil && attemptErr == nil {
			attemptErr = collectErr
		}
	}
	addCollected := func(results map[string]*eval.EvaluateResult) map[string]*eval.EvaluateResult {
		if collected == nil {
			return results
		}
		if results == nil {
			results = map[string]*eval.EvaluateResult{}
		}
		results[artifactsCheck] = collected
		if !collected.Passed {
			passed = append(passed, false)
		}
		return results
	}

	// Post-execute commands always run, even after a test failure, since
	// they are part of cleanup
	updater.Update("cleanup")
	var teardownErr error
	for _, cmd := range t.teardown {
		if _, cmdErr := t.node.Execute(cmd); cmdErr != nil {
			teardownErr = cmdErr
			break
		}
	}

	if attemptErr != nil {
		// A timeout is a test failure, not an infrastructure error: it must
		// respect stop-on-error and never skip the suite's teardown
		if errors.Is(attemptErr, ifaces.ErrCommandTimeout) {
			updater.Fail()
			return addCollected(map[string]*eval.EvaluateResult{
				"timeout": {Passed: false, Details: attemptErr.Error()},
			}), nil
		}
		updater.Error()
		return nil, attemptErr
	}

	results = addCollected(results)
	if teardownErr != nil {
		updater.Error()
		return results, teardownErr
	}

	updater.Complete(passed)
	return results, nil
}

// attempt runs the producer once and applies captures and evaluations.
func (t *BaseTest) attempt(produce func() (*execution.ExecutionResult, error)) (map[string]*eval.EvaluateResult, []bool, error) {
	start := time.Now()
	testResult, err := produce()
	if err != nil {
		return nil, nil, err
	}
	if testResult.Duration == 0 {
		testResult.Duration = time.Since(start)
	}

	// Drain both streams up front so buffered output is captured even when
	// no output-based evaluations are configured
	_, _ = testResult.StdoutBytes()
	_, _ = testResult.StderrBytes()

	// Record captured values for later tests. A capture that cannot be
	// extracted is an error: downstream tests depend on it.
	if len(t.captureSpecs) > 0 {
		stdout, _ := testResult.StdoutBytes()
		for _, spec := range t.captureSpecs {
			value := strings.TrimSpace(string(stdout))
			if spec.ext != nil {
				var extractErr error
				value, extractErr = spec.ext.extract(string(stdout))
				if extractErr != nil {
					return nil, nil, fmt.Errorf("capture %q in test %q: %w", spec.name, t.name, extractErr)
				}
			}
			t.captures.set(spec.name, value)
		}
	}

	names := make([]string, 0, len(t.evaluations))
	for name := range t.evaluations {
		names = append(names, name)
	}
	sort.Strings(names)

	results := make(map[string]*eval.EvaluateResult, len(names))
	passed := make([]bool, 0, len(names))
	for _, name := range names {
		result := t.evaluations[name].Verify(testResult)
		// Details quoting the node's output lose the values typed
		// sensitively on its console before anything reports them
		if text, ok := result.Details.(resultdetails.Redactable); ok {
			text.Redact(func(s string) string { return ifaces.RedactOutput(t.node, s) })
		}
		passed = append(passed, result.Passed)
		results[name] = result
	}
	return results, passed, nil
}

func allChecksPassed(passed []bool) bool {
	for _, p := range passed {
		if !p {
			return false
		}
	}
	return true
}

// runCommand is runProducer for the common case of a single node command.
// Capture references ({{capture.name}}) in the command resolve against
// values recorded by earlier tests.
func (t *BaseTest) runCommand(command string, timeout time.Duration, updater formatters.TestCompleter) (map[string]*eval.EvaluateResult, error) {
	command, err := t.interpolateCaptures(command)
	if err != nil {
		updater.Error()
		return nil, err
	}
	// Single-flight: a timed-out attempt's invocation is re-awaited by the
	// next retry attempt rather than overlapped by a new one
	return t.runProducer(ifaces.BoundedCommand(t.node, command, timeout), updater)
}

var _ ifaces.Test = &commandTest{}

// commandTest runs a node command and applies evaluations. Most test types
// are specializations that derive the command and checks from their options.
type commandTest struct {
	BaseTest
	command string
	timeout time.Duration
	// build produces the command at run time from values the caller has
	// already resolved. Probes use it so shell quoting is applied to the
	// substituted value: interpolating a capture into a command that was
	// quoted at construction time would let a value containing a quote
	// escape into the shell.
	build func(resolve func(string) (string, error)) (string, error)
	// transform reshapes the node's raw result before evaluation, so a
	// probe run on the node can present exactly what the equivalent
	// host-side implementation would.
	transform func(*execution.ExecutionResult) (*execution.ExecutionResult, error)
	// capture gives the command a DART_ARTIFACTS_DIR and collects what it
	// leaves there, and the files patterns name, after the last attempt.
	// Only the execute type sets it.
	capture  bool
	patterns []string
	store    artifacts.Store
}

func (t *commandTest) useArtifactStore(store artifacts.Store) {
	t.store = store
}

func (t *commandTest) Run(updater formatters.TestCompleter) (map[string]*eval.EvaluateResult, error) {
	if t.capture {
		return t.runCaptured(updater)
	}
	if t.transform == nil && t.build == nil {
		return t.runCommand(t.command, t.timeout, updater)
	}

	command, err := t.resolveCommand()
	if err != nil {
		updater.Error()
		return nil, err
	}
	if t.transform == nil {
		return t.runCommand(command, t.timeout, updater)
	}
	produce := ifaces.BoundedCommand(t.node, command, t.timeout)
	return t.runProducer(func() (*execution.ExecutionResult, error) {
		result, err := produce()
		if err != nil {
			return nil, err
		}
		return t.transform(result)
	}, updater)
}

// resolveCommand yields the command to run, resolving capture references
// before any shell quoting so a captured value is always data.
// runCaptured runs the command with an artifacts directory shared by every
// retry attempt, and collects from it once, after the last attempt and
// whether or not the test passed. Patterns that matched nothing fail the
// test's artifacts check; any other collection failure is a test error.
func (t *commandTest) runCaptured(updater formatters.TestCompleter) (map[string]*eval.EvaluateResult, error) {
	_, local := t.node.(*nodetypes.LocalNode)
	session, err := capture.Open(t.store, t.node, t.nodeName, local || t.node == nil, t.patterns)
	if err != nil {
		updater.Error()
		return nil, err
	}
	finished := false
	finish := func() (*eval.EvaluateResult, error) {
		finished = true
		err := session.Finish()
		if err == nil {
			return nil, nil
		}
		if missed, ok := capture.OnlyMissed(err); ok {
			return &eval.EvaluateResult{Passed: false, Details: missed.Error()}, nil
		}
		return nil, fmt.Errorf("collecting artifacts in test %q: %w", t.name, err)
	}
	// Removes the directory on the paths that never reach collection
	defer func() {
		if !finished {
			_ = session.Finish() // the test's own error is the one reported
		}
	}()

	command, err := t.interpolateCaptures(t.command)
	if err != nil {
		updater.Error()
		return nil, err
	}
	// Single-flight, as runCommand; a directory that cannot be made is an
	// error of the attempt, never the command's own result
	produce := ifaces.BoundedCommand(t.node, session.Wrap(command), t.timeout)
	return t.runProducerWith(func() (*execution.ExecutionResult, error) {
		result, err := produce()
		if err != nil {
			return nil, err
		}
		if err := session.SetupError(result); err != nil {
			return nil, err
		}
		return result, nil
	}, finish, updater)
}

func (t *commandTest) resolveCommand() (string, error) {
	if t.build != nil {
		return t.build(t.interpolateCaptures)
	}
	return t.interpolateCaptures(t.command)
}

// CreateTests creates a slice of Test objects from a slice of TestConfig objects
func CreateTests(configs []*config.TestConfig, nodes map[string]ifaces.Node, opts ...CreateOption) (tests []ifaces.Test, err error) {
	var o createOptions
	for _, opt := range opts {
		opt(&o)
	}
	tests = make([]ifaces.Test, 0)

	// Sort tests by order; a stable sort preserves config-file order for
	// tests that share an Order value
	sort.SliceStable(configs, func(i, j int) bool {
		return configs[i].Order < configs[j].Order
	})

	// One capture store per suite: values recorded by earlier tests are
	// available to later ones
	captures := newCaptureStore()

	for _, cfg := range configs {

		// After expansion, each config has exactly one node
		nodeName := cfg.Node[0]
		node, ok := nodes[nodeName]
		if !ok {
			return nil, &config.ConfigError{
				Message:  fmt.Sprintf("node %q not found (referenced in test %q)", nodeName, cfg.Name),
				Location: cfg.NodeLoc,
			}
		}

		factory, ok := testFactories[cfg.Type]
		if !ok {
			return nil, &config.ConfigError{
				Message:  fmt.Sprintf("unknown test type %q", cfg.Type),
				Location: cfg.TypeLoc,
			}
		}

		base := BaseTest{
			name:       cfg.Name,
			nodeName:   nodeName,
			node:       node,
			peerNodes:  nodes,
			nodeNames:  cfg.Node,
			testType:   cfg.Type,
			setup:      cfg.Setup,
			teardown:   cfg.Teardown,
			skipIf:     cfg.SkipIf,
			skipUnless: cfg.SkipUnless,
			captures:   captures,
			expanded:   cfg.Expanded,
			loc:        cfg.Loc,
			optionLocs: cfg.OptionLocs,
			doc:        cfg.Doc,
		}
		if cfg.Retry != nil {
			if cfg.Retry.Timeout <= 0 {
				return nil, &config.ConfigError{
					Message:  fmt.Sprintf("retry.timeout must be positive in test %q", cfg.Name),
					Location: cfg.Loc,
				}
			}
			if cfg.Retry.Interval < 0 {
				return nil, &config.ConfigError{
					Message:  fmt.Sprintf("retry.interval must not be negative in test %q", cfg.Name),
					Location: cfg.Loc,
				}
			}
			interval := cfg.Retry.Interval
			if interval == 0 {
				interval = 2
			}
			if interval >= cfg.Retry.Timeout {
				return nil, &config.ConfigError{
					Message:  fmt.Sprintf("retry.interval (%vs) must be smaller than retry.timeout (%vs) in test %q or retry can never engage", interval, cfg.Retry.Timeout, cfg.Name),
					Location: cfg.Loc,
				}
			}
			base.retryTimeout = time.Duration(cfg.Retry.Timeout * float64(time.Second))
			base.retryInterval = time.Duration(interval * float64(time.Second))
		}

		// The factory's option reads define the type's option set: whatever
		// it never asked for is not an option of that type
		finish := beginTracking()
		test, err := factory(base, cfg.Options)
		accepted := acceptedKeys()
		unknown := finish(cfg.Options)
		if err != nil {
			return nil, locatedOptionError(cfg, err)
		}
		if len(unknown) > 0 {
			return nil, unknownOptionError(cfg, unknown, accepted)
		}
		if user, ok := test.(artifactUser); ok {
			user.useArtifactStore(o.artifacts)
		}
		tests = append(tests, test)

	}
	return tests, nil
}

// The opt* helpers validate raw option values for tests. A
// present-but-wrong-typed option is a config error, never a silent zero
// value. Keys are tried in order so documented aliases (path/filename) work.

func optString(testName string, opts map[string]interface{}, keys ...string) (value string, present bool, err error) {
	noteOption(keys...)
	for _, key := range keys {
		raw, ok := opts[key]
		if !ok {
			continue
		}
		s, ok := raw.(string)
		if !ok {
			return "", true, fmt.Errorf("%s must be a string in test %q (got %T)", key, testName, raw)
		}
		return s, true, nil
	}
	return "", false, nil
}

func requiredString(testName string, opts map[string]interface{}, keys ...string) (string, error) {
	value, present, err := optString(testName, opts, keys...)
	if err != nil {
		return "", err
	}
	if !present || value == "" {
		return "", fmt.Errorf("%s is required in test %q", keys[0], testName)
	}
	return value, nil
}

func coerceInt(v interface{}) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		if n != float64(int(n)) {
			return 0, false
		}
		return int(n), true
	}
	return 0, false
}

func coerceFloat(v interface{}) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// optStringList reads an option holding a list of strings.
func optStringList(testName string, opts map[string]interface{}, key string) ([]string, error) {
	noteOption(key)
	raw, ok := opts[key]
	if !ok {
		return nil, nil
	}
	list, ok := raw.([]interface{})
	if !ok {
		return nil, fmt.Errorf("%s must be an array of strings in test %q (got %T)", key, testName, raw)
	}
	values := make([]string, len(list))
	for i, item := range list {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s entry is not a string in test %q (got %T)", key, testName, item)
		}
		if strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("%s entries must not be empty in test %q", key, testName)
		}
		values[i] = s
	}
	return values, nil
}

func optInt(testName string, opts map[string]interface{}, key string, def int) (int, error) {
	noteOption(key)
	raw, ok := opts[key]
	if !ok {
		return def, nil
	}
	n, ok := coerceInt(raw)
	if !ok {
		return 0, fmt.Errorf("%s must be an integer in test %q (got %v)", key, testName, raw)
	}
	return n, nil
}

func optFloat(testName string, opts map[string]interface{}, key string, def float64) (float64, error) {
	noteOption(key)
	raw, ok := opts[key]
	if !ok {
		return def, nil
	}
	f, ok := coerceFloat(raw)
	if !ok {
		return 0, fmt.Errorf("%s must be a number in test %q (got %v)", key, testName, raw)
	}
	return f, nil
}

// evaluateSpec returns the raw `evaluate` block, or an empty map when absent.
func evaluateSpec(testName string, opts map[string]interface{}) (map[string]interface{}, error) {
	noteOption("evaluate")
	raw, ok := opts["evaluate"]
	if !ok {
		return map[string]interface{}{}, nil
	}
	spec, ok := raw.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("evaluate must be a map in test %q (got %T)", testName, raw)
	}
	return spec, nil
}
