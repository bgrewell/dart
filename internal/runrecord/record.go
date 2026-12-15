// Package runrecord writes a procedure run's record: a self-contained
// directory holding the run's events, results, JUnit report, manifest,
// copies of the definitions it ran, and the files its steps captured.
// Everything written passes through the run's redactor.
package runrecord

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/engine"
)

// The files and directories of a run record.
const (
	EventsFile     = "events.jsonl"
	ResultsFile    = "results.json"
	JUnitFile      = "junit.xml"
	DefinitionsDir = "definitions"
	FilesDir       = "files"
)

// EventSchemaVersion is the version of the events.jsonl line format.
const EventSchemaVersion = 1

// maxCaptured is the largest captured file the record takes: text files
// are read whole to be redacted.
const maxCaptured = 256 << 20

// Sensitivity values for captured files.
const (
	// SensitivityRedacted is a text file whose secrets were replaced.
	SensitivityRedacted = "redacted"
	// SensitivityUnredactedBinary is a binary file, which could not be
	// redacted and may hold secrets.
	SensitivityUnredactedBinary = "unredacted-binary"
)

// Options configure a Recorder.
type Options struct {
	RunID     string
	Procedure string
	// Redactor removes the run's secrets from everything written.
	Redactor *engine.Redactor
	// Now supplies timestamps; nil means time.Now.
	Now func() time.Time
	// Warn receives warnings, such as for a binary file that could not be
	// redacted; nil discards them.
	Warn io.Writer
	// Git reads a definition file's git provenance; nil means ReadGit.
	Git func(path string) *Git
}

// fileInfo is what the recorder knows about a file it wrote, beyond
// what the directory says.
type fileInfo struct {
	kind        artifacts.Kind
	source      artifacts.Source
	step        string
	sensitivity string
	mediaType   string
}

// Recorder writes one run's record. It is safe for concurrent use.
type Recorder struct {
	dir  string
	opts Options

	mu          sync.Mutex
	events      *os.File
	seq         int
	eventErr    error
	files       map[string]fileInfo
	stepFiles   map[string][]string
	definitions []Definition
	finished    bool
}

// New creates the run directory dir, which must not exist or be empty,
// and starts its event stream.
func New(dir string, opts Options) (*Recorder, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Warn == nil {
		opts.Warn = io.Discard
	}
	if opts.Git == nil {
		opts.Git = ReadGit
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("cannot create the run directory: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("cannot read the run directory: %w", err)
	}
	if len(entries) > 0 {
		return nil, fmt.Errorf("the run directory %s already holds files; give an empty or new one", dir)
	}
	events, err := os.OpenFile(filepath.Join(dir, EventsFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("cannot create the event stream: %w", err)
	}
	return &Recorder{
		dir:       dir,
		opts:      opts,
		events:    events,
		files:     map[string]fileInfo{EventsFile: {kind: KindRecord, source: SourceDART, mediaType: "application/x-ndjson"}},
		stepFiles: map[string][]string{},
	}, nil
}

// Dir returns the run directory.
func (r *Recorder) Dir() string {
	return r.dir
}

// eventLine is one line of events.jsonl.
type eventLine struct {
	SchemaVersion int             `json:"schema_version"`
	RunID         string          `json:"run_id"`
	Seq           int             `json:"seq"`
	Time          string          `json:"time"`
	Type          string          `json:"type"`
	Procedure     string          `json:"procedure"`
	Step          string          `json:"step,omitempty"`
	Action        string          `json:"action,omitempty"`
	Assertion     string          `json:"assertion,omitempty"`
	Index         *int            `json:"index,omitempty"`
	Implicit      bool            `json:"implicit,omitempty"`
	Status        string          `json:"status,omitempty"`
	DurationMS    *int64          `json:"duration_ms,omitempty"`
	Message       string          `json:"message,omitempty"`
	Output        string          `json:"output,omitempty"`
	Value         json.RawMessage `json:"value,omitempty"`
	Artifacts     []string        `json:"artifacts"`
}

// Event appends ev to events.jsonl, as one line written straight to the
// file. A failed write is kept and reported by Finish; the run goes on.
func (r *Recorder) Event(ev engine.Event) {
	red := r.opts.Redactor
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.events == nil {
		return
	}
	r.seq++
	line := eventLine{
		SchemaVersion: EventSchemaVersion,
		RunID:         r.opts.RunID,
		Seq:           r.seq,
		Time:          r.opts.Now().UTC().Format(time.RFC3339Nano),
		Type:          string(ev.Type),
		Procedure:     r.opts.Procedure,
		Step:          ev.Step,
		Action:        ev.Action,
		Assertion:     ev.Assertion,
		Index:         ev.Index,
		Implicit:      ev.Implicit,
		Status:        ev.Status,
		DurationMS:    ev.DurationMS,
		Message:       red.String(ev.Message),
		Output:        ev.Output,
		Artifacts:     []string{},
	}
	if ev.HasValue {
		if data, err := marshal(red.Value(ev.Value)); err == nil {
			line.Value = bytes.TrimSpace(data)
		}
	}
	if ev.Type == engine.EventActionCompleted || ev.Type == engine.EventStepFinished {
		line.Artifacts = append(line.Artifacts, r.stepFiles[ev.Step]...)
	}
	data, err := marshal(line)
	if err == nil {
		_, err = r.events.Write(data)
	}
	if err != nil && r.eventErr == nil {
		r.eventErr = fmt.Errorf("writing %s: %w", EventsFile, err)
	}
}

// marshal encodes v as one line of JSON, leaving <, > and & as they are.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// StepFiles returns where step stores its files: files/<step id>/.
func (r *Recorder) StepFiles(step string) engine.FileSink {
	return &stepSink{r: r, step: step}
}

type stepSink struct {
	r    *Recorder
	step string
}

// AddFile stores a captured file as files/<step>/<rel>. Text is
// redacted as it is stored; a binary file cannot be, so it is stored as
// it is, marked in the manifest, and warned about when the run has
// secrets.
func (s *stepSink) AddFile(rel string, src io.Reader) (string, error) {
	clean, err := artifacts.CleanRel(rel)
	if err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(src, maxCaptured+1))
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", rel, err)
	}
	if len(data) > maxCaptured {
		return "", fmt.Errorf("%s is larger than %d MiB, the most a run record takes", rel, maxCaptured>>20)
	}
	sensitivity := SensitivityUnredactedBinary
	if isText(data) {
		data = []byte(s.r.opts.Redactor.String(string(data)))
		sensitivity = SensitivityRedacted
	}
	recPath := FilesDir + "/" + s.step + "/" + clean
	dest := filepath.Join(s.r.dir, filepath.FromSlash(recPath))
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", fmt.Errorf("creating %s: %w", filepath.Dir(dest), err)
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("%w: %s", artifacts.ErrExists, recPath)
		}
		return "", err
	}
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		_ = os.Remove(dest) // a partial file is worse than none; the write error is reported
		return "", fmt.Errorf("writing %s: %w", recPath, err)
	}
	s.r.mu.Lock()
	s.r.files[recPath] = fileInfo{kind: artifacts.KindFile, source: artifacts.SourceExecute, step: s.step, sensitivity: sensitivity, mediaType: mediaType(recPath, data)}
	s.r.stepFiles[s.step] = append(s.r.stepFiles[s.step], recPath)
	s.r.mu.Unlock()
	if sensitivity == SensitivityUnredactedBinary && s.r.opts.Redactor.Len() > 0 {
		_, _ = fmt.Fprintf(s.r.opts.Warn, "warning: %s is binary, so any secrets in it were not redacted\n", recPath) // best effort: a warning has nowhere else to go
	}
	return dest, nil
}

// isText reports whether data is UTF-8 text without NUL bytes, which
// redaction can safely rewrite.
func isText(data []byte) bool {
	return utf8.Valid(data) && !bytes.ContainsRune(data, 0)
}

// writeRecordFile writes one of the record's own files atomically.
func (r *Recorder) writeRecordFile(name string, data []byte, info fileInfo) error {
	if _, err := artifacts.WriteFileAtomic(filepath.Join(r.dir, filepath.FromSlash(name)), data); err != nil {
		return err
	}
	r.mu.Lock()
	r.files[name] = info
	r.mu.Unlock()
	return nil
}
