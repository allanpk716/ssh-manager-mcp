package webui

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

// TopologyOrganizeRoundView 是自动整理进度页的展示数据。Refreshing 为真
// 时进度页每秒自动刷新。
type TopologyOrganizeRoundView struct {
	// State 是 running、done、error 或 cancelled。
	State string
	// StageText 是当前阶段白话：识别机器、检查局域网互通。
	StageText string
	// Message 是最近一条进度说明。
	Message    string
	Total      int
	Completed  int
	StartedAt  time.Time
	EndedAt    time.Time
	Refreshing bool
	// Events 是逐台机器的进度结果。
	Events []string
}

// TopologySuggestionItemView 是结果页里一条可勾选的登记建议。
type TopologySuggestionItemView struct {
	ID    string
	Title string
	// ShortText 是卡片里的短句，不重复机器名，例如「局域网：海边机房，
	// 192.168.1.20」。
	ShortText string
	Reason    string
	Checked   bool
	// IsCreateNetwork 表示这是新建网络建议，可以就地改名字、选地点。
	IsCreateNetwork bool
	// NewNetworkName、NewNetworkRange 与 NetworkTypeLabel 是新建网络的
	// 展示与表单字段。
	NewNetworkName  string
	NewNetworkRange string
	SiteID          string
	SiteName        string
	CreateSiteName  string
	// PlaceName 是新建地点文字输入框当前显示的名字；为空时显示
	// CreateSiteName。
	PlaceName string
	// SiteNameOptions 是新建地点文字输入框 datalist 里列出的已有地点名字。
	SiteNameOptions []string
	// SiteDatalistID 是新建地点输入框关联的 datalist 标识符，页面上唯一。
	SiteDatalistID     string
	CreateSiteSelected bool
	SelectedSiteID     string
	SiteOptions        []TopologySiteOptionView
	NetworkTypeLabel   string
	NewNetworkPhysical bool
	// MemberOfNewNetwork 非空时表示这条成员建议跟随指定的新建网络建
	// 议；脚本据此联动勾选。
	MemberOfNewNetwork string
	// LinkedSuggestionIDs 是同一地址让出与接手时需要一起勾选、一起取消
	// 的其他建议标识符。
	LinkedSuggestionIDs []string

	// 以下字段用于应用失败时匹配冲突的「去掉」建议，不直接显示。
	Kind           string
	DeviceName     string
	NetworkID      string
	NetworkName    string
	OldNetworkID   string
	OldNetworkName string
	Address        string
	OldAddress     string
}

// TopologySuggestionMachineRowView 是按机器合并的一行建议。
type TopologySuggestionMachineRowView struct {
	DeviceName string
	Items      []TopologySuggestionItemView
}

// TopologySuggestionLinkTargetView 是互通合并行里的一个目标网络勾选项。
type TopologySuggestionLinkTargetView struct {
	ID      string
	Network string
	Reason  string
	Checked bool
}

// TopologySuggestionLinkRowView 是按起点网络合并的一行互通建议。
type TopologySuggestionLinkRowView struct {
	FromNetworkName string
	Targets         []TopologySuggestionLinkTargetView
}

// TopologySuggestionGroupView 是一类建议的分组；机器类建议放在
// MachineRows，互通建议放在 LinkRows。
type TopologySuggestionGroupView struct {
	Key   string
	Title string
	Count int
	// Rows 是按机器合并的建议行；互通建议使用 LinkRows。
	Rows     []TopologySuggestionMachineRowView
	LinkRows []TopologySuggestionLinkRowView
}

// TopologySuggestionSectionView 是结果页里一组建议：默认勾选的清单与
// 默认拿不准的折叠区使用同一套结构。
type TopologySuggestionSectionView struct {
	CreateItems []TopologySuggestionItemView
	MachineRows []TopologySuggestionMachineRowView
	LinkRows    []TopologySuggestionLinkRowView
	LinkCount   int
	Count       int
}

// TopologyOrganizeUnreachableView 是连不上的机器折叠行。
type TopologyOrganizeUnreachableView struct {
	DeviceName string
	Reason     string
	// Detail 是原始错误文字，页面折叠在「技术细节」里。
	Detail string
}

// TopologyApplyErrorView 是登记建议应用失败时页首的提示框内容。
type TopologyApplyErrorView struct {
	Suggestion string
	Reason     string
	Action     string
}

// TopologySiteOptionView 是新建网络表单里的一个地点选项。
type TopologySiteOptionView struct {
	SiteID string
	Path   string
}

// TopologyOrganizeResultView 是自动整理结果页的展示数据。
type TopologyOrganizeResultView struct {
	SummaryText         string
	NoSuggestions       bool
	TotalSuggestions    int
	DefaultCheckedCount int
	Checked             TopologySuggestionSectionView
	Unchecked           TopologySuggestionSectionView
	// Groups 保留按类别分组的旧结构，供已有调用与测试读取。
	Groups      []TopologySuggestionGroupView
	ApplyError  *TopologyApplyErrorView
	Unreachable []TopologyOrganizeUnreachableView
	// LinkNotes 是互通检查的提示文字。
	LinkNotes       []string
	SiteOptions     []TopologySiteOptionView
	SiteNameOptions []string
}

// TopologySuggestionSelection 是一次应用勾选建议的表单输入。
type TopologySuggestionSelection struct {
	IDs []string
	// NetworkNames、NetworkSites 与 NetworkPlaces 按「新建网络」建议
	// 标识符覆盖网络名字、已有的地点选项与直接填写的地点名字。
	NetworkNames  map[string]string
	NetworkSites  map[string]string
	NetworkPlaces map[string]string
}

// TopologyOrganizeApplyResult 是一次应用的结果摘要。
type TopologyOrganizeApplyResult struct {
	Applied int
	Skipped int
	// SkippedTitles 是与 Skipped 对应的建议标题，用于页面说明哪些建议
	// 已经与登记一致、不用改。
	SkippedTitles []string
	// SkippedLinks 是依赖的新建局域网没有勾选、因此自动跳过的互通建议
	// 条数。
	SkippedLinks    int
	CreatedNetworks []string
	// LocalDeviceError 表示设备已经写入，但没能记住这台电脑是哪台设备
	// 的原因；为空表示关联成功或这次没有涉及本机设备。
	LocalDeviceError string
	// LoginAddressNotices 是应用建议时把原本为空的服务器条目登录地址
	// 记为识别时实际用过的地址后，给页面显示的说明。
	LoginAddressNotices []string
}

// TopologyOrganizer 是机器地图自动整理的唯一入口。单机与中心机由适
// 配层实现；电脑不提供，相关路由也不注册。整理任务保存在进程内存
// 里：重启后没有进行中的任务，已完成的建议也一并消失。
type TopologyOrganizer interface {
	// StartTopologyOrganize 发起一轮整理；已有整理在进行时直接返回，
	// 同一时间只有一轮。
	StartTopologyOrganize(source TopologyWriteSource) error
	// TopologyOrganizeRound 返回进行中或最近一轮的进度；没有轮次时返
	// 回 nil。
	TopologyOrganizeRound() (*TopologyOrganizeRoundView, error)
	// CancelTopologyOrganize 取消进行中的整理。
	CancelTopologyOrganize() error
	// TopologyOrganizeResult 返回最近一轮的结果页数据；没有结果时返回
	// nil。
	TopologyOrganizeResult() (*TopologyOrganizeResultView, error)
	// TopologyOrganizePending 表示上次整理的建议还没处理。
	TopologyOrganizePending() (bool, error)
	// ApplyTopologyOrganizeSuggestions 应用结果页勾选的建议。
	ApplyTopologyOrganizeSuggestions(selection TopologySuggestionSelection, source TopologyWriteSource) (TopologyOrganizeApplyResult, error)
	// ApplyTopologySuggestions 直接应用给定建议；登记问题的一键修正使
	// 用它。
	ApplyTopologySuggestions(suggestions []models.NetworkSuggestion, source TopologyWriteSource) (TopologyOrganizeApplyResult, error)
	// 登记问题的「不再提示」存储在设置表里。
	TopologyDismissedIssueIDs() ([]string, error)
	DismissTopologyIssue(issueID string) error
	RestoreTopologyIssue(issueID string) error
}

// handleMachineMapOrganizeStart 发起自动整理并跳转进度页。
func (h *handler) handleMachineMapOrganizeStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "自动整理只接受 POST 请求。")
		return
	}
	if err := h.cfg.TopologyOrganizer.StartTopologyOrganize(TopologyWriteSource{
		RemoteAddress: remoteIP(r),
	}); err != nil {
		h.logError(r, "发起自动整理", err)
		h.renderError(w, r, http.StatusInternalServerError, "自动整理发起失败", "自动整理发起失败，请稍后重试。")
		return
	}
	http.Redirect(w, r, topologyOrganizeRoundPath, http.StatusSeeOther)
}

// handleMachineMapOrganizeRound 渲染自动整理进度页；进行中每秒刷新。
func (h *handler) handleMachineMapOrganizeRound(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "整理进度页只接受 GET 请求。")
		return
	}
	view, err := h.cfg.TopologyOrganizer.TopologyOrganizeRound()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取整理进度失败", "读取整理进度失败，请稍后重试。")
		return
	}
	h.renderPage(w, r, http.StatusOK, "machine-map-round.tmpl", pageData{
		Title: "自动整理进度", MachineMapRound: view, MachineMapPage: true,
	})
}

// handleMachineMapOrganizeCancel 取消进行中的整理。
func (h *handler) handleMachineMapOrganizeCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "取消整理只接受 POST 请求。")
		return
	}
	if err := h.cfg.TopologyOrganizer.CancelTopologyOrganize(); err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "取消整理失败", "取消整理失败，请稍后重试。")
		return
	}
	http.Redirect(w, r, topologyOrganizeRoundPath, http.StatusSeeOther)
}

// handleMachineMapOrganizeResult 渲染自动整理结果页。
func (h *handler) handleMachineMapOrganizeResult(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "整理结果页只接受 GET 请求。")
		return
	}
	view, err := h.cfg.TopologyOrganizer.TopologyOrganizeResult()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取整理结果失败", "读取整理结果失败，请稍后重试。")
		return
	}
	if view == nil {
		http.Redirect(w, r, topologyPath, http.StatusSeeOther)
		return
	}
	h.renderPage(w, r, http.StatusOK, "machine-map-result.tmpl", pageData{
		Title: "自动整理结果", MachineMapResult: view, MachineMapPage: true,
	})
}

// handleMachineMapOrganizeApply 应用结果页勾选的建议。
func (h *handler) handleMachineMapOrganizeApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "登记建议只接受 POST 请求。")
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderError(w, r, http.StatusBadRequest, "表单无效", "表单内容无法读取，请刷新页面后重试。")
		return
	}
	selection := TopologySuggestionSelection{
		IDs:           r.PostForm["suggestion"],
		NetworkNames:  map[string]string{},
		NetworkSites:  map[string]string{},
		NetworkPlaces: map[string]string{},
	}
	for key, values := range r.PostForm {
		switch {
		case strings.HasPrefix(key, "network_name_"):
			id := strings.TrimPrefix(key, "network_name_")
			if len(values) > 0 {
				selection.NetworkNames[id] = strings.TrimSpace(values[0])
			}
		case strings.HasPrefix(key, "network_site_"):
			id := strings.TrimPrefix(key, "network_site_")
			if len(values) > 0 {
				selection.NetworkSites[id] = strings.TrimSpace(values[0])
			}
		case strings.HasPrefix(key, "network_place_"):
			id := strings.TrimPrefix(key, "network_place_")
			if len(values) > 0 {
				selection.NetworkPlaces[id] = strings.TrimSpace(values[0])
			}
		}
	}
	if len(selection.IDs) == 0 {
		h.renderError(w, r, http.StatusBadRequest, "没有勾选建议", "请至少勾选一条建议后再登记。")
		return
	}
	result, err := h.cfg.TopologyOrganizer.ApplyTopologyOrganizeSuggestions(
		selection, TopologyWriteSource{RemoteAddress: remoteIP(r)},
	)
	if err != nil {
		h.renderMachineMapApplyErrorWithSelection(w, r, err, selection)
		return
	}
	location := topologyPath + "?notice=applied&count=" + strconv.Itoa(result.Applied)
	if result.Skipped > 0 {
		location += "&skipped=" + strconv.Itoa(result.Skipped)
		titles := result.SkippedTitles
		if len(titles) > 3 {
			titles = titles[:3]
		}
		for _, title := range titles {
			if strings.TrimSpace(title) != "" {
				location += "&skipped_title=" + url.QueryEscape(title)
			}
		}
	}
	if result.SkippedLinks > 0 {
		location += "&skipped_links=" + strconv.Itoa(result.SkippedLinks)
	}
	if result.LocalDeviceError != "" {
		location += "&local_error=" + url.QueryEscape(result.LocalDeviceError)
	}
	for _, notice := range result.LoginAddressNotices {
		if strings.TrimSpace(notice) != "" {
			location += "&login_address=" + url.QueryEscape(notice)
		}
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
}

// renderMachineMapApplyErrorWithSelection 在应用失败时回到结果页，保留
// 使用者刚才的勾选、网络名字与地点，并在页首说明一条都没有登记的原因
// 与下一步。
func (h *handler) renderMachineMapApplyErrorWithSelection(
	w http.ResponseWriter, r *http.Request, err error, selection TopologySuggestionSelection,
) {
	var invalid *TopologyInvalidInputError
	if errors.As(err, &invalid) {
		h.renderError(w, r, http.StatusBadRequest, "建议没有登记", invalid.Message)
		return
	}
	view, viewErr := h.cfg.TopologyOrganizer.TopologyOrganizeResult()
	if viewErr != nil || view == nil {
		h.renderMachineMapApplyError(w, r, err)
		return
	}
	applySelectionToResultView(view, selection)
	failure := store.ExplainNetworkSuggestionApplyError(err)
	status := http.StatusBadRequest
	if failure.RegistrationChanged {
		status = http.StatusConflict
	}
	applyError := &TopologyApplyErrorView{
		Suggestion: failure.SuggestionTitle,
		Reason:     failure.Reason,
		Action:     failure.Action,
	}
	if failure.Internal {
		h.logError(r, "应用登记建议", err)
		status = http.StatusInternalServerError
		applyError = &TopologyApplyErrorView{
			Reason: "登记建议失败，请稍后重试。",
			Action: "请稍后重试；如果一直失败，请查看服务器日志。",
		}
	}
	if failure.OccupiedByDevice != "" {
		if title := findRemoveSuggestionTitle(view, failure); title != "" {
			applyError.Action = "先勾上“" + title + "”，或取消这一条。"
		}
	}
	view.ApplyError = applyError
	h.renderPage(w, r, status, "machine-map-result.tmpl", pageData{
		Title: "自动整理结果", MachineMapResult: view, MachineMapPage: true,
	})
}

// applySelectionToResultView 把表单里刚才的勾选、新建网络名字与地点写回
// 结果页数据，供失败后原样重显示。
func applySelectionToResultView(view *TopologyOrganizeResultView, selection TopologySuggestionSelection) {
	selected := make(map[string]bool, len(selection.IDs))
	for _, id := range selection.IDs {
		selected[id] = true
	}
	update := func(item *TopologySuggestionItemView) {
		item.Checked = selected[item.ID]
		if !item.IsCreateNetwork {
			return
		}
		if name := strings.TrimSpace(selection.NetworkNames[item.ID]); name != "" {
			item.NewNetworkName = name
		}
		if place, ok := selection.NetworkPlaces[item.ID]; ok {
			item.PlaceName = strings.TrimSpace(place)
			if item.PlaceName != "" {
				item.CreateSiteName = item.PlaceName
			}
			return
		}
		site := strings.TrimSpace(selection.NetworkSites[item.ID])
		if site == "" {
			return
		}
		if name, isNew := strings.CutPrefix(site, "new:"); isNew {
			item.CreateSiteName = name
			item.PlaceName = name
			item.CreateSiteSelected = true
			item.SelectedSiteID = ""
		} else {
			item.CreateSiteSelected = false
			item.SelectedSiteID = site
		}
	}
	updateSection := func(section *TopologySuggestionSectionView) {
		for index := range section.CreateItems {
			update(&section.CreateItems[index])
		}
		for rowIndex := range section.MachineRows {
			for itemIndex := range section.MachineRows[rowIndex].Items {
				update(&section.MachineRows[rowIndex].Items[itemIndex])
			}
		}
	}
	updateSection(&view.Checked)
	updateSection(&view.Unchecked)
}

// findRemoveSuggestionTitle 找与地址冲突对应的「去掉」建议标题。
func findRemoveSuggestionTitle(view *TopologyOrganizeResultView, failure store.NetworkSuggestionApplyFailure) string {
	for _, section := range []*TopologySuggestionSectionView{&view.Checked, &view.Unchecked} {
		for _, item := range section.CreateItems {
			if matchRemoveItem(item, failure) {
				return item.Title
			}
		}
		for _, row := range section.MachineRows {
			for _, item := range row.Items {
				if matchRemoveItem(item, failure) {
					return item.Title
				}
			}
		}
	}
	return ""
}

func matchRemoveItem(item TopologySuggestionItemView, failure store.NetworkSuggestionApplyFailure) bool {
	if item.Kind != string(models.SuggestionRemoveAddress) {
		return false
	}
	if strings.TrimSpace(item.OldAddress) != strings.TrimSpace(failure.Address) {
		return false
	}
	if item.OldNetworkName != failure.NetworkName {
		return false
	}
	return item.DeviceName == failure.OccupiedByDevice
}
