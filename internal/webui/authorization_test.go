package webui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// authorizationSecretSource 是授权页测试用的密码与密钥读取来源，额外实现
// 缺备注查询，用于验证提示与主页待办。
type authorizationSecretSource struct {
	rows            []SecretRow
	missingNoteRows []SecretRow
	deliveryRecords []SecretDeliveryRecordRow
	deliveryQueried string
}

func (s authorizationSecretSource) ListSecrets(_, _, _ string) ([]SecretRow, error) {
	return s.rows, nil
}

func (s authorizationSecretSource) ListSecretsWithoutNote() ([]SecretRow, error) {
	return s.missingNoteRows, nil
}

func (s authorizationSecretSource) SecretDeliveryRecords(secretName string) ([]SecretDeliveryRecordRow, error) {
	s.deliveryQueried = secretName
	return s.deliveryRecords, nil
}

type authorizationShareSource struct {
	shares          []ShareRow
	missingNoteRows []ShareRow
}

func (s authorizationShareSource) ListShares(_, _, _ string) ([]ShareRow, error) {
	return s.shares, nil
}

func (s authorizationShareSource) ListSharedStoragesWithoutNote() ([]ShareRow, error) {
	return s.missingNoteRows, nil
}

func (s authorizationShareSource) ShareDetail(_, identifier string) (*ShareRow, error) {
	for index := range s.shares {
		if s.shares[index].ID == identifier || s.shares[index].Name == identifier {
			row := s.shares[index]
			return &row, nil
		}
	}
	return nil, &ShareNotFoundError{Identifier: identifier}
}

type authorizationTopologySource struct{}

func (authorizationTopologySource) Topology(_, _ string) (*TopologyData, error) {
	return &TopologyData{
		Sites:    []TopologySite{{ID: "site-home", Name: "家", LocationPath: "公司 / 家"}},
		Networks: []TopologyNetwork{{ID: "network-home", Name: "家庭局域网", Type: "physical", SiteID: "site-home"}},
		Devices: []TopologyDevice{{
			ID: "device-work", Name: "工作站", SiteID: "site-home", LocationPath: "公司 / 家",
			Servers: []TopologyDeviceServer{{ID: "server-web", Name: "web-1"}},
		}},
		Memberships: []TopologyMembership{{DeviceID: "device-work", NetworkID: "network-home"}},
	}, nil
}

type authorizationShareWriter struct{}

func (authorizationShareWriter) AddShare(ShareAddForm, ShareWriteSource) (*ShareRow, error) {
	return nil, nil
}

func (authorizationShareWriter) AddShareSetup(ShareSetupForm, []ShareReachServerResult, ShareWriteSource) (*ShareRow, error) {
	return nil, nil
}

func (authorizationShareWriter) EditShare(string, ShareEditForm, ShareWriteSource) (*ShareRow, error) {
	return nil, nil
}

func (authorizationShareWriter) DeleteShare(string, ShareWriteSource) error { return nil }

type authorizationSecretWriter struct {
	preview     SecretAuthorizationPreview
	target      []SecretAuthorizationCell
	applyTarget []SecretAuthorizationCell
	applyResult SecretApplyResult
}

func (w *authorizationSecretWriter) AddSecret(string, string, string, []byte, SecretWriteSource) error {
	return nil
}

func (w *authorizationSecretWriter) AddSecretWithServers(
	_, _, _ string, _ []byte, _ []string, _ SecretWriteSource,
) (string, error) {
	return "secret-new", nil
}

func (w *authorizationSecretWriter) SetSecretValue(string, []byte, SecretWriteSource) error {
	return nil
}

func (w *authorizationSecretWriter) EditSecretMetadata(string, string, string, SecretWriteSource) error {
	return nil
}

func (w *authorizationSecretWriter) DeleteSecret(string, SecretWriteSource) error { return nil }

func (w *authorizationSecretWriter) PreviewAuthorization(target []SecretAuthorizationCell) (SecretAuthorizationPreview, error) {
	w.target = append([]SecretAuthorizationCell(nil), target...)
	return w.preview, nil
}

func (w *authorizationSecretWriter) ApplyAuthorization(target []SecretAuthorizationCell, summary string, source SecretWriteSource) (SecretApplyResult, *SecretAuthorizationConflict, error) {
	w.applyTarget = append([]SecretAuthorizationCell(nil), target...)
	return w.applyResult, nil, nil
}

func newAuthorizationTestHandler(t *testing.T) (http.Handler, *stubAccessStore, *authorizationSecretWriter, *http.Cookie) {
	t.Helper()
	access := &stubAccessStore{
		profiles: []AccessProfileSummary{{
			ID: "profile-1", Name: "运维",
			Servers: []AccessServerRef{{ID: "server-web", Name: "web-1"}},
		}},
		clients: []ClientSummary{{
			ID: "client-1", Name: "笔记本", ProfileID: "profile-1", ProfileName: "运维",
		}},
	}
	writer := &authorizationSecretWriter{preview: SecretAuthorizationPreview{
		Changes: []SecretAuthorizationChange{{
			SecretID: "secret-1", SecretName: "MATRIX_TOKEN",
			Added:   []SecretAuthorizationServer{{ID: "server-db", Name: "db-1"}},
			Removed: []SecretAuthorizationServer{{ID: "server-web", Name: "web-1"}},
		}},
		TotalAdded: 1, TotalRemoved: 1, Summary: "授权变更摘要",
	}}
	handler, startup, err := New(Config{
		Role: RoleStandalone,
		Servers: &stubServerSource{rows: []ServerRow{
			{ID: "server-web", Name: "web-1"}, {ID: "server-db", Name: "db-1"},
		}},
		Access: access,
		Secrets: authorizationSecretSource{
			rows: []SecretRow{{
				ID: "secret-1", Name: "MATRIX_TOKEN", Note: "浏览器测试密码与密钥",
				AllowedServers: []string{"web-1"},
			}, {
				ID: "secret-2", Name: "EMPTY_NOTE", Note: " ",
			}},
			missingNoteRows: []SecretRow{{ID: "secret-2", Name: "EMPTY_NOTE"}},
		},
		SecretsWriter: writer,
		SharesWriter:  authorizationShareWriter{},
		Shares: authorizationShareSource{shares: []ShareRow{{
			ID: "share-1", Name: "datasets", Note: "临时数据", DeviceName: "工作站",
			PasswordSecret: "MATRIX_TOKEN", PasswordSecretID: "secret-1",
			MountableServers: []ShareServerView{{ID: "server-web", Name: "web-1"}},
			MountableCount:   1,
		}}},
		Topology: authorizationTopologySource{},
		Port:     18080,
	})
	if err != nil {
		t.Fatalf("构造 Web UI Handler 失败：%v", err)
	}
	resp := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookies := resp.Cookies()
	if len(cookies) != 1 {
		t.Fatalf("应签发会话 cookie，实际 %d 个", len(cookies))
	}
	return handler, access, writer, cookies[0]
}

func authorizationForbiddenWords() []string {
	return []string{"项目令牌", "设备码", "站点", "网络成员", "登录条目", "兜底主机", "cache token"}
}

func TestAuthorizationSubpagesShowCardsAndClientCounts(t *testing.T) {
	handler, _, _, cookie := newAuthorizationTestHandler(t)

	profilePage := doGetWithCookie(t, handler, cookie, "/ui/authorization/profiles")
	profileBody := readResponseBody(t, profilePage)
	if profilePage.StatusCode != http.StatusOK {
		t.Fatalf("权限分组（Profile）子页状态码=%d 页面：\n%s", profilePage.StatusCode, profileBody)
	}
	for _, want := range []string{
		`href="/ui/authorization/profiles"`, `href="/ui/authorization/secrets"`, `href="/ui/authorization/shares"`,
		"运维", "1 台服务器", "1 台电脑", "新建分组", `href="/ui/authorization/profiles/profile-1"`,
	} {
		if !strings.Contains(profileBody, want) {
			t.Fatalf("权限分组（Profile）子页应包含 %q：\n%s", want, profileBody)
		}
	}

	secretPage := doGetWithCookie(t, handler, cookie, "/ui/authorization/secrets")
	secretBody := readResponseBody(t, secretPage)
	if secretPage.StatusCode != http.StatusOK {
		t.Fatalf("密码与密钥子页状态码=%d 页面：\n%s", secretPage.StatusCode, secretBody)
	}
	for _, want := range []string{
		"MATRIX_TOKEN", "浏览器测试密码与密钥", "能用 1 台", "还没有服务器能用它",
		"1 个密码或密钥缺用途说明", "去补充", `href="/ui/authorization/secrets/secret-1"`,
	} {
		if !strings.Contains(secretBody, want) {
			t.Fatalf("密码与密钥子页应包含 %q：\n%s", want, secretBody)
		}
	}

	sharePage := doGetWithCookie(t, handler, cookie, "/ui/authorization/shares")
	shareBody := readResponseBody(t, sharePage)
	if sharePage.StatusCode != http.StatusOK {
		t.Fatalf("共享存储子页状态码=%d 页面：\n%s", sharePage.StatusCode, shareBody)
	}
	for _, want := range []string{"datasets", "临时数据", "工作站 提供", "可挂载 1 台"} {
		if !strings.Contains(shareBody, want) {
			t.Fatalf("共享存储子页应包含 %q：\n%s", want, shareBody)
		}
	}
	for _, forbidden := range authorizationForbiddenWords() {
		for name, body := range map[string]string{"权限分组（Profile）": profileBody, "密码与密钥": secretBody, "共享存储": shareBody} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("%s 子页不应出现 %q：\n%s", name, forbidden, body)
			}
		}
	}
}

func TestAuthorizationProfileCreateSubmitsServersInOneRequest(t *testing.T) {
	handler, access, _, cookie := newAuthorizationTestHandler(t)

	page := doGetWithCookie(t, handler, cookie, "/ui/authorization/profiles")
	body := readResponseBody(t, page)
	if page.StatusCode != http.StatusOK || !strings.Contains(body, `name="server" value="server-db"`) {
		t.Fatalf("新建表单应列出服务器勾选框，状态码=%d 页面：\n%s", page.StatusCode, body)
	}
	csrfToken := hiddenInputValue(t, body, "csrf_token")
	form := url.Values{
		"csrf_token": {csrfToken}, "name": {"夜间值班"}, "server": {"server-web", "server-db"},
	}
	request := httptest.NewRequest(http.MethodPost, "/ui/access/profiles", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Host = "127.0.0.1:18080"
	request.Header.Set("Origin", "http://127.0.0.1:18080")
	request.RemoteAddr = "127.0.0.1:12345"
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	responseBody := recorder.Body.String()
	if recorder.Code != http.StatusSeeOther || recorder.Header().Get("Location") != "/ui/authorization/profiles" {
		t.Fatalf("一页新建后应回列表，状态码=%d 跳转=%q 页面：\n%s",
			recorder.Code, recorder.Header().Get("Location"), responseBody)
	}
	if access.addName != "夜间值班" ||
		strings.Join(access.grantDesired, ",") != "server-web,server-db" ||
		access.addSrc.RemoteAddress != "127.0.0.1" {
		t.Fatalf("一页新建应把名称、服务器与来源交给同一个入口：%+v", access)
	}
}

func TestAuthorizationDetailPagesShowClientAccess(t *testing.T) {
	handler, _, _, cookie := newAuthorizationTestHandler(t)

	secretPage := doGetWithCookie(t, handler, cookie, "/ui/authorization/secrets/secret-1")
	secretBody := readResponseBody(t, secretPage)
	if secretPage.StatusCode != http.StatusOK {
		t.Fatalf("密码与密钥详情状态码=%d 页面：\n%s", secretPage.StatusCode, secretBody)
	}
	for _, want := range []string{
		"浏览器测试密码与密钥", "怎么用", `href="/ui/authorization/secrets/secret-1/servers"`, "一次调整多个",
	} {
		if !strings.Contains(secretBody, want) {
			t.Fatalf("密码与密钥详情应包含 %q：\n%s", want, secretBody)
		}
	}

	sharePage := doGetWithCookie(t, handler, cookie, "/ui/authorization/shares/share-1")
	shareBody := readResponseBody(t, sharePage)
	if sharePage.StatusCode != http.StatusOK {
		t.Fatalf("共享存储详情状态码=%d 页面：\n%s", sharePage.StatusCode, shareBody)
	}
	for _, want := range []string{
		"临时数据", "能用它的服务器", `href="/ui/authorization/shares/share-1/servers"`, "一次调整多个",
	} {
		if !strings.Contains(shareBody, want) {
			t.Fatalf("共享存储详情应包含 %q：\n%s", want, shareBody)
		}
	}
	for _, forbidden := range authorizationForbiddenWords() {
		if strings.Contains(shareBody, forbidden) {
			t.Fatalf("共享存储详情不应出现 %q：\n%s", forbidden, shareBody)
		}
	}
}

func TestServerSelectionPageRendersReusableComponent(t *testing.T) {
	handler, _, _, cookie := newAuthorizationTestHandler(t)

	response := doGetWithCookie(t, handler, cookie, "/ui/authorization/secrets/secret-1/servers")
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("服务器勾选页状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	for _, want := range []string{
		"搜索服务器", "按地点筛选", "按网络筛选", "按权限分组筛选",
		"全选当前筛选结果", "新增 0 台、移除 0 台", "看看改了什么",
		`data-server-selection`, `data-server-site="site-home"`, `data-server-network="network-home"`,
		`data-server-profile="profile-1"`, `name="server" value="server-web" checked`,
		`name="expected" value="server-web"`, `name="resource_kind" value="secret"`,
		`name="resource_id" value="secret-1"`, `data-selection-search`, `data-selection-toggle`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("服务器勾选页应包含 %q：\n%s", want, body)
		}
	}
}

func TestServerSelectionConfirmReusesSecretAuthorizationPreview(t *testing.T) {
	handler, _, writer, cookie := newAuthorizationTestHandler(t)
	selection := doGetWithCookie(t, handler, cookie, "/ui/authorization/secrets/secret-1/servers")
	csrf := hiddenInputValue(t, readResponseBody(t, selection), "csrf_token")

	req := httptest.NewRequest(http.MethodPost, "/ui/authorization/selection/preview", strings.NewReader(url.Values{
		"csrf_token":    {csrf},
		"resource_kind": {"secret"},
		"resource_id":   {"secret-1"},
		"return_to":     {"/ui/authorization/secrets/secret-1"},
		"server":        {"server-db"},
	}.Encode()))
	req.Host = "127.0.0.1:18080"
	req.AddCookie(cookie)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://127.0.0.1:18080")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	response := rec.Result()
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("确认页状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	for _, want := range []string{
		"密码与密钥授权预览", "新增 1 个授权，移除 1 个授权。", "db-1", "web-1",
		"实际能拿到它的电脑如何变化", "笔记本", "经 web-1", "提交后无法拿到",
		`action="/ui/secrets/authorization/confirm"`, `value="secret-1 server-db 1"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("确认页应包含 %q：\n%s", want, body)
		}
	}
	if len(writer.target) == 0 {
		t.Fatalf("确认页应经密码与密钥授权预览来源计算差异")
	}
}

func TestServerSelectionAddModeKeepsCurrentServers(t *testing.T) {
	handler, access, _, cookie := newAuthorizationTestHandler(t)

	selection := doGetWithCookie(t, handler, cookie,
		"/ui/authorization/profiles/profile-1/servers?server=server-db&mode=add&return_to=%2Fui%2Fservers%2F")
	selectionBody := readResponseBody(t, selection)
	if selection.StatusCode != http.StatusOK {
		t.Fatalf("权限分组（Profile）追加勾选页状态码=%d 页面：\n%s", selection.StatusCode, selectionBody)
	}
	for _, want := range []string{
		"新增 1 台、移除 0 台",
		`name="server" value="server-web" checked`,
		`name="server" value="server-db" checked`,
		`name="mode" value="add"`,
		`name="return_to" value="/ui/servers/"`,
	} {
		if !strings.Contains(selectionBody, want) {
			t.Fatalf("追加勾选页应包含 %q：\n%s", want, selectionBody)
		}
	}
	csrf := hiddenInputValue(t, selectionBody, "csrf_token")

	preview := postStandaloneForm(t, handler, cookie, "/ui/authorization/selection/preview", url.Values{
		"csrf_token":    {csrf},
		"resource_kind": {"profile"},
		"resource_id":   {"profile-1"},
		"mode":          {"add"},
		"return_to":     {"/ui/servers/"},
		"server":        {"server-db"},
	})
	previewBody := readResponseBody(t, preview)
	if preview.StatusCode != http.StatusOK {
		t.Fatalf("权限分组（Profile）追加确认页状态码=%d 页面：\n%s", preview.StatusCode, previewBody)
	}
	for _, want := range []string{"新增 1 台，移除 0 台", "db-1", `name="server" value="server-web"`, `name="server" value="server-db"`} {
		if !strings.Contains(previewBody, want) {
			t.Fatalf("权限分组（Profile）追加确认页应包含 %q：\n%s", want, previewBody)
		}
	}
	if strings.Contains(previewBody, "移除：web-1") {
		t.Fatalf("追加模式不得把原有授权列为移除：\n%s", previewBody)
	}
	if !strings.Contains(previewBody, `href="/ui/servers/"`) {
		t.Fatalf("追加确认页应能返回服务器列表：\n%s", previewBody)
	}

	confirmed := postStandaloneForm(t, handler, cookie, "/ui/access/profiles/profile-1/grants", url.Values{
		"csrf_token": {csrf},
		"expected":   {"server-web"},
		"server":     {"server-web", "server-db"},
		"return_to":  {"/ui/servers/"},
	})
	confirmedBody := readResponseBody(t, confirmed)
	if confirmed.StatusCode != http.StatusSeeOther || confirmed.Header.Get("Location") != "/ui/servers/" {
		t.Fatalf("追加保存后应回到服务器列表，状态码=%d 跳转=%q 页面：\n%s",
			confirmed.StatusCode, confirmed.Header.Get("Location"), confirmedBody)
	}
	if strings.Join(access.grantExpected, ",") != "server-web" ||
		strings.Join(access.grantDesired, ",") != "server-web,server-db" {
		t.Fatalf("追加保存应保留原服务器并加入新服务器，实际 expected=%v desired=%v",
			access.grantExpected, access.grantDesired)
	}
}

func TestServerSelectionAddModeKeepsSecretAndShareTargets(t *testing.T) {
	handler, _, writer, cookie := newAuthorizationTestHandler(t)

	cases := []struct {
		name         string
		kind         string
		id           string
		selectionURL string
	}{
		{
			name: "密码与密钥", kind: "secret", id: "secret-1",
			selectionURL: "/ui/authorization/secrets/secret-1/servers",
		},
		{
			name: "共享存储", kind: "share", id: "share-1",
			selectionURL: "/ui/authorization/shares/share-1/servers",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			selection := doGetWithCookie(t, handler, cookie,
				testCase.selectionURL+"?server=server-db&mode=add&return_to=%2Fui%2Fservers%2F")
			selectionBody := readResponseBody(t, selection)
			if selection.StatusCode != http.StatusOK {
				t.Fatalf("追加勾选页状态码=%d 页面：\n%s", selection.StatusCode, selectionBody)
			}
			if !strings.Contains(selectionBody, "新增 1 台、移除 0 台") {
				t.Fatalf("追加勾选页不应产生移除：\n%s", selectionBody)
			}
			csrf := hiddenInputValue(t, selectionBody, "csrf_token")
			writer.target = nil
			preview := postStandaloneForm(t, handler, cookie, "/ui/authorization/selection/preview", url.Values{
				"csrf_token":    {csrf},
				"resource_kind": {testCase.kind},
				"resource_id":   {testCase.id},
				"mode":          {"add"},
				"return_to":     {"/ui/servers/"},
				"server":        {"server-db"},
			})
			previewBody := readResponseBody(t, preview)
			if preview.StatusCode != http.StatusOK {
				t.Fatalf("追加确认页状态码=%d 页面：\n%s", preview.StatusCode, previewBody)
			}
			allowed := map[string]bool{}
			for _, cell := range writer.target {
				allowed[cell.ServerID] = cell.Allow
			}
			if !allowed["server-web"] || !allowed["server-db"] {
				t.Fatalf("追加模式应保留原有服务器并允许新服务器，目标授权格：%+v", writer.target)
			}
			if !strings.Contains(previewBody, `href="/ui/servers/"`) {
				t.Fatalf("追加确认页应能返回服务器列表：\n%s", previewBody)
			}
			writer.applyResult = SecretApplyResult{Applied: true}
			confirmForm := url.Values{
				"csrf_token": {csrf},
				"summary":    {"授权变更摘要"},
				"return_to":  {"/ui/servers/"},
			}
			if testCase.kind == authorizationResourceKindSharedStore {
				confirmForm.Set("authorization_view", "share-scope")
				confirmForm.Set("share_id", testCase.id)
			}
			for _, cell := range writer.target {
				confirmForm.Add("target", encodeSecretTarget(cell))
			}
			confirmed := postStandaloneForm(t, handler, cookie, "/ui/secrets/authorization/confirm", confirmForm)
			confirmedBody := readResponseBody(t, confirmed)
			if confirmed.StatusCode != http.StatusSeeOther || confirmed.Header.Get("Location") != "/ui/servers/" {
				t.Fatalf("批量授权保存后应回到服务器列表，状态码=%d 跳转=%q 页面：\n%s",
					confirmed.StatusCode, confirmed.Header.Get("Location"), confirmedBody)
			}
			allowedAfterApply := map[string]bool{}
			for _, cell := range writer.applyTarget {
				allowedAfterApply[cell.ServerID] = cell.Allow
			}
			if !allowedAfterApply["server-web"] || !allowedAfterApply["server-db"] {
				t.Fatalf("批量授权保存应写入并集，实际目标授权格：%+v", writer.applyTarget)
			}
		})
	}
}

func TestProfileServerSelectionConfirmAndApply(t *testing.T) {
	handler, access, _, cookie := newAuthorizationTestHandler(t)
	selection := doGetWithCookie(t, handler, cookie, "/ui/authorization/profiles/profile-1/servers")
	selectionBody := readResponseBody(t, selection)
	if selection.StatusCode != http.StatusOK {
		t.Fatalf("权限分组（Profile）勾选页状态码=%d 页面：\n%s", selection.StatusCode, selectionBody)
	}
	csrf := hiddenInputValue(t, selectionBody, "csrf_token")

	req := httptest.NewRequest(http.MethodPost, "/ui/authorization/selection/preview", strings.NewReader(url.Values{
		"csrf_token":    {csrf},
		"resource_kind": {"profile"},
		"resource_id":   {"profile-1"},
		"return_to":     {"/ui/authorization/profiles/profile-1"},
		"server":        {"server-db"},
	}.Encode()))
	req.Host = "127.0.0.1:18080"
	req.AddCookie(cookie)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://127.0.0.1:18080")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	response := rec.Result()
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("权限分组（Profile）确认页状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	for _, want := range []string{
		"确认授权", "新增 1 台", "移除 1 台", "db-1", "web-1",
		"实际能拿到它的电脑如何变化", "笔记本", "现在经 web-1", "提交后无法拿到",
		`action="/ui/access/profiles/profile-1/grants"`,
		`name="expected" value="server-web"`, `name="server" value="server-db"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("权限分组（Profile）确认页应包含 %q：\n%s", want, body)
		}
	}

	confirm := postStandaloneForm(t, handler, cookie, "/ui/access/profiles/profile-1/grants", url.Values{
		"csrf_token": {csrf},
		"expected":   {"server-web"},
		"server":     {"server-db"},
	})
	confirmBody := readResponseBody(t, confirm)
	if confirm.StatusCode != http.StatusSeeOther || confirm.Header.Get("Location") != "/ui/authorization/profiles" {
		t.Fatalf("确认保存应跳回 权限分组子页，状态码=%d 跳转=%q 页面：\n%s",
			confirm.StatusCode, confirm.Header.Get("Location"), confirmBody)
	}
	if access.grantProfileID != "profile-1" {
		t.Fatalf("保存请求应指定 profile，实际 %q", access.grantProfileID)
	}
	if strings.Join(access.grantExpected, ",") != "server-web" || strings.Join(access.grantDesired, ",") != "server-db" {
		t.Fatalf("保存请求应携带期望与目标集合，实际 expected=%v desired=%v",
			access.grantExpected, access.grantDesired)
	}
}

func TestNewSecretFormRequiresNote(t *testing.T) {
	handler, _, _, cookie := newAuthorizationTestHandler(t)

	response := doGetWithCookie(t, handler, cookie, "/ui/authorization/secrets/new")
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("新建密码与密钥状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	for _, want := range []string{
		`<textarea id="secret-note" name="note" required`, `data-note-submit disabled`,
		"AI 靠这句话判断用途。",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("新建密码与密钥表单应包含 %q：\n%s", want, body)
		}
	}
}

func TestOldAccessRoutesRedirectToAuthorizationPages(t *testing.T) {
	handler, _, _, cookie := newAuthorizationTestHandler(t)

	list := doGetWithCookie(t, handler, cookie, "/ui/access/profiles")
	if list.StatusCode != http.StatusSeeOther || list.Header.Get("Location") != "/ui/authorization/profiles" {
		t.Fatalf("旧 Profile 地址应重定向，状态码=%d 跳转=%q", list.StatusCode, list.Header.Get("Location"))
	}
	grants := doGetWithCookie(t, handler, cookie, "/ui/access/profiles/profile-1/grants?server=server-db")
	if grants.StatusCode != http.StatusSeeOther ||
		grants.Header.Get("Location") != "/ui/authorization/profiles/profile-1/servers?server=server-db" {
		t.Fatalf("旧授权表单地址应重定向并保留勾选，状态码=%d 跳转=%q",
			grants.StatusCode, grants.Header.Get("Location"))
	}
}

func TestHomeShowsMissingNoteTask(t *testing.T) {
	handler, _, _, cookie := newAuthorizationTestHandler(t)

	response := doGetWithCookie(t, handler, cookie, "/ui/")
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("主页状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	for _, hidden := range []string{"1 个资源缺备注", "1 个密码或密钥缺用途说明", `href="/ui/authorization/"`} {
		if strings.Contains(body, hidden) {
			t.Fatalf("单机三步未完成时，主页应隐藏待办 %q：\n%s", hidden, body)
		}
	}
}
