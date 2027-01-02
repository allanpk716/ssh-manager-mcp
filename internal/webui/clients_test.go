package webui

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestAuthorityClientListShowsInstancesAndPairingCard(t *testing.T) {
	store := pairingTestStore()
	store.clients = []ClientSummary{{
		ID: "client-1", Name: "笔记本", ProfileName: "运维", ServerCount: 2,
		LastPullAt:    time.Date(2026, 11, 18, 10, 0, 0, 0, time.Local),
		ClientVersion: "v0.22.0", RecommendedVersion: "v0.23.0", MachineName: "工作站", Paired: true,
		UpdateStatus: "no_permission",
	}}
	handler, _ := newAuthorityForPairingTest(t, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")

	page := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/", cookie)
	body := readResponseBody(t, page)
	if page.StatusCode != http.StatusOK {
		t.Fatalf("电脑列表状态码=%d 页面：\n%s", page.StatusCode, body)
	}
	for _, want := range []string{
		"<h1>电脑</h1>", "已经加入这台中心机的电脑。每台电脑只能用你勾选的服务器。",
		"让一台电脑加入", "笔记本", "能用 2 台服务器", "天前", "版本 v0.22.0",
		"超过 1 天没更新", "有新版本", "3 台电脑想加入，等你批准", `href="/ui/clients/pairing"`,
		"自动升级失败：没有写入程序目录的权限，请在那台电脑用管理员身份运行 sshmgr update",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("电脑列表应包含 %q：\n%s", want, body)
		}
	}
	for _, forbidden := range []string{"设备码", "项目令牌", "站点", "网络成员", "登录条目", "兜底主机", "cache token"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("电脑列表不应出现 %q：\n%s", forbidden, body)
		}
	}
	if strings.Contains(body, "上次更新 ") || strings.Contains(body, `class="assistant-kicker"`) {
		t.Fatalf("电脑列表不应重复小标题或「上次更新」前缀：\n%s", body)
	}
}

func TestClientAutoUpdateStatusTextHidesReachedTarget(t *testing.T) {
	client := ClientSummary{ClientVersion: "v0.22.0", RecommendedVersion: "v0.22.0", UpdateStatus: "replace_failed"}
	if client.AutoUpdateStatusText() != "" {
		t.Fatalf("reached target must hide stale failure, got %q", client.AutoUpdateStatusText())
	}
	client.RecommendedVersion = "v0.23.0"
	if !strings.Contains(client.AutoUpdateStatusText(), "替换程序失败") {
		t.Fatalf("failure text = %q", client.AutoUpdateStatusText())
	}
}

func TestAuthorityClientDetailSavedNoticeIsShort(t *testing.T) {
	store := pairingTestStore()
	store.client = &ClientDetail{
		ClientSummary: ClientSummary{ID: "client-1", Name: "笔记本", ProfileName: "运维"},
		ProfileID:     "profile-ops",
	}
	handler, _ := newAuthorityForPairingTest(t, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")

	page := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/client-1?notice=servers", cookie)
	body := readResponseBody(t, page)
	if page.StatusCode != http.StatusOK || !strings.Contains(body, `<div class="operation-result">已保存。</div>`) {
		t.Fatalf("保存后的提示应只有「已保存。」，状态码=%d 页面：\n%s", page.StatusCode, body)
	}
	if strings.Contains(body, "正在使用的 AI 会话默认每 5 分钟自动检查") {
		t.Fatalf("保存提示不应重复生效时间说明：\n%s", body)
	}
}

func TestAuthorityClientDetailShowsProfileStatusMachineAndResources(t *testing.T) {
	store := pairingTestStore()
	store.client = &ClientDetail{
		ClientSummary: ClientSummary{
			ID: "client-1", Name: "笔记本", ProfileName: "运维", ServerCount: 2,
			LastPullAt:    time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC),
			ClientVersion: "v0.22.0", MachineName: "工作站", Paired: true,
		},
		ProfileID: "profile-ops", RecommendedVersion: "v0.22.0", TokenPrefix: "abc123",
		Servers: []AccessServerRef{{ID: "server-web", Name: "web-1"}, {ID: "server-old", Name: "old-1"}},
		Machine: &ClientMachine{ID: "machine-1", Name: "工作站", SitePath: "公司 / 一号楼"},
		Software: &ClientSoftwareSummary{
			LastCollectedAt: time.Date(2026, 11, 18, 9, 30, 0, 0, time.UTC),
			ItemCount:       3, UnidentifiedProcessCount: 1,
			TopItems: []string{"Ubuntu 24.04.1", "nginx 1.24.0"},
		},
		Secrets: []ClientResource{{ID: "secret-1", Name: "MATRIX_TOKEN", Note: "浏览器测试密码与密钥", ViaServers: []string{"db-1"}}},
		Shares:  []ClientResource{{ID: "share-1", Name: "datasets", Note: "临时数据", ViaServers: []string{"db-1"}}},
	}
	handler, _ := newAuthorityForPairingTest(t, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")

	page := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/client-1", cookie)
	body := readResponseBody(t, page)
	if page.StatusCode != http.StatusOK {
		t.Fatalf("电脑详情状态码=%d 页面：\n%s", page.StatusCode, body)
	}
	for _, want := range []string{
		"<h1>笔记本</h1>", "状态", `<div class="client-status-row"><dt>上次更新</dt>`,
		`<div class="client-status-row"><dt>版本</dt><dd>v0.22.0（最新）</dd></div>`,
		"能用的服务器", "权限分组：运维", "更多信息", "这台电脑是哪台设备", "工作站", "公司 / 一号楼",
		"密码、密钥与共享存储", "MATRIX_TOKEN", "浏览器测试密码与密钥", "因为它能用 db-1",
		"datasets", "临时数据", "共享存储 · 因为它能用 db-1", "移除这台电脑", `class="danger-button"`,
		"保存后，那台电脑上的 AI 下次查询时就会更新，最迟 5 分钟；想马上更新，在那台电脑的主页点「立即同步」。",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("电脑详情应包含 %q：\n%s", want, body)
		}
	}
	if strings.Count(body, "<h2>能用的服务器</h2>") != 1 || strings.Contains(body, "<legend>能用的服务器</legend>") {
		t.Fatalf("电脑详情的服务器标题只应出现一次：\n%s", body)
	}
}

func TestAuthorityClientProfileChangeShowsPreviewBeforeWrite(t *testing.T) {
	store := pairingTestStore()
	store.client = &ClientDetail{
		ClientSummary: ClientSummary{ID: "client-1", Name: "笔记本", ProfileName: "运维"},
		ProfileID:     "profile-ops",
	}
	store.clientProfilePreview = &ClientProfilePreview{
		ClientName: "笔记本", CurrentProfileID: "profile-ops", CurrentProfileName: "运维",
		DesiredProfileID: "profile-dev", DesiredProfileName: "开发",
		AddedServers: []AccessServerRef{{ID: "server-db", Name: "db-1"}},
		LostServers:  []AccessServerRef{{ID: "server-web", Name: "web-1"}},
		AddedSecrets: []ClientResource{{ID: "secret-db", Name: "DB_TOKEN", Note: "数据库密码与密钥", ViaServers: []string{"db-1"}}},
		LostSecrets:  []ClientResource{{ID: "secret-web", Name: "WEB_TOKEN", Note: "网站密码与密钥", ViaServers: []string{"web-1"}}},
		AddedShares:  []ClientResource{{ID: "share-db", Name: "datasets", Note: "数据集"}},
		LostShares:   []ClientResource{{ID: "share-web", Name: "backups", Note: "备份"}},
	}
	handler, _ := newAuthorityForPairingTest(t, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")

	page := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/client-1/profile?profile=profile-dev", cookie)
	body := readResponseBody(t, page)
	if page.StatusCode != http.StatusOK {
		t.Fatalf("更换 profile 预览状态码=%d 页面：\n%s", page.StatusCode, body)
	}
	for _, want := range []string{
		"<h1>更换权限分组</h1>", "运维 → 开发", "会多出这些服务器：1 台 · db-1", "会失去这些服务器：1 台 · web-1",
		"会多出这些密码与密钥：1 项 · DB_TOKEN", "会失去这些密码与密钥：1 项 · WEB_TOKEN",
		"会多出这些共享存储：1 项 · datasets", "会失去这些共享存储：1 项 · backups",
		`name="expected_profile" value="profile-ops"`, `action="/ui/clients/client-1/profile"`, "确认更换",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("更换 profile 预览应包含 %q：\n%s", want, body)
		}
	}
	csrfToken := hiddenInputValue(t, body, "csrf_token")

	response := authorityPostForm(t, handler, "192.0.2.50:7879", "/ui/clients/client-1/profile", url.Values{
		"csrf_token": {csrfToken}, "profile": {"profile-dev"}, "expected_profile": {"profile-ops"},
	}, cookie)
	responseBody := readResponseBody(t, response)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/ui/clients/client-1?notice=profile" {
		t.Fatalf("确认更换状态码=%d 跳转=%q 页面：\n%s", response.StatusCode, response.Header.Get("Location"), responseBody)
	}
	if store.changeProfileClientID != "client-1" || store.changeProfileExpected != "profile-ops" ||
		store.changeProfileDesired != "profile-dev" || store.changeProfileSrc.RemoteAddress != "198.51.100.9" {
		t.Fatalf("更换 profile 参数不正确：%+v", store)
	}
}

func TestAuthorityClientProfilePreviewUsesCommonControlsAndEmptyState(t *testing.T) {
	store := pairingTestStore()
	store.client = &ClientDetail{
		ClientSummary: ClientSummary{ID: "client-1", Name: "笔记本", ProfileName: "运维"},
		ProfileID:     "profile-ops",
	}
	store.clientProfilePreview = &ClientProfilePreview{
		ClientName: "笔记本", CurrentProfileID: "profile-ops", CurrentProfileName: "运维",
		DesiredProfileID: "profile-dev", DesiredProfileName: "开发",
	}
	handler, _ := newAuthorityForPairingTest(t, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")

	page := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/client-1/profile?profile=profile-dev", cookie)
	body := readResponseBody(t, page)
	if page.StatusCode != http.StatusOK {
		t.Fatalf("空变更预览状态码=%d 页面：\n%s", page.StatusCode, body)
	}
	if strings.Contains(body, "0 项：") || strings.Contains(body, "0 台：") {
		t.Fatalf("空增减项不得显示“0 项：”：\n%s", body)
	}
	for _, want := range []string{"能用的东西不变", `class="primary-button"`, `class="secondary-button"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("更换 profile 预览应包含 %q：\n%s", want, body)
		}
	}
}

func TestAuthorityClientMachineChoiceWritesAssociation(t *testing.T) {
	store := pairingTestStore()
	store.client = &ClientDetail{
		ClientSummary: ClientSummary{ID: "client-1", Name: "笔记本"},
		ProfileID:     "profile-ops",
	}
	store.machineChoices = []ClientMachineChoice{{
		ID: "machine-1", Name: "工作站", SitePath: "公司 / 一号楼", Available: true,
	}}
	handler, _ := newAuthorityForPairingTest(t, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")

	page := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/client-1/machine", cookie)
	body := readResponseBody(t, page)
	if page.StatusCode != http.StatusOK {
		t.Fatalf("选择机器状态码=%d 页面：\n%s", page.StatusCode, body)
	}
	for _, want := range []string{
		"<h1>选择机器</h1>", "公司 / 一号楼", `value="machine-1"`, "工作站", "新建一台机器", "name=\"new_machine\"",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("选择机器页应包含 %q：\n%s", want, body)
		}
	}
	csrfToken := hiddenInputValue(t, body, "csrf_token")

	response := authorityPostForm(t, handler, "192.0.2.50:7879", "/ui/clients/client-1/machine", url.Values{
		"csrf_token": {csrfToken}, "machine_id": {"machine-1"},
	}, cookie)
	responseBody := readResponseBody(t, response)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/ui/clients/client-1?notice=machine" {
		t.Fatalf("关联机器状态码=%d 跳转=%q 页面：\n%s", response.StatusCode, response.Header.Get("Location"), responseBody)
	}
	if store.linkMachineClientID != "client-1" || store.linkMachineID != "machine-1" ||
		store.linkMachineSrc.RemoteAddress != "198.51.100.9" {
		t.Fatalf("关联机器参数不正确：%+v", store)
	}
}

func TestAuthorityClientRemoveRequiresConfirmAndRevokes(t *testing.T) {
	store := pairingTestStore()
	store.client = &ClientDetail{
		ClientSummary: ClientSummary{ID: "client-1", Name: "笔记本"},
		ProfileID:     "profile-ops",
	}
	handler, _ := newAuthorityForPairingTest(t, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")

	page := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/client-1/remove", cookie)
	body := readResponseBody(t, page)
	if page.StatusCode != http.StatusOK || !strings.Contains(body, "移除电脑 笔记本") ||
		!strings.Contains(body, "不能再用这台中心机") {
		t.Fatalf("移除确认页状态码=%d 页面：\n%s", page.StatusCode, body)
	}
	if !strings.Contains(body, "我知道它将不能再用") || strings.Count(body, "确认移除") != 1 {
		t.Fatalf("勾选框应写后果，按钮保持「确认移除」：\n%s", body)
	}
	csrfToken := hiddenInputValue(t, body, "csrf_token")
	response := authorityPostForm(t, handler, "192.0.2.50:7879", "/ui/clients/client-1/remove", url.Values{
		"csrf_token": {csrfToken}, "confirm": {"1"},
	}, cookie)
	responseBody := readResponseBody(t, response)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/ui/clients/?notice=removed" {
		t.Fatalf("确认移除状态码=%d 跳转=%q 页面：\n%s", response.StatusCode, response.Header.Get("Location"), responseBody)
	}
	if store.removeClientID != "client-1" || store.removeClientSrc.RemoteAddress != "198.51.100.9" {
		t.Fatalf("移除参数不正确：%+v", store)
	}
}
