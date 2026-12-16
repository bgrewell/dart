package runrecord

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/engine"
)

// The directories of a browser or console run's evidence.
const (
	ScreenshotsDir = "screenshots"
	BrowserDir     = "browser"
	ConsoleDir     = "console"
)

// The kinds of the record's browser evidence, beside artifacts'.
const (
	KindDOM   artifacts.Kind = "dom"
	KindTrace artifacts.Kind = "trace"
)

// SensitivityUnredacted is a file DART cannot redact and records as it
// is, such as a screenshot or a browser trace: it shows whatever the
// page showed, and a trace holds what was typed.
const SensitivityUnredacted = "unredacted"

// evidenceKinds says how each kind of evidence is stored.
var evidenceKinds = map[string]struct {
	kind      artifacts.Kind
	dir       string
	mediaType string
	redact    bool
}{
	engine.EvidenceScreenshot: {artifacts.KindScreenshot, ScreenshotsDir, "image/png", false},
	engine.EvidenceDOM:        {KindDOM, BrowserDir, "text/html; charset=utf-8", true},
	EvidenceTrace:             {KindTrace, BrowserDir, "application/zip", false},
	EvidenceBrowserLog:        {KindLog, BrowserDir, "application/x-ndjson", true},
	engine.EvidenceScreen:     {artifacts.KindScreenText, ConsoleDir, "text/plain; charset=utf-8", true},
}

// The kinds of a run's own browser evidence, which no step owns.
const (
	// EvidenceTrace is a browser session's Playwright trace.
	EvidenceTrace = "trace"
	// EvidenceBrowserLog is the run's browser console or network log.
	EvidenceBrowserLog = "browser-log"
)

// StepEvidence returns where step stores its evidence: screenshots/,
// browser/ and console/.
func (r *Recorder) StepEvidence(step string) engine.EvidenceSink {
	return &evidenceSink{r: r, step: step}
}

type evidenceSink struct {
	r    *Recorder
	step string
}

// AddEvidence implements engine.EvidenceSink, and lists the file among
// the step's artifacts.
func (s *evidenceSink) AddEvidence(rel string, data []byte, kind string) (string, error) {
	recPath, err := s.r.addEvidence(rel, kind, s.step, func(w io.Writer, redact func(string) string) error {
		if redact != nil {
			data = []byte(redact(string(data)))
		}
		_, err := w.Write(data)
		return err
	})
	if err != nil {
		return "", err
	}
	s.r.mu.Lock()
	s.r.stepFiles[s.step] = append(s.r.stepFiles[s.step], recPath)
	s.r.mu.Unlock()
	return recPath, nil
}

// AddRunEvidence stores the evidence of the run rather than of a step,
// such as a browser trace, from src at rel, and returns the path written.
func (r *Recorder) AddRunEvidence(rel string, src io.Reader, kind string) (string, error) {
	return r.addEvidence(rel, kind, "", func(w io.Writer, redact func(string) string) error {
		if redact == nil {
			_, err := io.Copy(w, src)
			return err
		}
		data, err := io.ReadAll(src)
		if err != nil {
			return err
		}
		_, err = io.WriteString(w, redact(string(data)))
		return err
	})
}

// addEvidence writes evidence of kind at rel, or, when rel is taken, at
// rel numbered: <name>-2.<ext> and on.
func (r *Recorder) addEvidence(rel, kind, step string, write func(io.Writer, func(string) string) error) (string, error) {
	k, ok := evidenceKinds[kind]
	if !ok {
		return "", fmt.Errorf("unknown kind of evidence %q", kind)
	}
	clean, err := artifacts.CleanRel(rel)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(clean, k.dir+"/") {
		return "", fmt.Errorf("%s evidence belongs under %s/, not at %s", kind, k.dir, clean)
	}
	if named := r.opts.Redactor.String(clean); named != clean {
		clean = named
		r.warnf("warning: evidence had a secret in its name; it is stored as %s", clean)
	}
	var redact func(string) string
	sensitivity := SensitivityUnredacted
	if k.redact {
		redact, sensitivity = r.opts.Redactor.String, SensitivityRedacted
	}
	ext := path.Ext(clean)
	base := strings.TrimSuffix(clean, ext)
	for n := 1; ; n++ {
		recPath := clean
		if n > 1 {
			recPath = fmt.Sprintf("%s-%d%s", base, n, ext)
		}
		dest := filepath.Join(r.dir, filepath.FromSlash(recPath))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return "", fmt.Errorf("creating %s: %w", filepath.Dir(dest), err)
		}
		f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("storing %s: %w", recPath, err)
		}
		if err := errors.Join(write(f, redact), f.Close()); err != nil {
			_ = os.Remove(dest) // a partial file is worse than none; the write error is reported
			return "", fmt.Errorf("storing %s: %w", recPath, err)
		}
		r.mu.Lock()
		r.files[recPath] = fileInfo{kind: k.kind, source: SourceDART, step: step, sensitivity: sensitivity, mediaType: k.mediaType}
		r.mu.Unlock()
		return recPath, nil
	}
}
