package webui

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func (s *stubOpsStore) QueryClientAudit(instance string, query OpsAuditQuery) ([]OpsAuditRow, error) {
	s.clientInstance = instance
	s.clientLimit = query.Limit
	if s.clientErr != nil {
		return nil, s.clientErr
	}
	rows := make([]OpsAuditRow, 0, len(s.clientRows))
	for _, row := range s.clientRows {
		if clientAuditRowMatchesQuery(row, query) {
			rows = append(rows, row)
		}
	}
	if query.Limit > 0 && len(rows) > query.Limit {
		rows = rows[:query.Limit]
	}
	return rows, nil
}

func clientAuditRowMatchesQuery(row OpsAuditRow, query OpsAuditQuery) bool {
	if query.Since != 0 && row.TS.Unix() < query.Since {
		return false
	}
	if query.Source != "" && row.Source != query.Source {
		return false
	}
	if query.OwnerOnly && row.ProjectID != "" {
		return false
	}
	if len(query.Projects) > 0 && query.Projects[0] != row.ProjectID {
		return false
	}
	if len(query.Servers) > 0 && query.Servers[0] != row.ServerID {
		return false
	}
	if len(query.Actions) > 0 && !clientAuditRowHasValue(query.Actions, row.Action) {
		return false
	}
	if len(query.Statuses) > 0 && !clientAuditRowHasValue(query.Statuses, row.Status) {
		return false
	}
	return true
}

func clientAuditRowHasValue(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func testClientAuditRows() []OpsAuditRow {
	return []OpsAuditRow{
		{
			TS: time.Unix(1800000100, 0), Action: "cache.pull", Command: "同步成功",
			Status: "ok", Source: "web_ui", SourceIP: "127.0.0.1",
		},
		{
			TS: time.Unix(1800000000, 0), ProjectID: "proj_1", ServerID: "srv_1",
			Action: "exec", Command: "uptime", Status: "error", ExitCode: 3,
			DurationMS: 12, Source: "agent",
		},
	}
}

func TestOpsClientAuditPageReadsStartupInstance(t *testing.T) {
	ops := &stubOpsStore{clientRows: testClientAuditRows()}
	handler, startup, err := New(Config{
		Role: RoleClient, Servers: &stubServerSource{}, Ops: ops,
		ClientInstance: "laptop", Port: 18080,
	})
	if err != nil {
		t.Fatalf("构造电脑 Web UI Handler 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	response := doGetWithCookie(t, handler, cookie, "/ui/ops/client-audit")
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "<h1>操作记录</h1>") ||
		!strings.Contains(body, "命令原文会保存；命令的输出不会保存") {
		t.Fatalf("电脑应打开统一的操作记录页，状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	if !strings.Contains(body, `aria-label="一级导航"`) || !strings.Contains(body, `href="/ui/more/"`) {
		t.Fatalf("电脑导航应显示更多标签：\n%s", body)
	}
	if !strings.Contains(body, `class="record-list"`) ||
		!strings.Contains(body, `<p class="record-content">执行了命令</p>`) ||
		!strings.Contains(body, `<pre class="record-command">uptime</pre>`) ||
		!strings.Contains(body, `name="recent"`) {
		t.Fatalf("电脑操作记录页应有卡片、动作说明、命令原文与筛选：\n%s", body)
	}
	if !strings.Contains(body, "laptop") {
		t.Fatalf("本机审计页应显示当前实例名：\n%s", body)
	}
	newest := strings.Index(body, "cache.pull")
	older := strings.Index(body, `<pre class="record-command">uptime</pre>`)
	if newest < 0 || older < 0 || newest > older {
		t.Fatalf("本机审计页应最新记录在前：\n%s", body)
	}
	if ops.clientInstance != "laptop" || ops.clientLimit != 101 {
		t.Fatalf("处理器应把启动实例与读取条数传给窄接口：instance=%q limit=%d", ops.clientInstance, ops.clientLimit)
	}
}

func TestOpsClientAuditPageAppliesSimplifiedFilters(t *testing.T) {
	ops := &stubOpsStore{clientRows: testClientAuditRows()}
	handler, startup, err := New(Config{
		Role: RoleClient, Servers: &stubServerSource{rows: []ServerRow{{ID: "srv_1", Name: "db-1"}}},
		Ops: ops, ClientInstance: "laptop", Port: 18080,
		Now: func() time.Time { return time.Unix(1800000120, 0) },
	})
	if err != nil {
		t.Fatalf("构造电脑 Web UI Handler 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	response := doGetWithCookie(t, handler, cookie, "/ui/ops/client-audit?recent=7d&view=ai_commands&project=proj_1&server=srv_1")
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("电脑操作记录筛选应打开页面，状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	if strings.Contains(body, "更新了本机数据") || !strings.Contains(body, `<pre class="record-command">uptime</pre>`) {
		t.Fatalf("电脑筛选后应只剩 AI 命令：\n%s", body)
	}
	if !strings.Contains(body, `<option value="proj_1" selected>AI 助手</option>`) ||
		!strings.Contains(body, `<option value="srv_1" selected>db-1</option>`) {
		t.Fatalf("电脑筛选下拉应回填 AI 助手与服务器：\n%s", body)
	}
	if strings.Contains(body, ">proj_1<") {
		t.Fatalf("电脑操作记录页不应把 AI 助手编号当作名字显示：\n%s", body)
	}
	if !strings.Contains(body, `<p class="record-actor">AI 助手</p>`) ||
		!strings.Contains(body, `<p class="record-server">db-1</p>`) ||
		!strings.Contains(body, `<dt>服务器编号</dt><dd>srv_1</dd>`) {
		t.Fatalf("电脑操作记录页应显示 AI 助手与服务器名，编号只放在详情里：\n%s", body)
	}
}

func TestOpsClientAuditPageReplacesUnknownIDsWithReadableLabels(t *testing.T) {
	ops := &stubOpsStore{clientRows: []OpsAuditRow{
		{
			TS: time.Unix(1800000200, 0), ProjectID: "proj_named", ProjectName: "写作助手",
			ServerID: "srv_missing", Action: "exec", Command: "uptime", Status: "ok", Source: "agent",
		},
		{
			TS: time.Unix(1800000100, 0), ProjectID: "proj_unknown",
			ServerID: "srv_1", Action: "exec", Command: "date", Status: "ok", Source: "agent",
		},
	}}
	handler, startup, err := New(Config{
		Role: RoleClient, Servers: &stubServerSource{rows: []ServerRow{{ID: "srv_1", Name: "db-1"}}},
		Ops: ops, ClientInstance: "laptop", Port: 18080,
		Now: func() time.Time { return time.Unix(1800000300, 0) },
	})
	if err != nil {
		t.Fatalf("构造电脑 Web UI Handler 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	response := doGetWithCookie(t, handler, cookie, "/ui/ops/client-audit")
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("电脑操作记录页应打开，状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	for _, want := range []string{
		`<p class="record-actor">写作助手</p>`,
		`<p class="record-actor">AI 助手</p>`,
		`<p class="record-server">已不能用的服务器</p>`,
		`<p class="record-server">db-1</p>`,
		`<dt>服务器编号</dt><dd>srv_missing</dd>`,
		`<option value="proj_named">写作助手</option>`,
		`<option value="proj_unknown">AI 助手</option>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("电脑操作记录页应包含 %q：\n%s", want, body)
		}
	}
	for _, forbidden := range []string{">proj_named<", ">proj_unknown<", `<p class="record-server">srv_missing</p>`} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("电脑操作记录页不应直接显示内部编号 %q：\n%s", forbidden, body)
		}
	}
}

func TestOpsClientAuditRoutesFollowRole(t *testing.T) {
	client, clientStartup, err := New(Config{
		Role: RoleClient, Servers: &stubServerSource{}, Ops: &stubOpsStore{},
		ClientInstance: "laptop", Port: 18080,
	})
	if err != nil {
		t.Fatal(err)
	}
	clientSession := exchangeStartupToken(t, client, clientStartup.URL("127.0.0.1:18080"))
	clientCookie := clientSession.Cookies()[0]
	clientSession.Body.Close()

	root := doGetWithCookie(t, client, clientCookie, "/ui/ops/")
	root.Body.Close()
	if root.StatusCode != http.StatusSeeOther || root.Header.Get("Location") != "/ui/ops/client" {
		t.Fatalf("电脑运维入口应跳转电脑页，状态码=%d 跳转=%q", root.StatusCode, root.Header.Get("Location"))
	}
	for _, path := range []string{"/ui/ops/backup", "/ui/ops/settings"} {
		resp := doGetWithCookie(t, client, clientCookie, path)
		body := readResponseBody(t, resp)
		if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "页面不存在") {
			t.Fatalf("电脑不应注册 %s，状态码=%d 页面：\n%s", path, resp.StatusCode, body)
		}
	}

	standalone, standaloneStartup, err := New(Config{
		Role: RoleStandalone, Servers: &stubServerSource{}, Access: &stubAccessStore{},
		Ops: &stubOpsStore{}, Port: 18080,
	})
	if err != nil {
		t.Fatal(err)
	}
	standaloneSession := exchangeStartupToken(t, standalone, standaloneStartup.URL("127.0.0.1:18080"))
	standaloneCookie := standaloneSession.Cookies()[0]
	standaloneSession.Body.Close()
	for _, path := range []string{"/ui/ops/client", "/ui/ops/client/sync", "/ui/ops/client/instance"} {
		standalonePage := doGetWithCookie(t, standalone, standaloneCookie, path)
		standaloneBody := readResponseBody(t, standalonePage)
		if standalonePage.StatusCode != http.StatusNotFound {
			t.Fatalf("单机不应注册 %s，状态码=%d", path, standalonePage.StatusCode)
		}
		if strings.Contains(standaloneBody, "电脑页") {
			t.Fatalf("单机导航不应显示电脑页入口：\n%s", standaloneBody)
		}
	}

	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password"}
	authority, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: &stubServerSource{}, Access: &stubAccessStore{}, Ops: &stubOpsStore{},
		Auth: auth, AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
	})
	if err != nil {
		t.Fatal(err)
	}
	authorityCookie := authoritySuccessfulLogin(t, authority, "127.0.0.1:7879", "correct-password")
	for _, path := range []string{"/ui/ops/client", "/ui/ops/client/sync", "/ui/ops/client/instance"} {
		authorityPage := authorityGet(t, authority, "127.0.0.1:7879", path, authorityCookie)
		authorityPage.Body.Close()
		if authorityPage.StatusCode != http.StatusNotFound {
			t.Fatalf("中心机不应注册 %s，状态码=%d", path, authorityPage.StatusCode)
		}
	}
}
