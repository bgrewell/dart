package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/engine/actions"
	"github.com/bgrewell/dart/internal/environment"
	"github.com/bgrewell/dart/internal/procedure"
	"github.com/bgrewell/dart/internal/runrecord"
)

// procEnvironment is the environment a run or suite executes against,
// from an environment file.
type procEnvironment struct {
	doc *procedure.Document
	env *environment.Env
}

// cleanupMode checks a --cleanup value; empty means created.
func cleanupMode(value string) (environment.CleanupMode, error) {
	switch m := environment.CleanupMode(value); m {
	case "":
		return environment.CleanupCreated, nil
	case environment.CleanupCreated, environment.CleanupNone, environment.CleanupAll:
		return m, nil
	}
	return "", fmt.Errorf("--cleanup must be created, none or all (got %q)", value)
}

// loadEnvironment reads the environment ref names: a file, or an id
// under dir. A problem finding it is an error; problems in its definition
// are returned as issues.
func loadEnvironment(ref, dir string, mode environment.CleanupMode, re runEnv) (*procEnvironment, procedure.Issues, error) {
	checker := procedure.WithEnvironmentChecker(environment.Checker{})
	var doc *procedure.Document
	var issues procedure.Issues
	if info, err := os.Stat(ref); err == nil && !info.IsDir() {
		set, found := procedure.Check([]string{ref}, checker)
		issues = found
		if len(set.Documents) == 1 {
			doc = set.Documents[0]
		}
		if doc == nil && issues.HasErrors() {
			return nil, issues, nil
		}
	} else if strings.HasSuffix(ref, ".yaml") || strings.HasSuffix(ref, ".yml") {
		return nil, nil, fmt.Errorf("--env %s: no such file", ref)
	} else {
		set, found := procedure.Check([]string{dir}, checker)
		for _, d := range set.Documents {
			if d.ID() == ref {
				doc = d
			}
		}
		if doc == nil {
			return nil, nil, fmt.Errorf("--env %s: no environment with that id under %s (pass a file, or --path the directory that holds it)", ref, dir)
		}
		for _, i := range found {
			if samePath(i.File, doc.Path) {
				issues = append(issues, i)
			}
		}
	}
	if doc == nil || doc.Environment == nil {
		what := "nothing it can read"
		if doc != nil {
			what = "a " + string(doc.Kind)
		}
		return nil, nil, fmt.Errorf("--env %s holds %s, not an environment", ref, what)
	}
	if issues.HasErrors() {
		return nil, issues, nil
	}
	cfg, err := environment.Configuration(doc.Path, doc.Environment)
	if err != nil {
		return nil, procedure.Issues{{File: doc.Path, Severity: procedure.SeverityError, Message: err.Error()}}, nil
	}
	opts := []environment.EnvOption{environment.WithCleanupMode(mode), environment.WithLocal(re.nodes[actions.LocalTarget])}
	if re.buildEnv != nil {
		opts = append(opts, environment.WithBuilder(re.buildEnv))
	}
	return &procEnvironment{doc: doc, env: environment.NewEnv(doc.ID(), cfg, opts...)}, issues, nil
}

// targets are the nodes steps can target, and the environment's id for
// messages: the environment's when the run has one.
func (pe *procEnvironment) actionOptions(opts actions.Options, re runEnv) actions.Options {
	if pe == nil {
		opts.Nodes = re.nodes
		return opts
	}
	opts.Nodes, opts.Environment, opts.NodeTypes = pe.env.Targets(), pe.env.ID(), pe.env.NodeTypes()
	opts.ConsoleHost = pe.env.ConsoleHost
	return opts
}

// envValues are the values of {{env.name}}: the environment's, resolved
// with r, overridden by --env-value. A value that cannot be resolved is
// an error.
func (pe *procEnvironment) envValues(given map[string]string, r *engine.Resolver) (map[string]string, error) {
	out := map[string]string{}
	var errs []error
	if pe != nil {
		for _, v := range pe.doc.Environment.Values {
			if _, overridden := given[v.Name]; overridden {
				continue
			}
			resolved, err := r.Resolve(v.Value)
			if err != nil {
				errs = append(errs, fmt.Errorf("value %s of environment %s: %w", v.Name, pe.env.ID(), err))
				continue
			}
			out[v.Name] = fmt.Sprint(resolved)
		}
	}
	for k, v := range given {
		out[k] = v
	}
	return out, errors.Join(errs...)
}

// meta is what the manifest says of the environment.
func (pe *procEnvironment) meta() *runrecord.EnvironmentMeta {
	if pe == nil {
		return nil
	}
	m := &runrecord.EnvironmentMeta{ID: pe.env.ID(), CleanupMode: pe.env.CleanupMode(), Nodes: []runrecord.ManifestNode{}}
	for _, n := range pe.env.Nodes() {
		m.Nodes = append(m.Nodes, runrecord.ManifestNode{Name: n.Name, Type: n.Type})
	}
	return m
}

// environmentFile is environment.json: the environment's nodes, their
// types and the facts gathered from them.
type environmentFile struct {
	ID          string                 `json:"id"`
	Title       string                 `json:"title,omitempty"`
	CleanupMode string                 `json:"cleanup_mode"`
	Nodes       []environment.NodeInfo `json:"nodes"`
}

// write writes environment.json into rec.
func (pe *procEnvironment) write(rec *runrecord.Recorder) error {
	if pe == nil {
		return nil
	}
	return rec.WriteEnvironment(environmentFile{ID: pe.env.ID(), Title: pe.doc.Environment.Title, CleanupMode: pe.env.CleanupMode(), Nodes: pe.env.Nodes()})
}

// environmentLine prints an environment event's stage: what was set up
// or cleaned up, and how it ended.
func (p *runPrinter) environment(ev engine.Event) {
	items, _ := ev.Value.([]engine.EnvironmentItem)
	verb := "set up"
	if ev.Type == engine.EventEnvironmentCleanupFinished {
		verb = "cleaned up"
	}
	var parts []string
	for _, it := range items {
		name := it.Name
		if it.Kind == "platform" && it.Status != engine.EnvKept {
			name += " platform"
		}
		switch it.Status {
		case engine.EnvPassed:
			parts = append(parts, p.pass.Sprint("✓ ")+name)
		case engine.EnvKept:
			parts = append(parts, p.dim.Sprint("kept "+name))
		default:
			parts = append(parts, p.fail.Sprint("✗ ")+name)
		}
	}
	d := time.Duration(0)
	if ev.DurationMS != nil {
		d = time.Duration(*ev.DurationMS) * time.Millisecond
	}
	head := fmt.Sprintf("environment %s", verb)
	switch ev.Status {
	case engine.EnvPassed:
		head = p.dim.Sprint(head)
	default:
		head = p.fail.Sprintf("environment not %s", verb)
	}
	line := "  " + head
	if len(parts) > 0 {
		line += ": " + strings.Join(parts, ", ")
	}
	p.printf("%s  %s\n", line, p.dim.Sprint(d.Round(time.Millisecond)))
	if ev.Message != "" && ev.Status != engine.EnvPassed {
		p.printf("      %s\n", p.fail.Sprint(ev.Message))
	}
	if ev.Type == engine.EventEnvironmentSetupFinished {
		p.printf("\n")
	}
}

// environmentFlags reads --env and --cleanup.
func environmentFlags(ref, cleanup, dir string, re runEnv) (*procEnvironment, procedure.Issues, error) {
	mode, err := cleanupMode(cleanup)
	if err != nil {
		return nil, nil, err
	}
	if ref == "" {
		if cleanup != "" {
			return nil, nil, errors.New("--cleanup applies only to a run with an environment (--env)")
		}
		return nil, nil, nil
	}
	return loadEnvironment(ref, dir, mode, re)
}

// cleanupFailure says why the run's environment was not cleaned up, or
// is empty when it was, or the run has none.
func cleanupFailure(r *engine.RunResult) string {
	if r.Environment == nil || r.Environment.Cleanup == nil || r.Environment.Cleanup.Status == engine.EnvPassed {
		return ""
	}
	return "environment cleanup failed: " + r.Environment.Cleanup.Error
}
