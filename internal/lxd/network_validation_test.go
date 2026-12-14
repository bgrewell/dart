package lxd

import (
	"context"
	"errors"
	"testing"

	"github.com/canonical/lxd/shared/api"
	"github.com/stretchr/testify/assert"
)

// Validation failures must surface before any server call — a nil server
// proves the checks run first.
func TestCreateBridgeNetworkValidation(t *testing.T) {
	err := CreateBridgeNetwork(context.Background(), nil, "net", "not-a-subnet", "10.0.0.1", true, BridgeIPv6{})
	assert.ErrorContains(t, err, "not valid CIDR")

	err = CreateBridgeNetwork(context.Background(), nil, "net", "10.0.0.0/24", "not-an-ip", true, BridgeIPv6{})
	assert.ErrorContains(t, err, "not a valid IP")
}

func TestBridgeConfig(t *testing.T) {
	tests := []struct {
		name string
		nat  bool
		ipv6 BridgeIPv6
		want map[string]string
	}{
		{
			name: "no ipv6: ipv6.nat not set",
			nat:  true, ipv6: BridgeIPv6{Address: "none"},
			want: map[string]string{"ipv4.address": "10.0.0.1/24", "ipv4.nat": "true", "ipv6.address": "none"},
		},
		{
			name: "empty means none",
			nat:  false,
			want: map[string]string{"ipv4.address": "10.0.0.1/24", "ipv4.nat": "false", "ipv6.address": "none"},
		},
		{
			name: "no ipv6 ignores stateful",
			nat:  true, ipv6: BridgeIPv6{Address: "none", StatefulDHCP: true},
			want: map[string]string{"ipv4.address": "10.0.0.1/24", "ipv4.nat": "true", "ipv6.address": "none"},
		},
		{
			name: "auto follows nat",
			nat:  true, ipv6: BridgeIPv6{Address: "auto"},
			want: map[string]string{"ipv4.address": "10.0.0.1/24", "ipv4.nat": "true", "ipv6.address": "auto", "ipv6.nat": "true"},
		},
		{
			name: "explicit address on an air-gapped bridge",
			nat:  false, ipv6: BridgeIPv6{Address: "fd42::1/64"},
			want: map[string]string{"ipv4.address": "10.0.0.1/24", "ipv4.nat": "false", "ipv6.address": "fd42::1/64", "ipv6.nat": "false"},
		},
		{
			name: "explicit address with fixed node addresses: stateful DHCPv6",
			nat:  true, ipv6: BridgeIPv6{Address: "fd42::1/64", StatefulDHCP: true},
			want: map[string]string{"ipv4.address": "10.0.0.1/24", "ipv4.nat": "true", "ipv6.address": "fd42::1/64",
				"ipv6.nat": "true", "ipv6.dhcp.stateful": "true"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := bridgeConfig("net", "10.0.0.0/24", "10.0.0.1", tt.nat, tt.ipv6)
			assert.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestIsNotFound(t *testing.T) {
	assert.False(t, IsNotFound(nil))
	assert.False(t, IsNotFound(errors.New("connection refused")))
	assert.True(t, IsNotFound(errors.New("network dart-net not found")))
	assert.True(t, IsNotFound(api.StatusErrorf(404, "missing")))
}
