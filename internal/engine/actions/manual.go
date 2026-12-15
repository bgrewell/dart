package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/manual"
	"github.com/bgrewell/dart/internal/runrecord"
)

// manualConfirm is the internal action manual steps run: it asks for the
// step's confirmation and records it, with its evidence. The
// confirmation is the step's document.
func manualConfirm(confirmer manual.Confirmer, now func() time.Time) engine.Action {
	return engine.Action{
		Name:        engine.ManualAction,
		Internal:    true,
		Description: "Ask a person, or an answers file, to confirm a manual step.",
		Observes:    "manual",
		Params: []engine.Param{
			{Name: "title", Type: engine.ParamString, Description: "The step's title."},
			{Name: "instructions", Type: engine.ParamString, Required: true, Description: "What to do."},
			{Name: "confirm", Type: engine.ParamString, Description: "The question (default: Done?)."},
			{Name: "timeout", Type: engine.ParamDuration, Description: "How long to wait for an answer (default: no limit)."},
			{Name: "evidence", Type: engine.ParamAny, Description: "The evidence to ask for."},
			{Name: "answers", Type: engine.ParamAny, Description: "Answers mapped to outcomes."},
		},
		Run: func(ctx context.Context, step engine.StepContext, p engine.Params) (*engine.Observation, error) {
			return runManual(ctx, confirmer, now, step, p)
		},
		Implicit:     answeredYes,
		ImplicitType: "manual.confirmed",
	}
}

// answeredYes is a manual step's implicit check: the operator answered
// yes. An unmapped no fails the step.
func answeredYes(obs *engine.Observation) engine.Verdict {
	if obs == nil || obs.Confirmation == nil {
		return engine.Verdict{Err: errors.New("manual.confirmed reads the confirmation of a manual step")}
	}
	v := engine.Verdict{Expected: "the answer yes", Actual: "the answer " + obs.Confirmation.Answer, Passed: obs.Confirmation.Answer == manual.Yes}
	if !v.Passed {
		v.Message = "the operator answered " + obs.Confirmation.Answer
	}
	return v
}

// manualRequest reads a manual step's request from its parameters.
func manualRequest(step engine.StepContext, p engine.Params) (manual.Request, map[string]string, error) {
	req := manual.Request{StepID: step.StepID}
	var err error
	if req.Title, err = p.String("title", ""); err != nil {
		return req, nil, err
	}
	if req.Instructions, err = p.String("instructions", ""); err != nil {
		return req, nil, err
	}
	if req.Confirm, err = p.String("confirm", ""); err != nil {
		return req, nil, err
	}
	if list, ok := p["evidence"].([]any); ok {
		for _, item := range list {
			m, _ := item.(map[string]any)
			typ, _ := m["type"].(string)
			required, _ := m["required"].(bool)
			req.Evidence = append(req.Evidence, manual.EvidenceItem{Type: typ, Required: required})
		}
	}
	outcomes := map[string]string{}
	if list, ok := p["answers"].([]any); ok {
		for _, item := range list {
			m, _ := item.(map[string]any)
			answer, _ := m["answer"].(string)
			outcome, _ := m["outcome"].(string)
			req.Answers = append(req.Answers, answer)
			outcomes[answer] = outcome
		}
	}
	return req, outcomes, nil
}

func runManual(ctx context.Context, confirmer manual.Confirmer, now func() time.Time, step engine.StepContext, p engine.Params) (*engine.Observation, error) {
	req, outcomes, err := manualRequest(step, p)
	if err != nil {
		return nil, err
	}
	timeout, err := p.Duration("timeout", 0)
	if err != nil {
		return nil, err
	}
	if confirmer == nil {
		return nil, &engine.BlockedError{Reason: manual.ErrNoPerson.Error()}
	}
	asked := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		asked, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	res, err := confirmer.Confirm(asked, req)
	switch {
	case errors.Is(err, manual.ErrNoPerson):
		return nil, &engine.BlockedError{Reason: err.Error()}
	case err != nil && ctx.Err() == nil && errors.Is(asked.Err(), context.DeadlineExceeded):
		return nil, &engine.BlockedError{Reason: fmt.Sprintf("no answer within %s", timeout)}
	case err != nil:
		return nil, err
	}
	c := &engine.Confirmation{Answer: res.Answer, ConfirmedBy: res.ConfirmedBy, Operator: res.Operator,
		At: now().UTC().Format(time.RFC3339), Evidence: []engine.EvidenceRecord{}}
	obs := &engine.Observation{Kind: "manual", Confirmation: c}
	for i, ev := range res.Evidence {
		rec, err := storeEvidence(step, i, ev)
		if err != nil {
			return obs, err
		}
		c.Evidence = append(c.Evidence, rec)
	}
	doc, err := confirmationDocument(c)
	if err != nil {
		return obs, err
	}
	obs.Document, obs.HasDocument = doc, true
	obs.Claim = outcomes[res.Answer]
	return obs, nil
}

// confirmationDocument is the confirmation as JSON reads it, for outputs
// and the json.* and output.equals assertions.
func confirmationDocument(c *engine.Confirmation) (map[string]any, error) {
	data, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// storeEvidence copies an evidence file into the step's files, under
// evidence/, through the record's sink, which redacts text. Its hash is
// of the file as supplied.
func storeEvidence(step engine.StepContext, i int, ev manual.Evidence) (engine.EvidenceRecord, error) {
	rec := engine.EvidenceRecord{Type: ev.Type, Path: ev.Path}
	f, err := os.Open(ev.Path)
	if err != nil {
		return rec, fmt.Errorf("reading evidence %s: %w", ev.Path, err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	src := io.TeeReader(f, h)
	if step.Files == nil {
		if _, err := io.Copy(io.Discard, src); err != nil {
			return rec, fmt.Errorf("reading evidence %s: %w", ev.Path, err)
		}
	} else {
		// Numbered, so two files of the same name cannot collide
		rel := fmt.Sprintf("evidence/%d-%s", i+1, filepath.Base(ev.Path))
		if _, err := step.Files.AddFile(rel, src); err != nil {
			return rec, fmt.Errorf("storing evidence %s: %w", ev.Path, err)
		}
		rec.Path = runrecord.FilesDir + "/" + step.StepID + "/" + rel
	}
	rec.SHA256 = hex.EncodeToString(h.Sum(nil))
	return rec, nil
}
