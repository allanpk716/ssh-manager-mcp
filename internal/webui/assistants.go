package webui

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	assistantsPath         = "/ui/assistants/"
	assistantsNewPath      = "/ui/assistants/new"
	assistantServersSuffix = "/servers"
	assistantRotateSuffix  = "/rotate"
	assistantDisableSuffix = "/disable"
	assistantEnableSuffix  = "/enable"
	assistantRemoveSuffix  = "/remove"
)

// AssistantSummary 是「AI 助手」列表的一张卡片。它复用现有的项目令牌与
// 权限分组存储，不新增数据表或字段。
type AssistantSummary struct {
	ID                 string
	Name               string
	ProfileID          string
	ProfileName        string
	ServerNames        []string
	Status             string
	SharedProfileNames []string
	LastUsedAt         *time.Time
}

// StatusText 把项目状态换成面向新手的说法。
func (a AssistantSummary) StatusText() string {
	switch a.Status {
	case "active":
		return "可用"
	case "disabled":
		return "已暂停"
	default:
		return a.Status
	}
}

// ServerNamesText 截断过长的服务器清单，同时保留总数。
func (a AssistantSummary) ServerNamesText() string {
	if len(a.ServerNames) == 0 {
		return "还没有可用服务器"
	}
	if len(a.ServerNames) <= 3 {
		return strings.Join(a.ServerNames, "、")
	}
	return strings.Join(a.ServerNames[:3], "、") + " 等，共 " + fmt.Sprint(len(a.ServerNames)) + " 台"
}

// SharedProfileNamesText 返回共用同一权限分组的其他助手名称。
func (a AssistantSummary) SharedProfileNamesText() string {
	return strings.Join(a.SharedProfileNames, "、")
}

// LastUsedText 返回最近使用时间；审计查不到时返回空串，模板不显示。
func (a AssistantSummary) LastUsedText() string {
	if a.LastUsedAt == nil {
		return ""
	}
	return a.LastUsedAt.Format("2006-01-02 15:04")
}

// AssistantServerChoice 是新建或修改 AI 助手时的一台可选服务器。
type AssistantServerChoice struct {
	ID      string
	Name    string
	Checked bool
}

// AssistantNewView 是新建 AI 助手表单的展示数据。
type AssistantNewView struct {
	Tools       []AssistantTool
	Servers     []AssistantServerChoice
	DefaultName string
	FormName    string
	FormToolID  string
	Error       string
}

// AssistantServersView 是更换可用服务器表单的展示数据。
type AssistantServersView struct {
	Assistant          AssistantSummary
	Servers            []AssistantServerChoice
	SharedProfileNames string
	Error              string
}

// AssistantRotateView 是重新生成配置前的确认数据。
type AssistantRotateView struct {
	Assistant  AssistantSummary
	Tools      []AssistantTool
	FormToolID string
	Error      string
}

// AssistantRemoveView 是移除前的确认数据。
type AssistantRemoveView struct {
	Assistant          AssistantSummary
	SharedProfileNames string
	Error              string
}

// AssistantResultView 是创建或重新生成配置后的一次性页面数据。令牌只在这
// 个响应里出现，不进入网址、会话或日志。
type AssistantResultView struct {
	AssistantName string
	ToolName      string
	Token         string
	Setup         AssistantSetupResult
	Manual        AssistantManualGuide
	OtherGuides   []AssistantOtherGuide
	Rotated       bool
}

// AssistantOtherGuide 是折叠展示的其他工具手动配置。
type AssistantOtherGuide struct {
	ToolName string
	Guide    AssistantManualGuide
}

// registerAssistantRoutes 只在单机注册「AI 助手」页面；权威端与客户端的
// 路由和导航保持不变。
func (h *handler) registerAssistantRoutes() {
	h.mux.HandleFunc("/ui/assistants", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, assistantsPath, http.StatusSeeOther)
	})
	h.mux.HandleFunc(assistantsNewPath, h.requireSession(h.handleAssistantNew))
	h.mux.HandleFunc(assistantsPath, h.requireSession(h.handleAssistantAction))
}

// handleAssistants 渲染 AI 助手列表。已吊销的项目不显示。
func (h *handler) handleAssistants(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != assistantsPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "AI 助手列表只接受 GET 请求。")
		return
	}
	list, err := h.buildAssistantList()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取 AI 助手失败", "读取 AI 助手数据失败，请稍后重试。")
		return
	}
	h.renderPage(w, r, http.StatusOK, "assistants.tmpl", pageData{
		Title: "AI 助手", AssistantList: list,
	})
}

// handleAssistantNew 渲染新建表单或处理创建提交。
func (h *handler) handleAssistantNew(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != assistantsNewPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method == http.MethodPost {
		h.handleAssistantCreate(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "新建 AI 助手页只接受 GET 与 POST 请求。")
		return
	}
	view, err := h.buildAssistantNewView("")
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取新建数据失败", "读取服务器或 AI 工具数据失败，请稍后重试。")
		return
	}
	h.renderPage(w, r, http.StatusOK, "assistant-new.tmpl", pageData{
		Title: "新建 AI 助手", AssistantNew: view,
	})
}

// handleAssistantAction 把 /ui/assistants/<id>/<action> 分发到具体页面。
func (h *handler) handleAssistantAction(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == assistantsPath {
		h.handleAssistants(w, r)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, assistantsPath)
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	id, action := parts[0], parts[1]
	switch action {
	case "servers":
		h.handleAssistantServers(w, r, id)
	case "rotate":
		h.handleAssistantRotate(w, r, id)
	case "disable":
		h.handleAssistantStatus(w, r, id, false)
	case "enable":
		h.handleAssistantStatus(w, r, id, true)
	case "remove":
		h.handleAssistantRemove(w, r, id)
	default:
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
	}
}

// buildAssistantList 把项目令牌与权限分组汇总成页面卡片。
func (h *handler) buildAssistantList() ([]AssistantSummary, error) {
	projects, err := h.cfg.Access.ListProjects(false)
	if err != nil {
		return nil, err
	}
	profiles, err := h.cfg.Access.ListProfiles()
	if err != nil {
		return nil, err
	}
	profileByID := make(map[string]AccessProfileSummary, len(profiles))
	for _, profile := range profiles {
		profileByID[profile.ID] = profile
	}
	out := make([]AssistantSummary, 0, len(projects))
	for _, project := range projects {
		profile := profileByID[project.ProfileID]
		summary := AssistantSummary{
			ID: project.ID, Name: project.Name,
			ProfileID: project.ProfileID, ProfileName: profile.Name,
			Status: project.Status,
		}
		for _, server := range profile.Servers {
			summary.ServerNames = append(summary.ServerNames, server.Name)
		}
		for _, reference := range profile.Projects {
			if reference.Name != project.Name {
				summary.SharedProfileNames = append(summary.SharedProfileNames, reference.Name)
			}
		}
		if h.cfg.Ops != nil {
			rows, err := h.cfg.Ops.QueryAudit(OpsAuditQuery{
				Projects: []string{project.ID}, Limit: 20,
			})
			if err == nil {
				for _, row := range rows {
					if auditRowIsProjectTokenActivity(row) {
						lastUsed := row.TS
						summary.LastUsedAt = &lastUsed
						break
					}
				}
			}
		}
		out = append(out, summary)
	}
	return out, nil
}

// buildAssistantNewView 组装工具、服务器与默认名称。
func (h *handler) buildAssistantNewView(errorText string) (*AssistantNewView, error) {
	servers, err := h.cfg.Servers.Servers("")
	if err != nil {
		return nil, err
	}
	projects, err := h.cfg.Access.ListProjects(false)
	if err != nil {
		return nil, err
	}
	tools, err := h.assistantTools()
	if err != nil {
		return nil, err
	}
	view := &AssistantNewView{Tools: tools, Error: errorText}
	for _, server := range servers {
		view.Servers = append(view.Servers, AssistantServerChoice{
			ID: server.ID, Name: server.Name, Checked: true,
		})
	}
	view.DefaultName = uniqueAssistantName(defaultAssistantToolName(tools), projects)
	view.FormName = view.DefaultName
	view.FormToolID = defaultAssistantToolID(tools)
	return view, nil
}

// handleAssistantCreate 创建权限分组、授权服务器并签发项目令牌。中途失败时
// 删除已创建的空权限分组，不留半成品。
func (h *handler) handleAssistantCreate(w http.ResponseWriter, r *http.Request) {
	view, err := h.buildAssistantNewView("")
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取新建数据失败", "读取服务器或 AI 工具数据失败，请稍后重试。")
		return
	}
	if len(view.Servers) == 0 {
		view.Error = "先添加至少一台服务器，再连接 AI 助手。"
		h.renderPage(w, r, http.StatusBadRequest, "assistant-new.tmpl", pageData{
			Title: "新建 AI 助手", AssistantNew: view,
		})
		return
	}
	toolID := r.PostFormValue("tool")
	tool, ok := assistantToolByID(view.Tools, toolID)
	if !ok {
		view.Error = "请选择你要使用的 AI 工具。"
		h.renderPage(w, r, http.StatusBadRequest, "assistant-new.tmpl", pageData{
			Title: "新建 AI 助手", AssistantNew: view,
		})
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		name = defaultAssistantToolName(view.Tools)
	}
	existingProjects, err := h.cfg.Access.ListProjects(false)
	if err != nil {
		h.renderAssistantCreateStoreError(w, r)
		return
	}
	name = uniqueAssistantName(name, existingProjects)
	view.FormName = name
	view.FormToolID = tool.ID
	for index := range view.Servers {
		view.Servers[index].Checked = false
	}
	validServerIDs := make(map[string]bool, len(view.Servers))
	for _, server := range view.Servers {
		validServerIDs[server.ID] = true
	}
	desired := make([]string, 0, len(view.Servers))
	for _, value := range r.PostForm["server"] {
		if validServerIDs[value] {
			desired = append(desired, value)
			for index := range view.Servers {
				if view.Servers[index].ID == value {
					view.Servers[index].Checked = true
				}
			}
		}
	}
	if len(desired) == 0 {
		view.Error = "至少选择一台可用服务器。"
		h.renderPage(w, r, http.StatusBadRequest, "assistant-new.tmpl", pageData{
			Title: "新建 AI 助手", AssistantNew: view,
		})
		return
	}

	profiles, err := h.cfg.Access.ListProfiles()
	if err != nil {
		h.renderAssistantCreateStoreError(w, r)
		return
	}
	existingProfileNames := make(map[string]bool, len(profiles))
	for _, profile := range profiles {
		existingProfileNames[profile.Name] = true
	}
	profileName := uniqueNameWithPrefix("AI 助手 · ", name, existingProfileNames)
	source := AccessWriteSource{RemoteAddress: remoteIP(r)}
	if err := h.cfg.Access.AddProfile(profileName, source); err != nil {
		h.cleanupCreatedAssistantProfileByName(profileName, source)
		h.renderAssistantCreateStoreError(w, r)
		return
	}
	createdProfiles, err := h.cfg.Access.ListProfiles()
	if err != nil {
		h.cleanupCreatedAssistantProfileByName(profileName, source)
		h.renderAssistantCreateStoreError(w, r)
		return
	}
	var profileID string
	for _, profile := range createdProfiles {
		if profile.Name == profileName {
			profileID = profile.ID
			break
		}
	}
	if profileID == "" {
		h.cleanupCreatedAssistantProfileByName(profileName, source)
		h.renderAssistantCreateStoreError(w, r)
		return
	}
	if _, conflict, err := h.cfg.Access.SetServerGrants(profileID, nil, desired, source); err != nil || conflict != nil {
		h.cfg.Access.DeleteProfile(profileID, source)
		h.renderAssistantCreateStoreError(w, r)
		return
	}
	token, err := h.cfg.Access.AddProject(name, profileID, source)
	if err != nil {
		h.cleanupCreatedAssistant(name, profileID, source)
		h.renderAssistantCreateStoreError(w, r)
		return
	}

	autoConfigure := r.PostFormValue("auto_configure") == "1" && tool.SupportsAutoConfigure && tool.Detected
	result, manual, otherGuides := h.assistantResultData(
		token, tool, autoConfigure, false,
	)
	h.renderAssistantResult(w, r, "assistant-result.tmpl", pageData{
		Title: assistantResultTitle(result), AssistantResult: &AssistantResultView{
			AssistantName: token.Name, ToolName: tool.Name, Token: token.Token,
			Setup: result, Manual: manual, OtherGuides: otherGuides,
		},
	})
}

func (h *handler) renderAssistantCreateStoreError(w http.ResponseWriter, r *http.Request) {
	h.renderError(w, r, http.StatusInternalServerError, "创建 AI 助手失败", "创建 AI 助手失败，请稍后重试。已创建的空权限分组会自动清理。")
}

// cleanupCreatedAssistant 在签发项目失败后回收半成品。访问管理模块的审计
// 写入可能在数据库插入成功后失败，所以这里按名称查找项目，不能假设错误
// 返回值代表项目不存在。
func (h *handler) cleanupCreatedAssistant(projectName, profileID string, source AccessWriteSource) {
	projects, err := h.cfg.Access.ListProjects(true)
	if err == nil {
		for _, project := range projects {
			if project.Name != projectName {
				continue
			}
			h.cfg.Access.RevokeProject(project.ID, source)
			h.cfg.Access.DeleteProject(project.ID, source)
			break
		}
	}
	h.cfg.Access.DeleteProfile(profileID, source)
}

func (h *handler) cleanupCreatedAssistantProfileByName(profileName string, source AccessWriteSource) {
	profiles, err := h.cfg.Access.ListProfiles()
	if err != nil {
		return
	}
	for _, profile := range profiles {
		if profile.Name == profileName {
			h.cfg.Access.DeleteProfile(profile.ID, source)
			return
		}
	}
}

// handleAssistantServers 渲染或保存可用服务器选择。
func (h *handler) handleAssistantServers(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method == http.MethodPost {
		h.handleAssistantServersPost(w, r, id)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "更换可用服务器页只接受 GET 与 POST 请求。")
		return
	}
	assistant, profile, err := h.assistantByID(id)
	if err != nil {
		h.renderAssistantNotFoundError(w, r, err)
		return
	}
	servers, err := h.cfg.Servers.Servers("")
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取服务器失败", "读取服务器列表失败，请稍后重试。")
		return
	}
	current := make(map[string]bool, len(profile.Servers))
	for _, server := range profile.Servers {
		current[server.ID] = true
	}
	view := AssistantServersView{
		Assistant: assistant, SharedProfileNames: assistant.SharedProfileNamesText(),
	}
	for _, server := range servers {
		view.Servers = append(view.Servers, AssistantServerChoice{
			ID: server.ID, Name: server.Name, Checked: current[server.ID],
		})
	}
	h.renderPage(w, r, http.StatusOK, "assistant-servers.tmpl", pageData{
		Title: "更换可用服务器", AssistantServers: &view,
	})
}

func (h *handler) handleAssistantServersPost(w http.ResponseWriter, r *http.Request, id string) {
	_, profile, err := h.assistantByID(id)
	if err != nil {
		h.renderAssistantNotFoundError(w, r, err)
		return
	}
	servers, err := h.cfg.Servers.Servers("")
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "保存可用服务器失败", "读取服务器列表失败，请稍后重试。")
		return
	}
	valid := make(map[string]bool, len(servers))
	for _, server := range servers {
		valid[server.ID] = true
	}
	desired := make([]string, 0, len(servers))
	for _, value := range r.PostForm["server"] {
		if valid[value] {
			desired = append(desired, value)
		}
	}
	if len(desired) == 0 {
		h.renderError(w, r, http.StatusBadRequest, "保存可用服务器失败", "至少选择一台服务器。")
		return
	}
	expected := make([]string, 0, len(profile.Servers))
	for _, server := range profile.Servers {
		expected = append(expected, server.ID)
	}
	if _, conflict, err := h.cfg.Access.SetServerGrants(
		profile.ID, expected, desired, AccessWriteSource{RemoteAddress: remoteIP(r)},
	); err != nil || conflict != nil {
		h.renderError(w, r, http.StatusInternalServerError, "保存可用服务器失败", "保存可用服务器失败，请稍后重试。")
		return
	}
	http.Redirect(w, r, assistantsPath, http.StatusSeeOther)
}

// handleAssistantRotate 渲染确认页或执行轮换。新令牌只在直接响应里出现。
func (h *handler) handleAssistantRotate(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method == http.MethodPost {
		h.handleAssistantRotatePost(w, r, id)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "重新生成配置页只接受 GET 与 POST 请求。")
		return
	}
	assistant, _, err := h.assistantByID(id)
	if err != nil {
		h.renderAssistantNotFoundError(w, r, err)
		return
	}
	tools, err := h.assistantTools()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取 AI 工具失败", "读取本机 AI 工具失败，请稍后重试。")
		return
	}
	h.renderPage(w, r, http.StatusOK, "assistant-rotate.tmpl", pageData{
		Title: "重新生成配置",
		AssistantRotate: &AssistantRotateView{
			Assistant: assistant, Tools: tools, FormToolID: defaultAssistantToolID(tools),
		},
	})
}

func (h *handler) handleAssistantRotatePost(w http.ResponseWriter, r *http.Request, id string) {
	if r.PostFormValue("confirm") == "" {
		h.renderError(w, r, http.StatusBadRequest, "重新生成配置失败", "请先确认旧配置立即失效。")
		return
	}
	project, _, err := h.assistantByID(id)
	if err != nil {
		h.renderAssistantNotFoundError(w, r, err)
		return
	}
	tools, err := h.assistantTools()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取 AI 工具失败", "读取本机 AI 工具失败，请稍后重试。")
		return
	}
	tool, ok := assistantToolByID(tools, r.PostFormValue("tool"))
	if !ok {
		h.renderError(w, r, http.StatusBadRequest, "重新生成配置失败", "请选择要重新生成配置的 AI 工具。")
		return
	}
	token, err := h.cfg.Access.RotateProject(project.ID, AccessWriteSource{RemoteAddress: remoteIP(r)})
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "重新生成配置失败", "重新生成配置失败，请稍后重试。")
		return
	}
	autoConfigure := r.PostFormValue("auto_configure") == "1" && tool.SupportsAutoConfigure && tool.Detected
	result, manual, otherGuides := h.assistantResultData(token, tool, autoConfigure, true)
	h.renderAssistantResult(w, r, "assistant-result.tmpl", pageData{
		Title: assistantResultTitle(result), AssistantResult: &AssistantResultView{
			AssistantName: token.Name, ToolName: tool.Name, Token: token.Token,
			Setup: result, Manual: manual, OtherGuides: otherGuides, Rotated: true,
		},
	})
}

// handleAssistantStatus 暂停或恢复一个 AI 助手。
func (h *handler) handleAssistantStatus(w http.ResponseWriter, r *http.Request, id string, enable bool) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "AI 助手状态操作只接受 POST 请求。")
		return
	}
	assistant, _, err := h.assistantByID(id)
	if err != nil {
		h.renderAssistantNotFoundError(w, r, err)
		return
	}
	var apply func(string, AccessWriteSource) error
	if enable {
		apply = h.cfg.Access.EnableProject
	} else {
		apply = h.cfg.Access.DisableProject
	}
	if err := apply(assistant.ID, AccessWriteSource{RemoteAddress: remoteIP(r)}); err != nil {
		title := "恢复 AI 助手失败"
		if !enable {
			title = "暂停 AI 助手失败"
		}
		h.renderError(w, r, http.StatusInternalServerError, title, title+"，请稍后重试。")
		return
	}
	http.Redirect(w, r, assistantsPath, http.StatusSeeOther)
}

// handleAssistantRemove 先显示后果，再执行吊销、删除与安全的权限分组清理。
func (h *handler) handleAssistantRemove(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method == http.MethodPost {
		h.handleAssistantRemovePost(w, r, id)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "移除 AI 助手页只接受 GET 与 POST 请求。")
		return
	}
	assistant, _, err := h.assistantByID(id)
	if err != nil {
		h.renderAssistantNotFoundError(w, r, err)
		return
	}
	h.renderPage(w, r, http.StatusOK, "assistant-remove.tmpl", pageData{
		Title: "移除 AI 助手",
		AssistantRemove: &AssistantRemoveView{
			Assistant: assistant, SharedProfileNames: assistant.SharedProfileNamesText(),
		},
	})
}

func (h *handler) handleAssistantRemovePost(w http.ResponseWriter, r *http.Request, id string) {
	if r.PostFormValue("confirm") == "" {
		h.renderError(w, r, http.StatusBadRequest, "移除 AI 助手失败", "请先确认移除。")
		return
	}
	assistant, profile, err := h.assistantByID(id)
	if err != nil {
		h.renderAssistantNotFoundError(w, r, err)
		return
	}
	source := AccessWriteSource{RemoteAddress: remoteIP(r)}
	if err := h.cfg.Access.RevokeProject(assistant.ID, source); err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "移除 AI 助手失败", "移除 AI 助手失败，请稍后重试。")
		return
	}
	if err := h.cfg.Access.DeleteProject(assistant.ID, source); err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "移除 AI 助手失败", "项目令牌已吊销，但删除记录失败。请稍后重试。")
		return
	}
	if strings.HasPrefix(profile.Name, "AI 助手 · ") {
		profiles, err := h.cfg.Access.ListProfiles()
		if err != nil {
			http.Redirect(w, r, assistantsPath, http.StatusSeeOther)
			return
		}
		for _, current := range profiles {
			if current.ID != profile.ID {
				continue
			}
			if len(current.Projects) == 0 && len(current.DeviceCodes) == 0 {
				h.cfg.Access.DeleteProfile(profile.ID, source)
			}
			break
		}
	}
	http.Redirect(w, r, assistantsPath, http.StatusSeeOther)
}

func (h *handler) assistantByID(id string) (AssistantSummary, AccessProfileSummary, error) {
	projects, err := h.cfg.Access.ListProjects(true)
	if err != nil {
		return AssistantSummary{}, AccessProfileSummary{}, err
	}
	profiles, err := h.cfg.Access.ListProfiles()
	if err != nil {
		return AssistantSummary{}, AccessProfileSummary{}, err
	}
	profileByID := make(map[string]AccessProfileSummary, len(profiles))
	for _, profile := range profiles {
		profileByID[profile.ID] = profile
	}
	for _, project := range projects {
		if project.ID != id {
			continue
		}
		profile := profileByID[project.ProfileID]
		summary := AssistantSummary{
			ID: project.ID, Name: project.Name,
			ProfileID: project.ProfileID, ProfileName: profile.Name,
			Status: project.Status,
		}
		for _, server := range profile.Servers {
			summary.ServerNames = append(summary.ServerNames, server.Name)
		}
		for _, reference := range profile.Projects {
			if reference.Name != project.Name {
				summary.SharedProfileNames = append(summary.SharedProfileNames, reference.Name)
			}
		}
		return summary, profile, nil
	}
	return AssistantSummary{}, AccessProfileSummary{}, errors.New("AI 助手不存在")
}

func (h *handler) renderAssistantNotFoundError(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		h.logError(r, "读取 AI 助手", err)
	}
	h.renderError(w, r, http.StatusNotFound, "AI 助手不存在", "这个 AI 助手不存在或已被移除。")
}

func (h *handler) assistantTools() ([]AssistantTool, error) {
	if h.cfg.AssistantSetup == nil {
		return defaultAssistantTools(), nil
	}
	return h.cfg.AssistantSetup.DetectTools()
}

func defaultAssistantTools() []AssistantTool {
	return []AssistantTool{
		{ID: "claude-code", Name: "Claude Code", SupportsAutoConfigure: true},
		{ID: "codex", Name: "Codex", SupportsAutoConfigure: true},
		{ID: "cursor", Name: "Cursor"},
		{ID: "other", Name: "其他工具"},
	}
}

func assistantToolByID(tools []AssistantTool, id string) (AssistantTool, bool) {
	for _, tool := range tools {
		if tool.ID == id {
			return tool, true
		}
	}
	return AssistantTool{}, false
}

func defaultAssistantToolID(tools []AssistantTool) string {
	for _, tool := range tools {
		if tool.SupportsAutoConfigure && tool.Detected {
			return tool.ID
		}
	}
	if len(tools) > 0 {
		return tools[0].ID
	}
	return "other"
}

func defaultAssistantToolName(tools []AssistantTool) string {
	id := defaultAssistantToolID(tools)
	for _, tool := range tools {
		if tool.ID == id {
			return tool.Name
		}
	}
	return "AI 助手"
}

func uniqueAssistantName(base string, projects []AccessProjectSummary) string {
	return uniqueName(base, func(name string) bool {
		for _, project := range projects {
			if project.Name == name {
				return true
			}
		}
		return false
	})
}

func uniqueNameWithPrefix(prefix, base string, existing map[string]bool) string {
	return uniqueName(prefix+base, func(name string) bool {
		return existing[name]
	})
}

func uniqueName(base string, exists func(string) bool) string {
	if !exists(base) {
		return base
	}
	for index := 2; ; index++ {
		candidate := fmt.Sprintf("%s %d", base, index)
		if !exists(candidate) {
			return candidate
		}
	}
}

func (h *handler) assistantResultData(
	token AccessProjectToken, tool AssistantTool, autoConfigure, replaceExisting bool,
) (AssistantSetupResult, AssistantManualGuide, []AssistantOtherGuide) {
	request := AssistantSetupRequest{
		ToolID: tool.ID, ToolName: tool.Name,
		ExecutablePath: h.assistantExecutablePath(),
		Token:          token.Token, ReplaceExisting: replaceExisting,
	}
	result := AssistantSetupResult{Reason: "未尝试自动配置。"}
	if autoConfigure && h.cfg.AssistantSetup != nil {
		configured, err := h.cfg.AssistantSetup.Configure(request)
		if err != nil {
			result = AssistantSetupResult{Reason: tool.Name + "自动配置失败。"}
		} else {
			result = configured
		}
	}
	manual := AssistantManualGuide{JSON: token.Snippet, JSONNote: "把 JSON 中 sshmgr 这一段放进工具的 MCP 服务器配置。"}
	if h.cfg.AssistantSetup != nil {
		if guide, err := h.cfg.AssistantSetup.ManualGuide(request); err == nil {
			manual = guide
		}
	}
	var otherGuides []AssistantOtherGuide
	if tool.ID != "cursor" {
		cursorRequest := request
		cursorRequest.ToolID = "cursor"
		cursorRequest.ToolName = "Cursor"
		if guide, err := h.cfg.AssistantSetup.ManualGuide(cursorRequest); err == nil && guide.JSON != "" {
			otherGuides = append(otherGuides, AssistantOtherGuide{ToolName: "Cursor", Guide: guide})
		}
	}
	if tool.ID != "other" {
		otherRequest := request
		otherRequest.ToolID = "other"
		otherRequest.ToolName = "其他工具"
		if guide, err := h.cfg.AssistantSetup.ManualGuide(otherRequest); err == nil && guide.JSON != "" {
			otherGuides = append(otherGuides, AssistantOtherGuide{ToolName: "其他工具", Guide: guide})
		}
	}
	return result, manual, otherGuides
}

func (h *handler) assistantExecutablePath() string {
	if h.cfg.AssistantExecutablePath != "" {
		return h.cfg.AssistantExecutablePath
	}
	return "sshmgr"
}

func assistantResultTitle(result AssistantSetupResult) string {
	if result.Configured {
		return "已连接"
	}
	return "配置已生成"
}

func (h *handler) renderAssistantResult(w http.ResponseWriter, r *http.Request, page string, data pageData) {
	w.Header().Set("Cache-Control", "no-store")
	h.renderPage(w, r, http.StatusOK, page, data)
}
