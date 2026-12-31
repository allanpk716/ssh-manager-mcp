package webui

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

type stubOpsStore struct {
	query OpsAuditQuery
	rows  []OpsAuditRow
	err   error
	// filterActions 让测试桩按动作条件过滤，供页面结果断言使用。
	filterActions bool
	// 备份页测试桩：状态、立即备份与一键校验的结果和调用记录。
	backupStatus      OpsBackupStatus
	statusErr         error
	backupConfig      OpsBackupConfig
	backupConfigErr   error
	setupResult       OpsBackupConfig
	setupCalls        int
	setupPassphrase   []byte
	savedBackupConfig OpsBackupConfig
	saveBackupSource  OpsWriteSource
	saveBackupCalls   int
	saveBackupErr     error
	createResult      OpsBackupCreateResult
	createErr         error
	createSource      OpsWriteSource
	createCalls       int
	verifyResult      OpsBackupVerifyResult
	verifyErr         error
	verifySource      OpsWriteSource
	verifyCalls       int
	// 电脑本机审计测试桩。
	clientRows     []OpsAuditRow
	clientErr      error
	clientInstance string
	clientLimit    int
}

func (s *stubOpsStore) QueryAudit(query OpsAuditQuery) ([]OpsAuditRow, error) {
	s.query = query
	if s.err != nil {
		return nil, s.err
	}
	if s.filterActions && len(query.Actions) > 0 {
		allowed := make(map[string]bool, len(query.Actions))
		for _, action := range query.Actions {
			allowed[action] = true
		}
		rows := make([]OpsAuditRow, 0, len(s.rows))
		for _, row := range s.rows {
			if allowed[row.Action] {
				rows = append(rows, row)
			}
		}
		return rows, nil
	}
	return s.rows, nil
}

func (s *stubOpsStore) BackupStatus() (OpsBackupStatus, error) {
	if s.statusErr != nil {
		return OpsBackupStatus{}, s.statusErr
	}
	return s.backupStatus, nil
}

func (s *stubOpsStore) ReadBackupConfig() (OpsBackupConfig, error) {
	return s.backupConfig, s.backupConfigErr
}

func (s *stubOpsStore) SetupBackupConfig(config OpsBackupConfig, passphrase []byte, source OpsWriteSource) (OpsBackupConfig, error) {
	s.setupCalls++
	s.setupPassphrase = append([]byte(nil), passphrase...)
	s.savedBackupConfig = config
	s.saveBackupSource = source
	return s.setupResult, s.saveBackupErr
}

func (s *stubOpsStore) SaveBackupConfig(config OpsBackupConfig, source OpsWriteSource) error {
	s.saveBackupCalls++
	s.savedBackupConfig = config
	s.saveBackupSource = source
	return s.saveBackupErr
}

func (s *stubOpsStore) CreateBackup(source OpsWriteSource) (OpsBackupCreateResult, error) {
	s.createCalls++
	s.createSource = source
	if s.createErr != nil {
		return OpsBackupCreateResult{}, s.createErr
	}
	return s.createResult, nil
}

func (s *stubOpsStore) VerifyLatestBackup(source OpsWriteSource) (OpsBackupVerifyResult, error) {
	s.verifyCalls++
	s.verifySource = source
	if s.verifyErr != nil {
		return OpsBackupVerifyResult{}, s.verifyErr
	}
	return s.verifyResult, nil
}

func (s *stubOpsStore) ListSettings() ([]OpsSetting, error) { return nil, nil }

func (s *stubOpsStore) ValidateSetting(key, value string) error { return nil }

func (s *stubOpsStore) SetSetting(key, value string, source OpsWriteSource) error { return nil }

func (s *stubOpsStore) UnsetSetting(key string, source OpsWriteSource) error { return nil }

func (s *stubOpsStore) ReadRole() (OpsRole, error) {
	return OpsRole{}, nil
}

// TestOpsPagesRequireSession 覆盖合并后的运维区域安全要求：单机与电脑
// 未携带会话时返回 401，中心机跳转登录页；写入口也在路由包装层先被拒绝。
func TestOpsPagesRequireSession(t *testing.T) {
	commonTargets := []string{
		"/ui/ops/", "/ui/ops/update",
	}
	roleTargets := map[Role][]string{
		RoleStandalone: append([]string{
			"/ui/ops/backup", "/ui/ops/backup/config", "/ui/ops/backup/create",
			"/ui/ops/backup/verify", "/ui/ops/settings", "/ui/ops/audit",
		}, commonTargets...),
		RoleClient: append([]string{
			"/ui/ops/client", "/ui/ops/client/sync", "/ui/ops/client/instance",
			"/ui/ops/client-audit",
		}, commonTargets...),
	}
	roleNames := map[Role]string{RoleStandalone: "单机", RoleClient: "电脑"}
	for _, role := range []Role{RoleStandalone, RoleClient} {
		handler, _, err := New(Config{
			Role: role, Servers: &stubServerSource{}, Access: &stubAccessStore{},
			Ops: &stubOpsStore{}, Port: 18080,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, target := range roleTargets[role] {
			req := httptest.NewRequest(http.MethodGet, target, nil)
			req.Host = "127.0.0.1:18080"
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			body := readResponseBody(t, rec.Result())
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s 角色未登录访问 %s 状态码 = %d，应为 401：\n%s", roleNames[role], target, rec.Code, body)
			}
			if !strings.Contains(body, "需要启动会话") {
				t.Fatalf("%s 角色未登录访问 %s 应显示会话错误页：\n%s", roleNames[role], target, body)
			}
		}
	}

	ops := &stubAuthorityOpsUpdateStore{stubOpsUpdateStore: newStubOpsUpdateStore()}
	authority, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: &stubServerSource{}, Access: &stubAccessStore{},
		Ops: ops, ServiceRestart: ops, Auth: &fakeAuthorityAuth{passwordSet: true},
		AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range append([]string{
		"/ui/ops/update/restart", "/ui/ops/backup", "/ui/ops/backup/config",
		"/ui/ops/backup/create", "/ui/ops/backup/verify", "/ui/ops/settings",
		"/ui/ops/audit",
	}, commonTargets...) {
		resp := authorityGetNoSession(t, authority, target)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != loginPath {
			t.Fatalf("中心机未登录访问 %s 应跳转登录页，状态码=%d 跳转=%s", target, resp.StatusCode, resp.Header.Get("Location"))
		}
		resp.Body.Close()
	}
}

func testOpsRows(count int) []OpsAuditRow {
	rows := make([]OpsAuditRow, 0, count)
	for i := 0; i < count; i++ {
		rows = append(rows, OpsAuditRow{
			ID: int64(count - i), TS: time.Unix(1800000000, 0),
			ProjectName: "alpha", ServerName: "db-1",
			Action: "exec", Command: "uptime", Status: "ok",
			ExitCode: 0, DurationMS: 5, Source: "web_ui", SourceIP: "192.0.2.23",
		})
	}
	return rows
}

func TestOpsAuditPageFiltersAndOlderLink(t *testing.T) {
	ops := &stubOpsStore{rows: testOpsRows(101)}
	handler, startup, err := New(Config{
		Role:    RoleStandalone,
		Servers: &stubServerSource{},
		Access:  &stubAccessStore{},
		Ops:     ops,
		Port:    18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI Handler 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	target := "/ui/ops/audit?since=2027-01-02T03:04&action=exec&server=db-1&project=alpha&owner=1&status=ok&source=web_ui&source_ip=192.0.2.23&before=50"
	response := doGetWithCookie(t, handler, cookie, target)
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "<h1>操作记录</h1>") {
		t.Fatalf("单机应打开审计页，状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	if !strings.Contains(body, `aria-label="一级导航"`) || !strings.Contains(body, `href="/ui/more/"`) {
		t.Fatalf("导航应显示更多标签：\n%s", body)
	}

	wantTime, _ := time.ParseInLocation("2006-01-02T15:04", "2027-01-02T03:04", time.Local)
	got := ops.query
	if got.Since != wantTime.Unix() || got.Actions[0] != "exec" || got.Servers[0] != "db-1" ||
		got.Projects[0] != "alpha" || !got.OwnerOnly || got.Statuses[0] != "ok" ||
		got.Source != "web_ui" || got.SourceIP != "192.0.2.23" || got.BeforeID != 50 || got.Limit != 101 {
		t.Fatalf("审计页传给窄接口的过滤条件不符：%+v", got)
	}

	if rowCount := strings.Count(body, "<li class=\"record-card\">"); rowCount != 100 {
		t.Fatalf("审计页每页应显示 100 行，实际 %d 行：\n%s", rowCount, body)
	}
	match := regexp.MustCompile(`<a class="older-audit" href="([^"]+)"`).FindStringSubmatch(body)
	if match == nil {
		t.Fatalf("审计页缺少「更早的记录」链接：\n%s", body)
	}
	href, err := url.QueryUnescape(html.UnescapeString(match[1]))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.ParseQuery(strings.TrimPrefix(href, "/ui/ops/audit?"))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"since": "2027-01-02T03:04", "action": "exec", "server": "db-1",
		"project": "alpha", "owner": "1", "status": "ok", "source": "web_ui",
		"source_ip": "192.0.2.23", "before": "2",
	} {
		if parsed.Get(key) != want {
			t.Fatalf("翻页链接里的 %s = %q，应为 %q，链接=%s", key, parsed.Get(key), want, href)
		}
	}
}

func TestOpsAuditSimplifiedFiltersStillCompose(t *testing.T) {
	ops := &stubOpsStore{rows: testOpsRows(1)}
	handler, startup, err := New(Config{
		Role: RoleStandalone, Servers: &stubServerSource{}, Access: &stubAccessStore{},
		Ops: ops, Now: func() time.Time { return time.Unix(1800000120, 0).In(time.FixedZone("UTC+8", 8*3600)) }, Port: 18080,
	})
	if err != nil {
		t.Fatal(err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	resp := doGetWithCookie(t, handler, cookie, "/ui/ops/audit?recent=7d&view=ai_commands&project=alpha&server=db-1")
	body := readResponseBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("简化筛选应打开页面，状态码=%d 页面：\n%s", resp.StatusCode, body)
	}
	got := ops.query
	// 7 天筛选从当天零点起算；2027-01-15 的 7 天前是 2027-01-08 零点。
	if got.Since != time.Unix(1799337600, 0).Unix() || got.Source != "agent" ||
		!containsString(got.Actions, "exec") || got.Projects[0] != "alpha" ||
		got.Servers[0] != "db-1" || got.Limit != 101 {
		t.Fatalf("简化筛选传给窄接口的条件不符：%+v", got)
	}
}

// TestOpsAuditOwnViewExcludesSessionActions: 「看什么 = 你自己的改动」时排除
// 登录与退出；明确选了动作或看全部时不排除。
func TestOpsAuditOwnViewExcludesSessionActions(t *testing.T) {
	ops := &stubOpsStore{rows: testOpsRows(1)}
	handler, startup, err := New(Config{
		Role: RoleStandalone, Servers: &stubServerSource{}, Access: &stubAccessStore{},
		Ops: ops, Port: 18080,
	})
	if err != nil {
		t.Fatal(err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	wantExcluded := []string{"admin.login", "admin.login_fail", "admin.logout", "admin.logout_all", "admin.lockout"}

	response := doGetWithCookie(t, handler, cookie, "/ui/ops/audit?view=own")
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("你自己的改动视图应打开页面，状态码=%d：\n%s", response.StatusCode, body)
	}
	got := ops.query
	if got.Source != "web_ui" || !got.OwnerOnly || strings.Join(got.ExcludeActions, ",") != strings.Join(wantExcluded, ",") {
		t.Fatalf("你自己的改动视图应排除登录与退出：%+v", got)
	}

	response = doGetWithCookie(t, handler, cookie, "/ui/ops/audit?view=own&action=admin.login")
	body = readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("明确选了动作的视图应打开页面，状态码=%d：\n%s", response.StatusCode, body)
	}
	got = ops.query
	if len(got.ExcludeActions) != 0 || strings.Join(got.Actions, ",") != "admin.login" {
		t.Fatalf("明确选了动作时不应再排除：%+v", got)
	}

	response = doGetWithCookie(t, handler, cookie, "/ui/ops/audit?view=all")
	body = readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("全部视图应打开页面，状态码=%d：\n%s", response.StatusCode, body)
	}
	if got = ops.query; len(got.ExcludeActions) != 0 {
		t.Fatalf("全部视图不应排除动作：%+v", got)
	}
}

func TestOpsAuditBlockedViewIncludesConfirmations(t *testing.T) {
	actions := []string{
		"exec-blocked", "exec-bg-blocked",
		"exec-confirm-required", "exec-bg-confirm-required",
		"exec-confirmed", "exec-bg-confirmed",
		"exec",
	}
	rows := make([]OpsAuditRow, 0, len(actions))
	for _, action := range actions {
		rows = append(rows, OpsAuditRow{ID: int64(len(rows) + 1), Action: action, Status: "ok"})
	}
	ops := &stubOpsStore{rows: rows, filterActions: true}
	handler, startup, err := New(Config{
		Role: RoleStandalone, Servers: &stubServerSource{}, Access: &stubAccessStore{},
		Ops: ops, Port: 18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI Handler 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	response := doGetWithCookie(t, handler, cookie, "/ui/ops/audit?view=blocked")
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("被拦下或要同意的命令筛选应打开页面，状态码=%d：\n%s", response.StatusCode, body)
	}
	if !strings.Contains(body, "被拦下的命令") {
		t.Fatalf("看什么选项文字应说明也包含等待同意的命令：\n%s", body)
	}
	for _, action := range actions[:6] {
		if !strings.Contains(body, action) {
			t.Fatalf("筛选结果应包含动作 %q：\n%s", action, body)
		}
	}
	if strings.Contains(body, "<dd>exec</dd>") {
		t.Fatalf("普通执行动作不应出现在被拦下或要同意的筛选里：\n%s", body)
	}
	want := []string{
		"exec-blocked", "exec-bg-blocked",
		"exec-confirm-required", "exec-bg-confirm-required",
		"exec-confirmed", "exec-bg-confirmed",
	}
	if strings.Join(ops.query.Actions, ",") != strings.Join(want, ",") {
		t.Fatalf("筛选传给窄接口的动作不符：%+v", ops.query.Actions)
	}
}

func TestOpsAuditRowsUsePlainLanguage(t *testing.T) {
	rows := []OpsAuditRow{
		{
			ProjectName: "写作助手", ServerName: "db-1", Action: "exec-blocked",
			Command: "rm -rf /", Status: "NO-REBOOT", Source: "agent",
		},
		{
			Action: "server.connect-test", Command: `{"host":"db-1"}`,
			Status: "ok", Source: "web_ui",
		},
		{
			Action: "exec-confirmed", Command: `{"command":"uptime","reason":"用户同意"}`,
			Status: "NO-REBOOT", Source: "agent", ProjectName: "写作助手",
		},
	}
	if actor := rows[0].ActorDisplay(); actor != "写作助手" {
		t.Fatalf("AI 记录的执行者应为助手名，得到 %q", actor)
	}
	if action := rows[0].ActionLabel(); action != "拦下了命令" {
		t.Fatalf("拦截动作中文说明不符：%q", action)
	}
	if status := rows[0].StatusDisplay(); status != "已拦下（规则编号 NO-REBOOT）" {
		t.Fatalf("拦截状态中文说明不符：%q", status)
	}
	if !rows[0].IsCommandText() || rows[0].CommandText() != "rm -rf /" {
		t.Fatalf("拦截行应保留命令原文：%+v", rows[0])
	}
	if summary := rows[1].ContentDisplay(); summary != "测试了服务器 db-1 的连接" {
		t.Fatalf("JSON 摘要应换成短句，得到 %q", summary)
	}
	if !rows[2].IsCommandText() || rows[2].CommandText() != "uptime" {
		t.Fatalf("已同意执行行应提取命令原文：%+v", rows[2])
	}
	for _, tc := range []struct {
		action string
		want   string
	}{
		{"exec-blocked", "已拦下（规则编号 NO-REBOOT）"},
		{"exec-bg-blocked", "已拦下（规则编号 NO-REBOOT）"},
		{"exec-confirm-required", "等你同意（规则编号 NO-REBOOT）"},
		{"exec-bg-confirm-required", "等你同意（规则编号 NO-REBOOT）"},
		{"exec-confirmed", "已同意（规则编号 NO-REBOOT）"},
		{"exec-bg-confirmed", "已同意（规则编号 NO-REBOOT）"},
	} {
		row := OpsAuditRow{Action: tc.action, Status: "NO-REBOOT"}
		if got := row.StatusDisplay(); got != tc.want {
			t.Fatalf("%s 的状态应显示 %q，得到 %q", tc.action, tc.want, got)
		}
	}
}

func TestOpsAuditRowCompactDisplay(t *testing.T) {
	today := time.Now().Local()
	older := today.AddDate(0, 0, -1)
	rows := []OpsAuditRow{
		{TS: today, Action: "pin-tofu", Status: "ok"},
		{TS: older, Action: "exec-blocked", Status: "NO-REBOOT"},
		{TS: older, Action: "exec-confirm-required", Status: "NO-REBOOT"},
	}

	if got := rows[0].TimeDisplay(); got != today.Format("15:04:05") {
		t.Fatalf("今天的记录应只显示时分秒，得到 %q", got)
	}
	if got := rows[1].TimeDisplay(); got != older.Format("2006-01-02 15:04:05") {
		t.Fatalf("更早的记录应显示完整时间，得到 %q", got)
	}
	if got := rows[0].SourceText(); got != "程序" {
		t.Fatalf("来源为空应显示程序，得到 %q", got)
	}
	if got := rows[0].ActionLabel(); got != "第一次连接，记住了服务器的身份" {
		t.Fatalf("首次记录主机密钥指纹的说明不符：%q", got)
	}
	if got := rows[1].StatusLabel(); got != "已拦下" || rows[1].StatusClass() != "danger" {
		t.Fatalf("已拦下的标签与配色不符：%q %q", got, rows[1].StatusClass())
	}
	if got := rows[2].StatusLabel(); got != "等你同意" || rows[2].StatusClass() != "warning" {
		t.Fatalf("等你同意的标签与配色不符：%q %q", got, rows[2].StatusClass())
	}
}

func TestOpsAuditRoutesFollowRole(t *testing.T) {
	standalone, startup, err := New(Config{
		Role: RoleStandalone, Servers: &stubServerSource{}, Access: &stubAccessStore{},
		Ops: &stubOpsStore{}, Port: 18080,
	})
	if err != nil {
		t.Fatal(err)
	}
	standaloneSession := exchangeStartupToken(t, standalone, startup.URL("127.0.0.1:18080"))
	standaloneCookie := standaloneSession.Cookies()[0]
	standaloneSession.Body.Close()
	resp := doGetWithCookie(t, standalone, standaloneCookie, "/ui/ops/")
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/ui/ops/audit" {
		t.Fatalf("单机运维入口应跳转审计页，状态码=%d 跳转=%q", resp.StatusCode, resp.Header.Get("Location"))
	}

	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password"}
	auditTime := time.Date(2026, 12, 30, 9, 30, 0, 0, time.UTC)
	opsRows := []OpsAuditRow{
		{ID: 3, TS: auditTime, Action: "admin.login", Status: "ok", Source: "web_ui", SourceIP: "198.51.100.9"},
		{ID: 2, Action: "admin.login_fail", Status: "error", Source: "web_ui", SourceIP: "198.51.100.9"},
		{ID: 1, Action: "admin.lockout", Status: "blocked", Source: "web_ui", SourceIP: "198.51.100.9"},
		{ID: 5, Action: "device.add", Status: "ok", Source: "web_ui", SourceIP: "198.51.100.9"},
		{ID: 4, Action: "pin-tofu", Status: "ok", Source: "web_ui", SourceIP: "198.51.100.9"},
		{ID: 0, Action: "future.action", Status: "ok", Source: "web_ui"},
	}
	authority, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: &stubServerSource{}, Access: &stubAccessStore{}, Ops: &stubOpsStore{rows: opsRows},
		Auth: auth, AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
	})
	if err != nil {
		t.Fatal(err)
	}
	authorityCookie := authoritySuccessfulLogin(t, authority, "127.0.0.1:7879", "correct-password")
	authorityPage := authorityGet(t, authority, "127.0.0.1:7879", "/ui/ops/audit", authorityCookie)
	authorityBody := readResponseBody(t, authorityPage)
	if authorityPage.StatusCode != http.StatusOK || !strings.Contains(authorityBody, "<h1>操作记录</h1>") {
		t.Fatalf("中心机应打开审计页，状态码=%d 页面：\n%s", authorityPage.StatusCode, authorityBody)
	}
	if !strings.Contains(authorityBody, `class="record-list"`) || strings.Contains(authorityBody, "ops-upgrade-server-entry") {
		t.Fatalf("操作记录应显示卡片列表，且不应显示升级链接：\n%s", authorityBody)
	}
	if !strings.Contains(authorityBody, auditTime.Local().Format("2006-01-02 15:04:05")) {
		t.Fatalf("操作记录时间应使用本机时区：\n%s", authorityBody)
	}
	if !strings.Contains(authorityBody, `aria-label="一级导航"`) || !strings.Contains(authorityBody, `>更多<`) {
		t.Fatalf("中心机导航应显示更多标签：\n%s", authorityBody)
	}
	for _, action := range []string{
		"admin.login", "admin.login_fail", "admin.lockout", "device.add", "pin-tofu", "future.action",
	} {
		if !strings.Contains(authorityBody, action) || !strings.Contains(authorityBody, "198.51.100.9") {
			t.Fatalf("中心机审计页应显示 %s 与来源地址：\n%s", action, authorityBody)
		}
	}
	for _, want := range []string{
		`<p class="record-actor">你在网页</p>`,
		`<p class="record-content">管理登录失败：—</p>`,
		`<dd>admin.login_fail</dd>`,
		`<p class="record-content">系统操作：—</p>`,
		`<dd>future.action</dd>`,
		`<p class="record-content">系统操作：—</p>`,
	} {
		if !strings.Contains(authorityBody, want) {
			t.Fatalf("操作记录动作列缺少 %q：\n%s", want, authorityBody)
		}
	}

	client, clientStartup, err := New(Config{
		Role: RoleClient, Servers: &stubServerSource{}, Port: 18080,
	})
	if err != nil {
		t.Fatal(err)
	}
	clientSession := exchangeStartupToken(t, client, clientStartup.URL("127.0.0.1:18080"))
	clientCookie := clientSession.Cookies()[0]
	clientSession.Body.Close()
	resp = doGetWithCookie(t, client, clientCookie, "/ui/ops/audit")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("本票未实现电脑本机审计页，电脑不应注册权威 vault 审计页，状态码=%d", resp.StatusCode)
	}
}
