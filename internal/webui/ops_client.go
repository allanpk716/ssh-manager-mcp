package webui

import (
	"fmt"
	"net/http"
	"strings"
	"time"
)

// OpsClientInstance 是客户端页实例列表的一行展示数据。
type OpsClientInstance struct {
	Name             string
	DisplayName      string
	SnapshotAge      time.Duration
	HasSnapshot      bool
	Complete         bool
	MissingMaterials []string
}

// SnapshotAgeText 返回实例列表中的快照年龄文案。
func (i OpsClientInstance) SnapshotAgeText() string {
	if !i.HasSnapshot {
		return "还没有数据"
	}
	return relativeTimeText(time.Now().Add(-i.SnapshotAge), time.Now())
}

// MissingMaterialsText 返回缺少材料的文案；材料齐全时返回空串。
func (i OpsClientInstance) MissingMaterialsText() string {
	if len(i.MissingMaterials) == 0 {
		return ""
	}
	values := make([]string, 0, len(i.MissingMaterials))
	for _, value := range i.MissingMaterials {
		switch value {
		case "快照":
			values = append(values, "本地数据")
		case "快照元数据":
			values = append(values, "更新记录")
		default:
			values = append(values, value)
		}
	}
	return strings.Join(values, "、")
}

// OpsClientStatus 是客户端页顶部的连接状态展示数据。
type OpsClientStatus struct {
	Instance               string
	InstanceDisplay        string
	AuthorityURL           string
	CertificateFingerprint string
	Profile                string
	ServerCount            int
	PulledAt               time.Time
	SnapshotRevision       int64
	RecommendedVersion     string
	ReadError              string
}

// OpsClientSyncError 是 Web 窄接口返回的立即同步失败分类。
type OpsClientSyncError struct {
	Kind    string
	Message string
}

func (e *OpsClientSyncError) Error() string { return e.Text() }

// Text 返回按现有错误分类整理后的中文提示。
func (e *OpsClientSyncError) Text() string {
	switch e.Kind {
	case "unreachable":
		return "连不上中心机：" + e.Message
	case "device_code_revoked":
		return "中心机已经不承认这台电脑，请重新加入：" + e.Message
	case "certificate_fingerprint":
		return "主机密钥指纹不一致，已停止连接：" + e.Message
	default:
		if e.Message == "" {
			return "立即同步失败。"
		}
		return e.Message
	}
}

const (
	opsClientPath         = "/ui/ops/client"
	opsClientSyncPath     = "/ui/ops/client/sync"
	opsClientInstancePath = "/ui/ops/client/instance"
)

// handleOpsClient 渲染客户端页：连接状态、实例列表、立即同步与实例切换。
func (h *handler) handleOpsClient(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != opsClientPath || h.cfg.Role != RoleClient || h.cfg.Ops == nil ||
		!h.caps.CanUseClientOps {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "连接详情页只接受 GET 请求。")
		return
	}
	data, response := h.renderOpsClientPage(w, r, "", "")
	if response {
		return
	}
	h.renderPage(w, r, http.StatusOK, "client.tmpl", data)
}

// renderOpsClientPage 读取客户端页数据。读取失败时输出错误页并返回 response=true。
func (h *handler) renderOpsClientPage(w http.ResponseWriter, r *http.Request, notice, errorMessage string) (pageData, bool) {
	instance := h.requestClientInstance(r)
	instances, err := h.cfg.Ops.ListClientInstances()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取电脑数据失败", "读取电脑数据失败，请稍后重试。")
		return pageData{}, true
	}
	for index := range instances {
		instances[index].DisplayName = clientInstanceDisplay(instances[index].Name)
	}
	clientStatus, err := h.cfg.Ops.ClientStatus(instance)
	if err != nil {
		clientStatus = OpsClientStatus{Instance: instance, InstanceDisplay: clientInstanceDisplay(instance), ReadError: plainClientErrorText(err.Error())}
	} else {
		clientStatus.InstanceDisplay = clientInstanceDisplay(instance)
	}
	data := pageData{
		Title: "连接详情", OpsClientStatus: &clientStatus, OpsClientInstances: instances,
		OpsClientNotice: notice, OpsClientError: errorMessage,
	}
	return data, false
}

// handleOpsClientInstance 只切换当前浏览器会话里的实例；成功后由运维窄接口写实例
// 本机审计，再更新会话内存值，不写任何持久默认实例。
func (h *handler) handleOpsClientInstance(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != opsClientInstancePath || h.cfg.Role != RoleClient || h.cfg.Ops == nil ||
		!h.caps.CanUseClientOps {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "切换电脑数据只接受 POST 请求。")
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderError(w, r, http.StatusBadRequest, "切换电脑数据失败", "表单无法解析，请刷新页面后重试。")
		return
	}
	target := r.PostFormValue("instance")
	from := h.requestClientInstance(r)
	if err := h.cfg.Ops.SwitchClientInstance(from, target, remoteIP(r)); err != nil {
		data, response := h.renderOpsClientPage(w, r, "", plainClientErrorText(err.Error()))
		if response {
			return
		}
		h.renderPage(w, r, http.StatusBadRequest, "client.tmpl", data)
		return
	}
	h.setSessionClientInstance(r, target)
	http.Redirect(w, r, opsClientPath, http.StatusSeeOther)
}

// handleOpsClientSync 处理立即同步，并回到来源页面。
func (h *handler) handleOpsClientSync(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != opsClientSyncPath || h.cfg.Role != RoleClient || h.cfg.Ops == nil ||
		!h.caps.CanUseClientOps {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "立即同步只接受 POST 请求。")
		return
	}
	instance := h.requestClientInstance(r)
	status, err := h.cfg.Ops.SyncClient(instance, remoteIP(r))
	if err != nil {
		message := "立即同步失败，请稍后重试。"
		var syncErr *OpsClientSyncError
		if asOpsClientSyncError(err, &syncErr) {
			message = plainClientErrorText(syncErr.Text())
		}
		returnTo := safeReturnPath(r.PostFormValue("return_to"), opsClientPath, "/ui/")
		if returnTo == listPath {
			view, viewErr := h.buildClientHomeView(r)
			if viewErr == nil {
				view.SyncError = message
				if clientSyncNeedsRejoin(err) {
					view.NeedsRejoin = true
					view.RejoinTitle, view.RejoinDetail = clientRejoinText(err)
				}
				h.renderPage(w, r, http.StatusBadRequest, "client-home.tmpl", pageData{
					Title: "主页", ClientHome: view,
				})
				return
			}
		}
		data, response := h.renderOpsClientPage(w, r, "", message)
		if response {
			return
		}
		h.renderPage(w, r, http.StatusBadRequest, "client.tmpl", data)
		return
	}
	notice := fmt.Sprintf("已更新：资料版本 %d，%d 台服务器。", status.SnapshotRevision, status.ServerCount)
	data, response := h.renderOpsClientPage(w, r, notice, "")
	if response {
		return
	}
	returnTo := safeReturnPath(r.PostFormValue("return_to"), opsClientPath, "/ui/")
	if returnTo != opsClientPath {
		http.Redirect(w, r, returnTo, http.StatusSeeOther)
		return
	}
	h.renderPage(w, r, http.StatusOK, "client.tmpl", data)
}

// asOpsClientSyncError 是错误类型判断的薄封装，保持处理器文件不直接引用错误包。
func asOpsClientSyncError(err error, target **OpsClientSyncError) bool {
	if cast, ok := err.(*OpsClientSyncError); ok {
		*target = cast
		return true
	}
	return false
}

// clientInstanceDisplay 把空名称转换成面向用户的「这台电脑」。
func clientInstanceDisplay(instance string) string {
	if instance == "" {
		return "这台电脑"
	}
	return instance
}

// plainClientErrorText removes internal role names from messages that are
// safe to show to a non-technical owner.
func plainClientErrorText(value string) string {
	replacements := [][2]string{
		{"客户端实例", "这台电脑"},
		{"实例", "电脑数据"},
		{"权威端", "中心机"},
		{"快照", "本地数据"},
		{"配对", "加入"},
	}
	for _, replacement := range replacements {
		value = strings.ReplaceAll(value, replacement[0], replacement[1])
	}
	return value
}

// clientTechnicalDetailText keeps the original error text for the folded
// technical-details area. The main prompt keeps using plainClientErrorText.
func clientTechnicalDetailText(value string) string {
	return strings.TrimSpace(value)
}

func clientSyncNeedsRejoin(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "quarantined") || strings.Contains(message, "revoked") ||
		strings.Contains(message, "401") || strings.Contains(message, "403") ||
		strings.Contains(message, "forbidden") || strings.Contains(message, "offline")
}
