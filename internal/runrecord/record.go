// Package runrecord writes a procedure run's record: a self-contained
// directory holding the run's events, results, JUnit report, manifest,
// copies of the definitions it ran, and the files its steps captured.
// Everything written passes through the run's redactor.
package runrecord

import (
	"bufio"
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
	LogsDir        = "logs"
	APIDir         = "api"
)

// ErrNotEmpty is returned by New for a run directory that already holds
// files.
var ErrNotEmpty = errors.New("refusing to reuse a run directory")

// EventSchemaVersion is the version of the events.jsonl line format.
const EventSchemaVersion = 1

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
	RunID string
	// Procedure is the procedure a run runs; Suite, instead, the suite
	// a suite run runs.
	Procedure string
	Suite     string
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

	mu        sync.Mutex
	events    *os.File
	seq       int
	eventErr  error
	files     map[string]fileInfo
	stepFiles map[string][]string
	// apiCount counts each step's API exchanges, which name their files
	apiCount    map[string]int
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
		return nil, fmt.Errorf("%w: artifacts dir %s is not empty", ErrNotEmpty, dir)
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
		apiCount:  map[string]int{},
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
	Procedure     string          `json:"procedure,omitempty"`
	Suite         string          `json:"suite,omitempty"`
	Case          string          `json:"case,omitempty"`
	Step          string          `json:"step,omitempty"`
	Action        string          `json:"action,omitempty"`
	Assertion     string          `json:"assertion,omitempty"`
	Index         *int            `json:"index,omitempty"`
	Implicit      bool            `json:"implicit,omitempty"`
	Status        string          `json:"status,omitempty"`
	DurationMS    *int64          `json:"duration_ms,omitempty"`
	Message       string          `json:"message,omitempty"`
	Output        string          `json:"output,omitempty"`
	Outcome       string          `json:"outcome,omitempty"`
	Value         json.RawMessage `json:"value,omitempty"`
	Attempt       int             `json:"attempt,omitempty"`
	Session       string          `json:"session,omitempty"`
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
		Suite:         r.opts.Suite,
		Case:          ev.Case,
		Step:          ev.Step,
		Action:        ev.Action,
		Assertion:     ev.Assertion,
		Index:         ev.Index,
		Implicit:      ev.Implicit,
		Status:        ev.Status,
		DurationMS:    ev.DurationMS,
		Message:       red.String(ev.Message),
		Output:        ev.Output,
		Outcome:       ev.Outcome,
		Attempt:       ev.Attempt,
		Session:       ev.Session,
		Artifacts:     []string{},
	}
	if ev.Procedure != "" {
		line.Procedure = ev.Procedure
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

// StepLogs returns where step stores its logs: logs/<step id>.<name>.log.
func (r *Recorder) StepLogs(step string) engine.LogSink {
	return &logSink{r: r, step: step}
}

// AddRunLog stores data, redacted, as logs/<name>.log: a log of the run
// rather than of a step, such as the browser helper's.
func (r *Recorder) AddRunLog(name string, data []byte) (string, error) {
	recPath := LogsDir + "/" + name + ".log"
	if err := r.writeRecordFile(recPath, []byte(r.opts.Redactor.String(string(data))), fileInfo{kind: KindLog, source: SourceDART, sensitivity: SensitivityRedacted, mediaType: "text/plain"}); err != nil {
		return "", fmt.Errorf("storing %s: %w", recPath, err)
	}
	return recPath, nil
}

// StepAPI returns where step stores its HTTP exchanges:
// api/<step id>.json, then api/<step id>-2.json and on for each further
// exchange of the step.
func (r *Recorder) StepAPI(step string) engine.APISink {
	return &apiSink{r: r, step: step}
}

type apiSink struct {
	r    *Recorder
	step string
}

// AddAPIExchange stores an exchange as JSON, its secrets redacted, and
// lists it among the step's artifacts. Its headers come masked.
func (s *apiSink) AddAPIExchange(ex *engine.APIExchange) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(ex); err != nil {
		return "", err
	}
	data := b.Bytes()
	s.r.mu.Lock()
	s.r.apiCount[s.step]++
	n := s.r.apiCount[s.step]
	s.r.mu.Unlock()
	name := s.step
	if n > 1 {
		name = fmt.Sprintf("%s-%d", s.step, n)
	}
	recPath := APIDir + "/" + name + ".json"
	data = []byte(s.r.opts.Redactor.String(string(data)))
	if err := s.r.writeRecordFile(recPath, data, fileInfo{kind: KindAPI, source: SourceDART, step: s.step, sensitivity: SensitivityRedacted, mediaType: "application/json"}); err != nil {
		return "", fmt.Errorf("storing %s: %w", recPath, err)
	}
	s.r.mu.Lock()
	s.r.stepFiles[s.step] = append(s.r.stepFiles[s.step], recPath)
	s.r.mu.Unlock()
	return recPath, nil
}

type logSink struct {
	r    *Recorder
	step string
}

// AddLog stores a step's log as logs/<step>.<name>.log, redacted, and
// lists it among the step's artifacts.
func (s *logSink) AddLog(name string, src io.Reader) (string, error) {
	data, err := io.ReadAll(src)
	if err != nil {
		return "", err
	}
	recPath := LogsDir + "/" + s.step + "." + name + ".log"
	if err := s.r.writeRecordFile(recPath, []byte(s.r.opts.Redactor.String(string(data))), fileInfo{kind: KindLog, source: SourceDART, step: s.step, sensitivity: SensitivityRedacted, mediaType: "text/plain"}); err != nil {
		return "", fmt.Errorf("storing %s: %w", recPath, err)
	}
	s.r.mu.Lock()
	s.r.stepFiles[s.step] = append(s.r.stepFiles[s.step], recPath)
	s.r.mu.Unlock()
	return recPath, nil
}

type stepSink struct {
	r    *Recorder
	step string
}

// AddFile stores a captured file as files/<step>/<rel>. A secret in the
// name is replaced as anywhere else, with a warning. Text is redacted as
// it is stored, which reads it whole; a binary file cannot be redacted,
// so it is copied as it is, whatever its size, marked in the manifest,
// and warned about when the run has secrets.
func (s *stepSink) AddFile(rel string, src io.Reader) (string, error) {
	red := s.r.opts.Redactor
	clean, err := artifacts.CleanRel(rel)
	if err != nil {
		return "", err
	}
	if named := red.String(clean); named != clean {
		clean = named
		s.r.warnf("warning: a file captured by step %s had a secret in its name; it is stored as files/%s/%s", s.step, s.step, clean)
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
	sensitivity, head, writeErr := copyRedacted(f, src, red)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		_ = os.Remove(dest) // a partial file is worse than none; the write error is reported
		return "", fmt.Errorf("storing %s: %w", recPath, err)
	}
	s.r.mu.Lock()
	s.r.files[recPath] = fileInfo{kind: artifacts.KindFile, source: artifacts.SourceExecute, step: s.step, sensitivity: sensitivity, mediaType: mediaType(recPath, head)}
	s.r.stepFiles[s.step] = append(s.r.stepFiles[s.step], recPath)
	s.r.mu.Unlock()
	if sensitivity == SensitivityUnredactedBinary && red.Len() > 0 {
		s.r.warnf("warning: %s is binary, so any secrets in it were not redacted", recPath)
	}
	return dest, nil
}

// sniffSize is how much of a captured file decides whether it is text.
const sniffSize = 8 << 10

// copyRedacted copies src to w: redacted when it is text, as it is
// otherwise. It returns the file's sensitivity and its first bytes.
func copyRedacted(w io.Writer, src io.Reader, red *engine.Redactor) (string, []byte, error) {
	br := bufio.NewReaderSize(src, sniffSize)
	head, err := br.Peek(sniffSize)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return "", nil, err
	}
	head = append([]byte(nil), head...)
	if !looksText(head, len(head) < sniffSize) {
		_, err := io.Copy(w, br)
		return SensitivityUnredactedBinary, head, err
	}
	data, err := io.ReadAll(br)
	if err != nil {
		return "", head, err
	}
	if !isText(data) {
		_, err := w.Write(data)
		return SensitivityUnredactedBinary, head, err
	}
	_, err = io.WriteString(w, red.String(string(data)))
	return SensitivityRedacted, head, err
}

// looksText reports whether a file's first bytes are text; a rune cut at
// the end of an incomplete read does not count against it.
func looksText(head []byte, whole bool) bool {
	if bytes.IndexByte(head, 0) >= 0 {
		return false
	}
	if !whole {
		for i := 0; i < utf8.UTFMax && len(head) > 0 && !utf8.Valid(head); i++ {
			head = head[:len(head)-1]
		}
	}
	return utf8.Valid(head)
}

func (r *Recorder) warnf(format string, args ...any) {
	_, _ = fmt.Fprintf(r.opts.Warn, format+"\n", args...) // best effort: a warning has nowhere else to go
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
