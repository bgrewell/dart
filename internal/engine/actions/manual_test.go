package actions

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/manual"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeConfirmer answers as it is told, and keeps what it was asked.
type fakeConfirmer struct {
	res   *manual.Response
	err   error
	wait  bool
	asked manual.Request
}

func (f *fakeConfirmer) Confirm(ctx context.Context, req manual.Request) (*manual.Response, error) {
	f.asked = req
	if f.wait {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.res, f.err
}

func manualAction(t *testing.T, c manual.Confirmer) *engine.Action {
	t.Helper()
	at := time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)
	opts := Options{Now: func() time.Time { return at }}
	if c != nil {
		opts.Confirmer = c
	}
	a, ok := registry(t, opts).LookupAction(engine.ManualAction)
	require.True(t, ok)
	return a
}

var manualParams = engine.Params{
	"title": "Boot", "instructions": "Power it on", "confirm": "Booted?",
	"evidence": []any{map[string]any{"type": "photo", "required": true}, map[string]any{"type": "log", "required": false}},
	"answers":  []any{map[string]any{"answer": "no", "outcome": "boot-failed"}, map[string]any{"answer": "partly", "outcome": "degraded"}},
}

func TestManualConfirmation(t *testing.T) {
	dir := t.TempDir()
	photo := filepath.Join(dir, "front.jpg")
	require.NoError(t, os.WriteFile(photo, []byte("jpeg"), 0o600))
	f := &fakeConfirmer{res: &manual.Response{Answer: "yes", Operator: "ada", ConfirmedBy: manual.ByPerson,
		Evidence: []manual.Evidence{{Type: "photo", Path: photo}}}}
	sink := &memSink{}
	obs, err := manualAction(t, f).Run(context.Background(), engine.StepContext{StepID: "boot", Files: sink}, manualParams)
	require.NoError(t, err)

	assert.Equal(t, manual.Request{StepID: "boot", Title: "Boot", Instructions: "Power it on", Confirm: "Booted?",
		Evidence: []manual.EvidenceItem{{Type: "photo", Required: true}, {Type: "log"}}, Answers: []string{"no", "partly"}}, f.asked)
	// sha256("jpeg")
	const sum = "41e5787e9f28562d07b891b1816b492309d646c0f2829743fa4963a9f9cc1d61"
	got := obs.Confirmation
	require.NotNil(t, got)
	require.Len(t, got.Evidence, 1)
	assert.Equal(t, &engine.Confirmation{Answer: "yes", ConfirmedBy: "person", Operator: "ada", At: "2026-12-14T09:30:00Z",
		Evidence: []engine.EvidenceRecord{{Type: "photo", Path: "files/boot/evidence/1-front.jpg", SHA256: sum}}}, got)
	assert.Equal(t, map[string]string{"evidence/1-front.jpg": "jpeg"}, sink.files)
	assert.Equal(t, map[string]any{"answer": "yes", "confirmed_by": "person", "operator": "ada", "at": "2026-12-14T09:30:00Z",
		"evidence": []any{map[string]any{"type": "photo", "path": "files/boot/evidence/1-front.jpg", "sha256": got.Evidence[0].SHA256}}}, obs.Document)
	assert.Empty(t, obs.Claim)
	assert.True(t, answeredYes(obs).Passed)
}

func TestManualEvidenceHash(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "e.txt")
	require.NoError(t, os.WriteFile(p, []byte("abc"), 0o600))
	rec, err := storeEvidence(engine.StepContext{StepID: "s"}, 0, manual.Evidence{Type: "log", Path: p})
	require.NoError(t, err)
	// sha256("abc"), of the file as supplied, with no record to copy it to
	assert.Equal(t, engine.EvidenceRecord{Type: "log", Path: p, SHA256: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"}, rec)
	_, err = storeEvidence(engine.StepContext{StepID: "s"}, 0, manual.Evidence{Type: "log", Path: filepath.Join(dir, "gone")})
	assert.ErrorContains(t, err, "reading evidence")
}

func TestManualAnswers(t *testing.T) {
	for _, tt := range []struct {
		answer, claim string
		passed        bool
		message       string
	}{
		{answer: "yes", passed: true},
		{answer: "no", claim: "boot-failed", message: "the operator answered no"},
		{answer: "partly", claim: "degraded", message: "the operator answered partly"},
	} {
		f := &fakeConfirmer{res: &manual.Response{Answer: tt.answer, Operator: "ada", ConfirmedBy: manual.ByPerson}}
		obs, err := manualAction(t, f).Run(context.Background(), engine.StepContext{StepID: "boot"}, manualParams)
		require.NoError(t, err)
		assert.Equal(t, tt.claim, obs.Claim, tt.answer)
		v := answeredYes(obs)
		assert.Equal(t, tt.passed, v.Passed, tt.answer)
		assert.Equal(t, tt.message, v.Message, tt.answer)
	}
	// An unmapped no is a no: the implicit check fails
	f := &fakeConfirmer{res: &manual.Response{Answer: "no", Operator: "ada", ConfirmedBy: manual.ByPerson}}
	obs, err := manualAction(t, f).Run(context.Background(), engine.StepContext{StepID: "boot"}, engine.Params{"instructions": "x"})
	require.NoError(t, err)
	assert.Empty(t, obs.Claim)
	assert.Equal(t, engine.Verdict{Expected: "the answer yes", Actual: "the answer no", Message: "the operator answered no"}, answeredYes(obs))
}

func TestManualBlocked(t *testing.T) {
	var blocked *engine.BlockedError
	_, err := manualAction(t, nil).Run(context.Background(), engine.StepContext{StepID: "s"}, engine.Params{"instructions": "x"})
	require.ErrorAs(t, err, &blocked)
	assert.Equal(t, "manual step needs a person; run interactively or supply --answers", blocked.Reason)

	_, err = manualAction(t, &fakeConfirmer{err: manual.ErrNoPerson}).Run(context.Background(), engine.StepContext{StepID: "s"}, engine.Params{"instructions": "x"})
	require.ErrorAs(t, err, &blocked)

	_, err = manualAction(t, &fakeConfirmer{wait: true}).Run(context.Background(), engine.StepContext{StepID: "s"}, engine.Params{"instructions": "x", "timeout": "30ms"})
	require.ErrorAs(t, err, &blocked)
	assert.Equal(t, "no answer within 30ms", blocked.Reason)

	// Canceled is not blocked
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = manualAction(t, &fakeConfirmer{wait: true}).Run(ctx, engine.StepContext{StepID: "s"}, engine.Params{"instructions": "x", "timeout": "1h"})
	assert.ErrorIs(t, err, context.Canceled)
	assert.False(t, errors.As(err, &blocked))

	// Any other failure is the step's error
	_, err = manualAction(t, &fakeConfirmer{err: errors.New("the input ended")}).Run(context.Background(), engine.StepContext{StepID: "s"}, engine.Params{"instructions": "x"})
	assert.EqualError(t, err, "the input ended")
}
