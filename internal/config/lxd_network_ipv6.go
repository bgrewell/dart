package config

import (
	"fmt"
	"net"
)

// IPv6 settings for an lxd.networks entry, as LXD's ipv6.address takes them.
const (
	// LxdNetworkIPv6Auto lets LXD pick a random IPv6 /64 for the bridge.
	LxdNetworkIPv6Auto = "auto"
	// LxdNetworkIPv6None gives the bridge no IPv6, so it sends no router
	// advertisements. The default.
	LxdNetworkIPv6None = "none"
)

// validateLxdNetworkIPv6 checks each lxd.networks entry's ipv6 value: auto,
// none, or the bridge's own IPv6 address with a prefix length.
func validateLxdNetworkIPv6(lxd *LxdConfig) error {
	if lxd == nil {
		return nil
	}
	for _, network := range lxd.Networks {
		if network == nil {
			continue
		}
		switch v := network.IPv6; v {
		case "", LxdNetworkIPv6Auto, LxdNetworkIPv6None:
			continue
		default:
			ip, _, err := net.ParseCIDR(v)
			if err != nil || ip.To4() != nil {
				return &ConfigError{
					Message: fmt.Sprintf("lxd network %q: ipv6 must be auto, none, or the bridge's IPv6 address "+
						"with a prefix length such as fd42::1/64 (got %q)", network.Name, v),
					Location: firstLoc(network.IPv6Loc, network.Loc),
				}
			}
		}
	}
	return nil
}

// firstLoc returns the first location that is set.
func firstLoc(locs ...SourceLocation) SourceLocation {
	for _, loc := range locs {
		if loc.Line > 0 {
			return loc
		}
	}
	return SourceLocation{}
}

// nodeNetworkAddress is one ip: an lxd node gives one of its networks.
type nodeNetworkAddress struct {
	node    *NodeConfig
	network string
	ip      net.IP
	text    string
	loc     SourceLocation
}

// lxdNodeAddresses lists the ip: values lxd nodes give their networks.
// Values that are not IP addresses are left to node setup to report.
func lxdNodeAddresses(nodes []*NodeConfig) []nodeNetworkAddress {
	var out []nodeNetworkAddress
	for _, node := range nodes {
		if node == nil || (node.Type != "lxd" && node.Type != "lxd-vm") {
			continue
		}
		entries, _ := node.Options["networks"].([]interface{})
		for i, entry := range entries {
			m, ok := entry.(map[string]interface{})
			if !ok {
				continue
			}
			name, _ := m["name"].(string)
			text, _ := m["ip"].(string)
			ip := net.ParseIP(text)
			if name == "" || ip == nil {
				continue
			}
			var loc SourceLocation
			if i < len(node.NetworkIPLocs) {
				loc = node.NetworkIPLocs[i]
			}
			out = append(out, nodeNetworkAddress{
				node: node, network: name, ip: ip, text: text,
				loc: firstLoc(loc, node.OptionLocs["networks"], node.Loc),
			})
		}
	}
	return out
}

// validateLxdNodeAddresses checks each ip: an lxd node gives one of the
// suite's networks against that network: inside its subnet and not the
// bridge's own address. An IPv6 ip: needs the network to set ipv6 to an
// explicit address, since that is the prefix the ip: must be in.
func validateLxdNodeAddresses(cfg *Configuration) error {
	if cfg.Lxd == nil {
		return nil
	}
	networks := map[string]*LxdNetworkConfig{}
	for _, n := range cfg.Lxd.Networks {
		if n != nil {
			networks[n.Name] = n
		}
	}
	for _, a := range lxdNodeAddresses(cfg.Nodes) {
		network, ok := networks[a.network]
		if !ok {
			// A network outside the suite; LXD checks it
			continue
		}
		fail := func(format string, args ...any) error {
			return &ConfigError{
				Message:  fmt.Sprintf("node %q: ip %s on network %q ", a.node.Name, a.text, a.network) + fmt.Sprintf(format, args...),
				Location: a.loc,
			}
		}

		if a.ip.To4() != nil {
			_, subnet, err := net.ParseCIDR(network.Subnet)
			if err != nil {
				// The subnet itself is reported when the network is created
				continue
			}
			if !subnet.Contains(a.ip) {
				return fail("is outside the network's subnet %s", network.Subnet)
			}
			if gw := net.ParseIP(network.Gateway); gw != nil && gw.Equal(a.ip) {
				return fail("is the network's gateway address")
			}
			continue
		}

		switch network.IPv6 {
		case "", LxdNetworkIPv6None, LxdNetworkIPv6Auto:
			setting := network.IPv6
			if setting == "" {
				setting = "unset, which means none"
			}
			return fail("is IPv6, so the network needs an explicit IPv6 address with a prefix length, "+
				"such as ipv6: fd42::1/64 (ipv6 is %s). With auto LXD picks a random /64, which a fixed "+
				"address can't be inside", setting)
		}
		bridge, prefix, err := net.ParseCIDR(network.IPv6)
		if err != nil {
			continue
		}
		if !prefix.Contains(a.ip) {
			return fail("is outside the network's IPv6 prefix %s", prefix)
		}
		if bridge.Equal(a.ip) {
			return fail("is the network's own IPv6 address (%s)", network.IPv6)
		}
	}
	return nil
}

// resolveLxdNetworkIPv6 sets ipv6 to none on each lxd.networks entry that
// does not set it, so suite bridges have no IPv6 unless asked: a bridge
// with IPv6 sends router advertisements, and a container takes a default
// route from them on every NIC, before its own network config can refuse
// them. It also turns on stateful DHCPv6 for each network an lxd node
// gives an IPv6 ip:, which is how LXD hands that address out.
func resolveLxdNetworkIPv6(cfg *Configuration) {
	if cfg.Lxd == nil {
		return
	}
	stateful := map[string]bool{}
	for _, a := range lxdNodeAddresses(cfg.Nodes) {
		if a.ip.To4() == nil {
			stateful[a.network] = true
		}
	}
	for _, network := range cfg.Lxd.Networks {
		if network == nil {
			continue
		}
		if network.IPv6 == "" {
			network.IPv6 = LxdNetworkIPv6None
		}
		network.StatefulDHCPv6 = stateful[network.Name]
	}
}
