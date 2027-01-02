package webui

import (
	"fmt"
	"net/http"
)

const (
	morePath              = "/ui/more/"
	locationsNetworksPath = "/ui/more/locations-networks/"
)

// moreView 是“更多”菜单页的展示数据：每组入口的右侧摘要在这里一次算
// 好，模板只负责排版；读取单项摘要失败时显示固定提示，不影响其余入口。
type moreView struct {
	SoftwareInventorySummary string
	// MachineMapSummary 是「机器地图」行的右侧摘要，例如
	// 「23 台机器 · 5 个网络 · 7 处要看一下」。
	MachineMapSummary string
	BackupSummary     string
}

// registerMoreRoutes 注册“更多”菜单页与地点网络管理页。客户端只注册只读
// 入口；地点与网络的写路由在提供拓扑写来源时才注册。
func (h *handler) registerMoreRoutes() {
	h.mux.HandleFunc(morePath, h.requireSession(h.handleMorePage))
	h.registerLocationsNetworksRoutes()
}

// handleMorePage 渲染“更多”菜单。
func (h *handler) handleMorePage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != morePath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "“更多”菜单只接受 GET 请求。")
		return
	}
	view, err := h.buildMoreView(r)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取菜单数据失败", "读取菜单数据失败，请稍后重试。")
		return
	}
	page := "more.tmpl"
	if h.cfg.Role == RoleClient {
		page = "client-more.tmpl"
	}
	h.renderPage(w, r, http.StatusOK, page, pageData{Title: "更多", More: view})
}

// buildMoreView 汇总各菜单行的右侧摘要；单项来源失败只影响本行摘要。
func (h *handler) buildMoreView(r *http.Request) (*moreView, error) {
	view := &moreView{}
	if h.cfg.SoftwareInventory != nil && h.caps.ShowSoftwareInventoryArea {
		todos, err := h.cfg.SoftwareInventory.SoftwareInventoryTodos()
		switch {
		case err != nil:
			view.SoftwareInventorySummary = "读取失败"
		default:
			count := len(todos.PendingExposure) + len(todos.UnidentifiedProcesses) +
				len(todos.Mismatches) + len(todos.StaleDevices)
			if count == 0 {
				view.SoftwareInventorySummary = "没有需要处理的内容"
			} else {
				view.SoftwareInventorySummary = fmt.Sprintf("%d 项需要处理", count)
			}
		}
	}
	if h.cfg.Topology != nil && h.caps.ShowTopologyArea {
		data, err := h.cfg.Topology.Topology(h.requestClientInstance(r), "")
		switch {
		case err != nil:
			view.MachineMapSummary = "读取失败"
		default:
			view.MachineMapSummary = fmt.Sprintf("%d 台机器 · %d 个网络",
				len(data.Devices), len(data.Networks))
			if issueCount := h.machineMapIssueCount(r, data); issueCount > 0 {
				view.MachineMapSummary += fmt.Sprintf(" · %d 处要看一下", issueCount)
			}
		}
	}
	if h.cfg.Ops != nil && h.caps.CanManageBackups {
		status, err := h.cfg.Ops.BackupStatus()
		switch {
		case err != nil:
			view.BackupSummary = "读取失败"
		case status.HasLatest:
			view.BackupSummary = "最近备份：" + status.LatestTime.Local().Format("2006-01-02 15:04")
		default:
			view.BackupSummary = "尚无备份"
		}
	}
	return view, nil
}

// machineMapIssueCount 统计还没被「不再提示」的登记问题数量。
func (h *handler) machineMapIssueCount(r *http.Request, data *TopologyData) int {
	if h.cfg.TopologyIssues == nil {
		return 0
	}
	issues, _, err := h.machineMapIssues(r, data)
	if err != nil {
		return 0
	}
	return len(issues)
}
