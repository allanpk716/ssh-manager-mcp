package netdetect

import (
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// cgnatRange 是虚拟组网软件常用的专用地址段 100.64.0.0/10。
var cgnatRange = mustPrefix("100.64.0.0/10")

// privateIPv4LANRanges 是物理局域网与虚拟组网软件常用的专用 IPv4 网段；
// 不落在这里的 IPv4 单播地址按公网地址对待。
var privateIPv4LANRanges = []netip.Prefix{
	mustPrefix("10.0.0.0/8"),
	mustPrefix("172.16.0.0/12"),
	mustPrefix("192.168.0.0/16"),
	mustPrefix("100.64.0.0/10"),
}

// dockerBridgeHex 匹配 Docker 自建桥接网络名，例如
// `br-9cc1f59e7e11`。
var dockerBridgeHex = regexp.MustCompile(`^br-[0-9a-f]+$`)

// numberedBridge 匹配 macOS 的 `bridge数字` 网卡名；数字达到 100 及以上
// 的虚拟网卡按设计决定忽略。
var numberedBridge = regexp.MustCompile(`^bridge([0-9]+)$`)

// virtualNamePrefixes 是虚拟组网软件或隧道网卡名的前缀。`wt` 对应
// NetBird，`tailscale` 对应 Tailscale，`zt` 对应 ZeroTier。
var virtualNamePrefixes = []string{"wt", "tailscale", "zt", "utun", "wg", "tun", "tap"}

// ignoredNamePrefixes 是明确不参与登记建议的网卡名前缀。
var ignoredNamePrefixes = []string{
	"docker", "veth", "virbr", "cni", "flannel", "cali", "vmnet", "vboxnet",
}

// virtualDescriptionKeywords 是网卡说明里的虚拟组网软件名。说明文字常
// 带产品名而不是接口名前缀，例如 Windows 的
// `Tailscale Tunnel`。
var virtualDescriptionKeywords = []string{
	"netbird", "tailscale", "zerotier", "wireguard", "wintun",
}

// ClassifyAddresses 把解析结果分类成 physical、virtual 与 ignored。分类
// 只依据固定规则：网卡名、网卡说明、地址段与是否带默认路由；不会因为
// 某个地址恰好登记在某个网络里而改变分类。virtualRanges 是已登记虚拟
// 局域网的网段；utun 网卡的地址既不在 100.64.0.0/10 内、也不落在任何一
// 个已登记虚拟局域网网段内时，按设计决定忽略。
func ClassifyAddresses(obs *Observations, virtualRanges []netip.Prefix) []DetectedAddress {
	var out []DetectedAddress
	for _, iface := range obs.Interfaces {
		for _, address := range iface.addresses {
			ip, err := netip.ParseAddr(address.address)
			if err != nil || !ip.IsValid() {
				continue
			}
			detected := DetectedAddress{
				InterfaceName:  iface.name,
				InterfaceIndex: iface.index,
				Description:    iface.description,
				Address:        address.address,
				PrefixLength:   address.prefixLength,
				Primary:        iface.name == obs.DefaultGatewayInterface,
			}
			switch {
			case ip.IsLoopback() || ip.IsLinkLocalUnicast() || iface.inactive:
				detected.Kind = AddressIgnored
			case ignoredInterface(iface.name, iface.description):
				detected.Kind = AddressIgnored
			default:
				detected.Kind, detected.SoftwareName = classifyVirtualAddress(iface.name, iface.description, ip, virtualRanges)
				if detected.Kind == AddressPhysical && isPublicUnicastAddress(ip) {
					detected.Kind = AddressPublic
				}
			}
			out = append(out, detected)
		}
	}
	return out
}

// isPublicUnicastAddress 判断一个地址是否公网单播地址：IPv4 地址不落在
// 10/8、172.16/12、192.168/16、100.64/10，IPv6 地址不是唯一本地地址；
// 链路本地、回环与多播地址都不算。
func isPublicUnicastAddress(ip netip.Addr) bool {
	if !ip.IsValid() || !ip.IsGlobalUnicast() {
		return false
	}
	if ip.Is4() {
		for _, prefix := range privateIPv4LANRanges {
			if prefix.Contains(ip) {
				return false
			}
		}
		return true
	}
	return !ip.IsPrivate()
}

// ignoredInterface 判断一块网卡是否按设计决定忽略。
func ignoredInterface(name, description string) bool {
	lowerName := strings.ToLower(strings.TrimSpace(name))
	lowerDescription := strings.ToLower(description)
	if lowerName == "" {
		return true
	}
	for _, prefix := range ignoredNamePrefixes {
		if strings.HasPrefix(lowerName, prefix) {
			return true
		}
	}
	if dockerBridgeHex.MatchString(lowerName) {
		return true
	}
	if parts := numberedBridge.FindStringSubmatch(lowerName); parts != nil {
		if number, err := strconv.Atoi(parts[1]); err == nil && number >= 100 {
			return true
		}
	}
	if strings.HasPrefix(lowerName, "vethernet (wsl") ||
		lowerName == "vethernet (default switch)" ||
		strings.HasPrefix(lowerDescription, "vethernet (wsl") ||
		lowerDescription == "vethernet (default switch)" {
		return true
	}
	return false
}

// classifyVirtualAddress 判断地址属于物理、虚拟还是忽略，并尽量给出虚拟
// 组网软件名。
func classifyVirtualAddress(name, description string, ip netip.Addr, virtualRanges []netip.Prefix) (AddressKind, string) {
	lowerName := strings.ToLower(strings.TrimSpace(name))
	lowerDescription := strings.ToLower(description)
	byName := false
	for _, prefix := range virtualNamePrefixes {
		if strings.HasPrefix(lowerName, prefix) {
			byName = true
			break
		}
	}
	for _, keyword := range virtualDescriptionKeywords {
		if strings.Contains(lowerDescription, keyword) {
			byName = true
			break
		}
	}
	byAddress := false
	if !ip.IsValid() {
		return AddressPhysical, ""
	}
	inCGNAT := ip.Is4() && cgnatRange.Contains(ip)
	inRegisteredVirtual := false
	for _, prefix := range virtualRanges {
		if prefix.Contains(ip) {
			inRegisteredVirtual = true
			break
		}
	}
	// 按地址段识别为虚拟地址只看 100.64.0.0/10；已登记虚拟局域网网段
	// 只用于 utun 的例外规则。
	byAddress = inCGNAT
	// utun 是 macOS 的通用隧道网卡：地址不在 100.64.0.0/10、也对不上任
	// 何已登记虚拟局域网网段时，按设计决定忽略而不是登记。
	if strings.HasPrefix(lowerName, "utun") {
		if byAddress || inRegisteredVirtual {
			return AddressVirtual, SoftwareNameUnknown
		}
		return AddressIgnored, ""
	}
	if byName {
		software := softwareForInterface(lowerName, lowerDescription)
		return AddressVirtual, software
	}
	if byAddress {
		return AddressVirtual, SoftwareNameUnknown
	}
	return AddressPhysical, ""
}

// softwareForInterface 按网卡名与网卡说明认虚拟组网软件名。
func softwareForInterface(lowerName, lowerDescription string) string {
	switch {
	case strings.HasPrefix(lowerName, "wt"):
		return "NetBird"
	case strings.HasPrefix(lowerName, "tailscale"):
		return "Tailscale"
	case strings.HasPrefix(lowerName, "zt"):
		return "ZeroTier"
	}
	switch {
	case strings.Contains(lowerDescription, "netbird"):
		return "NetBird"
	case strings.Contains(lowerDescription, "tailscale"):
		return "Tailscale"
	case strings.Contains(lowerDescription, "zerotier"):
		return "ZeroTier"
	}
	return SoftwareNameUnknown
}

// mustPrefix 解析网段；失败时触发 panic，只用于包内的固定常量。
func mustPrefix(value string) netip.Prefix {
	prefix, err := netip.ParsePrefix(value)
	if err != nil {
		panic("netdetect: 固定网段 " + value + " 非法：" + err.Error())
	}
	return prefix
}
