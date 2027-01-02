package netdetect

import (
	"net/netip"
	"strconv"
	"strings"

	"ssh-manager-mcp/internal/models"
)

// observedAddress 是解析系统工具输出得到的一个 IPv4 地址与前缀长度。
type observedAddress struct {
	address      string
	prefixLength int
}

// observedInterface 是解析得到的一块网卡及其地址。inactive 表示 ifconfig
// 报告这块网卡未连接。
type observedInterface struct {
	name        string
	index       string
	description string
	inactive    bool
	addresses   []observedAddress
}

// Observations 是一次固定识别命令输出的解析结果，尚未做地址分类。
type Observations struct {
	Interfaces              []observedInterface
	DefaultGateway          string
	DefaultGatewayInterface string
	GatewayMACs             map[string]string
	Notes                   []string
}

// section 是输出协议中的一段：begin 标记与 end 标记之间的系统工具原文。
type section struct {
	name  string
	lines []string
}

// ParseDetectOutput 解析固定识别命令的标准输出，得到网卡、地址、默认
// 网关与网关硬件地址。解析容错：不认识的行直接忽略；控制台输出包含非
// 法 UTF-8 时仍按字段切分，不让整次识别失败。
func ParseDetectOutput(shell models.ShellType, output string) *Observations {
	obs := &Observations{GatewayMACs: map[string]string{}}
	for _, part := range splitSections(output) {
		switch part.name {
		case sectionIPAddr:
			parseIPAddrSection(part.lines, obs)
		case sectionIPRoute:
			parseIPRouteSection(part.lines, obs)
		case sectionIPNeigh:
			parseIPNeighSection(part.lines, obs)
		case sectionIfconfig:
			parseIfconfigSection(part.lines, obs)
		case sectionRoute:
			parseRouteSection(part.lines, obs)
		case sectionArp:
			parseArpSection(part.lines, obs)
		case sectionWinAddr:
			parseWindowsAddrSection(part.lines, obs)
		case sectionWinRoute:
			parseWindowsRouteSection(part.lines, obs)
		case sectionWinNeigh:
			parseWindowsNeighborSection(part.lines, obs)
		}
	}
	return obs
}

// splitSections 按输出协议的 begin/end 标记切段。标记行本身不进入段内
// 容；没有对应 begin 的 end 标记与出现在段外的行都被忽略。
func splitSections(output string) []section {
	var (
		sections []section
		current  *section
	)
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(line)
		fields := strings.Fields(trimmed)
		if len(fields) >= 3 && fields[0] == OutputMarker && fields[2] == "begin" {
			sections = append(sections, section{name: fields[1]})
			current = &sections[len(sections)-1]
			continue
		}
		if len(fields) >= 3 && fields[0] == OutputMarker && fields[2] == "end" {
			current = nil
			continue
		}
		if current != nil && trimmed != "" {
			current.lines = append(current.lines, line)
		}
	}
	return sections
}

// parseIPAddrSection 解析 `ip -o -4 address show` 输出。每行形如
// `2: eno2    inet 172.26.200.81/24 ...`；行尾可能带有转义的反斜杠与
// 地址有效期，解析只取序号、接口名与 inet 字段。
func parseIPAddrSection(lines []string, obs *Observations) {
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 4 || fields[2] != "inet" {
			continue
		}
		address, prefix, ok := splitIPPrefix(fields[3])
		if !ok {
			continue
		}
		addObservedAddress(obs, fields[1], "", address, prefix)
	}
}

// parseIPRouteSection 解析 `ip -4 route show` 输出，取默认路由的网关与
// 网卡。形如 `default via 172.26.200.1 dev eno2 proto static`。
func parseIPRouteSection(lines []string, obs *Observations) {
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "default" {
			continue
		}
		index := 1
		if fields[1] == "via" {
			if len(fields) < 3 {
				continue
			}
			if parseAddrOK(fields[2]) {
				obs.DefaultGateway = fields[2]
			}
			index = 3
		}
		for i := index; i+1 < len(fields); i++ {
			if fields[i] == "dev" {
				obs.DefaultGatewayInterface = fields[i+1]
				break
			}
		}
	}
}

// parseIPNeighSection 解析 `ip -4 neigh show` 输出。形如
// `172.26.200.1 dev eno2 lladdr 02:00:5e:3b:49:76 REACHABLE`。
func parseIPNeighSection(lines []string, obs *Observations) {
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 || !parseAddrOK(fields[0]) {
			continue
		}
		for i := 1; i+1 < len(fields); i++ {
			if fields[i] != "lladdr" {
				continue
			}
			if mac := NormalizeMAC(fields[i+1]); mac != "" {
				obs.GatewayMACs[fields[0]] = mac
			}
		}
	}
}

// parseIfconfigSection 解析 net-tools、busybox 与 macOS 三种 ifconfig 输
// 出。顶格行开始一块新网卡；缩进行里找 inet 地址与网络掩码。网络掩码支
// 持点分十进制与 0x 十六进制两种写法，busybox 的 `inet addr:` 与
// `Mask:` 也一并支持。
func parseIfconfigSection(lines []string, obs *Observations) {
	var current *observedInterface
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' {
			name := interfaceNameFromHeader(line)
			if name == "" {
				current = nil
				continue
			}
			current = findOrCreateInterface(obs, name)
			continue
		}
		if current == nil {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if strings.Contains(trimmed, "status: inactive") {
			current.inactive = true
		}
		fields := strings.Fields(trimmed)
		for index, field := range fields {
			if field != "inet" || index+1 >= len(fields) {
				continue
			}
			address := strings.TrimSpace(fields[index+1])
			if strings.HasPrefix(address, "addr:") {
				address = strings.TrimPrefix(address, "addr:")
			}
			if !parseAddrOK(address) {
				continue
			}
			prefix, ok := prefixFromIfconfigLine(fields[index+1:])
			if !ok {
				obs.Notes = append(obs.Notes, "网卡 "+current.name+" 的地址 "+address+" 读不出网络掩码")
				continue
			}
			addObservedAddress(obs, current.name, "", address, prefix)
		}
	}
}

// interfaceNameFromHeader 从 ifconfig 顶格行取网卡名，去掉冒号与别名后
// 缀。busybox 的 `eth0      Link encap:...` 同样取第一个字段。
func interfaceNameFromHeader(line string) string {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return ""
	}
	name := fields[0]
	if colon := strings.Index(name, ":"); colon > 0 {
		name = name[:colon]
	}
	return name
}

// prefixFromIfconfigLine 从 inet 地址之后的字段里找网络掩码并换算前缀
// 长度。支持 `netmask 0xffffff00`、`netmask 255.255.255.0` 与 busybox
// 的 `Mask:255.255.255.0`。
func prefixFromIfconfigLine(fields []string) (int, bool) {
	for index, field := range fields {
		value := ""
		switch {
		case field == "netmask" && index+1 < len(fields):
			value = fields[index+1]
		case strings.HasPrefix(field, "Mask:"):
			value = strings.TrimPrefix(field, "Mask:")
		case strings.HasPrefix(field, "mask:"):
			value = strings.TrimPrefix(field, "mask:")
		}
		if value == "" {
			continue
		}
		if prefix, ok := prefixFromMask(value); ok {
			return prefix, true
		}
	}
	return 0, false
}

// prefixFromMask 把网络掩码换算成前缀长度。支持点分十进制与 0x 开头的
// 十六进制写法；非法或掩码位不连续时返回 false。
func prefixFromMask(mask string) (int, bool) {
	if strings.HasPrefix(mask, "0x") || strings.HasPrefix(mask, "0X") {
		value, err := strconv.ParseUint(mask[2:], 16, 32)
		if err != nil {
			return 0, false
		}
		return bitsInMask(uint32(value))
	}
	addr, err := netip.ParseAddr(mask)
	if err != nil || !addr.Is4() {
		return 0, false
	}
	raw := addr.As4()
	value := uint32(raw[0])<<24 | uint32(raw[1])<<16 | uint32(raw[2])<<8 | uint32(raw[3])
	return bitsInMask(value)
}

// bitsInMask 统计掩码里连续 1 的个数；掩码位不连续时返回 false。
func bitsInMask(mask uint32) (int, bool) {
	if mask == 0 {
		return 0, false
	}
	inverted := ^mask
	if inverted&(inverted+1) != 0 {
		return 0, false
	}
	prefix := 0
	for bit := uint32(0x80000000); bit&mask != 0; bit >>= 1 {
		prefix++
	}
	return prefix, true
}

// parseRouteSection 解析 macOS 与 Linux 的 netstat 路由表以及 busybox 的
// `route -n` 输出，取默认路由。两种格式的网关都在第二个字段，网卡在最
// 后一个字段。
func parseRouteSection(lines []string, obs *Observations) {
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if fields[0] != "default" && fields[0] != "0.0.0.0" {
			continue
		}
		if strings.EqualFold(fields[0], "Destination") {
			continue
		}
		gateway, gatewayErr := netip.ParseAddr(fields[1])
		if gatewayErr != nil || !gateway.IsValid() || gateway.IsUnspecified() {
			continue
		}
		obs.DefaultGateway = fields[1]
		obs.DefaultGatewayInterface = fields[len(fields)-1]
	}
}

// parseArpSection 解析 `arp -an` 与 `arp -a` 输出。两种格式都形如
// `? (192.168.60.1) at 2:0:5e:5:0:39 on en0`；macOS 可能把硬件地址
// 的某一位省略成一位十六进制，NormalizeMAC 负责补齐后再比较。
func parseArpSection(lines []string, obs *Observations) {
	for _, line := range lines {
		open := strings.Index(line, "(")
		closeParen := strings.Index(line, ")")
		if open < 0 || closeParen <= open+1 {
			continue
		}
		address := strings.TrimSpace(line[open+1 : closeParen])
		if !parseAddrOK(address) {
			continue
		}
		rest := line[closeParen+1:]
		at := strings.Index(rest, " at ")
		if at < 0 {
			continue
		}
		tail := strings.Fields(strings.TrimSpace(rest[at+4:]))
		if len(tail) == 0 {
			continue
		}
		if mac := NormalizeMAC(tail[0]); mac != "" {
			obs.GatewayMACs[address] = mac
		}
	}
}

// parseWindowsAddrSection 解析固定 PowerShell 脚本输出的
// `ADDR|序号|接口名|地址|前缀长度|接口说明` 行。输出已设为 UTF-8；个别
// 行仍含非法字节时按字段切分容错处理。
func parseWindowsAddrSection(lines []string, obs *Observations) {
	for _, line := range lines {
		fields := strings.Split(line, "|")
		if len(fields) < 6 || fields[0] != "ADDR" {
			continue
		}
		address := strings.TrimSpace(fields[3])
		if !parseAddrOK(address) {
			continue
		}
		prefix, err := strconv.Atoi(strings.TrimSpace(fields[4]))
		if err != nil || prefix < 0 || prefix > 32 {
			continue
		}
		iface := findOrCreateInterface(obs, strings.TrimSpace(fields[2]))
		iface.index = strings.TrimSpace(fields[1])
		addObservedAddress(obs, iface.name, strings.TrimSpace(fields[5]), address, prefix)
	}
}

// parseWindowsRouteSection 解析固定 PowerShell 脚本输出的
// `GW|接口名|网关` 行，取第一条默认路由。
func parseWindowsRouteSection(lines []string, obs *Observations) {
	for _, line := range lines {
		fields := strings.Split(line, "|")
		if len(fields) < 3 || fields[0] != "GW" {
			continue
		}
		gateway := strings.TrimSpace(fields[2])
		if !parseAddrOK(gateway) {
			continue
		}
		obs.DefaultGateway = gateway
		obs.DefaultGatewayInterface = strings.TrimSpace(fields[1])
		break
	}
}

// parseWindowsNeighborSection 解析固定 PowerShell 脚本输出的
// `MAC|网关地址|硬件地址` 行。硬件地址可能用连字符分隔，同样先规范化。
func parseWindowsNeighborSection(lines []string, obs *Observations) {
	for _, line := range lines {
		fields := strings.Split(line, "|")
		if len(fields) < 3 || fields[0] != "MAC" {
			continue
		}
		address := strings.TrimSpace(fields[1])
		if !parseAddrOK(address) {
			continue
		}
		if mac := NormalizeMAC(fields[2]); mac != "" {
			obs.GatewayMACs[address] = mac
		}
	}
}

// addObservedAddress 把一个地址挂到网卡上；同一网卡上重复出现的地址只
// 保留一条。
func addObservedAddress(obs *Observations, interfaceName, description, address string, prefix int) {
	iface := findOrCreateInterface(obs, interfaceName)
	if iface.description == "" {
		iface.description = description
	}
	for _, existing := range iface.addresses {
		if existing.address == address {
			return
		}
	}
	iface.addresses = append(iface.addresses, observedAddress{address: address, prefixLength: prefix})
}

// findOrCreateInterface 按网卡名查找解析结果；不存在时新加一块。网卡名
// 按小写比较合并，避免 Windows 与 macOS 的大小写差异造成重复网卡。
func findOrCreateInterface(obs *Observations, name string) *observedInterface {
	trimmed := strings.TrimSpace(name)
	lower := strings.ToLower(trimmed)
	for index := range obs.Interfaces {
		if strings.ToLower(obs.Interfaces[index].name) == lower {
			return &obs.Interfaces[index]
		}
	}
	obs.Interfaces = append(obs.Interfaces, observedInterface{name: trimmed})
	return &obs.Interfaces[len(obs.Interfaces)-1]
}

// splitIPPrefix 拆开 `172.26.200.81/24` 形式的地址与前缀长度。
func splitIPPrefix(value string) (string, int, bool) {
	address, prefixText, found := strings.Cut(value, "/")
	if !found {
		return "", 0, false
	}
	if !parseAddrOK(address) {
		return "", 0, false
	}
	prefix, err := strconv.Atoi(prefixText)
	if err != nil || prefix < 0 || prefix > 32 {
		return "", 0, false
	}
	return address, prefix, true
}

// parseAddrOK 判断一个字段是不是合法 IP 地址。
func parseAddrOK(value string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(value))
	return err == nil && addr.IsValid()
}

// NormalizeMAC 把各种硬件地址写法规范化成小写、冒号分隔、每段两位十六
// 进制。输入可能用冒号或连字符分隔，也可能像 macOS 的 arp 输出一样省略
// 前导零；非法输入返回空串。
func NormalizeMAC(value string) string {
	normalized := strings.Map(func(r rune) rune {
		if r == '-' || r == '.' {
			return ':'
		}
		return r
	}, strings.TrimSpace(strings.ToLower(value)))
	parts := strings.Split(normalized, ":")
	if len(parts) < 2 {
		return ""
	}
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" || len(part) > 2 {
			return ""
		}
		number, err := strconv.ParseUint(part, 16, 16)
		if err != nil {
			return ""
		}
		out = append(out, strconv.FormatUint(number, 16))
	}
	return joinMACParts(out)
}

// joinMACParts 把每段补齐两位后用冒号连接。
func joinMACParts(parts []string) string {
	for index, part := range parts {
		for len(part) < 2 {
			part = "0" + part
		}
		parts[index] = part
	}
	return strings.Join(parts, ":")
}
