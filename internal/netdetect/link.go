package netdetect

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"ssh-manager-mcp/internal/dialplan"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/probe"
	"ssh-manager-mcp/internal/sshbroker"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/vault"
)

// 互通检查的固定限制来自设计决定：起点网络只取物理局域网、每个起点网络
// 最多 2 台起点机器、每个目标局域网最多 4 个地址端口、单地址建连默认 1
// 秒、每台起点机器最多探测 32 个地址端口、最多 5 台起点机器并发执行。
const (
	MaxLinkStartMachines = 2
	MaxLinkTargets       = 4
	MaxLinkProbeItems    = 32
	DefaultLinkTimeout   = time.Second
	linkConcurrency      = 5
	virtualRouteCutoff   = 20 * time.Millisecond
)

// LinkCheckStart 是一个互通检查组合里的一台起点机器。
type LinkCheckStart struct {
	DeviceID   string
	DeviceName string
	Local      bool
	Shell      models.ShellType
	ServerID   string
}

// LinkCheckTarget 是目标局域网里的一个「地址:端口」检查目标。
type LinkCheckTarget struct {
	DeviceID   string
	DeviceName string
	Address    string
	Port       int
}

// LinkCheckPlan 是一个有序「起点网络 → 物理局域网」组合的检查计划。
// SkipReason 非空表示这个组合不测试，原因写给使用者看。
type LinkCheckPlan struct {
	FromNetworkID   string
	FromNetworkName string
	ToNetworkID     string
	ToNetworkName   string
	ExistingLink    bool
	Starts          []LinkCheckStart
	// FallbackStarts 是同一批候选中排在 Starts 后面的机器；某台起点没检查
	// 成时，每个起点网络最多从这里再补 1 台。
	FallbackStarts []LinkCheckStart
	Targets        []LinkCheckTarget
	SkipReason     string
	SkipSilent     bool
}

// LinkNote 是互通检查的提示，例如网段重叠无法区分、已登记互通这次测不
// 通。提示不会自动修改登记。
type LinkNote struct {
	FromNetworkName string
	ToNetworkName   string
	Message         string
}

// RemoteProbeFunc 是在起点服务器上执行固定批量探测命令的可替换注入点。
type RemoteProbeFunc func(
	ctx context.Context,
	server *models.Server,
	shell models.ShellType,
	command string,
) (string, error)

// LocalProbeFunc 是本机直接测试一个地址端口的可替换注入点，返回建连耗
// 时。
type LocalProbeFunc func(ctx context.Context, address string, port int, timeout time.Duration) (time.Duration, error)

// LinkRunOptions 是互通检查执行选项。RemoteProbe 与 LocalProbe 为空时使
// 用生产实现；生产实现需要 Store 提供登录信息。
type LinkRunOptions struct {
	Store       *store.Store
	Instance    string
	RemoteProbe RemoteProbeFunc
	LocalProbe  LocalProbeFunc
	Timeout     time.Duration
	Progress    func(ProgressEvent)
}

// PlanLinkChecks 是纯函数：对每个有序的（物理局域网 → 物理局域网）且不同
// 网络的组合生成互通检查计划。虚拟局域网不能当起点，已登记的虚拟起点互
// 通也不主动测。两个网络网段相同或重叠时不测，理由写明无法区分；起点机
// 器自己也在目标网络里或自己有网卡地址在目标网段内时不能当起点。
func PlanLinkChecks(view RegistrationView, results []DetectResult) []LinkCheckPlan {
	index := newViewIndex(view)
	resultByDevice := make(map[string]*DetectResult, len(results))
	for i := range results {
		resultByDevice[results[i].DeviceID] = &results[i]
	}
	fromNetworks := append([]*models.Network(nil), view.Networks...)
	sort.Slice(fromNetworks, func(i, j int) bool { return fromNetworks[i].Name < fromNetworks[j].Name })
	physicalNetworks := make([]*models.Network, 0, len(fromNetworks))
	for _, network := range fromNetworks {
		if network.Type == models.NetworkPhysical {
			physicalNetworks = append(physicalNetworks, network)
		}
	}
	fromNetworks = physicalNetworks
	toNetworks := append([]*models.Network(nil), fromNetworks...)
	var plans []LinkCheckPlan
	var startsUnavailableByLogin bool
	for _, from := range fromNetworks {
		for _, to := range toNetworks {
			if from.ID == to.ID {
				continue
			}
			plan := LinkCheckPlan{
				FromNetworkID: from.ID, FromNetworkName: from.Name,
				ToNetworkID: to.ID, ToNetworkName: to.Name,
			}
			plan.ExistingLink = hasLink(view.Links, from.ID, to.ID)
			if reason := linkSkipReason(from, to); reason != "" {
				plan.SkipReason = reason
				plans = append(plans, plan)
				continue
			}
			candidates, unavailable := linkStarts(from, to, index, resultByDevice)
			startsUnavailableByLogin = unavailable
			if len(candidates) > MaxLinkStartMachines {
				plan.Starts = append([]LinkCheckStart(nil), candidates[:MaxLinkStartMachines]...)
				plan.FallbackStarts = append([]LinkCheckStart(nil), candidates[MaxLinkStartMachines:]...)
			} else {
				plan.Starts = candidates
			}
			plan.Targets = linkTargets(to, index)
			if len(plan.Starts) == 0 {
				if startsUnavailableByLogin {
					// 起点机器本来有，但这次整理全都登录不上；这不是「不通」，
					// 只是没检查。
					plan.SkipReason = "没有能登录的机器，没检查"
				} else {
					plan.SkipReason = "起点网络里没有可登录、且不在目标局域网里的机器"
					plan.SkipSilent = true
				}
			} else if len(plan.Targets) == 0 {
				plan.SkipReason = "目标局域网里没有可测试的已登记地址"
				plan.SkipSilent = true
			}
			plans = append(plans, plan)
		}
	}
	return plans
}

// hasLink 判断这条互通关系已经登记。
func hasLink(links []LinkPair, fromID, toID string) bool {
	for _, link := range links {
		if link.FromNetworkID == fromID && link.ToNetworkID == toID {
			return true
		}
	}
	return false
}

// linkSkipReason 判断两个网络是否网段相同或重叠。
func linkSkipReason(from, to *models.Network) string {
	fromPrefix, fromOK := networkPrefix(from)
	toPrefix, toOK := networkPrefix(to)
	if !fromOK || !toOK {
		return ""
	}
	if prefixesOverlap(fromPrefix, toPrefix) {
		return fmt.Sprintf(
			"两个网络的网段 %s 与 %s 相同或重叠，无法区分哪次连接走哪个网络，不测也不建议互通",
			fromPrefix.String(), toPrefix.String())
	}
	return ""
}

// prefixesOverlap 判断两个网段是否有交集。
func prefixesOverlap(left, right netip.Prefix) bool {
	return left.Contains(right.Addr()) || right.Contains(left.Addr())
}

// linkStarts 选起点机器：优先刚识别成功的，其次本机；起点机器自己也是
// 目标网络成员或自己有网卡地址在目标网段内时不能当起点；这次整理里登
// 录不上的机器不再当起点。返回按优先级排好的全部候选，由调用方取前
// MaxLinkStartMachines 台并保留后面的候选用于补测。第二个返回值表示有
// 没有机器只是因为登录不上而被排除。
func linkStarts(from, to *models.Network, index *viewIndex, resultByDevice map[string]*DetectResult) ([]LinkCheckStart, bool) {
	toPrefix, toHasPrefix := networkPrefix(to)
	var candidates []LinkCheckStart
	startsUnavailableByLogin := false
	for _, device := range index.view.Devices {
		membership := index.membershipFor(device.ID, from.ID)
		if membership == nil {
			continue
		}
		if index.membershipFor(device.ID, to.ID) != nil {
			continue
		}
		if toHasPrefix {
			if addressInPrefix(membership.Address, toPrefix) {
				continue
			}
			result := resultByDevice[device.ID]
			if result != nil && deviceHasAddressInPrefix(result, toPrefix) {
				continue
			}
		}
		result := resultByDevice[device.ID]
		if result != nil && result.Status == DetectUnreachable && !result.Local {
			// 登录不上的机器不能当互通起点；提示「没检查」而不是「不通」。
			startsUnavailableByLogin = true
			continue
		}
		if fromPrefix, ok := networkPrefix(from); ok && result != nil && result.Status == DetectIdentified &&
			!deviceHasAddressInPrefix(result, fromPrefix) {
			// 登记在这个局域网、网卡却不在这个网段：多半经端口映射登录，
			// 它测得通或不通都不能代表这个局域网。
			continue
		}
		var servers []*models.Server
		for _, server := range index.view.Servers {
			if server.DeviceID == device.ID {
				servers = append(servers, server)
			}
		}
		sort.Slice(servers, func(i, j int) bool { return servers[i].Name < servers[j].Name })
		local := result != nil && result.Local
		if local {
			candidates = append(candidates, LinkCheckStart{
				DeviceID: device.ID, DeviceName: device.Name, Local: true,
			})
			continue
		}
		if len(servers) == 0 {
			continue
		}
		candidates = append(candidates, LinkCheckStart{
			DeviceID: device.ID, DeviceName: device.Name,
			Shell:    models.NormalizeShellType(string(servers[0].ShellType)),
			ServerID: servers[0].ID,
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		leftScore := startScore(candidates[i], resultByDevice)
		rightScore := startScore(candidates[j], resultByDevice)
		if leftScore != rightScore {
			return leftScore < rightScore
		}
		return candidates[i].DeviceName < candidates[j].DeviceName
	})
	return candidates, startsUnavailableByLogin
}

// startScore 给起点机器排序：刚识别成功的本机最优先，其次刚识别成功的
// 远端机器，再次本机，最后其他远端机器。
func startScore(start LinkCheckStart, resultByDevice map[string]*DetectResult) int {
	result := resultByDevice[start.DeviceID]
	identified := result != nil && result.Status == DetectIdentified
	switch {
	case identified && start.Local:
		return 0
	case identified:
		return 1
	case start.Local:
		return 2
	default:
		return 3
	}
}

// deviceHasAddressInPrefix 判断识别结果里是否有地址落在目标网段内。
func deviceHasAddressInPrefix(result *DetectResult, prefix netip.Prefix) bool {
	for _, address := range result.Addresses {
		if address.Kind == AddressIgnored {
			continue
		}
		if addressInPrefix(address.Address, prefix) {
			return true
		}
	}
	return false
}

// linkTargets 选目标局域网里最多 4 个「地址:端口」：服务器条目端口优
// 先，提供共享存储的设备另加 445；地址必须是这个网络里登记的地址。
func linkTargets(to *models.Network, index *viewIndex) []LinkCheckTarget {
	providers := make(map[string]bool, len(index.view.SharedStorageProviderDeviceIDs))
	for _, deviceID := range index.view.SharedStorageProviderDeviceIDs {
		providers[deviceID] = true
	}
	var targets []LinkCheckTarget
	seen := make(map[string]bool)
	for _, device := range index.view.Devices {
		membership := index.membershipFor(device.ID, to.ID)
		if membership == nil {
			continue
		}
		address := strings.TrimSpace(membership.Address)
		if address == "" || !ValidRegistrationAddress(address) {
			continue
		}
		var ports []int
		for _, server := range index.view.Servers {
			if server.DeviceID != device.ID {
				continue
			}
			if server.Port > 0 && server.Port <= 65535 && !containsInt(ports, server.Port) {
				ports = append(ports, server.Port)
			}
		}
		if providers[device.ID] && !containsInt(ports, 445) {
			ports = append(ports, 445)
		}
		sort.Ints(ports)
		for _, port := range ports {
			key := address + ":" + strconv.Itoa(port)
			if seen[key] {
				continue
			}
			seen[key] = true
			targets = append(targets, LinkCheckTarget{
				DeviceID: device.ID, DeviceName: device.Name, Address: address, Port: port,
			})
		}
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].DeviceName != targets[j].DeviceName {
			return targets[i].DeviceName < targets[j].DeviceName
		}
		return targets[i].Port < targets[j].Port
	})
	if len(targets) > MaxLinkTargets {
		targets = targets[:MaxLinkTargets]
	}
	return targets
}

// containsInt 判断切片里是否已有这个整数。
func containsInt(values []int, wanted int) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

// linkEvidence 是一次成功建连的证据。
type linkEvidence struct {
	startDeviceID  string
	startName      string
	targetDeviceID string
	targetName     string
	duration       time.Duration
}

// linkPlanResult 是一个互通检查计划的探测结论：成功时 success 非空，失
// 败时 failure 带原因。uncheckedStarts 保存没检查成的起点机器；它们没有
// 真正测过，不计入 failures。
type linkPlanResult struct {
	success   *linkEvidence
	successes []*linkEvidence
	failures  []string
	// uncheckedStarts 保存命令执行出错或没有输出结果行的起点机器名称。
	uncheckedStarts []string
	uncheckedReason string
	// unchecked 与 loginFailure 用于单台起点在某个计划上的结论：unchecked
	// 表示这台起点没有真正测过，loginFailure 表示原因是登录不上。
	unchecked    bool
	loginFailure bool
	failure      string
}

// linkTargetResult 是一个「地址:端口」的建连结论。
type linkTargetResult struct {
	ok       bool
	duration time.Duration
	failure  string
	// unchecked 表示这个目标没有真正测过：登录或执行命令失败、或者输出里
	// 没有这个地址的结果行。
	unchecked bool
	// loginFailure 表示没检查成的原因是登录不上起点服务器本身。
	loginFailure bool
	// noResult 表示输出里缺少这个地址的结果行。
	noResult bool
}

// RunLinkChecks 按起点机器合并执行互通检查计划：远端起点先用固定命令并
// 行探测每个目标局域网的第一个地址，失败时再测其余地址；本机起点直接拨
// 号。任一目标连通且互通尚未登记时给出 add-link 建议；已登记的互通不重
// 复建议，这次测不通时给出提示。
func RunLinkChecks(
	ctx context.Context,
	plans []LinkCheckPlan,
	view RegistrationView,
	opts LinkRunOptions,
) ([]models.NetworkSuggestion, []LinkNote, error) {
	if len(plans) == 0 {
		return nil, nil, nil
	}
	planResults, allStartsLoginFailed, notes, err := runLinkProbes(ctx, plans, view, opts)
	if err != nil {
		return nil, notes, err
	}
	var suggestions []models.NetworkSuggestion
	for _, plan := range plans {
		if plan.SkipReason != "" {
			if plan.SkipSilent {
				// 没有起点机器或没有目标地址属于正常登记状态，不值得
				// 刷一屏提示；只有网段重叠这类需要使用者注意的原因才
				// 输出提示。
				continue
			}
			notes = append(notes, LinkNote{
				FromNetworkName: plan.FromNetworkName, ToNetworkName: plan.ToNetworkName,
				Message: plan.SkipReason,
			})
			continue
		}
		result := planResults[planKey(plan)]
		if result == nil {
			continue
		}
		if allStartsLoginFailed[planKey(plan)] {
			notes = append(notes, LinkNote{
				FromNetworkName: plan.FromNetworkName, ToNetworkName: plan.ToNetworkName,
				Message: "没有能登录的机器，没检查",
			})
			continue
		}
		if result.success != nil {
			if plan.ExistingLink {
				notes = append(notes, LinkNote{
					FromNetworkName: plan.FromNetworkName, ToNetworkName: plan.ToNetworkName,
					Message: fmt.Sprintf(
						"网络「%s」到「%s」的互通已登记，这次从 %s 实测连通（耗时 %s）。",
						plan.FromNetworkName, plan.ToNetworkName, result.success.startName,
						models.FormatDurationMillisecondsLabel(result.success.duration)),
				})
				continue
			}
			defaultChecked, reason := linkSuggestionDefault(plan, result, view)
			suggestions = append(suggestions, models.NetworkSuggestion{
				ID:     "add-link:" + plan.FromNetworkID + ":" + plan.ToNetworkID,
				Kind:   models.SuggestionAddLink,
				Title:  fmt.Sprintf("登记「%s」的机器能直接连到「%s」", plan.FromNetworkName, plan.ToNetworkName),
				Reason: reason, DefaultChecked: defaultChecked,
				FromNetworkID: plan.FromNetworkID, FromNetworkName: plan.FromNetworkName,
				ToNetworkID: plan.ToNetworkID, ToNetworkName: plan.ToNetworkName,
			})
			continue
		}
		if plan.ExistingLink {
			if len(result.failures) == 0 && len(result.uncheckedStarts) > 0 {
				reason := result.uncheckedReason
				if reason == "" {
					reason = "服务器未返回结果"
				}
				notes = append(notes, LinkNote{
					FromNetworkName: plan.FromNetworkName, ToNetworkName: plan.ToNetworkName,
					Message: fmt.Sprintf(
						"网络「%s」到「%s」的互通已登记，但这次没有检查成：%s。登记不会被自动删除，请人工核对。",
						plan.FromNetworkName, plan.ToNetworkName, reason),
				})
				continue
			}
			notes = append(notes, LinkNote{
				FromNetworkName: plan.FromNetworkName, ToNetworkName: plan.ToNetworkName,
				Message: fmt.Sprintf(
					"网络「%s」到「%s」的互通已登记，但这次没有测通：%s。登记不会被自动删除，请人工核对。",
					plan.FromNetworkName, plan.ToNetworkName, result.failure),
			})
		}
	}
	sortSuggestions(suggestions)
	sort.Slice(notes, func(i, j int) bool {
		if notes[i].FromNetworkName != notes[j].FromNetworkName {
			return notes[i].FromNetworkName < notes[j].FromNetworkName
		}
		return notes[i].ToNetworkName < notes[j].ToNetworkName
	})
	return suggestions, notes, nil
}

// planKey 是计划结果表的键。
func planKey(plan LinkCheckPlan) string {
	return plan.FromNetworkID + "|" + plan.ToNetworkID
}

// linkSuggestionDefault 决定互通建议是否默认勾选，并生成完整理由。本次
// 建议新建且只有一台机器的局域网、只有部分起点能连、疑似经虚拟局域网转
// 过去的连接都不默认勾选；已经登记的局域网即使只有一台机器也照常判断。
func linkSuggestionDefault(plan LinkCheckPlan, result *linkPlanResult, view RegistrationView) (bool, string) {
	evidence := result.success
	base := fmt.Sprintf(
		"实测从「%s」连到「%s」，%s。",
		evidence.startName, evidence.targetName,
		models.FormatDurationMillisecondsLabel(evidence.duration))
	defaultChecked := true
	var caveats []string
	fromSingleNew := view.isSuggestedNetwork(plan.FromNetworkID) && networkMemberCount(view, plan.FromNetworkID) <= 1
	toSingleNew := view.isSuggestedNetwork(plan.ToNetworkID) && networkMemberCount(view, plan.ToNetworkID) <= 1
	if fromSingleNew || toSingleNew {
		defaultChecked = false
		caveats = append(caveats, "这个局域网目前只有这一台，登记了暂时用不上")
	}
	if len(result.successes) > 0 && len(result.failures) > 0 {
		defaultChecked = false
		caveats = append(caveats, fmt.Sprintf(
			"「%s」能连，「%s」连不上，可能只有个别机器有路线",
			result.successes[0].startName, result.failures[0]))
	}
	if len(result.uncheckedStarts) > 0 && len(result.successes)+len(result.failures) == 1 {
		// 另一台起点没检查成、也补不上同网络的其他候选机器；如实说明
		// 只从这一台测过，不把没检查成写成连不上。
		caveats = append(caveats, fmt.Sprintf("只从「%s」这一台测过", evidence.startName))
	}
	for _, success := range result.successes {
		if success.duration <= virtualRouteCutoff {
			continue
		}
		if targetNetworkSharesVirtualNetworkWith(view, success.startDeviceID, plan.ToNetworkID) {
			defaultChecked = false
			caveats = append(caveats, "可能是经虚拟局域网转过去的")
			break
		}
	}
	reason := base
	if len(caveats) > 0 {
		reason = joinSentences(base, strings.Join(caveats, "；"))
	}
	return defaultChecked, reason
}

// targetNetworkSharesVirtualNetworkWith 判断起点机器与目标网络里任意一台
// 机器登记在同一个虚拟局域网。
func targetNetworkSharesVirtualNetworkWith(view RegistrationView, startDeviceID, targetNetworkID string) bool {
	for _, device := range view.Devices {
		sharesTargetNetwork := false
		for _, membership := range device.Memberships {
			if membership.NetworkID == targetNetworkID {
				sharesTargetNetwork = true
				break
			}
		}
		if !sharesTargetNetwork {
			continue
		}
		if sharedVirtualNetworkName(view, startDeviceID, device.ID) != "" {
			return true
		}
	}
	return false
}

// networkMemberCount 统计一个网络里已登记的机器数量。
func networkMemberCount(view RegistrationView, networkID string) int {
	count := 0
	for _, device := range view.Devices {
		for _, membership := range device.Memberships {
			if membership.NetworkID == networkID {
				count++
				break
			}
		}
	}
	return count
}

// sharedVirtualNetworkName 找两台机器共同登记的虚拟局域网名字。
func sharedVirtualNetworkName(view RegistrationView, firstDeviceID, secondDeviceID string) string {
	firstVirtual := make(map[string]*models.NetworkMembership)
	for _, device := range view.Devices {
		if device.ID != firstDeviceID {
			continue
		}
		for _, membership := range device.Memberships {
			if network := networkByName(view, membership.NetworkID); network != nil && network.Type == models.NetworkVirtual {
				firstVirtual[membership.NetworkID] = membership
			}
		}
	}
	for _, device := range view.Devices {
		if device.ID != secondDeviceID {
			continue
		}
		for _, membership := range device.Memberships {
			if firstVirtual[membership.NetworkID] != nil {
				return membership.NetworkName
			}
		}
	}
	return ""
}

// networkByName 按标识符找网络。
func networkByName(view RegistrationView, networkID string) *models.Network {
	for _, network := range view.Networks {
		if network.ID == networkID {
			return network
		}
	}
	return nil
}

// runLinkProbes 把计划按起点机器分组并执行探测。
func runLinkProbes(
	ctx context.Context, plans []LinkCheckPlan, view RegistrationView, opts LinkRunOptions,
) (map[string]*linkPlanResult, map[string]bool, []LinkNote, error) {
	groups := make(map[string]*linkStartGroup)
	var order []string
	for _, plan := range plans {
		if plan.SkipReason != "" || len(plan.Starts) == 0 || len(plan.Targets) == 0 {
			continue
		}
		for _, start := range plan.Starts {
			key := linkStartKey(start)
			group := groups[key]
			if group == nil {
				group = &linkStartGroup{start: start}
				groups[key] = group
				order = append(order, key)
			}
			group.plans = append(group.plans, plan)
		}
	}
	sort.Strings(order)
	if len(order) == 0 {
		return map[string]*linkPlanResult{}, map[string]bool{}, nil, nil
	}

	outcomes, notes := runLinkGroups(ctx, groups, order, view, opts, true)

	// 某台起点没检查成（登录或执行命令出错、或者对全部目标都没有结果行）
	// 时，不算「连不上」；从同一批候选里换下一台机器补上，每个起点网络最
	// 多再补 1 台。
	supplementByPlan := make(map[string]LinkCheckStart)
	fallbackByFrom := make(map[string]LinkCheckStart)
	for _, plan := range plans {
		if plan.SkipReason != "" || len(plan.Starts) == 0 || len(plan.Targets) == 0 {
			continue
		}
		key := planKey(plan)
		needsSupplement := false
		for _, start := range plan.Starts {
			result := outcomes[key][linkStartKey(start)]
			if result != nil && result.unchecked {
				needsSupplement = true
				break
			}
		}
		if !needsSupplement || len(plan.FallbackStarts) == 0 {
			continue
		}
		if chosen, ok := fallbackByFrom[plan.FromNetworkID]; ok {
			if containsLinkStart(plan.FallbackStarts, chosen) {
				supplementByPlan[key] = chosen
			}
			continue
		}
		chosen := plan.FallbackStarts[0]
		fallbackByFrom[plan.FromNetworkID] = chosen
		supplementByPlan[key] = chosen
	}
	if len(supplementByPlan) > 0 {
		supplementGroups := make(map[string]*linkStartGroup)
		var supplementOrder []string
		for _, plan := range plans {
			start, ok := supplementByPlan[planKey(plan)]
			if !ok {
				continue
			}
			key := linkStartKey(start)
			group := supplementGroups[key]
			if group == nil {
				group = &linkStartGroup{start: start}
				supplementGroups[key] = group
				supplementOrder = append(supplementOrder, key)
			}
			group.plans = append(group.plans, plan)
		}
		sort.Strings(supplementOrder)
		supplementOutcomes, supplementNotes := runLinkGroups(
			ctx, supplementGroups, supplementOrder, view, opts, false)
		for planKey, startMap := range supplementOutcomes {
			if outcomes[planKey] == nil {
				outcomes[planKey] = make(map[string]*linkPlanResult)
			}
			for startKey, result := range startMap {
				outcomes[planKey][startKey] = result
			}
		}
		notes = dedupeLinkNotes(append(notes, supplementNotes...))
	}

	allStartsLoginFailed := make(map[string]bool, len(plans))
	results := make(map[string]*linkPlanResult, len(plans))
	for _, plan := range plans {
		if plan.SkipReason != "" || len(plan.Starts) == 0 || len(plan.Targets) == 0 {
			continue
		}
		key := planKey(plan)
		combined := &linkPlanResult{}
		starts := append([]LinkCheckStart(nil), plan.Starts...)
		if supplement, ok := supplementByPlan[key]; ok {
			starts = append(starts, supplement)
		}
		sawResult := false
		allLoginFailed := true
		for _, start := range starts {
			result := outcomes[key][linkStartKey(start)]
			if result == nil {
				continue
			}
			sawResult = true
			if result.unchecked {
				combined.uncheckedStarts = append(combined.uncheckedStarts, result.uncheckedStarts...)
				if combined.uncheckedReason == "" {
					combined.uncheckedReason = result.uncheckedReason
				}
				if !result.loginFailure {
					allLoginFailed = false
				}
				continue
			}
			allLoginFailed = false
			combined.successes = append(combined.successes, result.successes...)
			combined.failures = append(combined.failures, result.failures...)
			if result.failure != "" && combined.failure == "" {
				combined.failure = result.failure
			}
		}
		if len(combined.successes) > 0 {
			combined.success = combined.successes[0]
		}
		if sawResult && allLoginFailed && len(combined.successes) == 0 && len(combined.failures) == 0 {
			allStartsLoginFailed[key] = true
		}
		results[key] = combined
	}
	return results, allStartsLoginFailed, notes, nil
}

// runLinkGroups 并发执行一组起点机器探测任务。
func runLinkGroups(
	ctx context.Context, groups map[string]*linkStartGroup, order []string,
	view RegistrationView, opts LinkRunOptions, announce bool,
) (map[string]map[string]*linkPlanResult, []LinkNote) {
	outcomes := make(map[string]map[string]*linkPlanResult, len(order))
	if len(order) == 0 {
		return outcomes, nil
	}
	if announce {
		opts.progress(ProgressEvent{
			Stage: StageLink, Total: len(order), Completed: 0,
			Message: fmt.Sprintf("开始互通检查：共 %d 台起点机器", len(order)),
		})
	}
	var (
		mutex         sync.Mutex
		notes         []LinkNote
		notedMachines = make(map[string]bool)
		wg            sync.WaitGroup
		completed     int
	)
	queue := make(chan string)
	workers := linkConcurrency
	if workers > len(order) {
		workers = len(order)
	}
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for key := range queue {
				group := groups[key]
				groupResults, groupNotes := runStartGroup(ctx, group, view, opts)
				mutex.Lock()
				startKey := linkStartKey(group.start)
				for planKey, result := range groupResults {
					if outcomes[planKey] == nil {
						outcomes[planKey] = make(map[string]*linkPlanResult)
					}
					outcomes[planKey][startKey] = result
				}
				for _, note := range groupNotes {
					if machineName, ok := uncheckedMachineName(note.Message); ok {
						if notedMachines[machineName] {
							continue
						}
						notedMachines[machineName] = true
					}
					notes = append(notes, note)
				}
				if announce {
					completed++
					opts.progressLocked(ProgressEvent{
						Stage: StageLink, Total: len(order), Completed: completed,
						DeviceName: group.start.DeviceName,
						Message: fmt.Sprintf(
							"正在检查局域网之间能不能直接连（第 %d 台，共 %d 台）：%s",
							completed, len(order), group.start.DeviceName),
					})
				}
				mutex.Unlock()
			}
		}()
	}
	go func() {
		defer close(queue)
		for _, key := range order {
			queue <- key
		}
	}()
	wg.Wait()
	if announce {
		opts.progress(ProgressEvent{
			Stage: StageLink, Total: len(order), Completed: len(order),
			Message: fmt.Sprintf("互通检查完成：共 %d 台起点机器", len(order)),
		})
	}
	return outcomes, notes
}

// linkStartKey 唯一标识一台起点机器。
func linkStartKey(start LinkCheckStart) string {
	return start.DeviceID + "|" + start.ServerID
}

// containsLinkStart 判断候选中是否已有这台起点机器。
func containsLinkStart(starts []LinkCheckStart, wanted LinkCheckStart) bool {
	for _, start := range starts {
		if linkStartKey(start) == linkStartKey(wanted) {
			return true
		}
	}
	return false
}

// uncheckedMachineName 从「起点机器 X 没检查成：原因」提示里取机器名。
func uncheckedMachineName(message string) (string, bool) {
	const prefix = "起点机器 "
	const marker = " 没检查成："
	if !strings.HasPrefix(message, prefix) {
		return "", false
	}
	rest := strings.TrimPrefix(message, prefix)
	index := strings.Index(rest, marker)
	if index <= 0 {
		return "", false
	}
	return rest[:index], true
}

// dedupeLinkNotes 去掉重复提示；同一台机器没检查成的提示只保留一条。
func dedupeLinkNotes(input []LinkNote) []LinkNote {
	out := make([]LinkNote, 0, len(input))
	seen := make(map[string]bool, len(input))
	for _, note := range input {
		key := note.FromNetworkName + "|" + note.ToNetworkName + "|" + note.Message
		if machineName, ok := uncheckedMachineName(note.Message); ok {
			key = "machine|" + machineName
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, note)
	}
	return out
}

// linkStartGroup 是按起点机器归并后的检查任务组。
type linkStartGroup struct {
	start LinkCheckStart
	plans []LinkCheckPlan
}

// linkTargetKey 是「地址:端口」的键。
type linkTargetKey struct {
	address string
	port    int
}

// runStartGroup 在一台起点机器上探测目标，并把结论按计划归档。每个目标局
// 域网先测第一个目标；测通了就不再测这个局域网的其他目标，测不通再测其
// 余目标，最多仍受每个计划 4 个目标限制。
func runStartGroup(
	ctx context.Context, group *linkStartGroup, view RegistrationView, opts LinkRunOptions,
) (map[string]*linkPlanResult, []LinkNote) {
	var notes []LinkNote
	targets := make([]LinkCheckTarget, 0)
	seen := make(map[linkTargetKey]bool)
	for _, plan := range group.plans {
		for _, target := range plan.Targets {
			key := linkTargetKey{address: target.Address, port: target.Port}
			if seen[key] {
				continue
			}
			seen[key] = true
			targets = append(targets, target)
		}
	}
	available := make(map[linkTargetKey]bool, len(targets))
	if len(targets) > MaxLinkProbeItems {
		notes = append(notes, LinkNote{
			Message: fmt.Sprintf(
				"起点机器 %s 最多探测 %d 个地址端口，本次只测前 %d 个。",
				group.start.DeviceName, MaxLinkProbeItems, MaxLinkProbeItems),
		})
		targets = targets[:MaxLinkProbeItems]
	}
	for _, target := range targets {
		available[linkTargetKey{address: target.Address, port: target.Port}] = true
	}
	results := make(map[linkTargetKey]*linkTargetResult, len(targets))
	active := append([]LinkCheckPlan(nil), group.plans...)
	for round := 0; round < 2; round++ {
		if len(active) == 0 {
			break
		}
		batch := make([]LinkCheckTarget, 0, len(active))
		seenBatch := make(map[linkTargetKey]bool)
		for _, plan := range active {
			planTargets := plan.Targets
			if round == 0 {
				planTargets = plan.Targets[:1]
			} else {
				planTargets = plan.Targets[1:]
			}
			if len(planTargets) == 0 {
				continue
			}
			for _, target := range planTargets {
				key := linkTargetKey{address: target.Address, port: target.Port}
				if !available[key] || seenBatch[key] {
					continue
				}
				seenBatch[key] = true
				batch = append(batch, target)
			}
		}
		if len(batch) == 0 {
			continue
		}
		if group.start.Local {
			runLocalLinkTargets(ctx, opts, batch, results)
		} else {
			runRemoteLinkTargets(ctx, group.start, view, opts, batch, results)
		}
		if round == 0 {
			active = plansNeedingRemainingTargets(active, results)
		}
	}
	// 一台起点机器对全部目标都没有结果行、或者命令执行出错时，整台机器
	// 算没检查成；提示只写一条，说明哪台机器和原因。
	attempted := 0
	allUnchecked := true
	reason := ""
	for _, targetResult := range results {
		attempted++
		if !targetResult.unchecked {
			allUnchecked = false
			break
		}
		if reason == "" {
			reason = targetResult.failure
		}
	}
	if attempted > 0 && allUnchecked {
		if reason == "" {
			reason = "服务器未返回结果"
		}
		fromName, toName := "", ""
		if len(group.plans) > 0 {
			fromName = group.plans[0].FromNetworkName
			toName = group.plans[0].ToNetworkName
		}
		notes = append(notes, LinkNote{
			FromNetworkName: fromName, ToNetworkName: toName,
			Message: fmt.Sprintf("起点机器 %s 没检查成：%s", group.start.DeviceName, reason),
		})
	}
	planResults := make(map[string]*linkPlanResult, len(group.plans))
	for _, plan := range group.plans {
		result := &linkPlanResult{}
		hadUnchecked := false
		sawUncheckedResult := false
		anyNonLoginUnchecked := false
		uncheckedReason := ""
		failed := false
		for _, target := range plan.Targets {
			key := linkTargetKey{address: target.Address, port: target.Port}
			targetResult := results[key]
			if targetResult == nil {
				hadUnchecked = true
				if uncheckedReason == "" {
					uncheckedReason = "这个目标超出本次探测数量上限，没有测试"
				}
				continue
			}
			if targetResult.unchecked {
				hadUnchecked = true
				sawUncheckedResult = true
				if !targetResult.loginFailure {
					anyNonLoginUnchecked = true
				}
				if uncheckedReason == "" {
					uncheckedReason = targetResult.failure
				}
				continue
			}
			if targetResult.ok {
				result.successes = append(result.successes, &linkEvidence{
					startDeviceID: group.start.DeviceID, startName: group.start.DeviceName,
					targetDeviceID: target.DeviceID, targetName: target.DeviceName,
					duration: targetResult.duration,
				})
				break
			}
			if !failed {
				result.failures = append(result.failures, group.start.DeviceName)
				failed = true
			}
			if result.failure == "" {
				result.failure = targetResult.failure
			}
		}
		if len(result.successes) > 0 {
			result.success = result.successes[0]
			// 这台起点机器已经连上其中一个目标；前面失败的目标不算
			//「这台机器连不上」。
			result.failures = nil
		} else if len(result.failures) == 0 && hadUnchecked {
			result.unchecked = true
			result.uncheckedStarts = []string{group.start.DeviceName}
			result.uncheckedReason = uncheckedReason
			if result.uncheckedReason == "" {
				result.uncheckedReason = "服务器未返回结果"
			}
			result.loginFailure = sawUncheckedResult && !anyNonLoginUnchecked
		}
		planResults[planKey(plan)] = result
	}
	return planResults, notes
}

// plansNeedingRemainingTargets 返回第一轮没有测通且还有其他目标可测的计
// 划。
func plansNeedingRemainingTargets(plans []LinkCheckPlan, results map[linkTargetKey]*linkTargetResult) []LinkCheckPlan {
	out := make([]LinkCheckPlan, 0, len(plans))
	for _, plan := range plans {
		if len(plan.Targets) < 2 {
			continue
		}
		first := plan.Targets[0]
		result := results[linkTargetKey{address: first.Address, port: first.Port}]
		if result == nil || result.ok || result.unchecked {
			continue
		}
		out = append(out, plan)
	}
	return out
}

// runLocalLinkTargets 在本机依次直接测试一批地址端口。
func runLocalLinkTargets(ctx context.Context, opts LinkRunOptions, targets []LinkCheckTarget, results map[linkTargetKey]*linkTargetResult) {
	for _, target := range targets {
		key := linkTargetKey{address: target.Address, port: target.Port}
		results[key] = runLocalLinkTarget(ctx, opts, target)
	}
}

// runLocalLinkTarget 在本机直接测试一个地址端口。
func runLocalLinkTarget(ctx context.Context, opts LinkRunOptions, target LinkCheckTarget) *linkTargetResult {
	localProbe := opts.LocalProbe
	if localProbe == nil {
		localProbe = realLocalLinkProbe
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultLinkTimeout
	}
	duration, err := localProbe(ctx, target.Address, target.Port, timeout)
	if err == nil {
		return &linkTargetResult{ok: true, duration: duration}
	}
	return &linkTargetResult{
		duration: duration,
		failure:  fmt.Sprintf("本机连 %s:%d 失败：%v", target.Address, target.Port, err),
	}
}

// runRemoteLinkTargets 在一台起点服务器上一次登录并行探测一批目标。
func runRemoteLinkTargets(
	ctx context.Context, start LinkCheckStart, view RegistrationView, opts LinkRunOptions,
	targets []LinkCheckTarget, results map[linkTargetKey]*linkTargetResult,
) {
	var server *models.Server
	for _, candidate := range view.Servers {
		if candidate.ID == start.ServerID {
			server = candidate
			break
		}
	}
	if server == nil {
		for _, target := range targets {
			results[linkTargetKey{address: target.Address, port: target.Port}] = &linkTargetResult{
				failure: "找不到起点服务器条目，无法登录", unchecked: true, loginFailure: true,
			}
		}
		return
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultLinkTimeout
	}
	items := make([]probe.ShellCommandItem, 0, len(targets))
	for _, target := range targets {
		items = append(items, probe.ShellCommandItem{
			Address: target.Address, Port: target.Port, Timeout: timeout,
		})
	}
	command, err := probe.BuildShellProbeCommand(start.Shell, items)
	if err != nil {
		for _, target := range targets {
			results[linkTargetKey{address: target.Address, port: target.Port}] = &linkTargetResult{
				failure: "生成固定探测命令失败：" + err.Error(), unchecked: true,
			}
		}
		return
	}
	remoteProbe := opts.RemoteProbe
	if remoteProbe == nil {
		if opts.Store == nil {
			for _, target := range targets {
				results[linkTargetKey{address: target.Address, port: target.Port}] = &linkTargetResult{
					failure:   "互通检查没有绑定存储，无法登录起点服务器",
					unchecked: true, loginFailure: true,
				}
			}
			return
		}
		remoteProbe = opts.defaultRemoteProbe
	}
	output, err := remoteProbe(ctx, server, start.Shell, command)
	if err != nil {
		for _, target := range targets {
			results[linkTargetKey{address: target.Address, port: target.Port}] = &linkTargetResult{
				// 命令执行出错时目标没有真正测过，不算连不上。
				failure: err.Error(), unchecked: true, loginFailure: true,
			}
		}
		return
	}
	parsed := probe.ParseShellProbeOutput(output, len(items))
	for index, target := range targets {
		key := linkTargetKey{address: target.Address, port: target.Port}
		result := parsed[index]
		if result.OK {
			results[key] = &linkTargetResult{ok: true, duration: result.Duration}
			continue
		}
		if result.Category == models.ProbeErrorNoResult {
			// 输出里缺少这个地址的结果行，说明没有测到结论，不是连不上。
			results[key] = &linkTargetResult{
				failure: "服务器未返回结果", unchecked: true, noResult: true,
			}
			continue
		}
		results[key] = &linkTargetResult{
			failure: fmt.Sprintf(
				"从 %s 连 %s:%d 失败：%s",
				server.Name, target.Address, target.Port, probeErrorText(result.Category)),
		}
	}
}

// probeErrorText 把探测错误分类换成中文短句。
func probeErrorText(category models.ProbeErrorCategory) string {
	label := models.ProbeErrorCategoryLabel(category)
	if label == "" {
		return "未知原因"
	}
	return label
}

// realLocalLinkProbe 是生产环境的本机建连测试实现。
func realLocalLinkProbe(ctx context.Context, address string, port int, timeout time.Duration) (time.Duration, error) {
	startedAt := time.Now()
	dialer := net.Dialer{Timeout: timeout}
	connection, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(address, strconv.Itoa(port)))
	if err != nil {
		return time.Since(startedAt), err
	}
	if closeErr := connection.Close(); closeErr != nil {
		return time.Since(startedAt), closeErr
	}
	return time.Since(startedAt), nil
}

// defaultRemoteProbe 是生产环境的远端探测实现：按服务器条目解析凭据、
// 经统一拨号入口连接、执行固定批量探测命令。
func (o LinkRunOptions) defaultRemoteProbe(
	ctx context.Context, server *models.Server, shell models.ShellType, command string,
) (string, error) {
	auth, err := vault.AuthForServer(o.Store, server)
	if err != nil {
		return "", fmt.Errorf("没有可用的登录信息：%w", err)
	}
	dialSource := dialplan.NewStoreSource(o.Store, o.Instance)
	client, _, err := sshbroker.ConnectServerEntry(ctx, sshbroker.ServerDialRequest{
		Server: server, Auth: auth, HostKeys: o.Store,
		SuccessCache: dialSource, Topology: dialSource,
	})
	if err != nil {
		return "", fmt.Errorf("连接失败：%w", err)
	}
	defer client.Close()
	deadline, hasDeadline := ctx.Deadline()
	if !hasDeadline {
		deadline = time.Now().Add(30 * time.Second)
	}
	execResult, err := client.Exec(ctx, command, time.Until(deadline), 64*1024)
	if execResult.TimedOut {
		return execResult.Stdout, fmt.Errorf("探测命令执行超时")
	}
	if err != nil {
		return execResult.Stdout, fmt.Errorf("执行探测命令失败：%w", err)
	}
	return execResult.Stdout, nil
}

// progress 与 progressLocked 发送互通检查的进度回调。
func (o LinkRunOptions) progress(event ProgressEvent) {
	if o.Progress == nil {
		return
	}
	if event.At.IsZero() {
		event.At = time.Now()
	}
	o.Progress(event)
}

func (o LinkRunOptions) progressLocked(event ProgressEvent) {
	o.progress(event)
}
