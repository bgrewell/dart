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
	KindRecord     artifacts.Kind = "record"
	KindDefinition artifacts.Kind = "definition"
	KindScript     artifacts.Kind = "script"
	KindLog        artifacts.Kind = "log"
	// KindAPI is an HTTP exchange's evidence under api/.
	KindAPI    artifacts.Kind   = "api"
	SourceDART artifacts.Source = "dart"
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
	ManifestVersion int `json:"manifest_version"`
	// Kind is procedure for a procedure's run, suite for a suite's.
	Kind       string     `json:"kind"`
	RunID      string     `json:"run_id"`
	Procedure  string     `json:"procedure,omitempty"`
	Suite      string     `json:"suite,omitempty"`
	Started    time.Time  `json:"started"`
	Ended      time.Time  `json:"ended"`
	Status     string     `json:"status"`
	Outcome    string     `json:"outcome,omitempty"`
	Completion Completion `json:"completion"`
	// ResumedFrom is the run a resumed run went on from, and its
	// checkpoint; omitted for a run from the start.
	ResumedFrom *engine.ResumedFrom `json:"resumed_from,omitempty"`
	DART        Build               `json:"dart"`
	Host        Host                `json:"host"`
	Definitions []Definition        `json:"definitions"`
	Inputs      map[string]any      `json:"inputs"`
	EnvValues   map[string]any      `json:"env_values"`
	// Secrets names the secrets the run used, never their values.
	Secrets []string `json:"secrets"`
	// Environment is the environment the run executed against; nil when
	// it had none.
	Environment *ManifestEnvironment `json:"environment,omitempty"`
	// Sessions are the sessions a procedure's run opened; omitted when
	// it opened none.
	Sessions []ManifestSession `json:"sessions,omitempty"`
	// Drivers are the interaction drivers the run started, such as the
	// browser helper, with their versions; omitted when it started none.
	Drivers []ManifestDriver `json:"drivers,omitempty"`
	// Cases are a suite's cases, each with its own run record under
	// cases/; files lists only the suite's own files.
	Cases []ManifestCase `json:"cases,omitempty"`
	Files []File         `json:"files"`
}

// ManifestEnvironment is the environment a run executed against: its
// file, copied into definitions/, the nodes it defines and how cleanup
// was done.
type ManifestEnvironment struct {
	ID string `json:"id"`
	// Path is where its file is under definitions/.
	Path        string         `json:"path"`
	SHA256      string         `json:"sha256"`
	Git         *Git           `json:"git,omitempty"`
	Nodes       []ManifestNode `json:"nodes"`
	CleanupMode string         `json:"cleanup_mode"`
}

// ManifestSession is a session a run opened.
type ManifestSession struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// ManifestDriver is a driver a run started: for the browser, Playwright,
// with the Node it ran on, the helper protocol, the digest of DART's
// helper and the browsers its sessions ran in.
type ManifestDriver struct {
	Name     string           `json:"name"`
	Version  string           `json:"version"`
	Package  string           `json:"package,omitempty"`
	Runtime  string           `json:"runtime,omitempty"`
	Protocol int              `json:"protocol,omitempty"`
	Helper   string           `json:"helper_sha256,omitempty"`
	Browsers []ManifestEngine `json:"browsers,omitempty"`
	// Source says where the driver came from: env (DART_PLAYWRIGHT_DIR
	// or DART_BROWSER_DIR), managed (the directory dart browser install
	// fills by default) or node-resolution.
	Source string `json:"source,omitempty"`
}

// ManifestEngine is a browser engine and its version.
type ManifestEngine struct {
	Engine  string `json:"engine"`
	Version string `json:"version"`
}

// ManifestNode is a node of an environment.
type ManifestNode struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// EnvironmentFile is the record's description of its environment: the
// nodes, their types and their facts.
const EnvironmentFile = "environment.json"

// WriteEnvironment writes environment.json from v, redacted.
func (r *Recorder) WriteEnvironment(v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = []byte(r.opts.Redactor.String(string(data)) + "\n")
	return r.writeRecordFile(EnvironmentFile, data, fileInfo{kind: KindRecord, source: SourceDART, mediaType: "application/json"})
}

// The kinds of run record.
const (
	RecordProcedure = "procedure"
	RecordSuite     = "suite"
)

// CasesDir holds a suite run's case records, one directory per case.
const CasesDir = "cases"

// ManifestCase is a case of a suite run.
type ManifestCase struct {
	ID              string `json:"id"`
	Procedure       string `json:"procedure"`
	ExpectedOutcome string `json:"expected_outcome"`
	Outcome         string `json:"outcome,omitempty"`
	Status          string `json:"status,omitempty"`
	Verdict         string `json:"verdict"`
	// RunDir is the case's record, relative to the suite's; empty for a
	// case that did not run.
	RunDir string `json:"run_dir,omitempty"`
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

// AddScript copies a script a procedure runs into definitions/, beside
// the procedure's copy: rel is its path relative to the procedure's
// directory, as the definition names it, and hostPath where it is on
// this host. It is listed with kind script and its own hash and git details.
// The copy is redacted like a definition.
func (r *Recorder) AddScript(procedurePath, rel, hostPath string) error {
	data, err := os.ReadFile(hostPath)
	if err != nil {
		return fmt.Errorf("copying script %s: %w", rel, err)
	}
	sum := sha256.Sum256(data)
	def := Definition{ID: rel, Kind: string(KindScript), SHA256: hex.EncodeToString(sum[:]), Git: r.opts.Git(hostPath)}
	def.Path = path.Join(path.Dir(recordPath(procedurePath, r.opts.Git(procedurePath))), filepath.ToSlash(filepath.Clean(rel)))
	r.mu.Lock()
	for _, d := range r.definitions {
		if d.Path == def.Path {
			r.mu.Unlock()
			return nil
		}
	}
	r.mu.Unlock()
	copied := []byte(r.opts.Redactor.String(string(data)))
	if err := r.writeRecordFile(DefinitionsDir+"/"+def.Path, copied, fileInfo{kind: KindScript, source: SourceDART, mediaType: "text/plain"}); err != nil {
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
	// Environment is the run's environment, whose file must have been
	// added with AddDefinition; nil when it has none.
	Environment *EnvironmentMeta
	// Drivers are the drivers the run started.
	Drivers []ManifestDriver
}

// EnvironmentMeta is what the manifest says of a run's environment
// beside its file.
type EnvironmentMeta struct {
	ID          string
	Nodes       []ManifestNode
	CleanupMode string
}

// Finish ends the record: it closes the event stream and writes
// results.json, junit.xml and, last, manifest.json, each atomically. It
// sets res.RunDir. It writes everything it can and returns every
// problem, including a failure to write an event earlier; it does
// nothing the second time.
func (r *Recorder) Finish(res *engine.RunResult, completion Completion, meta Meta) error {
	if !r.finishing() {
		return nil
	}
	res.RunDir = r.dir
	errs := []error{r.closeEvents()}
	errs = append(errs, r.writeResults(res, func() ([]byte, error) { return RenderJUnit(res) }))
	m := r.baseManifest(completion, meta)
	m.Kind, m.RunID, m.Procedure = RecordProcedure, res.RunID, res.Procedure
	m.Started, m.Ended, m.Status, m.Outcome = res.Started.UTC(), res.Ended.UTC(), string(res.Status), res.Outcome
	m.ResumedFrom = res.ResumedFrom
	for _, s := range res.Sessions {
		m.Sessions = append(m.Sessions, ManifestSession{Name: s.Name, Kind: s.Kind})
	}
	m.Drivers = meta.Drivers
	errs = append(errs, r.writeManifest(m, ""))
	return errors.Join(errs...)
}

// FinishSuite ends a suite run's record as Finish ends a procedure's:
// results.json holds the suite's result, junit.xml a testcase per case,
// and manifest.json lists the cases, whose records are under cases/,
// and the suite's own files. It sets res.RunDir.
func (r *Recorder) FinishSuite(res *engine.SuiteResult, completion Completion, meta Meta) error {
	if !r.finishing() {
		return nil
	}
	res.RunDir = r.dir
	errs := []error{r.closeEvents()}
	errs = append(errs, r.writeResults(res, func() ([]byte, error) { return RenderSuiteJUnit(res) }))
	m := r.baseManifest(completion, meta)
	m.Kind, m.RunID, m.Suite = RecordSuite, res.RunID, res.Suite
	m.ResumedFrom = res.ResumedFrom
	m.Started, m.Ended, m.Status = res.Started.UTC(), res.Ended.UTC(), string(res.Status)
	m.Cases = []ManifestCase{}
	for _, c := range res.Cases {
		mc := ManifestCase{ID: c.ID, Procedure: c.Procedure, ExpectedOutcome: c.ExpectedOutcome, Outcome: c.Outcome, Status: string(c.Status), Verdict: c.Verdict}
		if c.RunDir != "" {
			if rel, err := filepath.Rel(r.dir, c.RunDir); err == nil {
				mc.RunDir = filepath.ToSlash(rel)
			}
		}
		m.Cases = append(m.Cases, mc)
	}
	errs = append(errs, r.writeManifest(m, CasesDir))
	return errors.Join(errs...)
}

// finishing marks the record finished, and reports whether it was not
// already.
func (r *Recorder) finishing() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished {
		return false
	}
	r.finished = true
	return true
}

// closeEvents closes the event stream, returning any failure to write it.
func (r *Recorder) closeEvents() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	errs := []error{r.eventErr}
	if r.events != nil {
		errs = append(errs, r.events.Close())
		r.events = nil
	}
	return errors.Join(errs...)
}

// writeResults writes results.json and junit.xml.
func (r *Recorder) writeResults(res any, junit func() ([]byte, error)) error {
	var errs []error
	if data, err := json.MarshalIndent(res, "", "  "); err != nil {
		errs = append(errs, err)
	} else {
		errs = append(errs, r.writeRecordFile(ResultsFile, append(data, '\n'), fileInfo{kind: KindRecord, source: SourceDART, mediaType: "application/json"}))
	}
	if data, err := junit(); err != nil {
		errs = append(errs, err)
	} else {
		errs = append(errs, r.writeRecordFile(JUnitFile, data, fileInfo{kind: KindRecord, source: SourceDART, mediaType: "application/xml"}))
	}
	return errors.Join(errs...)
}

// writeManifest lists the record's files, except those under skip, into
// m and writes it.
func (r *Recorder) writeManifest(m *Manifest, skip string) error {
	files, err := r.listFiles(skip)
	m.Files = files
	data, mErr := json.MarshalIndent(m, "", "  ")
	if mErr != nil {
		return errors.Join(err, mErr)
	}
	_, wErr := artifacts.WriteFileAtomic(filepath.Join(r.dir, artifacts.ManifestFile), append(data, '\n'))
	return errors.Join(err, wErr)
}

// baseManifest is the manifest's run-independent part.
func (r *Recorder) baseManifest(completion Completion, meta Meta) *Manifest {
	red := r.opts.Redactor
	m := &Manifest{
		ManifestVersion: ManifestVersion,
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
	r.mu.Unlock()
	if e := meta.Environment; e != nil {
		m.Environment = &ManifestEnvironment{ID: e.ID, Nodes: append([]ManifestNode{}, e.Nodes...), CleanupMode: e.CleanupMode}
		for _, d := range m.Definitions {
			if d.Kind == "environment" && d.ID == e.ID {
				m.Environment.Path, m.Environment.SHA256, m.Environment.Git = d.Path, d.SHA256, d.Git
			}
		}
	}
	return m
}

// listFiles lists the files in the record's directory, but for the manifest,
// temporary files and the directory skip, if given.
func (r *Recorder) listFiles(skip string) ([]File, error) {
	r.mu.Lock()
	known := make(map[string]fileInfo, len(r.files))
	for k, v := range r.files {
		known[k] = v
	}
	r.mu.Unlock()
	files := []File{}
	err := filepath.WalkDir(r.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(r.dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() && skip != "" && rel == skip {
			return filepath.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil
		}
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
		files = append(files, f)
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	if err != nil {
		err = fmt.Errorf("listing the run directory: %w", err)
	}
	return files, err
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
