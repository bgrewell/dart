package runrecord

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/procedure"
)

// ManifestVersion is the version of the run record's manifest. Legacy
// suites write version 1, which is unchanged.
const ManifestVersion = 2

// The kinds and source of the record's own files, beside the artifacts
// package's kinds for captured files.
const (
	KindRecord     artifacts.Kind   = "record"
	KindDefinition artifacts.Kind   = "definition"
	SourceDART     artifacts.Source = "dart"
)

// Completion says whether a run ended on its own.
type Completion string

// The completion values.
const (
	// Completed is a run that ran until it ended, passed or not.
	Completed Completion = "completed"
	// Canceled is a run stopped by the user, such as with Ctrl-C.
	Canceled Completion = "canceled"
	// Interrupted is a run stopped by an internal error.
	Interrupted Completion = "interrupted"
	// Refused is a run that pre-flight stopped before any step ran.
	Refused Completion = "refused"
)

// Build identifies the DART binary.
type Build struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildDate string `json:"build_date"`
	// Dirty is set when the build says whether its source tree had
	// uncommitted changes, and nil when it does not say.
	Dirty *bool `json:"dirty,omitempty"`
}

// Host is the machine DART ran on.
type Host struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

// Definition is a definition file the run loaded, copied into
// definitions/ at Path.
type Definition struct {
	// Path is the file's path in the repository, or relative to the
	// working directory, '/'-separated.
	Path string `json:"path"`
	ID   string `json:"id"`
	Kind string `json:"kind"`
	// SHA256 is the original file's hash.
	SHA256 string `json:"sha256"`
	Git    *Git   `json:"git,omitempty"`
}

// File is a file of the run record: the version 1 manifest's file, with
// its media type, the step that produced it, and whether it may hold
// secrets.
type File struct {
	artifacts.File
	MediaType   string `json:"media_type"`
	Step        string `json:"step,omitempty"`
	Sensitivity string `json:"sensitivity,omitempty"`
}

// Manifest is the run record's manifest.json.
type Manifest struct {
	ManifestVersion int            `json:"manifest_version"`
	RunID           string         `json:"run_id"`
	Procedure       string         `json:"procedure"`
	Started         time.Time      `json:"started"`
	Ended           time.Time      `json:"ended"`
	Status          string         `json:"status"`
	Outcome         string         `json:"outcome,omitempty"`
	Completion      Completion     `json:"completion"`
	DART            Build          `json:"dart"`
	Host            Host           `json:"host"`
	Definitions     []Definition   `json:"definitions"`
	Inputs          map[string]any `json:"inputs"`
	EnvValues       map[string]any `json:"env_values"`
	// Secrets names the secrets the run used, never their values.
	Secrets []string `json:"secrets"`
	Files   []File   `json:"files"`
}

// AddDefinition copies a definition file into definitions/, redacted as
// every file of the record is, and records its provenance.
func (r *Recorder) AddDefinition(doc *procedure.Document) error {
	data, err := os.ReadFile(doc.Path)
	if err != nil {
		return fmt.Errorf("copying definition %s: %w", doc.Path, err)
	}
	sum := sha256.Sum256(data)
	def := Definition{ID: doc.ID(), Kind: string(doc.Kind), SHA256: hex.EncodeToString(sum[:]), Git: r.opts.Git(doc.Path)}
	def.Path = recordPath(doc.Path, def.Git)
	r.mu.Lock()
	for _, d := range r.definitions {
		if d.Path == def.Path {
			r.mu.Unlock()
			return nil
		}
	}
	r.mu.Unlock()
	name := DefinitionsDir + "/" + def.Path
	copied := []byte(r.opts.Redactor.String(string(data)))
	if err := r.writeRecordFile(name, copied, fileInfo{kind: KindDefinition, source: SourceDART, mediaType: "application/yaml"}); err != nil {
		return err
	}
	r.mu.Lock()
	r.definitions = append(r.definitions, def)
	r.mu.Unlock()
	return nil
}

// recordPath is where a definition goes under definitions/: its path in
// its repository, else its path relative to the working directory, else
// its base name.
func recordPath(p string, g *Git) string {
	if g != nil {
		return g.Path
	}
	if !filepath.IsAbs(p) {
		clean := filepath.ToSlash(filepath.Clean(p))
		if clean != ".." && !strings.HasPrefix(clean, "../") {
			return clean
		}
	}
	return filepath.Base(p)
}

// Meta is what the manifest records about the run's setting.
type Meta struct {
	Build Build
	// Inputs are the run's inputs, already redacted.
	Inputs map[string]any
	// SecretInputs name the inputs of type secret, shown as ***.
	SecretInputs []string
	EnvValues    map[string]string
	Secrets      []string
}

// Finish ends the record: it closes the event stream and writes
// results.json, junit.xml and, last, manifest.json, each atomically. It
// sets res.RunDir. It writes everything it can and returns every
// problem, including a failure to write an event earlier; it does
// nothing the second time.
func (r *Recorder) Finish(res *engine.RunResult, completion Completion, meta Meta) error {
	r.mu.Lock()
	if r.finished {
		r.mu.Unlock()
		return nil
	}
	r.finished = true
	errs := []error{r.eventErr}
	if r.events != nil {
		errs = append(errs, r.events.Close())
		r.events = nil
	}
	r.mu.Unlock()

	res.RunDir = r.dir
	if data, err := json.MarshalIndent(res, "", "  "); err != nil {
		errs = append(errs, err)
	} else {
		errs = append(errs, r.writeRecordFile(ResultsFile, append(data, '\n'), fileInfo{kind: KindRecord, source: SourceDART, mediaType: "application/json"}))
	}
	if data, err := RenderJUnit(res); err != nil {
		errs = append(errs, err)
	} else {
		errs = append(errs, r.writeRecordFile(JUnitFile, data, fileInfo{kind: KindRecord, source: SourceDART, mediaType: "application/xml"}))
	}
	m, err := r.manifest(res, completion, meta)
	errs = append(errs, err)
	if data, err := json.MarshalIndent(m, "", "  "); err != nil {
		errs = append(errs, err)
	} else if _, err := artifacts.WriteFileAtomic(filepath.Join(r.dir, artifacts.ManifestFile), append(data, '\n')); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// manifest builds the manifest from the result and the files on disk.
func (r *Recorder) manifest(res *engine.RunResult, completion Completion, meta Meta) (*Manifest, error) {
	red := r.opts.Redactor
	m := &Manifest{
		ManifestVersion: ManifestVersion,
		RunID:           res.RunID,
		Procedure:       res.Procedure,
		Started:         res.Started.UTC(),
		Ended:           res.Ended.UTC(),
		Status:          string(res.Status),
		Outcome:         res.Outcome,
		Completion:      completion,
		DART:            meta.Build,
		Host:            Host{OS: runtime.GOOS, Arch: runtime.GOARCH},
		Inputs:          map[string]any{},
		EnvValues:       map[string]any{},
		Secrets:         append([]string{}, meta.Secrets...),
		Files:           []File{},
	}
	for k, v := range meta.Inputs {
		m.Inputs[k] = red.Value(v)
	}
	for _, k := range meta.SecretInputs {
		if _, ok := m.Inputs[k]; ok {
			m.Inputs[k] = engine.RedactedMarker
		}
	}
	for k, v := range meta.EnvValues {
		m.EnvValues[k] = red.String(v)
	}
	r.mu.Lock()
	m.Definitions = append([]Definition{}, r.definitions...)
	known := make(map[string]fileInfo, len(r.files))
	for k, v := range r.files {
		known[k] = v
	}
	r.mu.Unlock()

	err := filepath.WalkDir(r.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(r.dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == artifacts.ManifestFile || strings.HasPrefix(path.Base(rel), ".") {
			return nil
		}
		sum, size, err := hashFile(p)
		if err != nil {
			return err
		}
		info, ok := known[rel]
		if !ok {
			info = fileInfo{kind: artifacts.KindFile, source: SourceDART}
		}
		f := File{
			File:        artifacts.File{Path: rel, Kind: info.kind, Source: info.source, SHA256: sum, Size: size},
			MediaType:   info.mediaType,
			Step:        info.step,
			Sensitivity: info.sensitivity,
		}
		if f.MediaType == "" {
			f.MediaType = mediaType(rel, nil)
		}
		m.Files = append(m.Files, f)
		return nil
	})
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })
	if err != nil {
		err = fmt.Errorf("listing the run directory: %w", err)
	}
	return m, err
}

func hashFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }() // read-only; a close error changes nothing
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// mediaType guesses a file's media type from its extension, then from
// its content when there is some.
func mediaType(name string, data []byte) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".yaml", ".yml":
		return "application/yaml"
	case ".jsonl":
		return "application/x-ndjson"
	}
	if t := mime.TypeByExtension(path.Ext(name)); t != "" {
		return t
	}
	if data != nil {
		return http.DetectContentType(data)
	}
	return "application/octet-stream"
}
