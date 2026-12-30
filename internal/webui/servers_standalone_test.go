package webui

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
)

// TestStandaloneAttentionReasonsFiltersNoRole 校验单机界面层过滤「未填用
// 途」；凭据缺失与私钥口令缺失保留。
func TestStandaloneAttentionReasonsFiltersNoRole(t *testing.T) {
	got := standaloneAttentionReasons([]string{
		models.ReasonNoCredential, models.ReasonNoRole, models.ReasonNeedsPassphrase,
	})
	if len(got) != 2 || got[0] != models.ReasonNoCredential || got[1] != models.ReasonNeedsPassphrase {
		t.Fatalf("单机注意原因应过滤未填用途，实际 %v", got)
	}
}

// TestStandaloneWizardGeneratesNameFromAddress 校验单机新增可以不填名
// 称：用地址当名称；重名时自动加序号。
func TestStandaloneWizardGeneratesNameFromAddress(t *testing.T) {
	store := newStubServerStore()
	store.rows = append(store.rows, ServerListEntry{ID: "192.0.2.10", Name: "192.0.2.10", User: "deploy", Host: "192.0.2.10", Port: 22})
	store.details["192.0.2.10"] = &ServerDetailView{ID: "192.0.2.10", Name: "192.0.2.10", User: "deploy", Host: "192.0.2.10", Port: 22}
	writer := &stubServerWriter{}
	tester := &stubServerConnectionTester{}
	h, cookie := newServersTestHandlerWithConnectionTester(t, RoleStandalone, store, writer, tester)
	page := serversGet(t, h, cookie, "/ui/servers/new")

	response := serversPost(t, h, cookie, "/ui/servers/new", url.Values{
		"user": {"deploy"}, "port": {"22"},
		"address_network": {"other"}, "address": {"192.0.2.99"},
		"credential_action": {"none"}, "shell": {"auto"},
	})
	if response.StatusCode != http.StatusSeeOther || !strings.Contains(response.Header.Get("Location"), "/ui/servers/new/test?") {
		t.Fatalf("留空名称应正常保存并进入测试，状态码=%d 跳转=%s", response.StatusCode, response.Header.Get("Location"))
	}
	if len(writer.adds) != 1 || writer.adds[0].Name != "192.0.2.99" {
		t.Fatalf("留空名称应用地址当名称，实际 %+v", writer.adds)
	}

	duplicate := serversPost(t, h, cookie, "/ui/servers/new", url.Values{
		"user": {"deploy"}, "port": {"22"},
		"address_network": {"other"}, "address": {"192.0.2.10"},
		"credential_action": {"none"}, "shell": {"auto"},
	})
	if duplicate.StatusCode != http.StatusSeeOther {
		t.Fatalf("重名地址应自动加序号，状态码=%d", duplicate.StatusCode)
	}
	if len(writer.adds) != 2 || writer.adds[1].Name != "192.0.2.10-2" {
		t.Fatalf("重名应自动加序号，实际 %+v", writer.adds)
	}
	if !strings.Contains(page, "名称（可不填）") || !strings.Contains(page, "留空时用地址当名称") {
		t.Fatalf("单机表单应说明名称可留空：%s", page)
	}
}

// TestStandaloneWizardFixFormRoundTrip 校验失败后的「返回修改」：回填已
// 保存条目，提交更新同一条目并重新测试，不会重复新增。
func TestStandaloneWizardFixFormRoundTrip(t *testing.T) {
	store := newStubServerStore()
	store.details["srv-fine"] = &ServerDetailView{
		ID: "srv-fine", Name: "fine", User: "root", Host: "192.0.2.10", Port: 22,
		Shell: "posix", CredentialType: "password", Revision: 4,
	}
	writer := &stubServerWriter{}
	tester := &stubServerConnectionTester{}
	h, cookie := newServersTestHandlerWithConnectionTester(t, RoleStandalone, store, writer, tester)

	form := serversGet(t, h, cookie, "/ui/servers/new?server=srv-fine&task=task-1")
	for _, want := range []string{
		"修改连接信息", `name="server_id" value="srv-fine"`, `name="revision" value="4"`,
		`value="192.0.2.10"`, "保存修改并再测一次", "密码或私钥留空表示沿用已保存的登录方式",
	} {
		if !strings.Contains(form, want) {
			t.Fatalf("返回修改表单缺少 %q：\n%s", want, form)
		}
	}
	response := serversPost(t, h, cookie, "/ui/servers/new", url.Values{
		"server_id": {"srv-fine"}, "revision": {"4"}, "task_id": {"task-1"},
		"name": {"fine"}, "user": {"root"}, "port": {"2222"},
		"address_network": {"other"}, "address": {"192.0.2.10"},
		"credential_action": {"password"}, "shell": {"posix"},
	})
	if response.StatusCode != http.StatusSeeOther || !strings.Contains(response.Header.Get("Location"), "/ui/servers/new/test?") {
		t.Fatalf("返回修改提交应更新并重新测试，状态码=%d 跳转=%s", response.StatusCode, response.Header.Get("Location"))
	}
	if len(writer.adds) != 0 || len(writer.edits) != 1 {
		t.Fatalf("返回修改不得重复新增：新增 %+v 编辑 %+v", writer.adds, writer.edits)
	}
	if writer.edits[0].Port == nil || *writer.edits[0].Port != 2222 || writer.edits[0].CredentialAction != "keep" {
		t.Fatalf("返回修改应只改变化过的字段，实际 %+v", writer.edits[0])
	}
	if len(tester.starts) != 1 || tester.starts[0].serverID != "srv-fine" {
		t.Fatalf("返回修改后应重新发起连接测试：%+v", tester.starts)
	}
}

// TestStandaloneWizardTestSuccessWithAssistants 校验测试成功后直接选择
// AI 助手：共用一个权限分组的助手合成一行，默认全选，完成写入授权。
func TestStandaloneWizardTestSuccessWithAssistants(t *testing.T) {
	store := newStubServerStore()
	store.details["srv-fine"] = &ServerDetailView{ID: "srv-fine", Name: "fine", User: "root", Host: "192.0.2.10", Port: 22}
	writer := &stubServerWriter{}
	tester := &stubServerConnectionTester{status: &ServerConnectionTestStatus{
		ID: "task-1", State: ServerConnectionTestSucceeded, ServerID: "srv-fine",
		Result: &ServerConnectionTestResultView{State: ServerConnectionTestSucceeded, Succeeded: true},
	}}
	access := &stubAccessStore{profiles: []AccessProfileSummary{{
		ID: "profile-1", Name: "全部",
		Projects: []AccessReference{{Name: "写作助手", Status: "active"}, {Name: "值班助手", Status: "active"}},
	}, {
		ID: "profile-2", Name: "空分组", Projects: []AccessReference{{Name: "已吊销助手", Status: "revoked"}},
	}}}
	handler, startup, err := New(Config{
		Role: RoleStandalone, Servers: store, ServerWriter: writer, Access: access,
		ServerConnectionTester: tester, VersionHint: func() string { return "" }, Port: 18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI 失败：%v", err)
	}
	cookie := exchangeStartupTokenForCookie(t, handler, startup)

	page := serversGet(t, handler, cookie, "/ui/servers/new/test?server=srv-fine&task=task-1")
	for _, want := range []string{
		"允许哪些 AI 助手使用这台服务器",
		"值班助手、写作助手", `name="profile_id" value="profile-1" checked`,
		"共用权限分组「全部」", ">完成<",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("AI 助手选择页缺少 %q：\n%s", want, page)
		}
	}
	if strings.Contains(page, "已吊销助手") || strings.Contains(page, "profile-2") {
		t.Fatalf("没有 AI 助手的权限分组不应出现在选择页：\n%s", page)
	}
	finish := serversPost(t, handler, cookie, "/ui/servers/new/profile", url.Values{
		"server_id": {"srv-fine"}, "task_id": {"task-1"},
		"site_action": {"skip"}, "profile_id": {"profile-1"},
	})
	if finish.StatusCode != http.StatusSeeOther || !strings.Contains(finish.Header.Get("Location"), "/ui/servers/new/result?") {
		t.Fatalf("完成应写入授权并进入完成页，状态码=%d 跳转=%s", finish.StatusCode, finish.Header.Get("Location"))
	}
	if len(writer.finishes) != 1 || len(writer.finishes[0].form.ProfileIDs) != 1 || writer.finishes[0].form.ProfileIDs[0] != "profile-1" {
		t.Fatalf("完成应提交勾选的权限分组：%+v", writer.finishes)
	}
}

// TestStandaloneAddResultCompletionButtonsWithAssistants 校验有 AI 助手
// 时完成页主按钮回列表、次按钮再加一台。
func TestStandaloneAddResultCompletionButtonsWithAssistants(t *testing.T) {
	store := newStubServerStore()
	store.details["srv-fine"] = &ServerDetailView{ID: "srv-fine", Name: "fine", User: "root", Host: "192.0.2.10", Port: 22}
	tester := &stubServerConnectionTester{status: &ServerConnectionTestStatus{
		ID: "task-1", State: ServerConnectionTestSucceeded, ServerID: "srv-fine",
	}}
	access := &stubAccessStore{profiles: []AccessProfileSummary{{
		ID: "profile-1", Name: "全部", Projects: []AccessReference{{Name: "写作助手", Status: "active"}},
	}}}
	handler, startup, err := New(Config{
		Role: RoleStandalone, Servers: store, ServerWriter: &stubServerWriter{}, Access: access,
		ServerConnectionTester: tester, VersionHint: func() string { return "" }, Port: 18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI 失败：%v", err)
	}
	cookie := exchangeStartupTokenForCookie(t, handler, startup)
	page := serversGet(t, handler, cookie, "/ui/servers/new/result?server=srv-fine&task=task-1")
	for _, want := range []string{"fine 已添加", `href="/ui/servers/">返回服务器列表`, `href="/ui/servers/new">再加一台`} {
		if !strings.Contains(page, want) {
			t.Fatalf("有 AI 助手的完成页缺少 %q：\n%s", want, page)
		}
	}
	if strings.Contains(page, "下一步：连接 AI 助手") {
		t.Fatalf("已有 AI 助手时不应引导连接第一个助手：\n%s", page)
	}
}

// TestStandaloneListConnectionFailureNeedsAttention 校验单机列表把连接
// 测试失败算作需要注意，只缺用途的条目不再标黄。
func TestStandaloneListConnectionFailureNeedsAttention(t *testing.T) {
	store := &stubServerStore{rows: []ServerListEntry{
		{ID: "srv-down", Name: "down", User: "root", Host: "192.0.2.11", Port: 22,
			ConnectionTest: &ServerConnectionTestResultView{State: ServerConnectionTestFailed, FailureLabel: "端口不通"}},
		{ID: "srv-norole", Name: "norole", User: "root", Host: "192.0.2.12", Port: 22,
			AttentionReasons: []string{models.ReasonNoRole}},
		{ID: "srv-ok", Name: "ok", User: "root", Host: "192.0.2.13", Port: 22},
	}}
	h, cookie := newServersTestHandler(t, RoleStandalone, store, &stubServerWriter{})
	page := serversGet(t, h, cookie, "/ui/servers/")
	if !strings.Contains(page, "连接测试失败") || !strings.Contains(page, "needs-attention") {
		t.Fatalf("连接测试失败应标记需要注意：\n%s", page)
	}
	if strings.Contains(page, "未填用途") || strings.Contains(page, "未设角色") {
		t.Fatalf("只缺用途不应把单机卡片标黄：\n%s", page)
	}
	filtered := serversGet(t, h, cookie, "/ui/servers/?attention=1")
	if !strings.Contains(filtered, "srv-down") || strings.Contains(filtered, "srv-norole") || strings.Contains(filtered, "srv-ok") {
		t.Fatalf("只看需要注意应只留下连接测试失败的条目：\n%s", filtered)
	}
}

// TestStandaloneListEmptyState 校验零服务器时显示空状态，而不是「没有
// 符合条件的服务器」。
func TestStandaloneListEmptyState(t *testing.T) {
	store := &stubServerStore{rows: nil}
	h, cookie := newServersTestHandler(t, RoleStandalone, store, &stubServerWriter{})
	page := serversGet(t, h, cookie, "/ui/servers/")
	for _, want := range []string{
		"还没有服务器", `href="/ui/servers/new">添加服务器`, `href="/ui/servers/import">从 SSH 配置导入`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("零服务器空状态缺少 %q：\n%s", want, page)
		}
	}
	if strings.Contains(page, "没有符合条件的服务器") {
		t.Fatalf("零服务器时不应显示筛选空结果：\n%s", page)
	}
}

// TestStandaloneListShowsAssistantCount 校验单机卡片显示 AI 助手数量，
// 零个时链接到 AI 助手页。
func TestStandaloneListShowsAssistantCount(t *testing.T) {
	store := &stubServerStore{rows: []ServerListEntry{
		{ID: "srv-web", Name: "web", User: "root", Host: "192.0.2.10", Port: 22},
	}}
	access := &stubAccessStore{profiles: []AccessProfileSummary{{
		ID: "profile-1", Name: "全部",
		Servers: []AccessServerRef{{ID: "srv-web", Name: "web"}},
		Projects: []AccessReference{{Name: "写作助手", Status: "active"}, {Name: "值班助手", Status: "active"}},
	}}}
	handler, startup, err := New(Config{
		Role: RoleStandalone, Servers: store, ServerWriter: &stubServerWriter{}, Access: access,
		VersionHint: func() string { return "" }, Port: 18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI 失败：%v", err)
	}
	cookie := exchangeStartupTokenForCookie(t, handler, startup)
	page := serversGet(t, handler, cookie, "/ui/servers/")
	if !strings.Contains(page, "<strong>2</strong> 个 AI 助手可用") {
		t.Fatalf("卡片应显示 AI 助手数量：\n%s", page)
	}
	store.rows = append(store.rows, ServerListEntry{ID: "srv-db", Name: "db", User: "root", Host: "192.0.2.11", Port: 22})
	page = serversGet(t, handler, cookie, "/ui/servers/")
	if !strings.Contains(page, `还没有 AI 助手能用它，<a href="/ui/assistants/">去连接</a>`) {
		t.Fatalf("没有助手的服务器应链接到 AI 助手页：\n%s", page)
	}
}

// TestStandaloneDetailAssistantRowsAndAdvancedCollapse 校验详情页「谁能
// 用」按权限分组成行显示 AI 助手名字；其余信息默认折叠，?edit= 旧链接自
// 动展开。
func TestStandaloneDetailAssistantRowsAndAdvancedCollapse(t *testing.T) {
	store := newStubServerStore()
	store.details["srv-fine"].ProfileChoices = []ServerDetailProfileChoice{{
		ServerDetailProfile: ServerDetailProfile{ID: "profile-1", Name: "全部"}, Checked: true,
	}, {
		ServerDetailProfile: ServerDetailProfile{ID: "profile-2", Name: "空分组"}, Checked: false,
	}}
	access := &stubAccessStore{profiles: []AccessProfileSummary{{
		ID: "profile-1", Name: "全部", Projects: []AccessReference{{Name: "写作助手", Status: "active"}},
	}, {
		ID: "profile-2", Name: "空分组",
	}}}
	handler, startup, err := New(Config{
		Role: RoleStandalone, Servers: store, ServerWriter: &stubServerWriter{}, Access: access,
		VersionHint: func() string { return "" }, Port: 18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI 失败：%v", err)
	}
	cookie := exchangeStartupTokenForCookie(t, handler, startup)
	page := serversGet(t, handler, cookie, "/ui/servers/srv-fine")
	for _, want := range []string{
		`aria-label="谁能用"`, "写作助手", `name="profile" value="profile-1" checked`,
		"权限分组 空分组", "没有 AI 助手在用",
		`aria-label="给 AI 看的说明"`, "写在这里的内容 AI 都能看到，不要写密码",
		`data-server-advanced-info`, "高级信息与设置",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("单机详情页缺少 %q：\n%s", want, page)
		}
	}
	if !strings.Contains(page, `<details class="server-advanced-info" id="server-advanced-info" data-server-advanced-info>`) {
		t.Fatalf("高级信息应默认折叠：\n%s", page)
	}
	expanded := serversGet(t, handler, cookie, "/ui/servers/srv-fine?edit=location")
	if !strings.Contains(expanded, `<details class="server-advanced-info" id="server-advanced-info" data-server-advanced-info open>`) {
		t.Fatalf("带 edit=location 的旧链接应自动展开高级信息：\n%s", expanded)
	}
}
