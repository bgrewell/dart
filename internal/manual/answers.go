package manual

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bgrewell/dart/internal/procedure"
	"gopkg.in/yaml.v3"
)

// Answer is one step's entry in an answers file.
type Answer struct {
	Answer   string   `yaml:"answer"`
	Evidence []string `yaml:"evidence"`
	Operator string   `yaml:"operator"`
}

// Answers confirms manual steps from an answers file, as an agent:
//
//	boot-installer:
//	  answer: yes
//	  evidence: [screen.png]
//	  operator: release-bot
//
// Evidence paths are relative to the file's directory, in the order of
// the step's evidence items. A step the file does not answer is asked of
// Fallback, when there is one, and is otherwise ErrNoPerson.
type Answers struct {
	// Operator records who confirmed when an entry names nobody.
	Operator string
	// Fallback asks for the steps the file does not answer, such as a
	// person at a terminal; nil means no one.
	Fallback Confirmer

	path  string
	steps map[string]Answer
}

// LoadAnswers reads an answers file.
func LoadAnswers(path string) (*Answers, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the answers file: %w", err)
	}
	steps := map[string]Answer{}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&steps); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("answers file %s: %w (it maps step ids to {answer, evidence, operator})", path, err)
	}
	return &Answers{path: path, steps: steps}, nil
}

// RequestFor is the request a manual step makes, its references not yet
// resolved; enough to check an answers file against.
func RequestFor(s *procedure.Step) Request {
	m := s.Manual
	req := Request{StepID: s.ID, Title: s.Title, Instructions: m.Instructions, Confirm: m.Confirm}
	for _, e := range m.Evidence {
		req.Evidence = append(req.Evidence, EvidenceItem{Type: e.Type, Required: e.Required})
	}
	for _, a := range m.Answers {
		req.Answers = append(req.Answers, a.Answer)
	}
	return req
}

// Check checks the file against a procedure's manual steps: every entry
// names one, with an answer it accepts and the evidence it requires, in
// files that can be read. It returns every problem.
func (a *Answers) Check(proc *procedure.Procedure) []error {
	reqs := map[string]Request{}
	for _, s := range proc.AllSteps() {
		if s.Manual != nil {
			reqs[s.ID] = RequestFor(s)
		}
	}
	ids := make([]string, 0, len(a.steps))
	for id := range a.steps {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var errs []error
	for _, id := range ids {
		entry := a.steps[id]
		req, ok := reqs[id]
		if !ok {
			errs = append(errs, fmt.Errorf("the answers file answers step %q, which is not a manual step of %s", id, proc.ID))
			continue
		}
		if _, ok := Canonical(entry.Answer, req.Answers); !ok {
			errs = append(errs, fmt.Errorf("the answers file answers step %q with %q, which it does not accept: answer %s", id, entry.Answer, orList(req.Choices())))
		}
		if len(entry.Evidence) > len(req.Evidence) {
			errs = append(errs, fmt.Errorf("the answers file gives step %q %d evidence files, but it asks for %d", id, len(entry.Evidence), len(req.Evidence)))
		}
		for i, item := range req.Evidence {
			p := ""
			if i < len(entry.Evidence) {
				p = strings.TrimSpace(entry.Evidence[i])
			}
			if p == "" {
				if item.Required {
					errs = append(errs, fmt.Errorf("the answers file gives step %q no file for its required evidence %d (%s)", id, i+1, item.Type))
				}
				continue
			}
			if err := Readable(a.resolve(p)); err != nil {
				errs = append(errs, fmt.Errorf("the answers file's evidence for step %q: %w", id, err))
			}
		}
	}
	return errs
}

// resolve makes an evidence path relative to the answers file's
// directory.
func (a *Answers) resolve(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(filepath.Dir(a.path), p)
}

// Confirm answers a step from the file, or asks the fallback.
func (a *Answers) Confirm(ctx context.Context, req Request) (*Response, error) {
	entry, ok := a.steps[req.StepID]
	if !ok {
		if a.Fallback == nil {
			return nil, ErrNoPerson
		}
		return a.Fallback.Confirm(ctx, req)
	}
	answer, ok := Canonical(entry.Answer, req.Answers)
	if !ok {
		return nil, fmt.Errorf("the answers file answers step %q with %q, which it does not accept", req.StepID, entry.Answer)
	}
	res := &Response{Answer: answer, Operator: a.Operator, ConfirmedBy: ByAgent}
	if entry.Operator != "" {
		res.Operator = entry.Operator
	}
	for i, p := range entry.Evidence {
		if strings.TrimSpace(p) == "" || i >= len(req.Evidence) {
			continue
		}
		path := a.resolve(strings.TrimSpace(p))
		if err := Readable(path); err != nil {
			return nil, err
		}
		res.Evidence = append(res.Evidence, Evidence{Type: req.Evidence[i].Type, Path: path})
	}
	return res, nil
}
