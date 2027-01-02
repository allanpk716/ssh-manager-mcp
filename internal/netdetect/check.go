package netdetect

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"ssh-manager-mcp/internal/models"
)

// RegistrationIssueCode 是登记检查问题的种类代号。
type RegistrationIssueCode string

const (
	// IssueInvalidAddress 表示地址栏写了说明文字或不是合法的 IP 与域名。
	IssueInvalidAddress RegistrationIssueCode = "invalid-address"
	// IssueAddressOutsideNetwork 表示登记地址不在所属网络的网段内。
	IssueAddressOutsideNetwork RegistrationIssueCode = "address-outside-network"
	// IssueDuplicateAddress 表示同一台机器的同一地址登记在两个网络。
	IssueDuplicateAddress RegistrationIssueCode = "duplicate-address"
	// IssueAddressBelongsToOtherNetwork 表示登记地址落在另一个已登记网络
	// 的网段内。
	IssueAddressBelongsToOtherNetwork RegistrationIssueCode = "address-belongs-to-other-network"
	// IssueDeviceWithoutNetworkOrSite 表示机器既没有网络也没有地点。
	IssueDeviceWithoutNetworkOrSite RegistrationIssueCode = "device-without-network-or-site"
	// IssueEntryAddressInNetwork 表示机器没有网络，但服务器条目地址落在
	// 已登记网段内。
	IssueEntryAddressInNetwork RegistrationIssueCode = "device-entry-address-in-network"
)

// RegistrationIssue 是不登录服务器也能发现的一条登记问题。Action 写清楚
// 建议使用者怎么处理；SuggestionID 指向可以直接执行的登记建议，没有对
// 应建议时为空。
type RegistrationIssue struct {
	Code         RegistrationIssueCode
	Title        string
	Action       string
	DeviceID     string
	DeviceName   string
	NetworkID    string
	NetworkName  string
	Address      string
	SuggestionID string
}

// CheckRegistration 是纯函数：只读登记视图，找出登记里明显有问题的地方。
// 不登录服务器、不写存储、不做网络探测。
func CheckRegistration(view RegistrationView) []RegistrationIssue {
	index := newViewIndex(view)
	var issues []RegistrationIssue
	for _, device := range view.Devices {
		issues = append(issues, deviceIssues(device, index)...)
	}
	sort.Slice(issues, func(i, j int) bool {
		if issues[i].DeviceName != issues[j].DeviceName {
			return issues[i].DeviceName < issues[j].DeviceName
		}
		if issuePriority(issues[i].Code) != issuePriority(issues[j].Code) {
			return issuePriority(issues[i].Code) < issuePriority(issues[j].Code)
		}
		return issues[i].Address < issues[j].Address
	})
	return issues
}

// issuePriority 按对使用者最有用的顺序排列问题。
func issuePriority(code RegistrationIssueCode) int {
	switch code {
	case IssueInvalidAddress:
		return 1
	case IssueDuplicateAddress:
		return 2
	case IssueAddressBelongsToOtherNetwork:
		return 3
	case IssueAddressOutsideNetwork:
		return 4
	case IssueEntryAddressInNetwork:
		return 5
	case IssueDeviceWithoutNetworkOrSite:
		return 6
	default:
		return 7
	}
}

// deviceIssues 检查一台设备的登记。同一台机器的同一个地址只报最有用的一
// 条问题；不同地址的问题可以分别保留。
func deviceIssues(device *models.Device, index *viewIndex) []RegistrationIssue {
	type chosenIssue struct {
		priority int
		issue    RegistrationIssue
	}
	seenAddresses := make(map[string][]*models.NetworkMembership)
	for _, membership := range device.Memberships {
		if index.networkForID(membership.NetworkID) == nil {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(membership.Address))
		seenAddresses[key] = append(seenAddresses[key], membership)
	}
	issuesByAddress := make(map[string]chosenIssue)
	for _, memberships := range seenAddresses {
		issue, priority := addressIssueFor(device, memberships, index)
		if issue.Code == "" {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(issue.Address))
		if previous := issuesByAddress[key]; previous.issue.Code == "" || priority < previous.priority {
			issuesByAddress[key] = chosenIssue{priority: priority, issue: issue}
		}
	}
	var issues []RegistrationIssue
	for _, chosen := range issuesByAddress {
		issues = append(issues, chosen.issue)
	}
	if len(issuesByAddress) > 0 {
		return issues
	}
	// 机器已经登记在任何一个物理局域网里时，不再按服务器条目地址提示
	// 「没有登记网络、登录地址落在某网段」：它可能是经另一台机器端口转
	// 发登录，或者确实不在那个网段。
	if len(device.Memberships) == 0 && !deviceRegisteredInPhysicalNetwork(device, index) {
		if network := entryAddressNetwork(index, device.ID); network != nil {
			issues = append(issues, RegistrationIssue{
				Code:        IssueEntryAddressInNetwork,
				Title:       fmt.Sprintf("「%s」没有登记网络，但它的登录地址落在「%s」的网段 %s 内", device.Name, network.Name, network.NetworkRange),
				Action:      "登录这台机器核对后，把登录它用的地址登记到对应网络里。",
				DeviceID:    device.ID,
				DeviceName:  device.Name,
				NetworkID:   network.ID,
				NetworkName: network.Name,
			})
			return issues
		}
		if device.SiteID == "" {
			if !deviceHasServerEntry(index, device.ID) && !deviceProvidesSharedStorage(index, device.ID) {
				return nil
			}
			issues = append(issues, RegistrationIssue{
				Code:       IssueDeviceWithoutNetworkOrSite,
				Title:      fmt.Sprintf("「%s」没有登记任何网络，也没有登记地点", device.Name),
				Action:     "登录这台机器识别地址，或先登记地点，再补充所在局域网。",
				DeviceID:   device.ID,
				DeviceName: device.Name,
			})
		}
	}
	return issues
}

// deviceRegisteredInPhysicalNetwork 判断设备是否已登记在任何一个物理局
// 域网里。
func deviceRegisteredInPhysicalNetwork(device *models.Device, index *viewIndex) bool {
	for _, membership := range device.Memberships {
		if membership == nil {
			continue
		}
		if network := index.networkForID(membership.NetworkID); network != nil {
			if network.Type == models.NetworkPhysical {
				return true
			}
			continue
		}
		if membership.NetworkType == models.NetworkPhysical {
			return true
		}
	}
	return false
}

// addressIssueFor 按优先级给一个地址生成一条最有用的问题：地址不合法、同
// 一地址写在两个网络、地址属于另一个已登记网络、地址不在当前网络网段。
func addressIssueFor(
	device *models.Device, memberships []*models.NetworkMembership, index *viewIndex,
) (RegistrationIssue, int) {
	first := memberships[0]
	network := index.networkForID(first.NetworkID)
	if network == nil {
		return RegistrationIssue{}, 0
	}
	address := strings.TrimSpace(first.Address)
	base := RegistrationIssue{
		DeviceID: device.ID, DeviceName: device.Name,
		NetworkID: network.ID, NetworkName: network.Name,
		Address: address,
	}
	if !ValidRegistrationAddress(address) {
		issue := base
		issue.Code = IssueInvalidAddress
		issue.Title = fmt.Sprintf("「%s」在「%s」里的地址「%s」不是合法的 IP 或域名", device.Name, network.Name, address)
		issue.Action = "把说明文字移到备注里，地址栏只写 IP 或域名；这条登记建议删除。"
		issue.SuggestionID = "remove-address:" + device.Name + ":" + network.ID + ":" + address
		return issue, 1
	}
	if len(memberships) >= 2 {
		networkNames := make([]string, 0, len(memberships))
		for _, membership := range memberships {
			networkNames = append(networkNames, membership.NetworkName)
		}
		sort.Strings(networkNames)
		issue := base
		issue.Code = IssueDuplicateAddress
		issue.Title = fmt.Sprintf("「%s」的地址 %s 同时写在网络 %s 里", device.Name, address, strings.Join(networkNames, "、"))
		issue.Action = "保留地址真正所在网络里的那一条，删除重复登记的另一条。"
		return issue, 2
	}
	addr, addrErr := netip.ParseAddr(address)
	if addrErr != nil {
		return RegistrationIssue{}, 0
	}
	if other := containingNetworkName(index, addr, network.ID); other != "" {
		issue := base
		issue.Code = IssueAddressBelongsToOtherNetwork
		issue.Title = fmt.Sprintf("「%s」登记在「%s」里的地址 %s 属于网络「%s」的网段", device.Name, network.Name, address, other)
		issue.Action = "核对这台机器实际在哪个局域网，把登记移到对应网络。"
		return issue, 3
	}
	if prefix, err := netip.ParsePrefix(network.NetworkRange); err == nil && !prefix.Masked().Contains(addr) {
		issue := base
		issue.Code = IssueAddressOutsideNetwork
		issue.Title = fmt.Sprintf("「%s」登记在「%s」里的地址 %s 不在网络网段 %s 内", device.Name, network.Name, address, network.NetworkRange)
		issue.Action = "核对这台机器实际在哪个局域网，把登记移到对应网络。"
		return issue, 4
	}
	return RegistrationIssue{}, 0
}

// deviceHasServerEntry 判断一台设备有没有可登录的服务器登记。
func deviceHasServerEntry(index *viewIndex, deviceID string) bool {
	for _, server := range index.view.Servers {
		if server.DeviceID == deviceID {
			return true
		}
	}
	return false
}

// deviceProvidesSharedStorage 判断一台设备是不是共享存储的提供方。
func deviceProvidesSharedStorage(index *viewIndex, deviceID string) bool {
	for _, providerID := range index.view.SharedStorageProviderDeviceIDs {
		if providerID == deviceID {
			return true
		}
	}
	return false
}

// containingNetworkName 找网段包含这个地址、且不是当前网络的其他网络名。
func containingNetworkName(index *viewIndex, addr netip.Addr, excludeNetworkID string) string {
	var names []string
	for _, network := range index.view.Networks {
		if network.ID == excludeNetworkID {
			continue
		}
		prefix, err := netip.ParsePrefix(network.NetworkRange)
		if err != nil {
			continue
		}
		if prefix.Masked().Contains(addr) {
			names = append(names, network.Name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return names[0]
}

// entryAddressNetwork 找设备的服务器条目 IP 地址唯一落在的一个物理局域
// 网段。
func entryAddressNetwork(index *viewIndex, deviceID string) *models.Network {
	var host string
	for _, server := range index.view.Servers {
		if server.DeviceID != deviceID {
			continue
		}
		if _, err := netip.ParseAddr(server.Host); err == nil {
			host = server.Host
			break
		}
	}
	if host == "" {
		return nil
	}
	var matches []*models.Network
	for _, network := range index.view.Networks {
		if network.Type != models.NetworkPhysical {
			continue
		}
		if prefix, ok := networkPrefix(network); ok && addressInPrefix(host, prefix) {
			matches = append(matches, network)
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	return nil
}
