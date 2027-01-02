// 本文件把机器地图「自动整理」接到 internal/netdetect：发起后台单轮任
// 务、维护进度、把报告换成页面结果，并应用勾选的建议。
package webuitopology

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/netdetect"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

// topologyDismissedIssuesSetting 是登记问题「不再提示」的设置表键。
const topologyDismissedIssuesSetting = "topology.dismissed_issues"

// OrganizerDeps 描述自动整理入口的依赖。Run 留空时使用生产实现，测试注
// 入替身；Context 是任务的根上下文，进程退出时任务一并停止。
type OrganizerDeps struct {
	OpenStore func() (*store.Store, func(), error)
	Context   context.Context
	Logf      func(format string, args ...any)
	Now       func() time.Time
	Run       func(ctx context.Context, opts netdetect.OrganizeOptions) (*netdetect.OrganizeReport, error)
	// LocalLabel 是这台电脑在界面上的称呼：单机是「这台电脑」，中心机
	// 是「这台中心机」。
	LocalLabel string
}

// topologyOrganizer 维护「同一时间只有一轮」的整理任务与最近一次报告。
// 任务与报告只保存在进程内存里，重启后都没有。
type topologyOrganizer struct {
	deps OrganizerDeps
	mu   sync.Mutex
	// round 是进行中或最近一轮任务。
	round *organizeRound
	// report 是最近一次完成的报告；processed 表示它的建议已应用或清
	// 空，机器地图不再提示待处理。
	report    *netdetect.OrganizeReport
	processed bool
}

// NewOrganizer 返回机器地图的自动整理入口。
func NewOrganizer(deps OrganizerDeps) webui.TopologyOrganizer {
	if deps.Context == nil {
		deps.Context = context.Background()
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Run == nil {
		deps.Run = netdetect.Organize
	}
	if deps.Logf == nil {
		deps.Logf = func(string, ...any) {}
	}
	if deps.LocalLabel == "" {
		deps.LocalLabel = "这台电脑"
		if state, err := roles.Load(); err == nil && state != nil && state.Role == roles.RoleServer {
			deps.LocalLabel = "这台中心机"
		}
	}
	return &topologyOrganizer{deps: deps}
}

// organizeRound 是一轮自动整理任务。
type organizeRound struct {
	org    *topologyOrganizer
	ctx    context.Context
	cancel context.CancelFunc

	mu        sync.Mutex
	state     string // running、done、error、cancelled
	stage     string
	message   string
	total     int
	completed int
	events    []string
	startedAt time.Time
	endedAt   time.Time
}

// StartTopologyOrganize 发起一轮整理；已有整理在进行时直接返回，同一时
// 间只有一轮。任务在后台执行，不随本次请求结束而中断。
func (o *topologyOrganizer) StartTopologyOrganize(source webui.TopologyWriteSource) error {
	if o.roundRunning() {
		return nil
	}
	st, closeStore, err := o.deps.OpenStore()
	if err != nil {
		return err
	}
	view, err := registrationViewFromStore(st)
	if err != nil {
		closeStore()
		return err
	}
	ctx, cancel := context.WithCancel(o.deps.Context)
	o.mu.Lock()
	if o.round != nil && o.round.runningValue() {
		// 两名浏览器同时点按钮时，后发起的这轮让给已在跑的那轮。
		o.mu.Unlock()
		cancel()
		closeStore()
		return nil
	}
	round := &organizeRound{
		org: o, ctx: ctx, cancel: cancel, state: "running",
		stage: netdetect.StageDetect, message: "开始整理，正在读取登记。",
		startedAt: o.deps.Now(),
	}
	o.round = round
	o.mu.Unlock()
	go round.run(view, st, closeStore)
	return nil
}

// TopologyOrganizeRound 返回进行中或最近一轮的进度；没有轮次时返回 nil。
func (o *topologyOrganizer) TopologyOrganizeRound() (*webui.TopologyOrganizeRoundView, error) {
	o.mu.Lock()
	round := o.round
	o.mu.Unlock()
	if round == nil {
		return nil, nil
	}
	return round.view(), nil
}

// CancelTopologyOrganize 取消进行中的整理。
func (o *topologyOrganizer) CancelTopologyOrganize() error {
	o.mu.Lock()
	round := o.round
	o.mu.Unlock()
	if round == nil {
		return nil
	}
	round.cancel()
	return nil
}

// TopologyOrganizeResult 返回最近一轮的结果页数据；没有结果时返回 nil。
func (o *topologyOrganizer) TopologyOrganizeResult() (*webui.TopologyOrganizeResultView, error) {
	o.mu.Lock()
	report := o.report
	o.mu.Unlock()
	if report == nil {
		return nil, nil
	}
	return o.resultView(report)
}

// TopologyOrganizePending 表示上次整理的建议还没处理。
func (o *topologyOrganizer) TopologyOrganizePending() (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.report != nil && !o.processed && len(o.report.Suggestions) > 0, nil
}

// run 执行一轮整理并在结束后保存报告。
func (r *organizeRound) run(view netdetect.RegistrationView, st *store.Store, closeStore func()) {
	defer closeStore()
	report, err := r.org.deps.Run(r.ctx, netdetect.OrganizeOptions{
		View: view, Store: st, Progress: r.recordProgress,
		LocalLabel: r.org.deps.LocalLabel,
	})
	r.mu.Lock()
	r.endedAt = r.org.deps.Now()
	switch {
	case r.ctx.Err() != nil:
		r.state = "cancelled"
		r.message = "整理已取消。"
	case err != nil:
		r.state = "error"
		r.message = err.Error()
		r.org.deps.Logf("机器地图自动整理失败：%v", err)
	default:
		r.state = "done"
		r.message = "整理完成。"
	}
	r.mu.Unlock()
	if err == nil && r.ctx.Err() == nil && report != nil {
		r.org.mu.Lock()
		r.org.report = report
		r.org.processed = false
		r.org.mu.Unlock()
	}
}

// recordProgress 记录一次进度事件。
func (r *organizeRound) recordProgress(event netdetect.ProgressEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stage = event.Stage
	r.total = event.Total
	r.completed = event.Completed
	r.message = event.Message
	r.events = append(r.events, event.Message)
}

// view 返回这一轮的只读快照。
func (r *organizeRound) view() *webui.TopologyOrganizeRoundView {
	r.mu.Lock()
	defer r.mu.Unlock()
	view := &webui.TopologyOrganizeRoundView{
		State: r.state, StageText: organizeStageText(r.stage), Message: r.message,
		Total: r.total, Completed: r.completed,
		StartedAt: r.startedAt, EndedAt: r.endedAt,
		Events: append([]string(nil), r.events...),
	}
	view.Refreshing = r.state == "running"
	return view
}

func (r *organizeRound) runningValue() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state == "running"
}

func (o *topologyOrganizer) roundRunning() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.round != nil && o.round.runningValue()
}

func organizeStageText(stage string) string {
	if stage == netdetect.StageLink {
		return "检查局域网之间通不通"
	}
	return "识别每台机器的网卡地址"
}

// resultView 把整理报告换成结果页数据。
func (o *topologyOrganizer) resultView(report *netdetect.OrganizeReport) (*webui.TopologyOrganizeResultView, error) {
	view := &webui.TopologyOrganizeResultView{
		NoSuggestions:    len(report.Suggestions) == 0,
		TotalSuggestions: len(report.Suggestions),
	}
	defaultChecked := 0
	for _, suggestion := range report.Suggestions {
		if suggestion.DefaultChecked {
			defaultChecked++
		}
	}
	view.DefaultCheckedCount = defaultChecked
	if defaultChecked > 0 {
		view.SummaryText = fmt.Sprintf(
			"看了 %d 台机器，连上 %d 台。下面 %d 条有把握，已经替你勾好，直接点登记就行。",
			report.Summary.TotalDevices, report.Summary.IdentifiedDevices, defaultChecked)
	} else {
		view.SummaryText = fmt.Sprintf(
			"看了 %d 台机器，连上 %d 台。下面没有默认勾好的建议，可以展开看看拿不准的。",
			report.Summary.TotalDevices, report.Summary.IdentifiedDevices)
	}
	view.Groups = suggestionGroups(report.Suggestions)
	for _, result := range report.Results {
		if result.Status == netdetect.DetectIdentified {
			continue
		}
		reason := result.Reason
		if reason == "" {
			reason = "读不出可用的网络地址"
		}
		friendly, detail := netdetect.ClassifyDetectReason(reason)
		view.Unreachable = append(view.Unreachable, webui.TopologyOrganizeUnreachableView{
			DeviceName: result.DeviceName, Reason: friendly, Detail: detail,
		})
	}
	for _, note := range report.LinkNotes {
		text := note.Message
		if note.FromNetworkName != "" || note.ToNetworkName != "" {
			text = note.FromNetworkName + " → " + note.ToNetworkName + "：" + note.Message
		}
		view.LinkNotes = append(view.LinkNotes, text)
	}
	networkTypes := make(map[string]models.NetworkType)
	for _, suggestion := range report.Suggestions {
		if suggestion.Kind == models.SuggestionCreateNetwork && suggestion.NewNetwork != nil {
			networkTypes[suggestion.ID] = suggestion.NewNetwork.Type
		}
	}
	if st, closeStore, err := o.deps.OpenStore(); err == nil {
		sites, siteErr := st.ListSites()
		networks, networksErr := st.ListNetworks(store.NetworkFilter{})
		closeStore()
		if networksErr == nil {
			for _, network := range networks {
				networkTypes[network.ID] = network.Type
			}
		}
		if siteErr == nil {
			tree := models.NewSiteTree(sites)
			seenSiteNames := make(map[string]bool, len(sites))
			for _, site := range sites {
				view.SiteOptions = append(view.SiteOptions, webui.TopologySiteOptionView{
					SiteID: site.ID, Path: tree.PathString(site.ID),
				})
				if site.Name != "" && !seenSiteNames[site.Name] {
					seenSiteNames[site.Name] = true
					view.SiteNameOptions = append(view.SiteNameOptions, site.Name)
				}
			}
			sort.Slice(view.SiteOptions, func(i, j int) bool {
				return view.SiteOptions[i].Path < view.SiteOptions[j].Path
			})
			sort.Strings(view.SiteNameOptions)
		}
	}
	view.Checked, view.Unchecked = suggestionSections(
		report.Suggestions, networkTypes, view.SiteOptions, view.SiteNameOptions)
	return view, nil
}

// suggestionSections 把建议分成默认勾选与默认拿不准两组。每组里新建局
// 域网排最前，其余按机器合并成卡片，互通建议单独成组；同一地址的「去
// 掉」与新增建议互相记下联动关系。
func suggestionSections(
	suggestions []models.NetworkSuggestion,
	networkTypes map[string]models.NetworkType,
	siteOptions []webui.TopologySiteOptionView,
	siteNameOptions []string,
) (webui.TopologySuggestionSectionView, webui.TopologySuggestionSectionView) {
	createIDs := make(map[string]bool, len(suggestions))
	for _, suggestion := range suggestions {
		if suggestion.Kind == models.SuggestionCreateNetwork {
			createIDs[suggestion.ID] = true
		}
	}
	type addressKey struct {
		networkID string
		address   string
	}
	removes := make(map[addressKey][]string)
	adds := make(map[addressKey][]string)
	for _, suggestion := range suggestions {
		switch suggestion.Kind {
		case models.SuggestionRemoveAddress:
			key := addressKey{suggestion.OldNetworkID, strings.TrimSpace(suggestion.OldAddress)}
			removes[key] = append(removes[key], suggestion.ID)
		case models.SuggestionAddAddress:
			key := addressKey{suggestion.NetworkID, strings.TrimSpace(suggestion.Address)}
			adds[key] = append(adds[key], suggestion.ID)
		}
	}
	linked := make(map[string][]string)
	for key, removeIDs := range removes {
		addIDs := adds[key]
		if len(addIDs) == 0 {
			continue
		}
		for _, removeID := range removeIDs {
			for _, addID := range addIDs {
				linked[removeID] = append(linked[removeID], addID)
				linked[addID] = append(linked[addID], removeID)
			}
		}
	}
	datalistCounter := 0
	buildItem := func(suggestion models.NetworkSuggestion) webui.TopologySuggestionItemView {
		item := webui.TopologySuggestionItemView{
			ID: suggestion.ID, Title: suggestion.Title,
			ShortText: suggestionShortText(suggestion, networkTypes),
			Reason:    suggestion.Reason, Checked: suggestion.DefaultChecked,
			Kind: string(suggestion.Kind), DeviceName: suggestion.DeviceName,
			NetworkID: suggestion.NetworkID, NetworkName: suggestion.NetworkName,
			OldNetworkID: suggestion.OldNetworkID, OldNetworkName: suggestion.OldNetworkName,
			Address: suggestion.Address, OldAddress: suggestion.OldAddress,
			LinkedSuggestionIDs: append([]string(nil), linked[suggestion.ID]...),
		}
		if createIDs[suggestion.NetworkID] {
			item.MemberOfNewNetwork = suggestion.NetworkID
		}
		if suggestion.Kind == models.SuggestionCreateNetwork && suggestion.NewNetwork != nil {
			item.IsCreateNetwork = true
			item.NewNetworkName = suggestion.NewNetwork.Name
			item.NewNetworkRange = suggestion.NewNetwork.NetworkRange
			item.SiteID = suggestion.NewNetwork.SiteID
			item.SiteName = suggestion.NewNetwork.SiteName
			item.CreateSiteName = strings.TrimSpace(suggestion.NewNetwork.CreateSiteName)
			item.NetworkTypeLabel = networkTypeLabel(suggestion.NewNetwork.Type)
			item.NewNetworkPhysical = suggestion.NewNetwork.Type == models.NetworkPhysical
			item.SiteOptions = append([]webui.TopologySiteOptionView(nil), siteOptions...)
			item.SiteNameOptions = append([]string(nil), siteNameOptions...)
			if item.CreateSiteName != "" {
				datalistCounter++
				item.SiteDatalistID = fmt.Sprintf("map-site-options-%d", datalistCounter)
				item.CreateSiteSelected = true
			} else {
				item.SelectedSiteID = item.SiteID
			}
		}
		return item
	}
	type sectionAccumulator struct {
		create  []webui.TopologySuggestionItemView
		machine map[string][]webui.TopologySuggestionItemView
		links   map[string]*webui.TopologySuggestionLinkRowView
		count   int
	}
	checkedAcc := &sectionAccumulator{machine: map[string][]webui.TopologySuggestionItemView{}}
	uncheckedAcc := &sectionAccumulator{machine: map[string][]webui.TopologySuggestionItemView{}}
	for _, suggestion := range suggestions {
		acc := checkedAcc
		if !suggestion.DefaultChecked {
			acc = uncheckedAcc
		}
		acc.count++
		switch suggestion.Kind {
		case models.SuggestionCreateNetwork:
			acc.create = append(acc.create, buildItem(suggestion))
		case models.SuggestionAddLink:
			if acc.links == nil {
				acc.links = make(map[string]*webui.TopologySuggestionLinkRowView)
			}
			row := acc.links[suggestion.FromNetworkName]
			if row == nil {
				row = &webui.TopologySuggestionLinkRowView{FromNetworkName: suggestion.FromNetworkName}
				acc.links[suggestion.FromNetworkName] = row
			}
			row.Targets = append(row.Targets, webui.TopologySuggestionLinkTargetView{
				ID: suggestion.ID, Network: suggestion.ToNetworkName,
				Reason: suggestion.Reason, Checked: suggestion.DefaultChecked,
			})
		default:
			acc.machine[suggestion.DeviceName] = append(acc.machine[suggestion.DeviceName], buildItem(suggestion))
		}
	}
	finish := func(acc *sectionAccumulator) webui.TopologySuggestionSectionView {
		section := webui.TopologySuggestionSectionView{CreateItems: acc.create, Count: acc.count}
		names := make([]string, 0, len(acc.machine))
		for name := range acc.machine {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			section.MachineRows = append(section.MachineRows, webui.TopologySuggestionMachineRowView{
				DeviceName: name, Items: acc.machine[name],
			})
		}
		fromNames := make([]string, 0, len(acc.links))
		for name := range acc.links {
			fromNames = append(fromNames, name)
		}
		sort.Strings(fromNames)
		for _, name := range fromNames {
			row := acc.links[name]
			sort.Slice(row.Targets, func(i, j int) bool {
				return row.Targets[i].Network < row.Targets[j].Network
			})
			section.LinkCount += len(row.Targets)
			section.LinkRows = append(section.LinkRows, *row)
		}
		return section
	}
	return finish(checkedAcc), finish(uncheckedAcc)
}

// suggestionShortText 生成机器卡片里的短句，不重复机器名。
func suggestionShortText(
	suggestion models.NetworkSuggestion, networkTypes map[string]models.NetworkType,
) string {
	switch suggestion.Kind {
	case models.SuggestionCreateLocalDevice, models.SuggestionLinkLocalDevice:
		return suggestion.Title
	case models.SuggestionCreateNetwork:
		if suggestion.NewNetwork == nil {
			return suggestion.Title
		}
		if suggestion.NewNetwork.NetworkRange != "" {
			return fmt.Sprintf("新建%s「%s」，网段 %s",
				networkTypeLabel(suggestion.NewNetwork.Type),
				suggestion.NewNetwork.Name, suggestion.NewNetwork.NetworkRange)
		}
		return fmt.Sprintf("新建%s「%s」",
			networkTypeLabel(suggestion.NewNetwork.Type), suggestion.NewNetwork.Name)
	case models.SuggestionAddAddress:
		label := "局域网"
		if networkTypes[suggestion.NetworkID] == models.NetworkVirtual {
			label = "虚拟局域网"
		}
		return fmt.Sprintf("%s：%s，%s", label, suggestion.NetworkName, suggestion.Address)
	case models.SuggestionUpdateAddress:
		return fmt.Sprintf("把「%s」里的地址 %s 改成 %s",
			suggestion.NetworkName, suggestion.OldAddress, suggestion.Address)
	case models.SuggestionMoveAddress:
		return fmt.Sprintf("把「%s」里的地址 %s 移到「%s」",
			suggestion.OldNetworkName, suggestion.Address, suggestion.NetworkName)
	case models.SuggestionRemoveAddress:
		return fmt.Sprintf("去掉「%s」里的地址 %s",
			suggestion.OldNetworkName, suggestion.OldAddress)
	case models.SuggestionFillSite:
		return fmt.Sprintf("地点：%s", suggestion.SiteName)
	case models.SuggestionAddLink:
		return fmt.Sprintf("「%s」能直接连到「%s」",
			suggestion.FromNetworkName, suggestion.ToNetworkName)
	}
	return suggestion.Title
}

// suggestionGroups 把建议按类分组；地址类按机器合并，互通按起点网络合
// 并。
func suggestionGroups(suggestions []models.NetworkSuggestion) []webui.TopologySuggestionGroupView {
	type groupKey string
	const (
		keyLocal  = "local-device"
		keyCreate = "create-network"
		keyAdd    = "add-address"
		keyFix    = "fix-registration"
		keyLink   = "add-link"
		keySite   = "fill-site"
	)
	titles := map[string]string{
		keyLocal:  "把本机加进地图",
		keyCreate: "新局域网", keyAdd: "补上地址", keyFix: "改正登记",
		keyLink: "局域网之间能直接连", keySite: "补上地点",
	}
	keys := []string{keyLocal, keyCreate, keyAdd, keyFix, keyLink, keySite}

	// createIDs 收集新建网络建议，成员建议据此标记跟随关系。
	createIDs := make(map[string]bool, len(suggestions))
	for _, suggestion := range suggestions {
		if suggestion.Kind == models.SuggestionCreateNetwork {
			createIDs[suggestion.ID] = true
		}
	}
	rows := make(map[string]map[string]*webui.TopologySuggestionMachineRowView)
	linkRows := make(map[string]*webui.TopologySuggestionLinkRowView)
	counts := make(map[string]int)
	for _, suggestion := range suggestions {
		var key string
		switch suggestion.Kind {
		case models.SuggestionCreateLocalDevice, models.SuggestionLinkLocalDevice:
			key = keyLocal
		case models.SuggestionCreateNetwork:
			key = keyCreate
		case models.SuggestionAddAddress:
			key = keyAdd
		case models.SuggestionUpdateAddress, models.SuggestionMoveAddress, models.SuggestionRemoveAddress:
			key = keyFix
		case models.SuggestionAddLink:
			key = keyLink
		case models.SuggestionFillSite:
			key = keySite
		default:
			continue
		}
		counts[key]++
		if key == keyLink {
			row := linkRows[suggestion.FromNetworkName]
			if row == nil {
				row = &webui.TopologySuggestionLinkRowView{FromNetworkName: suggestion.FromNetworkName}
				linkRows[suggestion.FromNetworkName] = row
			}
			row.Targets = append(row.Targets, webui.TopologySuggestionLinkTargetView{
				ID: suggestion.ID, Network: suggestion.ToNetworkName, Checked: suggestion.DefaultChecked,
			})
			continue
		}
		deviceRows := rows[key]
		if deviceRows == nil {
			deviceRows = map[string]*webui.TopologySuggestionMachineRowView{}
			rows[key] = deviceRows
		}
		row := deviceRows[suggestion.DeviceName]
		if row == nil {
			row = &webui.TopologySuggestionMachineRowView{DeviceName: suggestion.DeviceName}
			deviceRows[suggestion.DeviceName] = row
		}
		item := webui.TopologySuggestionItemView{
			ID: suggestion.ID, Title: suggestion.Title, Reason: suggestion.Reason,
			Checked: suggestion.DefaultChecked,
		}
		if suggestion.Kind == models.SuggestionCreateNetwork && suggestion.NewNetwork != nil {
			item.IsCreateNetwork = true
			item.NewNetworkName = suggestion.NewNetwork.Name
			item.NewNetworkRange = suggestion.NewNetwork.NetworkRange
			item.SiteID = suggestion.NewNetwork.SiteID
			item.NetworkTypeLabel = networkTypeLabel(suggestion.NewNetwork.Type)
			item.NewNetworkPhysical = suggestion.NewNetwork.Type == models.NetworkPhysical
		}
		if createIDs[suggestion.NetworkID] {
			item.MemberOfNewNetwork = suggestion.NetworkID
		}
		row.Items = append(row.Items, item)
	}

	out := make([]webui.TopologySuggestionGroupView, 0, len(keys))
	for _, key := range keys {
		if counts[key] == 0 {
			continue
		}
		group := webui.TopologySuggestionGroupView{
			Key: key, Title: titles[key], Count: counts[key],
		}
		if key == keyLink {
			names := make([]string, 0, len(linkRows))
			for name := range linkRows {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				row := linkRows[name]
				sort.Slice(row.Targets, func(i, j int) bool {
					return row.Targets[i].Network < row.Targets[j].Network
				})
				group.LinkRows = append(group.LinkRows, *row)
			}
		} else {
			deviceNames := make([]string, 0, len(rows[key]))
			for name := range rows[key] {
				deviceNames = append(deviceNames, name)
			}
			sort.Strings(deviceNames)
			for _, name := range deviceNames {
				group.Rows = append(group.Rows, *rows[key][name])
			}
		}
		out = append(out, group)
	}
	return out
}

// ApplyTopologyOrganizeSuggestions 应用结果页勾选的建议。
func (o *topologyOrganizer) ApplyTopologyOrganizeSuggestions(
	selection webui.TopologySuggestionSelection, source webui.TopologyWriteSource,
) (webui.TopologyOrganizeApplyResult, error) {
	o.mu.Lock()
	report := o.report
	o.mu.Unlock()
	if report == nil {
		return webui.TopologyOrganizeApplyResult{}, &webui.TopologyInvalidInputError{
			Message: "还没有整理结果，请先点自动整理。",
		}
	}
	byID := make(map[string]models.NetworkSuggestion, len(report.Suggestions))
	for _, suggestion := range report.Suggestions {
		byID[suggestion.ID] = suggestion
	}
	selected := make([]models.NetworkSuggestion, 0, len(selection.IDs))
	for _, id := range selection.IDs {
		suggestion, ok := byID[id]
		if !ok {
			return webui.TopologyOrganizeApplyResult{}, &webui.TopologyInvalidInputError{
				Message: "勾选的建议不在最近一次整理结果里，请重新整理。",
			}
		}
		selected = append(selected, suggestion)
	}
	usedNetworkNames, err := o.networkNamesInUse()
	if err != nil {
		return webui.TopologyOrganizeApplyResult{}, err
	}
	applyOrganizeSelectionToSuggestions(selected, selection, usedNetworkNames)
	result, err := o.applySuggestions(selected, report.Suggestions, source)
	if err != nil {
		return webui.TopologyOrganizeApplyResult{}, err
	}
	o.mu.Lock()
	o.processed = true
	o.mu.Unlock()
	return result, nil
}

// networkNamesInUse 返回当前存储里已经占用的网络名字（小写），用于给
// 自动生成的新网络名字避让重名。
func (o *topologyOrganizer) networkNamesInUse() (map[string]bool, error) {
	st, closeStore, err := o.deps.OpenStore()
	if err != nil {
		return nil, err
	}
	defer closeStore()
	networks, err := st.ListNetworks(store.NetworkFilter{})
	if err != nil {
		return nil, err
	}
	used := make(map[string]bool, len(networks))
	for _, network := range networks {
		name := strings.TrimSpace(network.Name)
		if name != "" {
			used[strings.ToLower(name)] = true
		}
	}
	return used, nil
}

// applyOrganizeSelectionToSuggestions 把结果页填写的网络名字、地点选项与
// 直接填写的地点名字写回选中的建议。使用者改了地点名字而没有改网络名
// 字时，网络名字自动换成按地点名字拼出的默认名，并避开已有网络与同一
// 批里已生成的名字。随后把其他建议里指向这些新建网络与地点的名字换成
// 最终名字，避免改名后引用断开。
func applyOrganizeSelectionToSuggestions(
	selected []models.NetworkSuggestion,
	selection webui.TopologySuggestionSelection,
	usedNetworkNames map[string]bool,
) {
	type createResolution struct {
		originalSite string
		siteName     string
		networkName  string
	}
	resolutions := make(map[string]createResolution)
	for index := range selected {
		if selected[index].Kind != models.SuggestionCreateNetwork || selected[index].NewNetwork == nil {
			continue
		}
		id := selected[index].ID
		network := *selected[index].NewNetwork
		originalName := strings.TrimSpace(network.Name)
		originalSite := strings.TrimSpace(network.CreateSiteName)

		if place, hasPlace := selection.NetworkPlaces[id]; hasPlace {
			place = strings.TrimSpace(place)
			if place == "" {
				place = originalSite
			}
			if place != "" {
				network.SiteID = ""
				network.SiteName = place
				network.CreateSiteName = place
			}
		} else if site := strings.TrimSpace(selection.NetworkSites[id]); site != "" {
			if name, isNew := strings.CutPrefix(site, "new:"); isNew {
				name = strings.TrimSpace(name)
				network.SiteID = ""
				network.SiteName = name
				network.CreateSiteName = name
			} else {
				network.SiteID = site
				network.SiteName = ""
				network.CreateSiteName = ""
			}
		}

		submittedName := strings.TrimSpace(selection.NetworkNames[id])
		effectiveSite := strings.TrimSpace(network.CreateSiteName)
		siteChanged := effectiveSite != "" && effectiveSite != originalSite
		switch {
		case siteChanged && (submittedName == "" || submittedName == originalName):
			base := netdetect.DefaultNetworkNameForSite(effectiveSite)
			network.Name = netdetect.UniqueNetworkName(base, usedNetworkNames)
		case submittedName != "":
			network.Name = submittedName
			usedNetworkNames[strings.ToLower(network.Name)] = true
		default:
			network.Name = originalName
			if originalName != "" {
				usedNetworkNames[strings.ToLower(originalName)] = true
			}
		}
		resolutions[id] = createResolution{
			originalSite: originalSite,
			siteName:     effectiveSite,
			networkName:  strings.TrimSpace(network.Name),
		}
		selected[index].NewNetwork = &network
	}
	for index := range selected {
		suggestion := &selected[index]
		if resolution, ok := resolutions[suggestion.NetworkID]; ok {
			suggestion.NetworkName = resolution.networkName
		}
		if resolution, ok := resolutions[suggestion.FromNetworkID]; ok {
			suggestion.FromNetworkName = resolution.networkName
		}
		if resolution, ok := resolutions[suggestion.ToNetworkID]; ok {
			suggestion.ToNetworkName = resolution.networkName
		}
		if resolution, ok := resolutions[suggestion.NetworkID]; ok &&
			suggestion.SiteID == "" && resolution.siteName != "" &&
			strings.TrimSpace(suggestion.SiteName) == resolution.originalSite {
			suggestion.SiteName = resolution.siteName
		}
	}
}

// ApplyTopologySuggestions 直接应用给定建议；登记问题的一键修正使用它。
func (o *topologyOrganizer) ApplyTopologySuggestions(
	suggestions []models.NetworkSuggestion, source webui.TopologyWriteSource,
) (webui.TopologyOrganizeApplyResult, error) {
	return o.applySuggestions(suggestions, nil, source)
}

// applySuggestions 把选中的建议一次交给存储，在同一个事务里整体成功或整
// 体不动。互通依赖的新建网络没有勾选时，这条互通自动跳过并在结果里说
// 明条数，不报错。
func (o *topologyOrganizer) applySuggestions(
	selected, all []models.NetworkSuggestion, source webui.TopologyWriteSource,
) (webui.TopologyOrganizeApplyResult, error) {
	result := webui.TopologyOrganizeApplyResult{}
	st, closeStore, err := o.deps.OpenStore()
	if err != nil {
		return result, err
	}
	defer closeStore()
	writeSource := store.WebUISource(source.RemoteAddress)

	createIDs := make(map[string]bool)
	for _, suggestion := range all {
		if suggestion.Kind == models.SuggestionCreateNetwork {
			createIDs[suggestion.ID] = true
		}
	}
	selectedCreate := make(map[string]bool)
	for _, suggestion := range selected {
		if suggestion.Kind == models.SuggestionCreateNetwork {
			selectedCreate[suggestion.ID] = true
		}
	}
	toApply := make([]models.NetworkSuggestion, 0, len(selected))
	for _, suggestion := range selected {
		if suggestion.Kind != models.SuggestionAddLink {
			toApply = append(toApply, suggestion)
			continue
		}
		missingDependency := false
		for _, id := range []string{suggestion.FromNetworkID, suggestion.ToNetworkID} {
			if createIDs[id] && !selectedCreate[id] {
				missingDependency = true
				break
			}
		}
		if missingDependency {
			result.SkippedLinks++
			continue
		}
		toApply = append(toApply, suggestion)
	}
	if len(toApply) == 0 {
		return result, nil
	}
	applied, err := st.ApplyNetworkSuggestions(store.NetworkSuggestionApplyRequest{
		Suggestions: toApply, Source: writeSource,
	})
	if err != nil {
		return result, err
	}
	result.Applied += applied.Applied
	result.Skipped += len(applied.Skipped)
	titleByID := make(map[string]string, len(toApply))
	for _, suggestion := range toApply {
		titleByID[suggestion.ID] = suggestion.Title
	}
	for _, id := range applied.Skipped {
		if title, ok := titleByID[id]; ok && title != "" {
			result.SkippedTitles = append(result.SkippedTitles, title)
		}
	}
	if applied.LocalDeviceID != "" {
		if err := roles.SetLocalDeviceID(applied.LocalDeviceID); err != nil {
			result.LocalDeviceError = err.Error()
		}
	}
	for _, network := range applied.CreatedNetworks {
		result.CreatedNetworks = append(result.CreatedNetworks, network.Name)
	}
	for _, assignment := range applied.LoginAddressAssignments {
		result.LoginAddressNotices = append(result.LoginAddressNotices, assignment.Message())
	}
	return result, nil
}

// TopologyDismissedIssueIDs 返回不再提示的登记问题标识。
func (o *topologyOrganizer) TopologyDismissedIssueIDs() ([]string, error) {
	st, closeStore, err := o.deps.OpenStore()
	if err != nil {
		return nil, err
	}
	defer closeStore()
	return readDismissedIssues(st)
}

// DismissTopologyIssue 把一条登记问题加入不再提示列表。
func (o *topologyOrganizer) DismissTopologyIssue(issueID string) error {
	st, closeStore, err := o.deps.OpenStore()
	if err != nil {
		return err
	}
	defer closeStore()
	ids, err := readDismissedIssues(st)
	if err != nil {
		return err
	}
	for _, existing := range ids {
		if existing == issueID {
			return nil
		}
	}
	ids = append(ids, issueID)
	return writeDismissedIssues(st, ids)
}

// RestoreTopologyIssue 从不再提示列表里移除一条登记问题。
func (o *topologyOrganizer) RestoreTopologyIssue(issueID string) error {
	st, closeStore, err := o.deps.OpenStore()
	if err != nil {
		return err
	}
	defer closeStore()
	ids, err := readDismissedIssues(st)
	if err != nil {
		return err
	}
	kept := make([]string, 0, len(ids))
	for _, existing := range ids {
		if existing != issueID {
			kept = append(kept, existing)
		}
	}
	return writeDismissedIssues(st, kept)
}

func readDismissedIssues(st *store.Store) ([]string, error) {
	value, ok, err := st.GetSetting(topologyDismissedIssuesSetting)
	if err != nil || !ok {
		return nil, err
	}
	var ids []string
	if err := json.Unmarshal([]byte(value), &ids); err != nil {
		return nil, fmt.Errorf("不再提示列表不是合法的清单：%w", err)
	}
	return ids, nil
}

func writeDismissedIssues(st *store.Store, ids []string) error {
	if len(ids) == 0 {
		return st.SetSetting(topologyDismissedIssuesSetting, "")
	}
	blob, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	return st.SetSetting(topologyDismissedIssuesSetting, string(blob))
}

// registrationViewFromStore 从权威存储构造一次整理需要的登记视图。
func registrationViewFromStore(st *store.Store) (netdetect.RegistrationView, error) {
	networks, err := st.ListNetworks(store.NetworkFilter{})
	if err != nil {
		return netdetect.RegistrationView{}, fmt.Errorf("读取网络失败：%w", err)
	}
	sites, err := st.ListSites()
	if err != nil {
		return netdetect.RegistrationView{}, fmt.Errorf("读取地点失败：%w", err)
	}
	devices, err := st.ListDevices(store.DeviceFilter{})
	if err != nil {
		return netdetect.RegistrationView{}, fmt.Errorf("读取机器失败：%w", err)
	}
	servers, err := st.ListServers()
	if err != nil {
		return netdetect.RegistrationView{}, fmt.Errorf("读取服务器条目失败：%w", err)
	}
	shares, err := st.ListSharedStorages(store.SharedStorageFilter{})
	if err != nil {
		return netdetect.RegistrationView{}, fmt.Errorf("读取共享存储失败：%w", err)
	}
	providers := make([]string, 0)
	seen := make(map[string]bool)
	for _, share := range shares {
		if share == nil || share.DeviceID == "" || seen[share.DeviceID] {
			continue
		}
		seen[share.DeviceID] = true
		providers = append(providers, share.DeviceID)
	}
	sort.Strings(providers)
	return netdetect.RegistrationView{
		Networks: networks, Sites: sites, Devices: devices, Servers: servers,
		SharedStorageProviderDeviceIDs: providers,
	}, nil
}
