package webui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type clientAssistantSetupStub struct {
	tools     []AssistantTool
	requests  []AssistantSetupRequest
	configure AssistantSetupResult
}

type stubClientAssistantState struct {
	instance string
	marked   bool
	err      error
}

func (s *stubClientAssistantState) AssistantConfigured(instance string) (bool, error) {
	return s.marked, s.err
}

func (s *stubClientAssistantState) MarkAssistantConfigured(instance string) error {
	if s.err != nil {
		return s.err
	}
	s.marked = true
	s.instance = instance
	return nil
}

func (s *clientAssistantSetupStub) DetectTools() ([]AssistantTool, error) {
	if s.tools == nil {
		s.tools = []AssistantTool{{ID: "codex", Name: "Codex", Detected: true, SupportsAutoConfigure: true}}
	}
	return s.tools, nil
}

func (s *clientAssistantSetupStub) Configure(request AssistantSetupRequest) (AssistantSetupResult, error) {
	s.requests = append(s.requests, request)
	return s.configure, nil
}

func (s *clientAssistantSetupStub) ManualGuide(request AssistantSetupRequest) (AssistantManualGuide, error) {
	arguments := append([]string(nil), request.CommandArguments...)
	if len(arguments) == 0 {
		arguments = []string{"mcp"}
	}
	commandParts := append([]string{"codex mcp add sshmgr --env SSHMGR_TOKEN=" + request.Token, "--", request.ExecutablePath}, arguments...)
	return AssistantManualGuide{
		Command:     strings.Join(commandParts, " "),
		CommandName: "配置命令",
		CommandNote: "在终端运行。",
		JSON:        `{"mcpServers":{"sshmgr":{"command":"` + request.ExecutablePath + `","args":` + argumentsJSON(arguments) + `,"env":{"SSHMGR_TOKEN":"` + request.Token + `"}}}}`,
		JSONNote:    "把 JSON 中 sshmgr 这一段放进工具配置。",
	}, nil
}

func argumentsJSON(values []string) string {
	return `["` + strings.Join(values, `","`) + `"]`
}

func newClientAssistantHandler(t *testing.T, setup AssistantSetupStore, token PairProjectTokenSource) (http.Handler, *http.Cookie) {
	t.Helper()
	handler, startup, err := New(Config{
		Role: RoleClient, Port: 18080, Servers: &stubServerSource{}, Ops: &stubOpsStore{},
		ClientInstance: "laptop",
		AssistantSetup: setup, AssistantExecutablePath: "/opt/sshmgr",
		PairProjectTokenSource: token,
	})
	if err != nil {
		t.Fatalf("构造客户端 Web UI 失败：%v", err)
	}
	response := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := response.Cookies()[0]
	response.Body.Close()
	return handler, cookie
}

func TestClientAssistantPageConfiguresWithPairTokenAndClientArguments(t *testing.T) {
	setup := &clientAssistantSetupStub{configure: AssistantSetupResult{Configured: true}}
	handler, cookie := newClientAssistantHandler(t, setup, stubPairTokenSource{token: "pair-token"})
	page := getWithCookie(t, handler, cookie, "/ui/assistants/new?joined=1")
	for _, want := range []string{"还差一步：连接 AI 助手", "Codex", "已检测到", "帮我自动写好配置", "连接"} {
		if !strings.Contains(page, want) {
			t.Fatalf("客户端 AI 助手页应包含 %q：\n%s", want, page)
		}
	}

	response := postWithCookie(t, handler, cookie, "/ui/assistants/new", hiddenInputValue(t, page, "csrf_token"), url.Values{
		"tool": {"codex"}, "auto_configure": {"1"},
	})
	body := readBody(t, response)
	for _, want := range []string{
		"已连接", "Codex 已接好", "重新打开 Codex", "列出我可以用的服务器",
		"/opt/sshmgr mcp --cache --instance laptop", "pair-token",
		"查看配置内容", "复制 JSON", "令牌保存在本机加入时生成的配置文件里",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("客户端 AI 助手结果页应包含 %q：\n%s", want, body)
		}
	}
	if len(setup.requests) != 1 {
		t.Fatalf("自动配置调用次数=%d", len(setup.requests))
	}
	request := setup.requests[0]
	if request.Token != "pair-token" || request.ExecutablePath != "/opt/sshmgr" ||
		strings.Join(request.CommandArguments, " ") != "mcp --cache --instance laptop" {
		t.Fatalf("自动配置请求不符：%#v", request)
	}
}

func TestClientAssistantExistingEntryOffersReplacement(t *testing.T) {
	setup := &clientAssistantSetupStub{configure: AssistantSetupResult{
		AlreadyExists: true,
		Reason:        "这个工具里已经有 sshmgr 配置。",
	}}
	handler, cookie := newClientAssistantHandler(t, setup, stubPairTokenSource{token: "pair-token"})
	page := getWithCookie(t, handler, cookie, "/ui/assistants/new")
	response := postWithCookie(t, handler, cookie, "/ui/assistants/new", hiddenInputValue(t, page, "csrf_token"), url.Values{
		"tool": {"codex"}, "auto_configure": {"1"},
	})
	body := readBody(t, response)
	if !strings.Contains(body, "替换成中心机的配置") || !strings.Contains(body, "replace_existing") {
		t.Fatalf("已有配置结果页应提供替换按钮：\n%s", body)
	}
}

func TestClientAssistantMissingTokenFileGuidesRejoin(t *testing.T) {
	setup := &clientAssistantSetupStub{}
	handler, cookie := newClientAssistantHandler(t, setup, stubPairTokenSource{err: errPairTokenMissingForTest})
	page := getWithCookie(t, handler, cookie, "/ui/assistants/new")
	if !strings.Contains(page, "本机找不到加入时生成的配置文件") || !strings.Contains(page, "重新加入") {
		t.Fatalf("缺少配对文件时应提示重新加入：\n%s", page)
	}
}

func TestClientAssistantPageUsesStandaloneToolLayout(t *testing.T) {
	setup := &clientAssistantSetupStub{tools: []AssistantTool{
		{ID: "codex", Name: "Codex", Detected: true, SupportsAutoConfigure: true},
		{ID: "cursor", Name: "Cursor", Detected: true},
	}}
	handler, cookie := newClientAssistantHandler(t, setup, stubPairTokenSource{token: "pair-token"})
	page := getWithCookie(t, handler, cookie, "/ui/assistants/new")
	for _, want := range []string{
		`data-auto-for="codex"`, "帮我自动写好配置", "Cursor", "已检测到",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("客户端 AI 助手页应沿用单机版工具版式，包含 %q：\n%s", want, page)
		}
	}
	if strings.Contains(page, `data-auto-for="cursor"`) {
		t.Fatalf("Cursor 不支持自动配置时不应出现对应勾选：\n%s", page)
	}
}

func TestClientAssistantConfiguredMarkerShowsTrialPrompt(t *testing.T) {
	state := &stubClientAssistantState{marked: true}
	ops := &stubClientOpsStore{stubOpsStore: &stubOpsStore{}}
	ops.statusFunc = func(string) (OpsClientStatus, error) {
		return OpsClientStatus{Instance: "laptop", AuthorityURL: "https://192.0.2.10:7878"}, nil
	}
	handler, startup, err := New(Config{
		Role: RoleClient, Port: 18080, ClientInstance: "laptop",
		Servers: &stubServerSource{rows: []ServerRow{{ID: "srv-1", Name: "web"}}},
		Ops:     ops, ClientAssistantState: state,
	})
	if err != nil {
		t.Fatalf("构造客户端 Web UI 失败：%v", err)
	}
	response := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := response.Cookies()[0]
	response.Body.Close()
	page := getWithCookie(t, handler, cookie, "/ui/")
	for _, want := range []string{"让 AI 试一次", "列出我可以用的服务器", "看看 web 的磁盘还剩多少"} {
		if !strings.Contains(page, want) {
			t.Fatalf("已配置 AI 工具但还没有操作记录的主页应包含 %q：\n%s", want, page)
		}
	}
	if strings.Contains(page, "还差一步：连接 AI 助手") {
		t.Fatalf("已经配置过 AI 工具时不应再显示连接卡片：\n%s", page)
	}
}

func TestClientAssistantCompleteWritesMarker(t *testing.T) {
	state := &stubClientAssistantState{}
	fullHandler, startup, err := New(Config{
		Role: RoleClient, Port: 18080, ClientInstance: "laptop",
		Servers: &stubServerSource{}, Ops: &stubOpsStore{},
		AssistantSetup: &clientAssistantSetupStub{}, AssistantExecutablePath: "/opt/sshmgr",
		PairProjectTokenSource: stubPairTokenSource{token: "pair-token"},
		ClientAssistantState:   state,
	})
	if err != nil {
		t.Fatalf("构造客户端 Web UI 失败：%v", err)
	}
	response := exchangeStartupToken(t, fullHandler, startup.URL("127.0.0.1:18080"))
	cookie := response.Cookies()[0]
	response.Body.Close()
	page := getWithCookie(t, fullHandler, cookie, "/ui/assistants/new")
	complete := postWithCookie(t, fullHandler, cookie, "/ui/assistants/complete", hiddenInputValue(t, page, "csrf_token"), url.Values{})
	complete.Body.Close()
	if complete.StatusCode != http.StatusSeeOther || complete.Header.Get("Location") != "/ui/" {
		t.Fatalf("完成应写标记并回主页，状态码=%d 跳转=%q", complete.StatusCode, complete.Header.Get("Location"))
	}
	if !state.marked || state.instance != "laptop" {
		t.Fatalf("完成按钮应写入标记：%+v", state)
	}
}

var errPairTokenMissingForTest = &pairTokenMissingError{}

type pairTokenMissingError struct{}

func (*pairTokenMissingError) Error() string { return "pair MCP configuration file is missing" }

func getWithCookie(t *testing.T, handler http.Handler, cookie *http.Cookie, path string) string {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Host = "127.0.0.1:18080"
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return readBody(t, recorder.Result())
}

func postWithCookie(t *testing.T, handler http.Handler, cookie *http.Cookie, path, csrfToken string, form url.Values) *http.Response {
	t.Helper()
	form.Set("csrf_token", csrfToken)
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	request.Host = "127.0.0.1:18080"
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", "http://127.0.0.1:18080")
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder.Result()
}
