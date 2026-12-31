package webuisecrets

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/access"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/secretmanage"
	"ssh-manager-mcp/internal/servermanage"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/vault"
	"ssh-manager-mcp/internal/webui"
	"ssh-manager-mcp/internal/webuiaccess"
	"ssh-manager-mcp/internal/webuiservers"
)

func newIntegrationStore(t *testing.T) *store.Store {
	t.Helper()
	key, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "store.db"), key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func newIntegrationHandler(t *testing.T, st *store.Store) sessionHandler {
	t.Helper()
	handler, startup, err := webui.New(webui.Config{
		Role:          webui.RoleStandalone,
		Servers:       webuiservers.FromManager(servermanage.New(st)),
		ServerWriter:  webuiservers.WriterFromManager(servermanage.New(st)),
		Access:        webuiaccess.FromManager(access.New(st)),
		Secrets:       FromManager(secretmanage.New(st)),
		SecretsWriter: WriterFromManager(secretmanage.New(st)),
		Port:          18082,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, startup.URL("127.0.0.1:18082"), nil)
	req.Host = "127.0.0.1:18082"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("应签发会话 cookie，实际 %d", len(cookies))
	}
	return sessionHandler{handler: handler, cookie: *cookies[0], host: "127.0.0.1:18082"}
}

type sessionHandler struct {
	handler http.Handler
	cookie  http.Cookie
	host    string
}

func (s sessionHandler) do(method, target string, form url.Values) *http.Response {
	body := strings.NewReader("")
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, target, body)
	req.Host = s.host
	req.AddCookie(&s.cookie)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "http://"+s.host)
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec.Result()
}

func body(t *testing.T, resp *http.Response) string {
	t.Helper()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return string(data)
}

func mustServer(t *testing.T, st *store.Store, name string) string {
	t.Helper()
	credentialID, err := st.SetCredential(&models.Credential{
		Type: models.CredPassword, Secret: []byte("server-password"),
	})
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.AddServer(&models.Server{
		Name: name, Host: "192.0.2.10", Port: 22, User: "owner",
		AuthMethod: models.AuthPassword, CredentialID: credentialID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func csrfToken(t *testing.T, h sessionHandler) string {
	t.Helper()
	page := body(t, h.do(http.MethodGet, "/ui/secrets/", nil))
	start := strings.Index(page, `name="csrf-token" content="`)
	if start < 0 {
		t.Fatalf("页面缺少防跨站请求伪造令牌：\n%s", page)
	}
	start += len(`name="csrf-token" content="`)
	end := strings.Index(page[start:], `"`)
	if end < 0 {
		t.Fatalf("页面令牌格式不正确：\n%s", page)
	}
	return page[start : start+end]
}

func postMultipart(h sessionHandler, target string, fields map[string]string, fileField, fileName string, fileSize int) *http.Response {
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	for name, value := range fields {
		_ = writer.WriteField(name, value)
	}
	if fileField != "" {
		part, err := writer.CreateFormFile(fileField, fileName)
		if err != nil {
			panic(err)
		}
		_, _ = part.Write(bytes.Repeat([]byte("x"), fileSize))
	}
	_ = writer.Close()
	req := httptest.NewRequest(http.MethodPost, target, &buffer)
	req.Host = h.host
	req.RemoteAddr = "192.0.2.1:45678"
	req.AddCookie(&h.cookie)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Origin", "http://"+h.host)
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec.Result()
}

type authorityHandler struct {
	handler http.Handler
	cookie  *http.Cookie
}

func newAuthorityHandler(t *testing.T, st *store.Store, now *time.Time) authorityHandler {
	t.Helper()
	auth := vault.NewWebUIAuthStore(st)
	if _, err := auth.SetAdminPasswordWithAudit([]byte("correct-password"), webui.AuditEvent{
		Action: "admin.password_change", Status: "ok",
	}); err != nil {
		t.Fatal(err)
	}
	handler, _, err := webui.NewAuthority(webui.Config{
		Role: webui.RoleServer, Port: 18083,
		Servers:                webuiservers.FromManager(servermanage.New(st)),
		ServerWriter:           webuiservers.WriterFromManager(servermanage.New(st)),
		Access:                 webuiaccess.FromManager(access.New(st)),
		Secrets:                FromManager(secretmanage.New(st)),
		SecretsWriter:          WriterFromManager(secretmanage.New(st)),
		Auth:                   auth,
		AllowedHosts:           []string{"127.0.0.1"},
		CertificateFingerprint: "sha256:0123456789abcdef",
		Now:                    func() time.Time { return *now },
	})
	if err != nil {
		t.Fatal(err)
	}
	loginPage := authorityRawGet(handler, "/ui/login")
	loginBody := body(t, loginPage)
	csrf := hiddenValue(t, loginBody, "csrf_token")
	var cookies []*http.Cookie
	for _, cookie := range loginPage.Cookies() {
		cookies = append(cookies, cookie)
	}
	form := url.Values{"csrf_token": {csrf}, "password": {"correct-password"}}
	req := httptest.NewRequest(http.MethodPost, "/ui/login", strings.NewReader(form.Encode()))
	req.Host = "127.0.0.1:18083"
	req.RemoteAddr = "198.51.100.9:45678"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://127.0.0.1:18083")
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	loggedIn := rec.Result()
	_ = loggedIn.Body.Close()
	if loggedIn.StatusCode != http.StatusSeeOther {
		t.Fatalf("权威端登录失败，状态码=%d", loggedIn.StatusCode)
	}
	for _, cookie := range loggedIn.Cookies() {
		if cookie.Name == "__Host-sshmgr_ui" {
			return authorityHandler{handler: handler, cookie: cookie}
		}
	}
	t.Fatal("权威端登录响应缺少会话 cookie")
	return authorityHandler{}
}

func authorityRawGet(handler http.Handler, target string) *http.Response {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Host = "127.0.0.1:18083"
	req.RemoteAddr = "198.51.100.9:45678"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Result()
}

func (h authorityHandler) do(method, target string, form url.Values) *http.Response {
	reqBody := strings.NewReader("")
	if form != nil {
		reqBody = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, target, reqBody)
	req.Host = "127.0.0.1:18083"
	req.RemoteAddr = "198.51.100.9:45678"
	req.AddCookie(h.cookie)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://127.0.0.1:18083")
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec.Result()
}

func hiddenValue(t *testing.T, page, name string) string {
	t.Helper()
	values := hiddenValues(t, page, name)
	if len(values) == 0 {
		t.Fatalf("页面缺少 %q 隐藏值：\n%s", name, page)
	}
	return values[0]
}

func hiddenValues(t *testing.T, page, name string) []string {
	t.Helper()
	pattern := regexp.MustCompile(`<input type="hidden" name="` + regexp.QuoteMeta(name) + `" value="([^"]*)"`)
	matches := pattern.FindAllStringSubmatch(page, -1)
	values := make([]string, 0, len(matches))
	for _, match := range matches {
		values = append(values, match[1])
	}
	return values
}

func TestSecretsPageListsFiltersAndNeverShowsValue(t *testing.T) {
	st := newIntegrationStore(t)
	mustServer(t, st, "web-1")
	mustServer(t, st, "db-1")
	manager := secretmanage.New(st)
	if err := manager.AddSecret("DEPLOY_TOKEN", "部署网站", "DEPLOY_TOKEN_FILE", []byte("value-must-not-appear"), secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := manager.AllowSecrets([]string{"DEPLOY_TOKEN"}, []string{"web-1"}, secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	h := newIntegrationHandler(t, st)

	page := h.do(http.MethodGet, "/ui/secrets/", nil)
	pageBody := body(t, page)
	if page.StatusCode != http.StatusOK {
		t.Fatalf("密码与密钥列表状态码 = %d，页面：\n%s", page.StatusCode, pageBody)
	}
	for _, want := range []string{"密码与密钥", "DEPLOY_TOKEN", "部署网站", "DEPLOY_TOKEN_FILE", "web-1"} {
		if !strings.Contains(pageBody, want) {
			t.Fatalf("列表缺少 %q：\n%s", want, pageBody)
		}
	}
	if strings.Contains(pageBody, "value-must-not-appear") {
		t.Fatalf("列表不得显示密码或密钥内容：\n%s", pageBody)
	}

	filtered := h.do(http.MethodGet, "/ui/secrets/?query=数据库&server=web-1", nil)
	filteredBody := body(t, filtered)
	if filtered.StatusCode != http.StatusOK || strings.Contains(filteredBody, "DEPLOY_TOKEN") {
		t.Fatalf("搜索与服务器筛选应过滤列表，状态码=%d 页面：\n%s", filtered.StatusCode, filteredBody)
	}
	if !strings.Contains(pageBody, `href="/ui/authorization/secrets/`) {
		t.Fatalf("列表应提供密码与密钥详情链接：\n%s", pageBody)
	}
}

func TestSecretAddWritesValueWithoutEchoAndAuditsWebUISource(t *testing.T) {
	st := newIntegrationStore(t)
	mustServer(t, st, "web-1")
	h := newIntegrationHandler(t, st)
	morePage := body(t, h.do(http.MethodGet, "/ui/more/", nil))
	csrfStart := strings.Index(morePage, `name="csrf-token" content="`)
	if csrfStart < 0 {
		t.Fatalf("“更多”菜单缺少防跨站请求伪造令牌：%s", morePage)
	}
	csrfStart += len(`name="csrf-token" content="`)
	csrfEnd := strings.Index(morePage[csrfStart:], `"`)
	csrf := morePage[csrfStart : csrfStart+csrfEnd]

	form := h.do(http.MethodPost, "/ui/secrets/new", url.Values{
		"csrf_token": {csrf}, "name": {"API_TOKEN"},
		"note": {"网站部署"}, "environment_name": {"API_TOKEN_FILE"},
		"value": {"web-secret-value"},
	})
	formBody := body(t, form)
	if form.StatusCode != http.StatusSeeOther || !strings.HasPrefix(form.Header.Get("Location"), "/ui/authorization/secrets/") ||
		!strings.HasSuffix(form.Header.Get("Location"), "?saved=1") {
		t.Fatalf("新增应跳回详情页并带已保存标记，状态码=%d 跳转=%q 页面：\n%s", form.StatusCode, form.Header.Get("Location"), formBody)
	}
	list := h.do(http.MethodGet, "/ui/secrets/", nil)
	listBody := body(t, list)
	if strings.Contains(listBody, "web-secret-value") {
		t.Fatalf("新增后页面不得包含值：\n%s", listBody)
	}

	snapshot, err := st.ExportSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Secrets) != 1 || snapshot.Secrets[0].Value == nil || string(snapshot.Secrets[0].Value) != "web-secret-value" {
		t.Fatalf("vault 最终状态不正确：%+v", snapshot.Secrets)
	}
	rows, err := st.QueryAudit(store.AuditFilter{OwnerOnly: true, Actions: []string{"secret-add"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Source != store.AuditSourceWebUI || rows[0].SourceIP != "192.0.2.1" {
		t.Fatalf("新增审计来源不正确：%+v", rows)
	}
	if strings.Contains(rows[0].Command, "web-secret-value") {
		t.Fatalf("审计摘要包含值：%s", rows[0].Command)
	}

	invalid := h.do(http.MethodPost, "/ui/secrets/new", url.Values{
		"csrf_token": {csrf}, "name": {"SHORT_TOKEN"},
		"note": {"保留备注"}, "environment_name": {"SHORT_TOKEN_FILE"},
		"value": {"short"},
	})
	invalidBody := body(t, invalid)
	if invalid.StatusCode != http.StatusBadRequest {
		t.Fatalf("校验失败状态码 = %d，页面：\n%s", invalid.StatusCode, invalidBody)
	}
	for _, want := range []string{"至少", `value="SHORT_TOKEN"`, `>保留备注</textarea>`, `value="SHORT_TOKEN_FILE"`} {
		if !strings.Contains(invalidBody, want) {
			t.Fatalf("校验失败页面缺少 %q：\n%s", want, invalidBody)
		}
	}
	if strings.Contains(invalidBody, "short") {
		t.Fatalf("校验失败页面不得回显值：\n%s", invalidBody)
	}
	if !strings.Contains(invalidBody, `<input type="password"`) ||
		!strings.Contains(invalidBody, `autocomplete="new-password"`) {
		t.Fatalf("值输入应是关闭自动填充的隐藏输入框：\n%s", invalidBody)
	}

	denied := h.do(http.MethodPost, "/ui/secrets/new", url.Values{
		"name": {"NO_TOKEN"}, "value": {"another-secret-value"},
	})
	if denied.StatusCode != http.StatusForbidden {
		t.Fatalf("缺少防跨站请求伪造令牌应返回 403，实际 %d", denied.StatusCode)
	}
}

func TestSecretDetailSupportsEditValueAndDelete(t *testing.T) {
	st := newIntegrationStore(t)
	mustServer(t, st, "web-1")
	manager := secretmanage.New(st)
	if err := manager.AddSecret("OLD_TOKEN", "旧备注", "OLD_TOKEN_FILE", []byte("old-secret-value"), secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := manager.AllowSecrets([]string{"OLD_TOKEN"}, []string{"web-1"}, secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	views, err := manager.List(secretmanage.ListFilter{})
	if err != nil || len(views) != 1 {
		t.Fatalf("准备密码与密钥失败：%v %+v", err, views)
	}
	secretID := views[0].ID
	h := newIntegrationHandler(t, st)
	morePage := body(t, h.do(http.MethodGet, "/ui/more/", nil))
	csrfStart := strings.Index(morePage, `name="csrf-token" content="`)
	if csrfStart < 0 {
		t.Fatalf("“更多”菜单缺少防跨站请求伪造令牌：%s", morePage)
	}
	csrfStart += len(`name="csrf-token" content="`)
	csrfEnd := strings.Index(morePage[csrfStart:], `"`)
	csrf := morePage[csrfStart : csrfStart+csrfEnd]
	detailTarget := "/ui/secrets/" + secretID

	detail := h.do(http.MethodGet, detailTarget, nil)
	detailBody := body(t, detail)
	if detail.StatusCode != http.StatusOK {
		t.Fatalf("详情页状态码 = %d：\n%s", detail.StatusCode, detailBody)
	}
	for _, want := range []string{"OLD_TOKEN", "旧备注", "OLD_TOKEN_FILE", "web-1", "保存基本信息", "换值", "删除"} {
		if !strings.Contains(detailBody, want) {
			t.Fatalf("详情页缺少 %q：\n%s", want, detailBody)
		}
	}
	if strings.Contains(detailBody, "old-secret-value") {
		t.Fatalf("详情页不得显示值：\n%s", detailBody)
	}

	edited := h.do(http.MethodPost, detailTarget+"/edit", url.Values{
		"csrf_token": {csrf}, "note": {"新备注"}, "environment_name": {"NEW_TOKEN_FILE"},
	})
	editedBody := body(t, edited)
	if edited.StatusCode != http.StatusSeeOther || edited.Header.Get("Location") != detailTarget {
		t.Fatalf("修改元数据应跳回详情，状态码=%d 跳转=%q 页面：\n%s", edited.StatusCode, edited.Header.Get("Location"), editedBody)
	}

	valuePage := h.do(http.MethodGet, detailTarget+"/value", nil)
	valuePageBody := body(t, valuePage)
	if valuePage.StatusCode != http.StatusOK || strings.Contains(valuePageBody, "old-secret-value") {
		t.Fatalf("换值页不得显示旧值，状态码=%d：\n%s", valuePage.StatusCode, valuePageBody)
	}
	if !strings.Contains(valuePageBody, "自动换成名字") ||
		!strings.Contains(valuePageBody, `autocomplete="new-password"`) {
		t.Fatalf("换值页应说明遮蔽并关闭自动填充：\n%s", valuePageBody)
	}
	invalidValue := h.do(http.MethodPost, detailTarget+"/value", url.Values{
		"csrf_token": {csrf}, "value": {"short"},
	})
	invalidValueBody := body(t, invalidValue)
	if invalidValue.StatusCode != http.StatusBadRequest || strings.Contains(invalidValueBody, "short") ||
		!strings.Contains(invalidValueBody, `autocomplete="new-password"`) {
		t.Fatalf("换值校验失败应重新渲染空值框，状态码=%d：\n%s", invalidValue.StatusCode, invalidValueBody)
	}
	changed := h.do(http.MethodPost, detailTarget+"/value", url.Values{
		"csrf_token": {csrf}, "value": {"new-secret-value"},
	})
	changedBody := body(t, changed)
	if changed.StatusCode != http.StatusSeeOther || changed.Header.Get("Location") != detailTarget+"?changed=1" {
		t.Fatalf("换值应跳回详情并带提示，状态码=%d 跳转=%q 页面：\n%s", changed.StatusCode, changed.Header.Get("Location"), changedBody)
	}
	snapshot, err := st.ExportSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if string(snapshot.Secrets[0].Value) != "new-secret-value" || string(snapshot.Secrets[0].PreviousValue) != "old-secret-value" {
		t.Fatalf("换值后的 vault 状态不正确：%+v", snapshot.Secrets[0])
	}

	deletePage := h.do(http.MethodGet, detailTarget+"/delete", nil)
	deletePageBody := body(t, deletePage)
	if deletePage.StatusCode != http.StatusOK {
		t.Fatalf("删除确认页状态码 = %d：\n%s", deletePage.StatusCode, deletePageBody)
	}
	for _, want := range []string{"OLD_TOKEN", "NEW_TOKEN_FILE", "web-1", "确认删除"} {
		if !strings.Contains(deletePageBody, want) {
			t.Fatalf("删除确认页缺少 %q：\n%s", want, deletePageBody)
		}
	}
	deleted := h.do(http.MethodPost, detailTarget+"/delete", url.Values{
		"csrf_token": {csrf},
	})
	deletedBody := body(t, deleted)
	if deleted.StatusCode != http.StatusSeeOther || deleted.Header.Get("Location") != "/ui/secrets/" {
		t.Fatalf("删除应跳回列表，状态码=%d 跳转=%q 页面：\n%s", deleted.StatusCode, deleted.Header.Get("Location"), deletedBody)
	}
	views, err = manager.List(secretmanage.ListFilter{})
	if err != nil || len(views) != 0 {
		t.Fatalf("删除后的 vault 状态不正确：%v %+v", err, views)
	}
}

// TestSecretDetailShowsDeliveryRecords 覆盖密码与密钥详情页的写入记录区：展示
// 引用记录与详情字段，说明可能缺漏，并保持密码或密钥内容不出现在页面里。
func TestSecretDetailShowsDeliveryRecords(t *testing.T) {
	st := newIntegrationStore(t)
	serverID := mustServer(t, st, "web-1")
	manager := secretmanage.New(st)
	if err := manager.AddSecret("API_TOKEN", "接口令牌", "", []byte("web-secret-value"), secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddSecret("RETIRED_TOKEN", "已下线", "", []byte("retired-secret-value"), secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AllowSecrets([]string{"API_TOKEN", "RETIRED_TOKEN"}, []string{"web-1"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	profileID, err := st.AddProfile("agents")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantServers(profileID, []string{serverID}); err != nil {
		t.Fatal(err)
	}
	fileHash := strings.Repeat("4", 60) + "dead"
	if _, err := st.RecordSecretDelivery(store.SecretDeliveryRecordInput{
		ServerID: serverID, Path: "/etc/app/config.yml",
		Template:   []byte("token: {{sshmgr-secret:API_TOKEN}}\nold: {{sshmgr-secret:RETIRED_TOKEN}}\n"),
		FileSHA256: fileHash, WrittenAt: time.Unix(1760000800, 0),
		Secrets: []store.SecretDeliverySecret{
			{Name: "API_TOKEN", ValueVersion: 2},
			{Name: "RETIRED_TOKEN", ValueVersion: 1},
		},
		InitiatingDeviceName:   "office-laptop",
		InitiatingInstanceName: "agent-a",
		AuthorizationProfileID: profileID,
	}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := manager.DeleteSecret("RETIRED_TOKEN", secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddSecret("EMPTY_TOKEN", "没有记录", "", []byte("empty-secret-value"), secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	rows, err := manager.List(secretmanage.ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]string, len(rows))
	for _, row := range rows {
		ids[row.Name] = row.ID
	}
	h := newIntegrationHandler(t, st)

	detail := body(t, h.do(http.MethodGet, "/ui/secrets/"+ids["API_TOKEN"], nil))
	for _, want := range []string{
		"写到过哪些文件", "AI 把它写进过哪些文件。换新内容后，照着这里更新那些文件。少数情况下可能漏记。",
		"web-1", "/etc/app/config.yml", "office-laptop / agent-a",
		"模板原文", "token: {{sshmgr-secret:API_TOKEN}}", "文件 SHA-256 哈希", fileHash,
		"API_TOKEN · 内容版本 2", "RETIRED_TOKEN（已删除） · 内容版本 1",
	} {
		if !strings.Contains(detail, want) {
			t.Fatalf("密码与密钥详情页缺少 %q：\n%s", want, detail)
		}
	}
	for _, value := range []string{"web-secret-value", "retired-secret-value", "empty-secret-value"} {
		if strings.Contains(detail, value) {
			t.Fatalf("密码与密钥详情页不得出现密码或密钥内容 %q：\n%s", value, detail)
		}
	}
	if strings.Contains(detail, " style=") || regexp.MustCompile(`<script\s*>`).MatchString(detail) {
		t.Fatalf("密码与密钥详情页不得新增内联样式或内联脚本：\n%s", detail)
	}

	emptyDetail := body(t, h.do(http.MethodGet, "/ui/secrets/"+ids["EMPTY_TOKEN"], nil))
	if !strings.Contains(emptyDetail, "没有写到文件的记录。") {
		t.Fatalf("无记录密码与密钥应有明确空状态：\n%s", emptyDetail)
	}

	deletePage := body(t, h.do(http.MethodGet, "/ui/secrets/"+ids["API_TOKEN"]+"/delete", nil))
	for _, want := range []string{
		"写到过哪些文件（引用这个密码或密钥的写入记录）", "web-1", "/etc/app/config.yml",
		"删除后记录保留并标注已删除",
	} {
		if !strings.Contains(deletePage, want) {
			t.Fatalf("删除确认页缺少 %q：\n%s", want, deletePage)
		}
	}
	emptyDeletePage := body(t, h.do(http.MethodGet, "/ui/secrets/"+ids["EMPTY_TOKEN"]+"/delete", nil))
	if !strings.Contains(emptyDeletePage, "没有写到文件的记录。") {
		t.Fatalf("删除确认页应有写入记录空状态：\n%s", emptyDeletePage)
	}
	for _, page := range []string{deletePage, emptyDeletePage} {
		for _, value := range []string{
			"web-secret-value", "retired-secret-value", "empty-secret-value",
			"token: {{sshmgr-secret:API_TOKEN}}", "file SHA-256",
		} {
			if strings.Contains(page, value) {
				t.Fatalf("删除确认页不得展示模板或密码或密钥内容 %q：\n%s", value, page)
			}
		}
		if strings.Contains(page, " style=") || regexp.MustCompile(`<script\s*>`).MatchString(page) {
			t.Fatalf("删除确认页不得新增内联样式或内联脚本：\n%s", page)
		}
	}
}

func TestSecretUploadOverLimitIsRejectedBeforeReadingValue(t *testing.T) {
	st := newIntegrationStore(t)
	mustServer(t, st, "web-1")
	h := newIntegrationHandler(t, st)

	resp := postMultipart(h, "/ui/secrets/new", map[string]string{
		"csrf_token": csrfToken(t, h), "name": "BIG_TOKEN", "note": " oversized",
	}, "value_file", "value.bin", 64*1024+1)
	respBody := body(t, resp)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("上传超过 64 KiB 应提前返回 413，实际 %d：\n%s", resp.StatusCode, respBody)
	}
	if strings.Contains(respBody, "xxxx") {
		t.Fatalf("超限错误页不得包含上传值：\n%s", respBody)
	}
	rows, err := st.QueryAudit(store.AuditFilter{OwnerOnly: true, Actions: []string{"secret-add"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("超限上传不应写审计：%+v", rows)
	}
}

func TestAuthoritySecretWritesRequireReverifyAndPreserveSubmittedState(t *testing.T) {
	st := newIntegrationStore(t)
	serverID := mustServer(t, st, "web-1")
	manager := secretmanage.New(st)
	if err := manager.AddSecret("AUTH_TOKEN", "权威端备注", "AUTH_TOKEN_FILE", []byte("authority-secret-value"), secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	views, err := manager.List(secretmanage.ListFilter{})
	if err != nil || len(views) != 1 {
		t.Fatalf("准备密码与密钥失败：%v %+v", err, views)
	}
	secretID := views[0].ID
	now := time.Now()
	h := newAuthorityHandler(t, st, &now)
	now = now.Add(6 * time.Minute)
	morePage := body(t, h.do(http.MethodGet, "/ui/more/", nil))
	csrfStart := strings.Index(morePage, `name="csrf-token" content="`)
	if csrfStart < 0 {
		t.Fatalf("“更多”菜单缺少防跨站请求伪造令牌：%s", morePage)
	}
	csrfStart += len(`name="csrf-token" content="`)
	csrfEnd := strings.Index(morePage[csrfStart:], `"`)
	csrf := morePage[csrfStart : csrfStart+csrfEnd]

	addResume := "/ui/secrets/new?environment_name=AUTH_TOKEN_FILE&name=NEW_TOKEN&note=%E6%9D%83%E5%A8%81%E7%AB%AF&resume=1"
	addRejected := h.do(http.MethodPost, "/ui/secrets/new", url.Values{
		"csrf_token": {csrf}, "name": {"NEW_TOKEN"}, "note": {"权威端"},
		"environment_name": {"AUTH_TOKEN_FILE"}, "value": {"authority-new-secret"},
	})
	if addRejected.StatusCode != http.StatusSeeOther || addRejected.Header.Get("Location") != "/ui/reverify?next="+url.QueryEscape(addResume) {
		t.Fatalf("新增应先重新验证，状态码=%d 跳转=%q", addRejected.StatusCode, addRejected.Header.Get("Location"))
	}
	valueRejected := h.do(http.MethodPost, "/ui/secrets/"+secretID+"/value", url.Values{
		"csrf_token": {csrf}, "value": {"authority-replaced-secret"},
	})
	if valueRejected.StatusCode != http.StatusSeeOther || valueRejected.Header.Get("Location") != "/ui/reverify?next="+url.QueryEscape("/ui/secrets/"+secretID+"/value?resume=1") {
		t.Fatalf("换值应先重新验证，状态码=%d 跳转=%q", valueRejected.StatusCode, valueRejected.Header.Get("Location"))
	}
	deleteRejected := h.do(http.MethodPost, "/ui/secrets/"+secretID+"/delete", url.Values{
		"csrf_token": {csrf},
	})
	if deleteRejected.StatusCode != http.StatusSeeOther || deleteRejected.Header.Get("Location") != "/ui/reverify?next="+url.QueryEscape("/ui/secrets/"+secretID+"/delete?resume=1") {
		t.Fatalf("删除应先重新验证，状态码=%d 跳转=%q", deleteRejected.StatusCode, deleteRejected.Header.Get("Location"))
	}

	preview := h.do(http.MethodPost, "/ui/secrets/authorization/preview", url.Values{
		"csrf_token": {csrf}, "return_to": {"/ui/secrets/matrix"},
		"secret_id": {secretID}, "server_id": {serverID},
		"cell__" + secretID + "__" + serverID: {"1"},
	})
	previewBody := body(t, preview)
	summary := hiddenValue(t, previewBody, "summary")
	confirmRejected := h.do(http.MethodPost, "/ui/secrets/authorization/confirm", url.Values{
		"csrf_token": {csrf}, "summary": {summary}, "return_to": {"/ui/secrets/matrix"},
		"target": {secretID + " " + serverID + " 1"},
	})
	confirmNext := "/ui/secrets/authorization/preview?return_to=%2Fui%2Fsecrets%2Fmatrix&target=" + url.QueryEscape(secretID+" "+serverID+" 1")
	if confirmRejected.StatusCode != http.StatusSeeOther || confirmRejected.Header.Get("Location") != "/ui/reverify?next="+url.QueryEscape(confirmNext) {
		t.Fatalf("确认授权应先重新验证，状态码=%d 跳转=%q", confirmRejected.StatusCode, confirmRejected.Header.Get("Location"))
	}
	rows, err := st.QueryAudit(store.AuditFilter{OwnerOnly: true, Source: store.AuditSourceWebUI, Actions: []string{"secret-add", "secret-set", "secret-rm", "secret-allow-change"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("未重新验证前不应写密码与密钥审计：%+v", rows)
	}

	reverifyPage := h.do(http.MethodGet, "/ui/reverify?next="+url.QueryEscape(confirmNext), nil)
	reverifyCSRF := hiddenValue(t, body(t, reverifyPage), "csrf_token")
	reverified := h.do(http.MethodPost, "/ui/reverify", url.Values{
		"csrf_token": {reverifyCSRF}, "password": {"correct-password"}, "next": {confirmNext},
	})
	if reverified.StatusCode != http.StatusSeeOther || reverified.Header.Get("Location") != confirmNext {
		t.Fatalf("重新验证后应回到授权预览，状态码=%d 跳转=%q", reverified.StatusCode, reverified.Header.Get("Location"))
	}
	resumedPreview := body(t, h.do(http.MethodGet, confirmNext, nil))
	if hiddenValue(t, resumedPreview, "summary") != summary ||
		len(hiddenValues(t, resumedPreview, "target")) != 1 ||
		hiddenValues(t, resumedPreview, "target")[0] != secretID+" "+serverID+" 1" {
		t.Fatalf("重新验证后的预览应保留目标授权集合：\n%s", resumedPreview)
	}
	confirmed := h.do(http.MethodPost, "/ui/secrets/authorization/confirm", url.Values{
		"csrf_token": {csrf}, "summary": {summary}, "return_to": {"/ui/secrets/matrix"},
		"target": {secretID + " " + serverID + " 1"},
	})
	confirmedBody := body(t, confirmed)
	if confirmed.StatusCode != http.StatusOK || !strings.Contains(confirmedBody, "已保存授权变更") {
		t.Fatalf("重新验证后应能确认授权，状态码=%d：\n%s", confirmed.StatusCode, confirmedBody)
	}

	addPage := body(t, h.do(http.MethodGet, addResume, nil))
	for _, want := range []string{`value="NEW_TOKEN"`, `>权威端</textarea>`, `value="AUTH_TOKEN_FILE"`} {
		if !strings.Contains(addPage, want) {
			t.Fatalf("新增回跳页应保留元数据 %q：\n%s", want, addPage)
		}
	}
	added := h.do(http.MethodPost, "/ui/secrets/new", url.Values{
		"csrf_token": {csrf}, "name": {"NEW_TOKEN"}, "note": {"权威端"},
		"environment_name": {"AUTH_TOKEN_FILE2"}, "value": {"authority-new-secret"},
	})
	addedBody := body(t, added)
	if added.StatusCode != http.StatusSeeOther {
		t.Fatalf("重新验证后应能新增密码与密钥，状态码=%d：\n%s", added.StatusCode, addedBody)
	}
	rows, err = st.QueryAudit(store.AuditFilter{OwnerOnly: true, Source: store.AuditSourceWebUI, Actions: []string{"secret-add", "secret-allow-change"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("权威端写入审计数量不正确：%+v", rows)
	}
	for _, row := range rows {
		if row.Source != store.AuditSourceWebUI || row.SourceIP != "198.51.100.9" || strings.Contains(row.Command, "authority-new-secret") {
			t.Fatalf("权威端审计来源不正确：%+v", row)
		}
	}
}

func TestAuthoritySecretMetadataEditRequiresReverifyAndPreservesSubmittedState(t *testing.T) {
	st := newIntegrationStore(t)
	manager := secretmanage.New(st)
	if err := manager.AddSecret("AUTH_TOKEN", "权威端备注", "AUTH_TOKEN_FILE", []byte("authority-secret-value"), secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	views, err := manager.List(secretmanage.ListFilter{})
	if err != nil || len(views) != 1 {
		t.Fatalf("准备密码与密钥失败：%v %+v", err, views)
	}
	secretID := views[0].ID
	now := time.Now()
	h := newAuthorityHandler(t, st, &now)
	now = now.Add(6 * time.Minute)
	morePage := body(t, h.do(http.MethodGet, "/ui/more/", nil))
	csrfStart := strings.Index(morePage, `name="csrf-token" content="`)
	if csrfStart < 0 {
		t.Fatalf("“更多”菜单缺少防跨站请求伪造令牌：%s", morePage)
	}
	csrfStart += len(`name="csrf-token" content="`)
	csrfEnd := strings.Index(morePage[csrfStart:], `"`)
	csrf := morePage[csrfStart : csrfStart+csrfEnd]

	resume := "/ui/secrets/" + secretID + "?environment_name=AUTH_TOKEN_ENV&note=" +
		url.QueryEscape("权威端新备注") + "&resume=1"
	rejected := h.do(http.MethodPost, "/ui/secrets/"+secretID+"/edit", url.Values{
		"csrf_token": {csrf}, "note": {"权威端新备注"}, "environment_name": {"AUTH_TOKEN_ENV"},
	})
	if rejected.StatusCode != http.StatusSeeOther || rejected.Header.Get("Location") != "/ui/reverify?next="+url.QueryEscape(resume) {
		t.Fatalf("修改元数据应先重新验证，状态码=%d 跳转=%q", rejected.StatusCode, rejected.Header.Get("Location"))
	}
	afterRejected, err := manager.List(secretmanage.ListFilter{})
	if err != nil || len(afterRejected) != 1 ||
		afterRejected[0].Note != "权威端备注" || afterRejected[0].EnvironmentName != "AUTH_TOKEN_FILE" {
		t.Fatalf("未重新验证前不得修改元数据：%v %+v", err, afterRejected)
	}
	rows, err := webUISecretAuditRows(st, "secret-edit", "secret-env")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("未重新验证前不应写密码与密钥元数据审计：%+v", rows)
	}

	reverifyPage := h.do(http.MethodGet, "/ui/reverify?next="+url.QueryEscape(resume), nil)
	reverifyCSRF := hiddenValue(t, body(t, reverifyPage), "csrf_token")
	reverified := h.do(http.MethodPost, "/ui/reverify", url.Values{
		"csrf_token": {reverifyCSRF}, "password": {"correct-password"}, "next": {resume},
	})
	if reverified.StatusCode != http.StatusSeeOther || reverified.Header.Get("Location") != resume {
		t.Fatalf("重新验证后应回到密码与密钥详情页，状态码=%d 跳转=%q",
			reverified.StatusCode, reverified.Header.Get("Location"))
	}
	resumedPage := body(t, h.do(http.MethodGet, resume, nil))
	for _, want := range []string{`value="权威端新备注"`, `value="AUTH_TOKEN_ENV"`} {
		if !strings.Contains(resumedPage, want) {
			t.Fatalf("重新验证后的详情页应保留元数据提交值 %q：\n%s", want, resumedPage)
		}
	}

	edited := h.do(http.MethodPost, "/ui/secrets/"+secretID+"/edit", url.Values{
		"csrf_token": {csrf}, "note": {"权威端新备注"}, "environment_name": {"AUTH_TOKEN_ENV"},
	})
	if edited.StatusCode != http.StatusSeeOther || edited.Header.Get("Location") != "/ui/secrets/"+secretID {
		t.Fatalf("重新验证后应能修改元数据，状态码=%d 跳转=%q",
			edited.StatusCode, edited.Header.Get("Location"))
	}
	afterEdited, err := manager.List(secretmanage.ListFilter{})
	if err != nil || len(afterEdited) != 1 ||
		afterEdited[0].Note != "权威端新备注" || afterEdited[0].EnvironmentName != "AUTH_TOKEN_ENV" {
		t.Fatalf("重新验证后的元数据修改结果不正确：%v %+v", err, afterEdited)
	}
	rows, err = webUISecretAuditRows(st, "secret-edit", "secret-env")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("重新验证后的元数据修改应写审计：%+v", rows)
	}
}

func TestClientSecretsPageIsReadOnlyFromSnapshotAndWriteRoutesAreAbsent(t *testing.T) {
	st := newIntegrationStore(t)
	serverID := mustServer(t, st, "web-1")
	manager := secretmanage.New(st)
	if err := manager.AddSecret("CLIENT_TOKEN", "客户端备注", "CLIENT_TOKEN_FILE", []byte("client-secret-value"), secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := manager.AllowSecrets([]string{"CLIENT_TOKEN"}, []string{"web-1"}, secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	snapshot, err := st.ExportSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	handler, startup, err := webui.New(webui.Config{
		Role: webui.RoleClient,
		Servers: clientServerSource{
			rows: []webui.ServerRow{{ID: serverID, Name: "web-1"}},
		},
		Secrets: SnapshotSource(func(string) (*store.Snapshot, error) {
			return snapshot, nil
		}),
		Port: 18084,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, startup.URL("127.0.0.1:18084"), nil)
	req.Host = "127.0.0.1:18084"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("应签发客户端会话 cookie，实际 %d", len(cookies))
	}
	h := sessionHandler{handler: handler, cookie: *cookies[0], host: "127.0.0.1:18084"}
	page := body(t, h.do(http.MethodGet, "/ui/secrets/", nil))
	for _, want := range []string{"CLIENT_TOKEN", "客户端备注", "CLIENT_TOKEN_FILE", "web-1", "只显示本电脑可用的部分，修改请到中心机。"} {
		if !strings.Contains(page, want) {
			t.Fatalf("客户端密码与密钥页缺少 %q：\n%s", want, page)
		}
	}
	if strings.Contains(page, "client-secret-value") || strings.Contains(page, "创建时间") || strings.Contains(page, "值最后更改") ||
		strings.Contains(page, "新增密码与密钥") || strings.Contains(page, "授权矩阵") {
		t.Fatalf("客户端页不得显示值、时间或写入口：\n%s", page)
	}
	morePage := body(t, h.do(http.MethodGet, "/ui/more/", nil))
	csrfStart := strings.Index(morePage, `name="csrf-token" content="`)
	if csrfStart < 0 {
		t.Fatalf("“更多”菜单缺少防跨站请求伪造令牌：%s", morePage)
	}
	csrfStart += len(`name="csrf-token" content="`)
	csrfEnd := strings.Index(morePage[csrfStart:], `"`)
	csrf := morePage[csrfStart : csrfStart+csrfEnd]
	writeTargets := []string{
		"/ui/secrets/new", "/ui/secrets/matrix",
		"/ui/secrets/authorization/preview", "/ui/secrets/authorization/confirm",
		"/ui/secrets/" + snapshot.Secrets[0].ID,
	}
	for _, target := range writeTargets {
		resp := h.do(http.MethodPost, target, url.Values{"csrf_token": {csrf}})
		respBody := body(t, resp)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("客户端写路由 %s 不应存在，状态码=%d：\n%s", target, resp.StatusCode, respBody)
		}
	}
}

type clientServerSource struct {
	rows []webui.ServerRow
}

func (s clientServerSource) Servers(string) ([]webui.ServerRow, error) {
	return s.rows, nil
}

func (s clientServerSource) ServerList(string, bool) ([]webui.ServerListEntry, error) {
	return nil, nil
}

func (s clientServerSource) ServerDetail(string, string) (*webui.ServerDetailView, error) {
	return nil, nil
}

func TestSecretAuthorizationMatrixPreviewsConfirmsAndDetectsConflict(t *testing.T) {
	st := newIntegrationStore(t)
	webID := mustServer(t, st, "web-1")
	dbID := mustServer(t, st, "db-1")
	manager := secretmanage.New(st)
	if err := manager.AddSecret("WEB_TOKEN", "网站", "", []byte("web-secret-value"), secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddSecret("DB_TOKEN", "数据库", "", []byte("db-secret-value"), secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := manager.AllowSecrets([]string{"WEB_TOKEN"}, []string{"web-1"}, secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	views, err := manager.List(secretmanage.ListFilter{})
	if err != nil || len(views) != 2 {
		t.Fatalf("准备密码与密钥失败：%v %+v", err, views)
	}
	secretIDs := map[string]string{}
	for _, view := range views {
		secretIDs[view.Name] = view.ID
	}
	h := newIntegrationHandler(t, st)

	matrix := h.do(http.MethodGet, "/ui/secrets/matrix", nil)
	matrixBody := body(t, matrix)
	if matrix.StatusCode != http.StatusOK {
		t.Fatalf("授权矩阵状态码 = %d：\n%s", matrix.StatusCode, matrixBody)
	}
	for _, want := range []string{"WEB_TOKEN", "DB_TOKEN", "web-1", "db-1", "看看改了什么", "secrets-matrix."} {
		if !strings.Contains(matrixBody, want) {
			t.Fatalf("授权矩阵缺少 %q：\n%s", want, matrixBody)
		}
	}
	if !regexp.MustCompile(`name="cell__` + regexp.QuoteMeta(secretIDs["WEB_TOKEN"]) + `__` + regexp.QuoteMeta(webID) + `" value="1" checked`).MatchString(matrixBody) {
		t.Fatalf("授权矩阵应显示当前授权：\n%s", matrixBody)
	}

	previewForm := url.Values{
		"csrf_token": {csrfToken(t, h)},
		"secret_id":  {secretIDs["WEB_TOKEN"], secretIDs["DB_TOKEN"]},
		"server_id":  {webID, dbID},
	}
	previewForm.Set("cell__"+secretIDs["WEB_TOKEN"]+"__"+webID, "1")
	previewForm.Set("cell__"+secretIDs["WEB_TOKEN"]+"__"+dbID, "1")
	previewForm.Set("cell__"+secretIDs["DB_TOKEN"]+"__"+webID, "1")
	preview := h.do(http.MethodPost, "/ui/secrets/authorization/preview", previewForm)
	previewBody := body(t, preview)
	if preview.StatusCode != http.StatusOK {
		t.Fatalf("授权预览状态码 = %d：\n%s", preview.StatusCode, previewBody)
	}
	for _, want := range []string{"新增 2", "移除 0", "WEB_TOKEN", "db-1", "DB_TOKEN", "web-1", `name="summary"`} {
		if !strings.Contains(previewBody, want) {
			t.Fatalf("授权预览缺少 %q：\n%s", want, previewBody)
		}
	}
	summary := hiddenValue(t, previewBody, "summary")
	targets := hiddenValues(t, previewBody, "target")
	if len(targets) != 4 || strings.Contains(previewBody, "web-secret-value") || strings.Contains(previewBody, "db-secret-value") {
		t.Fatalf("授权预览目标或值泄露处理不正确：%v\n%s", targets, previewBody)
	}

	if err := manager.AllowSecrets([]string{"WEB_TOKEN"}, []string{"db-1"}, secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	confirmForm := url.Values{"csrf_token": {csrfToken(t, h)}, "summary": {summary}, "return_to": {"/ui/secrets/matrix"}}
	for _, target := range targets {
		confirmForm.Add("target", target)
	}
	conflict := h.do(http.MethodPost, "/ui/secrets/authorization/confirm", confirmForm)
	conflictBody := body(t, conflict)
	if conflict.StatusCode != http.StatusConflict || !strings.Contains(conflictBody, "授权状态已被其他入口修改") ||
		!strings.Contains(conflictBody, "DB_TOKEN") || !strings.Contains(conflictBody, "web-1") {
		t.Fatalf("并发修改应返回 409 并显示最新预览，状态码=%d：\n%s", conflict.StatusCode, conflictBody)
	}
	latestSummary := hiddenValue(t, conflictBody, "summary")
	confirmForm.Set("summary", latestSummary)
	confirmed := h.do(http.MethodPost, "/ui/secrets/authorization/confirm", confirmForm)
	confirmedBody := body(t, confirmed)
	if confirmed.StatusCode != http.StatusOK || !strings.Contains(confirmedBody, "已保存授权变更") {
		t.Fatalf("最新摘要确认应显示结果，状态码=%d：\n%s", confirmed.StatusCode, confirmedBody)
	}

	views, err = manager.List(secretmanage.ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range views {
		if view.Name == "WEB_TOKEN" && strings.Join(view.AllowedServers, ",") != "db-1,web-1" {
			t.Fatalf("WEB_TOKEN 最终授权不正确：%+v", view)
		}
		if view.Name == "DB_TOKEN" && strings.Join(view.AllowedServers, ",") != "web-1" {
			t.Fatalf("DB_TOKEN 最终授权不正确：%+v", view)
		}
	}
}

func TestSecretAuthorizationScopeCoversOnlyVisibleMatrixAndDetailCells(t *testing.T) {
	st := newIntegrationStore(t)
	webID := mustServer(t, st, "web-1")
	dbID := mustServer(t, st, "db-1")
	manager := secretmanage.New(st)
	if err := manager.AddSecret("API_TOKEN", "测试备注", "", []byte("api-secret-value"), secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	views, err := manager.List(secretmanage.ListFilter{})
	if err != nil || len(views) != 1 {
		t.Fatalf("准备密码与密钥失败：%v %+v", err, views)
	}
	secretID := views[0].ID
	h := newIntegrationHandler(t, st)

	filtered := h.do(http.MethodGet, "/ui/secrets/matrix?server=db-1", nil)
	filteredBody := body(t, filtered)
	if filtered.StatusCode != http.StatusOK {
		t.Fatalf("筛选后的矩阵状态码 = %d：\n%s", filtered.StatusCode, filteredBody)
	}
	if strings.Contains(filteredBody, `name="server_id" value="`+webID+`"`) ||
		!strings.Contains(filteredBody, `name="server_id" value="`+dbID+`"`) {
		t.Fatalf("矩阵筛选后只应提交可见服务器列：\n%s", filteredBody)
	}

	detail := h.do(http.MethodGet, "/ui/secrets/"+secretID, nil)
	detailBody := body(t, detail)
	if !strings.Contains(detailBody, "一次调整多个") {
		t.Fatalf("详情页应有一次调整多个入口：\n%s", detailBody)
	}
	selection := h.do(http.MethodGet, "/ui/authorization/secrets/"+secretID+"/servers", nil)
	selectionBody := body(t, selection)
	if !strings.Contains(selectionBody, `name="server" value="`+dbID+`"`) {
		t.Fatalf("勾选页应列出服务器：\n%s", selectionBody)
	}
	preview := h.do(http.MethodPost, "/ui/secrets/authorization/preview", url.Values{
		"csrf_token": {csrfToken(t, h)}, "return_to": {"/ui/secrets/" + secretID},
		"secret_id": {secretID}, "server_id": {webID, dbID},
		"cell__" + secretID + "__" + webID: {"1"}, "cell__" + secretID + "__" + dbID: {"1"},
	})
	previewBody := body(t, preview)
	if preview.StatusCode != http.StatusOK || !strings.Contains(previewBody, "新增 2") {
		t.Fatalf("单个密码与密钥勾选清单应能预览授权，状态码=%d：\n%s", preview.StatusCode, previewBody)
	}
}

// TestSecretUploadExactlyAtLimitSucceedsOnNewAndValuePages 覆盖审查第 1 项：
// 恰好 64 KiB 的合法文件应能通过新增页与换值页保存，多部分表单本身的字段
// 与文件名开销不能挤占值的上限；超过 1 个字节仍在读取值之前拒绝。
func TestSecretUploadExactlyAtLimitSucceedsOnNewAndValuePages(t *testing.T) {
	st := newIntegrationStore(t)
	h := newIntegrationHandler(t, st)
	tempWatch := t.TempDir()
	t.Setenv("TMPDIR", tempWatch)
	longFileName := "very-long-machine-generated-value-file-name.bin"

	added := postMultipart(h, "/ui/secrets/new", map[string]string{
		"csrf_token": csrfToken(t, h), "name": "LIMIT_TOKEN", "note": "恰好上限",
		"environment_name": "LIMIT_TOKEN_FILE", "value": "",
	}, "value_file", longFileName, 64*1024)
	addedBody := body(t, added)
	if added.StatusCode != http.StatusSeeOther || !strings.HasPrefix(added.Header.Get("Location"), "/ui/authorization/secrets/") ||
		!strings.HasSuffix(added.Header.Get("Location"), "?saved=1") {
		t.Fatalf("新增页上传恰好 64 KiB 应成功，状态码=%d 跳转=%q 页面：\n%s", added.StatusCode, added.Header.Get("Location"), addedBody)
	}
	manager := secretmanage.New(st)
	views, err := manager.List(secretmanage.ListFilter{})
	if err != nil || len(views) != 1 {
		t.Fatalf("读取新增后的密码与密钥失败：%v %+v", err, views)
	}
	secretID := views[0].ID
	snapshot, err := st.ExportSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Secrets) != 1 || len(snapshot.Secrets[0].Value) != 64*1024 {
		t.Fatalf("新增后应保存完整 64 KiB 值，实际长度=%d", len(snapshot.Secrets[0].Value))
	}

	replaced := postMultipart(h, "/ui/secrets/"+secretID+"/value", map[string]string{
		"csrf_token": csrfToken(t, h), "value": "",
	}, "value_file", longFileName, 64*1024)
	replacedBody := body(t, replaced)
	if replaced.StatusCode != http.StatusSeeOther || replaced.Header.Get("Location") != "/ui/secrets/"+secretID+"?changed=1" {
		t.Fatalf("换值页上传恰好 64 KiB 应成功，状态码=%d 跳转=%q 页面：\n%s", replaced.StatusCode, replaced.Header.Get("Location"), replacedBody)
	}
	snapshot, err = st.ExportSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Secrets[0].Value) != 64*1024 || len(snapshot.Secrets[0].PreviousValue) != 64*1024 {
		t.Fatalf("换值后应保存完整 64 KiB 值，实际长度=%d/%d",
			len(snapshot.Secrets[0].Value), len(snapshot.Secrets[0].PreviousValue))
	}

	overLimit := postMultipart(h, "/ui/secrets/"+secretID+"/value", map[string]string{
		"csrf_token": csrfToken(t, h), "value": "",
	}, "value_file", longFileName, 64*1024+1)
	overLimitBody := body(t, overLimit)
	if overLimit.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("换值页上传超过 64 KiB 应返回 413，实际 %d：\n%s", overLimit.StatusCode, overLimitBody)
	}
	leftovers, err := os.ReadDir(tempWatch)
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("上传解析不得把密码或密钥内容写进磁盘临时文件：%v", leftovers)
	}
}

// TestSecretAuthorizationConfirmDeletedSecretReturnsConflictWithLatestPreview
// 覆盖审查第 2 项：预览之后相关密码与密钥被删除，确认页面应返回 409 并展示按
// 剩余格子重新计算的最新预览，而不是 500。
func TestSecretAuthorizationConfirmDeletedSecretReturnsConflictWithLatestPreview(t *testing.T) {
	st := newIntegrationStore(t)
	webID := mustServer(t, st, "web-1")
	dbID := mustServer(t, st, "db-1")
	manager := secretmanage.New(st)
	for _, name := range []string{"WEB_TOKEN", "DB_TOKEN"} {
		if err := manager.AddSecret(name, "测试备注", "", []byte(name+"-secret-value"), secretmanage.CLISource()); err != nil {
			t.Fatal(err)
		}
	}
	views, err := manager.List(secretmanage.ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	secretIDs := make(map[string]string, len(views))
	for _, view := range views {
		secretIDs[view.Name] = view.ID
	}
	h := newIntegrationHandler(t, st)
	previewForm := url.Values{
		"csrf_token": {csrfToken(t, h)},
		"secret_id":  {secretIDs["WEB_TOKEN"], secretIDs["DB_TOKEN"]},
		"server_id":  {webID, dbID},
	}
	previewForm.Set("cell__"+secretIDs["WEB_TOKEN"]+"__"+webID, "1")
	previewForm.Set("cell__"+secretIDs["DB_TOKEN"]+"__"+dbID, "1")
	preview := h.do(http.MethodPost, "/ui/secrets/authorization/preview", previewForm)
	previewBody := body(t, preview)
	if preview.StatusCode != http.StatusOK {
		t.Fatalf("授权预览状态码 = %d：\n%s", preview.StatusCode, previewBody)
	}
	summary := hiddenValue(t, previewBody, "summary")
	targets := hiddenValues(t, previewBody, "target")

	if err := manager.DeleteSecret("WEB_TOKEN", secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	confirmForm := url.Values{"csrf_token": {csrfToken(t, h)}, "summary": {summary}, "return_to": {"/ui/secrets/matrix"}}
	for _, target := range targets {
		confirmForm.Add("target", target)
	}
	conflict := h.do(http.MethodPost, "/ui/secrets/authorization/confirm", confirmForm)
	conflictBody := body(t, conflict)
	if conflict.StatusCode != http.StatusConflict {
		t.Fatalf("密码与密钥被删除后确认应返回 409，实际 %d：\n%s", conflict.StatusCode, conflictBody)
	}
	for _, want := range []string{"授权状态已被其他入口修改", "DB_TOKEN", "db-1"} {
		if !strings.Contains(conflictBody, want) {
			t.Fatalf("冲突页面缺少 %q：\n%s", want, conflictBody)
		}
	}
	if strings.Contains(conflictBody, "WEB_TOKEN") {
		t.Fatalf("最新预览不应再包含已删除的密码与密钥：\n%s", conflictBody)
	}
	latestSummary := hiddenValue(t, conflictBody, "summary")
	confirmForm.Set("summary", latestSummary)
	confirmForm = pruneDeletedTargets(confirmForm, secretIDs["WEB_TOKEN"])
	confirmed := h.do(http.MethodPost, "/ui/secrets/authorization/confirm", confirmForm)
	confirmedBody := body(t, confirmed)
	if confirmed.StatusCode != http.StatusOK || !strings.Contains(confirmedBody, "已保存授权变更") {
		t.Fatalf("按剩余格子的最新摘要确认应成功，状态码=%d：\n%s", confirmed.StatusCode, confirmedBody)
	}
}

// pruneDeletedTargets 从确认表单里去掉属于已删除密码与密钥的目标，模拟操作者
// 使用最新预览页面重新确认。
func pruneDeletedTargets(form url.Values, deletedSecretID string) url.Values {
	out := url.Values{}
	for key, values := range form {
		if key != "target" {
			out[key] = values
			continue
		}
		for _, value := range values {
			if !strings.HasPrefix(value, deletedSecretID+" ") {
				out.Add("target", value)
			}
		}
	}
	return out
}

// TestSecretMetadataEditWithoutChangeWritesNothing 覆盖审查第 3 项：Web 表
// 单提交与当前值完全相同的备注与环境变量时，不写数据也不写审计，页面提示
// 没有变化；只有确实变化的字段才进入修改。
func TestSecretMetadataEditWithoutChangeWritesNothing(t *testing.T) {
	st := newIntegrationStore(t)
	manager := secretmanage.New(st)
	if err := manager.AddSecret("API_TOKEN", "原备注", "API_TOKEN_FILE", []byte("api-secret-value"), secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	views, err := manager.List(secretmanage.ListFilter{})
	if err != nil || len(views) != 1 {
		t.Fatalf("准备密码与密钥失败：%v %+v", err, views)
	}
	detailTarget := "/ui/secrets/" + views[0].ID
	h := newIntegrationHandler(t, st)
	morePage := body(t, h.do(http.MethodGet, "/ui/more/", nil))
	csrfStart := strings.Index(morePage, `name="csrf-token" content="`)
	if csrfStart < 0 {
		t.Fatalf("“更多”菜单缺少防跨站请求伪造令牌：%s", morePage)
	}
	csrfStart += len(`name="csrf-token" content="`)
	csrfEnd := strings.Index(morePage[csrfStart:], `"`)
	csrf := morePage[csrfStart : csrfStart+csrfEnd]

	unchanged := h.do(http.MethodPost, detailTarget+"/edit", url.Values{
		"csrf_token": {csrf}, "note": {"原备注"}, "environment_name": {"API_TOKEN_FILE"},
	})
	unchangedBody := body(t, unchanged)
	if unchanged.StatusCode != http.StatusOK || !strings.Contains(unchangedBody, "没有变化，未写入数据或审计。") {
		t.Fatalf("未变化的提交应停留在详情页并提示没有变化，状态码=%d：\n%s", unchanged.StatusCode, unchangedBody)
	}
	rows, err := webUISecretAuditRows(st, "secret-edit", "secret-env")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("未变化的提交不应写审计：%+v", rows)
	}

	noteOnly := h.do(http.MethodPost, detailTarget+"/edit", url.Values{
		"csrf_token": {csrf}, "note": {"新备注"}, "environment_name": {"API_TOKEN_FILE"},
	})
	if noteOnly.StatusCode != http.StatusSeeOther {
		t.Fatalf("只改备注应正常保存，状态码=%d：%s", noteOnly.StatusCode, body(t, noteOnly))
	}
	envOnly := h.do(http.MethodPost, detailTarget+"/edit", url.Values{
		"csrf_token": {csrf}, "note": {"新备注"}, "environment_name": {"API_TOKEN_FILE2"},
	})
	if envOnly.StatusCode != http.StatusSeeOther {
		t.Fatalf("只改环境变量名应正常保存，状态码=%d：%s", envOnly.StatusCode, body(t, envOnly))
	}
	rows, err = webUISecretAuditRows(st, "secret-edit", "secret-env")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("只有实际变化的字段才写审计，实际 %+v", rows)
	}
	after, err := manager.List(secretmanage.ListFilter{})
	if err != nil || len(after) != 1 || after[0].Note != "新备注" || after[0].EnvironmentName != "API_TOKEN_FILE2" {
		t.Fatalf("修改后的元数据不正确：%v %+v", err, after)
	}
}

// webUISecretAuditRows 只取 Web UI 来源的密码与密钥审计行，排除测试准备阶段
// 命令行写入的审计。
func webUISecretAuditRows(st *store.Store, actions ...string) ([]store.AuditRow, error) {
	return st.QueryAudit(store.AuditFilter{OwnerOnly: true, Source: store.AuditSourceWebUI, Actions: actions})
}

// TestSecretNoteRequiredWebUI 校验 Web UI 的新增与元数据编辑都拒绝空白备
// 注，并把存储层文案直接显示在表单页上。
func TestSecretNoteRequiredWebUI(t *testing.T) {
	st := newIntegrationStore(t)
	h := newIntegrationHandler(t, st)
	morePage := body(t, h.do(http.MethodGet, "/ui/more/", nil))
	csrfStart := strings.Index(morePage, `name="csrf-token" content="`)
	if csrfStart < 0 {
		t.Fatalf("“更多”菜单缺少防跨站请求伪造令牌：%s", morePage)
	}
	csrfStart += len(`name="csrf-token" content="`)
	csrfEnd := strings.Index(morePage[csrfStart:], `"`)
	csrf := morePage[csrfStart : csrfStart+csrfEnd]

	blankAdd := h.do(http.MethodPost, "/ui/secrets/new", url.Values{
		"csrf_token": {csrf}, "name": {"API_TOKEN"},
		"note": {" "}, "environment_name": {""}, "value": {"web-secret-value"},
	})
	blankAddBody := body(t, blankAdd)
	if blankAdd.StatusCode != http.StatusBadRequest ||
		!strings.Contains(blankAddBody, "密码与密钥备注不能为空") {
		t.Fatalf("空白备注新增应被拒绝并显示原因，状态码=%d：\n%s", blankAdd.StatusCode, blankAddBody)
	}
	if !strings.Contains(blankAddBody, `value="API_TOKEN"`) {
		t.Fatalf("被拒绝的新增页应保留名字输入：\n%s", blankAddBody)
	}

	if err := st.AddSecret("EXISTING_TOKEN", "接口令牌", []byte("existing-secret-value"), store.CLISource()); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListSecretsInScope(store.ScopeAllServers())
	if err != nil || len(rows) != 1 {
		t.Fatalf("读取密码与密钥失败：%v %+v", err, rows)
	}
	detailTarget := "/ui/secrets/" + rows[0].ID
	blankEdit := h.do(http.MethodPost, detailTarget+"/edit", url.Values{
		"csrf_token": {csrf}, "note": {" "}, "environment_name": {""},
	})
	blankEditBody := body(t, blankEdit)
	if blankEdit.StatusCode != http.StatusBadRequest ||
		!strings.Contains(blankEditBody, "密码与密钥备注不能为空") {
		t.Fatalf("编辑成空白备注应被拒绝并显示原因，状态码=%d：\n%s", blankEdit.StatusCode, blankEditBody)
	}
}
