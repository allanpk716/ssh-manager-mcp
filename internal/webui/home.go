package webui

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const homePairingsPath = "/ui/home/pairings"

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
	// ClientsKnown 表示本机角色能否统计电脑；电脑角色看不到
	// 中心机的设备码，不能显示误导性的零。
	ClientsKnown  bool
	ClientCount   int
	ProfileCount  int
	RecentChanges []HomeRecentChange
	// StandaloneSteps 只在单机且三步未全部完成时渲染。
	StandaloneSteps []HomeStandaloneStep
	StandaloneDone  bool
	AssistantCount  int
	// ServerSteps 只在中心机还没完成两步主线时渲染。
	ServerSteps []HomeStandaloneStep
	// ServerSetupDone 表示中心机已有服务器且至少一台电脑加入。
	ServerSetupDone bool
	// PendingPairings 是主页顶部需要批准的电脑请求。
	PendingPairings []AccessPairingSummary
}

// handleHomePage 渲染中心机与回环模式共用的主页状态总览。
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
	if h.cfg.Role == RoleStandalone || h.cfg.Role == RoleServer {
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
			view.TechnicalDetail = clientTechnicalDetailText(status.ReadError)
		}
	}
	agentTried := false
	if h.cfg.Ops != nil && h.caps.CanQueryClientAudit {
		rows, auditErr := h.cfg.Ops.QueryClientAudit(instance, OpsAuditQuery{Limit: 20})
		if auditErr == nil {
			view.RecentChanges = homeRecentChangesForRole(h.cfg.Role, rows)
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

func (h *handler) handleHomePairings(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != homePairingsPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if !isFragmentRequest(r) {
		http.Redirect(w, r, listPath, http.StatusSeeOther)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "待批准请求片段只接受 GET 与 HEAD 请求。")
		return
	}
	view := &homeView{}
	if h.cfg.Role == RoleServer && h.cfg.Access != nil {
		pairings, err := h.cfg.Access.ListPairingRequests()
		if err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "读取待批准请求失败", "读取待批准请求失败，请稍后重试。")
			return
		}
		view.PendingPairings = preparePendingPairings(pairings)
	}
	h.renderPage(w, r, http.StatusOK, "home-pairings.tmpl", pageData{Title: "待批准请求", Home: view})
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
	serverHasTopology := false
	if h.cfg.Role == RoleServer {
		serverHasTopology = h.serverHasRegisteredTopology(r)
	}
	for _, server := range servers {
		reasons := server.AttentionReasons
		if h.cfg.Role == RoleStandalone {
			reasons = standaloneListEntryAttentionReasons(reasons, server.ConnectionTest)
		} else if h.cfg.Role == RoleServer {
			reasons = serverEditionListEntryAttentionReasons(reasons, server.ConnectionTest, serverHasTopology)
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
		view.PendingPairings = preparePendingPairings(pairings)
		for _, pairing := range view.PendingPairings {
			pendingNames = append(pendingNames, pairing.Name)
		}
		if len(pendingNames) > 0 {
			view.Tasks = append([]HomeTask{{
				Title:    homeCountText(len(pendingNames), "台电脑等你批准"),
				Detail:   pendingNames[0] + " 想加入，等你批准",
				Href:     view.PendingPairings[0].DetailPath(),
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
		view.ServerSetupDone = view.ServerCount > 0 && view.ClientCount > 0
		if !view.ServerSetupDone {
			view.ServerSteps = h.serverHomeSteps(view.ServerCount > 0, view.ClientCount > 0)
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
			details = append(details, homeCountText(missingSecrets, "个密码与密钥"))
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
		rows, err := h.cfg.Ops.QueryClientAudit(h.requestClientInstance(r), OpsAuditQuery{Limit: 20})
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

// homeAuditActionNames 是单机与电脑主页沿用的人工摘要；这些页面保持原有
// 行为，未知动作仍显示「系统操作」。
var homeAuditActionNames = map[string]string{
	"server.add":          "新增服务器条目",
	"server.edit":         "编辑服务器条目",
	"server.delete":       "删除服务器条目",
	"server.rm":           "删除服务器条目",
	"server.import":       "导入服务器条目",
	"server.connect-test": "测试服务器连接",
	"profile.add":         "新增权限分组",
	"profile.grant":       "调整权限分组授权",
	"profile.revoke":      "调整权限分组授权",
	"profile.rm":          "删除权限分组",
	"secret.grant":        "调整密码与密钥授权",
	"secret.allow":        "调整密码与密钥授权",
	"secret-disallow":     "调整密码与密钥授权",
	"share-revoke":        "撤销共享存储",
	"pair.approve":        "批准配对",
	"pair.reject":         "拒绝配对",
	"client.remove":       "移除了一台电脑",
	"client.sync":         "更新了本机数据",
	"cache-token.add":     "添加了一台电脑",
	"cache-token.revoke":  "吊销了一台电脑的授权",
	"cache-token.bind":    "绑定了一台电脑",
	"admin.password_set":  "设置管理密码",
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

// homeAuditActionText 固定中心机主页能显示的审计动作。没有映射的动作不
// 出现在主页；完整操作记录页仍显示原始动作名。
var homeAuditActionText = map[string]string{
	"admin.lockout":                     "管理登录被暂时锁定",
	"admin.login":                       "登录管理界面",
	"admin.login_fail":                  "管理登录失败",
	"admin.logout":                      "退出管理界面",
	"admin.logout_all":                  "退出全部管理会话",
	"admin.password_change":             "修改了管理密码",
	"admin.password_set":                "设置了管理密码",
	"admin.unlock":                      "解除了管理登录锁定",
	"backup.config":                     "修改了备份设置",
	"backup.create":                     "创建了备份",
	"backup.verify":                     "校验了备份",
	"cache-token.add":                   "添加了电脑",
	"cache-token.bind":                  "调整了电脑的可用服务器",
	"cache-token.revoke":                "移除了电脑",
	"cache.pull":                        "电脑拉取了资料",
	"client.remove":                     "移除了电脑",
	"client.sync":                       "电脑同步了资料",
	"device.add":                        "添加了设备",
	"device.edit":                       "修改了设备",
	"device.member-add":                 "给设备添加了网络地址",
	"device.member-edit":                "修改了设备的网络地址",
	"device.member-rm":                  "删除了设备的网络地址",
	"device.migrate":                    "迁移了设备",
	"device.move-server":                "移动了服务器所属设备",
	"device.rm":                         "删除了设备",
	"device.site-migrate":               "迁移了设备地点",
	"download":                          "下载了文件",
	"exec":                              "执行了命令",
	"exec-bg-blocked":                   "拦下了后台命令",
	"exec-bg-end":                       "后台命令结束",
	"exec-bg-confirm-required":          "后台命令需要你同意",
	"exec-bg-confirmed":                 "同意执行后台命令",
	"exec-bg-start":                     "开始执行后台命令",
	"exec-blocked":                      "拦下了命令",
	"exec-confirm-required":             "命令需要你同意",
	"exec-confirmed":                    "同意执行命令",
	"exec-context":                      "执行了命令",
	"forward":                           "开通了端口转发",
	"instance.switch":                   "切换了电脑",
	"meta-edit":                         "修改了转发元数据",
	"mount-share":                       "挂载了共享存储",
	"network.add":                       "添加了网络",
	"network.edit":                      "修改了网络",
	"network-link.add":                  "添加了互通的局域网登记",
	"network-link.remove":               "删除了互通的局域网登记",
	"network.rm":                        "删除了网络",
	"pair.approve":                      "批准了电脑加入",
	"pair.autorevoke":                   "替换了同名电脑的旧凭据",
	"pair.enroll":                       "电脑想加入",
	"pair.finish":                       "电脑加入了",
	"pair.mint":                         "为电脑发放了拉取凭据",
	"pair.project-create":               "为电脑创建了 AI 助手配置",
	"pair.project-rotate":               "更新了电脑的 AI 助手配置",
	"pair.reject":                       "拒绝了电脑加入",
	"pin-clear":                         "删除了主机密钥指纹",
	"pin-copy":                          "复制了主机密钥指纹",
	"pin-delete":                        "删除了主机密钥指纹",
	"pin-forward":                       "记录了转发地址的主机密钥指纹",
	"pin-learn-algorithm":               "记录了主机密钥算法",
	"pin-manual":                        "手工记录了主机密钥指纹",
	"pin-migrate":                       "迁移了主机密钥指纹",
	"pin-tofu":                          "第一次连接，记住了服务器的身份",
	"probe-connectivity":                "测试了服务器之间的连通性",
	"profile.add":                       "添加了权限分组（Profile）",
	"profile.grant":                     "调整了权限分组的可用服务器",
	"profile.revoke":                    "调整了权限分组的可用服务器",
	"profile.rm":                        "删除了权限分组（Profile）",
	"project.add":                       "连接了 AI 助手",
	"project.delete":                    "删除了 AI 助手",
	"project.disable":                   "暂停了 AI 助手",
	"project.enable":                    "恢复了 AI 助手",
	"project.revoke":                    "移除了 AI 助手",
	"project.rotate":                    "重新生成了 AI 助手配置",
	"secret-add":                        "添加了密码与密钥",
	"secret-allow":                      "调整了密码与密钥的可用服务器",
	"secret-allow-change":               "调整了密码与密钥的可用服务器",
	"secret-delivery-record":            "登记了密码与密钥写入记录",
	"secret-delivery-refused":           "拒绝了密码与密钥写入",
	"secret-delivery-replace":           "替换了密码与密钥写入记录",
	"secret-delivery-rm":                "删除了密码与密钥写入记录",
	"secret-disallow":                   "取消了密码与密钥的部分授权",
	"secret-edit":                       "修改了密码与密钥",
	"secret-env":                        "修改了密码与密钥环境变量名",
	"secret-rm":                         "删除了密码与密钥",
	"secret-set":                        "修改了密码与密钥的值",
	"secret.grant":                      "调整了密码与密钥的可用服务器",
	"secret.allow":                      "调整了密码与密钥的可用服务器",
	"server.add":                        "添加了服务器",
	"server.connect-test":               "测试了服务器连接",
	"server.delete":                     "删除了服务器",
	"server.edit":                       "修改了服务器",
	"server.import":                     "导入了服务器",
	"server.rm":                         "删除了服务器",
	"serve-start":                       "启动了 sshmgr 服务",
	"service.restart":                   "重启了 sshmgr 服务",
	"setting.set":                       "修改了设置",
	"setting.unset":                     "恢复了默认设置",
	"share-mount":                       "挂载了共享文件夹",
	"share-reselect":                    "重新选择了共享文件夹",
	"share-residue-check":               "检查了共享文件夹残留",
	"share-revoke-remote":               "撤销了远程共享文件夹授权",
	"share-unmount":                     "卸载了共享文件夹",
	"share-add":                         "添加了共享存储",
	"share-edit":                        "修改了共享存储",
	"share-revoke":                      "撤销了共享存储授权",
	"share-rm":                          "删除了共享存储",
	"site.add":                          "添加了地点",
	"site.edit":                         "修改了地点",
	"site.rm":                           "删除了地点",
	"software-collect":                  "采集了软件清单",
	"software-collect-collector":        "采集了采集器信息",
	"software-collect-request":          "请求采集软件清单",
	"software-collect-sudo":             "用管理员权限采集软件清单",
	"software-collect-time":             "修改了软件清单采集时间",
	"software-declaration-add":          "添加了软件声明",
	"software-declaration-claim":        "确认了软件声明",
	"software-declaration-confirm":      "确认了软件声明",
	"software-declaration-confirm-edit": "修改了软件声明",
	"software-declaration-draft":        "保存了软件声明草稿",
	"software-declaration-edit":         "修改了软件声明",
	"software-declaration-reject":       "驳回了软件声明",
	"software-declaration-rm":           "删除了软件声明",
	"software-declaration-unclaim":      "取消了软件声明确认",
	"close-forward":                     "关闭了端口转发",
	"relay-bg-end":                      "文件传输结束",
	"relay-bg-start":                    "开始传输文件",
	"topology.layout.reset":             "重置了机器地图布局",
	"topology.layout.save":              "保存了机器地图布局",
	"topology.server-device-migration":  "迁移了服务器所属设备",
	"update.apply":                      "更新了 sshmgr",
	"upload":                            "上传了文件",
	"upload-content":                    "写入了文件",
}

func homeRecentChanges(rows []OpsAuditRow) []HomeRecentChange {
	changes := make([]HomeRecentChange, 0, len(rows))
	for _, row := range rows {
		summary := row.Command
		if row.Action == "cache.pull" {
			summary = clientSyncAuditSummary(row)
		}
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

// clientSyncAuditSummary 把立即同步写下的结果摘要换成普通话；原始 JSON
// 只为程序消费，页面上不直接展示。
func clientSyncAuditSummary(row OpsAuditRow) string {
	var summary struct {
		Result      string `json:"result"`
		ServerCount int    `json:"server_count"`
	}
	if err := json.Unmarshal([]byte(row.Command), &summary); err != nil {
		return "更新了本机数据"
	}
	if summary.Result != "" && summary.Result != "ok" {
		return "更新本机数据失败"
	}
	if summary.ServerCount > 0 {
		return "更新了本机数据，能用 " + strconv.Itoa(summary.ServerCount) + " 台服务器"
	}
	return "更新了本机数据"
}

// clientHomeRecentChanges 先把同一动作连续出现的多行合并成最新一条，再
// 取前 5 条；自动同步每几分钟写一条，不去重会把主页时间线填满。
func clientHomeRecentChanges(rows []OpsAuditRow) []HomeRecentChange {
	deduplicated := make([]OpsAuditRow, 0, len(rows))
	for index, row := range rows {
		if index > 0 && row.Action == rows[index-1].Action {
			continue
		}
		deduplicated = append(deduplicated, row)
		if len(deduplicated) == 5 {
			break
		}
	}
	return homeRecentChanges(deduplicated)
}

// homeAuditLimit 单机与中心机多取一些；过滤或合并后仍能凑满 5 条。
func (h *handler) homeAuditLimit() int {
	if h.cfg.Role == RoleStandalone || h.cfg.Role == RoleServer {
		return 20
	}
	return 5
}

func homeRecentChangesForRole(role Role, rows []OpsAuditRow) []HomeRecentChange {
	if role == RoleServer {
		return serverHomeRecentChanges(rows)
	}
	if role == RoleStandalone {
		return standaloneHomeRecentChanges(rows)
	}
	return clientHomeRecentChanges(rows)
}

func serverHomeRecentChanges(rows []OpsAuditRow) []HomeRecentChange {
	type homeRecentDraft struct {
		change HomeRecentChange
		group  *homeJoinAuditGroup
	}
	drafts := make([]homeRecentDraft, 0, len(rows))
	groupsByName := make(map[string]*homeJoinAuditGroup)
	for _, row := range rows {
		if serverHomeNoiseAuditAction(row.Action) {
			continue
		}
		// 连接 AI 助手时自动建的权限分组不单独列出，已有「连接了 AI 助手」一条。
		if strings.HasPrefix(row.Action, "profile.") && strings.HasPrefix(auditSummaryName(row.Command), "AI 助手 · ") {
			continue
		}
		if homeJoinAuditAction(row.Action) {
			if !homePairJoinAuditAction(row.Action) {
				name := auditSummaryName(row.Command)
				if !homeJoinAuditHasPairAction(rows, name, row.TS) {
					summary := serverAuditSummary(row)
					if summary == "" {
						continue
					}
					if row.Status != "" && row.Status != "ok" {
						summary += "（失败）"
					}
					drafts = append(drafts, homeRecentDraft{change: HomeRecentChange{
						TimeText: row.TS.Local().Format("2006-01-02 15:04:05"),
						Summary:  summary,
					}})
					continue
				}
			}
			name := auditSummaryName(row.Command)
			// 加入时自动生成的令牌名带 pair- 前缀；同一台电脑的加入审计行
			// 应并成一条，不要出现「alex-laptop」和「pair-alex-laptop」两条。
			if row.Action == "pair.project-create" || row.Action == "pair.project-rotate" {
				name = strings.TrimPrefix(name, "pair-")
			}
			if name != "" {
				if group := groupsByName[name]; group != nil &&
					group.newest.Sub(row.TS) <= homeJoinAuditGroupWindow {
					group.actions[row.Action] = true
					continue
				}
				group := &homeJoinAuditGroup{
					name: name, newest: row.TS,
					actions: map[string]bool{row.Action: true},
				}
				groupsByName[name] = group
				drafts = append(drafts, homeRecentDraft{group: group})
				continue
			}
		}
		summary := serverAuditSummary(row)
		if summary == "" {
			continue
		}
		if row.Status != "" && row.Status != "ok" {
			summary += "（失败）"
		}
		drafts = append(drafts, homeRecentDraft{change: HomeRecentChange{
			TimeText: row.TS.Local().Format("2006-01-02 15:04:05"),
			Summary:  summary,
		}})
	}
	changes := make([]HomeRecentChange, 0, 5)
	for _, draft := range drafts {
		change := draft.change
		if draft.group != nil {
			change = draft.group.change()
		}
		if len(changes) < 5 {
			changes = append(changes, change)
		} else {
			break
		}
	}
	return changes
}

// serverHomeNoiseAuditAction 判断中心机主页不需要展示的背景记录。操作记
// 录页不受这个过滤影响，仍显示完整记录。
func serverHomeNoiseAuditAction(action string) bool {
	switch action {
	case "device.add", "pin-tofu":
		return true
	default:
		return false
	}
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

const homeJoinAuditGroupWindow = 15 * time.Minute

type homeJoinAuditGroup struct {
	name    string
	newest  time.Time
	actions map[string]bool
}

func homeJoinAuditAction(action string) bool {
	switch action {
	case "pair.enroll", "pair.approve", "pair.reject", "pair.autorevoke", "pair.mint",
		"pair.project-create", "pair.project-rotate", "pair.finish",
		"profile.add", "profile.grant", "cache-token.add":
		return true
	default:
		return false
	}
}

// homePairJoinAuditAction 报告这行是否属于电脑加入流程本身。只新建或调整
// 权限分组、没有 pair 动作时，不合并成「加入了」。
func homePairJoinAuditAction(action string) bool {
	return strings.HasPrefix(action, "pair.")
}

// homeJoinAuditHasPairAction 判断同名记录附近是否有真正的加入动作。只有
// profile 或 cache-token 行时保持普通摘要；有 pair 行时才允许合并。
func homeJoinAuditHasPairAction(rows []OpsAuditRow, name string, at time.Time) bool {
	if name == "" {
		return false
	}
	for _, row := range rows {
		if !homePairJoinAuditAction(row.Action) {
			continue
		}
		rowName := auditSummaryName(row.Command)
		if row.Action == "pair.project-create" || row.Action == "pair.project-rotate" {
			rowName = strings.TrimPrefix(rowName, "pair-")
		}
		if rowName != name {
			continue
		}
		delta := row.TS.Sub(at)
		if delta < 0 {
			delta = -delta
		}
		if delta <= homeJoinAuditGroupWindow {
			return true
		}
	}
	return false
}

func (g homeJoinAuditGroup) change() HomeRecentChange {
	summary := g.name + " 加入了"
	switch {
	case g.actions["pair.reject"]:
		summary = g.name + " 被拒绝了"
	case g.actions["pair.finish"]:
		summary = g.name + " 加入了"
	case g.actions["pair.approve"]:
		summary = g.name + " 正在加入"
	case g.actions["pair.enroll"]:
		summary = g.name + " 想加入"
	}
	return HomeRecentChange{TimeText: g.newest.Local().Format("2006-01-02 15:04:05"), Summary: summary}
}

// serverAuditSummary 复用单机的详细摘要；新增动作退回中心机专用映射，
// 未知动作返回空串，由调用方过滤。
func serverAuditSummary(row OpsAuditRow) string {
	summary := standaloneAuditSummary(row)
	if summary != "其他操作" {
		return summary
	}
	return homeAuditActionText[row.Action]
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
		return objectPhrase("调整了密码与密钥", summaryName) + " 的可用服务器"
	case "secret-disallow":
		return objectPhrase("取消了密码与密钥", summaryName) + " 的部分授权"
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
	case "pair.approve":
		return objectPhrase("批准了电脑", summaryName) + " 加入"
	case "pair.reject":
		return objectPhrase("拒绝了电脑", summaryName) + " 加入"
	case "client.remove", "cache-token.revoke":
		return objectPhrase("移除了电脑", summaryName)
	case "cache-token.add":
		return objectPhrase("添加了电脑", summaryName)
	case "cache-token.bind":
		return objectPhrase("调整了电脑", summaryName) + " 的可用服务器"
	case "admin.password_set":
		return "修改了管理密码"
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
		Host    string `json:"host"`
	}
	if err := json.Unmarshal([]byte(command), &summary); err != nil {
		return ""
	}
	for _, value := range []string{summary.Name, summary.Profile, summary.Share, summary.Host} {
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

func (h *handler) serverHomeSteps(serverDone, clientDone bool) []HomeStandaloneStep {
	steps := []HomeStandaloneStep{
		{
			Number: "1", Title: "添加服务器",
			Description: "先录入一台服务器。之后勾选哪台，加入的电脑才能用哪台。",
			Href:        "/ui/servers/new",
		},
		{
			Number: "2", Title: "让一台电脑加入",
			Description: "在另一台电脑上运行 sshmgr，选择加入这台中心机。",
			Href:        "/ui/clients/join",
		},
	}
	done := []bool{serverDone, clientDone}
	currentFound := false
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
	return steps
}
