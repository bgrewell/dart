package browser

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// TakeFile opens a file the helper made, a screenshot, a DOM snapshot or
// a trace, for reading; closing it removes the file. The helper makes its
// files in its own directory, so a path elsewhere is refused.
func (d *Driver) TakeFile(name string) (io.ReadCloser, error) {
	if d.proc == nil {
		return nil, errors.New("the browser helper is not running")
	}
	if !inDir(d.proc.dir, name) {
		return nil, fmt.Errorf("the browser helper named a file outside its directory: %s", name)
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	return &takenFile{File: f}, nil
}

// inDir reports whether name is a file directly in dir, symbolic links
// resolved, as Node resolves its script's.
func inDir(dir, name string) bool {
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	realName, err := filepath.EvalSymlinks(name)
	if err != nil {
		return false
	}
	return filepath.Dir(realName) == realDir
}

// takenFile is a file of the helper's that is removed once read.
type takenFile struct {
	*os.File
}

func (f *takenFile) Close() error {
	return errors.Join(f.File.Close(), os.Remove(f.Name()))
}
