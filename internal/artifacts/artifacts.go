// Package artifacts stores files a run produces for people to look at
// afterwards, such as console screenshots.
package artifacts

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/bgrewell/dart/internal/artifactid"
)

// RootDir is the directory, relative to the working directory, under which
// each run's artifacts directory is created by default.
const RootDir = "dart-artifacts"

// ErrExists is returned by DirStore.Save when an artifact with the same id
// and extension was already saved.
var ErrExists = errors.New("artifact already exists")

// Store saves named artifacts.
type Store interface {
	// Save writes data as <id>.<ext> and returns the path written.
	Save(id, ext string, data []byte) (path string, err error)
	// Dir returns the directory artifacts are saved under. It may not exist
	// until the first Save.
	Dir() string
}

var extRe = regexp.MustCompile(`^[a-z0-9]+$`)

// ValidateID reports whether id can name an artifact; see
// artifactid.Validate.
func ValidateID(id string) error {
	return artifactid.Validate(id)
}

// DirStore saves artifacts as files in one directory. The directory is
// created on the first Save, so a run that saves nothing leaves nothing on
// disk. Saving the same id and extension twice fails rather than
// overwriting. DirStore is safe for concurrent use.
type DirStore struct {
	dir string

	mu    sync.Mutex
	saved map[string]bool
}

var _ Store = (*DirStore)(nil)

// NewDirStore returns a store rooted at dir. Nothing is created yet.
func NewDirStore(dir string) *DirStore {
	return &DirStore{dir: dir, saved: map[string]bool{}}
}

// Dir returns the store's directory.
func (s *DirStore) Dir() string {
	return s.dir
}

// Sub returns a store for the subdirectory name of this store, for example
// one per iteration of a repeated run. It is created lazily, like its parent.
func (s *DirStore) Sub(name string) (*DirStore, error) {
	if err := ValidateID(name); err != nil {
		return nil, err
	}
	return NewDirStore(filepath.Join(s.dir, name)), nil
}

// Save writes data to <dir>/<id>.<ext>, creating the directory if needed. It
// fails with ErrExists when the file was already saved by this store or
// exists on disk.
func (s *DirStore) Save(id, ext string, data []byte) (string, error) {
	if err := ValidateID(id); err != nil {
		return "", err
	}
	if !extRe.MatchString(ext) {
		return "", fmt.Errorf("invalid artifact extension %q", ext)
	}
	name := id + "." + ext

	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(s.dir, name)
	if s.saved[name] {
		return "", fmt.Errorf("%w: %s", ErrExists, path)
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return "", fmt.Errorf("creating artifacts directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("%w: %s", ErrExists, path)
		}
		return "", fmt.Errorf("saving artifact: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("saving artifact %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("saving artifact %s: %w", path, err)
	}
	s.saved[name] = true
	return path, nil
}

// Slugify turns s into a lowercase dash-separated slug; see
// artifactid.Slugify.
func Slugify(s string) string {
	return artifactid.Slugify(s)
}

// DefaultDir returns the default artifacts directory for a run of suite
// started at now: dart-artifacts/<suite-slug>-<UTC yyyymmddThhmmssZ>.
func DefaultDir(suite string, now time.Time) string {
	slug := Slugify(suite)
	if slug == "" {
		slug = "suite"
	}
	return filepath.Join(RootDir, slug+"-"+now.UTC().Format("20060102T150405Z"))
}

// Name returns the artifact id for base produced on node; see
// artifactid.Name.
func Name(base, node string, expanded bool) string {
	return artifactid.Name(base, node, expanded)
}
