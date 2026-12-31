package webuiservers

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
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
	"ssh-manager-mcp/internal/servermanage"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
	"ssh-manager-mcp/internal/webuiaccess"
	"ssh-manager-mcp/internal/webuitopology"
)

// newIntegrationHandler 用真实 vault 构造完整的单机 Web UI：读取来源、写来
// 源与访问管理来源都挂在同一个存储上，测试走完整 HTTP 请求。返回的请求方
// 法自动携带启动令牌换来的会话。
func newIntegrationHandler(t *testing.T) (*servermanage.Manager, *store.Store, sessionHandler) {
	t.Helper()
	manager, st := newAdapterManager(t)
	handler, startup, err := webui.New(webui.Config{
		Role:         webui.RoleStandalone,
		Servers:      FromManager(manager),
		ServerWriter: WriterFromManager(manager),
		Topology:     webuitopology.FromStore(st),
		Access:       webuiaccess.FromManager(access.New(st)),
		Port:         18081,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, startup.URL("127.0.0.1:18081"), nil)
	req.Host = "127.0.0.1:18081"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("应签发会话 cookie，实际 %d", len(cookies))
	}
	return manager, st, sessionHandler{handler: handler, cookie: *cookies[0]}
}

// sessionHandler 为每个请求自动附上会话 cookie。
type sessionHandler struct {
	handler http.Handler
	cookie  http.Cookie
}

func (s sessionHandler) do(method, target string, form url.Values) *http.Response {
	body := strings.NewReader("")
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, target, body)
	req.Host = "127.0.0.1:18081"
	req.AddCookie(&s.cookie)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "http://127.0.0.1:18081")
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec.Result()
}

func integrationBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	data := make([]byte, 0)
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		data = append(data, buf[:n]...)
		if err != nil {
			break
		}
	}
	return string(data)
}

func integrationCSRF(t *testing.T, h sessionHandler) string {
	t.Helper()
	resp := h.do(http.MethodGet, "/ui/", nil)
	body := integrationBody(t, resp)
	match := regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)"`).FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("页面应携带防跨站请求伪造令牌：\n%s", body)
	}
	return match[1]
}

func writeIntegrationKey(t *testing.T, path string) []byte {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err := os.WriteFile(path, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return keyPEM
}

// TestHandlerEditDetectsConcurrentChange 用真实 vault 证明编辑页的乐观锁有
// 效：表单打开后别处修改条目，旧表单提交被拒绝并显示最新值。
func TestHandlerEditDetectsConcurrentChange(t *testing.T) {
	manager, st, h := newIntegrationHandler(t)
	id, err := st.AddServerWithCredentials(&models.Server{
		Name: "web", Host: "192.0.2.10", Port: 22, User: "root", Role: "旧角色",
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	page := h.do(http.MethodGet, "/ui/servers/"+id+"?edit=connection", nil)
	pageBody := integrationBody(t, page)
	revision := regexp.MustCompile(`name="revision" value="(\d+)"`).FindStringSubmatch(pageBody)
	if len(revision) != 2 {
		t.Fatalf("编辑页应携带修订号：\n%s", pageBody)
	}

	// 表单打开后，别的入口先修改这台服务器。
	newRole := "别的入口改的角色"
	if _, _, err := WriterFromManager(manager).EditServer(id, webui.ServerEditForm{
		Role: &newRole,
	}, webui.ServerWriteSource{RemoteAddress: "192.0.2.9"}); err != nil {
		t.Fatal(err)
	}

	form := url.Values{
		"csrf_token": {integrationCSRF(t, h)},
		"server_id":  {id}, "name": {"web"}, "host": {"192.0.2.10"}, "port": {"22"},
		"user": {"root"}, "shell": {"posix"}, "revision": {revision[1]},
		"role": {"页面上的角色"},
	}
	resp := h.do(http.MethodPost, "/ui/servers/"+id+"/edit", form)
	body := integrationBody(t, resp)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("过期表单提交应被拒绝，状态码=%d：\n%s", resp.StatusCode, body)
	}
	for _, want := range []string{"已被其他入口修改", "别的入口改的角色"} {
		if !strings.Contains(body, want) {
			t.Fatalf("冲突页面缺少 %q：\n%s", want, body)
		}
	}
	srv, _ := st.GetServer(id)
	if srv.Role != "别的入口改的角色" {
		t.Fatalf("过期提交不得写入：%+v", srv)
	}
}

// TestHandlerAccountNotesDetectsConcurrentChange 用真实 vault 证明同机账号
// 说明的旧修订号不会被当成保存成功，也不会覆盖其他入口刚写入的说明。
func TestHandlerAccountNotesDetectsConcurrentChange(t *testing.T) {
	manager, st, h := newIntegrationHandler(t)
	if _, err := st.AddDevice("工作站", "", ""); err != nil {
		t.Fatal(err)
	}
	primary, err := st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "web", Host: "192.0.2.10", Port: 22, User: "root",
	}, nil, nil, "工作站")
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "backup", Host: "192.0.2.10", Port: 22, User: "backup", Description: "旧说明",
	}, nil, nil, "工作站")
	if err != nil {
		t.Fatal(err)
	}

	drawer := h.do(http.MethodGet, "/ui/servers/"+primary.ServerID+"?edit=accounts", nil)
	drawerBody := integrationBody(t, drawer)
	revision := regexp.MustCompile(`name="account_revision_` + sibling.ServerID + `" value="(\d+)"`).
		FindStringSubmatch(drawerBody)
	if len(revision) != 2 {
		t.Fatalf("账号说明编辑层应携带兄弟条目修订号：\n%s", drawerBody)
	}
	outsideNote := "其他入口已更新"
	if _, err := manager.Edit(servermanage.EditRequest{
		Identifier: sibling.ServerID, ExpectedRevision: 0, CheckRevision: true,
		Description: &outsideNote,
	}, servermanage.CLISource()); err != nil {
		t.Fatal(err)
	}

	response := h.do(http.MethodPost, "/ui/servers/"+primary.ServerID+"/edit", url.Values{
		"csrf_token": {integrationFormCSRF(t, h, "/ui/servers/"+primary.ServerID+"?edit=accounts")},
		"edit_scope": {"accounts"}, "server_id": {primary.ServerID},
		"account_note_" + sibling.ServerID:     {"旧表单提交的说明"},
		"account_revision_" + sibling.ServerID: {revision[1]},
	})
	body := integrationBody(t, response)
	if response.StatusCode != http.StatusConflict || response.Header.Get("Location") != "" ||
		!strings.Contains(body, "服务器条目已被其他入口修改，以下为最新值；请核对后重新提交。") {
		t.Fatalf("旧修订号应重新渲染冲突而不是跳转成功，状态码=%d 跳转=%q：\n%s",
			response.StatusCode, response.Header.Get("Location"), body)
	}
	if strings.Contains(body, "已保存账号说明") {
		t.Fatalf("修订号冲突不得显示保存成功：\n%s", body)
	}
	saved, err := st.GetServer(sibling.ServerID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Description != outsideNote {
		t.Fatalf("旧表单不得覆盖账号说明，实际 = %q", saved.Description)
	}
}

// TestHandlerAccountNotesSavesAllInOneTransaction 用真实 vault 证明同机账号
// 说明经单事务入口整批保存：两台说明都落库，页面跳转成功；写入由存储层一
// 个事务完成（票 #369）。
func TestHandlerAccountNotesSavesAllInOneTransaction(t *testing.T) {
	_, st, h := newIntegrationHandler(t)
	if _, err := st.AddDevice("工作站", "", ""); err != nil {
		t.Fatal(err)
	}
	primary, err := st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "web", Host: "192.0.2.10", Port: 22, User: "root",
	}, nil, nil, "工作站")
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "backup", Host: "192.0.2.10", Port: 22, User: "backup", Description: "旧说明",
	}, nil, nil, "工作站")
	if err != nil {
		t.Fatal(err)
	}

	drawer := h.do(http.MethodGet, "/ui/servers/"+primary.ServerID+"?edit=accounts", nil)
	drawerBody := integrationBody(t, drawer)
	revision := regexp.MustCompile(`name="account_revision_` + sibling.ServerID + `" value="(\d+)"`).
		FindStringSubmatch(drawerBody)
	if len(revision) != 2 {
		t.Fatalf("账号说明编辑层应携带兄弟条目修订号：\n%s", drawerBody)
	}

	response := h.do(http.MethodPost, "/ui/servers/"+primary.ServerID+"/edit", url.Values{
		"csrf_token": {integrationFormCSRF(t, h, "/ui/servers/"+primary.ServerID+"?edit=accounts")},
		"edit_scope": {"accounts"}, "server_id": {primary.ServerID},
		"account_note_" + sibling.ServerID:     {"夜里跑备份"},
		"account_revision_" + sibling.ServerID: {revision[1]},
	})
	if response.StatusCode != http.StatusSeeOther ||
		response.Header.Get("Location") != "/ui/servers/"+primary.ServerID+"?notice=saved-accounts#server-card-accounts" {
		t.Fatalf("整批保存应跳转成功，状态码=%d 跳转=%q：\n%s",
			response.StatusCode, response.Header.Get("Location"), integrationBody(t, response))
	}
	saved, err := st.GetServer(sibling.ServerID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Description != "夜里跑备份" {
		t.Fatalf("兄弟条目说明应写入，实际 = %q", saved.Description)
	}
}

// TestHandlerImportGrantsProfileByID 用真实 vault 覆盖 Web UI 导入：候选页提
// 交的是 profile 标识符，执行后这批服务器真的授予该 profile。
func TestHandlerImportGrantsProfileByID(t *testing.T) {
	_, st, h := newIntegrationHandler(t)
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_ed25519")
	writeIntegrationKey(t, keyPath)
	config := filepath.Join(dir, "config")
	body := fmt.Sprintf("Host web\n  HostName 192.0.2.20\n  User deploy\n  IdentityFile %q\n", filepath.ToSlash(keyPath))
	if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	profileID, err := st.AddProfile("team")
	if err != nil {
		t.Fatal(err)
	}

	planForm := url.Values{
		"csrf_token": {integrationCSRF(t, h)}, "path": {config}, "profile": {profileID},
	}
	plan := h.do(http.MethodPost, "/ui/servers/import/plan", planForm)
	planBody := integrationBody(t, plan)
	if plan.StatusCode != http.StatusOK || !strings.Contains(planBody, "web") {
		t.Fatalf("候选页应显示候选 web，状态码=%d：\n%s", plan.StatusCode, planBody)
	}
	if !strings.Contains(planBody, `value="`+profileID+`" selected`) {
		t.Fatalf("候选页应按标识符选中 profile：%s", planBody)
	}

	runForm := url.Values{
		"csrf_token": {integrationCSRF(t, h)}, "path": {config},
		"candidate": {"web"}, "profile": {profileID},
	}
	run := h.do(http.MethodPost, "/ui/servers/import/run", runForm)
	runBody := integrationBody(t, run)
	if run.StatusCode != http.StatusOK || !strings.Contains(runBody, "已导入") {
		t.Fatalf("导入执行应成功，状态码=%d：\n%s", run.StatusCode, runBody)
	}
	granted, err := st.ServersForProfile(profileID)
	if err != nil {
		t.Fatal(err)
	}
	if len(granted) != 1 {
		t.Fatalf("导入应按标识符授权 profile，实际 %d 台：%v", len(granted), granted)
	}
	grantedServer, err := st.GetServer(granted[0])
	if err != nil || grantedServer == nil || grantedServer.Name != "web" {
		t.Fatalf("导入应把 web 授予 profile：%v %v", grantedServer, err)
	}
}

// TestHandlerAddServerSavesDeviceMembershipAndAuthorization 用真实 vault 覆
// 盖新增表单：粘贴私钥、新建设备、多个网络成员与 profile 授权一次保存，结
// 果页保持未验证状态。
func TestHandlerAddServerSavesDeviceMembershipAndAuthorization(t *testing.T) {
	_, st, h := newIntegrationHandler(t)
	if _, err := st.AddSite("家A", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{Name: "家A局域网", Type: models.NetworkPhysical, SiteName: "家A"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{Name: "虚拟网", Type: models.NetworkVirtual}); err != nil {
		t.Fatal(err)
	}
	profileID, err := st.AddProfile("运维")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "private-key")
	keyPEM := writeIntegrationKey(t, keyPath)

	typePage := h.do(http.MethodGet, "/ui/add", nil)
	if typePage.StatusCode != http.StatusSeeOther || !strings.Contains(typePage.Header.Get("Location"), "/ui/servers/new") {
		t.Fatalf("旧新增入口应进入服务器分步新增，状态码=%d 跳转=%s", typePage.StatusCode, typePage.Header.Get("Location"))
	}

	formPage := h.do(http.MethodGet, "/ui/servers/new", nil)
	formBody := integrationBody(t, formPage)
	if formPage.StatusCode != http.StatusOK || !strings.Contains(formBody, "自动识别") ||
		!strings.Contains(formBody, "改为粘贴私钥") ||
		!strings.Contains(formBody, "保存并测试连接") {
		t.Fatalf("新增表单缺少关键字段，状态码=%d：\n%s", formPage.StatusCode, formBody)
	}
	csrf := regexp.MustCompile(`<input type="hidden" name="csrf_token" value="([^"]+)"`).FindStringSubmatch(formBody)
	if len(csrf) != 2 {
		t.Fatalf("新增表单应携带防跨站请求伪造令牌：\n%s", formBody)
	}

	resp := h.do(http.MethodPost, "/ui/servers/new", url.Values{
		"csrf_token": {csrf[1]},
		"name":       {"web"}, "user": {"deploy"}, "port": {"2202"},
		"shell":             {"auto"},
		"credential_action": {"key"}, "key_source": {"paste"}, "key": {string(keyPEM)},
		"sudo_password": {"sudo-secret"}, "description": {"网站服务器"},
		"hardware": {"2 核 4GB"}, "services": {"nginx"},
		"role": {"网站"}, "special_handling": {"维护窗口每周三"}, "tags": {"prod,web"},
		"expose_host": {"1"}, "address_network": {"家A局域网", "虚拟网"},
		"address": {"192.168.1.10", "100.64.0.10"},
	})
	integrationBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/ui/servers/new/test?") ||
		!strings.Contains(resp.Header.Get("Location"), "server=") {
		t.Fatalf("新增成功应先进入连接测试，状态码=%d 跳转=%s", resp.StatusCode, resp.Header.Get("Location"))
	}
	serverQuery := regexp.MustCompile(`server=([^&]+)`).FindStringSubmatch(resp.Header.Get("Location"))
	if len(serverQuery) != 2 {
		t.Fatalf("连接测试跳转应带服务器标识：%s", resp.Header.Get("Location"))
	}
	serverID := serverQuery[1]
	profileTarget := "/ui/servers/new/profile?server=" + serverID
	finish := h.do(http.MethodPost, "/ui/servers/new/profile", url.Values{
		"csrf_token": {integrationFormCSRF(t, h, profileTarget)}, "server_id": {serverID},
		"site_action": {"skip"}, "profile_id": {profileID},
	})
	if finish.StatusCode != http.StatusSeeOther || !strings.HasPrefix(finish.Header.Get("Location"), "/ui/servers/new/result?") {
		t.Fatalf("Profile 步骤完成后应进入结果页，状态码=%d 跳转=%s", finish.StatusCode, finish.Header.Get("Location"))
	}
	result := h.do(http.MethodGet, finish.Header.Get("Location"), nil)
	resultBody := integrationBody(t, result)
	if result.StatusCode != http.StatusOK || !strings.Contains(resultBody, "未验证") ||
		!strings.Contains(resultBody, "web") || strings.Contains(resultBody, string(keyPEM)) ||
		strings.Contains(resultBody, "sudo-secret") {
		t.Fatalf("结果页应待连接测试且不回显凭据，状态码=%d：\n%s", result.StatusCode, resultBody)
	}

	srv, err := st.GetServerByName("web")
	if err != nil || srv == nil {
		t.Fatalf("新增服务器应落库：%v %+v", err, srv)
	}
	if srv.AuthMethod != models.AuthPrivateKey || srv.Host != "192.168.1.10" || !srv.ExposeHost ||
		srv.ShellType != models.ShellPOSIX || srv.Role != "网站" {
		t.Fatalf("服务器字段保存不正确：%+v", srv)
	}
	device, err := st.GetDeviceByID(srv.DeviceID)
	if err != nil || device == nil {
		t.Fatalf("新设备应落库：%v %+v", err, device)
	}
	memberships, err := st.ListNetworkMemberships(device.Name)
	if err != nil || len(memberships) != 2 {
		t.Fatalf("新设备应有物理与虚拟网络成员：%v %+v", err, memberships)
	}
	granted, err := st.ServersForProfile(profileID)
	if err != nil || len(granted) != 1 || granted[0] != srv.ID {
		t.Fatalf("新增服务器应授权 profile：%v %v", granted, err)
	}
}

// TestHandlerAddServerShowsConflictAndKeepsFields 覆盖处理器层的字段校验
// 呈现：同一网络地址被占用时不落库，页面说明占用设备与网络，并保留非凭据
// 字段、不回显凭据。
func TestHandlerAddServerShowsConflictAndKeepsFields(t *testing.T) {
	_, st, h := newIntegrationHandler(t)
	if _, err := st.AddSite("家A", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{Name: "家A局域网", Type: models.NetworkPhysical, SiteName: "家A"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddDevice("占用设备", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership("占用设备", "家A局域网", "192.168.1.30"); err != nil {
		t.Fatal(err)
	}

	resp := h.do(http.MethodPost, "/ui/servers/new", url.Values{
		"csrf_token": {integrationCSRF(t, h)},
		"name":       {"conflict"}, "user": {"deploy"}, "port": {"22"}, "shell": {"auto"},
		"credential_action": {"password"}, "password": {"login-secret"},
		"address_network": {"家A局域网"}, "address": {"192.168.1.30"},
	})
	body := integrationBody(t, resp)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "已被设备 占用设备 占用") ||
		!strings.Contains(body, "家A局域网") {
		t.Fatalf("地址冲突应显示占用设备与网络，状态码=%d：\n%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, `value="conflict"`) || strings.Contains(body, "login-secret") {
		t.Fatalf("校验失败页面应保留名称且不回显凭据：\n%s", body)
	}
	if servers, _ := st.ListServers(); len(servers) != 0 {
		t.Fatalf("校验失败不得写入服务器条目：%v", servers)
	}
}

// TestHandlerCompleteClearsMetadataFields 用真实 vault 覆盖补全表单：表单预
// 填当前值，空提交应清空服务器元数据字段。
func TestHandlerCompleteClearsMetadataFields(t *testing.T) {
	_, st, h := newIntegrationHandler(t)
	id, err := st.AddServerWithCredentials(&models.Server{
		Name: "web", Host: "192.0.2.10", Port: 22, User: "root",
		Role: "旧角色",
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	form := url.Values{
		"csrf_token": {integrationCSRF(t, h)},
		"queue":      {id}, "position": {"0"}, "action": {"save"},
		"description": {""}, "hardware": {""},
		"services": {""}, "role": {""}, "special_handling": {""},
		"sudo_password": {""}, "password": {""}, "key_passphrase": {""},
	}
	resp := h.do(http.MethodPost, "/ui/servers/complete", form)
	integrationBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("补全提交状态码 = %d，应为 303", resp.StatusCode)
	}
	srv, _ := st.GetServer(id)
	if srv.Role != "" || srv.Description != "" {
		t.Fatalf("空提交应清空服务器元数据字段：%+v", srv)
	}
}

// TestHandlerDeletePreviewChangedRendersFreshPreview 用真实 vault 覆盖删除
// 的乐观确认：预览变化后提交被拒绝，页面显示执行时重新组装的新预览与新摘
// 要，可以再次确认。
func TestHandlerDeletePreviewChangedRendersFreshPreview(t *testing.T) {
	_, st, h := newIntegrationHandler(t)
	cred := &models.Credential{Type: models.CredPassword, Secret: []byte("login-secret")}
	first, err := st.AddServerWithCredentials(&models.Server{
		Name: "first", Host: "192.0.2.10", Port: 22, User: "root", Role: "网站",
	}, cred, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddServerWithCredentials(&models.Server{
		Name: "second", Host: "192.0.2.11", Port: 22, User: "root", Role: "数据库",
	}, cred, nil); err != nil {
		t.Fatal(err)
	}

	page := h.do(http.MethodGet, "/ui/servers/"+first+"/delete", nil)
	pageBody := integrationBody(t, page)
	digest := regexp.MustCompile(`name="digest" value="([^"]+)"`).FindStringSubmatch(pageBody)
	if len(digest) != 2 {
		t.Fatalf("删除预览页应携带摘要：\n%s", pageBody)
	}

	// 预览打开后，别的入口修改另一台服务器，使预览内容变化。
	second, err := st.GetServerByName("second")
	if err != nil || second == nil {
		t.Fatal(err)
	}
	if err := st.ClearServerCredential(second.ID); err != nil {
		t.Fatal(err)
	}

	resp := h.do(http.MethodPost, "/ui/servers/"+first+"/delete", url.Values{
		"csrf_token": {integrationCSRF(t, h)}, "server_id": {first}, "digest": {digest[1]},
	})
	body := integrationBody(t, resp)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("预览变化应拒绝删除，状态码=%d：\n%s", resp.StatusCode, body)
	}
	for _, want := range []string{"删除预览已变化", "first"} {
		if !strings.Contains(body, want) {
			t.Fatalf("新预览页缺少 %q：\n%s", want, body)
		}
	}
	if srv, _ := st.GetServerByName("first"); srv == nil {
		t.Fatal("预览变化时不得删除服务器")
	}
	newDigest := regexp.MustCompile(`name="digest" value="([^"]+)"`).FindStringSubmatch(body)
	if len(newDigest) != 2 || newDigest[1] == digest[1] {
		t.Fatalf("新预览页应携带新摘要：%q", newDigest)
	}

	// 用新摘要再次确认，删除真正执行。
	confirmed := h.do(http.MethodPost, "/ui/servers/"+first+"/delete", url.Values{
		"csrf_token": {integrationCSRF(t, h)}, "server_id": {first}, "digest": {newDigest[1]},
	})
	if confirmed.StatusCode != http.StatusSeeOther || confirmed.Header.Get("Location") != "/ui/servers/" {
		t.Fatalf("新摘要确认应执行删除，状态码=%d 跳转=%s", confirmed.StatusCode, confirmed.Header.Get("Location"))
	}
	if srv, _ := st.GetServerByName("first"); srv != nil {
		t.Fatal("确认后服务器应已删除")
	}
}

// TestHandlerDeletePreviewIncludesSharedStorageAndRecords 用完整 HTTP 请求覆
// 盖 Web UI 删除预览：共享存储单独成组、下发记录显示数量；影响变化后旧摘
// 要整体拒绝，新摘要确认后才删除。
func TestHandlerDeletePreviewIncludesSharedStorageAndRecords(t *testing.T) {
	_, st, h := newIntegrationHandler(t)
	device, err := st.AddDevice("NAS", "存放共享数据", "")
	if err != nil {
		t.Fatal(err)
	}
	web, err := st.AddServer(&models.Server{
		Name: "web", Host: "192.0.2.10", Port: 22, User: "deploy", DeviceID: device.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddSecret(
		"NAS_MOUNT_PASSWORD", "共享存储挂载密码", []byte("mount-secret-value"), store.CLISource(),
	); err != nil {
		t.Fatal(err)
	}
	if err := st.AddSecret(
		"API_TOKEN", "接口令牌", []byte("api-secret-value"), store.CLISource(),
	); err != nil {
		t.Fatal(err)
	}
	if err := st.AllowSecrets(
		[]string{"NAS_MOUNT_PASSWORD", "API_TOKEN"}, []string{"web"}, store.CLISource(),
	); err != nil {
		t.Fatal(err)
	}
	for _, input := range []store.SharedStorageInput{
		{Name: "datasets", Device: "NAS", User: "mount-user", PasswordSecret: "NAS_MOUNT_PASSWORD", Drive: "Z", Note: "共享数据集"},
		{Name: "scratch", Device: "NAS", User: "mount-user", PasswordSecret: "NAS_MOUNT_PASSWORD", Drive: "Y", Note: "共享数据集"},
	} {
		if _, err := st.AddSharedStorage(input, store.CLISource()); err != nil {
			t.Fatal(err)
		}
	}
	profileID, err := st.AddProfile("agents")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantServers(profileID, []string{web}); err != nil {
		t.Fatal(err)
	}
	for i, path := range []string{"/etc/app/config.yml", "/etc/app/worker.yml"} {
		if _, err := st.RecordSecretDelivery(store.SecretDeliveryRecordInput{
			ServerID: web, Path: path,
			Template:   []byte("token: {{sshmgr-secret:API_TOKEN}}"),
			FileSHA256: strings.Repeat(fmt.Sprint(i+4), 64), WrittenAt: time.Unix(int64(1760000900+i), 0),
			Secrets:              []store.SecretDeliverySecret{{Name: "API_TOKEN", ValueVersion: 1}},
			InitiatingDeviceName: "office-laptop", InitiatingInstanceName: "agent-a",
			AuthorizationProfileID: profileID,
		}, store.CLISource()); err != nil {
			t.Fatal(err)
		}
	}

	page := h.do(http.MethodGet, "/ui/servers/"+web+"/delete", nil)
	pageBody := integrationBody(t, page)
	for _, want := range []string{
		"这台服务器不再可挂载的共享存储", "datasets", "scratch",
		"会随之删除的下发记录", "2 条", "/etc/app/config.yml", "/etc/app/worker.yml",
	} {
		if !strings.Contains(pageBody, want) {
			t.Fatalf("删除预览页缺少 %q：\n%s", want, pageBody)
		}
	}
	if strings.Contains(pageBody, "NAS_MOUNT_PASSWORD") ||
		strings.Contains(pageBody, "mount-secret-value") ||
		strings.Contains(pageBody, "api-secret-value") {
		t.Fatalf("删除预览页不得把共享存储挂载密码机密项或机密项值放进普通机密项组：\n%s", pageBody)
	}
	digest := regexp.MustCompile(`name="digest" value="([^"]+)"`).FindStringSubmatch(pageBody)
	if len(digest) != 2 {
		t.Fatalf("删除预览页应携带摘要：\n%s", pageBody)
	}

	if _, err := st.AddSharedStorage(store.SharedStorageInput{
		Name: "models", Device: "NAS", User: "mount-user",
		PasswordSecret: "NAS_MOUNT_PASSWORD", Drive: "X",
		Note: "共享数据集",
	}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	changed := h.do(http.MethodPost, "/ui/servers/"+web+"/delete", url.Values{
		"csrf_token": {integrationCSRF(t, h)}, "server_id": {web}, "digest": {digest[1]},
	})
	changedBody := integrationBody(t, changed)
	if changed.StatusCode != http.StatusConflict {
		t.Fatalf("共享存储影响变化后应整体拒绝删除，状态码=%d：\n%s", changed.StatusCode, changedBody)
	}
	for _, want := range []string{"删除预览已变化", "models"} {
		if !strings.Contains(changedBody, want) {
			t.Fatalf("最新删除预览缺少 %q：\n%s", want, changedBody)
		}
	}
	if srv, _ := st.GetServer(web); srv == nil {
		t.Fatal("预览变化时不得删除服务器条目")
	}
	newDigest := regexp.MustCompile(`name="digest" value="([^"]+)"`).FindStringSubmatch(changedBody)
	if len(newDigest) != 2 || newDigest[1] == digest[1] {
		t.Fatalf("最新删除预览应携带新摘要：%q", newDigest)
	}

	confirmed := h.do(http.MethodPost, "/ui/servers/"+web+"/delete", url.Values{
		"csrf_token": {integrationCSRF(t, h)}, "server_id": {web}, "digest": {newDigest[1]},
	})
	if confirmed.StatusCode != http.StatusSeeOther || confirmed.Header.Get("Location") != "/ui/servers/" {
		t.Fatalf("新摘要确认应执行删除，状态码=%d 跳转=%s", confirmed.StatusCode, confirmed.Header.Get("Location"))
	}
	if records, _ := st.SecretDeliveryRecords(store.SecretDeliveryRecordFilter{ServerID: web}); len(records) != 0 {
		t.Fatalf("确认删除后下发记录应消失：%+v", records)
	}
	shares, err := st.ListSharedStorages(store.SharedStorageFilter{Server: web})
	if err != nil {
		t.Fatal(err)
	}
	if len(shares) != 0 {
		t.Fatalf("确认删除后共享存储不应再按这台服务器筛出：%+v", shares)
	}
}

// TestHandlerEditValidationErrorKeepsFields 用真实 vault 覆盖编辑校验失败：
// 页面显示指向字段的中文提示，保留非凭据字段，不出现命令行参数名。
func TestHandlerEditValidationErrorKeepsFields(t *testing.T) {
	_, st, h := newIntegrationHandler(t)
	id, err := st.AddServerWithCredentials(&models.Server{
		Name: "web", Host: "192.0.2.10", Port: 22, User: "root", Role: "旧角色",
	}, &models.Credential{Type: models.CredPassword, Secret: []byte("login-secret")}, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp := h.do(http.MethodPost, "/ui/servers/"+id+"/edit", url.Values{
		"csrf_token": {integrationCSRF(t, h)},
		"server_id":  {id}, "edit_scope": {"connection"}, "revision": {"0"},
		"name": {"web"}, "user": {"backup"}, "shell": {"posix"},
		"credential_action": {"password"}, "password": {" "},
	})
	body := integrationBody(t, resp)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("校验失败状态码 = %d，应为 400：\n%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "密码不能为空") || strings.Contains(body, "--password") {
		t.Fatalf("校验提示应指向字段且不含命令行参数名：\n%s", body)
	}
	if !strings.Contains(body, `data-server-detail-drawer="connection"`) ||
		!strings.Contains(body, `value="backup"`) {
		t.Fatalf("校验页面应保留提交的字段值：\n%s", body)
	}
	if srv, _ := st.GetServer(id); srv.Role != "旧角色" {
		t.Fatalf("校验失败不得写入：%+v", srv)
	}
}

// TestHandlerCompleteValidationErrorUsesPageText 用真实 vault 覆盖补全校验
// 失败：提示是面向页面的中文，不含命令行参数名。
func TestHandlerCompleteValidationErrorUsesPageText(t *testing.T) {
	_, st, h := newIntegrationHandler(t)
	id, err := st.AddServerWithCredentials(&models.Server{
		Name: "web", Host: "192.0.2.10", Port: 22, User: "root", Role: "网站",
	}, &models.Credential{Type: models.CredPassword, Secret: []byte("login-secret")}, nil)
	if err != nil {
		t.Fatal(err)
	}

	token := integrationCSRF(t, h)
	resp := h.do(http.MethodPost, "/ui/servers/complete", url.Values{
		"csrf_token": {token},
		"queue":      {id}, "position": {"0"}, "action": {"save"},
		"description": {"页面说明"}, "hardware": {},
		"services": {}, "role": {"网站"}, "special_handling": {},
		"sudo_password": {}, "password": {"new-login"}, "key_passphrase": {},
	})
	body := integrationBody(t, resp)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("补全校验失败状态码 = %d，应为 400：\n%s", resp.StatusCode, body)
	}
	// 随机令牌和服务器编号按 base64url 编码，可能恰好含「--」；检查命令行参数名前先去掉它们。
	if !strings.Contains(body, "已有登录凭据") || strings.Contains(strings.NewReplacer(token, "", id, "").Replace(body), "--") {
		t.Fatalf("补全提示应面向页面：\n%s", body)
	}
	if !strings.Contains(body, `value="页面说明"`) {
		t.Fatalf("补全校验页面应保留提交的字段值：\n%s", body)
	}
}

// TestHandlerEditCombinesPassphraseWithFields 用真实 vault 覆盖编辑页组合提
// 交：「只补私钥口令」与其他字段一起提交时都生效。
func TestHandlerEditCombinesPassphraseWithFields(t *testing.T) {
	_, st, h := newIntegrationHandler(t)
	keyPEM := genIntegrationEncryptedKey(t, "secret-pass")
	cred := &models.Credential{Type: models.CredPrivateKey, Secret: keyPEM}
	id, err := st.AddServerWithCredentials(&models.Server{
		Name: "enc", Host: "192.0.2.30", Port: 22, User: "root", Role: "旧角色",
		Tags: []string{models.TagNeedsPassphrase},
	}, cred, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp := h.do(http.MethodPost, "/ui/servers/"+id+"/edit", url.Values{
		"csrf_token": {integrationCSRF(t, h)},
		"server_id":  {id}, "edit_scope": {"connection"},
		"name": {"enc"}, "port": {"22"}, "user": {"deploy"}, "shell": {"posix"}, "revision": {"0"},
		"credential_action": {"key-passphrase"}, "key_passphrase": {"secret-pass"},
	})
	integrationBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther ||
		resp.Header.Get("Location") != "/ui/servers/"+id+"?notice=saved-connection#server-card-connection" {
		t.Fatalf("组合提交应成功，状态码=%d 跳转=%s", resp.StatusCode, resp.Header.Get("Location"))
	}
	srv, _ := st.GetServer(id)
	if srv == nil || srv.User != "deploy" || models.ServerHasTag(srv.Tags, models.TagNeedsPassphrase) {
		t.Fatalf("组合提交应同时保存登录用户与私钥口令：%+v", srv)
	}
	savedCred, _ := st.GetCredential(srv.CredentialID)
	if savedCred == nil || string(savedCred.Passphrase) != "secret-pass" {
		t.Fatalf("口令应写进凭据：%+v", savedCred)
	}
}

// genIntegrationEncryptedKey 生成一把带口令的加密私钥，供 Web UI 集成测试
// 使用。
func genIntegrationEncryptedKey(t *testing.T, passphrase string) []byte {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	block, err := x509.EncryptPEMBlock(rand.Reader, "PRIVATE KEY", der, []byte(passphrase), x509.PEMCipherAES256)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(block)
}
