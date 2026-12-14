package nodetypes

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nicDevices builds the devices Setup generates for a node's networks.
func nicDevices(networks []LxdNetworkOpts) map[string]map[string]string {
	devices := map[string]map[string]string{}
	for i, n := range networks {
		devices[nicDeviceName(i)] = map[string]string{"type": "nic", "network": n.Name}
	}
	return devices
}

func TestNicAddressingNetworkConfig(t *testing.T) {
	mac0 := generatedMAC("default", "node1", "eth0")
	mac1 := generatedMAC("default", "node1", "eth1")
	mac2 := generatedMAC("default", "node1", "eth2")

	tests := []struct {
		name     string
		opts     LxdNodeOpts
		want     string
		wantMACs []string // hwaddr set on eth0..ethN; nil when none
	}{
		{
			name: "one network: nothing generated",
			opts: LxdNodeOpts{Image: "ubuntu:24.04", Project: "default", Networks: []LxdNetworkOpts{{Name: "lan"}}},
		},
		{
			name: "container, two networks, no ip: matched by name",
			opts: LxdNodeOpts{Image: "ubuntu:24.04", Project: "default", InstanceType: "container",
				Networks: []LxdNetworkOpts{{Name: "lan"}, {Name: "iso"}}},
			want: `version: 2
ethernets:
    eth0:
        match:
            name: eth0
        dhcp4: true
    eth1:
        match:
            name: eth1
        dhcp4: true
        accept-ra: false
        dhcp4-overrides:
            use-routes: false
            use-dns: false
`,
			wantMACs: []string{mac0, mac1},
		},
		{
			name: "unset instance type is a container",
			opts: LxdNodeOpts{Image: "ubuntu:24.04", Project: "default",
				Networks: []LxdNetworkOpts{{Name: "lan"}, {Name: "iso"}}},
			want: `version: 2
ethernets:
    eth0:
        match:
            name: eth0
        dhcp4: true
    eth1:
        match:
            name: eth1
        dhcp4: true
        accept-ra: false
        dhcp4-overrides:
            use-routes: false
            use-dns: false
`,
			wantMACs: []string{mac0, mac1},
		},
		{
			name: "vm, two networks, static ip on the second: matched by MAC",
			opts: LxdNodeOpts{Image: "ubuntu:24.04", Project: "default", InstanceType: "virtual-machine",
				Networks: []LxdNetworkOpts{{Name: "lan"}, {Name: "iso", Ip: "10.134.0.10"}}},
			want: `version: 2
ethernets:
    eth0:
        match:
            macaddress: ` + mac0 + `
        dhcp4: true
    eth1:
        match:
            macaddress: ` + mac1 + `
        dhcp4: true
        accept-ra: false
        dhcp4-overrides:
            use-routes: false
            use-dns: false
`,
			wantMACs: []string{mac0, mac1},
		},
		{
			name: "container, three networks, ipv6 address on the third keeps router advertisements",
			opts: LxdNodeOpts{Image: "ubuntu:24.04", Project: "default", InstanceType: "container",
				Networks: []LxdNetworkOpts{{Name: "a", Ip: "10.0.0.5"}, {Name: "b"}, {Name: "c", Ip: "fd42::10"}}},
			want: `version: 2
ethernets:
    eth0:
        match:
            name: eth0
        dhcp4: true
    eth1:
        match:
            name: eth1
        dhcp4: true
        accept-ra: false
        dhcp4-overrides:
            use-routes: false
            use-dns: false
    eth2:
        match:
            name: eth2
        dhcp4: true
        dhcp6: true
        dhcp4-overrides:
            use-routes: false
            use-dns: false
        dhcp6-overrides:
            use-routes: false
            use-dns: false
`,
			wantMACs: []string{mac0, mac1, mac2},
		},
		{
			name: "vm, three networks, ipv6 address on the second",
			opts: LxdNodeOpts{Image: "ubuntu:24.04", Project: "default", InstanceType: "virtual-machine",
				Networks: []LxdNetworkOpts{{Name: "a"}, {Name: "b", Ip: "fd42::10"}, {Name: "c"}}},
			want: `version: 2
ethernets:
    eth0:
        match:
            macaddress: ` + mac0 + `
        dhcp4: true
    eth1:
        match:
            macaddress: ` + mac1 + `
        dhcp4: true
        dhcp6: true
        dhcp4-overrides:
            use-routes: false
            use-dns: false
        dhcp6-overrides:
            use-routes: false
            use-dns: false
    eth2:
        match:
            macaddress: ` + mac2 + `
        dhcp4: true
        accept-ra: false
        dhcp4-overrides:
            use-routes: false
            use-dns: false
`,
			wantMACs: []string{mac0, mac1, mac2},
		},
		{
			name: "ipv6 address on the primary keeps router advertisements",
			opts: LxdNodeOpts{Image: "ubuntu:24.04", Project: "default", InstanceType: "container",
				Networks: []LxdNetworkOpts{{Name: "a", Ip: "fd42::5"}, {Name: "b"}}},
			want: `version: 2
ethernets:
    eth0:
        match:
            name: eth0
        dhcp4: true
        dhcp6: true
    eth1:
        match:
            name: eth1
        dhcp4: true
        accept-ra: false
        dhcp4-overrides:
            use-routes: false
            use-dns: false
`,
			wantMACs: []string{mac0, mac1},
		},
		{
			name: "empty instance has no cloud-init",
			opts: LxdNodeOpts{Empty: true, Project: "default", Networks: []LxdNetworkOpts{{Name: "a"}, {Name: "b"}}},
		},
		{
			name: "no image is an empty instance",
			opts: LxdNodeOpts{Project: "default", Networks: []LxdNetworkOpts{{Name: "a"}, {Name: "b"}}},
		},
		{
			name: "user cloud-init network-config left alone",
			opts: LxdNodeOpts{Image: "ubuntu:24.04", Project: "default", Networks: []LxdNetworkOpts{{Name: "a"}, {Name: "b"}},
				Config: map[string]interface{}{"cloud-init.network-config": "version: 2\n"}},
		},
		{
			name: "user legacy network-config left alone",
			opts: LxdNodeOpts{Image: "ubuntu:24.04", Project: "default", Networks: []LxdNetworkOpts{{Name: "a"}, {Name: "b"}},
				Config: map[string]interface{}{"user.network-config": "version: 2\n"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			devices := nicDevices(tt.opts.Networks)
			got, err := nicAddressing(tt.opts, "node1", devices)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			for i := range tt.opts.Networks {
				want := ""
				if tt.wantMACs != nil {
					want = tt.wantMACs[i]
				}
				assert.Equal(t, want, devices[nicDeviceName(i)]["hwaddr"], "hwaddr of %s", nicDeviceName(i))
			}
		})
	}
}

func TestNicAddressingUserDevices(t *testing.T) {
	two := []LxdNetworkOpts{{Name: "a"}, {Name: "b"}}
	mac0 := generatedMAC("p", "n", "eth0")

	t.Run("user hwaddr kept and matched in a vm", func(t *testing.T) {
		devices := nicDevices(two)
		devices["eth1"]["hwaddr"] = "00:16:3E:AA:BB:CC"
		got, err := nicAddressing(LxdNodeOpts{Image: "i", Project: "p", InstanceType: "virtual-machine", Networks: two}, "n", devices)
		require.NoError(t, err)
		assert.Equal(t, "00:16:3E:AA:BB:CC", devices["eth1"]["hwaddr"], "the user's value is not rewritten")
		assert.Equal(t, mac0, devices["eth0"]["hwaddr"])
		assert.Contains(t, got, "macaddress: 00:16:3e:aa:bb:cc")
	})
	t.Run("user device replacing a NIC without hwaddr: nothing generated", func(t *testing.T) {
		devices := nicDevices(two)
		devices["eth1"] = map[string]string{"type": "nic", "nictype": "bridged", "parent": "br0"}
		opts := LxdNodeOpts{Image: "i", Project: "p", Networks: two,
			Devices: map[string]map[string]interface{}{"eth1": {"type": "nic"}}}
		got, err := nicAddressing(opts, "n", devices)
		require.NoError(t, err)
		assert.Empty(t, got)
		assert.Empty(t, devices["eth0"]["hwaddr"], "no device changed when nothing is generated")
	})
	t.Run("user device replacing a NIC with something else: nothing generated", func(t *testing.T) {
		devices := nicDevices(two)
		devices["eth1"] = map[string]string{"type": "disk", "source": "/x", "path": "/x"}
		got, err := nicAddressing(LxdNodeOpts{Image: "i", Project: "p", Networks: two}, "n", devices)
		require.NoError(t, err)
		assert.Empty(t, got)
	})
	t.Run("invalid user hwaddr", func(t *testing.T) {
		devices := nicDevices(two)
		devices["eth0"]["hwaddr"] = "not-a-mac"
		_, err := nicAddressing(LxdNodeOpts{Image: "i", Project: "p", Networks: two}, "n", devices)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `device eth0: invalid hwaddr "not-a-mac"`)
	})
}

func TestGeneratedMAC(t *testing.T) {
	macRe := regexp.MustCompile(`^00:16:3e:[0-9a-f]{2}:[0-9a-f]{2}:[0-9a-f]{2}$`)
	base := generatedMAC("default", "web", "eth0")
	assert.Regexp(t, macRe, base)
	assert.Equal(t, base, generatedMAC("default", "web", "eth0"), "deterministic")

	others := map[string]string{
		"other device":   generatedMAC("default", "web", "eth1"),
		"other instance": generatedMAC("default", "db", "eth0"),
		"other project":  generatedMAC("suite-b", "web", "eth0"),
		// The separator keeps "ab"+"c" apart from "a"+"bc"
		"shifted boundary": generatedMAC("default", "we", "beth0"),
	}
	seen := map[string]string{base: "base"}
	for name, mac := range others {
		assert.Regexp(t, macRe, mac, name)
		if prev, dup := seen[mac]; dup {
			t.Errorf("%s collides with %s: %s", name, prev, mac)
		}
		seen[mac] = name
	}
}

func TestNetworkConfigKey(t *testing.T) {
	assert.Equal(t, "cloud-init.network-config", networkConfigKey(true))
	assert.Equal(t, "user.network-config", networkConfigKey(false))
}
