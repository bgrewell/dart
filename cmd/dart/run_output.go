package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/procedure"
	"github.com/fatih/color"
)

// runPrinter writes dart run's text output: a line per step as it ends,
// its assertions below it, and a summary.
type runPrinter struct {
	w       io.Writer
	verbose bool
	pass    *color.Color
	fail    *color.Color
	warn    *color.Color
	dim     *color.Color
	bold    *color.Color
}

func newRunPrinter(w io.Writer, colored, verbose bool) *runPrinter {
	p := &runPrinter{
		w:       w,
		verbose: verbose,
		pass:    color.New(color.FgHiGreen),
		fail:    color.New(color.FgHiRed),
		warn:    color.New(color.FgHiYellow),
		dim:     color.New(color.FgHiBlack),
		bold:    color.New(color.Bold),
	}
	for _, c := range []*color.Color{p.pass, p.fail, p.warn, p.dim, p.bold} {
		if colored {
			c.EnableColor()
		} else {
			c.DisableColor()
		}
	}
	return p
}

func (p *runPrinter) printf(format string, a ...any) {
	_, _ = fmt.Fprintf(p.w, format, a...) // a failed terminal write has nowhere to be reported
}

func (p *runPrinter) header(proc *procedure.Procedure) {
	p.printf("%s %s\n\n", p.bold.Sprint(proc.ID), proc.Title)
}

// step prints a finished step. An outcome's then: steps are shown as
// <outcome>/<id>.
func (p *runPrinter) step(s *engine.StepResult) {
	mark, c := "✓", p.pass
	switch s.Status {
	case engine.StepFailed:
		mark, c = "✗", p.fail
	case engine.StepError:
		mark, c = "!", p.fail
	case engine.StepUnclassified:
		mark, c = "?", p.fail
	case engine.StepBlocked:
		mark, c = "‖", p.fail
	case engine.StepSkipped:
		mark, c = "-", p.dim
	case engine.StepResumed:
		mark, c = "↷", p.dim
	}
	timing := p.dim.Sprintf("%dms", s.DurationMS)
	switch s.Status {
	case engine.StepSkipped:
		timing = p.dim.Sprint("skipped")
	case engine.StepResumed:
		timing = p.dim.Sprint("resumed")
	}
	id := s.ID
	if s.Outcome != "" {
		id = s.Outcome + "/" + s.ID
	}
	p.printf("  %s %s  %s  %s\n", c.Sprint(mark), id, s.Title, timing)
	if cf := s.Confirmation; cf != nil {
		line := fmt.Sprintf("answered %s by %s (%s)", cf.Answer, cf.Operator, cf.ConfirmedBy)
		for _, ev := range cf.Evidence {
			line += fmt.Sprintf("; %s evidence %s", ev.Type, ev.Path)
		}
		p.printf("      %s\n", p.dim.Sprint(line))
	}
	if s.Decision != nil {
		p.decision(s)
	} else {
		for _, a := range s.Assertions {
			p.assertion("      ", a)
		}
	}
	if s.Error != "" {
		p.block("      ", p.fail.Sprint(s.Error))
	}
	if p.verbose && (s.Status == engine.StepFailed || s.Status == engine.StepError) && s.Action != nil && s.Action.Observation != nil {
		if c := s.Action.Observation.CLI; c != nil {
			p.stream("stdout", c.Stdout)
			p.stream("stderr", c.Stderr)
		}
		if h := s.Action.Observation.HTTP; h != nil {
			p.stream("response body", h.Body)
		}
	}
}

// decision prints a decision point's result, then each set it weighed
// in its last round, with the set's assertions under it.
func (p *runPrinter) decision(s *engine.StepResult) {
	d := s.Decision
	switch d.Result {
	case engine.DecisionContinue:
		p.printf("      %s\n", p.pass.Sprint("→ continues: the step's own assertions passed"))
	case engine.DecisionOutcome:
		p.printf("      %s\n", p.warn.Sprintf("→ outcome %s", d.Outcome))
	case engine.DecisionAmbiguous:
		p.printf("      %s\n", p.fail.Sprint("→ ambiguous: more than one set passed"))
	case engine.DecisionError:
		p.printf("      %s\n", p.fail.Sprint("→ no decision: the sets could not be evaluated"))
	default:
		p.printf("      %s\n", p.fail.Sprint("→ unclassified: nothing passed"))
	}
	if len(d.Rounds) == 0 {
		return
	}
	last := d.Rounds[len(d.Rounds)-1]
	for _, set := range last.Sets {
		name := "the step's own assertions"
		if set.Set != engine.SetHappyPath {
			name = "outcome " + set.Set
		}
		verdict := p.dim.Sprint("did not pass")
		if set.Passed {
			verdict = p.pass.Sprint("passed")
		}
		p.printf("        %s %s\n", name, verdict)
		for _, a := range set.Assertions {
			p.assertion("          ", a)
		}
	}
	if len(d.Rounds) > 1 {
		p.printf("        %s\n", p.dim.Sprintf("decided after %d rounds", len(d.Rounds)))
	}
}

func (p *runPrinter) assertion(indent string, a *engine.AssertionResult) {
	// The implicit assertion is labelled the same way whatever its status
	name := a.Type
	if a.Implicit {
		name += p.dim.Sprint(" (implicit, " + a.Expected + ")")
	}
	switch a.Status {
	case engine.StepPassed:
		detail := ""
		if !a.Implicit && a.Expected != "" {
			detail = p.dim.Sprint(" (" + a.Expected + ")")
		}
		p.printf("%s%s %s%s\n", indent, p.pass.Sprint("✓"), name, detail)
	case engine.StepFailed:
		p.printf("%s%s %s: expected %s, got %s\n", indent, p.fail.Sprint("✗"), name, a.Expected, strings.TrimRight(a.Actual, "\n"))
		if a.Message != "" {
			p.block(indent+"    ", a.Message)
		}
	default:
		p.printf("%s%s %s: %s\n", indent, p.fail.Sprint("!"), name, a.Message)
	}
}

func (p *runPrinter) stream(name, text string) {
	text = strings.TrimRight(text, "\n")
	if text == "" {
		p.printf("      %s\n", p.dim.Sprintf("%s: (empty)", name))
		return
	}
	p.printf("      %s\n", p.dim.Sprint(name+":"))
	p.block("        ", text)
}

// block prints text with every line indented.
func (p *runPrinter) block(indent, text string) {
	for _, line := range strings.Split(text, "\n") {
		p.printf("%s%s\n", indent, line)
	}
}

// summary prints the default outcome's final check, if it has one, and
// the run's summary. expected is the outcome the run must end with.
func (p *runPrinter) summary(r *engine.RunResult, expected string) {
	if len(r.Assertions) > 0 {
		p.printf("\n  %s\n", p.bold.Sprintf("final check (outcome %s)", r.Outcome))
		for _, a := range r.Assertions {
			p.assertion("      ", a)
		}
	}
	passed := r.Status == engine.RunPassed && r.Outcome == expected
	c := p.pass
	if !passed {
		c = p.fail
	}
	counts := r.Counts()
	parts := []string{fmt.Sprintf("%d passed", counts[engine.StepPassed])}
	for _, x := range []struct {
		s    engine.StepStatus
		noun string
	}{{engine.StepFailed, "failed"}, {engine.StepError, "errored"}, {engine.StepUnclassified, "unclassified"}, {engine.StepBlocked, "blocked"}, {engine.StepSkipped, "skipped"}, {engine.StepResumed, "resumed"}} {
		if counts[x.s] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[x.s], x.noun))
		}
	}
	line := fmt.Sprintf("%s in %dms: %s", c.Sprint(string(r.Status)), r.DurationMS, strings.Join(parts, ", "))
	switch {
	case r.Outcome == "":
	case r.Outcome != expected:
		line += "; " + p.fail.Sprintf("ended with outcome %s (expected %s)", r.Outcome, expected)
	default:
		line += fmt.Sprintf("; outcome %s", r.Outcome)
	}
	p.printf("\n%s\n", line)
	if r.Error != "" {
		p.printf("%s\n", p.fail.Sprint(r.Error))
	}
	if r.RunDir != "" {
		p.printf("%s\n", p.dim.Sprintf("%s recorded in %s", r.RunID, r.RunDir))
	} else {
		p.printf("%s\n", p.dim.Sprint(r.RunID))
	}
}

// caseLine prints a finished suite case: whether it met its expectation,
// the outcome it ended with against the one expected, and its status.
func (p *runPrinter) caseLine(c *engine.CaseResult) {
	mark, col := "✓", p.pass
	switch {
	case c.Passed():
	case c.Status == engine.RunFailed || c.Status == engine.RunPassed:
		mark, col = "✗", p.fail
	case c.Status == engine.RunUnclassified:
		mark, col = "?", p.fail
	case c.Status == engine.RunIncomplete:
		mark, col = "‖", p.fail
	case c.Status == engine.RunCanceled:
		mark, col = "-", p.dim
	default:
		mark, col = "!", p.fail
	}
	detail := "no outcome"
	if c.Outcome != "" {
		detail = "outcome " + c.Outcome
	}
	if c.Outcome != c.ExpectedOutcome {
		detail += fmt.Sprintf(" (expected %s)", c.ExpectedOutcome)
	}
	status := string(c.Status)
	if c.Refused {
		status = "refused"
	}
	p.printf("  %s %s  %s  %s  %s  %s\n", col.Sprint(mark), c.ID, p.dim.Sprint(c.Procedure), detail, col.Sprint(status), p.dim.Sprintf("%dms", c.DurationMS))
	if !c.Passed() && c.Error != "" {
		p.block("      ", p.fail.Sprint(c.Error))
	}
	if !c.Passed() && c.RunDir != "" {
		p.printf("      %s\n", p.dim.Sprint("run record: "+c.RunDir))
	}
}

// suiteSummary prints a suite run's summary.
func (p *runPrinter) suiteSummary(r *engine.SuiteResult) {
	counts := map[string]int{}
	for _, c := range r.Cases {
		switch {
		case c.Passed():
			counts["passed"]++
		case c.Status == engine.RunFailed || c.Status == engine.RunPassed:
			counts["failed"]++
		case c.Status == engine.RunUnclassified:
			counts["unclassified"]++
		case c.Status == engine.RunIncomplete:
			counts["incomplete"]++
		case c.Status == engine.RunCanceled:
			counts["canceled"]++
		default:
			counts["errored"]++
		}
	}
	parts := []string{fmt.Sprintf("%d passed", counts["passed"])}
	for _, k := range []string{"failed", "errored", "unclassified", "incomplete", "canceled"} {
		if counts[k] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[k], k))
		}
	}
	c := p.pass
	if r.Status != engine.RunPassed {
		c = p.fail
	}
	p.printf("\n%s in %dms: %s\n", c.Sprint(string(r.Status)), r.DurationMS, strings.Join(parts, ", "))
	if r.Error != "" {
		p.printf("%s\n", p.fail.Sprint(r.Error))
	}
	p.printf("%s\n", p.dim.Sprintf("%s recorded in %s", r.RunID, r.RunDir))
}
