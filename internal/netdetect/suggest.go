package netdetect

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"ssh-manager-mcp/internal/models"
)

// LinkPair 表示一条已登记的网络互通关系：FromNetworkID 里的机器可以直
// 接连到 ToNetworkID 里的地址。
type LinkPair struct {
	FromNetworkID string
	ToNetworkID   string
}

// RegistrationView 是一次整理面对的登记视图。纯函数只读这个视图；命令
// 行与网页页面负责从存储或应用后的投影构造这个视图。
type RegistrationView struct {
	Networks []*models.Network
	Sites    []*models.Site
	Devices  []*models.Device
	Servers  []*models.Server
	Links    []LinkPair
	// SharedStorageProviderDeviceIDs 是提供共享存储的设备；互通检查对这些
	// 设备额外测试 445 端口。
	SharedStorageProviderDeviceIDs []string
	// suggestedNetworkIDs 是这次整理里由新建局域网建议补进来的网络标识
	// 符，只用于判断「只有一台机器」规则是否适用于本次建议新建的网络。
	suggestedNetworkIDs map[string]bool
}

// isSuggestedNetwork 判断网络是不是这次整理里建议新建的。
func (v RegistrationView) isSuggestedNetwork(networkID string) bool {
	return v.suggestedNetworkIDs[networkID] || strings.HasPrefix(networkID, "create-network:")
}

// joinSentences 把多句理由拼成一段：去掉空句，并给没有句末标点的句子补
// 上句号，避免相邻两句粘在一起。
func joinSentences(parts ...string) string {
	var builder strings.Builder
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !strings.HasSuffix(part, "。") && !strings.HasSuffix(part, "！") && !strings.HasSuffix(part, "？") {
			part += "。"
		}
		builder.WriteString(part)
	}
	return builder.String()
}

// viewIndex 是登记视图的查找索引。
type viewIndex struct {
	view         RegistrationView
	networksByID map[string]*models.Network
	devicesByID  map[string]*models.Device
	sitesByID    map[string]*models.Site
	sitesByName  map[string]*models.Site
	memberships  map[string]map[string]*models.NetworkMembership
}

func newViewIndex(view RegistrationView) *viewIndex {
	index := &viewIndex{
		view:         view,
		networksByID: make(map[string]*models.Network, len(view.Networks)),
		devicesByID:  make(map[string]*models.Device, len(view.Devices)),
		sitesByID:    make(map[string]*models.Site, len(view.Sites)),
		sitesByName:  make(map[string]*models.Site, len(view.Sites)),
		memberships:  make(map[string]map[string]*models.NetworkMembership),
	}
	for _, network := range view.Networks {
		index.networksByID[network.ID] = network
	}
	for _, site := range view.Sites {
		index.sitesByID[site.ID] = site
		if previous := index.sitesByName[site.Name]; previous == nil {
			index.sitesByName[site.Name] = site
		}
	}
	for _, device := range view.Devices {
		index.devicesByID[device.ID] = device
		byNetwork := make(map[string]*models.NetworkMembership, len(device.Memberships))
		for _, membership := range device.Memberships {
			byNetwork[membership.NetworkID] = membership
		}
		index.memberships[device.ID] = byNetwork
	}
	return index
}

// networkForID 按标识符取网络。
func (i *viewIndex) networkForID(id string) *models.Network {
	return i.networksByID[id]
}

// membershipFor 取设备在某个网络里的成员登记；没有时返回 nil。
func (i *viewIndex) membershipFor(deviceID, networkID string) *models.NetworkMembership {
	return i.memberships[deviceID][networkID]
}

// networkPrefix 解析网络的网段；没有网段或网段非法时返回 false。
func networkPrefix(network *models.Network) (netip.Prefix, bool) {
	if network == nil || network.NetworkRange == "" {
		return netip.Prefix{}, false
	}
	prefix, err := netip.ParsePrefix(network.NetworkRange)
	if err != nil {
		return netip.Prefix{}, false
	}
	return prefix.Masked(), true
}

// addressInPrefix 判断一个登记地址是否落在网段内；域名与非法地址返回
// false。
func addressInPrefix(address string, prefix netip.Prefix) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(address))
	if err != nil {
		return false
	}
	return prefix.Contains(addr)
}

// physicalObservation 是一台机器识别到的一个物理地址，带所属网段与网关
// 证据，供归并局域网使用。
type physicalObservation struct {
	result     *DetectResult
	detected   DetectedAddress
	addr       netip.Addr
	subnet     netip.Prefix
	gatewayIP  string
	gatewayMAC string
	// isGatewayAddress 表示这块网卡上的地址等于同组机器的网关地址，例如
	// 路由器或虚拟机宿主的桥接网卡。
	isGatewayAddress bool
}

// lanGroup 是按「网段 + 网关硬件地址」归并出的一个物理局域网候选。
type lanGroup struct {
	subnet      netip.Prefix
	gatewayMAC  string
	gatewayIPs  map[string]bool
	needConfirm bool
	members     []*physicalObservation
	network     *models.Network
	create      *models.NetworkSuggestion
}

// key 返回分组的稳定键：网段加网关硬件地址；没有硬件地址时用问号占位。
func (g *lanGroup) key() string {
	return g.subnet.String() + "|" + g.gatewayMAC
}

// BuildSuggestions 是纯函数：由识别结果与现有登记得出全部可勾选登记建
// 议。不登录服务器、不写存储。返回的第二个值是不建议登记、只提示使用
// 者注意的其他地址。
func BuildSuggestions(results []DetectResult, view RegistrationView) ([]models.NetworkSuggestion, []OtherAddress) {
	results = append([]DetectResult(nil), results...)
	workingView := view
	workingView.Devices = append([]*models.Device(nil), view.Devices...)
	localSuggestions := prepareLocalDevice(&results, &workingView)
	index := newViewIndex(workingView)
	groups := buildLanGroups(results, index)
	suggestions := buildGroupSuggestions(groups, index)
	suggestions = append(localSuggestions, suggestions...)

	resultByDevice := make(map[string]*DetectResult, len(results))
	for i := range results {
		resultByDevice[results[i].DeviceID] = &results[i]
	}
	suggestions = append(suggestions, membershipSuggestions(groups, resultByDevice, index)...)
	suggestions = append(suggestions, virtualSuggestions(resultByDevice, index)...)
	suggestions = append(suggestions, fillSiteSuggestions(groups, index)...)
	suggestions = append(suggestions, inferenceSuggestions(resultByDevice, index)...)
	suggestions = dropAddsCoveredByMoves(suggestions)
	suggestions = dropRedundantSuggestions(suggestions)
	suggestions = dropDuplicateSuggestionIDs(suggestions)
	suggestions = protectLoginAddressSuggestions(results, index, suggestions)

	var other []OtherAddress
	for _, result := range results {
		if result.Status != DetectIdentified {
			continue
		}
		for _, detected := range result.Addresses {
			if detected.Kind != AddressPublic {
				continue
			}
			other = append(other, OtherAddress{
				DeviceID: result.DeviceID, DeviceName: result.DeviceName,
				Address: detected.Address, InterfaceName: detected.InterfaceName,
				Note: "公网地址，不属于局域网",
			})
		}
	}
	for _, group := range groups {
		if group.network != nil {
			continue
		}
		note := "这块网卡不是默认路由网卡，识别到的网段也没有对应的已登记物理局域网；默认只列为其他地址，不勾选"
		if group.create == nil && !groupHasPrimaryMember(group) {
			note = "识别到的网段没有对应的已登记物理局域网，组内也没有默认路由网卡上的地址；默认只列为其他地址，不勾选"
		}
		for _, member := range group.members {
			if group.create != nil && (member.detected.Primary || member.isGatewayAddress) {
				continue
			}
			other = append(other, OtherAddress{
				DeviceID: member.result.DeviceID, DeviceName: member.result.DeviceName,
				Address: member.detected.Address, InterfaceName: member.detected.InterfaceName,
				Note: note,
			})
		}
	}
	sortSuggestions(suggestions)
	sortOtherAddresses(other)
	return suggestions, other
}

// prepareLocalDevice 把「本机还没有关联设备」的识别结果接到建议上：
// 已有同名设备且地址对得上（或有服务器条目地址就是本机地址）时只建议
// 关联；否则建议新建一台设备，并把临时设备补进本次视图，让地址与互通
// 建议都能以它为目标或以它为起点。
func prepareLocalDevice(results *[]DetectResult, view *RegistrationView) []models.NetworkSuggestion {
	for i := range *results {
		result := &(*results)[i]
		if !result.LocalUnregistered || result.Status != DetectIdentified {
			continue
		}
		label := strings.TrimSpace(result.LocalLabel)
		if label == "" {
			label = "这台电脑"
		}
		result.LocalLabel = label
		computerName := cleanComputerName(result.DeviceName)
		addresses := make(map[string]bool)
		for _, detected := range result.Addresses {
			if detected.Kind == AddressIgnored {
				continue
			}
			if address := strings.ToLower(strings.TrimSpace(detected.Address)); address != "" {
				addresses[address] = true
			}
		}
		if existing := matchLocalDevice(*view, computerName, label, addresses); existing != nil {
			result.DeviceID = existing.ID
			result.DeviceName = existing.Name
			return []models.NetworkSuggestion{{
				ID:             "link-local-device:" + existing.ID,
				Kind:           models.SuggestionLinkLocalDevice,
				Title:          label + "就是地图里的「" + existing.Name + "」",
				Reason:         "识别到的地址和它登记的地址一致。点一下就把「" + existing.Name + "」当作本机。",
				DefaultChecked: true,
				DeviceID:       existing.ID,
				DeviceName:     existing.Name,
			}}
		}
		finalName := computerName
		if deviceNameTaken(*view, finalName) {
			finalName = uniqueLocalDeviceName(computerName, label, *view)
		}
		result.DeviceID = LocalDeviceSuggestionID
		result.DeviceName = finalName
		view.Devices = append(view.Devices, &models.Device{ID: LocalDeviceSuggestionID, Name: finalName})
		return []models.NetworkSuggestion{{
			ID:             LocalDeviceSuggestionID,
			Kind:           models.SuggestionCreateLocalDevice,
			Title:          "把" + label + "「" + computerName + "」加进机器地图",
			Reason:         "有了它，才能算出" + label + "连服务器走哪条线路最快。",
			DefaultChecked: true,
			DeviceID:       LocalDeviceSuggestionID,
			DeviceName:     finalName,
		}}
	}
	return nil
}

// matchLocalDevice 找机器地图里已经代表这台电脑的设备：先看同名设备
// （含自带后缀的名字）且地址一致，再看有没有哪台设备的服务器条目地址
// 就是本机识别到的地址。
func matchLocalDevice(
	view RegistrationView, computerName, label string, addresses map[string]bool,
) *models.Device {
	devices := append([]*models.Device(nil), view.Devices...)
	sort.Slice(devices, func(i, j int) bool { return devices[i].Name < devices[j].Name })
	for _, device := range devices {
		if !sameLocalName(device.Name, computerName, label) {
			continue
		}
		if deviceMatchesLocalAddress(view, device, addresses) {
			return device
		}
	}
	for _, device := range devices {
		for _, server := range view.Servers {
			if server.DeviceID != device.ID {
				continue
			}
			if addresses[strings.ToLower(strings.TrimSpace(server.Host))] {
				return device
			}
		}
	}
	return nil
}

// sameLocalName 判断设备名是否就是这台电脑的名字（允许带自动加上的后
// 缀）。
func sameLocalName(deviceName, computerName, label string) bool {
	if strings.EqualFold(strings.TrimSpace(deviceName), computerName) {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(deviceName), computerName+"（"+label+"）")
}

// deviceMatchesLocalAddress 判断一台设备已登记的地址或服务器条目地址
// 是否和本机识别到的地址一致。
func deviceMatchesLocalAddress(
	view RegistrationView, device *models.Device, addresses map[string]bool,
) bool {
	for _, membership := range device.Memberships {
		if addresses[strings.ToLower(strings.TrimSpace(membership.Address))] {
			return true
		}
	}
	for _, server := range view.Servers {
		if server.DeviceID == device.ID &&
			addresses[strings.ToLower(strings.TrimSpace(server.Host))] {
			return true
		}
	}
	return false
}

// deviceNameTaken 判断设备名是否已被占用（比较不区分英文大小写）。
func deviceNameTaken(view RegistrationView, name string) bool {
	for _, device := range view.Devices {
		if strings.EqualFold(strings.TrimSpace(device.Name), name) {
			return true
		}
	}
	return false
}

// uniqueLocalDeviceName 在重名时使用「<名字>（这台电脑）」；如果仍然被
// 占用，再在后面加空格和数字。
func uniqueLocalDeviceName(computerName, label string, view RegistrationView) string {
	base := computerName + "（" + label + "）"
	if !deviceNameTaken(view, base) {
		return base
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s %d", base, suffix)
		if !deviceNameTaken(view, candidate) {
			return candidate
		}
	}
}

// buildLanGroups 把全部识别到的物理地址按「网段 + 网关硬件地址」归并。
// 自身就是网关的机器（地址等于同网段其他机器的网关）归入那一组；拿不
// 到网关硬件地址时，若这个网段只有一组已知网关就归入；只有网段里确实
// 存在两组及以上已知且不同的网关硬件地址时，单独成组并标记需要核对。
func buildLanGroups(results []DetectResult, index *viewIndex) []*lanGroup {
	groups := make(map[string]*lanGroup)
	var pending []*physicalObservation
	for i := range results {
		result := &results[i]
		if result.Status != DetectIdentified {
			continue
		}
		for _, detected := range result.Addresses {
			if detected.Kind != AddressPhysical {
				continue
			}
			addr, err := netip.ParseAddr(detected.Address)
			if err != nil {
				continue
			}
			subnet := netip.PrefixFrom(addr, detected.PrefixLength).Masked()
			observation := &physicalObservation{
				result: result, detected: detected, addr: addr, subnet: subnet,
			}
			if result.DefaultGateway != "" && result.DefaultGatewayInterface == detected.InterfaceName {
				gateway, err := netip.ParseAddr(result.DefaultGateway)
				if err == nil && subnet.Contains(gateway) {
					observation.gatewayIP = result.DefaultGateway
					observation.gatewayMAC = result.GatewayMACs[result.DefaultGateway]
				}
			}
			if observation.gatewayMAC != "" {
				group := ensureGroup(groups, subnet, observation.gatewayMAC, false)
				group.members = append(group.members, observation)
				if observation.gatewayIP != "" {
					group.gatewayIPs[observation.gatewayIP] = true
				}
				continue
			}
			pending = append(pending, observation)
		}
	}
	groupsBySubnet := make(map[string][]*lanGroup)
	for _, group := range groups {
		groupsBySubnet[group.subnet.String()] = append(groupsBySubnet[group.subnet.String()], group)
	}
	knownGroupsBySubnet := make(map[string]int)
	for subnet, subnetGroups := range groupsBySubnet {
		for _, group := range subnetGroups {
			if group.gatewayMAC != "" {
				knownGroupsBySubnet[subnet]++
			}
		}
	}
	for _, observation := range pending {
		var matching []*lanGroup
		for _, group := range groupsBySubnet[observation.subnet.String()] {
			if group.gatewayIPs[observation.addr.String()] {
				matching = append(matching, group)
			}
		}
		// 路由器或虚拟机宿主自己的地址等于组内机器的网关地址时，即使这块
		// 网卡不是它的默认路由网卡，也归入这组。
		if len(matching) == 1 {
			matching[0].members = append(matching[0].members, observation)
			observation.isGatewayAddress = true
			continue
		}
		existing := groupsBySubnet[observation.subnet.String()]
		if len(matching) == 0 && len(existing) == 1 {
			existing[0].members = append(existing[0].members, observation)
			continue
		}
		// 只有这个网段真的存在两组及以上已知且不同的网关硬件地址，
		// 同时有机器读不到网关硬件地址、分不清属于哪组时，才需要
		// 使用者核对；只有一组已知网关或完全没有网关记录时不算歧义。
		needConfirm := knownGroupsBySubnet[observation.subnet.String()] >= 2
		group := ensureGroup(groups, observation.subnet, "", needConfirm)
		group.members = append(group.members, observation)
		if !containsGroup(groupsBySubnet[observation.subnet.String()], group) {
			groupsBySubnet[observation.subnet.String()] = append(groupsBySubnet[observation.subnet.String()], group)
		}
	}
	out := make([]*lanGroup, 0, len(groups))
	for _, group := range groups {
		out = append(out, group)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].subnet.String() != out[j].subnet.String() {
			return out[i].subnet.String() < out[j].subnet.String()
		}
		return out[i].gatewayMAC < out[j].gatewayMAC
	})
	for _, group := range out {
		group.members = selectGroupMembers(group, index)
	}
	return out
}

// ensureGroup 取或建一个分组。
func ensureGroup(groups map[string]*lanGroup, subnet netip.Prefix, mac string, needConfirm bool) *lanGroup {
	key := subnet.String() + "|" + mac
	group := groups[key]
	if group == nil {
		group = &lanGroup{
			subnet: subnet, gatewayMAC: mac, gatewayIPs: make(map[string]bool),
			needConfirm: needConfirm,
		}
		groups[key] = group
	}
	return group
}

// containsGroup 判断分组切片里是否已有同一个分组。
func containsGroup(list []*lanGroup, group *lanGroup) bool {
	for _, item := range list {
		if item == group {
			return true
		}
	}
	return false
}

// selectGroupMembers 在同一台设备于同一组里有多个地址时只保留一个：优
// 先默认路由网卡上的地址，其次已登记的那个地址，最后取第一个。
func selectGroupMembers(group *lanGroup, index *viewIndex) []*physicalObservation {
	byDevice := make(map[string][]*physicalObservation)
	var order []string
	for _, member := range group.members {
		deviceID := member.result.DeviceID
		if _, ok := byDevice[deviceID]; !ok {
			order = append(order, deviceID)
		}
		byDevice[deviceID] = append(byDevice[deviceID], member)
	}
	out := make([]*physicalObservation, 0, len(order))
	for _, deviceID := range order {
		candidates := byDevice[deviceID]
		chosen := candidates[0]
		for _, candidate := range candidates[1:] {
			switch {
			case chosen.detected.Primary && !candidate.detected.Primary:
				continue
			case !chosen.detected.Primary && candidate.detected.Primary:
				chosen = candidate
			case isRegisteredAddress(candidate, index) && !isRegisteredAddress(chosen, index):
				chosen = candidate
			}
		}
		out = append(out, chosen)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].result.DeviceName < out[j].result.DeviceName })
	return out
}

// isRegisteredAddress 判断这个地址是否已经登记在设备所属的任意网络上。
func isRegisteredAddress(observation *physicalObservation, index *viewIndex) bool {
	device := index.devicesByID[observation.result.DeviceID]
	if device == nil {
		return false
	}
	for _, membership := range device.Memberships {
		if strings.TrimSpace(membership.Address) == observation.detected.Address {
			return true
		}
	}
	return false
}

// buildGroupSuggestions 为每个分组对应到现有网络或给出新建网络建议，并
// 为组内机器生成加地址与改地址建议。
func buildGroupSuggestions(groups []*lanGroup, index *viewIndex) []models.NetworkSuggestion {
	var suggestions []models.NetworkSuggestion
	usedNames := make(map[string]bool, len(index.view.Networks))
	for _, network := range index.view.Networks {
		usedNames[strings.ToLower(network.Name)] = true
	}
	subnetsWithMultipleGroups := make(map[string]bool)
	groupsBySubnet := make(map[string]int)
	for _, group := range groups {
		groupsBySubnet[group.subnet.String()]++
	}
	for subnet, count := range groupsBySubnet {
		if count > 1 {
			subnetsWithMultipleGroups[subnet] = true
		}
	}
	for _, group := range groups {
		group.network = resolveGroupNetwork(group, index, subnetsWithMultipleGroups)
	}
	// 组内机器都没有登记地点时，先看本次一共要建几个局域网：只有一个
	// 就用「默认地点」和「局域网」；有两个及以上时按顺序用「地点 1」
	// 「地点 2」和「地点 1 的局域网」「地点 2 的局域网」。
	sitelessTotal := 0
	for _, group := range groups {
		if group.network == nil && groupHasPrimaryMember(group) && majoritySite(group, index) == nil {
			sitelessTotal++
		}
	}
	sitelessGroups := 0
	for _, group := range groups {
		if group.network != nil {
			continue
		}
		if !groupHasPrimaryMember(group) {
			continue
		}
		generatedSite := majoritySite(group, index) == nil
		site, createSiteName, siteKey := groupSite(group, index, &sitelessGroups, sitelessTotal)
		if site == nil && createSiteName == "" {
			continue
		}
		siteID, siteName := "", ""
		if site != nil {
			siteID, siteName = site.ID, site.Name
		} else {
			siteName = createSiteName
		}
		base := siteName + "局域网"
		if generatedSite {
			if sitelessTotal == 1 {
				base = "局域网"
			} else {
				base = DefaultNetworkNameForSite(siteName)
			}
		}
		name := UniqueNetworkName(base, usedNames)
		onlyOneMachine := len(group.members) == 1
		create := &models.NetworkSuggestion{
			ID:             "create-network:physical:" + group.subnet.String() + ":" + siteKey + ":" + group.gatewayMAC,
			Kind:           models.SuggestionCreateNetwork,
			Title:          fmt.Sprintf("「%s」：新建局域网（网段 %s）", name, group.subnet.String()),
			DefaultChecked: !onlyOneMachine && !group.needConfirm,
			NewNetwork: &models.NetworkSuggestionNetwork{
				Name: name, Type: models.NetworkPhysical,
				SiteID: siteID, SiteName: siteName, NetworkRange: group.subnet.String(),
				CreateSiteName: createSiteName,
			},
		}
		machineCount := len(group.members)
		create.Reason = fmt.Sprintf(
			"有 %d 台机器在 %s 这个局域网里（%s），目前还没登记。",
			machineCount, group.subnet.String(), groupMachineSummary(group))
		var notes []string
		if createSiteName != "" {
			notes = append(notes, fmt.Sprintf("这些机器都没有登记地点，先新建地点「%s」", createSiteName))
		}
		if group.needConfirm {
			notes = append(notes, "这个网段有多组网关硬件地址不同的机器，请核对后再确认")
		}
		if onlyOneMachine {
			notes = append(notes, "这个局域网目前只有这一台，登记了暂时用不上")
		}
		if len(notes) > 0 {
			create.Reason = joinSentences(create.Reason, strings.Join(notes, "；"))
		}
		group.create = create
		suggestions = append(suggestions, *create)
	}
	for _, group := range groups {
		targetID, targetName := groupTarget(group)
		if targetID == "" {
			continue
		}
		for _, member := range group.members {
			if group.network == nil && !member.detected.Primary && !member.isGatewayAddress {
				// 非默认路由网卡且对不上任何已登记网络：列为其他地址，不生成
				// 建议，由 BuildSuggestions 统一收集。等于组内网关的地
				// 址例外。
				continue
			}
			device := index.devicesByID[member.result.DeviceID]
			if device == nil {
				continue
			}
			existing := index.membershipFor(device.ID, targetID)
			siteID, siteName := "", ""
			if device.SiteID == "" && group.create != nil {
				// 新建网络建议带了地点时，没有地点的机器把地点并入加地址
				// 建议：勾掉新建网络建议，这些机器的加地址建议也无法应
				// 用。已对应到现有网络的机器仍用单独的补地点建议。
				siteID, siteName = group.create.NewNetwork.SiteID, group.create.NewNetwork.SiteName
			}
			if group.network == nil {
				suggestions = append(suggestions, addAddressSuggestion(member, group, targetID, targetName, siteID, siteName, index))
				continue
			}
			if existing == nil {
				suggestions = append(suggestions, addAddressSuggestion(member, group, targetID, targetName, siteID, siteName, index))
				continue
			}
			if strings.TrimSpace(existing.Address) == member.detected.Address {
				continue
			}
			if addressDetectedAsPhysical(member.result, existing.Address) {
				continue
			}
			suggestions = append(suggestions, updateAddressSuggestion(member, group, existing, index))
		}
	}
	return suggestions
}

// groupHasPrimaryMember 判断组内是否至少有一台机器的地址在默认路由网卡
// 上。没有时新建网络建议证据不足，不自动提出。
func groupHasPrimaryMember(group *lanGroup) bool {
	for _, member := range group.members {
		if member.detected.Primary {
			return true
		}
	}
	return false
}

// groupTarget 返回分组对应网络的标识符与名字；既没有现有网络也没有新
// 建建议时返回空。
func groupTarget(group *lanGroup) (string, string) {
	if group.network != nil {
		return group.network.ID, group.network.Name
	}
	if group.create != nil {
		return group.create.ID, group.create.NewNetwork.Name
	}
	return "", ""
}

// resolveGroupNetwork 按设计决定把分组对应到现有物理局域网：先看组内设
// 备已经以在该网段内的地址登记在哪个物理局域网，再看哪个已登记物理局
// 域网的网段与分组网段相同或包含分组网段，两种都要求恰好一个。
func resolveGroupNetwork(group *lanGroup, index *viewIndex, subnetsWithMultipleGroups map[string]bool) *models.Network {
	counts := make(map[string]int)
	for _, member := range group.members {
		device := index.devicesByID[member.result.DeviceID]
		if device == nil {
			continue
		}
		for _, membership := range device.Memberships {
			if membership.NetworkType != models.NetworkPhysical {
				continue
			}
			if !addressInPrefix(membership.Address, group.subnet) {
				continue
			}
			network := index.networkForID(membership.NetworkID)
			if network == nil {
				continue
			}
			if prefix, ok := networkPrefix(network); ok && !prefix.Contains(group.subnet.Addr()) {
				continue
			}
			counts[network.ID]++
		}
	}
	best, bestCount, tie := "", 0, false
	for networkID, count := range counts {
		if count > bestCount {
			best, bestCount, tie = networkID, count, false
		} else if count == bestCount && bestCount > 0 {
			tie = true
		}
	}
	if best != "" && bestCount > 0 && !tie {
		return index.networkForID(best)
	}
	// 同一网段有多组网关硬件地址不同的机器时，只按网段无法区分这些组
	// 属于哪个已登记网络；按设计决定视为不同局域网，不走网段匹配，让
	// 每组单独给出新建建议。
	if subnetsWithMultipleGroups[group.subnet.String()] {
		return nil
	}
	var matches []*models.Network
	for _, network := range index.view.Networks {
		if network.Type != models.NetworkPhysical {
			continue
		}
		prefix, ok := networkPrefix(network)
		if !ok {
			continue
		}
		if prefix.Contains(group.subnet.Addr()) {
			matches = append(matches, network)
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	return nil
}

// groupSite 决定分组新建网络使用的地点：优先取组内多数机器登记的地点
// （票数并列时取名字排序第一个）；组内机器都没有登记地点时，只有一个
// 局域网就用「默认地点」，有两个及以上时按顺序用「地点 1」「地点 2」；
// 同名地点已存在时直接复用。返回的 site 与 createSiteName 恰有一个非空；
// siteKey 是建议标识符里区分地点的稳定片段。
func groupSite(
	group *lanGroup, index *viewIndex, sitelessGroups *int, sitelessTotal int,
) (site *models.Site, createSiteName, siteKey string) {
	if site := majoritySite(group, index); site != nil {
		return site, "", site.ID
	}
	*sitelessGroups++
	name := "默认地点"
	if sitelessTotal >= 2 {
		name = fmt.Sprintf("地点 %d", *sitelessGroups)
	}
	if site := index.sitesByName[name]; site != nil {
		return site, "", site.ID
	}
	return nil, name, "new:" + name
}

// majoritySite 取组内多数机器登记的地点；票数并列时取并列里名字排序第
// 一个，不再放弃；全都没有登记地点时返回 nil。
func majoritySite(group *lanGroup, index *viewIndex) *models.Site {
	counts := make(map[string]int)
	for _, member := range group.members {
		device := index.devicesByID[member.result.DeviceID]
		if device == nil || device.SiteID == "" {
			continue
		}
		counts[device.SiteID]++
	}
	type siteVote struct {
		site  *models.Site
		count int
	}
	var votes []siteVote
	for siteID, count := range counts {
		site := index.sitesByID[siteID]
		if site == nil {
			continue
		}
		votes = append(votes, siteVote{site: site, count: count})
	}
	sort.Slice(votes, func(i, j int) bool {
		if votes[i].count != votes[j].count {
			return votes[i].count > votes[j].count
		}
		return votes[i].site.Name < votes[j].site.Name
	})
	if len(votes) == 0 {
		return nil
	}
	return votes[0].site
}

// DefaultNetworkNameForSite 根据地点名字拼默认局域网名字：中文名字后直接
// 接「的局域网」，数字或英文字母结尾留一个空格，例如「地点 1 的局域网」
// 「办公室的局域网」。
func DefaultNetworkNameForSite(siteName string) string {
	siteName = strings.TrimSpace(siteName)
	if siteName == "" {
		return ""
	}
	last := siteName[len(siteName)-1]
	if last >= '0' && last <= '9' || last >= 'a' && last <= 'z' || last >= 'A' && last <= 'Z' {
		return siteName + " 的局域网"
	}
	return siteName + "的局域网"
}

// UniqueNetworkName 在重名时加后缀。后缀从 2 开始递增，直到不重名。
func UniqueNetworkName(base string, usedNames map[string]bool) string {
	if !usedNames[strings.ToLower(base)] {
		usedNames[strings.ToLower(base)] = true
		return base
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s %d", base, suffix)
		if !usedNames[strings.ToLower(candidate)] {
			usedNames[strings.ToLower(candidate)] = true
			return candidate
		}
	}
}

// addAddressSuggestion 生成一条把识别到的地址登记到分组目标网络的建议。
func addAddressSuggestion(
	member *physicalObservation, group *lanGroup,
	targetID, targetName, siteID, siteName string, index *viewIndex,
) models.NetworkSuggestion {
	source := "本机看到它的网卡地址是 " + member.detected.Address
	if !member.result.Local {
		source = "登录「" + member.result.DeviceName + "」看到它的网卡地址是 " + member.detected.Address
	}
	first := source
	if peer := groupPeerSummary(group, member); peer != "" {
		first += "，" + peer
	} else {
		first += "，这个网段里只识别到它一台机器"
	}
	var notes []string
	if group.needConfirm {
		notes = append(notes, "这个网段有多组网关硬件地址不同的机器，请核对后再确认")
	}
	defaultChecked := true
	if group.needConfirm {
		defaultChecked = false
	}
	if group.create != nil && len(group.members) == 1 {
		defaultChecked = false
		notes = append(notes, "这个局域网目前只有这一台，登记了暂时用不上")
	}
	reason := first
	if len(notes) > 0 {
		reason = joinSentences(first, strings.Join(notes, "；"))
	} else {
		reason = joinSentences(first)
	}
	return models.NetworkSuggestion{
		ID:             "add-address:" + member.result.DeviceName + ":" + targetID + ":" + member.detected.Address,
		Kind:           models.SuggestionAddAddress,
		Title:          fmt.Sprintf("%s：登记到局域网「%s」，地址 %s", member.result.DeviceName, targetName, member.detected.Address),
		Reason:         reason,
		DefaultChecked: defaultChecked,
		DeviceID:       member.result.DeviceID,
		DeviceName:     member.result.DeviceName,
		Address:        member.detected.Address,
		NetworkID:      targetID,
		NetworkName:    targetName,
		SiteID:         siteID,
		SiteName:       siteName,
	}
}

// groupMachineSummary 把组里的机器名字拼成「a、b 等」的短说明。
func groupMachineSummary(group *lanGroup) string {
	if len(group.members) == 0 {
		return ""
	}
	names := make([]string, 0, len(group.members))
	for _, member := range group.members {
		names = append(names, "「"+member.result.DeviceName+"」")
	}
	if len(names) > 2 {
		return names[0] + "、" + names[1] + " 等"
	}
	return strings.Join(names, "、")
}

// groupPeerSummary 描述组里的其他机器，例如「它和 desk-mac 等 4 台在同一个
// 局域网」。组里只有这一台机器时返回空。
func groupPeerSummary(group *lanGroup, member *physicalObservation) string {
	if len(group.members) <= 1 {
		return ""
	}
	peer := ""
	for _, candidate := range group.members {
		if candidate.result.DeviceID == member.result.DeviceID {
			continue
		}
		if peer == "" || candidate.result.DeviceName < peer {
			peer = candidate.result.DeviceName
		}
	}
	if peer == "" {
		return ""
	}
	return fmt.Sprintf("它和「%s」等 %d 台在同一个局域网", peer, len(group.members))
}

// updateAddressSuggestion 生成一条同网络内改地址的建议。
func updateAddressSuggestion(
	member *physicalObservation, group *lanGroup,
	existing *models.NetworkMembership, index *viewIndex,
) models.NetworkSuggestion {
	reason := ""
	if addressDetectedOnDevice(member.result, existing.Address) {
		if software := addressSoftwareName(member.result, existing.Address); software != "" {
			reason = fmt.Sprintf("%s 是 %s 的地址；它的局域网地址是 %s。",
				existing.Address, software, member.detected.Address)
		} else {
			reason = fmt.Sprintf("%s 是虚拟地址；它的局域网地址是 %s。",
				existing.Address, member.detected.Address)
		}
	} else {
		reason = fmt.Sprintf(
			"现在看到它的局域网地址是 %s；登记的 %s 已经不在它身上了，判断为重新分配了地址。",
			member.detected.Address, existing.Address)
	}
	return models.NetworkSuggestion{
		ID:             "update-address:" + member.result.DeviceName + ":" + existing.NetworkID + ":" + existing.Address,
		Kind:           models.SuggestionUpdateAddress,
		Title:          fmt.Sprintf("%s：把「%s」里的地址 %s 改成 %s", member.result.DeviceName, existing.NetworkName, existing.Address, member.detected.Address),
		Reason:         reason,
		DefaultChecked: true,
		DeviceID:       member.result.DeviceID,
		DeviceName:     member.result.DeviceName,
		Address:        member.detected.Address,
		OldAddress:     existing.Address,
		NetworkID:      existing.NetworkID,
		NetworkName:    existing.NetworkName,
		OldNetworkID:   existing.NetworkID,
		OldNetworkName: existing.NetworkName,
	}
}

// addressSoftwareName 取一个识别地址对应的虚拟组网软件名；认不出时返回
// 空字符串。
func addressSoftwareName(result *DetectResult, address string) string {
	trimmed := strings.TrimSpace(address)
	for _, detected := range result.Addresses {
		if detected.Address != trimmed {
			continue
		}
		if detected.SoftwareName != "" && detected.SoftwareName != SoftwareNameUnknown {
			return detected.SoftwareName
		}
	}
	return ""
}

// addressDetectedOnDevice 判断一个地址是否仍出现在这台机器的任意网卡上。
func addressDetectedOnDevice(result *DetectResult, address string) bool {
	trimmed := strings.TrimSpace(address)
	for _, detected := range result.Addresses {
		if detected.Address == trimmed {
			return true
		}
	}
	return false
}

// addressDetectedAsPhysical 判断一个登记地址是否仍出现在这台机器的物理
// 网卡上。登记地址仍存在但已变成虚拟地址时不算（例如 NetBird 地址误登
// 记在物理局域网里）。
func addressDetectedAsPhysical(result *DetectResult, address string) bool {
	trimmed := strings.TrimSpace(address)
	for _, detected := range result.Addresses {
		if detected.Kind == AddressPhysical && detected.Address == trimmed {
			return true
		}
	}
	return false
}

// membershipSuggestions 处理已登记成员与识别结果对不上的情形：地址非法
// 文本、登记错网络、为绕过限制重复登记。
func membershipSuggestions(
	groups []*lanGroup,
	resultByDevice map[string]*DetectResult,
	index *viewIndex,
) []models.NetworkSuggestion {
	var suggestions []models.NetworkSuggestion
	for _, device := range index.view.Devices {
		result := resultByDevice[device.ID]
		if result == nil || result.Status != DetectIdentified {
			continue
		}
		for _, membership := range device.Memberships {
			address := strings.TrimSpace(membership.Address)
			network := index.networkForID(membership.NetworkID)
			if network == nil {
				continue
			}
			if !ValidRegistrationAddress(address) {
				suggestions = append(suggestions, models.NetworkSuggestion{
					ID:             "remove-address:" + device.Name + ":" + network.ID + ":" + address,
					Kind:           models.SuggestionRemoveAddress,
					Title:          fmt.Sprintf("%s：去掉「%s」里不是地址的登记「%s」", device.Name, network.Name, address),
					Reason:         "这个登记内容不是合法的 IP 地址或域名，疑似把说明文字写进了地址栏。",
					DefaultChecked: true,
					DeviceID:       device.ID,
					DeviceName:     device.Name,
					OldAddress:     address,
					OldNetworkID:   network.ID,
					OldNetworkName: network.Name,
				})
				continue
			}
			if network.Type != models.NetworkPhysical {
				continue
			}
			addr, err := netip.ParseAddr(address)
			if err != nil {
				continue
			}
			group := groupContainingAddress(groups, addr, device.ID)
			if group != nil {
				targetID, targetName := groupTarget(group)
				if targetID == "" || targetID == network.ID {
					continue
				}
				if group.network != nil && index.membershipFor(device.ID, targetID) != nil {
					suggestions = append(suggestions, removeDuplicateMembershipSuggestion(device, membership, network, group, index))
					continue
				}
				suggestions = append(suggestions, moveAddressSuggestion(device, membership, network, group, targetID, targetName))
				continue
			}
			// 登记的地址不在这台机器自己的任何网卡上，却出现在同一网段
			// 另一台已识别机器的网卡上：通常是这台机器经那台机器的端口
			// 转发登录，登记内容应该让出来给真正持有地址的机器。
			if !addressDetectedOnDevice(result, address) {
				if owner := otherDeviceWithAddress(resultByDevice, device.ID, addr, network); owner != "" {
					suggestions = append(suggestions, models.NetworkSuggestion{
						ID:    "remove-address:" + device.Name + ":" + network.ID + ":" + address,
						Kind:  models.SuggestionRemoveAddress,
						Title: fmt.Sprintf("%s：去掉「%s」里的地址 %s", device.Name, network.Name, address),
						Reason: fmt.Sprintf(
							"这是「%s」的网卡地址；「%s」是经「%s」的端口转发登录的。登录方式不受影响。",
							owner, device.Name, owner),
						DefaultChecked: true,
						DeviceID:       device.ID,
						DeviceName:     device.Name,
						OldAddress:     address,
						OldNetworkID:   network.ID,
						OldNetworkName: network.Name,
					})
					continue
				}
			}
			if prefix, ok := networkPrefix(network); ok && prefix.Contains(addr) {
				continue
			}
			if other := networkContainingMembershipAddress(index, device, addr, network.ID); other != nil {
				suggestions = append(suggestions, removeAddressToOtherNetworkSuggestion(device, membership, network, other))
			}
		}
	}
	return suggestions
}

// otherDeviceWithAddress 找另一台已识别机器，它的网卡上有这个地址，且地
// 址落在当前网络的网段内。找到时返回按名字排序的第一台机器名。
func otherDeviceWithAddress(
	resultByDevice map[string]*DetectResult, deviceID string,
	addr netip.Addr, network *models.Network,
) string {
	prefix, ok := networkPrefix(network)
	if !ok || !prefix.Contains(addr) {
		return ""
	}
	var names []string
	for id, result := range resultByDevice {
		if id == deviceID || result == nil || result.Status != DetectIdentified {
			continue
		}
		for _, detected := range result.Addresses {
			if detected.Kind == AddressIgnored {
				continue
			}
			other, err := netip.ParseAddr(strings.TrimSpace(detected.Address))
			if err != nil || other != addr || !prefix.Contains(other) {
				continue
			}
			names = append(names, result.DeviceName)
			break
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return names[0]
}

// groupContainingAddress 找到包含这个地址且组内有这台设备的分组。
func groupContainingAddress(groups []*lanGroup, addr netip.Addr, deviceID string) *lanGroup {
	for _, group := range groups {
		if !group.subnet.Contains(addr) {
			continue
		}
		for _, member := range group.members {
			if member.result.DeviceID == deviceID {
				return group
			}
		}
	}
	return nil
}

// networkContainingMembershipAddress 找设备已登记且网段包含这个地址的其
// 他网络；没有时返回 nil。
func networkContainingMembershipAddress(
	index *viewIndex, device *models.Device, addr netip.Addr, excludeNetworkID string,
) *models.Network {
	for _, membership := range device.Memberships {
		if membership.NetworkID == excludeNetworkID {
			continue
		}
		network := index.networkForID(membership.NetworkID)
		if network == nil {
			continue
		}
		if prefix, ok := networkPrefix(network); ok && prefix.Contains(addr) {
			return network
		}
	}
	return nil
}

// removeDuplicateMembershipSuggestion 生成「同一地址登记在两个网络，删掉
// 不匹配那个」的建议。
func removeDuplicateMembershipSuggestion(
	device *models.Device, membership *models.NetworkMembership,
	network *models.Network, group *lanGroup, index *viewIndex,
) models.NetworkSuggestion {
	target := group.network
	return models.NetworkSuggestion{
		ID:    "remove-address:" + device.Name + ":" + network.ID + ":" + membership.Address,
		Kind:  models.SuggestionRemoveAddress,
		Title: fmt.Sprintf("%s：去掉「%s」里的地址 %s", device.Name, network.Name, membership.Address),
		Reason: fmt.Sprintf(
			"%s 是「%s」的地址，已经登记在那里了。", membership.Address, target.Name),
		DefaultChecked: true,
		DeviceID:       device.ID,
		DeviceName:     device.Name,
		OldAddress:     membership.Address,
		OldNetworkID:   network.ID,
		OldNetworkName: network.Name,
	}
}

// removeAddressToOtherNetworkSuggestion 生成「地址属于设备已登记的另一个
// 网络，去掉这条」的建议。
func removeAddressToOtherNetworkSuggestion(
	device *models.Device, membership *models.NetworkMembership,
	network *models.Network, other *models.Network,
) models.NetworkSuggestion {
	return models.NetworkSuggestion{
		ID:    "remove-address:" + device.Name + ":" + network.ID + ":" + membership.Address,
		Kind:  models.SuggestionRemoveAddress,
		Title: fmt.Sprintf("%s：去掉「%s」里的地址 %s", device.Name, network.Name, membership.Address),
		Reason: fmt.Sprintf(
			"%s 是「%s」的地址，已经登记在那里了。", membership.Address, other.Name),
		DefaultChecked: true,
		DeviceID:       device.ID,
		DeviceName:     device.Name,
		OldAddress:     membership.Address,
		OldNetworkID:   network.ID,
		OldNetworkName: network.Name,
	}
}

// moveAddressSuggestion 生成把登记成员移动到识别到的网络的建议。
func moveAddressSuggestion(
	device *models.Device, membership *models.NetworkMembership,
	network *models.Network, group *lanGroup, targetID, targetName string,
) models.NetworkSuggestion {
	source := "登录看到它在 "
	for _, member := range group.members {
		if member.result.DeviceID == device.ID {
			if member.result.Local {
				source = "本机看到它在 "
			}
			break
		}
	}
	reason := ""
	if prefix, ok := networkPrefix(network); ok {
		reason = fmt.Sprintf("%s%s，不在「%s」的 %s 里。",
			source, group.subnet.String(), network.Name, prefix.String())
	} else {
		reason = fmt.Sprintf("%s%s，不在「%s」里。",
			source, group.subnet.String(), network.Name)
	}
	return models.NetworkSuggestion{
		ID:             "move-address:" + device.Name + ":" + network.ID + ":" + targetID,
		Kind:           models.SuggestionMoveAddress,
		Title:          fmt.Sprintf("%s：把地址 %s 从「%s」移到「%s」", device.Name, membership.Address, network.Name, targetName),
		Reason:         reason,
		DefaultChecked: true,
		DeviceID:       device.ID,
		DeviceName:     device.Name,
		Address:        membership.Address,
		OldAddress:     membership.Address,
		NetworkID:      targetID,
		NetworkName:    targetName,
		OldNetworkID:   network.ID,
		OldNetworkName: network.Name,
	}
}

// virtualCreateNeed 是一台机器上一个需要新建虚拟局域网才能登记的地址。
type virtualCreateNeed struct {
	device   *models.Device
	detected DetectedAddress
}

// virtualSuggestions 处理识别到的虚拟地址：登记到已登记虚拟局域网，或建
// 议新建虚拟局域网。同一种软件只给一条新建建议，装了这种软件的其他机
// 器都登记到这一条新建的网络里。
func virtualSuggestions(resultByDevice map[string]*DetectResult, index *viewIndex) []models.NetworkSuggestion {
	var suggestions []models.NetworkSuggestion
	usedNames := make(map[string]bool, len(index.view.Networks))
	for _, network := range index.view.Networks {
		usedNames[strings.ToLower(network.Name)] = true
	}
	var softwareOrder []string
	needsBySoftware := make(map[string][]virtualCreateNeed)
	machineNamesBySoftware := make(map[string]map[string]bool)
	for _, device := range index.view.Devices {
		result := resultByDevice[device.ID]
		if result == nil || result.Status != DetectIdentified {
			continue
		}
		for _, detected := range result.Addresses {
			if detected.Kind != AddressVirtual {
				continue
			}
			if hasVirtualMembershipWithAddress(device, detected.Address) {
				continue
			}
			target := virtualNetworkContaining(index, resultByDevice, detected)
			if target != nil {
				existing := index.membershipFor(device.ID, target.ID)
				if existing == nil {
					suggestions = append(suggestions, addVirtualAddressSuggestion(device, result, detected, target))
					continue
				}
				if strings.TrimSpace(existing.Address) != detected.Address {
					suggestions = append(suggestions, updateVirtualAddressSuggestion(device, result, detected, existing))
				}
				continue
			}
			addr, err := netip.ParseAddr(detected.Address)
			if err != nil || !cgnatRange.Contains(addr) || detected.SoftwareName == "" || detected.SoftwareName == SoftwareNameUnknown {
				continue
			}
			software := detected.SoftwareName
			if _, exists := needsBySoftware[software]; !exists {
				softwareOrder = append(softwareOrder, software)
				machineNamesBySoftware[software] = make(map[string]bool)
			}
			needsBySoftware[software] = append(needsBySoftware[software], virtualCreateNeed{
				device: device, detected: detected,
			})
			if device.Name != "" {
				machineNamesBySoftware[software][device.Name] = true
			}
		}
	}
	for _, software := range softwareOrder {
		name := UniqueNetworkName(software, usedNames)
		machineNames := make([]string, 0, len(machineNamesBySoftware[software]))
		for machineName := range machineNamesBySoftware[software] {
			machineNames = append(machineNames, machineName)
		}
		sort.Strings(machineNames)
		create := models.NetworkSuggestion{
			ID:             "create-network:virtual:" + software,
			Kind:           models.SuggestionCreateNetwork,
			Title:          fmt.Sprintf("「%s」：新建虚拟局域网（网段 100.64.0.0/10）", name),
			Reason:         virtualNetworkCreateReason(software, machineNames),
			DefaultChecked: true,
			NewNetwork: &models.NetworkSuggestionNetwork{
				Name: name, Type: models.NetworkVirtual, NetworkRange: cgnatRange.String(),
			},
		}
		suggestions = append(suggestions, create)
		for _, need := range needsBySoftware[software] {
			suggestions = append(suggestions, models.NetworkSuggestion{
				ID:   "add-address:" + need.device.Name + ":" + create.ID + ":" + need.detected.Address,
				Kind: models.SuggestionAddAddress,
				Title: fmt.Sprintf("%s：登记到虚拟局域网「%s」，地址 %s",
					need.device.Name, create.NewNetwork.Name, need.detected.Address),
				Reason: joinSentences(
					virtualAddressReason(need.detected.SoftwareName, need.detected.Address)),
				DefaultChecked: true,
				DeviceID:       need.device.ID,
				DeviceName:     need.device.Name,
				Address:        need.detected.Address,
				NetworkID:      create.ID,
				NetworkName:    create.NewNetwork.Name,
			})
		}
	}
	return suggestions
}

// virtualNetworkCreateReason 说明为什么建议新建这个虚拟局域网：一台机器
// 时点名这台机器，多台机器时列出全部机器名。
func virtualNetworkCreateReason(software string, machineNames []string) string {
	if len(machineNames) == 1 {
		return fmt.Sprintf("「%s」装了 %s，这个虚拟局域网还没登记。", machineNames[0], software)
	}
	quoted := make([]string, 0, len(machineNames))
	for _, name := range machineNames {
		quoted = append(quoted, "「"+name+"」")
	}
	return fmt.Sprintf("有 %d 台机器装了 %s（%s），这个虚拟局域网还没登记。",
		len(machineNames), software, strings.Join(quoted, ""))
}

// hasVirtualMembershipWithAddress 判断设备是否已在虚拟局域网里登记这个
// 地址。
func hasVirtualMembershipWithAddress(device *models.Device, address string) bool {
	trimmed := strings.TrimSpace(address)
	for _, membership := range device.Memberships {
		if membership.NetworkType == models.NetworkVirtual && strings.TrimSpace(membership.Address) == trimmed {
			return true
		}
	}
	return false
}

// knownVirtualSoftwareNames 是识别规则认识的虚拟组网软件名，用来判断候
// 选网络的名字里是否写着另一种软件。
var knownVirtualSoftwareNames = []string{"NetBird", "Tailscale", "ZeroTier"}

// virtualNetworkContaining 找网段包含这个地址的已登记虚拟局域网。软件名
// 已知时依次按「名字包含这个软件名」「已有成员被识别为同一种软件」
// 「排除名字写着另一种已知软件的网络」判断，其余情况仍按网段匹配；多
// 个网络同时符合时不猜，返回 nil。
func virtualNetworkContaining(
	index *viewIndex, resultByDevice map[string]*DetectResult, detected DetectedAddress,
) *models.Network {
	var candidates []*models.Network
	for _, network := range index.view.Networks {
		if network.Type != models.NetworkVirtual {
			continue
		}
		if prefix, ok := networkPrefix(network); ok && addressInPrefix(detected.Address, prefix) {
			candidates = append(candidates, network)
		}
	}
	software := strings.TrimSpace(detected.SoftwareName)
	if software == "" || software == SoftwareNameUnknown {
		if len(candidates) == 1 {
			return candidates[0]
		}
		return nil
	}
	lowerSoftware := strings.ToLower(software)
	var named []*models.Network
	for _, network := range candidates {
		if strings.Contains(strings.ToLower(network.Name), lowerSoftware) {
			named = append(named, network)
		}
	}
	if len(named) == 1 {
		return named[0]
	}
	if len(named) > 1 {
		return nil
	}
	var recognized []*models.Network
	for _, network := range candidates {
		if networkHasMemberOfSoftware(index, resultByDevice, network.ID, software) {
			recognized = append(recognized, network)
		}
	}
	if len(recognized) == 1 {
		return recognized[0]
	}
	if len(recognized) > 1 {
		return nil
	}
	var remaining []*models.Network
	for _, network := range candidates {
		if networkNameHasOtherSoftware(network.Name, software) {
			continue
		}
		remaining = append(remaining, network)
	}
	if len(remaining) == 1 {
		return remaining[0]
	}
	return nil
}

// networkHasMemberOfSoftware 判断网络里是否有成员的登记地址被识别成这个
// 虚拟组网软件。
func networkHasMemberOfSoftware(
	index *viewIndex, resultByDevice map[string]*DetectResult, networkID, software string,
) bool {
	for _, device := range index.view.Devices {
		membership := index.membershipFor(device.ID, networkID)
		if membership == nil {
			continue
		}
		result := resultByDevice[device.ID]
		if result == nil {
			continue
		}
		detectedSoftware := addressSoftwareName(result, membership.Address)
		if detectedSoftware != "" && strings.EqualFold(detectedSoftware, software) {
			return true
		}
	}
	return false
}

// networkNameHasOtherSoftware 判断网络名字里是否包含另一种已知虚拟组网
// 软件名。
func networkNameHasOtherSoftware(networkName, software string) bool {
	lowerName := strings.ToLower(networkName)
	for _, known := range knownVirtualSoftwareNames {
		if strings.EqualFold(known, software) {
			continue
		}
		if strings.Contains(lowerName, strings.ToLower(known)) {
			return true
		}
	}
	return false
}

// addVirtualAddressSuggestion 生成把虚拟地址登记到已登记虚拟局域网的建
// 议。
func addVirtualAddressSuggestion(
	device *models.Device, result *DetectResult,
	detected DetectedAddress, target *models.Network,
) models.NetworkSuggestion {
	return models.NetworkSuggestion{
		ID:    "add-address:" + device.Name + ":" + target.ID + ":" + detected.Address,
		Kind:  models.SuggestionAddAddress,
		Title: fmt.Sprintf("%s：登记到虚拟局域网「%s」，地址 %s", device.Name, target.Name, detected.Address),
		Reason: joinSentences(
			virtualAddressReason(detected.SoftwareName, detected.Address)),
		DefaultChecked: true,
		DeviceID:       device.ID,
		DeviceName:     device.Name,
		Address:        detected.Address,
		NetworkID:      target.ID,
		NetworkName:    target.Name,
	}
}

// updateVirtualAddressSuggestion 生成虚拟局域网内改地址的建议。
func updateVirtualAddressSuggestion(
	device *models.Device, result *DetectResult,
	detected DetectedAddress, existing *models.NetworkMembership,
) models.NetworkSuggestion {
	software := detected.SoftwareName
	if software == "" || software == SoftwareNameUnknown {
		software = "虚拟"
	}
	return models.NetworkSuggestion{
		ID:    "update-address:" + device.Name + ":" + existing.NetworkID + ":" + existing.Address,
		Kind:  models.SuggestionUpdateAddress,
		Title: fmt.Sprintf("%s：把「%s」里的虚拟地址 %s 改成 %s", device.Name, existing.NetworkName, existing.Address, detected.Address),
		Reason: fmt.Sprintf(
			"它现在的 %s 地址是 %s；登记的 %s 已经不在它身上了，判断为软件重新分配了地址。",
			software, detected.Address, existing.Address),
		DefaultChecked: true,
		DeviceID:       device.ID,
		DeviceName:     device.Name,
		Address:        detected.Address,
		OldAddress:     existing.Address,
		NetworkID:      existing.NetworkID,
		NetworkName:    existing.NetworkName,
		OldNetworkID:   existing.NetworkID,
		OldNetworkName: existing.NetworkName,
	}
}

// virtualAddressReason 用白话说明一台机器上的虚拟地址。
func virtualAddressReason(software, address string) string {
	if software == "" || software == SoftwareNameUnknown {
		return "它有一个虚拟地址 " + address
	}
	return fmt.Sprintf("它装了 %s，地址是 %s", software, address)
}

// fillSiteSuggestions 给没有登记地点、而所在物理局域网登记了地点的机器
// 补地点。
func fillSiteSuggestions(groups []*lanGroup, index *viewIndex) []models.NetworkSuggestion {
	var suggestions []models.NetworkSuggestion
	for _, group := range groups {
		if group.network == nil || group.network.SiteID == "" {
			continue
		}
		for _, member := range group.members {
			device := index.devicesByID[member.result.DeviceID]
			if device == nil || device.SiteID != "" {
				continue
			}
			suggestions = append(suggestions, models.NetworkSuggestion{
				ID:    "fill-site:" + device.Name + ":" + group.network.SiteID,
				Kind:  models.SuggestionFillSite,
				Title: fmt.Sprintf("%s：登记地点「%s」", device.Name, group.network.SiteName),
				Reason: joinSentences(fmt.Sprintf(
					"它在「%s」这个局域网里，那里登记的地点是「%s」",
					group.network.Name, group.network.SiteName)),
				DefaultChecked: true,
				DeviceID:       device.ID,
				DeviceName:     device.Name,
				SiteID:         group.network.SiteID,
				SiteName:       group.network.SiteName,
			})
		}
	}
	return suggestions
}

// inferenceSuggestions 给识别失败、但服务器条目地址落在唯一一个已登记物
// 理局域网网段内的机器生成不勾选的加地址建议。这类建议只按网段推断，
// 没有登录核对。
func inferenceSuggestions(resultByDevice map[string]*DetectResult, index *viewIndex) []models.NetworkSuggestion {
	var suggestions []models.NetworkSuggestion
	for _, device := range index.view.Devices {
		result := resultByDevice[device.ID]
		if result == nil || result.Status == DetectIdentified {
			continue
		}
		if len(device.Memberships) > 0 {
			continue
		}
		var host string
		for _, server := range index.view.Servers {
			if server.DeviceID != device.ID {
				continue
			}
			if _, err := netip.ParseAddr(server.Host); err != nil {
				// 只按 IP 地址推断网段；域名不参与这个建议。
				continue
			}
			host = server.Host
			break
		}
		if host == "" {
			continue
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
		if len(matches) != 1 {
			continue
		}
		suggestions = append(suggestions, models.NetworkSuggestion{
			ID:    "add-address:" + device.Name + ":" + matches[0].ID + ":" + host,
			Kind:  models.SuggestionAddAddress,
			Title: fmt.Sprintf("%s：把服务器条目地址 %s 登记到「%s」", device.Name, host, matches[0].Name),
			Reason: joinSentences(
				fmt.Sprintf("这台机器登录不上；登记的登录地址 %s 落在「%s」的网段 %s 内",
					host, matches[0].Name, matches[0].NetworkRange),
				"只按网段推断，没有登录核对"),
			DefaultChecked: false,
			DeviceID:       device.ID,
			DeviceName:     device.Name,
			Address:        host,
			NetworkID:      matches[0].ID,
			NetworkName:    matches[0].Name,
		})
	}
	return suggestions
}

// ValidRegistrationAddress 判断登记地址是不是合法的 IP 或域名。地址栏里
// 写了说明文字（例如带冒号端口或括号说明）时返回 false。
func ValidRegistrationAddress(address string) bool {
	address = strings.TrimSpace(address)
	if address == "" {
		return false
	}
	if addr, err := netip.ParseAddr(address); err == nil && addr.IsValid() {
		return true
	}
	labels := strings.Split(address, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 {
			return false
		}
		if strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, symbol := range label {
			if symbol >= 'a' && symbol <= 'z' || symbol >= 'A' && symbol <= 'Z' ||
				symbol >= '0' && symbol <= '9' || symbol == '-' || symbol == '_' {
				continue
			}
			return false
		}
	}
	return true
}

// suggestionKindOrder 是建议的固定排序：与存储层应用次序一致，方便使用
// 者按顺序阅读。
var suggestionKindOrder = map[models.NetworkSuggestionKind]int{
	models.SuggestionCreateLocalDevice: -2,
	models.SuggestionLinkLocalDevice:   -1,
	models.SuggestionCreateNetwork:     0,
	models.SuggestionRemoveAddress:     1,
	models.SuggestionUpdateAddress:     2,
	models.SuggestionMoveAddress:       3,
	models.SuggestionAddAddress:        4,
	models.SuggestionFillSite:          5,
	models.SuggestionAddLink:           6,
}

// sortSuggestions 按种类、设备、地址排序，保证同一输入每次输出一致。
func sortSuggestions(suggestions []models.NetworkSuggestion) {
	sort.Slice(suggestions, func(i, j int) bool {
		left, right := suggestions[i], suggestions[j]
		if suggestionKindOrder[left.Kind] != suggestionKindOrder[right.Kind] {
			return suggestionKindOrder[left.Kind] < suggestionKindOrder[right.Kind]
		}
		if left.DeviceName != right.DeviceName {
			return left.DeviceName < right.DeviceName
		}
		if left.NetworkName != right.NetworkName {
			return left.NetworkName < right.NetworkName
		}
		return left.Address < right.Address
	})
}

// sortOtherAddresses 按设备与地址排序其他地址列表。
func sortOtherAddresses(other []OtherAddress) {
	sort.Slice(other, func(i, j int) bool {
		if other[i].DeviceName != other[j].DeviceName {
			return other[i].DeviceName < other[j].DeviceName
		}
		return other[i].Address < other[j].Address
	})
}

// dropAddsCoveredByMoves 去掉与移动建议重复的加地址建议：移动建议已经
// 把同一台机器以同一地址写到目标网络，再加一条同样的加地址建议只会让
// 应用结果多一条「已经一致」的空操作。
func dropAddsCoveredByMoves(suggestions []models.NetworkSuggestion) []models.NetworkSuggestion {
	moved := make(map[string]bool)
	for _, suggestion := range suggestions {
		if suggestion.Kind != models.SuggestionMoveAddress {
			continue
		}
		moved[suggestion.DeviceID+"|"+suggestion.NetworkID+"|"+strings.TrimSpace(suggestion.Address)] = true
	}
	if len(moved) == 0 {
		return suggestions
	}
	out := make([]models.NetworkSuggestion, 0, len(suggestions))
	for _, suggestion := range suggestions {
		if suggestion.Kind == models.SuggestionAddAddress &&
			moved[suggestion.DeviceID+"|"+suggestion.NetworkID+"|"+strings.TrimSpace(suggestion.Address)] {
			continue
		}
		out = append(out, suggestion)
	}
	return out
}

// dropRedundantSuggestions 去掉彼此重复、应用时会变成「已经一致」的建
// 议：例如加地址建议已经顺带补了地点，就不再给同一台机器同地点的补地
// 点建议；更新地址已经写好的同一网络同一地址，也不再给加地址建议。
func dropRedundantSuggestions(suggestions []models.NetworkSuggestion) []models.NetworkSuggestion {
	siteByDevice := make(map[string]string)
	writtenAddresses := make(map[string]bool)
	changedMemberships := make(map[string]bool)
	for _, suggestion := range suggestions {
		switch suggestion.Kind {
		case models.SuggestionAddAddress:
			if suggestion.SiteID != "" || strings.TrimSpace(suggestion.SiteName) != "" {
				key := siteSuggestionKey(suggestion.SiteID, suggestion.SiteName)
				if _, exists := siteByDevice[suggestion.DeviceID]; !exists {
					siteByDevice[suggestion.DeviceID] = key
				}
			}
		case models.SuggestionUpdateAddress, models.SuggestionMoveAddress:
			writtenAddresses[addressSuggestionKey(
				suggestion.DeviceID, suggestion.NetworkID, suggestion.Address)] = true
			oldNetworkID := suggestion.OldNetworkID
			if oldNetworkID == "" {
				oldNetworkID = suggestion.NetworkID
			}
			changedMemberships[suggestion.DeviceID+"|"+oldNetworkID] = true
		}
	}
	seenIDs := make(map[string]bool, len(suggestions))
	seenAdds := make(map[string]bool, len(suggestions))
	finished := make(map[string]bool)
	out := make([]models.NetworkSuggestion, 0, len(suggestions))
	for _, suggestion := range suggestions {
		if suggestion.ID != "" && seenIDs[suggestion.ID] {
			continue
		}
		switch suggestion.Kind {
		case models.SuggestionRemoveAddress:
			// 同一条成员登记已经要改成新地址或移到别处时，不要再给
			// 一条「去掉这条登记」的建议，否则应用时会互相冲突。
			if changedMemberships[suggestion.DeviceID+"|"+suggestion.OldNetworkID] {
				continue
			}
		case models.SuggestionFillSite:
			key := siteSuggestionKey(suggestion.SiteID, suggestion.SiteName)
			if siteByDevice[suggestion.DeviceID] == key {
				continue
			}
			finishedKey := "site|" + suggestion.DeviceID + "|" + key
			if finished[finishedKey] {
				continue
			}
			finished[finishedKey] = true
		case models.SuggestionAddAddress:
			key := addressSuggestionKey(suggestion.DeviceID, suggestion.NetworkID, suggestion.Address)
			if writtenAddresses[key] || seenAdds[key] {
				continue
			}
			seenAdds[key] = true
		}
		if suggestion.ID != "" {
			seenIDs[suggestion.ID] = true
		}
		out = append(out, suggestion)
	}
	return out
}

func addressSuggestionKey(deviceID, networkID, address string) string {
	return deviceID + "|" + networkID + "|" + strings.ToLower(strings.TrimSpace(address))
}

func siteSuggestionKey(siteID, siteName string) string {
	if name := strings.ToLower(strings.TrimSpace(siteName)); name != "" {
		return "name:" + name
	}
	return "id:" + siteID
}

// dropDuplicateSuggestionIDs 是生成建议的最后一步检查：同一份建议列表
// 里标识符必须唯一，重复时保留第一条，避免存储层整批拒绝。
func dropDuplicateSuggestionIDs(suggestions []models.NetworkSuggestion) []models.NetworkSuggestion {
	seen := make(map[string]bool, len(suggestions))
	out := make([]models.NetworkSuggestion, 0, len(suggestions))
	for _, suggestion := range suggestions {
		if suggestion.ID != "" {
			if seen[suggestion.ID] {
				continue
			}
			seen[suggestion.ID] = true
		}
		out = append(out, suggestion)
	}
	return out
}

// protectLoginAddressSuggestions 确保去掉或改掉地址的建议不会让原来能
// 登录的服务器条目登录不上。对每条会让设备成员里不再有这个登录地址的
// 建议，逐个检查该设备的服务器条目：
//   - 有条目的登录地址为空：建议保持原勾选状态，理由写明登录地址会保
//     留，并把这次登录用过的地址交给应用层写入空的登录地址；
//   - 有条目的登录地址不为空且不同于这个地址：不能覆盖使用者填的登录
//     地址，建议改为默认不勾选并说明去掉后可能登录不上；
//   - 其余情况（条目的登录地址就是这个地址）：维持现状，理由同样写明
//     登录地址会保留。
//
// 新旧地址相同（例如只是把同一个地址换到另一个网络）或者旧地址同时登
// 记在设备的其他网络里时，应用后登录地址仍然是设备的网络成员，不需要
// 处理。
func protectLoginAddressSuggestions(
	results []DetectResult, index *viewIndex, suggestions []models.NetworkSuggestion,
) []models.NetworkSuggestion {
	resultByDevice := make(map[string]*DetectResult, len(results))
	for i := range results {
		if strings.TrimSpace(results[i].LoginAddress) == "" {
			continue
		}
		resultByDevice[results[i].DeviceID] = &results[i]
	}
	if len(resultByDevice) == 0 {
		return suggestions
	}
	for i := range suggestions {
		suggestion := &suggestions[i]
		switch suggestion.Kind {
		case models.SuggestionRemoveAddress, models.SuggestionUpdateAddress, models.SuggestionMoveAddress:
		default:
			continue
		}
		result := resultByDevice[suggestion.DeviceID]
		if result == nil {
			continue
		}
		loginAddress := strings.TrimSpace(result.LoginAddress)
		oldAddress := strings.TrimSpace(suggestion.OldAddress)
		if oldAddress == "" || !sameAddressText(oldAddress, loginAddress) {
			continue
		}
		if suggestion.Kind == models.SuggestionUpdateAddress || suggestion.Kind == models.SuggestionMoveAddress {
			if sameAddressText(strings.TrimSpace(suggestion.Address), oldAddress) {
				continue
			}
		}
		device := index.devicesByID[suggestion.DeviceID]
		if device == nil {
			continue
		}
		oldNetworkID := suggestion.OldNetworkID
		if oldNetworkID == "" {
			oldNetworkID = suggestion.NetworkID
		}
		if deviceHasOtherMembershipWithAddress(device, oldAddress, oldNetworkID) {
			continue
		}
		entries := serverEntriesForDevice(index.view.Servers, device.ID)
		if len(entries) == 0 {
			continue
		}
		deviceName := strings.TrimSpace(suggestion.DeviceName)
		if deviceName == "" {
			deviceName = device.Name
		}
		differentHost := false
		for _, server := range entries {
			host := strings.TrimSpace(server.Host)
			if host != "" && !sameAddressText(host, loginAddress) {
				differentHost = true
				break
			}
		}
		if differentHost {
			suggestion.DefaultChecked = false
			suggestion.Reason = replaceLoginImpactReason(
				suggestion.Reason,
				fmt.Sprintf("现在就是用这个地址登录「%s」的，去掉后可能登录不上。", deviceName),
			)
		} else {
			suggestion.Reason = replaceLoginImpactReason(
				suggestion.Reason, "登录地址会保留，不影响登录。")
		}
		suggestion.LoginAddressToKeep = loginAddress
		suggestion.LoginServerID = result.ServerID
	}
	return suggestions
}

// serverEntriesForDevice 返回一台设备的全部服务器条目。
func serverEntriesForDevice(servers []*models.Server, deviceID string) []*models.Server {
	var out []*models.Server
	for _, server := range servers {
		if server != nil && server.DeviceID == deviceID {
			out = append(out, server)
		}
	}
	return out
}

// deviceHasOtherMembershipWithAddress 判断设备是否在另一条网络的成员登记
// 里也登记了同一个地址。
func deviceHasOtherMembershipWithAddress(
	device *models.Device, address, excludeNetworkID string,
) bool {
	for _, membership := range device.Memberships {
		if membership == nil || membership.NetworkID == excludeNetworkID {
			continue
		}
		if sameAddressText(membership.Address, address) {
			return true
		}
	}
	return false
}

// sameAddressText 判断两个地址文本是否指向同一个地址：IP 按标准写法比
// 较，域名不区分英文大小写。
func sameAddressText(left, right string) bool {
	left = strings.TrimSpace(left)
	right = strings.TrimSpace(right)
	if left == "" || right == "" {
		return false
	}
	if leftAddr, err := netip.ParseAddr(left); err == nil {
		if rightAddr, err := netip.ParseAddr(right); err == nil {
			return leftAddr == rightAddr
		}
	}
	return strings.EqualFold(left, right)
}

// replaceLoginImpactReason 把旧理由里的「登录方式不受影响」换成按登录地
// 址处理后的说明；旧理由没有这句话时把说明追加到末尾。
func replaceLoginImpactReason(reason, sentence string) string {
	const legacy = "登录方式不受影响。"
	if strings.Contains(reason, legacy) {
		return strings.ReplaceAll(reason, legacy, sentence)
	}
	return joinSentences(reason, sentence)
}
