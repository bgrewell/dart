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

// step prints a finished step.
func (p *runPrinter) step(s *engine.StepResult) {
	mark, c := "✓", p.pass
	switch s.Status {
	case engine.StepFailed:
		mark, c = "✗", p.fail
	case engine.StepError:
		mark, c = "!", p.fail
	case engine.StepSkipped:
		mark, c = "-", p.dim
	}
	timing := p.dim.Sprintf("%dms", s.DurationMS)
	if s.Status == engine.StepSkipped {
		timing = p.dim.Sprint("skipped")
	}
	p.printf("  %s %s  %s  %s\n", c.Sprint(mark), s.ID, s.Title, timing)
	for _, a := range s.Assertions {
		p.assertion(a)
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

func (p *runPrinter) assertion(a *engine.AssertionResult) {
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
		p.printf("      %s %s%s\n", p.pass.Sprint("✓"), name, detail)
	case engine.StepFailed:
		p.printf("      %s %s: expected %s, got %s\n", p.fail.Sprint("✗"), name, a.Expected, strings.TrimRight(a.Actual, "\n"))
		if a.Message != "" {
			p.block("          ", a.Message)
		}
	default:
		p.printf("      %s %s: %s\n", p.fail.Sprint("!"), name, a.Message)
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

func (p *runPrinter) summary(r *engine.RunResult) {
	c := p.pass
	if r.Status != engine.RunPassed {
		c = p.fail
	}
	counts := r.Counts()
	parts := []string{fmt.Sprintf("%d passed", counts[engine.StepPassed])}
	for _, x := range []struct {
		s    engine.StepStatus
		noun string
	}{{engine.StepFailed, "failed"}, {engine.StepError, "errored"}, {engine.StepSkipped, "skipped"}} {
		if counts[x.s] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[x.s], x.noun))
		}
	}
	line := fmt.Sprintf("%s in %dms: %s", c.Sprint(string(r.Status)), r.DurationMS, strings.Join(parts, ", "))
	if r.Outcome != "" {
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
