package webui

import (
	"net/http"
	"strconv"
)

const (
	opsClientAuditPath = "/ui/ops/client-audit"
	opsClientAuditPage = 100
)

// handleOpsClientAudit 渲染电脑上的本机操作记录，按当前浏览器会话中的实例
// 读取本机审计日志文件。
func (h *handler) handleOpsClientAudit(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != opsClientAuditPath || h.cfg.Role != RoleClient || h.cfg.Ops == nil ||
		!h.caps.CanQueryClientAudit {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "本机操作记录页只接受 GET 请求。")
		return
	}
	view, query, err := parseOpsAuditFilter(r.URL.Query(), h.cfg.now())
	if err != nil {
		h.renderError(w, r, http.StatusBadRequest, "查询条件有误", err.Error())
		return
	}
	instance := h.requestClientInstance(r)
	query.Limit = opsClientAuditPage + 1
	rows, err := h.cfg.Ops.QueryClientAudit(instance, query)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取本机操作记录失败", "读取本机操作记录失败，请稍后重试。")
		return
	}
	hasMore := len(rows) > opsClientAuditPage
	if hasMore {
		rows = rows[:opsClientAuditPage]
	}
	options := &OpsAuditFilterOptions{}
	serverNames := map[string]string{}
	if servers, serverErr := h.cfg.Servers.Servers(instance); serverErr == nil {
		for _, server := range servers {
			serverNames[server.ID] = server.Name
			options.Servers = append(options.Servers, OpsAuditOption{Value: server.ID, Label: server.Name})
		}
	}
	for i := range rows {
		if rows[i].ProjectID != "" && rows[i].ProjectName == "" {
			rows[i].ProjectName = "AI 助手"
		}
		if rows[i].ServerID != "" {
			if name := serverNames[rows[i].ServerID]; name != "" {
				rows[i].ServerName = name
			} else {
				rows[i].ServerName = "已不能用的服务器"
			}
		}
		if rows[i].ProjectID != "" {
			options.Assistants = append(options.Assistants, OpsAuditOption{Value: rows[i].ProjectID, Label: rows[i].ProjectDisplay()})
		}
	}
	options.Assistants = uniqueOpsAuditOptions(options.Assistants)
	options.Servers = uniqueOpsAuditOptions(options.Servers)
	olderPath := ""
	if hasMore && len(rows) > 0 {
		values := opsAuditFilterValues(view)
		values.Set("before", strconv.FormatInt(rows[len(rows)-1].ID, 10))
		olderPath = opsClientAuditPath + "?" + values.Encode()
	}
	page := "client-audit.tmpl"
	if isFragmentRequest(r) {
		page = "audit-results.tmpl"
	}
	h.renderPage(w, r, http.StatusOK, page, pageData{
		Title: "操作记录", OpsAuditRows: rows, OpsAuditFilterOptions: options,
		OpsAuditFilter: view, OpsAuditHasMore: hasMore, OpsAuditOlderPath: olderPath,
		OpsClientAuditRows: rows, OpsClientInstance: instance, OpsAuditServerIDDetail: true,
	})
}
