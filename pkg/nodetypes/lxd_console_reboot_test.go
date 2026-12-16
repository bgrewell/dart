package nodetypes

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// One console session lasts through a reboot of the guest: LXD restarts
// QEMU, whose QMP socket is gone for a while and then new, and the
// session's next keys go out on a new connection to it.
func TestSessionSurvivesGuestReboot(t *testing.T) {
	host := &fakeQMPHost{}
	s := newTestSession(host, &fakeRunner{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, s.SendChords(ctx, [][]string{{"ctrl", "alt", "delete"}}, 0, time.Millisecond))

	// The guest reboots: the next three dials find no socket
	host.mu.Lock()
	host.dialErrs = host.dials + 3
	host.mu.Unlock()
	require.NoError(t, s.SendChords(ctx, [][]string{{"ret"}}, 0, time.Millisecond))

	records, dials, _ := host.snapshot()
	assert.Equal(t, []string{"1:+ctrl +alt +delete", "1:-delete -alt -ctrl", "2:+ret", "2:-ret"}, keyLog(t, records))
	assert.Equal(t, 5, dials, "one dial, three while QEMU restarts, one to the new socket")
	require.NoError(t, s.Close())
}
