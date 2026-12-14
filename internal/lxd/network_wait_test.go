package lxd

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	lxd "github.com/canonical/lxd/client"
	"github.com/canonical/lxd/shared/api"
	"github.com/stretchr/testify/assert"
)

// fakeNetworkServer stands in for an LXD server's network API. Create and
// delete requests go through RawOperation and are answered as op describes:
// synchronously by default. Each GetNetwork call consumes one scripted
// answer; the last answer repeats once the script runs out. Any other
// InstanceServer method panics on the nil embedded interface, which is what
// these tests want: nothing else should be called.
type fakeNetworkServer struct {
	lxd.InstanceServer

	createErr error
	deleteErr error
	op        fakeOperation
	answers   []networkAnswer

	created  []string
	deleted  []string
	paths    []string
	getCalls int
}

// fakeOperation is the operation a request is answered with. A zero value
// is a synchronous answer: no ID, as RawOperation returns for one.
type fakeOperation struct {
	lxd.Operation

	id string
	// err is what waiting returns; hang makes waiting block until the
	// context ends
	err   error
	hang  bool
	waits int
}

func (o *fakeOperation) Get() api.Operation { return api.Operation{ID: o.id} }

func (o *fakeOperation) WaitContext(ctx context.Context) error {
	o.waits++
	if o.hang {
		<-ctx.Done()
		return ctx.Err()
	}
	return o.err
}

func (o *fakeOperation) Wait() error {
	panic("Wait without a deadline must not be used")
}

func (f *fakeNetworkServer) RawOperation(method, path string, data any, _ string) (lxd.Operation, string, error) {
	f.paths = append(f.paths, method+" "+path)
	switch method {
	case http.MethodPost:
		f.created = append(f.created, data.(api.NetworksPost).Name)
		if f.createErr != nil {
			return nil, "", f.createErr
		}
	case http.MethodDelete:
		f.deleted = append(f.deleted, strings.TrimPrefix(path, "/networks/"))
		if f.deleteErr != nil {
			return nil, "", f.deleteErr
		}
	default:
		panic("unexpected " + method)
	}
	return &f.op, "", nil
}

type networkAnswer struct {
	status string
	err    error
}

func (f *fakeNetworkServer) GetNetwork(name string) (*api.Network, string, error) {
	i := f.getCalls
	if i >= len(f.answers) {
		i = len(f.answers) - 1
	}
	f.getCalls++
	answer := f.answers[i]
	if answer.err != nil {
		return nil, "", answer.err
	}
	return &api.Network{Name: name, Status: answer.status}, "", nil
}

// shortenNetworkWait makes the polling fast enough for a unit test and
// restores the real values afterwards.
func shortenNetworkWait(t *testing.T) {
	t.Helper()
	interval, timeout := networkPollInterval, networkWaitTimeout
	networkPollInterval, networkWaitTimeout = time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { networkPollInterval, networkWaitTimeout = interval, timeout })
}

var (
	errNetworkNotFound = api.StatusErrorf(404, "Network not found")
	errServerDown      = errors.New("connection refused")
)

func TestCreateNetworkWaitsUntilCreated(t *testing.T) {
	tests := []struct {
		name      string
		createErr error
		answers   []networkAnswer
		wantErr   string
		wantGets  int
	}{
		{
			name:     "already created when the request returns",
			answers:  []networkAnswer{{status: api.NetworkStatusCreated}},
			wantGets: 1,
		},
		{
			name: "not found at first, then created",
			answers: []networkAnswer{
				{err: errNetworkNotFound},
				{err: errNetworkNotFound},
				{status: api.NetworkStatusCreated},
			},
			wantGets: 3,
		},
		{
			name: "pending, then created",
			answers: []networkAnswer{
				{status: api.NetworkStatusPending},
				{status: api.NetworkStatusCreated},
			},
			wantGets: 2,
		},
		{
			name:      "create request rejected",
			createErr: errors.New("already exists"),
			answers:   []networkAnswer{{status: api.NetworkStatusCreated}},
			wantErr:   "failed to create network dart-net: already exists",
			wantGets:  0,
		},
		{
			name:     "network ends up errored",
			answers:  []networkAnswer{{err: errNetworkNotFound}, {status: api.NetworkStatusErrored}},
			wantErr:  "network dart-net was created in the Errored state",
			wantGets: 2,
		},
		{
			name:     "server stops answering",
			answers:  []networkAnswer{{err: errNetworkNotFound}, {err: errServerDown}},
			wantErr:  "connection refused",
			wantGets: 2,
		},
		{
			name:    "never appears",
			answers: []networkAnswer{{err: errNetworkNotFound}},
			wantErr: "timed out after 50ms waiting for network dart-net to be created",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shortenNetworkWait(t)
			server := &fakeNetworkServer{createErr: tt.createErr, answers: tt.answers}

			err := CreateNetwork(context.Background(), server, "dart-net", "bridge", nil)

			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tt.wantErr)
			}
			assert.Equal(t, []string{"dart-net"}, server.created)
			if tt.wantGets > 0 || tt.createErr != nil {
				assert.Equal(t, tt.wantGets, server.getCalls)
			} else {
				assert.Greater(t, server.getCalls, 1, "should keep polling until the timeout")
			}
		})
	}
}

func TestDeleteNetworkWaitsUntilRemoved(t *testing.T) {
	tests := []struct {
		name      string
		deleteErr error
		answers   []networkAnswer
		wantErr   string
		wantGets  int
	}{
		{
			name:     "already gone when the request returns",
			answers:  []networkAnswer{{err: errNetworkNotFound}},
			wantGets: 1,
		},
		{
			name: "still present at first, then gone",
			answers: []networkAnswer{
				{status: api.NetworkStatusCreated},
				{status: api.NetworkStatusCreated},
				{err: errNetworkNotFound},
			},
			wantGets: 3,
		},
		{
			name:      "delete request rejected",
			deleteErr: errors.New("network is in use"),
			answers:   []networkAnswer{{status: api.NetworkStatusCreated}},
			wantErr:   "failed to delete network dart-net: network is in use",
			wantGets:  0,
		},
		{
			name:     "server stops answering",
			answers:  []networkAnswer{{status: api.NetworkStatusCreated}, {err: errServerDown}},
			wantErr:  "connection refused",
			wantGets: 2,
		},
		{
			name:    "never goes away",
			answers: []networkAnswer{{status: api.NetworkStatusCreated}},
			wantErr: "timed out after 50ms waiting for network dart-net to be removed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shortenNetworkWait(t)
			server := &fakeNetworkServer{deleteErr: tt.deleteErr, answers: tt.answers}

			err := DeleteNetwork(context.Background(), server, "dart-net")

			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tt.wantErr)
			}
			assert.Equal(t, []string{"dart-net"}, server.deleted)
			if tt.wantGets > 0 || tt.deleteErr != nil {
				assert.Equal(t, tt.wantGets, server.getCalls)
			} else {
				assert.Greater(t, server.getCalls, 1, "should keep polling until the timeout")
			}
		})
	}
}

// A missing network must still read as "not found" to callers after a failed
// delete request, because teardown treats that as already removed.
func TestDeleteNetworkKeepsNotFoundFromTheRequest(t *testing.T) {
	shortenNetworkWait(t)
	server := &fakeNetworkServer{deleteErr: errNetworkNotFound, answers: []networkAnswer{{err: errNetworkNotFound}}}

	err := DeleteNetwork(context.Background(), server, "dart-net")

	assert.True(t, IsNotFound(err))
	assert.Zero(t, server.getCalls)
}

func TestWaitForNetworkStopsWhenTheContextIsCancelled(t *testing.T) {
	shortenNetworkWait(t)
	networkPollInterval = time.Hour
	server := &fakeNetworkServer{answers: []networkAnswer{{err: errNetworkNotFound}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := waitForNetwork(ctx, server, "dart-net", true)

	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 1, server.getCalls)
}

// errStartFailed is what LXD's operation reports when the bridge's dnsmasq
// cannot bind its address, verbatim.
var errStartFailed = errors.New( //nolint:staticcheck // LXD's message, capitalized as LXD sends it
	"Failed starting network: The DNS and DHCP service exited prematurely: " +
		"dnsmasq: failed to create listening socket for 10.24.133.1: Address already in use")

func TestCreateNetworkWaitsForTheOperation(t *testing.T) {
	tests := []struct {
		name      string
		op        fakeOperation
		answers   []networkAnswer
		wantErr   string
		wantWaits int
		wantGets  int
	}{
		{
			name:      "async failure reports LXD's reason at once",
			op:        fakeOperation{id: "op-1", err: errStartFailed},
			answers:   []networkAnswer{{err: errNetworkNotFound}},
			wantErr:   "failed to create network dart-net: Failed starting network: The DNS and DHCP service exited prematurely",
			wantWaits: 1,
			wantGets:  0,
		},
		{
			name:      "async success, then readiness check",
			op:        fakeOperation{id: "op-1"},
			answers:   []networkAnswer{{status: api.NetworkStatusPending}, {status: api.NetworkStatusCreated}},
			wantWaits: 1,
			wantGets:  2,
		},
		{
			name:      "sync answer is not waited on",
			op:        fakeOperation{},
			answers:   []networkAnswer{{status: api.NetworkStatusCreated}},
			wantWaits: 0,
			wantGets:  1,
		},
		{
			name:      "operation never finishes",
			op:        fakeOperation{id: "op-9", hang: true},
			answers:   []networkAnswer{{status: api.NetworkStatusCreated}},
			wantErr:   "failed to create network dart-net: timed out after 50ms waiting for LXD operation op-9",
			wantWaits: 1,
			wantGets:  0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shortenNetworkWait(t)
			server := &fakeNetworkServer{op: tt.op, answers: tt.answers}

			start := time.Now()
			err := CreateNetwork(context.Background(), server, "dart-net", "bridge", nil)

			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tt.wantErr)
			}
			assert.Equal(t, []string{"POST /networks"}, server.paths)
			assert.Equal(t, tt.wantWaits, server.op.waits)
			assert.Equal(t, tt.wantGets, server.getCalls)
			if tt.op.err != nil {
				assert.Less(t, time.Since(start), 40*time.Millisecond, "a failed operation must not wait out the poll")
			}
		})
	}
}

func TestCreateNetworkCancelledWhileWaitingForTheOperation(t *testing.T) {
	shortenNetworkWait(t)
	networkWaitTimeout = time.Hour
	server := &fakeNetworkServer{op: fakeOperation{id: "op-1", hang: true}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	err := CreateNetwork(ctx, server, "dart-net", "bridge", nil)

	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NotContains(t, err.Error(), "timed out after 1h", "the caller's deadline is not ours")
}

// A network that shows up and then vanishes failed to start; LXD deleted it.
// This is the backstop when the operation does not carry the error.
func TestCreateNetworkSeenThenGoneFailsFast(t *testing.T) {
	tests := []struct {
		name     string
		answers  []networkAnswer
		wantErr  string
		wantGets int
	}{
		{
			name:     "pending, then gone",
			answers:  []networkAnswer{{status: api.NetworkStatusPending}, {err: errNetworkNotFound}},
			wantErr:  "network dart-net disappeared while it was being created: LXD removes a network that fails to start; see `lxc operation list`",
			wantGets: 2,
		},
		{
			name: "not found before ever seen keeps waiting",
			answers: []networkAnswer{
				{err: errNetworkNotFound}, {err: errNetworkNotFound}, {status: api.NetworkStatusPending},
				{status: api.NetworkStatusCreated},
			},
			wantGets: 4,
		},
		{
			name:     "not found, pending, gone",
			answers:  []networkAnswer{{err: errNetworkNotFound}, {status: api.NetworkStatusPending}, {err: errNetworkNotFound}},
			wantErr:  "disappeared while it was being created",
			wantGets: 3,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shortenNetworkWait(t)
			networkWaitTimeout = time.Hour // a timeout here would mean the guard failed
			server := &fakeNetworkServer{answers: tt.answers}

			err := CreateNetwork(context.Background(), server, "dart-net", "bridge", nil)

			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tt.wantErr)
			}
			assert.Equal(t, tt.wantGets, server.getCalls)
		})
	}
}

func TestDeleteNetworkWaitsForTheOperation(t *testing.T) {
	tests := []struct {
		name      string
		op        fakeOperation
		answers   []networkAnswer
		wantErr   string
		wantWaits int
		wantGets  int
	}{
		{
			name:      "async failure reports LXD's reason",
			op:        fakeOperation{id: "op-2", err: errors.New("The network is currently in use")},
			answers:   []networkAnswer{{status: api.NetworkStatusCreated}},
			wantErr:   "failed to delete network dart-net: The network is currently in use",
			wantWaits: 1,
		},
		{
			name:      "async success, then gone",
			op:        fakeOperation{id: "op-2"},
			answers:   []networkAnswer{{err: errNetworkNotFound}},
			wantWaits: 1,
			wantGets:  1,
		},
		{
			name:     "sync answer, still present, then gone",
			op:       fakeOperation{},
			answers:  []networkAnswer{{status: api.NetworkStatusCreated}, {err: errNetworkNotFound}},
			wantGets: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shortenNetworkWait(t)
			server := &fakeNetworkServer{op: tt.op, answers: tt.answers}

			err := DeleteNetwork(context.Background(), server, "dart-net")

			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tt.wantErr)
			}
			assert.Equal(t, []string{"DELETE /networks/dart-net"}, server.paths)
			assert.Equal(t, tt.wantWaits, server.op.waits)
			assert.Equal(t, tt.wantGets, server.getCalls)
		})
	}
}

func TestDeleteNetworkEscapesTheName(t *testing.T) {
	shortenNetworkWait(t)
	server := &fakeNetworkServer{answers: []networkAnswer{{err: errNetworkNotFound}}}
	assert.NoError(t, DeleteNetwork(context.Background(), server, "a/b"))
	assert.Equal(t, []string{"DELETE /networks/a%2Fb"}, server.paths)
}
