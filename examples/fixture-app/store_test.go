package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var fixedNow = func() time.Time { return time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) }

func TestStoreCreate(t *testing.T) {
	tests := []struct {
		name    string
		max     int
		creates []string
		wantErr []error
		wantIDs []string
	}{
		{name: "creates in order", creates: []string{"a", "b"}, wantErr: []error{nil, nil}, wantIDs: []string{"dep-0001", "dep-0002"}},
		{name: "duplicate", creates: []string{"a", "a"}, wantErr: []error{nil, ErrDuplicate}, wantIDs: []string{"dep-0001"}},
		{name: "quota", max: 1, creates: []string{"a", "b"}, wantErr: []error{nil, ErrQuota}, wantIDs: []string{"dep-0001"}},
		{name: "duplicate before quota", max: 1, creates: []string{"a", "a"}, wantErr: []error{nil, ErrDuplicate}, wantIDs: []string{"dep-0001"}},
		{name: "empty name", creates: []string{""}, wantErr: []error{ErrName}},
		{name: "long name", creates: []string{strings.Repeat("x", 65)}, wantErr: []error{ErrName}},
		{name: "64 characters", creates: []string{strings.Repeat("x", 64)}, wantErr: []error{nil}, wantIDs: []string{"dep-0001"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "data.json")
			s, err := OpenStore(path, tt.max, fixedNow)
			require.NoError(t, err)
			for i, name := range tt.creates {
				_, err := s.Create(name)
				assert.ErrorIs(t, err, tt.wantErr[i], name)
				if tt.wantErr[i] == nil {
					assert.NoError(t, err)
				}
			}
			var ids []string
			for _, d := range s.List() {
				ids = append(ids, d.ID)
				assert.Equal(t, "2026-12-01T09:00:00Z", d.CreatedAt)
			}
			assert.Equal(t, tt.wantIDs, ids)

			// The file holds exactly what the store holds: a refused
			// create leaves nothing behind
			reopened, err := OpenStore(path, tt.max, fixedNow)
			require.NoError(t, err)
			assert.Equal(t, s.List(), reopened.List())
		})
	}
}

func TestStorePersistsAndContinuesIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.json")
	s, err := OpenStore(path, 0, fixedNow)
	require.NoError(t, err)
	_, err = s.Create("campus-1")
	require.NoError(t, err)

	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var f storeFile
	require.NoError(t, json.Unmarshal(raw, &f))
	assert.Equal(t, storeFile{NextID: 2, Deployments: []Deployment{{ID: "dep-0001", Name: "campus-1", CreatedAt: "2026-12-01T09:00:00Z"}}}, f)

	s2, err := OpenStore(path, 0, fixedNow)
	require.NoError(t, err)
	d, err := s2.Create("campus-2")
	require.NoError(t, err)
	assert.Equal(t, "dep-0002", d.ID)

	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary file is left beside the store")
}

func TestStoreOpenErrors(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	require.NoError(t, os.WriteFile(bad, []byte("{not json"), 0o600))
	_, err := OpenStore(bad, 0, fixedNow)
	assert.ErrorContains(t, err, "reading the store")

	_, err = OpenStore(dir, 0, fixedNow)
	assert.ErrorContains(t, err, "reading the store", "a directory is not a store")
}

// A store whose file cannot be written refuses the create and keeps its
// records as they were.
func TestStoreWriteFailureLeavesNoRecord(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gone")
	require.NoError(t, os.Mkdir(dir, 0o700))
	s, err := OpenStore(filepath.Join(dir, "data.json"), 0, fixedNow)
	require.NoError(t, err)
	require.NoError(t, os.Remove(dir))
	_, err = s.Create("a")
	assert.ErrorContains(t, err, "writing the store")
	assert.Empty(t, s.List())
}
