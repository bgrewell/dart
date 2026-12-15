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
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/engine/actions"
	"github.com/bgrewell/dart/internal/exitcode"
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
  --env-value name=value   a value for {{env.name}} (repeatable)
  --secrets file           a YAML file of secrets for {{secret.name}}; a
                           secret not in it is read from DART_SECRET_<NAME>
  --path dir               where to find a procedure given by id (default .)
  --artifacts-dir dir      the run record's directory, which must be new or
                           empty (default dart-artifacts/<run id>)
  --format text|json       output format (default text)
  --color auto|always|never
  -v, --verbose            show a failed command's full stdout and stderr

Every input, env, secret and os reference is resolved before the first
step runs; if any cannot be, nothing runs.

Exit codes: 0 passed, 1 failed, 2 invalid definition, usage, or a value
that cannot be resolved, 5 an action or infrastructure error, or the run
was interrupted.
`

// runEnv is what dart run takes from the process, so tests can supply it.
type runEnv struct {
	lookupEnv func(string) (string, bool)
	nodes     map[string]ifaces.Node
	isTTY     bool
	// stepHook, when set, sees each step's result as it ends; for tests.
	stepHook func(*engine.StepResult)
}

// runRun implements dart run.
func runRun(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return runProcedure(ctx, args, stdout, stderr, runEnv{
		lookupEnv: os.LookupEnv,
		nodes:     map[string]ifaces.Node{actions.LocalTarget: nodetypes.NewLocalNode(actions.LocalTarget, nil, ".")},
		isTTY:     isTerminal(stdout),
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
	inputs, env  keyValues
	secrets      string
	artifactsDir string
	path         string
	format       string
	color        string
	verbose      bool
	target       string
}

func parseRunFlags(args []string) (*runFlags, error) {
	f := &runFlags{inputs: keyValues{flag: "input", values: map[string]string{}}, env: keyValues{flag: "env-value", values: map[string]string{}}}
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Var(&f.inputs, "input", "")
	fs.Var(&f.env, "env-value", "")
	fs.StringVar(&f.secrets, "secrets", "", "")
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

	reg, err := newRegistry(actions.Options{Nodes: env.nodes})
	if err != nil {
		return usageErr("%v", err)
	}
	doc, contributors, issues, err := findProcedure(f.target, f.path, reg)
	if err != nil {
		return usageErr("%v", err)
	}
	plan, compileIssues := engine.Compile(doc, reg)
	issues = append(issues, compileIssues...)
	if issues.HasErrors() {
		reportDefinitionErrors(issues, f.format, stdout)
		return exitcode.Usage
	}

	// The run record exists before pre-flight, so a refused run is
	// recorded too
	runID := engine.NewRunID(time.Now())
	dir := f.artifactsDir
	if dir == "" {
		dir = filepath.Join(artifacts.RootDir, runID)
	}
	redactor := &engine.Redactor{}
	rec, err := runrecord.New(dir, runrecord.Options{RunID: runID, Procedure: doc.Procedure.ID, Redactor: redactor, Warn: stderr})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "dart run: %s\nnothing ran\n", strings.TrimPrefix(err.Error(), runrecord.ErrNotEmpty.Error()+": "))
		if errors.Is(err, runrecord.ErrNotEmpty) {
			return exitcode.Usage
		}
		return exitcode.Infrastructure
	}

	// Everything that stops a run before it starts is reported together
	inputs, inputErr := engine.BindInputs(doc.Procedure, f.inputs.values, redactor)
	secrets := &engine.Secrets{LookupEnv: env.lookupEnv}
	var secretsErr error
	if f.secrets != "" {
		if secrets.File, secretsErr = engine.LoadSecretsFile(f.secrets); secretsErr == nil {
			secrets.FilePath = f.secrets
		}
	}
	resolver := &engine.Resolver{Inputs: inputs, Env: f.env.values, Secrets: secrets, LookupOS: env.lookupEnv, Redactor: redactor}
	meta := runrecord.Meta{
		Build:     buildMeta(version, rev, date, debug.ReadBuildInfo),
		EnvValues: f.env.values,
	}
	for _, in := range doc.Procedure.Inputs {
		if in.Type == procedure.TypeSecret {
			meta.SecretInputs = append(meta.SecretInputs, in.Name)
		}
	}
	setup := runSetup{flags: f, doc: doc, contributors: contributors, plan: plan, resolver: resolver, redactor: redactor, rec: rec, meta: meta, runID: runID}
	if err := errors.Join(inputErr, secretsErr, engine.Preflight(doc.Procedure, reg, resolver)); err != nil {
		msg := redactor.String(err.Error())
		_, _ = fmt.Fprintf(stderr, "dart run: %s\nnothing ran; the refused run is recorded in %s\n", strings.ReplaceAll(msg, "\n", "\ndart run: "), dir)
		if err := recordRefused(setup, msg); err != nil {
			_, _ = fmt.Fprintf(stderr, "dart run: the run record is incomplete: %v\n", redactor.String(err.Error()))
		}
		return exitcode.Usage
	}
	return runRecorded(ctx, setup, stdout, stderr, env)
}

// recordRefused finishes the record of a run pre-flight refused: no step
// ran, so every step is skipped, and the result's error is pre-flight's
// report.
func recordRefused(s runSetup, msg string) error {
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
	for _, d := range s.contributors {
		errs = append(errs, s.rec.AddDefinition(d))
	}
	s.rec.Event(engine.Event{Type: engine.EventRunStarted, Status: "running"})
	d := int64(0)
	s.rec.Event(engine.Event{Type: engine.EventRunFinished, Status: string(result.Status), DurationMS: &d, Message: msg})
	s.meta.Inputs = result.Inputs
	s.meta.Secrets = s.resolver.SecretNames()
	errs = append(errs, s.rec.Finish(result, runrecord.Refused, s.meta))
	return errors.Join(errs...)
}

// runSetup is a run ready to start: validated, pre-flighted, and with its
// record created.
type runSetup struct {
	flags *runFlags
	doc   *procedure.Document
	// contributors are the definition files the run uses: the
	// procedure's, and those of the procedures it requires
	contributors []*procedure.Document
	plan         *engine.Plan
	resolver     *engine.Resolver
	redactor     *engine.Redactor
	rec          *runrecord.Recorder
	meta         runrecord.Meta
	runID        string
}

// runRecorded runs the plan and finishes its record, whatever happens:
// a run that fails, is canceled or panics still leaves results.json,
// junit.xml and manifest.json beside its events.
func runRecorded(ctx context.Context, s runSetup, stdout, stderr io.Writer, env runEnv) (code int) {
	f, rec := s.flags, s.rec
	started := time.Now()
	var seen []*engine.StepResult
	finish := func(result *engine.RunResult, completion runrecord.Completion) error {
		s.meta.Inputs = result.Inputs
		s.meta.Secrets = s.resolver.SecretNames()
		return rec.Finish(result, completion, s.meta)
	}
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		// What the executor did not finish: the steps reported so far,
		// and the rest as skipped
		result := &engine.RunResult{RunID: s.runID, Procedure: s.doc.Procedure.ID, Title: s.doc.Procedure.Title,
			Status: engine.RunError, Started: started, Ended: time.Now(), Inputs: map[string]any{}, Steps: seen,
			Error: s.redactor.String(fmt.Sprintf("internal error: %v", p))}
		for k, v := range s.resolver.Inputs {
			result.Inputs[k] = s.redactor.Value(v)
		}
		for _, ps := range s.plan.Steps[len(seen):] {
			result.Steps = append(result.Steps, &engine.StepResult{ID: ps.Step.ID, Title: ps.Step.Title, Status: engine.StepSkipped})
		}
		result.DurationMS = result.Ended.Sub(result.Started).Milliseconds()
		rec.Event(engine.Event{Type: engine.EventRunFinished, Status: string(result.Status), Message: result.Error})
		if err := finish(result, runrecord.Interrupted); err != nil {
			_, _ = fmt.Fprintf(stderr, "dart run: the run record is incomplete: %v\n", err)
		}
		_, _ = fmt.Fprintf(stderr, "dart run: %s; the run record is in %s\n", result.Error, rec.Dir())
		code = exitcode.Infrastructure
	}()

	for _, d := range s.contributors {
		if err := rec.AddDefinition(d); err != nil {
			_, _ = fmt.Fprintf(stderr, "dart run: the run record is incomplete: %v\n", err)
		}
	}
	opts := []engine.ExecutorOption{
		engine.WithRunID(s.runID),
		engine.WithFiles(rec.StepFiles),
		engine.OnEvent(rec.Event),
	}
	var out *runPrinter
	if f.format == "text" {
		out = newRunPrinter(stdout, useColor(f.color, env.isTTY), f.verbose)
		out.header(s.doc.Procedure)
	}
	opts = append(opts, engine.OnStepFinished(func(sr *engine.StepResult) {
		seen = append(seen, sr)
		if out != nil {
			out.step(sr)
		}
		if env.stepHook != nil {
			env.stepHook(sr)
		}
	}))
	result := engine.NewExecutor(s.resolver, s.redactor, opts...).Run(ctx, s.plan)

	completion := runrecord.Completed
	switch {
	case result.Status == engine.RunCanceled:
		completion = runrecord.Canceled
	case result.Interrupted:
		completion = runrecord.Interrupted
	}
	recordErr := finish(result, completion)

	if f.format == "json" {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(result); err != nil {
			_, _ = fmt.Fprintf(stderr, "dart run: %v\n", err)
		}
	} else {
		out.summary(result)
	}
	code = runExitCode(result.Status)
	if recordErr != nil {
		_, _ = fmt.Fprintf(stderr, "dart run: the run record is incomplete: %v\n", s.redactor.String(recordErr.Error()))
		if code == exitcode.Passed {
			code = exitcode.Infrastructure
		}
	}
	return code
}

// runExitCode maps a run status to the process exit code.
func runExitCode(s engine.RunStatus) int {
	switch s {
	case engine.RunPassed:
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
