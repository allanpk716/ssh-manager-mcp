package webui

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

// TopologyRegistrationIssueView 是一条登记问题的只读数据，字段与领域
// 层的登记检查问题一一对应；webui 不直接依赖检查实现，避免引入环。
type TopologyRegistrationIssueView struct {
	Code         string
	Title        string
	Action       string
	DeviceID     string
	DeviceName   string
	NetworkID    string
	NetworkName  string
	Address      string
	SuggestionID string
}

// TopologyIssueSource 计算登记问题。适配层把只读数据交给领域层的登记
// 检查；三种角色都提供。
type TopologyIssueSource interface {
	TopologyRegistrationIssues(data *TopologyData) ([]TopologyRegistrationIssueView, error)
}

// TopologyRouteLine 是「两台机器怎么连」结果里的一条线路。
type TopologyRouteLine struct {
	// TypeLabel 是线路类型的人话名称：局域网、互通的局域网或虚拟局域
	// 网；服务器条目的登录地址写「登录地址」。
	TypeLabel string
	// NetworkName 是线路经过的网络登记名；登录地址没有网络名，为空。
	NetworkName string
	// IsLoginAddress 表示这条线路是服务器条目的登录地址，不属于登记网络。
	IsLoginAddress bool
	// Address 是这条线路上实际测试的地址。
	Address string
	// BarClass 是耗时横条的宽度档位样式类；不通的线路为空。
	BarClass string
	// DurationText 是中位数耗时或「连不上」。
	DurationText string
	// OK 表示这条线路建连成功。
	OK bool
	// Reason 是不通原因；通了为空。
	Reason string
	// Recommended 表示按实测排序这条线路排第一。
	Recommended bool
}

// TopologyRouteResult 是一次两台机器实测或历史实测的展示结果。
type TopologyRouteResult struct {
	FromLabel string
	ToLabel   string
	// Verdict 是结论一句话，例如「能直接连。走局域网最快，1.2 毫秒。」。
	Verdict string
	// VerdictKind 是结论代号：direct（物理或互通线路通了）、
	// virtual-only（只有虚拟局域网通了）、none（不能直接连）。
	VerdictKind string
	// Reason 是原因与下一步说明。
	Reason string
	// Footnote 写明比较口径与测量时间。
	Footnote string
	// MeasuredAtText 是实测时间的页面文字。
	MeasuredAtText string
	JustMeasured   bool
	Lines          []TopologyRouteLine
}

// TopologyNoLineConclusion 返回登记里没有已知线路时的结论句与下一步办
// 法。起点和终点都写设备名字；页面在该按了「测一下」却拿不到任何结果
// 时也使用同一段兜底文字。
func TopologyNoLineConclusion(fromLabel, toLabel string) (string, string) {
	return fmt.Sprintf("登记里没有能从「%s」直接连到「%s」的线路。", fromLabel, toLabel),
		"如果它们其实能连，点「自动整理」重新检查；如果不在一个地方，给两边装上同一个虚拟局域网软件（例如 Tailscale 或 NetBird）。"
}

// TopologyRouteNoLineResult 是上述兜底结论的完整结果，供实测后没有拿到
// 任何结果的页面使用。
func TopologyRouteNoLineResult(fromLabel, toLabel string) *TopologyRouteResult {
	verdict, reason := TopologyNoLineConclusion(fromLabel, toLabel)
	return &TopologyRouteResult{
		FromLabel: fromLabel, ToLabel: toLabel,
		Verdict: verdict, VerdictKind: "none", Reason: reason,
	}
}

// TopologyRouteMeasurer 在机器地图上实测两台机器怎么连，并读取历史实测。
// measure 为真时跑三轮实测并按每条线路取中位数；为假时只读本机已有的
// 实测结果，没有历史时返回 nil。
type TopologyRouteMeasurer interface {
	MeasureRoute(instance, from, to string, measure bool) (*TopologyRouteResult, error)
}

// machineMapTagView 是机器行上的一个标签。
type machineMapTagView struct {
	Text string
	Kind string // self、virtual、share、client
}

// machineMapMachineView 是机器行：名字链接、标签与右侧地址。
type machineMapMachineView struct {
	Name    string
	HRef    string
	Tags    []machineMapTagView
	Address string
	// LoginAddresses 是这台机器全部服务器条目的登录地址，用于判断
	// 「没登记局域网」分组是否真的只有公网登录地址。
	LoginAddresses []string
}

// machineMapLANView 是地点卡片里的一个局域网分块。
type machineMapLANView struct {
	Title      string
	Subtitle   string
	NoPhysical bool
	Machines   []machineMapMachineView
	Reach      []string
	ReachNone  bool
}

// machineMapSiteView 是按地点看的一张地点卡片。
type machineMapSiteView struct {
	Title        string
	UnknownSite  bool
	MachineCount int
	LANs         []machineMapLANView
}

// machineMapVirtualNetworkView 是虚拟局域网区块。
type machineMapVirtualNetworkView struct {
	Name         string
	NetworkRange string
	Machines     []machineMapMachineView
}

// machineMapIssueView 是一条登记问题的展示行。
type machineMapIssueView struct {
	ID       string
	Title    string
	Action   string
	CanFix   bool
	EditHref string
}

// machineMapEndpointView 是「从/到」下拉里的一个选项。
type machineMapEndpointView struct {
	Value string
	Label string
}

// machineMapRouteView 是两台机器怎么连区块的表单与结果。
type machineMapRouteView struct {
	FromOptions    []machineMapEndpointView
	ToOptions      []machineMapEndpointView
	From           string
	To             string
	FixedFromLabel string
	Result         *TopologyRouteResult
	Error          string
}

// machineMapView 是机器地图页面的全部展示数据。
type machineMapView struct {
	// NoNetworks 表示一个网络都没有；NoServers 表示一台服务器条目都
	// 没有。两者决定空状态引导。
	NoNetworks bool
	NoServers  bool
	// CanOrganize 表示当前角色可以发起自动整理；ReadOnly 表示客户端
	// 实例的只读页面。
	CanOrganize bool
	ReadOnly    bool
	// PendingSuggestions 表示上一次自动整理的建议还没处理。
	PendingSuggestions bool
	// CanMeasure 表示可以实测两台机器怎么连。
	CanMeasure bool
	Notice     string
	FormError  string
	IssueCount int
	Issues     []machineMapIssueView
	// MoreIssues 是第 4 条起的登记问题；页面折叠显示。
	MoreIssues []machineMapIssueView
	// DismissedIssues 是不再提示的登记问题；底部折叠处可恢复。
	DismissedIssues []machineMapIssueView
	Route           machineMapRouteView
	Sites           []machineMapSiteView
	VirtualNetworks []machineMapVirtualNetworkView
	// SingleNetwork 表示全部只有一个网络；此时局域网块不显示「还没
	// 发现能直接连到别的局域网」。
	SingleNetwork bool
}

// handleMachineMapPage 渲染机器地图页面。页面全部由服务端组装；脚本只
// 负责建议勾选联动这类小增强。
func (h *handler) handleMachineMapPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != topologyPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "机器地图页只接受 GET 请求。")
		return
	}
	query := r.URL.Query()
	notice := h.machineMapNotice(query)
	view, err := h.buildMachineMapView(r, notice, "", query.Get("from"), query.Get("to"),
		query.Get("measured") == "1")
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取机器地图失败", "读取机器地图失败，请稍后重试。")
		return
	}
	h.renderPage(w, r, http.StatusOK, "machine-map.tmpl", pageData{
		Title: "机器地图", MachineMap: view, MachineMapPage: true,
	})
}

// handleMachineMapMeasure 处理「测一下」：同步实测两台机器后回到地图页
// 显示结果；表单不依赖脚本也能提交。
func (h *handler) handleMachineMapMeasure(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "测一下只接受 POST 请求。")
		return
	}
	from := strings.TrimSpace(r.PostFormValue("from"))
	to := strings.TrimSpace(r.PostFormValue("to"))
	if from == "" || to == "" {
		h.renderMachineMapFormError(w, r, from, to, "请先选择要测的两台机器。")
		return
	}
	result, err := h.cfg.TopologyRouteMeasure.MeasureRoute(h.requestClientInstance(r), from, to, true)
	if err != nil {
		h.renderMachineMapFormError(w, r, from, to, err.Error())
		return
	}
	_ = result
	target := url.Values{"from": {from}, "to": {to}, "measured": {"1"}}
	http.Redirect(w, r, topologyPath+"?"+target.Encode(), http.StatusSeeOther)
}

// renderMachineMapFormError 带着表单值与错误提示重渲染机器地图。
func (h *handler) renderMachineMapFormError(
	w http.ResponseWriter, r *http.Request, from, to, message string,
) {
	view, err := h.buildMachineMapView(r, "", message, from, to, false)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取机器地图失败", "读取机器地图失败，请稍后重试。")
		return
	}
	h.renderPage(w, r, http.StatusBadRequest, "machine-map.tmpl", pageData{
		Title: "机器地图", MachineMap: view, MachineMapPage: true,
	})
}

// machineMapNotice 把跳转参数换算成顶部提示。
func (h *handler) machineMapNotice(query url.Values) string {
	switch query.Get("notice") {
	case "applied":
		text := "已登记选中的建议。"
		count := strings.TrimSpace(query.Get("count"))
		if count != "" {
			text = "已登记 " + count + " 条。"
		}
		skippedText := strings.TrimSpace(query.Get("skipped"))
		skipped := 0
		if skippedText != "" {
			skipped, _ = strconv.Atoi(skippedText)
		}
		if skipped > 0 {
			text = strings.TrimSuffix(text, "。") + "，"
			titles := make([]string, 0, 3)
			for _, title := range query["skipped_title"] {
				if title = strings.TrimSpace(title); title != "" {
					titles = append(titles, title)
				}
				if len(titles) == 3 {
					break
				}
			}
			if skipped == 1 && len(titles) == 1 {
				text += "另外 1 条不用改：" + titles[0] + "（已经是这样了）。"
			} else if len(titles) > 0 {
				text += fmt.Sprintf("另外 %d 条不用改：%s", skipped, strings.Join(titles, "、"))
				if skipped > 3 {
					text += fmt.Sprintf(" 等 %d 条", skipped)
				}
				text += "（已经是这样了）。"
			} else {
				text += fmt.Sprintf("另外 %d 条不用改（已经是这样了）。", skipped)
			}
		}
		if skipped := strings.TrimSpace(query.Get("skipped_links")); skipped != "" && skipped != "0" {
			text += "已跳过 " + skipped + " 条依赖未勾选新建局域网的互通建议。"
		}
		if localErr := strings.TrimSpace(query.Get("local_error")); localErr != "" {
			text += "设备已加入，但没能记住" + h.localDeviceLabel() + "是哪台设备：" + localErr
		}
		if loginNotices := query["login_address"]; len(loginNotices) > 0 {
			cleaned := make([]string, 0, len(loginNotices))
			for _, notice := range loginNotices {
				if notice = strings.TrimSpace(notice); notice != "" {
					cleaned = append(cleaned, notice)
				}
			}
			if len(cleaned) > 0 {
				if !strings.HasSuffix(text, "。") {
					text += "。"
				}
				text += strings.Join(cleaned, "；") + "。"
			}
		}
		return text
	case "issue-fixed":
		return "已修正这条登记。"
	case "issue-dismissed":
		return "这条问题不再提示。"
	case "issue-restored":
		return "已恢复这条问题的提示。"
	default:
		return ""
	}
}

// buildMachineMapView 读取一次机器地图数据并组装页面视图。
func (h *handler) buildMachineMapView(
	r *http.Request, notice, formError, from, to string, justMeasured bool,
) (*machineMapView, error) {
	data, err := h.cfg.Topology.Topology(h.requestClientInstance(r), "")
	if err != nil {
		return nil, err
	}
	view := &machineMapView{
		NoNetworks:    len(data.Networks) == 0,
		CanOrganize:   h.cfg.TopologyOrganizer != nil && h.cfg.Role != RoleClient,
		ReadOnly:      h.cfg.Role == RoleClient,
		CanMeasure:    h.cfg.TopologyRouteMeasure != nil,
		Notice:        notice,
		FormError:     formError,
		SingleNetwork: len(data.Networks) == 1,
	}
	serverCount := 0
	for _, device := range data.Devices {
		serverCount += len(device.Servers)
	}
	view.NoServers = serverCount == 0

	issues, dismissed, err := h.machineMapIssues(r, data)
	if err != nil {
		return nil, err
	}
	if len(issues) > machineMapVisibleIssues {
		view.Issues = issues[:machineMapVisibleIssues]
		view.MoreIssues = issues[machineMapVisibleIssues:]
	} else {
		view.Issues = issues
	}
	view.DismissedIssues = dismissed
	view.IssueCount = len(issues)

	if h.cfg.TopologyOrganizer != nil {
		pending, pendingErr := h.cfg.TopologyOrganizer.TopologyOrganizePending()
		if pendingErr != nil {
			h.logError(r, "读取自动整理待处理状态", pendingErr)
		}
		view.PendingSuggestions = pendingErr == nil && pending
	}
	view.Route = h.machineMapRouteView(r, data, from, to, justMeasured)
	view.Sites, view.VirtualNetworks = groupMachineMap(data)
	return view, nil
}

// machineMapVisibleIssues 是登记问题直接显示的条数，其余折叠。
const machineMapVisibleIssues = 3

// machineMapRouteView 组装「两台机器怎么连」的表单与历史实测结果。客户
// 端实例固定以本机为起点。
func (h *handler) machineMapRouteView(
	r *http.Request, data *TopologyData, from, to string, justMeasured bool,
) machineMapRouteView {
	view := machineMapRouteView{
		From:           from,
		To:             to,
		FixedFromLabel: localEndpointLabel(data),
	}
	if h.cfg.Role == RoleClient {
		view.From = TopologyProbeOriginSelf
	}
	originDeviceID := ""
	originDeviceName := ""
	if data.LocalDevice.Known {
		originDeviceID = data.LocalDevice.DeviceID
		originDeviceName = data.LocalDevice.DeviceName
	}
	view.FromOptions = append(view.FromOptions, machineMapEndpointView{
		Value: TopologyProbeOriginSelf, Label: localEndpointLabel(data),
	})
	if h.caps.CanChooseProbeServerOrigin {
		for _, device := range data.Devices {
			for _, server := range device.Servers {
				if !server.HasCredential {
					continue
				}
				view.FromOptions = append(view.FromOptions, machineMapEndpointView{
					Value: server.ID,
					Label: server.Name,
				})
				if view.From == server.ID {
					originDeviceID = device.ID
					originDeviceName = device.Name
				}
			}
		}
	}
	if view.From == "" {
		view.From = TopologyProbeOriginSelf
	}
	if view.From == TopologyProbeOriginSelf && originDeviceName == "" {
		originDeviceName = "本机"
	}
	for _, device := range data.Devices {
		if device.ID == originDeviceID {
			continue
		}
		view.ToOptions = append(view.ToOptions, machineMapEndpointView{
			Value: device.Name, Label: device.Name,
		})
	}
	if to != "" && h.cfg.TopologyRouteMeasure != nil {
		result, err := h.cfg.TopologyRouteMeasure.MeasureRoute(
			h.requestClientInstance(r), view.From, to, false)
		if err != nil {
			view.Error = err.Error()
		} else if result != nil {
			result.JustMeasured = justMeasured
			view.Result = result
		} else if justMeasured {
			// 使用者按了「测一下」后回到页面；任何未预料的空结果都要给出
			// 兜底结论，不能让结果区什么都不显示。
			result = TopologyRouteNoLineResult(originDeviceName, to)
			result.JustMeasured = true
			view.Result = result
		}
	}
	return view
}

// localEndpointLabel 返回「从」下拉里本机选项的文字。
func localEndpointLabel(data *TopologyData) string {
	if data.LocalDevice.Known && data.LocalDevice.DeviceName != "" {
		return data.LocalDevice.DeviceName + "（本机）"
	}
	return "本机"
}

// localDeviceLabel 返回界面上这台电脑的称呼：中心机叫「这台中心机」。
func (h *handler) localDeviceLabel() string {
	if h.cfg.Role == RoleServer {
		return "这台中心机"
	}
	return "这台电脑"
}

// groupMachineMap 把机器地图数据按地点与局域网分组。
func groupMachineMap(data *TopologyData) ([]machineMapSiteView, []machineMapVirtualNetworkView) {
	networkByID := make(map[string]TopologyNetwork, len(data.Networks))
	for _, network := range data.Networks {
		networkByID[network.ID] = network
	}
	membershipsByDevice := make(map[string][]TopologyMembership)
	for _, membership := range data.Memberships {
		membershipsByDevice[membership.DeviceID] = append(membershipsByDevice[membership.DeviceID], membership)
	}
	deviceByID := make(map[string]TopologyDevice, len(data.Devices))
	for _, device := range data.Devices {
		deviceByID[device.ID] = device
	}

	// 每台机器先解析它属于哪张地点卡片：优先机器登记的地点；没有地点
	// 时取它所在某个登记了地点的物理局域网；都没有时进「还没登记地
	// 点」卡片。
	siteOfDevice := make(map[string]string, len(data.Devices))
	for _, device := range data.Devices {
		if device.SiteID != "" {
			siteOfDevice[device.ID] = device.SiteID
			continue
		}
		for _, membership := range membershipsByDevice[device.ID] {
			network := networkByID[membership.NetworkID]
			if network.Type == networkTypePhysical && network.SiteID != "" {
				siteOfDevice[device.ID] = network.SiteID
				break
			}
		}
	}

	// 地点卡片按完整路径排序；「还没登记地点」排在最后。
	type siteKey struct {
		id    string
		title string
	}
	siteKeys := make([]siteKey, 0, len(data.Sites)+1)
	seenSites := make(map[string]bool, len(data.Sites))
	for _, site := range data.Sites {
		siteKeys = append(siteKeys, siteKey{id: site.ID, title: site.LocationPath})
		seenSites[site.ID] = true
	}
	sort.Slice(siteKeys, func(i, j int) bool { return siteKeys[i].title < siteKeys[j].title })

	type lanBlock struct {
		network  TopologyNetwork
		none     bool
		machines []machineMapMachineView
	}
	type siteAccumulator struct {
		key      siteKey
		lans     map[string]*lanBlock
		machines map[string]bool
	}
	accumulators := make([]*siteAccumulator, 0, len(siteKeys)+1)
	bySiteID := make(map[string]*siteAccumulator, len(siteKeys)+1)
	accumulatorFor := func(siteID string) *siteAccumulator {
		if existing, ok := bySiteID[siteID]; ok {
			return existing
		}
		key := siteKey{id: siteID}
		if siteID == "" {
			key.title = "还没登记地点"
		} else if site := siteByID(data, siteID); site != nil {
			key.title = site.LocationPath
		}
		accumulator := &siteAccumulator{key: key, lans: map[string]*lanBlock{}, machines: map[string]bool{}}
		accumulators = append(accumulators, accumulator)
		bySiteID[siteID] = accumulator
		return accumulator
	}
	for _, key := range siteKeys {
		if siteHasContent(key.id, siteOfDevice, membershipsByDevice, networkByID) {
			accumulatorFor(key.id)
		}
	}
	// 先给每个地点补上覆盖它的物理局域网块；没有机器的局域网也显示成
	// 空块，符合「没有机器也没有局域网的地点才不显示」。机器登记在别处
	// 的局域网已经在那些机器的地点卡片里出现，这里不再重复建空块。
	memberCountByNetwork := make(map[string]int, len(data.Memberships))
	for _, membership := range data.Memberships {
		memberCountByNetwork[membership.NetworkID]++
	}
	for _, key := range siteKeys {
		accumulator := bySiteID[key.id]
		if accumulator == nil {
			continue
		}
		for _, network := range data.Networks {
			if network.Type != networkTypePhysical || network.SiteID != key.id {
				continue
			}
			if memberCountByNetwork[network.ID] > 0 {
				continue
			}
			if accumulator.lans[network.ID] == nil {
				accumulator.lans[network.ID] = &lanBlock{network: network}
			}
		}
	}

	devices := append([]TopologyDevice(nil), data.Devices...)
	sort.Slice(devices, func(i, j int) bool { return devices[i].Name < devices[j].Name })
	for _, device := range devices {
		accumulator := accumulatorFor(siteOfDevice[device.ID])
		accumulator.machines[device.ID] = true
		var physicalNetworks []TopologyNetwork
		for _, membership := range membershipsByDevice[device.ID] {
			network := networkByID[membership.NetworkID]
			if network.Type == networkTypeVirtual {
				continue
			}
			physicalNetworks = append(physicalNetworks, network)
		}
		sort.Slice(physicalNetworks, func(i, j int) bool { return physicalNetworks[i].Name < physicalNetworks[j].Name })
		if len(physicalNetworks) == 0 {
			block := accumulator.lans[""]
			if block == nil {
				block = &lanBlock{none: true}
				accumulator.lans[""] = block
			}
			block.machines = append(block.machines, machineRow(device, membershipsByDevice[device.ID], networkByID, data.LocalDevice))
			continue
		}
		for _, network := range physicalNetworks {
			block := accumulator.lans[network.ID]
			if block == nil {
				block = &lanBlock{network: network}
				accumulator.lans[network.ID] = block
			}
			for _, membership := range membershipsByDevice[device.ID] {
				if membership.NetworkID == network.ID {
					row := machineRow(device, membershipsByDevice[device.ID], networkByID, data.LocalDevice)
					row.Address = membership.Address
					block.machines = append(block.machines, row)
					break
				}
			}
		}
	}

	sites := make([]machineMapSiteView, 0, len(accumulators))
	for _, accumulator := range accumulators {
		if len(accumulator.machines) == 0 && len(accumulator.lans) == 0 {
			continue
		}
		site := machineMapSiteView{
			Title:        accumulator.key.title,
			UnknownSite:  accumulator.key.id == "",
			MachineCount: len(accumulator.machines),
		}
		blocks := make([]*lanBlock, 0, len(accumulator.lans))
		for _, block := range accumulator.lans {
			blocks = append(blocks, block)
		}
		sort.Slice(blocks, func(i, j int) bool {
			if blocks[i].none != blocks[j].none {
				return blocks[j].none
			}
			return blocks[i].network.Name < blocks[j].network.Name
		})
		for _, block := range blocks {
			lan := machineMapLANView{
				NoPhysical: block.none,
				Machines:   block.machines,
			}
			if block.none {
				lan.Title = "没登记局域网"
				if blockOnlyPublicAddresses(block.machines) {
					lan.Subtitle = "只有公网地址"
				}
			} else {
				lan.Title = block.network.Name
				if block.network.NetworkRange != "" {
					lan.Subtitle = block.network.NetworkRange + " · " +
						fmt.Sprintf("%d 台", len(block.machines))
				} else {
					lan.Subtitle = fmt.Sprintf("%d 台", len(block.machines))
				}
				if !viewSingleNetwork(data) {
					lan.Reach = networkReachNames(data, block.network.ID)
					lan.ReachNone = len(lan.Reach) == 0
				}
			}
			site.LANs = append(site.LANs, lan)
		}
		sites = append(sites, site)
	}

	virtual := make([]machineMapVirtualNetworkView, 0)
	for _, network := range data.Networks {
		if network.Type != networkTypeVirtual {
			continue
		}
		var machines []machineMapMachineView
		for _, device := range devices {
			for _, membership := range membershipsByDevice[device.ID] {
				if membership.NetworkID != network.ID {
					continue
				}
				row := machineRow(device, membershipsByDevice[device.ID], networkByID, data.LocalDevice)
				row.Address = membership.Address
				machines = append(machines, row)
				break
			}
		}
		if len(machines) == 0 {
			continue
		}
		virtual = append(virtual, machineMapVirtualNetworkView{
			Name: network.Name, NetworkRange: network.NetworkRange, Machines: machines,
		})
	}
	return sites, virtual
}

func viewSingleNetwork(data *TopologyData) bool {
	return len(data.Networks) <= 1
}

func siteByID(data *TopologyData, siteID string) *TopologySite {
	for index := range data.Sites {
		if data.Sites[index].ID == siteID {
			return &data.Sites[index]
		}
	}
	return nil
}

// siteHasContent 判断一个地点是否有机器或物理局域网；没有的地点不显示。
func siteHasContent(
	siteID string, siteOfDevice map[string]string,
	membershipsByDevice map[string][]TopologyMembership, networkByID map[string]TopologyNetwork,
) bool {
	for _, site := range siteOfDevice {
		if site == siteID {
			return true
		}
	}
	for _, memberships := range membershipsByDevice {
		for _, membership := range memberships {
			network := networkByID[membership.NetworkID]
			if network.Type == networkTypePhysical && network.SiteID == siteID {
				return true
			}
		}
	}
	return false
}

// blockOnlyPublicAddresses 判断「没登记局域网」块里的机器是不是全部只有
// 公网登录地址；只要有一台没有地址或地址是局域网/虚拟局域网地址，就留
// 空，避免误报「只有公网地址」。
func blockOnlyPublicAddresses(machines []machineMapMachineView) bool {
	if len(machines) == 0 {
		return false
	}
	for _, machine := range machines {
		if len(machine.LoginAddresses) == 0 {
			return false
		}
		for _, address := range machine.LoginAddresses {
			if !isPublicUnicastString(address) {
				return false
			}
		}
	}
	return true
}

func isPublicUnicastString(address string) bool {
	ip, err := netip.ParseAddr(strings.TrimSpace(address))
	if err != nil || !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	if ip.Is4() {
		for _, prefix := range []netip.Prefix{
			netip.MustParsePrefix("100.64.0.0/10"),
		} {
			if prefix.Contains(ip) {
				return false
			}
		}
	}
	return true
}

// networkReachNames 返回一个网络登记了能直接连到的网络名。
func networkReachNames(data *TopologyData, networkID string) []string {
	var names []string
	for _, link := range data.Links {
		if link.FromNetworkID != networkID {
			continue
		}
		for _, network := range data.Networks {
			if network.ID == link.ToNetworkID {
				names = append(names, network.Name)
				break
			}
		}
	}
	sort.Strings(names)
	return names
}

// machineRow 生成一台机器的展示行；地址按调用场景覆盖。
func machineRow(
	device TopologyDevice, memberships []TopologyMembership,
	networkByID map[string]TopologyNetwork, local TopologyLocalDevice,
) machineMapMachineView {
	row := machineMapMachineView{Name: device.Name}
	for _, server := range device.Servers {
		if host := strings.TrimSpace(server.Host); host != "" {
			row.LoginAddresses = append(row.LoginAddresses, host)
		}
	}
	for _, server := range device.Servers {
		row.HRef = "/ui/servers/" + server.ID
		if server.Host != "" {
			row.Address = server.Host
		}
		break
	}
	if row.HRef == "" {
		row.HRef = locationsNetworksPath
	}
	if row.Address == "" {
		for _, membership := range memberships {
			if membership.Address != "" {
				row.Address = membership.Address
				break
			}
		}
	}
	if local.Known && local.DeviceID == device.ID {
		row.Tags = append(row.Tags, machineMapTagView{Text: "本机", Kind: "self"})
	}
	for _, membership := range memberships {
		network := networkByID[membership.NetworkID]
		if network.Type == networkTypeVirtual && network.Name != "" {
			row.Tags = append(row.Tags, machineMapTagView{Text: network.Name, Kind: "virtual"})
		}
	}
	if device.Kind == "client" {
		row.Tags = append(row.Tags, machineMapTagView{Text: "电脑", Kind: "client"})
	}
	if len(device.SharedStorages) > 0 {
		row.Tags = append(row.Tags, machineMapTagView{Text: "提供共享", Kind: "share"})
	}
	return row
}

// machineMapIssues 计算登记问题并按「不再提示」过滤。
func (h *handler) machineMapIssues(
	r *http.Request, data *TopologyData,
) (issues []machineMapIssueView, dismissed []machineMapIssueView, err error) {
	var registrationIssues []TopologyRegistrationIssueView
	if h.cfg.TopologyIssues != nil {
		registrationIssues, err = h.cfg.TopologyIssues.TopologyRegistrationIssues(data)
		if err != nil {
			return nil, nil, err
		}
	}
	dismissedIDs := map[string]bool{}
	if h.cfg.TopologyOrganizer != nil {
		ids, dismissErr := h.cfg.TopologyOrganizer.TopologyDismissedIssueIDs()
		if dismissErr != nil {
			return nil, nil, dismissErr
		}
		for _, id := range ids {
			dismissedIDs[id] = true
		}
	}
	for _, issue := range registrationIssues {
		view := machineMapIssueView{
			ID: registrationIssueID(issue), Title: issue.Title, Action: issue.Action,
			CanFix:   issue.SuggestionID != "" && h.cfg.TopologyOrganizer != nil,
			EditHref: issueEditHref(issue, data),
		}
		if dismissedIDs[view.ID] {
			dismissed = append(dismissed, view)
			continue
		}
		issues = append(issues, view)
	}
	return issues, dismissed, nil
}

// registrationIssueID 生成登记问题的稳定标识。标识包含机器名、网络名与
// 地址，登记内容变化后标识随之变化，问题会重新提示。
func registrationIssueID(issue TopologyRegistrationIssueView) string {
	return strings.Join([]string{
		string(issue.Code), issue.DeviceID, issue.DeviceName,
		issue.NetworkID, issue.NetworkName, issue.Address,
	}, "|")
}

// issueEditHref 给不能一键修正的问题一个「去修改」入口。
func issueEditHref(issue TopologyRegistrationIssueView, data *TopologyData) string {
	for _, device := range data.Devices {
		if device.ID != issue.DeviceID {
			continue
		}
		for _, server := range device.Servers {
			return "/ui/servers/" + server.ID + "?edit=address"
		}
	}
	if issue.NetworkName != "" {
		return "/ui/more/networks/edit?name=" + url.QueryEscape(issue.NetworkName)
	}
	return locationsNetworksPath
}

// handleMachineMapIssueFix 一键修正一条登记问题：只应用这一条建议。
func (h *handler) handleMachineMapIssueFix(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "一键修正只接受 POST 请求。")
		return
	}
	issueID := strings.TrimSpace(r.PostFormValue("issue"))
	if issueID == "" {
		h.renderError(w, r, http.StatusBadRequest, "缺少问题", "一键修正请求缺少问题标识。")
		return
	}
	data, err := h.cfg.Topology.Topology(h.requestClientInstance(r), "")
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取机器地图失败", "读取机器地图失败，请稍后重试。")
		return
	}
	var selected TopologyRegistrationIssueView
	found := false
	if h.cfg.TopologyIssues != nil {
		registrationIssues, issueErr := h.cfg.TopologyIssues.TopologyRegistrationIssues(data)
		if issueErr != nil {
			h.renderError(w, r, http.StatusInternalServerError, "读取登记问题失败", "读取登记问题失败，请稍后重试。")
			return
		}
		for _, issue := range registrationIssues {
			if registrationIssueID(issue) == issueID {
				selected = issue
				found = true
				break
			}
		}
	}
	if !found || selected.SuggestionID == "" {
		h.renderError(w, r, http.StatusNotFound, "问题不存在", "这条登记问题已经不存在或已修改，请刷新页面后重试。")
		return
	}
	suggestion := issueFixSuggestion(selected)
	result, err := h.cfg.TopologyOrganizer.ApplyTopologySuggestions(
		[]models.NetworkSuggestion{suggestion}, TopologyWriteSource{RemoteAddress: remoteIP(r)},
	)
	if err != nil {
		h.renderMachineMapApplyError(w, r, err)
		return
	}
	location := topologyPath + "?notice=issue-fixed&count=" + fmt.Sprintf("%d", result.Applied)
	for _, notice := range result.LoginAddressNotices {
		if strings.TrimSpace(notice) != "" {
			location += "&login_address=" + url.QueryEscape(notice)
		}
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
}

// issueFixSuggestion 把带建议标识的登记问题换成可以直接应用的登记建
// 议；目前只有「地址里写了说明文字」这类问题能直接转换。
func issueFixSuggestion(issue TopologyRegistrationIssueView) models.NetworkSuggestion {
	return models.NetworkSuggestion{
		ID: issue.SuggestionID, Kind: models.SuggestionRemoveAddress,
		Title: issue.Title, Reason: issue.Action,
		DeviceID: issue.DeviceID, DeviceName: issue.DeviceName,
		OldNetworkID: issue.NetworkID, OldNetworkName: issue.NetworkName,
		OldAddress: issue.Address,
	}
}

// handleMachineMapIssueDismiss 让一条登记问题不再提示。
func (h *handler) handleMachineMapIssueDismiss(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "不再提示只接受 POST 请求。")
		return
	}
	issueID := strings.TrimSpace(r.PostFormValue("issue"))
	if issueID == "" {
		h.renderError(w, r, http.StatusBadRequest, "缺少问题", "不再提示请求缺少问题标识。")
		return
	}
	if err := h.cfg.TopologyOrganizer.DismissTopologyIssue(issueID); err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "保存不再提示失败", "保存不再提示失败，请稍后重试。")
		return
	}
	http.Redirect(w, r, topologyPath+"?notice=issue-dismissed", http.StatusSeeOther)
}

// handleMachineMapIssueRestore 恢复一条登记问题的提示。
func (h *handler) handleMachineMapIssueRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "恢复提示只接受 POST 请求。")
		return
	}
	issueID := strings.TrimSpace(r.PostFormValue("issue"))
	if issueID == "" {
		h.renderError(w, r, http.StatusBadRequest, "缺少问题", "恢复提示请求缺少问题标识。")
		return
	}
	if err := h.cfg.TopologyOrganizer.RestoreTopologyIssue(issueID); err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "恢复提示失败", "恢复提示失败，请稍后重试。")
		return
	}
	http.Redirect(w, r, topologyPath+"?notice=issue-restored", http.StatusSeeOther)
}

// renderMachineMapApplyError 把建议应用错误换算成页面提示；登记变化提
// 示重新整理，校验类错误写成中文说明，只有内部错误才写日志并用通用文
// 案。
func (h *handler) renderMachineMapApplyError(w http.ResponseWriter, r *http.Request, err error) {
	var invalid *TopologyInvalidInputError
	if errors.As(err, &invalid) {
		h.renderError(w, r, http.StatusBadRequest, "建议没有登记", invalid.Message)
		return
	}
	failure := store.ExplainNetworkSuggestionApplyError(err)
	if failure.Internal {
		h.logError(r, "应用登记建议", err)
		h.renderError(w, r, http.StatusInternalServerError, "一条都没有登记",
			"一条都没有登记：登记建议失败，请稍后重试。")
		return
	}
	status := http.StatusBadRequest
	if failure.RegistrationChanged {
		status = http.StatusConflict
	}
	message := "一条都没有登记：" + failure.Reason
	if failure.Action != "" {
		message += " 怎么办：" + failure.Action
	}
	h.renderError(w, r, status, "一条都没有登记", message)
}
