package manual

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

// wrapWidth is the width instructions are wrapped to.
const wrapWidth = 76

// Terminal asks a person at a terminal. Input is read a line at a time
// by one goroutine, so a prompt that is abandoned, when its step times
// out or the run is canceled, loses no input.
type Terminal struct {
	in       io.Reader
	out      io.Writer
	operator string
	redact   func(string) string

	once  sync.Once
	lines chan string
}

// TerminalOption configures a Terminal.
type TerminalOption func(*Terminal)

// WithRedaction passes what the terminal shows through redact, so a
// secret in instructions is not shown.
func WithRedaction(redact func(string) string) TerminalOption {
	return func(t *Terminal) { t.redact = redact }
}

// NewTerminal asks on out and reads answers from in, recording operator
// as who confirmed.
func NewTerminal(in io.Reader, out io.Writer, operator string, opts ...TerminalOption) *Terminal {
	t := &Terminal{in: in, out: out, operator: operator, redact: func(s string) string { return s }}
	for _, o := range opts {
		o(t)
	}
	return t
}

// readLine waits for the next line of input.
func (t *Terminal) readLine(ctx context.Context) (string, error) {
	t.once.Do(func() {
		t.lines = make(chan string)
		go func() {
			defer close(t.lines)
			sc := bufio.NewScanner(t.in)
			for sc.Scan() {
				t.lines <- sc.Text()
			}
		}()
	})
	select {
	case line, ok := <-t.lines:
		if !ok {
			return "", errors.New("the input ended before the step was confirmed")
		}
		return line, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (t *Terminal) printf(format string, a ...any) {
	_, _ = fmt.Fprintf(t.out, format, a...)
}

// Confirm shows the step and asks for its evidence and its answer.
func (t *Terminal) Confirm(ctx context.Context, req Request) (*Response, error) {
	t.printf("  Manual step %s: %s\n\n", req.StepID, t.redact(req.Title))
	for _, line := range wrap(t.redact(req.Instructions), wrapWidth) {
		t.printf("    %s\n", line)
	}
	t.printf("\n")
	res := &Response{Operator: t.operator, ConfirmedBy: ByPerson}
	for i, item := range req.Evidence {
		ev, err := t.evidence(ctx, i, len(req.Evidence), item)
		if err != nil {
			return nil, err
		}
		if ev != nil {
			res.Evidence = append(res.Evidence, *ev)
		}
	}
	choices := req.Choices()
	for {
		t.printf("  %s [%s] ", t.redact(req.Question()), strings.Join(choices, "/"))
		line, err := t.readLine(ctx)
		if err != nil {
			t.printf("\n")
			return nil, err
		}
		if answer, ok := Canonical(line, req.Answers); ok {
			res.Answer = answer
			return res, nil
		}
		t.printf("  Answer %s.\n", orList(choices))
	}
}

// evidence asks for one evidence file until it gets a readable one, or a
// blank answer for an item that is not required.
func (t *Terminal) evidence(ctx context.Context, i, n int, item EvidenceItem) (*Evidence, error) {
	need := "required"
	if !item.Required {
		need = "optional; leave blank to skip"
	}
	for {
		t.printf("  Evidence %d of %d, %s (%s), file path: ", i+1, n, item.Type, need)
		line, err := t.readLine(ctx)
		if err != nil {
			t.printf("\n")
			return nil, err
		}
		p := strings.TrimSpace(line)
		if p == "" {
			if !item.Required {
				return nil, nil
			}
			t.printf("  This evidence is required.\n")
			continue
		}
		if err := Readable(p); err != nil {
			t.printf("  %v\n", err)
			continue
		}
		return &Evidence{Type: item.Type, Path: p}, nil
	}
}

// Readable checks that p is a regular file that can be read.
func Readable(p string) error {
	info, err := os.Stat(p)
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", p, errors.Unwrap(err))
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", p)
	}
	f, err := os.Open(p)
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", p, errors.Unwrap(err))
	}
	return f.Close()
}

// wrap breaks text into lines of at most width runes, keeping its
// paragraphs: a blank line stays a blank line.
func wrap(text string, width int) []string {
	var out []string
	for _, para := range strings.Split(strings.TrimSpace(text), "\n\n") {
		if len(out) > 0 {
			out = append(out, "")
		}
		line := ""
		for _, w := range strings.Fields(para) {
			switch {
			case line == "":
				line = w
			case len([]rune(line))+1+len([]rune(w)) > width:
				out = append(out, line)
				line = w
			default:
				line += " " + w
			}
		}
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// orList writes choices as "a, b or c".
func orList(choices []string) string {
	if len(choices) == 1 {
		return choices[0]
	}
	return strings.Join(choices[:len(choices)-1], ", ") + " or " + choices[len(choices)-1]
}
