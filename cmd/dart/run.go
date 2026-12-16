package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/browser"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/engine/actions"
	"github.com/bgrewell/dart/internal/environment"
	"github.com/bgrewell/dart/internal/exitcode"
	"github.com/bgrewell/dart/internal/manual"
	"github.com/bgrewell/dart/internal/procedure"
	"github.com/bgrewell/dart/internal/runrecord"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
)

const runUsage = `Usage: dart run <procedure file | procedure id> [flags]

Runs a procedure (kind: procedure). A file path runs that file; an id is
looked up in the definitions under --path. The procedure is validated
first, and nothing runs if it is invalid.

Flags:
  --input name=value       a procedure input (repeatable)
  --env file|id            the environment to run against: its nodes are the
                           targets, set up before the first step and cleaned
                           up after the last (an id is looked up under --path)
  --cleanup created|none|all
                           what the environment's cleanup removes (default
                           created: what this run created)
  --env-value name=value   a value for {{env.name}}, over the environment's
                           (repeatable)
  --secrets file           a YAML file of secrets for {{secret.name}}; a
                           secret not in it is read from DART_SECRET_<NAME>
  --path dir               where to find a procedure given by id (default .)
  --expect-outcome name    the outcome the run must end with to pass
                           (default: the procedure's default outcome)
  --artifacts-dir dir      the run record's directory, which must be new or
                           empty (default dart-artifacts/<run id>)
  --format text|json       output format (default text)
  --color auto|always|never
  -v, --verbose            show a failed command's full stdout and stderr
  --non-interactive        never ask a person: manual steps are blocked
                           (as when stdin or stdout is not a terminal)
  --operator name          who confirms manual steps (default: the OS user)
  --answers file           confirm manual steps from a YAML file, as an
                           agent; needs --allow-agent-confirmation
  --allow-agent-confirmation
                           let --answers confirm manual steps

Every input, env, secret and os reference is resolved before the first
step runs; if any cannot be, nothing runs.

Exit codes: 0 passed with the expected outcome, 1 failed or ended with
another outcome, 2 invalid definition, usage, or a value that cannot be
resolved, 3 unclassified, 4 incomplete (a manual step was blocked), 5 an action or infrastructure error, two
outcomes at once, or the run was interrupted. Suites run with dart test.
`

// runEnv is what dart run takes from the process, so tests can supply it.
type runEnv struct {
	lookupEnv func(string) (string, bool)
	// environ lists the process environment, as os.Environ does; every
	// DART_SECRET_* variable in it is redacted
	environ func() []string
	nodes   map[string]ifaces.Node
	isTTY   bool
	// stdin is where a person answers manual steps; stdinTTY says it is a
	// terminal. A run asks only when stdin and stdout are terminals.
	stdin    io.Reader
	stdinTTY bool
	// user is the operator when --operator names nobody.
	user func() string
	// stepHook, when set, sees each step's result as it ends; for tests.
	stepHook func(*engine.StepResult)
	// buildEnv constructs an environment's nodes and platforms; nil means
	// environment.Build. For tests.
	buildEnv environment.Builder
	// managedDir is the directory dart browser install fills by default;
	// nil means there is none, as in tests.
	managedDir func() string
}

// runRun implements dart run.
func runRun(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return runProcedure(ctx, args, stdout, stderr, runEnv{
		lookupEnv:  os.LookupEnv,
		environ:    os.Environ,
		nodes:      map[string]ifaces.Node{actions.LocalTarget: nodetypes.NewLocalNode(actions.LocalTarget, nil, ".")},
		isTTY:      isTerminal(stdout),
		stdin:      os.Stdin,
		stdinTTY:   isTerminal(os.Stdin),
		user:       manual.CurrentUser,
		managedDir: browser.DefaultManagedDir,
	})
}

// keyValues is a repeatable name=value flag.
type keyValues struct {
	flag   string
	values map[string]string
}

func (kv *keyValues) String() string { return "" }

func (kv *keyValues) Set(s string) error {
	name, value, ok := strings.Cut(s, "=")
	if !ok || name == "" {
		return fmt.Errorf("--%s takes name=value, not %q", kv.flag, s)
	}
	if _, dup := kv.values[name]; dup {
		return fmt.Errorf("--%s %s is given twice", kv.flag, name)
	}
	kv.values[name] = value
	return nil
}

type runFlags struct {
	inputs, env     keyValues
	expectOutcome   string
	secrets         string
	artifactsDir    string
	path            string
	format          string
	color           string
	verbose         bool
	target          string
	envRef, cleanup string
	resume          string
	// The manual step flags
	nonInteractive bool
	operator       string
	answers        string
	allowAgent     bool
}

func parseRunFlags(args []string) (*runFlags, error) {
	f := &runFlags{inputs: keyValues{flag: "input", values: map[string]string{}}, env: keyValues{flag: "env-value", values: map[string]string{}}}
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Var(&f.inputs, "input", "")
	fs.Var(&f.env, "env-value", "")
	fs.StringVar(&f.envRef, "env", "", "")
	fs.StringVar(&f.cleanup, "cleanup", "", "")
	fs.StringVar(&f.resume, "resume", "", "")
	fs.StringVar(&f.secrets, "secrets", "", "")
	fs.StringVar(&f.expectOutcome, "expect-outcome", "", "")
	fs.StringVar(&f.path, "path", ".", "")
	fs.StringVar(&f.artifactsDir, "artifacts-dir", "", "")
	fs.StringVar(&f.format, "format", "text", "")
	fs.StringVar(&f.color, "color", "auto", "")
	fs.BoolVar(&f.verbose, "v", false, "")
	fs.BoolVar(&f.verbose, "verbose", false, "")
	fs.BoolVar(&f.nonInteractive, "non-interactive", false, "")
	fs.StringVar(&f.operator, "operator", "", "")
	fs.StringVar(&f.answers, "answers", "", "")
	fs.BoolVar(&f.allowAgent, "allow-agent-confirmation", false, "")
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
	switch {
	case len(positional) == 0:
		return nil, errors.New("no procedure given")
	case len(positional) > 1:
		return nil, fmt.Errorf("one procedure at a time; also given %q", positional[1])
	case f.format != "text" && f.format != "json":
		return nil, fmt.Errorf("unknown format %q: use text or json", f.format)
	case f.color != "auto" && f.color != "always" && f.color != "never":
		return nil, fmt.Errorf("unknown color mode %q: use auto, always or never", f.color)
	}
	f.target = positional[0]
	return f, nil
}

// runProcedure is dart run with its environment given.
func runProcedure(ctx context.Context, args []string, stdout, stderr io.Writer, env runEnv) int {
	f, err := parseRunFlags(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprint(stdout, runUsage)
			return exitcode.Passed
		}
		_, _ = fmt.Fprintf(stderr, "dart run: %s\n\n%s", strings.TrimPrefix(err.Error(), "flag provided but not defined: "), runUsage)
		return exitcode.Usage
	}
	usageErr := func(format string, a ...any) int {
		_, _ = fmt.Fprintf(stderr, "dart run: "+format+"\n", a...)
		return exitcode.Usage
	}

	if f.answers != "" && !f.allowAgent {
		return usageErr("an agent cannot confirm manual steps unless --allow-agent-confirmation is set")
	}
	resume, err := parseResume(f.resume)
	if err != nil {
		return usageErr("%v", err)
	}
	if resume != nil && f.envRef == "" {
		return usageErr("--resume needs --env: a checkpoint restores the environment's nodes")
	}
	redactor := &engine.Redactor{}
	confirmer, answers, err := newConfirmer(f, env, stdout, stderr, redactor)
	if err != nil {
		return usageErr("%v", err)
	}
	pe, envIssues, err := environmentFlags(f.envRef, f.cleanup, f.path, env)
	if err != nil {
		return usageErr("%v", err)
	}
	if envIssues.HasErrors() {
		reportDefinitionErrors(envIssues, f.format, stdout)
		return exitcode.Usage
	}
	host := newBrowserHost(env)
	reg, err := newRegistry(pe.actionOptions(actions.Options{Confirmer: confirmer, Browser: host, Secrets: redactor.Values}, env))
	if err != nil {
		return usageErr("%v", err)
	}
	doc, contributors, issues, err := findProcedure(f.target, f.path, reg)
	if err != nil {
		return usageErr("%v", err)
	}
	if doc.Suite != nil {
		return usageErr("%s is a suite: run it with dart test", f.target)
	}
	if doc.Environment != nil {
		return usageErr("%s is an environment: run a procedure against it with --env", f.target)
	}
	plan, compileIssues := engine.Compile(doc, reg)
	issues = issues.Merge(envIssues).Merge(compileIssues)
	if issues.HasErrors() {
		reportDefinitionErrors(issues, f.format, stdout)
		return exitcode.Usage
	}
	expected, err := expectedOutcome(plan, f.expectOutcome)
	if err != nil {
		return usageErr("%v", err)
	}
	if answers != nil {
		if errs := answers.Check(doc.Procedure); len(errs) > 0 {
			return usageErr("%v", errors.Join(errs...))
		}
	}

	secrets, secretsErr := loadSecrets(f.secrets, env.lookupEnv)
	secrets.RedactAll(redactor, env.environment())
	prep := prepareRun(runRequest{
		doc: doc, contributors: contributors, plan: plan, reg: reg,
		inputs: f.inputs.values, env: f.env.values, secrets: secrets, secretsErr: secretsErr,
		lookupOS: env.lookupEnv, dir: f.artifactsDir, redactor: redactor, warn: stderr, environment: pe, browser: host,
		resume: resume,
	})
	switch {
	case prep.dirErr != nil:
		_, _ = fmt.Fprintf(stderr, "dart run: %s\nnothing ran\n", dirErrMessage(prep.dirErr))
		if errors.Is(prep.dirErr, runrecord.ErrNotEmpty) {
			return exitcode.Usage
		}
		return exitcode.Infrastructure
	case prep.refusal != "":
		_, _ = fmt.Fprintf(stderr, "dart run: %s\nnothing ran; the refused run is recorded in %s\n", strings.ReplaceAll(prep.refusal, "\n", "\ndart run: "), prep.result.RunDir)
		if prep.recordErr != nil {
			_, _ = fmt.Fprintf(stderr, "dart run: the run record is incomplete: %v\n", prep.recordErr)
		}
		if prep.infra {
			return exitcode.Infrastructure
		}
		return exitcode.Usage
	}

	var out *runPrinter
	if f.format == "text" {
		out = newRunPrinter(stdout, useColor(f.color, env.isTTY), f.verbose)
		out.header(doc.Procedure)
	}
	if out != nil {
		prep.setup.onEvent = func(ev engine.Event) {
			if ev.Type == engine.EventEnvironmentSetupFinished || ev.Type == engine.EventEnvironmentCleanupFinished {
				out.environment(ev)
			}
		}
	}
	result, recordErr := executeRun(ctx, prep.setup, func(sr *engine.StepResult) {
		if out != nil {
			out.step(sr)
		}
		if env.stepHook != nil {
			env.stepHook(sr)
		}
	})
	if f.format == "json" {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(result); err != nil {
			_, _ = fmt.Fprintf(stderr, "dart run: %v\n", err)
		}
	} else {
		out.summary(result, expected)
	}
	if result.Interrupted && result.Error != "" {
		_, _ = fmt.Fprintf(stderr, "dart run: %s; the run record is in %s\n", result.Error, result.RunDir)
	}
	code := runExitCode(result, expected)
	if msg := cleanupFailure(result); msg != "" {
		_, _ = fmt.Fprintf(stderr, "dart run: %s\n", msg)
		if code == exitcode.Passed {
			code = exitcode.Infrastructure
		}
	}
	if recordErr != nil {
		_, _ = fmt.Fprintf(stderr, "dart run: the run record is incomplete: %v\n", recordErr)
		if code == exitcode.Passed {
			code = exitcode.Infrastructure
		}
	}
	return code
}

// expectedOutcome is the outcome a run must end with to pass: the one
// --expect-outcome names, or the default.
func expectedOutcome(plan *engine.Plan, flagValue string) (string, error) {
	if flagValue == "" {
		if plan.Default == nil {
			return "", nil
		}
		return plan.Default.Outcome.Name, nil
	}
	if _, ok := plan.Outcomes[flagValue]; !ok {
		names := make([]string, 0, len(plan.Procedure.Outcomes))
		for _, o := range plan.Procedure.Outcomes {
			names = append(names, o.Name)
		}
		return "", fmt.Errorf("--expect-outcome %s: procedure %s has no such outcome (it has %s)", flagValue, plan.Procedure.ID, strings.Join(names, ", "))
	}
	return flagValue, nil
}

// environment lists the process environment; nothing when environ is
// not set.
func (e runEnv) environment() []string {
	if e.environ == nil {
		return nil
	}
	return e.environ()
}

// loadSecrets reads the secrets file, if one is given. A file that
// cannot be read is reported with pre-flight's problems.
func loadSecrets(file string, lookupEnv func(string) (string, bool)) (*engine.Secrets, error) {
	secrets := &engine.Secrets{LookupEnv: lookupEnv}
	if file == "" {
		return secrets, nil
	}
	values, err := engine.LoadSecretsFile(file)
	if err != nil {
		return secrets, err
	}
	secrets.File, secrets.FilePath = values, file
	return secrets, nil
}

func dirErrMessage(err error) string {
	return strings.TrimPrefix(err.Error(), runrecord.ErrNotEmpty.Error()+": ")
}

// runRequest is one procedure run to make, for dart run or for a case of
// dart test.
type runRequest struct {
	doc *procedure.Document
	// contributors are the definition files the run uses: the
	// procedure's, and those of the procedures it requires
	contributors []*procedure.Document
	plan         *engine.Plan
	reg          *engine.Registry
	inputs       map[string]string
	env          map[string]string
	secrets      *engine.Secrets
	// secretsErr is a secrets file that could not be read, reported with
	// pre-flight's problems
	secretsErr error
	lookupOS   func(string) (string, bool)
	// dir is the run directory; empty means dart-artifacts/<run id>
	dir      string
	redactor *engine.Redactor
	warn     io.Writer
	// environment is the run's environment; nil when it has none
	environment *procEnvironment
	// sharedEnv is set when a suite sets the environment up and cleans it
	// up, around every case
	sharedEnv bool
	// browser gives the run its browser helper; nil when it has none
	browser *browserHost
	// resume is the checkpoint the run resumes from; nil runs from the
	// first step
	resume *resumeRef
	// resumed is a resume already planned, as by a suite before it sets
	// its environment up; it wins over resume
	resumed *engine.Resume
}

// preparedRun is a run ready to start, or why it cannot.
type preparedRun struct {
	// setup is set whenever the record exists, refused runs included
	setup *runSetup
	// dirErr is a run directory that could not be used: nothing is
	// recorded
	dirErr error
	// refusal is pre-flight's report of why the run cannot start; the
	// refused run is recorded, with result
	refusal string
	// infra is set when the refusal is the browser helper's alone: Node
	// or Playwright missing or too old, which no fix to the definition
	// or its inputs mends
	infra     bool
	result    *engine.RunResult
	recordErr error
}

// prepareRun creates the run's record, binds its inputs and runs
// pre-flight. A refused run is recorded as such.
func prepareRun(req runRequest) preparedRun {
	runID := engine.NewRunID(time.Now())
	dir := req.dir
	if dir == "" {
		dir = filepath.Join(artifacts.RootDir, runID)
	}
	proc := req.doc.Procedure
	rec, err := runrecord.New(dir, runrecord.Options{RunID: runID, Procedure: proc.ID, Redactor: req.redactor, Warn: req.warn})
	if err != nil {
		return preparedRun{dirErr: err}
	}
	inputs, inputErr := engine.BindInputs(proc, req.inputs, req.redactor)
	resolver := &engine.Resolver{Inputs: inputs, Secrets: req.secrets, LookupOS: req.lookupOS, Redactor: req.redactor}
	envValues, envErr := req.environment.envValues(req.env, resolver)
	resolver.Env = envValues
	if req.environment != nil {
		resolver.Nodes = req.environment.env
	}
	meta := runrecord.Meta{
		Build:       buildMeta(version, rev, date, debug.ReadBuildInfo),
		EnvValues:   envValues,
		Environment: req.environment.meta(),
	}
	contributors := req.contributors
	if req.environment != nil {
		contributors = append(append([]*procedure.Document{}, contributors...), req.environment.doc)
	}
	for _, in := range proc.Inputs {
		if in.Type == procedure.TypeSecret {
			meta.SecretInputs = append(meta.SecretInputs, in.Name)
		}
	}
	setup := &runSetup{doc: req.doc, contributors: contributors, plan: req.plan, resolver: resolver, redactor: req.redactor, rec: rec, meta: meta, runID: runID, environment: req.environment, shared: req.sharedEnv, browser: req.browser, warn: req.warn}
	err = errors.Join(inputErr, req.secretsErr, envErr, engine.Preflight(proc, req.reg, resolver))
	// A resume is checked once everything else passes, as its last check
	// reaches the nodes' hosts
	switch {
	case err != nil:
	case req.resumed != nil:
		setup.resume = req.resumed
	case req.resume != nil:
		var warnings []string
		setup.resume, warnings, err = planResume(req, resolver)
		for _, w := range warnings {
			if req.warn != nil {
				_, _ = fmt.Fprintf(req.warn, "warning: %s\n", w) // best effort: shown, not recorded
			}
		}
	}
	// A run that uses a browser starts its helper now, so that a missing
	// Node or Playwright refuses it before anything runs; the helper then
	// serves the run. Browsers launch when a session opens
	var browserErr error
	if req.browser != nil {
		req.browser.begin(filepath.Dir(req.doc.Path))
		if engine.UsesBrowser(proc, req.reg) {
			browserErr = req.browser.start()
		}
	}
	if err != nil || browserErr != nil {
		msg := req.redactor.String(errors.Join(err, browserErr).Error())
		var endErr error
		if req.browser != nil {
			setup.meta.Drivers, endErr = req.browser.end(rec)
		}
		if req.environment != nil && !req.sharedEnv {
			// Nothing was set up, but checking a resume connects to the
			// nodes' hosts: those connections are closed
			_, closeErr := req.environment.env.Cleanup()
			endErr = errors.Join(endErr, closeErr)
		}
		result, recordErr := recordRefused(setup, msg)
		return preparedRun{setup: setup, refusal: msg, infra: err == nil, result: result, recordErr: errors.Join(redactedErr(req.redactor, endErr), recordErr)}
	}
	return preparedRun{setup: setup}
}

// recordRefused finishes the record of a run pre-flight refused: no step
// ran, so every step is skipped, and the result's error is pre-flight's
// report.
func recordRefused(s *runSetup, msg string) (*engine.RunResult, error) {
	now := time.Now()
	result := &engine.RunResult{RunID: s.runID, Procedure: s.doc.Procedure.ID, Title: s.doc.Procedure.Title,
		Status: engine.RunError, Error: msg, Started: now, Ended: now, Inputs: map[string]any{}, Steps: []*engine.StepResult{}}
	for k, v := range s.resolver.Inputs {
		result.Inputs[k] = s.redactor.Value(v)
	}
	for _, ps := range s.plan.Steps {
		result.Steps = append(result.Steps, &engine.StepResult{ID: ps.Step.ID, Title: ps.Step.Title, Status: engine.StepSkipped})
	}
	errs := []error{}
	errs = append(errs, addDefinitions(s.rec, s.contributors)...)
	s.rec.Event(engine.Event{Type: engine.EventRunStarted, Status: "running"})
	d := int64(0)
	s.rec.Event(engine.Event{Type: engine.EventRunFinished, Status: string(result.Status), DurationMS: &d, Message: msg})
	s.meta.Inputs = result.Inputs
	s.meta.Secrets = s.resolver.SecretNames()
	errs = append(errs, s.rec.Finish(result, runrecord.Refused, s.meta))
	return result, redactedErr(s.redactor, errors.Join(errs...))
}

func redactedErr(r *engine.Redactor, err error) error {
	if err == nil {
		return nil
	}
	return errors.New(r.String(err.Error()))
}

// runSetup is a run ready to start: validated, pre-flighted, and with its
// record created.
type runSetup struct {
	doc          *procedure.Document
	contributors []*procedure.Document
	plan         *engine.Plan
	resolver     *engine.Resolver
	redactor     *engine.Redactor
	rec          *runrecord.Recorder
	meta         runrecord.Meta
	runID        string
	// environment is set up before the first step and cleaned up after
	// the last, unless shared, when the suite does both; nil when the run
	// has no environment
	environment *procEnvironment
	shared      bool
	// onEvent, when set, sees each event after it is recorded
	onEvent func(engine.Event)
	// browser gives the run its browser helper; nil when it has none
	browser *browserHost
	// warn shows a step's warnings as the run goes; nil shows none
	warn io.Writer
	// resume is where the run resumes; nil runs from the first step
	resume *engine.Resume
}

// executeRun runs the plan and finishes its record, whatever happens: a
// run that fails, is canceled or panics still leaves results.json,
// junit.xml and manifest.json beside its events. onStep sees each step's
// result as it ends. A panic ends the run as interrupted, with status
// error. The returned error is a problem writing the record, redacted.
func executeRun(ctx context.Context, s *runSetup, onStep func(*engine.StepResult)) (result *engine.RunResult, recordErr error) {
	rec := s.rec
	started := time.Now()
	var seen []*engine.StepResult
	errs := []error{}
	finish := func(r *engine.RunResult, completion runrecord.Completion) {
		if s.browser != nil {
			// The run's sessions are closed: the helper ends with the run
			drivers, err := s.browser.end(rec)
			s.meta.Drivers = drivers
			errs = append(errs, err)
		}
		if !s.shared {
			errs = append(errs, s.environment.write(rec))
		}
		s.meta.Inputs = r.Inputs
		s.meta.Secrets = s.resolver.SecretNames()
		errs = append(errs, rec.Finish(r, completion, s.meta))
		recordErr = redactedErr(s.redactor, errors.Join(errs...))
	}
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		// What the executor did not finish: the steps reported so far,
		// and the main steps after them as skipped
		result = &engine.RunResult{RunID: s.runID, Procedure: s.doc.Procedure.ID, Title: s.doc.Procedure.Title,
			Status: engine.RunError, Started: started, Ended: time.Now(), Inputs: map[string]any{}, Steps: seen,
			Error: s.redactor.String(fmt.Sprintf("internal error: %v", p)), Interrupted: true}
		for k, v := range s.resolver.Inputs {
			result.Inputs[k] = s.redactor.Value(v)
		}
		ran := map[string]bool{}
		for _, sr := range seen {
			ran[sr.ID] = true
		}
		for _, ps := range s.plan.Steps {
			if !ran[ps.Step.ID] {
				result.Steps = append(result.Steps, &engine.StepResult{ID: ps.Step.ID, Title: ps.Step.Title, Status: engine.StepSkipped})
			}
		}
		result.DurationMS = result.Ended.Sub(result.Started).Milliseconds()
		rec.Event(engine.Event{Type: engine.EventRunFinished, Status: string(result.Status), Message: result.Error})
		finish(result, runrecord.Interrupted)
	}()

	errs = append(errs, addDefinitions(rec, s.contributors)...)
	opts := []engine.ExecutorOption{
		engine.WithRunID(s.runID),
		engine.WithFiles(rec.StepFiles),
		engine.WithLogs(rec.StepLogs),
		engine.WithAPI(rec.StepAPI),
		engine.WithEvidence(rec.StepEvidence),
		engine.OnEvent(func(ev engine.Event) {
			rec.Event(ev)
			if ev.Type == engine.EventStepWarning && s.warn != nil {
				_, _ = fmt.Fprintf(s.warn, "warning: step %s: %s\n", ev.Step, ev.Message) // best effort: the event is recorded
			}
			if s.onEvent != nil {
				s.onEvent(ev)
			}
		}),
		engine.OnStepFinished(func(sr *engine.StepResult) {
			seen = append(seen, sr)
			if onStep != nil {
				onStep(sr)
			}
		}),
	}
	if s.environment != nil && !s.shared {
		opts = append(opts, engine.WithEnvironment(s.environment.env))
	}
	opts = append(opts, engine.WithCheckpoints(func(st *engine.CheckpointState) error {
		// A suite's case runs against the suite's environment, which the
		// executor does not see
		if s.environment != nil {
			st.Environment = s.environment.env.ID()
			nodes, err := environment.NodeDigests(s.environment.doc.Environment, st.Nodes)
			if err != nil {
				return err
			}
			st.NodeDefinitions = nodes
		}
		return rec.WriteCheckpoint(st)
	}))
	if s.resume != nil {
		opts = append(opts, engine.WithResume(s.resume))
	}
	result = engine.NewExecutor(s.resolver, s.redactor, opts...).Run(ctx, s.plan)
	completion := runrecord.Completed
	switch {
	case result.Status == engine.RunCanceled:
		completion = runrecord.Canceled
	case result.Interrupted:
		completion = runrecord.Interrupted
	}
	finish(result, completion)
	return result, recordErr
}

// runExitCode maps how a run ended to the process exit code. A run
// passes only when its status is passed and it ended with the expected
// outcome.
func runExitCode(res *engine.RunResult, expected string) int {
	switch res.Status {
	case engine.RunPassed:
		if res.Outcome != expected {
			return exitcode.Failed
		}
		return exitcode.Passed
	case engine.RunFailed:
		return exitcode.Failed
	case engine.RunUnclassified:
		return exitcode.Unclassified
	case engine.RunIncomplete:
		return exitcode.Incomplete
	}
	return exitcode.Infrastructure
}

// findProcedure loads the procedure target names: a file, or an id under
// dir. Only the issues in the procedure's own file are returned, so a
// broken file elsewhere under dir does not stop the run. contributors
// are the files the run uses: the procedure's, then those of the loaded
// procedures its requires: name, transitively.
func findProcedure(target, dir string, reg *engine.Registry) (doc *procedure.Document, contributors []*procedure.Document, issues procedure.Issues, err error) {
	var set *procedure.Set
	if info, statErr := os.Stat(target); statErr == nil && !info.IsDir() {
		set, issues = procedure.Check([]string{target}, procedure.WithCatalog(reg))
		if len(set.Documents) == 0 {
			if issues.HasErrors() {
				return &procedure.Document{Path: target}, nil, issues, nil
			}
			return nil, nil, nil, fmt.Errorf("%s holds no procedure", target)
		}
		doc = set.Documents[0]
	} else {
		if strings.HasSuffix(target, ".yaml") || strings.HasSuffix(target, ".yml") {
			return nil, nil, nil, fmt.Errorf("%s: no such file", target)
		}
		var all procedure.Issues
		set, all = procedure.Check([]string{dir}, procedure.WithCatalog(reg))
		for _, d := range set.Documents {
			if d.ID() == target {
				doc = d
				break
			}
		}
		if doc == nil {
			return nil, nil, nil, fmt.Errorf("no procedure with id %q under %s (pass a file, or --path the directory that holds it)", target, dir)
		}
		for _, i := range all {
			if i.File == doc.Path {
				issues = append(issues, i)
			}
		}
	}
	return doc, requiredDocuments(set, doc), issues, nil
}

// requiredDocuments returns doc and the documents of the procedures it
// requires, transitively, each once.
func requiredDocuments(set *procedure.Set, doc *procedure.Document) []*procedure.Document {
	byID := map[string]*procedure.Document{}
	for _, d := range set.Documents {
		if d.Procedure != nil {
			byID[d.ID()] = d
		}
	}
	out := []*procedure.Document{doc}
	seen := map[*procedure.Document]bool{doc: true}
	for i := 0; i < len(out); i++ {
		if out[i].Procedure == nil {
			continue
		}
		for _, r := range out[i].Procedure.Requires {
			if d := byID[r.Value]; d != nil && !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	return out
}

// reportDefinitionErrors prints definition problems as dart validate does.
func reportDefinitionErrors(issues procedure.Issues, format string, w io.Writer) {
	issues.Sort()
	if format == "json" {
		report := validateReport{Valid: false, Errors: issues.Count(procedure.SeverityError), Warnings: issues.Count(procedure.SeverityWarning), Issues: []issueReport{}}
		for _, i := range issues {
			report.Issues = append(report.Issues, issueReport{File: i.File, Line: i.Pos.Line, Column: i.Pos.Column, Severity: string(i.Severity), Message: i.Message})
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report) // a failed write to the output has nowhere to be reported
		return
	}
	for _, i := range issues {
		_, _ = fmt.Fprintln(w, i.String())
	}
	_, _ = fmt.Fprintln(w, "the procedure is not valid; nothing ran")
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func useColor(mode string, tty bool) bool {
	switch mode {
	case "always":
		return true
	case "never":
		return false
	}
	return tty && os.Getenv("NO_COLOR") == ""
}

// unstamped is the value of the version variables in a build whose
// ldflags did not set them.
const unstamped = "dev"

// buildMeta describes this build for the run record. When the ldflags
// did not stamp the commit, as with go build or go run, the commit and
// whether the tree was dirty come from the version control details Go
// records in the binary, when there are any.
func buildMeta(version, rev, date string, readInfo func() (*debug.BuildInfo, bool)) runrecord.Build {
	b := runrecord.Build{Version: version, Commit: rev, BuildDate: date}
	if rev != unstamped {
		return b
	}
	info, ok := readInfo()
	if !ok || info == nil {
		return b
	}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			b.Commit = s.Value
		case "vcs.modified":
			dirty := s.Value == "true"
			b.Dirty = &dirty
		}
	}
	return b
}

// addDefinitions copies definitions into the record, with the scripts
// their script steps run.
func addDefinitions(rec *runrecord.Recorder, docs []*procedure.Document) []error {
	var errs []error
	for _, d := range docs {
		errs = append(errs, rec.AddDefinition(d))
		if d.Procedure == nil {
			continue
		}
		for _, st := range d.Procedure.AllSteps() {
			if st.Script == nil {
				continue
			}
			name := st.Script.Run
			if name == "" {
				name, _, _ = strings.Cut(st.Script.Playwright, "#")
			}
			if name == "" {
				continue
			}
			rel, err := procedure.ScriptPath(name)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			errs = append(errs, rec.AddScript(d.Path, rel, filepath.Join(filepath.Dir(d.Path), rel)))
		}
	}
	return errs
}

// newConfirmer is who confirms the run's manual steps: an answers file,
// when one is given, then a person at the terminal, when the run is
// interactive. A run with neither has no confirmer, and its manual steps
// are blocked. Prompts go to stdout, or to stderr when stdout carries
// JSON.
func newConfirmer(f *runFlags, env runEnv, stdout, stderr io.Writer, red *engine.Redactor) (manual.Confirmer, *manual.Answers, error) {
	operator := f.operator
	if operator == "" && env.user != nil {
		operator = env.user()
	}
	var person manual.Confirmer
	if !f.nonInteractive && env.isTTY && env.stdinTTY && env.stdin != nil {
		prompts := stdout
		if f.format == "json" {
			prompts = stderr
		}
		person = manual.NewTerminal(env.stdin, prompts, operator, manual.WithRedaction(red.String))
	}
	if f.answers == "" {
		return person, nil, nil
	}
	answers, err := manual.LoadAnswers(f.answers)
	if err != nil {
		return nil, nil, err
	}
	answers.Operator, answers.Fallback = operator, person
	return answers, answers, nil
}
