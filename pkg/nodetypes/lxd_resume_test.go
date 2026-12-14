package nodetypes

import (
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bgrewell/dart/pkg/ifaces"
	lxdclient "github.com/canonical/lxd/client"
	"github.com/canonical/lxd/shared/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// resumeServer stands in for an LXD server holding one instance left by an
// earlier run. It models what Resume relies on: a restore replaces the
// config with the snapshot's, raw.qemu only changes while stopped, and
// commands only run in a running instance.
type resumeServer struct {
	lxdclient.InstanceServer

	mu        sync.Mutex
	exists    bool
	status    string
	config    map[string]string
	snapshots map[string]map[string]string // name -> config captured
	// order is the snapshots' creation order; nil means name order
	order      []string
	calls      []string
	getErr     error
	restoreErr error
}

// createdAt gives each snapshot a creation time by its place in order.
func (s *resumeServer) createdAt(name string) time.Time {
	order := s.order
	if order == nil {
		for n := range s.snapshots {
			order = append(order, n)
		}
		sort.Strings(order)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return base.Add(time.Duration(slices.Index(order, name)) * time.Hour)
}

func (s *resumeServer) GetInstanceSnapshots(string) ([]api.InstanceSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []api.InstanceSnapshot
	for name := range s.snapshots {
		out = append(out, api.InstanceSnapshot{Name: name, CreatedAt: s.createdAt(name)})
	}
	return out, nil
}

func (s *resumeServer) DeleteInstanceSnapshot(_ string, name string, _ string) (lxdclient.Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.record("delete snapshot " + name)
	delete(s.snapshots, name)
	return &resumeOp{}, nil
}

func (s *resumeServer) record(call string) {
	s.calls = append(s.calls, call)
}

func (s *resumeServer) GetInstance(name string) (*api.Instance, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.getErr != nil {
		return nil, "", s.getErr
	}
	if !s.exists {
		return nil, "", api.StatusErrorf(http.StatusNotFound, "Instance not found")
	}
	cfg := map[string]string{}
	for k, v := range s.config {
		cfg[k] = v
	}
	return &api.Instance{Name: name, Status: s.status, Config: cfg}, "etag", nil
}

func (s *resumeServer) GetInstanceSnapshotNames(string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for name := range s.snapshots {
		names = append(names, name)
	}
	// Sorted so error messages are stable
	sort.Strings(names)
	return names, nil
}

func (s *resumeServer) UpdateInstance(_ string, put api.InstancePut, _ string) (lxdclient.Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if put.Restore != "" {
		snap, ok := s.snapshots[put.Restore]
		if !ok {
			return nil, errors.New("snapshot not found")
		}
		if s.restoreErr != nil {
			// As LXD does on zfs: the instance was stopped for the restore
			// and is left stopped
			s.status = "Stopped"
			s.record("restore failed")
			return nil, s.restoreErr
		}
		s.record("restore " + put.Restore + statefulSuffix(put.Stateful))
		s.config = map[string]string{}
		for k, v := range snap {
			s.config[k] = v
		}
		return &resumeOp{}, nil
	}
	if put.Config["raw.qemu"] != s.config["raw.qemu"] && s.status != "Stopped" {
		return nil, errors.New("raw.qemu can only be changed while the instance is stopped")
	}
	s.record("update raw.qemu=" + put.Config["raw.qemu"])
	s.config = put.Config
	return &resumeOp{}, nil
}

func statefulSuffix(stateful bool) string {
	if stateful {
		return " stateful"
	}
	return ""
}

func (s *resumeServer) GetInstanceState(string) (*api.InstanceState, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &api.InstanceState{Status: s.status}, "", nil
}

func (s *resumeServer) UpdateInstanceState(_ string, req api.InstanceStatePut, _ string) (lxdclient.Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.record(req.Action)
	switch req.Action {
	case "start":
		s.status = "Running"
	case "stop":
		s.status = "Stopped"
	}
	return &resumeOp{}, nil
}

func (s *resumeServer) ExecInstance(_ string, _ api.InstanceExecPost, _ *lxdclient.InstanceExecArgs) (lxdclient.Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != "Running" {
		return nil, errors.New("instance is not running")
	}
	return &resumeOp{meta: map[string]any{"return": float64(0)}}, nil
}

// resumeOp is a finished LXD operation.
type resumeOp struct {
	lxdclient.Operation
	meta map[string]any
}

func (o *resumeOp) Wait() error                                  { return nil }
func (o *resumeOp) Get() api.Operation                           { return api.Operation{Metadata: o.meta} }
func (o *resumeOp) Cancel() error                                { return nil }
func (o *resumeOp) Refresh() error                               { return nil }
func (o *resumeOp) RemoveHandler(_ *lxdclient.EventTarget) error { return nil }

func TestLxdNodeResume(t *testing.T) {
	console := &lxdConsole{lxdDir: "/var/snap/lxd/common/lxd", instDir: "p_vm1", root: true, sudo: ConsoleSudoAuto}
	qmpArg := console.rawQemuArg()
	// A short readiness wait, with an eject phase that would time out if
	// Resume ran it: the instance never powers off by itself
	bootWait := &LxdBootWaitOpts{Timeout: 5, Interval: 1, EjectOnPoweroff: []string{"iso"}}

	tests := []struct {
		name      string
		server    *resumeServer
		console   bool
		stateful  bool
		snapshot  string
		later     []string
		wantErr   []string
		wantCalls []string
		wantQemu  *string
		wantNotes []string
		// wantStatus is the instance's state afterwards; "" means Running
		wantStatus string
	}{
		{
			name:    "missing instance",
			server:  &resumeServer{},
			wantErr: []string{`instance "vm1" not found in project "p": run once without --resume (with --cleanup none) to create it`},
		},
		{
			name:    "lookup error other than not found",
			server:  &resumeServer{getErr: errors.New("connection refused")},
			wantErr: []string{`looking up instance "vm1" in project "p": connection refused`},
		},
		{
			name: "missing snapshot lists the ones that exist",
			server: &resumeServer{exists: true, status: "Stopped",
				snapshots: map[string]map[string]string{"pre-install": {}, "base": {}}},
			snapshot: "post-install",
			wantErr:  []string{`instance "vm1" in project "p" has no snapshot "post-install" (its snapshots are base, pre-install)`},
		},
		{
			name:     "no snapshots at all",
			server:   &resumeServer{exists: true, status: "Stopped"},
			snapshot: "post-install",
			wantErr:  []string{`has no snapshot "post-install" (it has no snapshots)`},
		},
		{
			name: "stopped instance is restored and started",
			server: &resumeServer{exists: true, status: "Stopped",
				snapshots: map[string]map[string]string{"post-install": {}}},
			snapshot:  "post-install",
			wantCalls: []string{"restore post-install", "start"},
		},
		{
			name: "running instance is restored and not started again",
			server: &resumeServer{exists: true, status: "Running",
				snapshots: map[string]map[string]string{"post-install": {}}},
			snapshot:  "post-install",
			wantCalls: []string{"restore post-install"},
		},
		{
			name: "stateful restore passes stateful through",
			server: &resumeServer{exists: true, status: "Running",
				snapshots: map[string]map[string]string{"post-install": {}}},
			snapshot:  "post-install",
			stateful:  true,
			wantCalls: []string{"restore post-install stateful"},
		},
		{
			name: "console arg missing from the snapshot is added while stopped",
			server: &resumeServer{exists: true, status: "Running",
				snapshots: map[string]map[string]string{"post-install": {"raw.qemu": "-m 4G"}}},
			console:   true,
			snapshot:  "post-install",
			wantCalls: []string{"restore post-install", "stop", "update raw.qemu=-m 4G " + qmpArg, "start"},
			wantQemu:  strPtr("-m 4G " + qmpArg),
		},
		{
			name: "console arg missing on a stopped instance needs no stop",
			server: &resumeServer{exists: true, status: "Stopped",
				snapshots: map[string]map[string]string{"post-install": {}}},
			console:   true,
			snapshot:  "post-install",
			wantCalls: []string{"restore post-install", "update raw.qemu=" + qmpArg, "start"},
			wantQemu:  strPtr(qmpArg),
		},
		{
			name: "console arg already in the snapshot is left alone",
			server: &resumeServer{exists: true, status: "Running",
				snapshots: map[string]map[string]string{"post-install": {"raw.qemu": qmpArg}}},
			console:   true,
			snapshot:  "post-install",
			wantCalls: []string{"restore post-install"},
			wantQemu:  strPtr(qmpArg),
		},
		{
			name: "no newer snapshots: nothing deleted",
			server: &resumeServer{exists: true, status: "Running", order: []string{"older", "post-install"},
				snapshots: map[string]map[string]string{"older": {}, "post-install": {}}},
			snapshot:  "post-install",
			later:     []string{"configured"},
			wantCalls: []string{"restore post-install"},
		},
		{
			name: "newer later checkpoints are deleted, oldest first",
			server: &resumeServer{exists: true, status: "Running", order: []string{"post-install", "configured", "final"},
				snapshots: map[string]map[string]string{"post-install": {}, "configured": {}, "final": {}}},
			snapshot:  "post-install",
			later:     []string{"configured", "final"},
			wantCalls: []string{"delete snapshot configured", "delete snapshot final", "restore post-install"},
			wantNotes: []string{"deleting later checkpoint configured", "deleting later checkpoint final"},
		},
		{
			name: "an older snapshot named like a later checkpoint is kept",
			server: &resumeServer{exists: true, status: "Running", order: []string{"configured", "post-install"},
				snapshots: map[string]map[string]string{"post-install": {}, "configured": {}}},
			snapshot:  "post-install",
			later:     []string{"configured"},
			wantCalls: []string{"restore post-install"},
		},
		{
			name: "a newer snapshot that is not a later checkpoint: error, nothing deleted",
			server: &resumeServer{exists: true, status: "Running", order: []string{"post-install", "configured", "manual-backup"},
				snapshots: map[string]map[string]string{"post-install": {}, "configured": {}, "manual-backup": {}}},
			snapshot: "post-install",
			later:    []string{"configured"},
			wantErr: []string{`instance "vm1" has snapshot(s) taken after "post-install" that are not later checkpoints of this suite: manual-backup`,
				"Some storage drivers (zfs) cannot restore a snapshot that has newer ones", "lxc delete vm1/<snapshot>"},
		},
		{
			name: "a failed restore starts a running instance again",
			server: &resumeServer{exists: true, status: "Running", restoreErr: errors.New("cannot be restored due to subsequent snapshot(s)"),
				snapshots: map[string]map[string]string{"post-install": {}}},
			snapshot:  "post-install",
			wantErr:   []string{"cannot be restored due to subsequent snapshot(s)"},
			wantCalls: []string{"restore failed", "start"},
		},
		{
			name: "a failed restore leaves a stopped instance stopped",
			server: &resumeServer{exists: true, status: "Stopped", restoreErr: errors.New("restore failed on the server"),
				snapshots: map[string]map[string]string{"post-install": {}}},
			snapshot:   "post-install",
			wantErr:    []string{"restore failed on the server"},
			wantCalls:  []string{"restore failed"},
			wantStatus: "Stopped",
		},
		{
			name: "no console: raw.qemu untouched",
			server: &resumeServer{exists: true, status: "Stopped",
				snapshots: map[string]map[string]string{"post-install": {"raw.qemu": "-m 4G"}}},
			snapshot:  "post-install",
			wantCalls: []string{"restore post-install", "start"},
			wantQemu:  strPtr("-m 4G"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			node := &LxdNode{
				name:    "vm1",
				client:  tt.server,
				options: LxdNodeOpts{Project: "p", Image: "ubuntu:24.04", InstanceType: "virtual-machine", BootWait: bootWait},
			}
			if tt.console {
				node.console = console
			}
			var notes []string
			err := node.Resume(ifaces.ResumeOptions{
				Snapshot: tt.snapshot, Stateful: tt.stateful, LaterCheckpoints: tt.later,
				Note: func(m string) { notes = append(notes, m) },
			})
			wantStatus := tt.wantStatus
			if wantStatus == "" {
				wantStatus = "Running"
			}
			if tt.wantErr != nil {
				require.Error(t, err)
				for _, want := range tt.wantErr {
					assert.Contains(t, err.Error(), want)
				}
				assert.Equal(t, tt.wantCalls, tt.server.calls, "nothing else changes when Resume fails")
				if tt.wantCalls != nil {
					// The restore was attempted
					assert.Equal(t, wantStatus, tt.server.status)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantCalls, tt.server.calls)
			assert.Equal(t, tt.wantNotes, notes)
			assert.Equal(t, wantStatus, tt.server.status)
			if tt.wantQemu != nil {
				assert.Equal(t, *tt.wantQemu, tt.server.config["raw.qemu"])
			}
			for _, call := range tt.server.calls {
				assert.False(t, strings.HasPrefix(call, "update") && !strings.Contains(call, "raw.qemu"),
					"Resume changed something other than raw.qemu: %s", call)
			}
		})
	}
}

func TestLxdNodeSnapshots(t *testing.T) {
	server := &resumeServer{exists: true, snapshots: map[string]map[string]string{"b": {}, "a": {}}}
	node := &LxdNode{name: "c1", client: server}
	got, err := node.Snapshots()
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, got)

	_, err = (&LxdNode{name: "c1"}).Snapshots()
	assert.Error(t, err, "no client")
}

func strPtr(s string) *string { return &s }

// ResumeCheck makes Resume's checks and changes nothing, whatever it finds.
func TestLxdNodeResumeCheck(t *testing.T) {
	tests := []struct {
		name    string
		server  *resumeServer
		later   []string
		console *lxdConsole
		wantErr string
	}{
		{
			name: "resumable, with a later checkpoint Resume would delete",
			server: &resumeServer{exists: true, status: "Running", order: []string{"post-install", "configured"},
				snapshots: map[string]map[string]string{"post-install": {}, "configured": {}}},
			later: []string{"configured"},
		},
		{
			name:    "missing instance",
			server:  &resumeServer{},
			wantErr: `instance "vm1" not found in project "p"`,
		},
		{
			name: "missing snapshot",
			server: &resumeServer{exists: true, status: "Running",
				snapshots: map[string]map[string]string{"base": {}}},
			wantErr: `has no snapshot "post-install" (its snapshots are base)`,
		},
		{
			name: "newer snapshot that is not a later checkpoint",
			server: &resumeServer{exists: true, status: "Running", order: []string{"post-install", "configured", "manual"},
				snapshots: map[string]map[string]string{"post-install": {}, "configured": {}, "manual": {}}},
			later:   []string{"configured"},
			wantErr: "not later checkpoints of this suite: manual",
		},
		{
			name: "console preflight fails",
			server: &resumeServer{exists: true, status: "Running",
				snapshots: map[string]map[string]string{"post-install": {}}},
			console: &lxdConsole{lxdDir: "/var/snap/lxd/common/lxd", instDir: "p_vm1", sudo: ConsoleSudoNever},
			wantErr: "console.sudo is never, but DART is not running as root",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := &LxdNode{name: "vm1", client: tt.server, console: tt.console,
				options: LxdNodeOpts{Project: "p", Image: "ubuntu:24.04", InstanceType: "virtual-machine"}}
			before := len(tt.server.snapshots)
			err := node.ResumeCheck(ifaces.ResumeOptions{Snapshot: "post-install", LaterCheckpoints: tt.later})
			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			}
			assert.Empty(t, tt.server.calls, "ResumeCheck must not change anything")
			assert.Len(t, tt.server.snapshots, before)
		})
	}

	_, err := (&LxdNode{name: "x"}).Snapshots()
	assert.Error(t, err)
	assert.Error(t, (&LxdNode{name: "x"}).ResumeCheck(ifaces.ResumeOptions{Snapshot: "s"}))
}
