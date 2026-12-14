package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateLxdNetworkIPv6(t *testing.T) {
	tests := []struct {
		value   string
		wantErr bool
	}{
		{"", false},
		{"auto", false},
		{"none", false},
		{"fd42::1/64", false},
		{"2001:db8::1/48", false},
		{"fd42::1", true},
		{"10.0.0.1/24", true},
		{"AUTO", true},
		{"yes", true},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			err := validateLxdNetworkIPv6(&LxdConfig{Networks: []*LxdNetworkConfig{{Name: "lan", IPv6: tt.value}}})
			if !tt.wantErr {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), `lxd network "lan": ipv6 must be auto, none, or the bridge's IPv6 address`)
			assert.Contains(t, err.Error(), tt.value)
		})
	}
	assert.NoError(t, validateLxdNetworkIPv6(nil))
}

// lxdNode builds an lxd node joining networks given as name, ip pairs.
func lxdNode(name, nodeType string, pairs ...string) *NodeConfig {
	var list []interface{}
	for i := 0; i+1 < len(pairs); i += 2 {
		list = append(list, map[string]interface{}{"name": pairs[i], "ip": pairs[i+1]})
	}
	return &NodeConfig{Name: name, Type: nodeType, Options: map[string]interface{}{"networks": list}}
}

func TestResolveLxdNetworkIPv6(t *testing.T) {
	tests := []struct {
		name         string
		explicit     string
		nodes        []*NodeConfig
		want         string
		wantStateful bool
	}{
		{"unset is none", "", nil, "none", false},
		{"unset is none even with an ipv4 ip", "", []*NodeConfig{lxdNode("n", "lxd", "lan", "10.0.0.5")}, "none", false},
		{"explicit auto kept", "auto", nil, "auto", false},
		{"explicit address kept", "fd42::1/64", nil, "fd42::1/64", false},
		{"ipv6 ip turns on stateful dhcp", "fd42::1/64", []*NodeConfig{lxdNode("n", "lxd", "lan", "fd42::10")}, "fd42::1/64", true},
		{"ipv6 ip from a vm", "fd42::1/64", []*NodeConfig{lxdNode("n", "lxd-vm", "other", "10.0.0.5", "lan", "fd42::10")}, "fd42::1/64", true},
		{"ipv6 ip on another network", "fd42::1/64", []*NodeConfig{lxdNode("n", "lxd", "other", "fd42::10")}, "fd42::1/64", false},
		{"non-lxd node ignored", "fd42::1/64", []*NodeConfig{lxdNode("n", "docker", "lan", "fd42::10")}, "fd42::1/64", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Configuration{
				Nodes: tt.nodes,
				Lxd:   &LxdConfig{Networks: []*LxdNetworkConfig{{Name: "lan", IPv6: tt.explicit}}},
			}
			resolveLxdNetworkIPv6(cfg)
			assert.Equal(t, tt.want, cfg.Lxd.Networks[0].IPv6)
			assert.Equal(t, tt.wantStateful, cfg.Lxd.Networks[0].StatefulDHCPv6)
		})
	}

	// A suite without an lxd block is left alone
	resolveLxdNetworkIPv6(&Configuration{})
}

func TestValidateLxdNodeAddresses(t *testing.T) {
	lan := func(ipv6 string) *LxdNetworkConfig {
		return &LxdNetworkConfig{Name: "lan", Subnet: "10.0.0.0/24", Gateway: "10.0.0.1", IPv6: ipv6}
	}
	tests := []struct {
		name    string
		network *LxdNetworkConfig
		node    *NodeConfig
		wantErr string
	}{
		{"ipv4 inside the subnet", lan(""), lxdNode("n", "lxd", "lan", "10.0.0.5"), ""},
		{"ipv4 outside the subnet", lan(""), lxdNode("n", "lxd", "lan", "10.0.1.5"),
			`node "n": ip 10.0.1.5 on network "lan" is outside the network's subnet 10.0.0.0/24`},
		{"ipv4 is the gateway", lan(""), lxdNode("n", "lxd", "lan", "10.0.0.1"),
			`node "n": ip 10.0.0.1 on network "lan" is the network's gateway address`},
		{"ipv6 inside the prefix", lan("fd42::1/64"), lxdNode("n", "lxd-vm", "lan", "fd42::10"), ""},
		{"ipv6 outside the prefix", lan("fd42::1/64"), lxdNode("n", "lxd", "lan", "fd43::10"),
			`node "n": ip fd43::10 on network "lan" is outside the network's IPv6 prefix fd42::/64`},
		{"ipv6 is the bridge address", lan("fd42::1/64"), lxdNode("n", "lxd", "lan", "fd42::1"),
			`is the network's own IPv6 address (fd42::1/64)`},
		{"ipv6 with ipv6 unset", lan(""), lxdNode("n", "lxd", "lan", "fd42::10"),
			`needs an explicit IPv6 address with a prefix length, such as ipv6: fd42::1/64 (ipv6 is unset, which means none)`},
		{"ipv6 with ipv6 none", lan("none"), lxdNode("n", "lxd", "lan", "fd42::10"), `(ipv6 is none)`},
		{"ipv6 with ipv6 auto", lan("auto"), lxdNode("n", "lxd", "lan", "fd42::10"),
			`(ipv6 is auto). With auto LXD picks a random /64`},
		{"network outside the suite", lan(""), lxdNode("n", "lxd", "external", "192.168.9.9"), ""},
		{"not an address: left to node setup", lan(""), lxdNode("n", "lxd", "lan", "nonsense"), ""},
		{"non-lxd node ignored", lan(""), lxdNode("n", "docker", "lan", "10.9.9.9"), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Configuration{Nodes: []*NodeConfig{tt.node}, Lxd: &LxdConfig{Networks: []*LxdNetworkConfig{tt.network}}}
			err := validateLxdNodeAddresses(cfg)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
	assert.NoError(t, validateLxdNodeAddresses(&Configuration{}))
}

const ipv6TestTail = `
tests:
  - name: t
    node: c1
    type: execute
    options:
      command: "true"
`

func TestLoadLxdNetworkIPv6(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(body+ipv6TestTail), 0o644))
		return path
	}

	t.Run("resolved", func(t *testing.T) {
		cfg, err := LoadConfiguration(write("ok.yaml", `suite: ipv6
lxd:
  networks:
    - name: lan
      subnet: 10.10.0.0/24
      gateway: 10.10.0.1
    - name: v6
      subnet: 10.20.0.0/24
      gateway: 10.20.0.1
      ipv6: fd42:2::1/64
nodes:
  - name: c1
    type: lxd
    options:
      image: ubuntu:24.04
      networks:
        - name: lan
        - name: v6
          ip: fd42:2::10`))
		require.NoError(t, err)
		assert.Equal(t, "none", cfg.Lxd.Networks[0].IPv6)
		assert.False(t, cfg.Lxd.Networks[0].StatefulDHCPv6)
		assert.Equal(t, "fd42:2::1/64", cfg.Lxd.Networks[1].IPv6)
		assert.True(t, cfg.Lxd.Networks[1].StatefulDHCPv6)
	})

	t.Run("bad ipv6 value marks the ipv6 key", func(t *testing.T) {
		_, err := LoadConfiguration(write("bad.yaml", `suite: ipv6
lxd:
  networks:
    - name: lan
      subnet: 10.10.0.0/24
      gateway: 10.10.0.1
      ipv6: maybe
nodes:
  - name: c1
    type: local`))
		var cfgErr *ConfigError
		require.ErrorAs(t, err, &cfgErr)
		assert.Contains(t, cfgErr.Message, `ipv6 must be auto, none`)
		assert.Equal(t, 7, cfgErr.Location.Line, "the ipv6: line, not the - name: line")
	})

	t.Run("ipv6 ip without an explicit prefix marks the node's ip", func(t *testing.T) {
		_, err := LoadConfiguration(write("noprefix.yaml", `suite: ipv6
lxd:
  networks:
    - name: lan
      subnet: 10.10.0.0/24
      gateway: 10.10.0.1
      ipv6: auto
nodes:
  - name: c1
    type: lxd
    options:
      image: ubuntu:24.04
      networks:
        - name: lan
          ip: fd42::10`))
		var cfgErr *ConfigError
		require.ErrorAs(t, err, &cfgErr)
		assert.Contains(t, cfgErr.Message, `needs an explicit IPv6 address`)
		assert.Equal(t, 15, cfgErr.Location.Line, "the ip: line")
	})

	t.Run("ipv4 ip outside the subnet marks the node's ip", func(t *testing.T) {
		_, err := LoadConfiguration(write("outside.yaml", `suite: ipv6
lxd:
  networks:
    - name: lan
      subnet: 10.10.0.0/24
      gateway: 10.10.0.1
nodes:
  - name: c1
    type: lxd
    options:
      image: ubuntu:24.04
      networks:
        - name: lan
          ip: 10.99.0.10`))
		var cfgErr *ConfigError
		require.ErrorAs(t, err, &cfgErr)
		assert.Contains(t, cfgErr.Message, `is outside the network's subnet 10.10.0.0/24`)
		assert.Equal(t, 14, cfgErr.Location.Line)
	})
}
