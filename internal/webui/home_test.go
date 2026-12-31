package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAuthorityHomePageShowsTwoStepsAndFourTabs(t *testing.T) {
	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password"}
	access := &stubAccessStore{
		profiles: []AccessProfileSummary{{ID: "profile-1", Name: "全部"}, {ID: "profile-2", Name: "训练机"}},
		pairings: []AccessPairingSummary{
			{ID: "pair-1", Name: "macbook-air", ShortCode: "314159", HasShortCode: true, State: "pending"},
			{ID: "pair-2", Name: "old-request", State: "completed"},
		},
	}
	software := &stubSoftwareInventorySource{devices: []SoftwareInventoryDeviceSummary{
		{Name: "工作站", Status: SoftwareInventoryStatus{Managed: true}, StatusLabels: []string{"正常"}},
		{Name: "软路由", Status: SoftwareInventoryStatus{Managed: true}, StatusLabels: []string{"清单过期"}},
	},
	}
	ops := &stubOpsStore{rows: []OpsAuditRow{
		{ID: 12, TS: time.Unix(1800000120, 0), Action: "cache.pull", Command: "电脑 mini6-claude 完成同步", Status: "ok"},
		{ID: 11, TS: time.Unix(1800000060, 0), Action: "secret.grant", Command: "密码与密钥 HF_TOKEN 授权给 3090x2", Status: "ok"},
		{ID: 10, TS: time.Unix(1800000000, 0), Action: "server.edit", Status: "ok"},
		{ID: 9, TS: time.Unix(1799999940, 0), Action: "future.action", Status: "ok"},
	}}
	handler, _, err := NewAuthority(Config{
		Role: RoleServer,
		Servers: &stubServerSource{rows: []ServerRow{
			{ID: "srv-web", Name: "web-1", User: "deploy", Host: "192.0.2.10", Port: 22},
			{ID: "srv-db", Name: "db-1", User: "root", Host: "192.0.2.11", Port: 22, NeedsAttention: true},
			{ID: "srv-gpu", Name: "gpu-1", User: "root", Host: "192.0.2.12", Port: 22, NeedsAttention: true},
		}},
		Access:            access,
		SoftwareInventory: software,
		Ops:               ops,
		Auth:              auth,
		AllowedHosts:      []string{"127.0.0.1"},
		Port:              7879,
		Now:               func() time.Time { return time.Unix(1800000120, 0) },
	})
	if err != nil {
		t.Fatalf("构造中心机 Web UI 失败：%v", err)
	}
	cookie := authoritySuccessfulLogin(t, handler, "127.0.0.1:7879", "correct-password")
	response := authorityGet(t, handler, "127.0.0.1:7879", "/ui/", cookie)
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "<h1>主页</h1>") {
		t.Fatalf("中心机主页应是主页，状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	for _, want := range []string{
		`aria-label="一级导航"`,
		`href="/ui/"`,
		`href="/ui/servers/"`,
		`href="/ui/clients/"`,
		`href="/ui/more/"`,
		"主页", "服务器", "电脑", "更多",
		"两步开始用", "添加服务器", "让一台电脑加入",
		"macbook-air 想加入，等你批准",
		"6 位数字 314 159",
		`href="/ui/clients/pairing/pair-1"`,
		`hx-get="/ui/home/pairings"`, `hx-trigger="every 3s"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("中心机主页缺少 %q：\n%s", want, body)
		}
	}
	for _, forbidden := range []string{"future.action", "概况", "最近变化", "一切正常", ">授权<"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("两步未完成时主页不应显示 %q：\n%s", forbidden, body)
		}
	}
	if strings.Contains(body, "sshmgr 中心机") || strings.Contains(body, `class="home-kicker"`) {
		t.Fatalf("中心机主页标题不应保留小标题：\n%s", body)
	}
	if strings.Contains(body, "缺备注") {
		t.Fatalf("这个替身数据来源没有实现缺备注查询，主页不得显示缺备注待办：\n%s", body)
	}
	for _, oldNavigation := range []string{
		`href="/ui/access/"`, `href="/ui/access/profiles">Profile`, `href="/ui/access/projects"`,
		`href="/ui/access/device-codes"`, `href="/ui/secrets/"`, `href="/ui/shares/"`,
		`href="/ui/software-inventory/"`, `href="/ui/topology/"`, `href="/ui/ops/audit"`,
	} {
		if strings.Contains(body, oldNavigation) {
			t.Fatalf("一级导航不得保留旧入口 %q：\n%s", oldNavigation, body)
		}
	}
}

func TestStandaloneNavigationShowsAssistantTabAndHomeSteps(t *testing.T) {
	handler, startup, err := New(Config{
		Role:    RoleStandalone,
		Servers: &stubServerSource{rows: []ServerRow{{Name: "web-1"}}},
		Access:  &stubAccessStore{},
		Ops:     &stubOpsStore{},
		Port:    18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	request := httptest.NewRequest(http.MethodGet, "/ui/", nil)
	request.Host = "127.0.0.1:18080"
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	body := recorder.Body.String()
	for _, want := range []string{"主页", "服务器", "AI 助手", "更多"} {
		if !strings.Contains(body, want) {
			t.Fatalf("单机一级导航应保留 %q：\n%s", want, body)
		}
	}
	for _, want := range []string{
		"三步开始用", ">2</span>", ">3</span>", ">✓</span>", "<h3>添加服务器</h3>", "<h3>连接 AI 助手</h3>", "<h3>让 AI 试一次</h3>",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("单机主页应包含新手步骤 %q：\n%s", want, body)
		}
	}
	if strings.Contains(body, `href="/ui/authorization/"`) || strings.Contains(body, ">授权<") {
		t.Fatalf("单机一级导航不应显示授权标签：\n%s", body)
	}
	if strings.Contains(body, `href="/ui/access/pairing"`) || strings.Contains(body, ">电脑<") {
		t.Fatalf("单机没有电脑数据，应隐藏电脑标签：\n%s", body)
	}
	if strings.Contains(body, "一切正常，没有等待处理的事项") {
		t.Fatalf("三步未完成时主页不应显示一切正常：\n%s", body)
	}
	if strings.Contains(body, "概况") || strings.Contains(body, "最近活动") {
		t.Fatalf("三步未完成时主页不应显示概况与最近活动：\n%s", body)
	}
	if strings.Contains(body, "列出我可以用的服务器") || strings.Contains(body, "看看 web-1 的磁盘还剩多少") {
		t.Fatalf("示例话只应在第三步是当前步骤时显示：\n%s", body)
	}
}

func TestStandaloneHomeShowsOverviewAfterThreeStepsComplete(t *testing.T) {
	access := &nextStepAccessStore{
		profiles: []AccessProfileSummary{{
			ID: "profile-1", Name: "AI 助手 · agent",
			Servers: []AccessServerRef{{ID: "srv-1", Name: "web"}},
		}},
		projects: []AccessProjectSummary{{ID: "project-1", Name: "agent", Status: "active", ProfileID: "profile-1"}},
	}
	handler, startup, err := New(Config{
		Role:    RoleStandalone,
		Servers: &stubServerSource{rows: []ServerRow{{ID: "srv-1", Name: "web"}}},
		Access:  access, Ops: &stubOpsStore{rows: []OpsAuditRow{
			{ProjectID: "project-1", Action: "exec", Command: "df -h", Status: "ok"},
		}}, Port: 18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	body := readResponseBody(t, doGetWithCookie(t, handler, cookie, "/ui/"))
	for _, want := range []string{
		"<h1>主页</h1>", "概况", "服务器", "AI 助手", "最近活动", "df -h",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("三步完成后的主页应包含 %q：\n%s", want, body)
		}
	}
	if strings.Contains(body, "一切正常，没有等待处理的事项") {
		t.Fatalf("没有待办事项时，单机主页不应显示「待你处理」整块：\n%s", body)
	}
	for _, hidden := range []string{"三步开始用", "owner", "profile"} {
		if strings.Contains(body, hidden) {
			t.Fatalf("三步完成后的单机主页不应显示 %q：\n%s", hidden, body)
		}
	}
}

func TestStandaloneHomeRecentChangesUseHumanSentences(t *testing.T) {
	at := time.Date(2026, 12, 30, 17, 30, 0, 0, time.UTC)
	rows := []OpsAuditRow{
		{TS: at, ProjectName: "Claude Code", ServerName: "web-1", Action: "exec", Command: "df -h", Status: "ok"},
		{TS: at, ProjectName: "Claude Code", ServerName: "web-1", Action: "exec", Command: strings.Repeat("x", 100), Status: "error"},
		{TS: at, Command: `{"id":"srv-1","name":"web-1"}`, Action: "server.add", Status: "ok"},
		{TS: at, ProjectName: "Claude Code", Command: `{"id":"proj-1","name":"Claude Code"}`, Action: "project.add", Status: "ok"},
		{TS: at, Command: `{"id":"unknown"}`, Action: "future.action", Status: "ok"},
	}

	changes := standaloneHomeRecentChanges(rows)
	want := []string{
		"Claude Code 在 web-1 上执行：df -h",
		"Claude Code 在 web-1 上执行：" + strings.Repeat("x", 80) + "…（失败）",
		"添加了服务器 web-1",
		"连接了 AI 助手 Claude Code",
		"其他操作",
	}
	for index, expected := range want {
		if changes[index].Summary != expected {
			t.Fatalf("最近活动第 %d 行=%q，应为 %q；全部=%#v", index, changes[index].Summary, expected, changes)
		}
	}
	for _, row := range changes {
		if strings.HasPrefix(row.Summary, "{") || strings.Contains(row.Summary, `"id"`) {
			t.Fatalf("单机最近活动不得显示原始 JSON：%#v", changes)
		}
	}
}

func TestServerHomeRecentChangesGroupJoinAuditRows(t *testing.T) {
	newer := time.Date(2026, 12, 30, 17, 30, 10, 0, time.UTC)
	older := time.Date(2026, 12, 30, 17, 29, 50, 0, time.UTC)
	rows := []OpsAuditRow{
		{TS: newer, Action: "pair.finish", Command: `{"name":"alex-laptop"}`},
		{TS: newer.Add(-time.Second), Action: "pair.mint", Command: `{"name":"alex-laptop"}`},
		{TS: newer.Add(-2 * time.Second), Action: "pair.project-create", Command: `{"name":"pair-alex-laptop"}`},
		{TS: newer.Add(-3 * time.Second), Action: "pair.project-rotate", Command: `{"name":"pair-alex-laptop"}`},
		{TS: older, Action: "profile.grant", Command: `{"profile":"alex-laptop"}`},
		{TS: older.Add(-time.Second), Action: "pair.enroll", Command: `{"name":"alex-laptop"}`},
	}

	changes := serverHomeRecentChanges(rows)
	if len(changes) != 1 || changes[0].Summary != "alex-laptop 加入了" {
		t.Fatalf("同一次加入的审计行应合并成一条，实际 %#v", changes)
	}
	if changes[0].TimeText != newer.Local().Format("2006-01-02 15:04:05") {
		t.Fatalf("中心机最近变化应使用本机时区：%q", changes[0].TimeText)
	}
}

func TestServerHomeRecentChangesKeepProfileOnlyRowsSeparate(t *testing.T) {
	at := time.Date(2026, 12, 30, 17, 30, 0, 0, time.UTC)
	rows := []OpsAuditRow{
		{TS: at, Action: "profile.add", Command: `{"profile":"site-only"}`, Status: "ok"},
		{TS: at.Add(-time.Second), Action: "profile.grant", Command: `{"profile":"site-only","servers":"2台:web-1,db-1"}`, Status: "ok"},
		{TS: at.Add(-2 * time.Second), Action: "cache-token.add", Command: `{"name":"site-only"}`, Status: "ok"},
	}

	changes := serverHomeRecentChanges(rows)
	if len(changes) != 3 {
		t.Fatalf("没有配对动作时不应合并成一条，实际 %#v", changes)
	}
	for _, change := range changes {
		if strings.Contains(change.Summary, "加入了") {
			t.Fatalf("只新建权限分组不应误报加入，实际 %#v", changes)
		}
	}
}

func TestClientHomeRecentChangesTranslateSyncAuditAndCollapseRepeats(t *testing.T) {
	newest := time.Date(2026, 12, 30, 17, 30, 10, 0, time.UTC)
	rows := []OpsAuditRow{
		{TS: newest, Action: "cache.pull", Status: "ok",
			Command: `{"result":"ok","snapshot_revision":7,"server_count":2}`},
		{TS: newest.Add(-time.Minute), Action: "cache.pull", Status: "ok",
			Command: `{"result":"ok","snapshot_revision":6,"server_count":2}`},
		{TS: newest.Add(-2 * time.Minute), ProjectName: "Claude Code", ServerName: "web-1",
			Action: "exec", Command: "df -h", Status: "ok"},
		{TS: newest.Add(-3 * time.Minute), Action: "cache.pull", Status: "error",
			Command: `{"detail":"connect refused","result":"error","server_count":0,"snapshot_revision":0}`},
	}

	changes := clientHomeRecentChanges(rows)
	want := []string{
		"更新了本机数据，能用 2 台服务器",
		"df -h",
		"更新本机数据失败",
	}
	if len(changes) != len(want) {
		t.Fatalf("连续同步只保留最新一条，实际 %#v", changes)
	}
	for index, expected := range want {
		if changes[index].Summary != expected {
			t.Fatalf("最近活动第 %d 行=%q，应为 %q；全部=%#v", index, changes[index].Summary, expected, changes)
		}
	}
	for _, row := range changes {
		if strings.HasPrefix(row.Summary, "{") || strings.Contains(row.Summary, "server_count") {
			t.Fatalf("电脑最近活动不得显示原始 JSON：%#v", changes)
		}
	}
	if changes[0].TimeText != newest.Local().Format("2006-01-02 15:04:05") {
		t.Fatalf("电脑最近活动应使用本机时区：%q", changes[0].TimeText)
	}
}

func TestServerHomeRecentChangesOmitUnmappedActions(t *testing.T) {
	at := time.Date(2026, 12, 30, 17, 30, 0, 0, time.UTC)
	changes := serverHomeRecentChanges([]OpsAuditRow{
		{TS: at, Action: "future.action", Status: "ok"},
		{TS: at, Action: "server.add", Command: `{"name":"web-1"}`, Status: "ok"},
	})
	if len(changes) != 1 || changes[0].Summary != "添加了服务器 web-1" {
		t.Fatalf("未映射动作不应出现在中心机主页，实际 %#v", changes)
	}
}

func TestServerHomeRecentChangesSkipNoiseAndFillLimit(t *testing.T) {
	at := time.Date(2026, 12, 30, 17, 30, 0, 0, time.UTC)
	rows := []OpsAuditRow{
		{TS: at, Action: "device.add", Command: `{"name":"工作站"}`, Status: "ok"},
		{TS: at.Add(-time.Second), Action: "pin-tofu", Command: `{"name":"web-1"}`, Status: "ok"},
		{TS: at.Add(-2 * time.Second), Action: "server.add", Command: `{"name":"web-1"}`, Status: "ok"},
		{TS: at.Add(-3 * time.Second), Action: "admin.login", Status: "ok"},
		{TS: at.Add(-4 * time.Second), Action: "backup.create", Status: "ok"},
		{TS: at.Add(-5 * time.Second), Action: "server.edit", Command: `{"name":"web-1"}`, Status: "ok"},
		{TS: at.Add(-6 * time.Second), Action: "project.add", Command: `{"name":"Claude Code"}`, Status: "ok"},
	}

	changes := serverHomeRecentChanges(rows)
	if len(changes) != 5 {
		t.Fatalf("过滤背景记录后仍应显示 5 条，实际 %#v", changes)
	}
	for _, row := range changes {
		if strings.Contains(row.Summary, "添加了机器") || strings.Contains(row.Summary, "首次记录了主机密钥指纹") {
			t.Fatalf("中心机主页不应显示背景记录，实际 %#v", changes)
		}
	}
	if changes[0].Summary != "添加了服务器 web-1" {
		t.Fatalf("第一条最近变化应为 %q，实际 %#v", "添加了服务器 web-1", changes)
	}
}

func TestClientHomePageIsReadOnlyAndUsesClientAudit(t *testing.T) {
	handler, startup, err := New(Config{
		Role:    RoleClient,
		Servers: &stubServerSource{rows: []ServerRow{{ID: "srv-1", Name: "web-1"}}},
		Ops: &stubOpsStore{clientRows: []OpsAuditRow{
			{ID: 9, TS: time.Unix(1800000090, 0), Action: "client.sync", ServerName: "web-1"},
		}},
		Port: 18080,
	})
	if err != nil {
		t.Fatalf("构造电脑 Web UI 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	request := httptest.NewRequest(http.MethodGet, "/ui/", nil)
	request.Host = "127.0.0.1:18080"
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	body := recorder.Body.String()
	for _, want := range []string{
		"<h1>主页</h1>",
		"已加入中心机",
		"还差一步：连接 AI 助手",
		"web-1",
		"更新了本机数据 · web-1",
		`href="/ui/assistants/new"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("电脑主页应包含 %q：\n%s", want, body)
		}
	}
	if strings.Contains(body, "添加服务器") || strings.Contains(body, `class="owner-badge"`) {
		t.Fatalf("电脑主页是只读视图，不应出现添加按钮或管理员标记：\n%s", body)
	}
	if strings.Contains(body, "按已启用的设备码统计") || strings.Contains(body, "进入授权管理") {
		t.Fatalf("电脑看不到中心机的电脑与 profile 数据，不应显示这两个计数磁贴：\n%s", body)
	}
}

func TestServerListMovesToServersPathAndOldAttentionPathRedirects(t *testing.T) {
	handler, startup, err := New(Config{
		Role:    RoleStandalone,
		Servers: &stubServerSource{rows: []ServerRow{{ID: "srv-1", Name: "web-1"}, {ID: "srv-2", Name: "db-1", NeedsAttention: true}}},
		Access:  &stubAccessStore{},
		Port:    18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	newList := doGetWithCookie(t, handler, cookie, "/ui/servers/")
	newListBody := readResponseBody(t, newList)
	if newList.StatusCode != http.StatusOK || !strings.Contains(newListBody, "<h1>服务器") ||
		!strings.Contains(newListBody, "web-1") || !strings.Contains(newListBody, "db-1") {
		t.Fatalf("服务器页应在 /ui/servers/ 保持可用，状态码=%d 页面：\n%s", newList.StatusCode, newListBody)
	}
	if !strings.Contains(newListBody, `href="/ui/servers/" aria-current="page"`) {
		t.Fatalf("服务器页的一级导航应标记当前标签：\n%s", newListBody)
	}

	oldAttention := doGetWithCookie(t, handler, cookie, "/ui/?attention=1")
	oldAttention.Body.Close()
	if oldAttention.StatusCode != http.StatusSeeOther ||
		oldAttention.Header.Get("Location") != "/ui/servers/?attention=1" {
		t.Fatalf("旧服务器过滤地址应重定向到新服务器页，状态码=%d 跳转=%q",
			oldAttention.StatusCode, oldAttention.Header.Get("Location"))
	}
}

// 中心机未完成两步主线时不显示总览，先把新人带到下一步。
func TestAuthorityHomeKeepsEmptyTaskSection(t *testing.T) {
	handler, _, err := NewAuthority(Config{Role: RoleServer, Servers: &stubServerSource{}, Access: &stubAccessStore{},
		Auth: &fakeAuthorityAuth{passwordSet: true, password: "pw-correct"}, AllowedHosts: []string{"127.0.0.1"}, Port: 7879})
	if err != nil {
		t.Fatal(err)
	}
	cookie := authoritySuccessfulLogin(t, handler, "127.0.0.1:7879", "pw-correct")
	body := readResponseBody(t, authorityGet(t, handler, "127.0.0.1:7879", "/ui/", cookie))
	for _, want := range []string{"两步开始用", "添加服务器", "让一台电脑加入"} {
		if !strings.Contains(body, want) {
			t.Fatalf("中心机主页缺少 %q：\n%s", want, body)
		}
	}
	for _, forbidden := range []string{"一切正常", "概况", "待你处理"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("两步未完成时主页不应显示 %q：\n%s", forbidden, body)
		}
	}
}
