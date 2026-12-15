package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/bgrewell/dart/internal/engine/actions"
	"github.com/bgrewell/dart/internal/environment"
	"github.com/bgrewell/dart/internal/exitcode"
	"github.com/bgrewell/dart/internal/procedure"
)

const validateUsage = `Usage: dart validate [--format text|json] <path>...

Checks procedure, suite and environment definitions (kind: procedure,
kind: suite, kind: environment) without running or connecting to
anything. Each path is a file, or a directory searched recursively for
*.yaml and *.yml files that declare one of those kinds. An environment's
nodes, docker and lxd blocks get the checks dart -c --check makes.
Only the paths given are read: a suite whose procedures live elsewhere
needs their directory too.

Exit codes: 0 valid (warnings allowed), 2 invalid definitions or usage.
`

// validateReport is the --format json output.
type validateReport struct {
	Valid        bool          `json:"valid"`
	Procedures   int           `json:"procedures"`
	Suites       int           `json:"suites"`
	Environments int           `json:"environments"`
	Errors       int           `json:"errors"`
	Warnings     int           `json:"warnings"`
	Issues       []issueReport `json:"issues"`
}

type issueReport struct {
	File     string `json:"file"`
	Line     int    `json:"line,omitempty"`
	Column   int    `json:"column,omitempty"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

// runValidate implements dart validate.
func runValidate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	format := fs.String("format", "text", "output format: text or json")
	var paths []string
	// Flags may come before or after the paths
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				_, _ = fmt.Fprint(stdout, validateUsage)
				return exitcode.Passed
			}
			return usageError(stderr, err.Error())
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		paths = append(paths, args[0])
		args = args[1:]
	}
	if *format != "text" && *format != "json" {
		return usageError(stderr, fmt.Sprintf("unknown format %q: use text or json", *format))
	}
	if len(paths) == 0 {
		return usageError(stderr, "no paths given")
	}

	reg, err := newRegistry(actions.Options{})
	if err != nil {
		return usageError(stderr, err.Error())
	}
	set, issues := procedure.Check(paths, procedure.WithCatalog(reg), procedure.WithEnvironmentChecker(environment.Checker{}))
	procs, suites := set.Count()
	envs := set.Environments()
	errs, warns := issues.Count(procedure.SeverityError), issues.Count(procedure.SeverityWarning)
	code := exitcode.Passed
	if errs > 0 {
		code = exitcode.Usage
	}

	if *format == "json" {
		report := validateReport{Valid: errs == 0, Procedures: procs, Suites: suites, Environments: envs, Errors: errs, Warnings: warns, Issues: []issueReport{}}
		for _, i := range issues {
			report.Issues = append(report.Issues, issueReport{File: i.File, Line: i.Pos.Line, Column: i.Pos.Column, Severity: string(i.Severity), Message: i.Message})
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			_, _ = fmt.Fprintf(stderr, "dart validate: %v\n", err)
		}
		return code
	}
	for _, i := range issues {
		_, _ = fmt.Fprintln(stdout, i.String())
	}
	_, _ = fmt.Fprintln(stdout, validateKindsSummary(procs, suites, envs, errs, warns))
	return code
}

// validateSummary is the last line of the text output.
func validateSummary(procs, suites, errs, warns int) string {
	return validateKindsSummary(procs, suites, 0, errs, warns)
}

// validateKindsSummary is validateSummary that counts environments too,
// when there are any.
func validateKindsSummary(procs, suites, envs, errs, warns int) string {
	verdict := "valid"
	if errs > 0 {
		verdict = "invalid"
	}
	kinds := plural(procs, "procedure") + ", " + plural(suites, "suite")
	if envs > 0 {
		kinds += ", " + plural(envs, "environment")
	}
	return fmt.Sprintf("%s: %s; %s, %s", verdict, kinds, plural(errs, "error"), plural(warns, "warning"))
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func usageError(stderr io.Writer, msg string) int {
	_, _ = fmt.Fprintf(stderr, "dart validate: %s\n\n%s", strings.TrimPrefix(msg, "flag provided but not defined: "), validateUsage)
	return exitcode.Usage
}
