package webui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/policy"
)

type stubCommandPolicySource struct {
	rules      []CommandPolicyRule
	decision   CommandPolicyDecision
	instance   string
	system     string
	command    string
	listCalls  int
	judgeCalls int
}

func (s *stubCommandPolicySource) CommandPolicyRules(instance string) ([]CommandPolicyRule, error) {
	s.listCalls++
	s.instance = instance
	return s.rules, nil
}

func (s *stubCommandPolicySource) JudgeCommand(instance, system, command string) (CommandPolicyDecision, error) {
	s.judgeCalls++
	s.instance = instance
	s.system = system
	s.command = command
	return s.decision, nil
}

type stubCommandPolicyWriter struct {
	addInput    CommandPolicyRuleInput
	addSource   CommandPolicyWriteSource
	addID       string
	deleteID    string
	deleteSrc   CommandPolicyWriteSource
	toggleID    string
	toggleOn    bool
	toggleSrc   CommandPolicyWriteSource
	toggleCalls int
}

func (s *stubCommandPolicyWriter) AddCommandPolicyRule(input CommandPolicyRuleInput, source CommandPolicyWriteSource) (string, error) {
	s.addInput = input
	s.addSource = source
	return s.addID, nil
}

func (s *stubCommandPolicyWriter) DeleteCommandPolicyRule(id string, source CommandPolicyWriteSource) error {
	s.deleteID = id
	s.deleteSrc = source
	return nil
}

func (s *stubCommandPolicyWriter) SetDefaultCommandPolicyRuleEnabled(id string, enabled bool, source CommandPolicyWriteSource) error {
	s.toggleCalls++
	s.toggleID = id
	s.toggleOn = enabled
	s.toggleSrc = source
	return nil
}

func commandPolicyTestRules() []CommandPolicyRule {
	return []CommandPolicyRule{
		{ID: "POSIX-FORMAT", Disposition: commandPolicyDispositionBlock},
		{ID: "POSIX-LOCKOUT", Disposition: commandPolicyDispositionConfirm},
		{
			ID: "CUSTOM-1", Custom: true, Disposition: commandPolicyDispositionConfirm,
			Commands: []string{"systemctl"}, Args: []string{"restart", "nginx"},
			Shells: []string{commandPolicySystemPOSIX}, Explanation: "重启服务会中断网站",
		},
	}
}

func newCommandPolicyStandalone(t *testing.T, source CommandPolicySource, writer CommandPolicyWriter) (http.Handler, *http.Cookie) {
	t.Helper()
	handler, startup, err := New(Config{
		Role: RoleStandalone, Servers: &stubServerSource{}, Access: &stubAccessStore{},
		CommandPolicy: source, CommandPolicyWriter: writer, Port: 18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()
	return handler, cookie
}

func newCommandPolicyClient(t *testing.T, source CommandPolicySource) (http.Handler, *http.Cookie) {
	t.Helper()
	handler, startup, err := New(Config{
		Role: RoleClient, Servers: &stubServerSource{}, CommandPolicy: source, Port: 18080,
	})
	if err != nil {
		t.Fatalf("构造电脑 Web UI 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()
	return handler, cookie
}

func postCommandPolicyForm(t *testing.T, handler http.Handler, cookie *http.Cookie, target string, form url.Values) *http.Response {
	t.Helper()
	page := doGetWithCookie(t, handler, cookie, "/ui/command-policy/")
	pageBody := readResponseBody(t, page)
	form.Set("csrf_token", hiddenInputValue(t, pageBody, "csrf_token"))
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Host = "127.0.0.1:18080"
	req.RemoteAddr = "198.51.100.9:45678"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://127.0.0.1:18080")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Result()
}

func TestCommandPolicyPageFollowsRole(t *testing.T) {
	source := &stubCommandPolicySource{rules: commandPolicyTestRules()}
	handler, cookie := newCommandPolicyStandalone(t, source, &stubCommandPolicyWriter{})
	response := doGetWithCookie(t, handler, cookie, "/ui/command-policy/")
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "<h1>危险命令保护</h1>") {
		t.Fatalf("单机应打开危险命令保护页，状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	for _, want := range []string{
		"有什么用", "在 AI 执行危险命令前拦下它", "试一条命令", "只做判断，不会真的执行",
		"直接拦下", "格式化磁盘", "先问你", "可能断开远程管理",
		"我自己加的规则", "systemctl restart nginx", "重启服务会中断网站",
		"它能防 AI 不小心，挡不住故意绕开",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("危险命令保护页缺少 %q：\n%s", want, body)
		}
	}
	if strings.Count(body, ">CUSTOM-1<") != 1 {
		t.Fatalf("自定义规则编号应只在详情里出现一次：\n%s", body)
	}
	if strings.Count(body, "systemctl restart nginx") != 1 {
		t.Fatalf("自定义规则标题应只显示一次命令原文：\n%s", body)
	}

	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password", now: time.Unix(1800000000, 0)}
	server, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: &stubServerSource{}, Access: &stubAccessStore{},
		CommandPolicy:       &stubCommandPolicySource{rules: commandPolicyTestRules()},
		CommandPolicyWriter: &stubCommandPolicyWriter{}, Auth: auth,
		AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
	})
	if err != nil {
		t.Fatalf("构造中心机 Web UI 失败：%v", err)
	}
	serverCookie := authoritySuccessfulLogin(t, server, "127.0.0.1:7879", "correct-password")
	serverPage := authorityGet(t, server, "127.0.0.1:7879", "/ui/command-policy/", serverCookie)
	serverBody := readResponseBody(t, serverPage)
	if serverPage.StatusCode != http.StatusOK || !strings.Contains(serverBody, "这里的规则对所有加入的电脑生效。电脑下次同步后开始用新规则。") {
		t.Fatalf("中心机页面应说明同步范围，状态码=%d 页面：\n%s", serverPage.StatusCode, serverBody)
	}

	clientHandler, clientCookie := newCommandPolicyClient(t, &stubCommandPolicySource{rules: commandPolicyTestRules()})
	clientPage := doGetWithCookie(t, clientHandler, clientCookie, "/ui/command-policy/")
	clientBody := readResponseBody(t, clientPage)
	if clientPage.StatusCode != http.StatusOK ||
		!strings.Contains(clientBody, "这台电脑只能查看当前规则。修改请到中心机的管理页面") ||
		strings.Contains(clientBody, `action="/ui/command-policy/rules/add"`) {
		t.Fatalf("电脑页面应只读，状态码=%d 页面：\n%s", clientPage.StatusCode, clientBody)
	}
}

func TestCommandPolicyTestShowsThreeResults(t *testing.T) {
	cases := []struct {
		name        string
		disposition string
		ruleID      string
		wantResult  string
		wantReason  string
		wantRule    string
	}{
		{
			name: "直接拦下", disposition: commandPolicyDispositionBlock, ruleID: "POSIX-FORMAT",
			wantResult: "会被拦下", wantReason: "格式化会清空整个磁盘或分区，数据之后找不回来。", wantRule: "格式化磁盘",
		},
		{
			name: "先问你", disposition: commandPolicyDispositionConfirm, ruleID: "POSIX-LOCKOUT",
			wantResult: "会先问你", wantReason: "改防火墙、停远程登录服务或断网卡，可能让你也连不上服务器。", wantRule: "可能断开远程管理",
		},
		{
			name: "直接执行", disposition: "", wantResult: "会直接执行",
			wantReason: "这条命令没有命中危险命令规则。",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			source := &stubCommandPolicySource{
				rules:    commandPolicyTestRules(),
				decision: CommandPolicyDecision{Disposition: test.disposition, RuleID: test.ruleID},
			}
			handler, cookie := newCommandPolicyStandalone(t, source, &stubCommandPolicyWriter{})
			response := postCommandPolicyForm(t, handler, cookie, "/ui/command-policy/test", url.Values{
				"command": {"mkfs.ext4 /dev/sdb"}, "system": {commandPolicySystemPOSIX},
			})
			body := readResponseBody(t, response)
			if response.StatusCode != http.StatusOK {
				t.Fatalf("试算状态码=%d 页面：\n%s", response.StatusCode, body)
			}
			for _, want := range []string{test.wantResult, test.wantReason, test.wantRule} {
				if want != "" && !strings.Contains(body, want) {
					t.Fatalf("试算结果缺少 %q：\n%s", want, body)
				}
			}
			if source.command != "mkfs.ext4 /dev/sdb" || source.system != commandPolicySystemPOSIX {
				t.Fatalf("试算传参不符：%+v", source)
			}
		})
	}
}

func TestCommandPolicyWriteActions(t *testing.T) {
	source := &stubCommandPolicySource{rules: commandPolicyTestRules()}
	writer := &stubCommandPolicyWriter{addID: "CUSTOM-2"}
	handler, cookie := newCommandPolicyStandalone(t, source, writer)

	added := postCommandPolicyForm(t, handler, cookie, "/ui/command-policy/rules/add", url.Values{
		"command": {"systemctl"}, "args": {"restart nginx"}, "disposition": {"block"},
		"reason": {"重启服务会中断网站"}, "system": {"powershell", "cmd"},
	})
	addedBody := readResponseBody(t, added)
	if added.StatusCode != http.StatusSeeOther || added.Header.Get("Location") != "/ui/command-policy/?added=CUSTOM-2" {
		t.Fatalf("新增规则状态码=%d 跳转=%q 页面：\n%s", added.StatusCode, added.Header.Get("Location"), addedBody)
	}
	if writer.addInput.Command != "systemctl" ||
		strings.Join(writer.addInput.Args, ",") != "restart,nginx" ||
		writer.addInput.Disposition != commandPolicyDispositionBlock ||
		writer.addInput.Explanation != "重启服务会中断网站" ||
		strings.Join(writer.addInput.Shells, ",") != "powershell,cmd" ||
		writer.addSource.RemoteAddress != "198.51.100.9" {
		t.Fatalf("新增规则传参不符：%+v", writer)
	}
	source.rules = append(source.rules, CommandPolicyRule{
		ID: "CUSTOM-2", Custom: true, Disposition: commandPolicyDispositionBlock,
		Commands: []string{"systemctl"}, Args: []string{"restart", "nginx"},
	})
	addedPage := doGetWithCookie(t, handler, cookie, added.Header.Get("Location"))
	addedPageBody := readResponseBody(t, addedPage)
	if !strings.Contains(addedPageBody, "已添加规则：systemctl restart nginx。可以在上面试一条命令") {
		t.Fatalf("新增后应提示试算：\n%s", addedPageBody)
	}

	disabled := postCommandPolicyForm(t, handler, cookie, "/ui/command-policy/default-rules/toggle", url.Values{
		"id": {"POSIX-FORMAT"}, "enabled": {"0"}, "confirm": {"1"},
	})
	disabledBody := readResponseBody(t, disabled)
	if disabled.StatusCode != http.StatusSeeOther || writer.toggleID != "POSIX-FORMAT" || writer.toggleOn {
		t.Fatalf("关闭内置规则状态码=%d 传参=%+v 页面：\n%s", disabled.StatusCode, writer, disabledBody)
	}
	enabled := postCommandPolicyForm(t, handler, cookie, "/ui/command-policy/default-rules/toggle", url.Values{
		"id": {"POSIX-FORMAT"}, "enabled": {"1"},
	})
	enabledBody := readResponseBody(t, enabled)
	if enabled.StatusCode != http.StatusSeeOther || writer.toggleID != "POSIX-FORMAT" || !writer.toggleOn {
		t.Fatalf("重新开启内置规则状态码=%d 传参=%+v 页面：\n%s", enabled.StatusCode, writer, enabledBody)
	}

	deleted := postCommandPolicyForm(t, handler, cookie, "/ui/command-policy/rules/delete", url.Values{
		"id": {"CUSTOM-1"}, "confirm": {"1"},
	})
	deletedBody := readResponseBody(t, deleted)
	if deleted.StatusCode != http.StatusSeeOther || writer.deleteID != "CUSTOM-1" ||
		writer.deleteSrc.RemoteAddress != "198.51.100.9" {
		t.Fatalf("删除规则状态码=%d 传参=%+v 页面：\n%s", deleted.StatusCode, writer, deletedBody)
	}
}

func TestCommandPolicyClientRejectsWritesAndCSRFIsRequired(t *testing.T) {
	clientHandler, clientCookie := newCommandPolicyClient(t, &stubCommandPolicySource{rules: commandPolicyTestRules()})
	clientWrite := postCommandPolicyForm(t, clientHandler, clientCookie, "/ui/command-policy/rules/add", url.Values{
		"command": {"systemctl"}, "reason": {"test"},
	})
	clientBody := readResponseBody(t, clientWrite)
	if clientWrite.StatusCode != http.StatusNotFound {
		t.Fatalf("电脑写路由不应存在，状态码=%d 页面：\n%s", clientWrite.StatusCode, clientBody)
	}

	source := &stubCommandPolicySource{rules: commandPolicyTestRules()}
	writer := &stubCommandPolicyWriter{}
	handler, cookie := newCommandPolicyStandalone(t, source, writer)
	page := doGetWithCookie(t, handler, cookie, "/ui/command-policy/")
	pageBody := readResponseBody(t, page)
	form := url.Values{"command": {"systemctl"}, "reason": {"test"}}
	req := httptest.NewRequest(http.MethodPost, "/ui/command-policy/rules/add", strings.NewReader(form.Encode()))
	req.Host = "127.0.0.1:18080"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://127.0.0.1:18080")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	response := rec.Result()
	responseBody := readResponseBody(t, response)
	if response.StatusCode != http.StatusForbidden || writer.addInput.Command != "" {
		t.Fatalf("缺少防跨站请求伪造令牌应拒绝，状态码=%d 传参=%+v 页面：\n%s", response.StatusCode, writer, responseBody)
	}
	if !strings.Contains(pageBody, `name="csrf_token"`) {
		t.Fatalf("页面应提供防跨站请求伪造令牌：\n%s", pageBody)
	}
}

func TestAuthorityCommandPolicyWritesRequireReverify(t *testing.T) {
	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password", now: time.Unix(1800000000, 0)}
	server, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: &stubServerSource{}, Access: &stubAccessStore{},
		CommandPolicy:       &stubCommandPolicySource{rules: commandPolicyTestRules()},
		CommandPolicyWriter: &stubCommandPolicyWriter{}, Auth: auth,
		AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
		Now: func() time.Time { return auth.now },
	})
	if err != nil {
		t.Fatalf("构造中心机 Web UI 失败：%v", err)
	}
	cookie := authoritySuccessfulLogin(t, server, "127.0.0.1:7879", "correct-password")
	auth.now = auth.now.Add(6 * time.Minute)
	page := authorityGet(t, server, "127.0.0.1:7879", "/ui/command-policy/", cookie)
	pageBody := readResponseBody(t, page)
	rejected := authorityPostForm(t, server, "127.0.0.1:7879", "/ui/command-policy/default-rules/toggle", url.Values{
		"csrf_token": {hiddenInputValue(t, pageBody, "csrf_token")},
		"id":         {"POSIX-FORMAT"}, "enabled": {"0"}, "confirm": {"1"},
	}, cookie)
	rejectedBody := readResponseBody(t, rejected)
	want := "/ui/reverify?next=" + url.QueryEscape("/ui/command-policy/?reverify=1")
	if rejected.StatusCode != http.StatusSeeOther || rejected.Header.Get("Location") != want {
		t.Fatalf("中心机修改规则应先重新验证，状态码=%d 跳转=%q 页面：\n%s",
			rejected.StatusCode, rejected.Header.Get("Location"), rejectedBody)
	}
}

func TestCommandPolicyBuiltInCopyCoversEveryBuiltInRule(t *testing.T) {
	for _, info := range policy.DefaultRuleInfos() {
		copyData := commandPolicyBuiltInRuleCopy[info.ID]
		if copyData.Name == "" || copyData.Why == "" || copyData.Example == "" || copyData.Systems == "" {
			t.Fatalf("内置规则 %q 缺少页面文案：%+v", info.ID, copyData)
		}
	}
}
