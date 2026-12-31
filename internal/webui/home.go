package webui

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// HomeTask 是主页「待你处理」里的一张卡片。
type HomeTask struct {
	Title    string
	Detail   string
	Href     string
	Priority bool
}

// HomeRecentChange 是主页最近变化时间线中的一行。
type HomeRecentChange struct {
	TimeText string
	Summary  string
}

// HomeStandaloneStep 是单机主页「三步开始用」中的一步。
type HomeStandaloneStep struct {
	Number      string
	Title       string
	Description string
	Href        string
	Status      string
	Example1    string
	Example2    string
}

// ClientHomeView is the home page for a computer that joined a center machine.
type ClientHomeView struct {
	ComputerName          string
	CenterAddress         string
	CenterAddressDisplay  string
	UpdatedText           string
	NeedsRejoin           bool
	RejoinTitle           string
	RejoinDetail          string
	SyncError             string
	TechnicalDetail       string
	NeedsAssistant        bool
	NeedsAssistantTrial   bool
	AssistantExample1     string
	AssistantExample2     string
	AssistantNoServerHint bool
	Servers               []ServerListEntry
	ServerCount           int
	ServersAvailable      bool
	RecentChanges         []HomeRecentChange
}

// homeView 是主页状态总览的展示数据。
type homeView struct {
	RoleLabel     string
	Tasks         []HomeTask
	ServerCount   int
	AttentionText string
	// ClientsKnown 表示本机角色能否统计客户端实例；客户端角色看不到
	// 权威端的设备码，不能显示误导性的零。
	ClientsKnown  bool
	ClientCount   int
	ProfileCount  int
	RecentChanges []HomeRecentChange
	// StandaloneSteps 只在单机且三步未全部完成时渲染。
	StandaloneSteps []HomeStandaloneStep
	StandaloneDone  bool
	AssistantCount  int
}

// handleHomePage 渲染权威端与回环模式共用的主页状态总览。
func (h *handler) handleHomePage(w http.ResponseWriter, r *http.Request) {
	if h.cfg.Role == RoleClient {
		view, err := h.buildClientHomeView(r)
		if err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "读取主页数据失败", "读取本机加入信息失败，请稍后重试。")
			return
		}
		h.renderPage(w, r, http.StatusOK, "client-home.tmpl", pageData{
			Title: "主页", ClientHome: view,
		})
		return
	}
	view, err := h.buildHomeView(r)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取主页数据失败", "读取服务器、授权或审计数据失败，请稍后重试。")
		return
	}
	title := "状态总览"
	if h.cfg.Role == RoleStandalone {
		title = "主页"
	}
	h.renderPage(w, r, http.StatusOK, "home.tmpl", pageData{Title: title, Home: view})
}

// buildClientHomeView keeps the client home usable even when the local
// read-only copy is missing, expired, or quarantined: those cases show the
// rejoin action instead of a generic error page.
func (h *handler) buildClientHomeView(r *http.Request) (*ClientHomeView, error) {
	instance := h.requestClientInstance(r)
	view := &ClientHomeView{ComputerName: clientInstanceDisplay(instance)}
	var status OpsClientStatus
	if h.cfg.Ops == nil {
		view.NeedsRejoin = true
		view.RejoinTitle = "这台电脑还没有加入中心机。"
		view.RejoinDetail = "请让管理员在中心机页面打开「电脑 → 让一台电脑加入」，然后回到这里重新加入。"
	} else {
		loaded, err := h.cfg.Ops.ClientStatus(instance)
		if err == nil {
			status = loaded
		} else {
			status = OpsClientStatus{Instance: instance, ReadError: err.Error()}
		}
		view.ComputerName = clientInstanceDisplay(status.Instance)
		view.CenterAddress = status.AuthorityURL
		view.CenterAddressDisplay = joinAddressHostAndPort(status.AuthorityURL)
		view.UpdatedText = relativeTimeText(status.PulledAt, h.cfg.now())
	}

	servers, serverErr := h.cfg.Servers.ServerList(instance, false)
	if serverErr != nil {
		view.NeedsRejoin = true
		view.RejoinTitle, view.RejoinDetail = clientRejoinText(serverErr)
		view.TechnicalDetail = joinTechnicalDetail(serverErr)
	} else {
		view.Servers = servers
		view.ServerCount = len(servers)
		view.ServersAvailable = true
	}
	if status.ReadError != "" {
		title, detail := clientRejoinText(errors.New(status.ReadError))
		view.NeedsRejoin = true
		view.RejoinTitle, view.RejoinDetail = title, detail
		if view.TechnicalDetail == "" {
			view.TechnicalDetail = plainClientErrorText(status.ReadError)
		}
	}
	agentTried := false
	if h.cfg.Ops != nil && h.caps.CanQueryClientAudit {
		rows, auditErr := h.cfg.Ops.QueryClientAudit(instance, 20)
		if auditErr == nil {
			view.RecentChanges = homeRecentChangesForRole(h.cfg.Role, rows[:min(len(rows), 5)])
			if title, detail, found := recentClientAuthorizationFailure(rows); found {
				view.NeedsRejoin = true
				view.RejoinTitle, view.RejoinDetail = title, detail
			}
			for _, row := range rows {
				if row.Source == "agent" || row.ProjectName != "" {
					agentTried = true
					break
				}
			}
		}
	}
	assistantConfigured := false
	if h.cfg.ClientAssistantState != nil {
		configured, err := h.cfg.ClientAssistantState.AssistantConfigured(instance)
		if err != nil {
			h.logError(r, "读取 AI 助手配置状态", err)
		} else {
			assistantConfigured = configured
		}
	}
	if !agentTried && !assistantConfigured {
		view.NeedsAssistant = true
	} else if !agentTried {
		view.NeedsAssistantTrial = true
		view.AssistantExample1 = "列出我可以用的服务器"
		if view.ServerCount > 0 {
			view.AssistantExample2 = "看看 " + view.Servers[0].Name + " 的磁盘还剩多少"
		} else {
			view.AssistantNoServerHint = true
		}
	}
	return view, nil
}

func recentClientAuthorizationFailure(rows []OpsAuditRow) (string, string, bool) {
	for _, row := range rows {
		if row.Action != "cache.pull" || row.Status == "ok" {
			continue
		}
		message := strings.ToLower(row.Command)
		switch {
		case strings.Contains(message, "quarantined"), strings.Contains(message, "revoked"),
			strings.Contains(message, "401"), strings.Contains(message, "device code"):
			return "中心机已经不承认这台电脑了。", "请重新加入中心机；加入成功后会得到新的授权。", true
		case strings.Contains(message, "403"), strings.Contains(message, "forbidden"):
			return "中心机拒绝了这台电脑的访问。", "请重新加入中心机，或让管理员在「电脑」页检查这台电脑的授权。", true
		case strings.Contains(message, "offline"), strings.Contains(message, "expired"):
			return "这台电脑离线太久，本地数据已经不能用了。", "请重新加入中心机，然后马上更新一次。", true
		}
	}
	return "", "", false
}

func clientRejoinText(err error) (string, string) {
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "quarantined"), strings.Contains(message, "revoked"),
		strings.Contains(message, "401"), strings.Contains(message, "device code"):
		return "中心机已经不承认这台电脑了。", "请重新加入中心机；加入成功后会得到新的授权。"
	case strings.Contains(message, "403"), strings.Contains(message, "forbidden"):
		return "中心机拒绝了这台电脑的访问。", "请重新加入中心机，或让管理员在「电脑」页检查这台电脑的授权。"
	case strings.Contains(message, "offline"), strings.Contains(message, "expired"):
		return "这台电脑离线太久，本地数据已经不能用了。", "请重新加入中心机，然后马上更新一次。"
	case strings.Contains(message, "not exist"), strings.Contains(message, "missing"), strings.Contains(message, "不存在"):
		return "本机找不到加入中心机时生成的文件。", "请重新加入中心机；如果仍失败，请让管理员检查中心机。"
	default:
		return "本机读取加入信息失败。", "请重新加入中心机；如果仍失败，请把技术细节发给管理员。"
	}
}

func relativeTimeText(value time.Time, now time.Time) string {
	if value.IsZero() {
		return "还没有更新过"
	}
	duration := now.Sub(value)
	switch {
	case duration < time.Minute:
		return "刚刚"
	case duration < time.Hour:
		return strconv.Itoa(int(duration.Minutes())) + " 分钟前"
	case duration < 24*time.Hour:
		return strconv.Itoa(int(duration.Hours())) + " 小时前"
	default:
		return strconv.Itoa(int(duration.Hours()/24)) + " 天前"
	}
}

func (h *handler) buildHomeView(r *http.Request) (*homeView, error) {
	view := &homeView{RoleLabel: h.caps.RoleLabel}
	view.ClientsKnown = h.caps.HasPairingAndDeviceCodes
	servers, err := h.cfg.Servers.ServerList(h.requestClientInstance(r), false)
	if err != nil {
		return nil, err
	}
	view.ServerCount = len(servers)
	attentionCount := 0
	attentionNames := make([]string, 0, 2)
	for _, server := range servers {
		reasons := server.AttentionReasons
		if h.cfg.Role == RoleStandalone {
			reasons = standaloneListEntryAttentionReasons(reasons, server.ConnectionTest)
		}
		if len(reasons) == 0 {
			continue
		}
		attentionCount++
		if len(attentionNames) < 2 {
			attentionNames = append(attentionNames, server.Name)
		}
	}
	if attentionCount > 0 {
		view.AttentionText = homeCountText(attentionCount, "台服务器需要注意")
		view.Tasks = append(view.Tasks, HomeTask{
			Title:  view.AttentionText,
			Detail: strings.Join(attentionNames, "、") + " 需要补齐信息",
			Href:   "/ui/servers/?attention=1",
		})
	}

	if h.cfg.Role == RoleServer && h.cfg.Access != nil {
		pairings, err := h.cfg.Access.ListPairingRequests()
		if err != nil {
			return nil, err
		}
		pendingNames := make([]string, 0, len(pairings))
		for _, pairing := range pairings {
			if pairing.State == "pending" {
				pendingNames = append(pendingNames, pairing.Name)
			}
		}
		if len(pendingNames) > 0 {
			view.Tasks = append([]HomeTask{{
				Title:    homeCountText(len(pendingNames), "个配对请求待审批"),
				Detail:   pendingNames[0] + " 请求接入，等待你确认",
				Href:     "/ui/clients/pairing",
				Priority: true,
			}}, view.Tasks...)
		}
		clients, err := h.cfg.Access.ListClients()
		if err != nil {
			return nil, err
		}
		for _, client := range clients {
			if !client.Revoked {
				view.ClientCount++
			}
		}
	}
	var profiles []AccessProfileSummary
	if h.cfg.Access != nil && h.caps.CanManageProfiles {
		profiles, err = h.cfg.Access.ListProfiles()
		if err != nil {
			return nil, err
		}
		view.ProfileCount = len(profiles)
	}
	if h.cfg.Role == RoleStandalone && h.cfg.Access != nil {
		projects, err := h.cfg.Access.ListProjects(true)
		if err != nil {
			return nil, err
		}
		activeProjects := make([]AccessProjectSummary, 0, len(projects))
		for _, project := range projects {
			if project.Status == "active" {
				activeProjects = append(activeProjects, project)
				view.AssistantCount++
			}
		}
		steps, err := h.standaloneHomeSteps(servers, profiles, activeProjects, projects)
		if err != nil {
			return nil, err
		}
		view.StandaloneSteps = steps
		view.StandaloneDone = len(steps) == 0
	}
	if missingSecrets, missingShares := h.missingSecretNoteCount(), h.missingShareNoteCount(); missingSecrets > 0 || missingShares > 0 {
		details := make([]string, 0, 2)
		if missingSecrets > 0 {
			details = append(details, homeCountText(missingSecrets, "个机密项"))
		}
		if missingShares > 0 {
			details = append(details, homeCountText(missingShares, "个共享存储"))
		}
		view.Tasks = append(view.Tasks, HomeTask{
			Title:  homeCountText(missingSecrets+missingShares, "个资源缺备注"),
			Detail: strings.Join(details, "、") + "缺备注，agent 无法判断用途",
			Href:   "/ui/authorization/",
		})
	}
	if h.cfg.Ops != nil && h.caps.CanQueryVaultAudit {
		rows, err := h.cfg.Ops.QueryAudit(OpsAuditQuery{Limit: h.homeAuditLimit()})
		if err != nil {
			return nil, err
		}
		view.RecentChanges = homeRecentChangesForRole(h.cfg.Role, rows)
		return view, nil
	}
	if h.cfg.Ops != nil && h.caps.CanQueryClientAudit {
		rows, err := h.cfg.Ops.QueryClientAudit(h.requestClientInstance(r), 5)
		if err != nil {
			return nil, err
		}
		view.RecentChanges = homeRecentChangesForRole(h.cfg.Role, rows)
	}
	return view, nil
}

// standaloneHomeSteps 计算单机三步引导。第三步不能只按来源 agent 过滤：
// 现有 MCP 工具大多只写项目标识符、不写来源。这里按项目标识符查询，再排
// 除 project.* 生命周期动作与命令行、Web UI 来源，剩下的就是项目令牌发起
// 的工具操作；这不改变 MCP 侧审计行为。
func (h *handler) standaloneHomeSteps(
	servers []ServerListEntry, profiles []AccessProfileSummary,
	activeProjects, allProjects []AccessProjectSummary,
) ([]HomeStandaloneStep, error) {
	serverDone := len(servers) > 0
	profileByID := make(map[string]AccessProfileSummary, len(profiles))
	for _, profile := range profiles {
		profileByID[profile.ID] = profile
	}
	assistantDone := false
	for _, project := range activeProjects {
		if profile, ok := profileByID[project.ProfileID]; ok && len(profile.Servers) > 0 {
			assistantDone = true
			break
		}
	}
	agentTried, err := h.projectTokenHasAuditActivity(allProjects)
	if err != nil {
		return nil, err
	}

	firstServerName := ""
	if serverDone {
		firstServerName = servers[0].Name
	} else {
		firstServerName = "第一台服务器"
	}
	steps := []HomeStandaloneStep{
		{
			Number: "1", Title: "添加服务器",
			Description: "先录入一台服务器。AI 助手之后只能使用你选中的服务器。",
			Href:        "/ui/servers/new",
		},
		{
			Number: "2", Title: "连接 AI 助手",
			Description: "选你在用的 AI 工具，以及它能用哪些服务器。",
			Href:        "/ui/assistants/new",
		},
		{
			Number: "3", Title: "让 AI 试一次",
			Description: "让它查看一次磁盘空间，这里就会显示完成。",
			Example1:    "列出我可以用的服务器",
			Example2:    "看看 " + firstServerName + " 的磁盘还剩多少",
		},
	}
	done := []bool{serverDone, assistantDone, agentTried}
	currentFound := false
	if serverDone && assistantDone && agentTried {
		return nil, nil
	}
	for index, step := range steps {
		switch {
		case done[index]:
			step.Status = "done"
		case !currentFound:
			step.Status = "current"
			currentFound = true
		default:
			step.Status = "not-started"
		}
		steps[index] = step
	}
	return steps, nil
}

// projectTokenHasAuditActivity 判断是否已有项目令牌发起的工具操作。项目
// 生命周期动作虽然带项目标识符，但来源是命令行或 Web UI；MCP 工具操作带
// 项目标识符且来源不是这两类。
func (h *handler) projectTokenHasAuditActivity(projects []AccessProjectSummary) (bool, error) {
	if h.cfg.Ops == nil || !h.caps.CanQueryVaultAudit || len(projects) == 0 {
		return false, nil
	}
	ids := make([]string, 0, len(projects))
	for _, project := range projects {
		ids = append(ids, project.ID)
	}
	rows, err := h.cfg.Ops.QueryAudit(OpsAuditQuery{Projects: ids, Limit: 100})
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if auditRowIsProjectTokenActivity(row) {
			return true, nil
		}
	}
	return false, nil
}

func auditRowIsProjectTokenActivity(row OpsAuditRow) bool {
	return row.ProjectID != "" &&
		!strings.HasPrefix(row.Action, "project.") &&
		row.Source != opsAuditSourceCLI && row.Source != opsAuditSourceWebUI
}

// homeRecentChanges 把审计行换算成主页时间线；优先展示写入时留下的摘要，
// 没有摘要时退回「动作 · 服务器 · 状态」。
var homeAuditActionNames = map[string]string{
	"server.add":          "新增服务器条目",
	"server.edit":         "编辑服务器条目",
	"server.delete":       "删除服务器条目",
	"server.rm":           "删除服务器条目",
	"server.import":       "导入服务器条目",
	"server.connect-test": "测试服务器连接",
	"profile.add":         "新增 Profile",
	"profile.grant":       "调整 Profile 授权",
	"profile.revoke":      "调整 Profile 授权",
	"profile.rm":          "删除 Profile",
	"secret.grant":        "调整机密项授权",
	"secret.allow":        "调整机密项授权",
	"secret-disallow":     "调整机密项授权",
	"share-revoke":        "撤销共享存储",
	"pair.approve":        "批准配对",
	"pair.reject":         "拒绝配对",
	"client.remove":       "移除了一台电脑",
	"client.sync":         "更新了本机数据",
	"cache-token.add":     "添加了一台电脑",
	"cache-token.revoke":  "吊销了一台电脑的授权",
	"cache-token.bind":    "绑定了一台电脑",
	"admin.password_set":  "设置管理员口令",
	"backup.create":       "创建备份",
	"backup.verify":       "校验备份",
	"backup.config":       "修改备份设置",
}

func homeAuditActionName(action string) string {
	if name, ok := homeAuditActionNames[action]; ok {
		return name
	}
	return "系统操作"
}

func homeRecentChanges(rows []OpsAuditRow) []HomeRecentChange {
	changes := make([]HomeRecentChange, 0, len(rows))
	for _, row := range rows {
		summary := row.Command
		if summary == "" {
			summary = homeAuditActionName(row.Action)
			if server := row.ServerDisplay(); server != "无" {
				summary += " · " + server
			}
			if row.Status != "" && row.Status != "ok" {
				summary += " · 状态 " + row.Status
			}
		}
		changes = append(changes, HomeRecentChange{
			TimeText: row.TS.Local().Format("2006-01-02 15:04:05"),
			Summary:  summary,
		})
	}
	return changes
}

// homeAuditLimit 单机多取一些，过滤掉自动建的权限分组后仍能凑满 5 条。
func (h *handler) homeAuditLimit() int {
	if h.cfg.Role == RoleStandalone {
		return 20
	}
	return 5
}

func homeRecentChangesForRole(role Role, rows []OpsAuditRow) []HomeRecentChange {
	if role == RoleStandalone {
		return standaloneHomeRecentChanges(rows)
	}
	return homeRecentChanges(rows)
}

func standaloneHomeRecentChanges(rows []OpsAuditRow) []HomeRecentChange {
	changes := make([]HomeRecentChange, 0, len(rows))
	for _, row := range rows {
		// 连接 AI 助手时自动建的权限分组不单独列出，已有「连接了 AI 助手」一条。
		if strings.HasPrefix(row.Action, "profile.") && strings.HasPrefix(auditSummaryName(row.Command), "AI 助手 · ") {
			continue
		}
		if len(changes) == 5 {
			break
		}
		summary := standaloneAuditSummary(row)
		if row.Status != "" && row.Status != "ok" {
			summary += "（失败）"
		}
		changes = append(changes, HomeRecentChange{
			TimeText: row.TS.Local().Format("2006-01-02 15:04:05"),
			Summary:  summary,
		})
	}
	return changes
}

func standaloneAuditSummary(row OpsAuditRow) string {
	assistant := row.ProjectName
	if assistant == "" {
		assistant = "AI 助手"
	}
	server := row.ServerName
	summaryName := auditSummaryName(row.Command)
	switch row.Action {
	case "server.add":
		return objectPhrase("添加了服务器", standaloneObjectName(summaryName, server))
	case "server.edit":
		return objectPhrase("修改了服务器", standaloneObjectName(summaryName, server))
	case "server.delete", "server.rm":
		return objectPhrase("移除了服务器", standaloneObjectName(summaryName, server))
	case "server.import":
		return objectPhrase("导入了服务器", standaloneObjectName(summaryName, server))
	case "server.connect-test":
		return objectPhrase("测试了服务器", standaloneObjectName(summaryName, server)) + " 的连接"
	case "project.add":
		return objectPhrase("连接了 AI 助手", standaloneObjectName(summaryName, assistant))
	case "project.rotate":
		return objectPhrase("重新生成了 AI 助手", standaloneObjectName(summaryName, assistant)) + " 的配置"
	case "project.disable":
		return objectPhrase("暂停了 AI 助手", standaloneObjectName(summaryName, assistant))
	case "project.enable":
		return objectPhrase("恢复了 AI 助手", standaloneObjectName(summaryName, assistant))
	case "project.revoke", "project.delete":
		return objectPhrase("移除了 AI 助手", standaloneObjectName(summaryName, assistant))
	case "profile.add":
		return objectPhrase("添加了权限分组（Profile）", summaryName)
	case "profile.grant", "profile.revoke":
		return objectPhrase("调整了权限分组（Profile）", summaryName) + " 的可用服务器"
	case "profile.rm":
		return objectPhrase("删除了权限分组（Profile）", summaryName)
	case "secret.grant", "secret.allow", "secret-allow", "secret-allow-change":
		return objectPhrase("调整了机密项", summaryName) + " 的可用服务器"
	case "secret-disallow":
		return objectPhrase("取消了机密项", summaryName) + " 的部分授权"
	case "backup.create":
		return "创建了备份"
	case "backup.verify":
		return "校验了备份"
	case "backup.config":
		return "修改了备份设置"
	case "update.apply":
		return "更新了 sshmgr"
	case "exec", "exec-context":
		return agentActionText(assistant, server, "执行") + truncateHomeText(row.Command, 80)
	case "exec-bg-start":
		return agentActionText(assistant, server, "开始后台执行") + truncateHomeText(row.Command, 80)
	case "exec-bg-end":
		return assistant + " 的后台任务结束：" + truncateHomeText(row.Command, 80)
	case "download":
		return agentSourceText(assistant, server, "下载文件") + truncateHomeText(row.Command, 80)
	case "upload":
		return agentDestinationText(assistant, server, "上传文件") + truncateHomeText(row.Command, 80)
	case "upload-content":
		return agentDestinationText(assistant, server, "写入文件") + truncateHomeText(row.Command, 80)
	case "forward":
		return agentActionText(assistant, server, "开通端口转发") + truncateHomeText(row.Command, 80)
	case "close-forward":
		return assistant + " 关闭了端口转发：" + truncateHomeText(row.Command, 80)
	case "relay-bg-start", "relay-bg-end":
		return assistant + " 传输文件：" + truncateHomeText(row.Command, 80)
	case "mount-share":
		return objectPhrase(assistant+" 挂载共享存储", summaryName)
	case "probe-connectivity":
		return assistant + " 测试了服务器之间的连通性"
	default:
		return "其他操作"
	}
}

func auditSummaryName(command string) string {
	if !strings.HasPrefix(command, "{") {
		return ""
	}
	var summary struct {
		Name    string `json:"name"`
		Profile string `json:"profile"`
		Share   string `json:"share"`
	}
	if err := json.Unmarshal([]byte(command), &summary); err != nil {
		return ""
	}
	for _, value := range []string{summary.Name, summary.Profile, summary.Share} {
		if value != "" {
			return value
		}
	}
	return ""
}

func standaloneObjectName(summaryName, fallback string) string {
	if summaryName != "" {
		return summaryName
	}
	if fallback != "" {
		return fallback
	}
	return ""
}

func objectPhrase(text, name string) string {
	if name == "" {
		return text
	}
	return text + " " + name
}

func agentActionText(assistant, server, action string) string {
	if server == "" {
		return assistant + " " + action + "："
	}
	return assistant + " 在 " + server + " 上" + action + "："
}

func agentSourceText(assistant, server, action string) string {
	if server == "" {
		return assistant + " " + action + "："
	}
	return assistant + " 从 " + server + " " + action + "："
}

func agentDestinationText(assistant, server, action string) string {
	if server == "" {
		return assistant + " " + action + "："
	}
	return assistant + " 向 " + server + " " + action + "："
}

func truncateHomeText(value string, limit int) string {
	characters := []rune(value)
	if len(characters) <= limit {
		return value
	}
	return string(characters[:limit]) + "…"
}

func homeCountText(count int, noun string) string {
	return strconv.Itoa(count) + " " + noun
}
