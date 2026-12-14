package artifacts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bgrewell/dart/internal/artifactid"
	"github.com/bgrewell/dart/internal/config"
)

// ManifestVersion is the version of the manifest format written by
// WriteManifest. It changes only when a field changes meaning or goes away.
const ManifestVersion = 1

// ManifestFile is the manifest's file name in the artifacts directory.
const ManifestFile = "manifest.json"

// Phase is the part of the run a step or test belongs to.
type Phase string

// The phases, in run order.
const (
	PhaseSetup    Phase = "setup"
	PhaseTest     Phase = "test"
	PhaseTeardown Phase = "teardown"
)

// Status is how a step or test ended.
type Status string

// The statuses an entry can have.
const (
	StatusPassed  Status = "passed"
	StatusFailed  Status = "failed"
	StatusSkipped Status = "skipped"
)

// Kind is what an artifact holds.
type Kind string

// The artifact kinds.
const (
	KindScreenshot Kind = "screenshot"
	KindScreenText Kind = "screen-text"
	KindFile       Kind = "file"
)

// Source is what produced an artifact.
type Source string

// The artifact sources.
const (
	// SourceConsole is a screenshot or screen text a console action took.
	SourceConsole Source = "console"
	// SourceExecute is a file an execute step or test left in
	// DART_ARTIFACTS_DIR or named with its artifacts option.
	SourceExecute Source = "execute"
	// SourceFailure is a screenshot taken because a test failed.
	SourceFailure Source = "failure"
)

// File is one artifact of an entry.
type File struct {
	// Path is relative to the artifacts directory, with '/' separators.
	Path   string `json:"path"`
	Kind   Kind   `json:"kind"`
	Source Source `json:"source"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Doc is an entry's doc block, with its id resolved for the node.
type Doc struct {
	ID      string `json:"id"`
	Title   string `json:"title,omitempty"`
	Caption string `json:"caption,omitempty"`
	Section string `json:"section,omitempty"`
}

// Entry describes one step or test that has a doc block or produced at
// least one artifact.
type Entry struct {
	// Order is the step or test's position in the run, counting every
	// setup step, test and teardown step, so it increases through the
	// manifest and may skip numbers.
	Order      int       `json:"order"`
	Phase      Phase     `json:"phase"`
	Name       string    `json:"name"`
	Node       string    `json:"node"`
	Status     Status    `json:"status"`
	SkipReason string    `json:"skip_reason,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	DurationMS int64     `json:"duration_ms"`
	Doc        *Doc      `json:"doc,omitempty"`
	Artifacts  []File    `json:"artifacts"`

	// dir is the entry's directory name for collected files.
	dir string
}

// Manifest lists a run's entries; it is written as manifest.json.
type Manifest struct {
	ManifestVersion int       `json:"manifest_version"`
	Suite           string    `json:"suite"`
	StartedAt       time.Time `json:"started_at"`
	FinishedAt      time.Time `json:"finished_at"`
	Iteration       int       `json:"iteration"`
	Entries         []Entry   `json:"entries"`
}

// Item identifies the step or test an entry is for.
type Item struct {
	Phase Phase
	Name  string
	Node  string
	// Doc is the step or test's doc block, or nil.
	Doc *config.DocConfig
	// Expanded is set when the step or test was written for several nodes.
	Expanded bool
}

// FailureSaver is implemented by stores that record why an artifact was
// saved. A test saves its failure screenshot through SaveFailure.
type FailureSaver interface {
	SaveFailure(id, ext string, data []byte) (path string, err error)
}

// SaveFailure saves a failure artifact to store, through SaveFailure when
// the store records sources.
func SaveFailure(store Store, id, ext string, data []byte) (string, error) {
	if fs, ok := store.(FailureSaver); ok {
		return fs.SaveFailure(id, ext, data)
	}
	return store.Save(id, ext, data)
}

// Collector takes files an execute step or test produced and stores them
// under the current entry's directory.
type Collector interface {
	// AddFile stores the contents of r as <entry dir>/<rel> and returns the
	// path written. rel uses '/' separators and must stay inside the entry
	// directory.
	AddFile(rel string, r io.Reader) (path string, err error)
}

// Recorder is the run's Store: it saves through an underlying store and
// records each artifact against the step or test running at the time,
// building the manifest. Steps and tests run one at a time, between Begin
// and End. Recorder is safe for concurrent use.
type Recorder struct {
	store     Store
	suite     string
	iteration int
	now       func() time.Time
	started   time.Time

	mu      sync.Mutex
	order   int
	current *Entry
	entries []Entry
	// dirs are the entry directory names given out so far; reserved are
	// the suite's doc ids and the manifest's name, which a generated name
	// never takes
	dirs     map[string]bool
	reserved map[string]bool
}

var (
	_ Store        = (*Recorder)(nil)
	_ FailureSaver = (*Recorder)(nil)
	_ Collector    = (*Recorder)(nil)
)

// NewRecorder returns a Recorder saving through store for a run of suite.
// iteration is the run's iteration, 1 when the suite runs once. now
// supplies timestamps; nil means time.Now.
func NewRecorder(store Store, suite string, iteration int, now func() time.Time) *Recorder {
	if now == nil {
		now = time.Now
	}
	if iteration < 1 {
		iteration = 1
	}
	return &Recorder{store: store, suite: suite, iteration: iteration, now: now, started: now(),
		dirs: map[string]bool{},
		// The manifest sits beside the entry directories
		reserved: map[string]bool{ManifestFile: true}}
}

// Reserve sets aside the suite's doc ids, as resolved for their nodes,
// before anything runs, so an entry without a doc block never takes a
// directory name a later doc id needs.
func (r *Recorder) Reserve(docIDs ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range docIDs {
		r.reserved[id] = true
	}
}

// Dir returns the artifacts directory.
func (r *Recorder) Dir() string {
	return r.store.Dir()
}

// Begin starts the entry for item, which becomes the current entry until
// End. A Begin without an End for the previous item ends it as failed.
func (r *Recorder) Begin(item Item) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.current != nil {
		r.endLocked(StatusFailed, "")
	}
	r.order++
	e := &Entry{
		Order:     r.order,
		Phase:     item.Phase,
		Name:      item.Name,
		Node:      item.Node,
		StartedAt: r.now().UTC(),
		Artifacts: []File{},
	}
	if item.Doc != nil {
		e.Doc = &Doc{
			ID:      config.DocID(item.Doc, item.Node, item.Expanded),
			Title:   item.Doc.Title,
			Caption: item.Doc.Caption,
			Section: item.Doc.Section,
		}
	}
	e.dir = r.entryDirLocked(e, item.Expanded)
	r.current = e
}

// entryDirLocked names the entry's directory. An entry with a doc block
// gets exactly its doc id: ids are unique and checked when the suite loads.
// Any other entry gets a slug of its name with its order (and node, when
// expanded), with "-2", "-3", ... added when that is a reserved name or
// already taken.
func (r *Recorder) entryDirLocked(e *Entry, expanded bool) string {
	if e.Doc != nil {
		r.dirs[e.Doc.ID] = true
		return e.Doc.ID
	}
	slug := artifactid.Slugify(e.Name)
	if slug == "" {
		slug = string(e.Phase)
	}
	base := artifactid.Name(slug+"-"+strconv.Itoa(e.Order), artifactid.Slugify(e.Node), expanded && artifactid.Slugify(e.Node) != "")
	dir := base
	for n := 2; r.dirs[dir] || r.reserved[dir]; n++ {
		dir = base + "-" + strconv.Itoa(n)
	}
	r.dirs[dir] = true
	return dir
}

// End finishes the current entry. It is kept for the manifest when it has
// a doc block or at least one artifact.
func (r *Recorder) End(status Status, skipReason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.endLocked(status, skipReason)
}

func (r *Recorder) endLocked(status Status, skipReason string) {
	e := r.current
	if e == nil {
		return
	}
	r.current = nil
	e.Status = status
	e.SkipReason = skipReason
	e.DurationMS = r.now().UTC().Sub(e.StartedAt).Milliseconds()
	if e.Doc != nil || len(e.Artifacts) > 0 {
		r.entries = append(r.entries, *e)
	}
}

// Skip records item as skipped for reason, without running anything.
func (r *Recorder) Skip(item Item, reason string) {
	r.Begin(item)
	r.End(StatusSkipped, reason)
}

// Entries returns the entries kept so far, in run order.
func (r *Recorder) Entries() []Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Entry, len(r.entries))
	copy(out, r.entries)
	return out
}

// Save saves through the underlying store and records the artifact on the
// current entry as produced by the console.
func (r *Recorder) Save(id, ext string, data []byte) (string, error) {
	return r.save(id, ext, data, SourceConsole)
}

// SaveFailure is Save for an artifact taken because a test failed.
func (r *Recorder) SaveFailure(id, ext string, data []byte) (string, error) {
	return r.save(id, ext, data, SourceFailure)
}

func (r *Recorder) save(id, ext string, data []byte, source Source) (string, error) {
	p, err := r.store.Save(id, ext, data)
	if err != nil {
		return "", err
	}
	kind := KindFile
	switch ext {
	case "png":
		kind = KindScreenshot
	case "txt":
		kind = KindScreenText
	}
	sum := sha256.Sum256(data)
	r.record(File{Path: r.relPath(p), Kind: kind, Source: source, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))})
	return p, nil
}

// record adds f to the current entry; outside an entry it is not listed.
func (r *Recorder) record(f File) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.current != nil {
		r.current.Artifacts = append(r.current.Artifacts, f)
	}
}

// relPath is p relative to the artifacts directory, '/'-separated.
func (r *Recorder) relPath(p string) string {
	rel, err := filepath.Rel(r.store.Dir(), p)
	if err != nil {
		return filepath.ToSlash(p)
	}
	return filepath.ToSlash(rel)
}

// CleanRel checks a file's path relative to an entry directory, as a node
// reported it, and returns it cleaned. Names from a node are untrusted: an
// absolute path, a ".." element or an empty name is refused, so nothing
// can be written outside the entry directory.
func CleanRel(rel string) (string, error) {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") || filepath.IsAbs(rel) || filepath.VolumeName(rel) != "" {
		return "", fmt.Errorf("refusing artifact file name %q: it must be a relative path", rel)
	}
	for _, part := range strings.Split(strings.ReplaceAll(rel, "\\", "/"), "/") {
		if part == ".." {
			return "", fmt.Errorf("refusing artifact file name %q: it must not contain a .. element", rel)
		}
	}
	clean := path.Clean(strings.ReplaceAll(rel, "\\", "/"))
	if clean == "." {
		return "", fmt.Errorf("refusing artifact file name %q: it names no file", rel)
	}
	return clean, nil
}

// AddFile stores the contents of src as <entry dir>/<rel> under the
// artifacts directory and records it on the current entry as a file from
// an execute step or test. It fails outside an entry, for a name CleanRel
// refuses, and when the file already exists.
func (r *Recorder) AddFile(rel string, src io.Reader) (string, error) {
	clean, err := CleanRel(rel)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	cur := r.current
	r.mu.Unlock()
	if cur == nil {
		return "", errors.New("no step or test is running to collect artifacts for")
	}

	dest := filepath.Join(r.store.Dir(), cur.dir, filepath.FromSlash(clean))
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", fmt.Errorf("creating artifacts directory: %w", err)
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("%w: %s", ErrExists, dest)
		}
		return "", fmt.Errorf("saving artifact: %w", err)
	}
	h := sha256.New()
	size, copyErr := io.Copy(io.MultiWriter(f, h), src)
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(dest) // a partial file is worse than none; the copy error is reported
		return "", fmt.Errorf("saving artifact %s: %w", dest, errors.Join(copyErr, closeErr))
	}
	r.record(File{Path: r.relPath(dest), Kind: KindFile, Source: SourceExecute, SHA256: hexSum(h), Size: size})
	return dest, nil
}

func hexSum(h hash.Hash) string {
	return hex.EncodeToString(h.Sum(nil))
}

// Manifest returns the manifest for the entries kept so far.
func (r *Recorder) Manifest() Manifest {
	return Manifest{
		ManifestVersion: ManifestVersion,
		Suite:           r.suite,
		StartedAt:       r.started.UTC(),
		FinishedAt:      r.now().UTC(),
		Iteration:       r.iteration,
		Entries:         r.Entries(),
	}
}

// WriteManifest writes manifest.json in the artifacts directory, through a
// temporary file renamed into place, so a reader never sees a partial
// manifest. A run with no entries writes nothing and leaves the directory
// uncreated. It returns the path written, or "" when there was nothing.
func (r *Recorder) WriteManifest() (string, error) {
	m := r.Manifest()
	if len(m.Entries) == 0 {
		return "", nil
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encoding the artifacts manifest: %w", err)
	}
	return WriteFileAtomic(filepath.Join(r.store.Dir(), ManifestFile), append(data, '\n'))
}

// WriteFileAtomic writes data to dest through a temporary file in the same
// directory renamed over dest, creating the directory if needed.
func WriteFileAtomic(dest string, data []byte) (string, error) {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("creating artifacts directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dest)+".*.tmp")
	if err != nil {
		return "", fmt.Errorf("writing %s: %w", dest, err)
	}
	tmpName := tmp.Name()
	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(tmpName) // the write error is the one reported
		return "", fmt.Errorf("writing %s: %w", dest, errors.Join(writeErr, closeErr))
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName) // the chmod error is the one reported
		return "", fmt.Errorf("writing %s: %w", dest, err)
	}
	if err := os.Rename(tmpName, dest); err != nil {
		_ = os.Remove(tmpName) // the rename error is the one reported
		return "", fmt.Errorf("writing %s: %w", dest, err)
	}
	return dest, nil
}
