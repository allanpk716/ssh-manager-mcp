package webui

import (
	"net/http"
)

// ClientAssistantNewView is the AI tool connection page for a joined computer.
type ClientAssistantNewView struct {
	Tools            []AssistantTool
	ComputerName     string
	FormToolID       string
	AutoConfigure    bool
	CanReplace       bool
	ReplaceExisting  bool
	Error            string
	MissingTokenFile bool
	JustJoined       bool
}

// registerClientAssistantRoutes registers only the client's AI tool page.
func (h *handler) registerClientAssistantRoutes() {
	h.mux.HandleFunc("/ui/assistants", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/ui/assistants/new", http.StatusSeeOther)
	})
	h.mux.HandleFunc("/ui/assistants/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/ui/assistants/new", http.StatusSeeOther)
	})
	h.mux.HandleFunc(assistantsNewPath, h.requireSession(h.handleClientAssistantNew))
}

func (h *handler) handleClientAssistantNew(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != assistantsNewPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method == http.MethodPost {
		h.handleClientAssistantConnect(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "连接 AI 助手页只接受 GET 与 POST 请求。")
		return
	}
	view, response := h.buildClientAssistantView(w, r, "", false)
	if response {
		return
	}
	h.renderPage(w, r, http.StatusOK, "client-assistant-new.tmpl", pageData{
		Title: "连接 AI 助手", ClientAssistantNew: view,
	})
}

func (h *handler) buildClientAssistantView(
	w http.ResponseWriter, r *http.Request, formToolID string, replaceExisting bool,
) (*ClientAssistantNewView, bool) {
	instance := h.requestClientInstance(r)
	view := &ClientAssistantNewView{
		ComputerName:    clientInstanceDisplay(instance),
		FormToolID:      formToolID,
		ReplaceExisting: replaceExisting,
		JustJoined:      r.URL.Query().Get("joined") == "1",
	}
	if h.cfg.AssistantSetup == nil {
		view.Error = "找不到本机 AI 工具的检测功能。请重新运行 sshmgr ui。"
		return view, false
	}
	tools, err := h.cfg.AssistantSetup.DetectTools()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取 AI 工具失败", "读取本机 AI 工具数据失败，请稍后重试。")
		return nil, true
	}
	view.Tools = tools
	if view.FormToolID == "" {
		view.FormToolID = defaultAssistantToolID(tools)
	}
	if tool, ok := assistantToolByID(tools, view.FormToolID); ok {
		view.AutoConfigure = tool.Detected && tool.SupportsAutoConfigure
	}
	if h.cfg.PairProjectTokenSource != nil {
		if _, err := h.cfg.PairProjectTokenSource.PairProjectToken(instance); err != nil {
			view.MissingTokenFile = true
		}
	}
	return view, false
}

func (h *handler) handleClientAssistantConnect(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.renderError(w, r, http.StatusBadRequest, "连接 AI 助手失败", "表单无法解析，请刷新页面后重试。")
		return
	}
	formToolID := r.PostFormValue("tool")
	replaceExisting := r.PostFormValue("replace_existing") == "1"
	view, response := h.buildClientAssistantView(w, r, formToolID, replaceExisting)
	if response {
		return
	}
	if view.MissingTokenFile {
		view.Error = "本机找不到加入时生成的配置文件。请回到主页点「重新加入」。"
		h.renderPage(w, r, http.StatusBadRequest, "client-assistant-new.tmpl", pageData{
			Title: "连接 AI 助手", ClientAssistantNew: view,
		})
		return
	}
	tool, ok := assistantToolByID(view.Tools, formToolID)
	if !ok {
		view.Error = "请选择你要使用的 AI 工具。"
		h.renderPage(w, r, http.StatusBadRequest, "client-assistant-new.tmpl", pageData{
			Title: "连接 AI 助手", ClientAssistantNew: view,
		})
		return
	}
	view.FormToolID = tool.ID
	instance := h.requestClientInstance(r)
	token, err := h.cfg.PairProjectTokenSource.PairProjectToken(instance)
	if err != nil {
		view.Error = "本机找不到加入时生成的配置文件。请回到主页点「重新加入」。"
		h.renderPage(w, r, http.StatusBadRequest, "client-assistant-new.tmpl", pageData{
			Title: "连接 AI 助手", ClientAssistantNew: view,
		})
		return
	}
	autoConfigure := r.PostFormValue("auto_configure") == "1" && tool.Detected && tool.SupportsAutoConfigure
	request := AssistantSetupRequest{
		ToolID: tool.ID, ToolName: tool.Name,
		ExecutablePath:   h.assistantExecutablePath(),
		Token:            token,
		CommandArguments: []string{"mcp", "--cache", "--instance", instance},
		ReplaceExisting:  replaceExisting,
	}
	result := AssistantSetupResult{}
	if autoConfigure {
		configured, configureErr := h.cfg.AssistantSetup.Configure(request)
		if configureErr != nil {
			result = AssistantSetupResult{Reason: tool.Name + " 自动配置失败。"}
		} else {
			result = configured
		}
	}
	manual, manualErr := h.cfg.AssistantSetup.ManualGuide(request)
	if manualErr != nil {
		manual = AssistantManualGuide{JSON: "", JSONNote: "生成手动配置失败。"}
	}
	h.renderPage(w, r, http.StatusOK, "client-assistant-result.tmpl", pageData{
		Title: assistantResultTitle(result),
		AssistantResult: &AssistantResultView{
			AssistantName: clientInstanceDisplay(instance), ToolID: tool.ID, ToolName: tool.Name,
			Token: token, Setup: result, Manual: manual, TokenPersistent: true,
		},
	})
}
