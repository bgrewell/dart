package nodetypes

import (
	"crypto/sha256"
	"fmt"
	"net"

	"github.com/canonical/lxd/shared/api"
	"gopkg.in/yaml.v3"
)

// Cloud-init network-config keys. LXD and Incus servers with the cloud_init
// API extension read cloud-init.network-config, and prefer it over the
// legacy user.network-config, which older servers read instead.
const (
	cloudInitNetworkConfigKey = "cloud-init.network-config"
	legacyNetworkConfigKey    = "user.network-config"
	cloudInitExtension        = "cloud_init"
)

// networkConfigKey picks the key a server reads network-config from.
func networkConfigKey(hasCloudInitExtension bool) string {
	if hasCloudInitExtension {
		return cloudInitNetworkConfigKey
	}
	return legacyNetworkConfigKey
}

// nicDeviceName is the device DART creates for the node's i-th network.
func nicDeviceName(i int) string { return fmt.Sprintf("eth%d", i) }

// generatedMAC derives a stable MAC address for one of DART's NICs, in the
// 00:16:3e range LXD itself uses. It depends on the project, instance and
// device, so the same node gets the same address on every run and nodes in
// parallel suites do not collide.
func generatedMAC(project, instance, device string) string {
	sum := sha256.Sum256([]byte(project + "\x00" + instance + "\x00" + device))
	return fmt.Sprintf("00:16:3e:%02x:%02x:%02x", sum[0], sum[1], sum[2])
}

// netplanNetwork is a netplan v2 network-config in the form LXD documents
// for the network-config key: version and ethernets at the top level.
type netplanNetwork struct {
	Version   int                        `yaml:"version"`
	Ethernets map[string]netplanEthernet `yaml:"ethernets"`
}

type netplanEthernet struct {
	Match          netplanMatch      `yaml:"match"`
	DHCP4          bool              `yaml:"dhcp4"`
	DHCP6          bool              `yaml:"dhcp6,omitempty"`
	AcceptRA       *bool             `yaml:"accept-ra,omitempty"`
	DHCP4Overrides *netplanOverrides `yaml:"dhcp4-overrides,omitempty"`
	DHCP6Overrides *netplanOverrides `yaml:"dhcp6-overrides,omitempty"`
}

// netplanMatch selects the interface an entry applies to, by exactly one
// of name or MAC address.
type netplanMatch struct {
	Name       string `yaml:"name,omitempty"`
	MACAddress string `yaml:"macaddress,omitempty"`
}

// nicMatch picks how the guest's interface for a NIC is found.
//
// A container's interface is a veth that LXD names after the device, so it
// is matched by name. It cannot be matched by MAC: netplan renders a MAC
// match as systemd-networkd's PermanentMACAddress=, and a veth has no
// permanent MAC (ethtool -P reports "not set"), so nothing would match and
// even eth0 would be left unconfigured. A VM's virtio NIC has a permanent
// MAC but a name the guest chooses (enp5s0, enp6s0, ...), so it is matched
// by MAC.
func nicMatch(vm bool, device, mac string) netplanMatch {
	if vm {
		return netplanMatch{MACAddress: mac}
	}
	return netplanMatch{Name: device}
}

type netplanOverrides struct {
	UseRoutes bool `yaml:"use-routes"`
	UseDNS    bool `yaml:"use-dns"`
}

// nicAddressing makes every one of a node's networks get its address.
//
// Cloud images configure only their first NIC, so a second network comes
// up with no address. An ip: on a network is handed out by LXD's DHCP
// server as a static lease, so the guest only needs DHCP on every NIC. For
// an image-based node with two or more networks this returns a cloud-init
// network-config that turns DHCP on for each of them, matched by name in a
// container and by MAC address in a VM (see nicMatch). NICs without a
// hwaddr are given a generated one in devices, for both instance types, so
// a node's MACs are stable from run to run.
//
// The first network is the primary one. The others take no routes and no
// DNS servers from DHCP, so an isolated network cannot replace the default
// route or the resolvers, and ignore IPv6 router advertisements, which
// would otherwise add a default route through them. A later NIC whose ip:
// is IPv6 keeps router advertisements, since it needs them for its on-link
// prefix.
//
// It returns "" when there is nothing to do: an empty instance, which has
// no cloud-init; fewer than two networks; a network-config the node sets
// itself; or a node that replaced one of DART's NICs with its own device
// without a hwaddr, which could not be matched reliably.
func nicAddressing(opts LxdNodeOpts, instance string, devices map[string]map[string]string) (string, error) {
	if opts.emptyInstance() || len(opts.Networks) < 2 {
		return "", nil
	}
	for _, key := range []string{cloudInitNetworkConfigKey, legacyNetworkConfigKey} {
		if _, ok := opts.Config[key]; ok {
			return "", nil
		}
	}

	// Resolve every NIC's MAC before changing any device, so a NIC that
	// cannot be matched leaves the devices as they were
	macs := make([]string, len(opts.Networks))
	for i := range opts.Networks {
		name := nicDeviceName(i)
		dev, ok := devices[name]
		if !ok || dev["type"] != "nic" {
			return "", nil
		}
		if hw := dev["hwaddr"]; hw != "" {
			mac, err := net.ParseMAC(hw)
			if err != nil {
				return "", fmt.Errorf("device %s: invalid hwaddr %q: %w", name, hw, err)
			}
			macs[i] = mac.String()
			continue
		}
		if _, userDevice := opts.Devices[name]; userDevice {
			return "", nil
		}
		macs[i] = generatedMAC(opts.Project, instance, name)
	}

	vm := opts.InstanceType == string(api.InstanceTypeVM)
	cfg := netplanNetwork{Version: 2, Ethernets: map[string]netplanEthernet{}}
	for i, netOpts := range opts.Networks {
		name := nicDeviceName(i)
		if devices[name]["hwaddr"] == "" {
			devices[name]["hwaddr"] = macs[i]
		}
		eth := netplanEthernet{Match: nicMatch(vm, name, macs[i]), DHCP4: true}
		if ip := net.ParseIP(netOpts.Ip); ip != nil && ip.To4() == nil {
			eth.DHCP6 = true
		}
		if i > 0 {
			if !eth.DHCP6 {
				acceptRA := false
				eth.AcceptRA = &acceptRA
			}
			secondary := &netplanOverrides{UseRoutes: false, UseDNS: false}
			eth.DHCP4Overrides = secondary
			if eth.DHCP6 {
				eth.DHCP6Overrides = secondary
			}
		}
		cfg.Ethernets[name] = eth
	}

	out, err := yaml.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("building network-config: %w", err)
	}
	return string(out), nil
}
