package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseOptions(t *testing.T) {
	env := map[string]string{"FIXTURE_TOKEN": "envtok", "FIXTURE_ADMIN_PASSWORD": "envpw"}
	getenv := func(k string) string { return env[k] }
	tests := []struct {
		name string
		args []string
		want options
		err  string
	}{
		{name: "defaults", want: options{listen: "127.0.0.1:8088", data: "fixture-data.json", token: "envtok", adminPassword: "envpw"}},
		{name: "flags win over the environment", args: []string{"--token", "flagtok", "--admin-password", "a", "--disabled-password", "d"},
			want: options{listen: "127.0.0.1:8088", data: "fixture-data.json", token: "flagtok", adminPassword: "a", disabledPassword: "d"}},
		{name: "every switch", args: []string{"--listen", "0.0.0.0:9", "--data", "x.json", "--max-deployments", "1", "--ready-after", "3s", "--clock", "2026-12-01T09:00:00Z"},
			want: options{listen: "0.0.0.0:9", data: "x.json", maxDeployments: 1, readyAfter: 3 * time.Second, clock: "2026-12-01T09:00:00Z", token: "envtok", adminPassword: "envpw"}},
		{name: "bad clock", args: []string{"--clock", "today"}, err: "--clock must be an RFC 3339 time"},
		{name: "negative quota", args: []string{"--max-deployments", "-1"}, err: "--max-deployments must not be negative"},
		{name: "negative wait", args: []string{"--ready-after", "-1s"}, err: "--ready-after must not be negative"},
		{name: "argument", args: []string{"extra"}, err: `unexpected argument "extra"`},
		{name: "unknown flag", args: []string{"--nope"}, err: "flag provided but not defined"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseOptions(tt.args, getenv, io.Discard)
			if tt.err != "" {
				assert.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestClockFunc(t *testing.T) {
	o := options{clock: "2026-12-01T09:00:00Z"}
	assert.Equal(t, "2026-12-01T09:00:00Z", o.clockFunc()().Format(time.RFC3339))
	assert.WithinDuration(t, time.Now(), options{}.clockFunc()(), time.Minute)
}

// syncBuffer is a log that tests can read while the app writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// The app serves until its context ends, then shuts down cleanly.
func TestRunServesAndStops(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())

	ctx, cancel := context.WithCancel(context.Background())
	logs := &syncBuffer{}
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"--listen", addr, "--data", filepath.Join(t.TempDir(), "d.json")}, func(string) string { return "" }, logs)
	}()
	var resp *http.Response
	require.Eventually(t, func() bool {
		resp, err = http.Get("http://" + addr + "/api/health")
		return err == nil
	}, 5*time.Second, 20*time.Millisecond)
	_ = resp.Body.Close()
	assert.Equal(t, 200, resp.StatusCode)
	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the app did not stop")
	}
	assert.Contains(t, logs.String(), "every API write is refused")
	assert.Contains(t, logs.String(), "GET /api/health 200")
}

func TestRunErrors(t *testing.T) {
	assert.NoError(t, run(context.Background(), []string{"-h"}, func(string) string { return "" }, io.Discard))
	err := run(context.Background(), []string{"--listen", "not an address"}, func(string) string { return "" }, io.Discard)
	assert.Error(t, err)
	err = run(context.Background(), []string{"--data", t.TempDir()}, func(string) string { return "" }, io.Discard)
	assert.True(t, err != nil && strings.Contains(err.Error(), "reading the store"))
}
