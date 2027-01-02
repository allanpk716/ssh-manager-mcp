package netdetect

import (
	"net/netip"
	"testing"
)

func TestClassifyAddresses(t *testing.T) {
	obs := &Observations{
		DefaultGateway:          "192.168.60.1",
		DefaultGatewayInterface: "en0",
		Interfaces: []observedInterface{
			{name: "lo", addresses: []observedAddress{{address: "127.0.0.1", prefixLength: 8}}},
			{name: "en0", addresses: []observedAddress{{address: "192.168.60.137", prefixLength: 24}}},
			{name: "en1", addresses: []observedAddress{{address: "192.168.60.138", prefixLength: 24}}},
			{name: "utun8", addresses: []observedAddress{{address: "100.90.176.28", prefixLength: 8}}},
			{name: "utun9", addresses: []observedAddress{{address: "10.80.80.5", prefixLength: 24}}},
			{name: "wt0", addresses: []observedAddress{{address: "100.90.221.77", prefixLength: 16}}},
			{name: "tailscale0", addresses: []observedAddress{{address: "100.64.0.5", prefixLength: 10}}},
			{name: "zt0", addresses: []observedAddress{{address: "172.30.1.5", prefixLength: 24}}},
			{name: "docker0", addresses: []observedAddress{{address: "172.17.0.1", prefixLength: 16}}},
			{name: "br-9cc1f59e7e11", addresses: []observedAddress{{address: "10.210.1.1", prefixLength: 24}}},
			{name: "br-lan", addresses: []observedAddress{{address: "192.168.60.1", prefixLength: 24}}},
			{name: "vmbr1", addresses: []observedAddress{{address: "10.80.80.1", prefixLength: 24}}},
			{name: "bridge100", addresses: []observedAddress{{address: "192.168.60.99", prefixLength: 24}}},
			{name: "en5", inactive: true, addresses: []observedAddress{{address: "192.168.60.98", prefixLength: 24}}},
			{name: "en6", addresses: []observedAddress{{address: "169.254.100.5", prefixLength: 24}}},
			{name: "veth0", addresses: []observedAddress{{address: "10.1.0.1", prefixLength: 24}}},
			{name: "vmnet8", addresses: []observedAddress{{address: "172.16.87.1", prefixLength: 24}}},
			{name: "vboxnet0", addresses: []observedAddress{{address: "192.168.56.1", prefixLength: 24}}},
			{name: "en2", addresses: []observedAddress{{address: "203.0.113.5", prefixLength: 24}}},
			{name: "en3", addresses: []observedAddress{{address: "2001:db8::1", prefixLength: 64}}},
		},
	}
	// 172.30.1.0/24 是已登记 ZeroTier 网段，zt0 之外的 utun 也可以按已登
	// 记虚拟局域网网段识别为虚拟地址。
	virtualRanges := []netip.Prefix{mustPrefix("172.30.0.0/16")}
	addresses := ClassifyAddresses(obs, virtualRanges)
	byInterface := make(map[string]DetectedAddress)
	for _, address := range addresses {
		byInterface[address.InterfaceName] = address
	}
	assertKind(t, byInterface, "en0", AddressPhysical, "普通网卡")
	if !byInterface["en0"].Primary {
		t.Errorf("en0 是默认路由网卡，应标记 Primary")
	}
	if byInterface["en1"].Primary {
		t.Errorf("en1 不是默认路由网卡，不应标记 Primary")
	}
	assertKind(t, byInterface, "lo", AddressIgnored, "回环")
	assertKind(t, byInterface, "en5", AddressIgnored, "未连接网卡")
	assertKind(t, byInterface, "en6", AddressIgnored, "自动专用地址")
	assertKind(t, byInterface, "utun8", AddressVirtual, "NetBird 地址段")
	if byInterface["utun8"].SoftwareName != SoftwareNameUnknown {
		t.Errorf("utun8 软件名 = %q，想要 %q", byInterface["utun8"].SoftwareName, SoftwareNameUnknown)
	}
	assertKind(t, byInterface, "utun9", AddressIgnored, "既不在 100.64.0.0/10 也对不上已登记虚拟网段的 utun")
	assertKind(t, byInterface, "wt0", AddressVirtual, "NetBird 网卡名")
	if byInterface["wt0"].SoftwareName != "NetBird" {
		t.Errorf("wt0 软件名 = %q，想要 NetBird", byInterface["wt0"].SoftwareName)
	}
	assertKind(t, byInterface, "tailscale0", AddressVirtual, "Tailscale 网卡名")
	if byInterface["tailscale0"].SoftwareName != "Tailscale" {
		t.Errorf("tailscale0 软件名 = %q，想要 Tailscale", byInterface["tailscale0"].SoftwareName)
	}
	assertKind(t, byInterface, "zt0", AddressVirtual, "ZeroTier 网卡名")
	assertKind(t, byInterface, "docker0", AddressIgnored, "Docker 网桥")
	assertKind(t, byInterface, "br-9cc1f59e7e11", AddressIgnored, "Docker 自建网桥")
	assertKind(t, byInterface, "br-lan", AddressPhysical, "路由器局域网网桥")
	assertKind(t, byInterface, "vmbr1", AddressPhysical, "虚拟机私网网桥")
	assertKind(t, byInterface, "bridge100", AddressIgnored, "bridge100 及以上")
	assertKind(t, byInterface, "veth0", AddressIgnored, "虚拟网卡对")
	assertKind(t, byInterface, "vmnet8", AddressIgnored, "VMware 虚拟网卡")
	assertKind(t, byInterface, "vboxnet0", AddressIgnored, "VirtualBox 虚拟网卡")
	assertKind(t, byInterface, "en2", AddressPublic, "公网单播地址")
	assertKind(t, byInterface, "en3", AddressPublic, "IPv6 公网单播地址")
}

func TestClassifyAddressesWindowsVirtualEthernet(t *testing.T) {
	obs := &Observations{
		Interfaces: []observedInterface{
			{name: "vEthernet (WSL)", description: "WSL Hyper-V Virtual Adapter", addresses: []observedAddress{{address: "172.29.32.1", prefixLength: 20}}},
			{name: "vEthernet (Default Switch)", description: "Hyper-V Virtual Ethernet Adapter", addresses: []observedAddress{{address: "172.31.16.1", prefixLength: 20}}},
			{name: "以太网", description: "Realtek PCIe GbE Family Controller", addresses: []observedAddress{{address: "192.168.60.235", prefixLength: 24}}},
			{name: "NetBird", description: "NetBird Tunneler", addresses: []observedAddress{{address: "100.90.212.206", prefixLength: 16}}},
		},
	}
	addresses := ClassifyAddresses(obs, nil)
	byName := make(map[string]DetectedAddress)
	for _, address := range addresses {
		byName[address.InterfaceName] = address
	}
	assertKind(t, byName, "vEthernet (WSL)", AddressIgnored, "Windows WSL 虚拟网卡")
	assertKind(t, byName, "vEthernet (Default Switch)", AddressIgnored, "Windows 默认交换机")
	assertKind(t, byName, "以太网", AddressPhysical, "Windows 物理网卡")
	assertKind(t, byName, "NetBird", AddressVirtual, "按说明识别的 NetBird")
	if byName["NetBird"].SoftwareName != "NetBird" {
		t.Errorf("按说明识别的软件名 = %q，想要 NetBird", byName["NetBird"].SoftwareName)
	}
}

func assertKind(t *testing.T, addresses map[string]DetectedAddress, name string, want AddressKind, why string) {
	t.Helper()
	address, ok := addresses[name]
	if !ok {
		t.Errorf("没有分类到网卡 %s", name)
		return
	}
	if address.Kind != want {
		t.Errorf("网卡 %s（%s）分类 = %q，想要 %q", name, why, address.Kind, want)
	}
}
