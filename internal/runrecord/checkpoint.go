package runrecord

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/engine"
)

// CheckpointsDir holds a run's checkpoints, one file each, named after
// the checkpoint: what a later run needs to resume after it.
const CheckpointsDir = "checkpoints"

// CheckpointFile is the path, in a record, of the checkpoint called name.
func CheckpointFile(name string) string {
	return CheckpointsDir + "/" + name + ".json"
}

// WriteCheckpoint writes the state saved at a checkpoint to
// checkpoints/<name>.json, redacted. A checkpoint of the same name
// written earlier in the run is replaced.
func (r *Recorder) WriteCheckpoint(st *engine.CheckpointState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = []byte(r.opts.Redactor.String(string(data)) + "\n")
	if err := os.MkdirAll(filepath.Join(r.dir, CheckpointsDir), 0o755); err != nil {
		return err
	}
	return r.writeRecordFile(CheckpointFile(st.Name), data, fileInfo{kind: KindRecord, source: SourceDART, mediaType: "application/json"})
}

// ErrNoCheckpoint is returned by ReadCheckpoint for a record with no
// such checkpoint.
var ErrNoCheckpoint = errors.New("no such checkpoint")

// ErrNoRecord is returned by ReadCheckpoint for a directory that does
// not exist or holds no run record.
var ErrNoRecord = errors.New("no run record")

// IsRecord reports whether dir holds a run record: its events, which a
// run writes first, or its manifest, which it writes last.
func IsRecord(dir string) bool {
	for _, f := range []string{EventsFile, artifacts.ManifestFile} {
		if info, err := os.Stat(filepath.Join(dir, f)); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

// ReadCheckpoint reads the checkpoint called name from the run record in
// dir; with no name, the last one the run took, by its place among the
// steps.
func ReadCheckpoint(dir, name string) (*engine.CheckpointState, error) {
	if !IsRecord(dir) {
		return nil, fmt.Errorf("%w at %s", ErrNoRecord, dir)
	}
	if name != "" {
		return readCheckpoint(dir, name)
	}
	names, err := Checkpoints(dir)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("%w: the run recorded in %s took no checkpoint", ErrNoCheckpoint, dir)
	}
	var last *engine.CheckpointState
	for _, n := range names {
		st, err := readCheckpoint(dir, n)
		if err != nil {
			return nil, err
		}
		if last == nil || st.Index > last.Index {
			last = st
		}
	}
	return last, nil
}

// Checkpoints lists the checkpoints the run recorded in dir took, by
// name.
func Checkpoints(dir string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(dir, CheckpointsDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".json"); ok && !e.IsDir() {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names, nil
}

func readCheckpoint(dir, name string) (*engine.CheckpointState, error) {
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(CheckpointFile(name))))
	if errors.Is(err, fs.ErrNotExist) {
		have, lerr := Checkpoints(dir)
		switch {
		case lerr != nil:
		case len(have) == 0:
			return nil, fmt.Errorf("%w: the run recorded in %s took no checkpoint", ErrNoCheckpoint, dir)
		default:
			return nil, fmt.Errorf("%w: the run recorded in %s took no checkpoint %s (it took %s)", ErrNoCheckpoint, dir, name, strings.Join(have, ", "))
		}
		return nil, fmt.Errorf("%w: the run recorded in %s took no checkpoint %s", ErrNoCheckpoint, dir, name)
	}
	if err != nil {
		return nil, err
	}
	var st engine.CheckpointState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("reading checkpoint %s of %s: %w", name, dir, err)
	}
	if st.Version != engine.CheckpointVersion {
		return nil, fmt.Errorf("checkpoint %s of %s has version %d; this build reads version %d", name, dir, st.Version, engine.CheckpointVersion)
	}
	if st.Name != name {
		return nil, fmt.Errorf("checkpoint file %s of %s names checkpoint %q", CheckpointFile(name), dir, st.Name)
	}
	return &st, nil
}
