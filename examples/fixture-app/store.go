package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Deployment is one record of the store.
type Deployment struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt string `json:"created_at"`
}

// storeFile is the store's file format.
type storeFile struct {
	NextID      int          `json:"next_id"`
	Deployments []Deployment `json:"deployments"`
}

var (
	// ErrDuplicate is returned for a name already in the store.
	ErrDuplicate = errors.New("a deployment with that name exists")
	// ErrQuota is returned when the store holds its maximum.
	ErrQuota = errors.New("deployment limit reached")
	// ErrName is returned for an empty or overlong name.
	ErrName = errors.New("name must be 1 to 64 characters")
)

// Store keeps deployments in memory and in a JSON file, which it replaces
// whole on every change by writing a temporary file and renaming it over
// the old one, so the file is never seen half-written.
type Store struct {
	mu   sync.Mutex
	path string
	max  int
	now  func() time.Time
	data storeFile
}

// OpenStore reads the store at path, or starts an empty one if the file
// does not exist. max is the most deployments it holds, 0 for no limit.
func OpenStore(path string, max int, now func() time.Time) (*Store, error) {
	s := &Store{path: path, max: max, now: now, data: storeFile{NextID: 1}}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("reading the store: %w", err)
	}
	if err := json.Unmarshal(raw, &s.data); err != nil {
		return nil, fmt.Errorf("reading the store %s: %w", path, err)
	}
	if s.data.NextID < 1 {
		s.data.NextID = len(s.data.Deployments) + 1
	}
	return s, nil
}

// List returns a copy of the deployments, oldest first.
func (s *Store) List() []Deployment {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Deployment{}, s.data.Deployments...)
}

// Create adds a deployment and writes the store. A refused or failed
// create leaves both the store and its file as they were.
func (s *Store) Create(name string) (Deployment, error) {
	if name == "" || len(name) > 64 {
		return Deployment{}, ErrName
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.data.Deployments {
		if d.Name == name {
			return Deployment{}, ErrDuplicate
		}
	}
	if s.max > 0 && len(s.data.Deployments) >= s.max {
		return Deployment{}, ErrQuota
	}
	d := Deployment{
		ID:        fmt.Sprintf("dep-%04d", s.data.NextID),
		Name:      name,
		CreatedAt: s.now().UTC().Format(time.RFC3339),
	}
	next := storeFile{NextID: s.data.NextID + 1, Deployments: append(append([]Deployment{}, s.data.Deployments...), d)}
	if err := s.write(next); err != nil {
		return Deployment{}, err
	}
	s.data = next
	return d, nil
}

// write replaces the store's file with data.
func (s *Store) write(data storeFile) error {
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), "."+filepath.Base(s.path)+".*")
	if err != nil {
		return fmt.Errorf("writing the store: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing the store: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing the store: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("writing the store: %w", err)
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return fmt.Errorf("writing the store: %w", err)
	}
	return nil
}
