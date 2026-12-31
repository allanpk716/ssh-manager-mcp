package webui

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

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

// TestServerWizardStartErrorsForRole 校验中心机保留合并错误；单机只要求
// 用户名，名称可用地址生成。
func TestServerWizardStartErrorsForRole(t *testing.T) {
	authority := serverWizardStartErrorsForRole(ServerAddForm{
		User: "", Port: 22, Host: "192.0.2.10", CredentialAction: "none",
	}, true)
	if len(authority) != 1 || authority[0] != "名称与用户不能为空。" {
		t.Fatalf("中心机名称或用户为空应保留原合并文案，实际 %v", authority)
	}
	standalone := serverWizardStartErrorsForRole(ServerAddForm{
		Name: "", User: "", Port: 22, Host: "192.0.2.10", CredentialAction: "none",
	}, false)
	if len(standalone) != 1 || standalone[0] != "用户名不能为空。" {
		t.Fatalf("单机用户为空应使用单机文案，实际 %v", standalone)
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

// TestStandaloneWizardFixErrorsKeepEditIdentity 校验返回修改的校验失败与
// 写入层表单错误都保持编辑模式；改对后仍更新同一条服务器，不重复新增。
func TestStandaloneWizardFixErrorsKeepEditIdentity(t *testing.T) {
	store := &stubServerStore{
		rows: []ServerListEntry{{ID: "srv-only", Name: "only", User: "root", Host: "192.0.2.10", Port: 22}},
		details: map[string]*ServerDetailView{
			"srv-only": {
				ID: "srv-only", Name: "only", User: "root", Host: "192.0.2.10", Port: 22,
				Shell: "posix", CredentialType: "password", Revision: 4,
			},
		},
	}
	writer := &stubServerWriter{}
	h, cookie := newServersTestHandlerWithConnectionTester(
		t, RoleStandalone, store, writer, &stubServerConnectionTester{},
	)

	invalid := serversPost(t, h, cookie, "/ui/servers/new", url.Values{
		"server_id": {"srv-only"}, "revision": {"4"}, "task_id": {"task-1"},
		"name": {"only"}, "user": {""}, "port": {"70000"},
		"address_network": {"other"}, "address": {""}, "credential_action": {"password"},
	})
	invalidBody := readResponseBody(t, invalid)
	if invalid.StatusCode != http.StatusBadRequest {
		t.Fatalf("编辑提交校验失败应返回 400，实际 %d：%s", invalid.StatusCode, invalidBody)
	}
	for _, want := range []string{
		"修改连接信息", `name="server_id" value="srv-only"`, `name="revision" value="4"`,
		"用户名不能为空。", "端口必须在 1 到 65535 之间。", "至少填写一个地址。",
	} {
		if !strings.Contains(invalidBody, want) {
			t.Fatalf("编辑校验失败页缺少 %q：\n%s", want, invalidBody)
		}
	}

	writer.editErr = &ServerFormError{Message: "保存连接信息失败。"}
	writerError := serversPost(t, h, cookie, "/ui/servers/new", url.Values{
		"server_id": {"srv-only"}, "revision": {"4"}, "task_id": {"task-1"},
		"name": {"only"}, "user": {"deploy"}, "port": {"2222"},
		"address_network": {"other"}, "address": {"192.0.2.10"},
		"credential_action": {"password"}, "shell": {"posix"},
	})
	writerErrorBody := readResponseBody(t, writerError)
	if writerError.StatusCode != http.StatusBadRequest || !strings.Contains(writerErrorBody, "保存连接信息失败。") {
		t.Fatalf("写入层表单错误应回到编辑表单，状态码=%d 页面：\n%s", writerError.StatusCode, writerErrorBody)
	}
	for _, want := range []string{
		`name="server_id" value="srv-only"`, `name="revision" value="4"`, `value="deploy"`,
	} {
		if !strings.Contains(writerErrorBody, want) {
			t.Fatalf("写入错误页应保留编辑身份与已填字段 %q：\n%s", want, writerErrorBody)
		}
	}

	writer.editErr = nil
	corrected := serversPost(t, h, cookie, "/ui/servers/new", url.Values{
		"server_id": {"srv-only"}, "revision": {"4"}, "task_id": {"task-1"},
		"name": {"only"}, "user": {"deploy"}, "port": {"2222"},
		"address_network": {"other"}, "address": {"192.0.2.10"},
		"credential_action": {"password"}, "shell": {"posix"},
	})
	if corrected.StatusCode != http.StatusSeeOther || !strings.Contains(corrected.Header.Get("Location"), "/ui/servers/new/test?") {
		t.Fatalf("改对后应更新并重新测试，状态码=%d 跳转=%s", corrected.StatusCode, corrected.Header.Get("Location"))
	}
	if len(writer.adds) != 0 || len(store.rows) != 1 {
		t.Fatalf("编辑出错再改对不得新增服务器：新增=%d 列表=%d", len(writer.adds), len(store.rows))
	}
}

type wizardNetworkMemberTopologySource struct{}

func (wizardNetworkMemberTopologySource) Topology(string, string) (*TopologyData, error) {
	return &TopologyData{
		Networks: []TopologyNetwork{{ID: "net-1", Name: "办公网", Type: "physical"}},
		Devices: []TopologyDevice{{
			ID: "device-1", Name: "工作站",
			Candidates: []TopologyCandidate{{
				Address: "192.0.2.20", NetworkName: "办公网",
				Source: string(models.DialAddressSourcePhysical),
			}},
		}},
	}, nil
}

// TestStandaloneWizardFixShowsNetworkMemberAddress 校验条目自己的地址为空
// 时，返回修改页显示网络成员上的实际地址；地址只在详情页改，不误写进条目。
func TestStandaloneWizardFixShowsNetworkMemberAddress(t *testing.T) {
	store := &stubServerStore{
		rows: []ServerListEntry{{ID: "srv-net", Name: "net", User: "root", Port: 22}},
		details: map[string]*ServerDetailView{
			"srv-net": {
				ID: "srv-net", Name: "net", User: "root", Port: 22,
				DeviceName: "工作站", HasDevice: true, Shell: "posix", Revision: 6,
			},
		},
	}
	writer := &stubServerWriter{}
	handler, startup, err := New(Config{
		Role: RoleStandalone, Servers: store, ServerWriter: writer,
		Topology: wizardNetworkMemberTopologySource{}, Access: &stubAccessStore{},
		ServerConnectionTester: &stubServerConnectionTester{},
		VersionHint:            func() string { return "" }, Port: 18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI 失败：%v", err)
	}
	cookie := exchangeStartupTokenForCookie(t, handler, startup)

	form := serversGet(t, handler, cookie, "/ui/servers/new?server=srv-net&task=task-1")
	for _, want := range []string{
		`<p class="wizard-current-address">192.0.2.20</p>`,
		`href="/ui/servers/srv-net?edit=address">到详情页修改地址`,
		`name="address" value="192.0.2.20"`,
		`name="server_id" value="srv-net"`, `name="revision" value="6"`,
	} {
		if !strings.Contains(form, want) {
			t.Fatalf("网络成员地址应只读展示，缺少 %q：\n%s", want, form)
		}
	}
	if strings.Contains(form, `id="wizard-address"`) {
		t.Fatalf("网络成员地址不应在返回修改表单里直接编辑：\n%s", form)
	}

	response := serversPost(t, handler, cookie, "/ui/servers/new", url.Values{
		"server_id": {"srv-net"}, "revision": {"6"}, "task_id": {"task-1"},
		"name": {"net"}, "user": {"deploy"}, "port": {"2222"},
		"address_network": {"other"}, "address": {"192.0.2.20"},
		"credential_action": {"password"}, "shell": {"posix"},
	})
	if response.StatusCode != http.StatusSeeOther || !strings.Contains(response.Header.Get("Location"), "/ui/servers/new/test?") {
		t.Fatalf("只读地址提交应更新其他连接字段并重新测试，状态码=%d 跳转=%s", response.StatusCode, response.Header.Get("Location"))
	}
	if len(writer.edits) != 1 || writer.edits[0].Host != nil ||
		writer.edits[0].User == nil || *writer.edits[0].User != "deploy" ||
		writer.edits[0].Port == nil || *writer.edits[0].Port != 2222 {
		t.Fatalf("网络成员地址不应写入服务器条目，实际编辑：%+v", writer.edits[0])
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
	if !strings.Contains(page, `<details class="tech-details">`) {
		t.Fatalf("新增结果页技术细节应默认折叠：\n%s", page)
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
	if got := strings.Count(page, `href="/ui/servers/new"`); got != 1 {
		t.Fatalf("零服务器时添加入口只应出现在空状态里，实际 %d 处：\n%s", got, page)
	}
	if got := strings.Count(page, `href="/ui/servers/import"`); got != 1 {
		t.Fatalf("零服务器时导入入口只应出现在空状态里，实际 %d 处：\n%s", got, page)
	}
}

// TestStandaloneListOneServerHidesBatchControls 校验只有一台服务器时不再
// 显示只看需要注意、排序说明与多选入口。
func TestStandaloneListOneServerHidesBatchControls(t *testing.T) {
	store := &stubServerStore{rows: []ServerListEntry{{
		ID: "srv-web", Name: "web", User: "root", Host: "192.0.2.10", Port: 22,
	}}}
	h, cookie := newServersTestHandler(t, RoleStandalone, store, &stubServerWriter{})
	page := serversGet(t, h, cookie, "/ui/servers/")
	for _, forbidden := range []string{"只看需要注意", "需要注意的排在最前", "data-server-multi-select"} {
		if strings.Contains(page, forbidden) {
			t.Fatalf("只有一台服务器时不应显示 %q：\n%s", forbidden, page)
		}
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
		Servers:  []AccessServerRef{{ID: "srv-web", Name: "web"}},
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

// TestStandaloneConnectionSummaryDependsOnNetworks 校验单机没有登记网络
// 时成功提示不提「其他（公网或未登记网络）」；登记过网络时保持完整说明。
func TestStandaloneConnectionSummaryDependsOnNetworks(t *testing.T) {
	store := &stubServerStore{rows: []ServerListEntry{{
		ID: "srv-web", Name: "web", User: "root", Host: "192.0.2.10", Port: 22,
		ConnectionTest: &ServerConnectionTestResultView{
			State: ServerConnectionTestSucceeded, Succeeded: true,
			SuccessAddress: "192.0.2.10", SuccessSource: models.DialAddressSourceFallback,
			Duration: 403 * time.Millisecond,
		},
	}}}
	withoutNetworks, withoutCookie := newServersTestHandler(t, RoleStandalone, store, &stubServerWriter{})
	page := serversGet(t, withoutNetworks, withoutCookie, "/ui/servers/")
	if !strings.Contains(page, "已连上 · 耗时 403 毫秒") {
		t.Fatalf("没有登记网络时成功提示应只写状态与耗时：\n%s", page)
	}
	if strings.Contains(page, "其他（公网或未登记网络）") {
		t.Fatalf("没有登记网络时不应显示兜底网络文案：\n%s", page)
	}

	withNetworks, withCookie := newServersTestHandlerWithTopology(t, RoleStandalone, store, &stubServerWriter{})
	store.rows[0].ConnectionTest.PlainSuccessSummary = false
	page = serversGet(t, withNetworks, withCookie, "/ui/servers/")
	if !strings.Contains(page, "192.0.2.10 · 其他（公网或未登记网络） · 耗时 403 毫秒") {
		t.Fatalf("登记过网络时成功提示应保持地址与网络说明：\n%s", page)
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
		"下一步：核对改动",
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

// TestStandaloneDetailNoAssistants 校验还没有 AI 助手时，详情页不显示授权
// 表单，只引导连接第一个 AI 助手。
func TestStandaloneDetailNoAssistants(t *testing.T) {
	store := newStubServerStore()
	handler, cookie := newServerDetailTestHandler(t, serverDetailHandlerOptions{
		servers: store, writer: &stubServerWriter{}, access: &stubAccessStore{},
	})
	page := serversGet(t, handler, cookie, "/ui/servers/srv-fine")
	for _, want := range []string{
		"还没有 AI 助手能用这台服务器。",
		`href="/ui/assistants/new">连接 AI 助手`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("没有 AI 助手的详情页缺少 %q：\n%s", want, page)
		}
	}
	for _, forbidden := range []string{
		`action="/ui/servers/profile-authorization/preview"`,
		"下一步：核对改动", "预览 AI 助手权限变更", "授权页",
	} {
		if strings.Contains(page, forbidden) {
			t.Fatalf("没有 AI 助手时不应显示授权表单或授权页提示 %q：\n%s", forbidden, page)
		}
	}
}

// TestStandaloneDetailLastTestUsesCardTime 校验单机详情页页头使用与列表
// 一致的短时间，且连接块不重复显示两份「已连上」。
func TestStandaloneDetailLastTestUsesCardTime(t *testing.T) {
	store := newStubServerStore()
	now := time.Now()
	completed := time.Date(now.Year(), now.Month(), now.Day(), 17, 16, 0, 0, time.Local)
	store.details["srv-fine"].ConnectionTest = &ServerConnectionTestResultView{
		State: ServerConnectionTestSucceeded, Succeeded: true, CompletedAt: completed,
		SuccessAddress: "192.0.2.10", Duration: 42 * time.Millisecond,
	}
	handler, cookie := newServerDetailTestHandler(t, serverDetailHandlerOptions{
		servers: store, writer: &stubServerWriter{}, access: &stubAccessStore{},
	})
	page := serversGet(t, handler, cookie, "/ui/servers/srv-fine")
	if !strings.Contains(page, "上次测试：今天 17:16") {
		t.Fatalf("单机详情页页头应使用列表短时间格式：\n%s", page)
	}
	if strings.Contains(page, "17:16:00") || strings.Contains(page, "Z07:00") {
		t.Fatalf("单机详情页页头不应显示秒或时区偏移：\n%s", page)
	}
	if got := strings.Count(page, "已连上"); got != 1 {
		t.Fatalf("单机详情页只应显示一份已连上提示，实际 %d 处：\n%s", got, page)
	}
}
