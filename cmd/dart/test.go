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
	"sort"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/browser"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/engine/actions"
	"github.com/bgrewell/dart/internal/exitcode"
	"github.com/bgrewell/dart/internal/procedure"
	"github.com/bgrewell/dart/internal/runrecord"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
)

const testUsage = `Usage: dart test <suite file | suite id> [flags]

Runs a suite (kind: suite): each case runs its procedure with the case's
inputs, and passes only when the run passes and ends with the outcome the
case expects (the procedure's default outcome when it names none). Every
case runs, whatever the others do. A suite file's cases find their
procedures under --path; an id is looked up there too.

Flags:
  --case id                run only this case (repeatable)
  --env file|id            the environment every case runs against: set up
                           once before the first case and cleaned up once
                           after the last (an id is looked up under --path)
  --cleanup created|none|all
                           what the environment's cleanup removes (default
                           created: what this run created)
  --env-value name=value   a value for {{env.name}}, over the environment's
                           (repeatable)
  --secrets file           a YAML file of secrets for {{secret.name}}; a
                           secret not in it is read from DART_SECRET_<NAME>
  --path dir               where to find procedures and suites (default .)
  --resume dir[#name]      resume the one case --case names after its
                           checkpoint name (default: its last), from the
                           suite run recorded in dir (or that case's own
                           record), against the same --env; as dart run
                           --resume does. Needs exactly one --case
  --artifacts-dir dir      the suite's run record directory, which must be
                           new or empty (default dart-artifacts/<run id>);
                           each case is recorded under cases/<case id>
  --format text|json       output format (default text)
  --color auto|always|never
  -v, --verbose            show each case's steps

Every env, secret and os reference in the cases' inputs is resolved before
the first case runs; if any cannot be, nothing runs. A case that its
procedure's pre-flight refuses is recorded as refused, and the others run.

Exit codes, the first that applies: 2 invalid definition, usage, or a value
the suite's inputs cannot resolve; 5 a case errored, was refused or the run
was interrupted, or the environment could not be set up or cleaned up; 4 a case is incomplete; 3 a case is unclassified; 1 a case
failed or ended with an outcome it did not expect; 0 every case passed.
`

// runTest implements dart test.
func runTest(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return runSuite(ctx, args, stdout, stderr, runEnv{
		lookupEnv:  os.LookupEnv,
		environ:    os.Environ,
		nodes:      map[string]ifaces.Node{actions.LocalTarget: nodetypes.NewLocalNode(actions.LocalTarget, nil, ".")},
		isTTY:      isTerminal(stdout),
		managedDir: browser.DefaultManagedDir,
	})
}

type testFlags struct {
	env          keyValues
	cases        []string
	secrets      string
	artifactsDir string
	path         string
	format       string
	color        string
	verbose      bool
	target       string
	envRef       string
	cleanup      string
	resume       string
}

// refusedFlag is a flag dart test knows but does not take.
type refusedFlag struct{ reason string }

func (r refusedFlag) String() string { return "" }

func (r refusedFlag) Set(string) error { return errors.New(r.reason) }

type stringList struct{ values *[]string }

func (l stringList) String() string { return "" }

func (l stringList) Set(s string) error {
	*l.values = append(*l.values, s)
	return nil
}

func parseTestFlags(args []string) (*testFlags, error) {
	f := &testFlags{env: keyValues{flag: "env-value", values: map[string]string{}}}
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Var(&f.env, "env-value", "")
	fs.Var(stringList{&f.cases}, "case", "")
	fs.Var(refusedFlag{"case inputs come from the suite"}, "input", "")
	fs.StringVar(&f.secrets, "secrets", "", "")
	fs.StringVar(&f.envRef, "env", "", "")
	fs.StringVar(&f.cleanup, "cleanup", "", "")
	fs.StringVar(&f.resume, "resume", "", "")
	fs.StringVar(&f.path, "path", ".", "")
	fs.StringVar(&f.artifactsDir, "artifacts-dir", "", "")
	fs.StringVar(&f.format, "format", "text", "")
	fs.StringVar(&f.color, "color", "auto", "")
	fs.BoolVar(&f.verbose, "v", false, "")
	fs.BoolVar(&f.verbose, "verbose", false, "")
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
		return nil, errors.New("no suite given")
	case len(positional) > 1:
		return nil, fmt.Errorf("one suite at a time; also given %q", positional[1])
	case f.format != "text" && f.format != "json":
		return nil, fmt.Errorf("unknown format %q: use text or json", f.format)
	case f.color != "auto" && f.color != "always" && f.color != "never":
		return nil, fmt.Errorf("unknown color mode %q: use auto, always or never", f.color)
	}
	if f.resume != "" && len(f.cases) != 1 {
		return nil, errors.New("--resume resumes one case: name it with --case <case id>")
	}
	f.target = positional[0]
	return f, nil
}

// suiteCase is a case ready to run.
type suiteCase struct {
	c            *procedure.Case
	doc          *procedure.Document
	contributors []*procedure.Document
	plan         *engine.Plan
	expected     string
}

// runSuite is dart test with its environment given.
func runSuite(ctx context.Context, args []string, stdout, stderr io.Writer, env runEnv) int {
	f, err := parseTestFlags(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprint(stdout, testUsage)
			return exitcode.Passed
		}
		_, _ = fmt.Fprintf(stderr, "dart test: %s\n\n%s", strings.TrimPrefix(err.Error(), "flag provided but not defined: "), testUsage)
		return exitcode.Usage
	}
	usageErr := func(format string, a ...any) int {
		_, _ = fmt.Fprintf(stderr, "dart test: "+format+"\n", a...)
		return exitcode.Usage
	}

	resume, err := parseResume(f.resume)
	if err != nil {
		return usageErr("%v", err)
	}
	if resume != nil && f.envRef == "" {
		return usageErr("--resume needs --env: a checkpoint restores the environment's nodes")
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
	// The run's redactor, which console sessions also clear screen text
	// with
	redactor := &engine.Redactor{}
	reg, err := newRegistry(pe.actionOptions(actions.Options{Browser: host, Secrets: redactor.Values}, env))
	if err != nil {
		return usageErr("%v", err)
	}
	suiteDoc, set, allIssues, err := findSuite(f.target, f.path, reg)
	if err != nil {
		return usageErr("%v", err)
	}
	suite := suiteDoc.Suite
	selected, err := selectCases(suite, f.cases)
	if err != nil {
		return usageErr("%v", err)
	}

	// The definitions the run uses: the suite's file and the procedures
	// its selected cases run, with what they require
	used := map[string]bool{suiteDoc.Path: true}
	definitions := []*procedure.Document{suiteDoc}
	plans := map[string]*engine.Plan{}
	var compileIssues procedure.Issues
	var cases []*suiteCase
	for _, c := range selected {
		sc := &suiteCase{c: c}
		cases = append(cases, sc)
		for _, d := range set.Documents {
			if d.Procedure != nil && d.ID() == c.Procedure.Value {
				sc.doc = d
			}
		}
		if sc.doc == nil {
			continue // validation reports it
		}
		sc.contributors = requiredDocuments(set, sc.doc)
		for _, d := range sc.contributors {
			if !used[d.Path] {
				used[d.Path] = true
				definitions = append(definitions, d)
			}
		}
		plan, ok := plans[sc.doc.ID()]
		if !ok {
			var issues procedure.Issues
			plan, issues = engine.Compile(sc.doc, reg)
			compileIssues = append(compileIssues, issues...)
			plans[sc.doc.ID()] = plan
		}
		sc.plan = plan
	}
	var issues procedure.Issues
	for _, i := range allIssues {
		if used[i.File] {
			issues = append(issues, i)
		}
	}
	issues = issues.Merge(envIssues).Merge(compileIssues)
	issues.Sort()
	if issues.HasErrors() {
		reportDefinitionErrors(issues, f.format, stdout)
		return exitcode.Usage
	}
	for _, sc := range cases {
		sc.expected = sc.plan.Default.Outcome.Name
		if sc.c.Expect != nil {
			sc.expected = sc.c.Expect.Outcome.Value
		}
	}

	runID := engine.NewRunID(time.Now())
	dir := f.artifactsDir
	if dir == "" {
		dir = filepath.Join(artifacts.RootDir, runID)
	}
	rec, err := runrecord.New(dir, runrecord.Options{RunID: runID, Suite: suite.ID, Redactor: redactor, Warn: stderr})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "dart test: %s\nnothing ran\n", dirErrMessage(err))
		if errors.Is(err, runrecord.ErrNotEmpty) {
			return exitcode.Usage
		}
		return exitcode.Infrastructure
	}
	st := &suiteRun{
		flags: f, env: env, suite: suite, runID: runID, rec: rec, redactor: redactor, reg: reg, browser: host,
		definitions: definitions, stdout: stdout, stderr: stderr, environment: pe,
		meta: runrecord.Meta{Build: buildMeta(version, rev, date, debug.ReadBuildInfo), Environment: pe.meta()},
	}
	if pe != nil {
		st.definitions = append(st.definitions, pe.doc)
	}

	// Suite-level pre-flight: the secrets file and every reference in the
	// cases' inputs
	secrets, secretsErr := loadSecrets(f.secrets, env.lookupEnv)
	secrets.RedactAll(redactor, env.environment())
	st.secrets = secrets
	st.resolver = &engine.Resolver{Secrets: secrets, LookupOS: env.lookupEnv, Redactor: redactor}
	envValues, envErr := pe.envValues(f.env.values, st.resolver)
	st.resolver.Env, st.meta.EnvValues = envValues, envValues
	if pe != nil {
		st.resolver.Nodes = pe.env
	}
	inputs, inputsErr := resolveCaseInputs(st.resolver, cases)
	err = errors.Join(secretsErr, envErr, inputsErr)
	// A resumed case is checked before the environment is set up, which
	// restores its checkpoint
	if err == nil && resume != nil {
		err = st.planResume(cases[0], inputs[0], resume)
	}
	if err != nil {
		msg := redactor.String(err.Error())
		if pe != nil {
			// Nothing was set up, but checking a resume connects to the
			// nodes' hosts: those connections are closed
			if _, closeErr := pe.env.Cleanup(); closeErr != nil {
				_, _ = fmt.Fprintf(stderr, "dart test: %s\n", redactor.String(closeErr.Error()))
			}
		}
		_, _ = fmt.Fprintf(stderr, "dart test: %s\nnothing ran; the refused suite is recorded in %s\n", strings.ReplaceAll(msg, "\n", "\ndart test: "), dir)
		res := st.result(cases, time.Now())
		res.Status, res.Error = engine.RunError, msg
		for _, c := range res.Cases {
			c.Status, c.Error = engine.RunError, "the suite was refused before the case ran"
		}
		rec.Event(engine.Event{Type: engine.EventSuiteStarted, Status: "running"})
		rec.Event(engine.Event{Type: engine.EventSuiteFinished, Status: string(res.Status), Message: msg})
		if err := st.finish(res, runrecord.Refused); err != nil {
			_, _ = fmt.Fprintf(stderr, "dart test: the run record is incomplete: %v\n", err)
		}
		return exitcode.Usage
	}
	return st.run(ctx, cases, inputs)
}

// suiteRun is a suite run in progress.
type suiteRun struct {
	flags    *testFlags
	env      runEnv
	suite    *procedure.Suite
	runID    string
	rec      *runrecord.Recorder
	redactor *engine.Redactor
	reg      *engine.Registry
	// browser gives each case its own browser helper
	browser     *browserHost
	resolver    *engine.Resolver
	secrets     *engine.Secrets
	secretNames map[string]bool
	definitions []*procedure.Document
	meta        runrecord.Meta
	stdout      io.Writer
	stderr      io.Writer
	// environment is set up once for every case; nil when the suite has
	// none
	environment *procEnvironment
	// cleanup cleans the environment up, once
	cleanup func()
	// resumed is where the one case resumes; nil runs it from the start
	resumed *engine.Resume
}

// planResume checks the case can resume from the checkpoint ref names,
// as dart run --resume does, and sets the environment to restore it. ref
// may name the suite's record, whose cases/<case id> holds the case's,
// or the case's own record.
func (st *suiteRun) planResume(sc *suiteCase, inputs [2][]string, ref *resumeRef) error {
	r := *ref
	if info, err := os.Stat(filepath.Join(r.dir, runrecord.CasesDir, sc.c.ID)); err == nil && info.IsDir() {
		r.dir = filepath.Join(r.dir, runrecord.CasesDir, sc.c.ID)
	}
	given := map[string]string{}
	for j, name := range inputs[0] {
		given[name] = inputs[1][j]
	}
	bound, err := engine.BindInputs(sc.doc.Procedure, given, st.redactor)
	if err != nil {
		return err
	}
	resolver := &engine.Resolver{Inputs: bound, Env: st.resolver.Env, LookupOS: st.resolver.LookupOS, Secrets: st.resolver.Secrets, Redactor: st.redactor}
	resumed, warnings, err := planResume(runRequest{plan: sc.plan, reg: st.reg, environment: st.environment, resume: &r, redactor: st.redactor}, resolver)
	if err != nil {
		return fmt.Errorf("case %s: %w", sc.c.ID, err)
	}
	for _, w := range warnings {
		_, _ = fmt.Fprintf(st.stderr, "warning: case %s: %s\n", sc.c.ID, w) // best effort: shown, not recorded
	}
	st.resumed = resumed
	return nil
}

// result is the suite's result with every case not yet run.
func (st *suiteRun) result(cases []*suiteCase, started time.Time) *engine.SuiteResult {
	res := &engine.SuiteResult{RunID: st.runID, Suite: st.suite.ID, Title: st.suite.Title, Started: started, Ended: started, Cases: []*engine.CaseResult{}}
	for _, sc := range cases {
		res.Cases = append(res.Cases, &engine.CaseResult{ID: sc.c.ID, Procedure: sc.c.Procedure.Value, ExpectedOutcome: sc.expected,
			Status: engine.RunCanceled, Verdict: engine.VerdictFail, Error: "the suite was canceled before the case ran"})
	}
	return res
}

// finish writes the suite's record.
func (st *suiteRun) finish(res *engine.SuiteResult, completion runrecord.Completion) error {
	errs := []error{}
	errs = append(errs, addDefinitions(st.rec, st.definitions)...)
	names := map[string]bool{}
	for _, n := range st.resolver.SecretNames() {
		names[n] = true
	}
	for n := range st.secretNames {
		names[n] = true
	}
	st.meta.Secrets = sortedNames(names)
	st.meta.Inputs = map[string]any{}
	errs = append(errs, st.environment.write(st.rec))
	errs = append(errs, st.rec.FinishSuite(res, completion, st.meta))
	return redactedErr(st.redactor, errors.Join(errs...))
}

// run runs every case and reports the suite.
func (st *suiteRun) run(ctx context.Context, cases []*suiteCase, inputs [][2][]string) int {
	f := st.flags
	res := st.result(cases, time.Now())
	if st.resumed != nil {
		from := st.resumed.From
		from.Case = cases[0].c.ID
		res.ResumedFrom = &from
	}
	st.secretNames = map[string]bool{}
	var out *runPrinter
	if f.format == "text" {
		out = newRunPrinter(st.stdout, useColor(f.color, st.env.isTTY), f.verbose)
		out.printf("%s %s\n\n", out.bold.Sprint(st.suite.ID), st.suite.Title)
	}
	st.rec.Event(engine.Event{Type: engine.EventSuiteStarted, Status: "running"})
	interrupted := false
	var recordErrs []error
	setupFailed := false
	if pe := st.environment; pe != nil {
		emit := func(ev engine.Event) {
			st.rec.Event(ev)
			if out != nil && (ev.Type == engine.EventEnvironmentSetupFinished || ev.Type == engine.EventEnvironmentCleanupFinished) {
				out.environment(ev)
			}
		}
		res.Environment = &engine.EnvironmentResult{ID: pe.env.ID(), CleanupMode: pe.env.CleanupMode()}
		// Whatever was set up is cleaned up once, after the last case
		defer func() {
			if res.Environment.Cleanup == nil {
				res.Environment.Cleanup = engine.CleanupEnvironment(pe.env, st.redactor, emit)
			}
		}()
		res.Environment.Setup = engine.SetupEnvironment(ctx, pe.env, st.redactor, emit)
		if s := res.Environment.Setup; s.Status == engine.EnvError {
			setupFailed = true
			for _, cr := range res.Cases {
				cr.Status, cr.Error = engine.RunError, "environment setup failed: "+s.Error
			}
		}
		st.cleanup = func() {
			res.Environment.Cleanup = engine.CleanupEnvironment(pe.env, st.redactor, emit)
		}
	}
	for i, sc := range cases {
		if ctx.Err() != nil || setupFailed {
			break
		}
		cr := res.Cases[i]
		st.rec.Event(engine.Event{Type: engine.EventCaseStarted, Case: cr.ID, Procedure: cr.Procedure, Status: "running"})
		caseInputs := map[string]string{}
		for j, name := range inputs[i][0] {
			caseInputs[name] = inputs[i][1][j]
		}
		var verbose *runPrinter
		if out != nil && f.verbose {
			verbose = newRunPrinter(&indentWriter{w: st.stdout, indent: "    "}, useColor(f.color, st.env.isTTY), true)
		}
		recordErr := st.runCase(ctx, sc, cr, caseInputs, verbose)
		if recordErr != nil {
			recordErrs = append(recordErrs, fmt.Errorf("case %s: %w", cr.ID, recordErr))
		}
		if cr.Status == engine.RunError && strings.HasPrefix(cr.Error, "internal error") {
			interrupted = true
		}
		d := cr.DurationMS
		st.rec.Event(engine.Event{Type: engine.EventCaseFinished, Case: cr.ID, Procedure: cr.Procedure, Status: string(cr.Status), Outcome: cr.Outcome, DurationMS: &d, Message: caseMessage(cr)})
		if out != nil {
			out.caseLine(cr)
		}
	}
	if st.cleanup != nil {
		st.cleanup()
	}
	res.Ended = time.Now()
	res.DurationMS = res.Ended.Sub(res.Started).Milliseconds()
	res.Status = engine.SuiteStatus(res.Cases)
	completion := runrecord.Completed
	switch {
	case ctx.Err() != nil:
		res.Status, res.Error = engine.RunCanceled, "the suite was canceled"
		completion = runrecord.Canceled
	case interrupted:
		completion = runrecord.Interrupted
	}
	if setupFailed && res.Error == "" {
		res.Error = "environment setup failed: " + res.Environment.Setup.Error
	}
	d := res.DurationMS
	st.rec.Event(engine.Event{Type: engine.EventSuiteFinished, Status: string(res.Status), DurationMS: &d, Message: res.Error})
	if err := st.finish(res, completion); err != nil {
		recordErrs = append(recordErrs, err)
	}
	if f.format == "json" {
		enc := json.NewEncoder(st.stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			_, _ = fmt.Fprintf(st.stderr, "dart test: %v\n", err)
		}
	} else {
		out.suiteSummary(res)
	}
	code := suiteExitCode(res)
	if res.Environment != nil && res.Environment.Cleanup != nil && res.Environment.Cleanup.Status != engine.EnvPassed {
		_, _ = fmt.Fprintf(st.stderr, "dart test: environment cleanup failed: %s\n", res.Environment.Cleanup.Error)
		if code == exitcode.Passed {
			code = exitcode.Infrastructure
		}
	}
	if err := errors.Join(recordErrs...); err != nil {
		_, _ = fmt.Fprintf(st.stderr, "dart test: the run record is incomplete: %v\n", err)
		if code == exitcode.Passed {
			code = exitcode.Infrastructure
		}
	}
	return code
}

// runCase runs one case into cr, recording it under cases/<case id>. It
// returns a problem writing the case's record.
func (st *suiteRun) runCase(ctx context.Context, sc *suiteCase, cr *engine.CaseResult, inputs map[string]string, out *runPrinter) error {
	started := time.Now()
	defer func() { cr.DurationMS = time.Since(started).Milliseconds() }()
	prep := prepareRun(runRequest{
		doc: sc.doc, contributors: sc.contributors, plan: sc.plan, reg: st.reg,
		inputs: inputs, env: st.resolver.Env, secrets: st.secrets,
		lookupOS: st.env.lookupEnv, dir: filepath.Join(st.rec.Dir(), runrecord.CasesDir, sc.c.ID),
		redactor: st.redactor, warn: st.stderr, environment: st.environment, sharedEnv: true, browser: st.browser,
		resumed: st.resumed,
	})
	if prep.setup != nil {
		for _, n := range prep.setup.resolver.SecretNames() {
			st.secretNames[n] = true
		}
	}
	switch {
	case prep.dirErr != nil:
		cr.Status, cr.Verdict = engine.RunError, engine.VerdictFail
		cr.Error = st.redactor.String(dirErrMessage(prep.dirErr))
		return nil
	case prep.refusal != "":
		cr.Status, cr.Verdict, cr.Refused = engine.RunError, engine.VerdictFail, true
		cr.Error, cr.RunID, cr.RunDir = prep.refusal, prep.result.RunID, prep.result.RunDir
		return prep.recordErr
	}
	var onStep func(*engine.StepResult)
	if out != nil {
		onStep = out.step
	}
	result, recordErr := executeRun(ctx, prep.setup, onStep)
	for _, n := range prep.setup.resolver.SecretNames() {
		st.secretNames[n] = true
	}
	cr.Status, cr.Outcome, cr.Error = result.Status, result.Outcome, result.Error
	if cr.Error == "" && cr.Status == engine.RunError {
		cr.Error = firstStepError(result)
	}
	cr.RunID, cr.RunDir = result.RunID, result.RunDir
	cr.Verdict = engine.VerdictFail
	if cr.Passed() {
		cr.Verdict = engine.VerdictPass
	}
	return recordErr
}

// indentWriter indents every line written through it.
type indentWriter struct {
	w      io.Writer
	indent string
	mid    bool
}

func (iw *indentWriter) Write(p []byte) (int, error) {
	var b strings.Builder
	for _, c := range string(p) {
		if !iw.mid {
			b.WriteString(iw.indent)
			iw.mid = true
		}
		b.WriteRune(c)
		if c == '\n' {
			iw.mid = false
		}
	}
	if _, err := io.WriteString(iw.w, b.String()); err != nil {
		return 0, err
	}
	return len(p), nil
}

// caseMessage is a case's result for its case.finished event.
func caseMessage(cr *engine.CaseResult) string {
	if cr.Passed() {
		return ""
	}
	msg := runrecord.CaseMismatch(cr)
	if cr.Error != "" {
		msg += ": " + cr.Error
	}
	return msg
}

// resolveCaseInputs resolves the references in each case's inputs, the
// suite-level pre-flight: it returns, per case, the input names and
// their values as text, or every reference that cannot be resolved.
func resolveCaseInputs(r *engine.Resolver, cases []*suiteCase) ([][2][]string, error) {
	out := make([][2][]string, len(cases))
	var errs []error
	seen := map[string]bool{}
	for i, sc := range cases {
		for _, in := range sc.c.Inputs {
			v, err := r.Resolve(in.Value)
			if err != nil {
				if !seen[err.Error()] {
					seen[err.Error()] = true
					errs = append(errs, fmt.Errorf("case %q, input %s: %w", sc.c.ID, in.Name, err))
				}
				continue
			}
			text, err := inputText(v)
			if err != nil {
				errs = append(errs, fmt.Errorf("case %q, input %s: %w", sc.c.ID, in.Name, err))
				continue
			}
			out[i][0] = append(out[i][0], in.Name)
			out[i][1] = append(out[i][1], text)
		}
	}
	return out, errors.Join(errs...)
}

// inputText is a resolved case input as the text an --input would give.
func inputText(v any) (string, error) {
	switch t := v.(type) {
	case string:
		return t, nil
	case nil:
		return "", errors.New("has no value")
	case map[string]any, []any:
		return "", errors.New("must be a single value, not a list or a mapping")
	}
	return fmt.Sprint(v), nil
}

// selectCases returns the cases --case names, in the suite's order, or
// every case.
func selectCases(s *procedure.Suite, ids []string) ([]*procedure.Case, error) {
	if len(ids) == 0 {
		return s.Cases, nil
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []*procedure.Case
	for _, c := range s.Cases {
		if want[c.ID] {
			out = append(out, c)
			delete(want, c.ID)
		}
	}
	if len(want) > 0 {
		var all []string
		for _, c := range s.Cases {
			all = append(all, c.ID)
		}
		return nil, fmt.Errorf("suite %s has no case %s (it has %s)", s.ID, strings.Join(sortedNames(want), ", "), strings.Join(all, ", "))
	}
	return out, nil
}

// findSuite loads the suite target names, a file or an id, with the
// definitions under dir, where its cases' procedures are found.
func findSuite(target, dir string, reg *engine.Registry) (*procedure.Document, *procedure.Set, procedure.Issues, error) {
	isFile := false
	if info, err := os.Stat(target); err == nil && !info.IsDir() {
		isFile = true
	} else if strings.HasSuffix(target, ".yaml") || strings.HasSuffix(target, ".yml") {
		return nil, nil, nil, fmt.Errorf("%s: no such file", target)
	}
	paths := []string{dir}
	if isFile && !within(target, dir) {
		paths = []string{target, dir}
	}
	set, issues := procedure.Check(paths, procedure.WithCatalog(reg))
	var doc *procedure.Document
	for _, d := range set.Documents {
		if (isFile && samePath(d.Path, target)) || (!isFile && d.ID() == target) {
			doc = d
			break
		}
	}
	switch {
	case doc == nil && isFile:
		// A file that does not parse is reported with its issues
		for _, i := range issues {
			if samePath(i.File, target) && i.Severity == procedure.SeverityError {
				return &procedure.Document{Path: i.File, Suite: &procedure.Suite{}}, set, issues, nil
			}
		}
		return nil, nil, nil, fmt.Errorf("%s holds no suite", target)
	case doc == nil:
		return nil, nil, nil, fmt.Errorf("no suite with id %q under %s (pass a file, or --path the directory that holds it)", target, dir)
	case doc.Suite == nil:
		return nil, nil, nil, errors.New("dart test needs a suite; use dart run for a procedure")
	}
	return doc, set, issues, nil
}

// within reports whether file is under dir.
func within(file, dir string) bool {
	f, err1 := filepath.Abs(file)
	d, err2 := filepath.Abs(dir)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(d, f)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func samePath(a, b string) bool {
	x, err1 := filepath.Abs(a)
	y, err2 := filepath.Abs(b)
	return err1 == nil && err2 == nil && x == y
}

func sortedNames(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// suiteExitCode maps a suite's cases to the exit code, the first that
// applies: 5 when one errored (refused included) or the suite was
// canceled, 4 incomplete, 3 unclassified, 1 failed or an unexpected
// outcome, else 0.
func suiteExitCode(res *engine.SuiteResult) int {
	if res.Status == engine.RunCanceled {
		return exitcode.Infrastructure
	}
	has := map[engine.RunStatus]bool{}
	failed := false
	for _, c := range res.Cases {
		has[c.Status] = true
		if c.Verdict == engine.VerdictFail {
			failed = true
		}
	}
	switch {
	case has[engine.RunError] || has[engine.RunCanceled]:
		return exitcode.Infrastructure
	case has[engine.RunIncomplete]:
		return exitcode.Incomplete
	case has[engine.RunUnclassified]:
		return exitcode.Unclassified
	case failed:
		return exitcode.Failed
	}
	return exitcode.Passed
}

// firstStepError returns the first line of the first step error in a run,
// prefixed with the step's ID, so a suite can say why an errored case
// errored without the reader opening its run record. It returns "" when no
// step carries an error.
func firstStepError(r *engine.RunResult) string {
	for _, s := range r.Steps {
		if s.Error == "" {
			continue
		}
		line, _, _ := strings.Cut(s.Error, "\n")
		return fmt.Sprintf("step %q: %s", s.ID, line)
	}
	return ""
}
