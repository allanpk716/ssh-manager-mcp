package webui

import (
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type stubInitializer struct {
	snapshot      InitializationSnapshot
	result        InitializationResult
	initializeErr error
	currentRole   InitializationRole
	vaultReady    bool

	selectedRole    InitializationRole
	initializedRole InitializationRole
	password        string
	passwordConfirm string
	passwordSource  InitializationWriteSource
	serveRunning    bool
	serveAddresses  []string
	addressesKnown  bool
	servePort       int
	needsManual     bool
}

func (s *stubInitializer) ReadSnapshot() (InitializationSnapshot, error) {
	role := s.currentRole
	if role == "" {
		role = s.snapshot.Role
	}
	return InitializationSnapshot{
		Role: role, Step: s.snapshot.Step, VaultReady: s.vaultReady,
	}, nil
}

func (s *stubInitializer) SelectRoleWithoutVault(role InitializationRole) error {
	s.selectedRole = role
	s.currentRole = role
	return nil
}

func (s *stubInitializer) Initialize(role InitializationRole) (InitializationResult, error) {
	s.initializedRole = role
	s.currentRole = role
	if s.initializeErr == nil {
		s.vaultReady = true
	}
	return s.result, s.initializeErr
}

func (s *stubInitializer) ValidateAdminPassword(password, confirmation []byte) error {
	if string(password) != string(confirmation) {
		return errors.New("两次输入的管理员口令不一致")
	}
	if len(password) == 0 {
		return errors.New("管理员口令不能为空")
	}
	return nil
}

func (s *stubInitializer) SetAdminPassword(password, confirmation []byte, source InitializationWriteSource) (int64, error) {
	s.password = string(password)
	s.passwordConfirm = string(confirmation)
	s.passwordSource = source
	return 1, nil
}

func (s *stubInitializer) ProbeServeWebUI() (ServeWebUIProbe, error) {
	return ServeWebUIProbe{
		Running: s.serveRunning, Addresses: s.serveAddresses, AddressesKnown: s.addressesKnown,
		Port: s.servePort, NeedsManualListen: s.needsManual,
	}, nil
}

func newInitializationWizardForTest(
	t *testing.T,
	initializer Initializer,
	configure ...func(*Config),
) (http.Handler, Startup) {
	return newInitializationWizardForTestWithConfig(t, initializer, func(config *Config) {
		for _, configureConfig := range configure {
			configureConfig(config)
		}
	})
}

func newInitializationWizardForTestWithConfig(t *testing.T, initializer Initializer, change func(*Config)) (http.Handler, Startup) {
	t.Helper()
	config := Config{
		Role:    RoleStandalone,
		Servers: &stubServerSource{rows: []ServerRow{{Name: "正式服务器", User: "root", Host: "192.0.2.10", Port: 22}}},
		Access:  &stubAccessStore{},
		Port:    18080,
	}
	if change != nil {
		change(&config)
	}
	handler, startup, err := NewInitializationWizard(config, initializer)
	if err != nil {
		t.Fatalf("构造初始化向导失败：%v", err)
	}
	return handler, startup
}

func wizardPage(t *testing.T, handler http.Handler, cookie *http.Cookie, path string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = "127.0.0.1:18080"
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	resp := rec.Result()
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("访问 %s 状态码 = %d，页面：\n%s", path, resp.StatusCode, body)
	}
	return string(body)
}

func wizardPost(t *testing.T, handler http.Handler, cookie *http.Cookie, path, csrfToken string, form url.Values) *http.Response {
	t.Helper()
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf_token", csrfToken)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Host = "127.0.0.1:18080"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://127.0.0.1:18080")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Result()
}

func TestInitializationWizardChoosesStandaloneAndSwitchesToFormalPage(t *testing.T) {
	initializer := &stubInitializer{result: InitializationResult{MasterKeyPath: "/tmp/master.key.plain"}}
	handler, startup := newInitializationWizardForTest(t, initializer)

	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	if start.StatusCode != http.StatusSeeOther || start.Header.Get("Location") != "/ui/" {
		start.Body.Close()
		t.Fatalf("启动令牌应换会话并进入向导首页，状态码=%d 跳转=%q", start.StatusCode, start.Header.Get("Location"))
	}
	cookie := start.Cookies()[0]
	start.Body.Close()

	choice := wizardPage(t, handler, cookie, "/ui/")
	for _, want := range []string{
		"欢迎使用 sshmgr", "只在这台电脑上用", "推荐", "开始使用",
		"几台电脑一起用", "把这台设为中心机", "加入已有的中心机",
		"密码和私钥只存在一台中心机上",
	} {
		if !strings.Contains(choice, want) {
			t.Fatalf("选角色页应包含 %q：\n%s", want, choice)
		}
	}
	if strings.Contains(choice, "权威端与客户端的后续步骤尚未实现") {
		t.Fatalf("权威端初始化已提供后续步骤，选角色页不应再整体提示尚未实现：\n%s", choice)
	}
	if strings.Contains(choice, "正式服务器") {
		t.Fatalf("向导模式不应显示正式页面服务器数据：\n%s", choice)
	}
	if strings.Count(choice, "几台电脑一起用") != 1 ||
		strings.Count(choice, "密码和私钥只存在一台中心机上") != 1 {
		t.Fatalf("多电脑选择应是一张卡片，说明文字不重复：\n%s", choice)
	}
	if strings.Contains(choice, `aria-label="一级导航"`) {
		t.Fatalf("初始化向导未完成时不应显示一级导航：\n%s", choice)
	}
	if strings.Count(choice, `class="initialization-multi-form"`) != 2 {
		t.Fatalf("「几台电脑一起用」的两个按钮表单应使用去边框的专用类：\n%s", choice)
	}

	selected := wizardPost(t, handler, cookie, "/ui/init/role", hiddenInputValue(t, choice, "csrf_token"), url.Values{"role": {"standalone"}})
	selectedBody, _ := io.ReadAll(selected.Body)
	selected.Body.Close()
	if selected.StatusCode != http.StatusOK {
		t.Fatalf("选单机应直接创建并显示完成页，状态码=%d，页面：\n%s", selected.StatusCode, selectedBody)
	}
	if initializer.selectedRole != InitializationRoleStandalone {
		t.Fatalf("应先写入单机角色，实际 %q", initializer.selectedRole)
	}
	for _, want := range []string{
		"准备好了", initializer.result.MasterKeyPath, "换电脑或重装系统前要备份它",
		"添加第一台服务器", "先看看主页",
	} {
		if !strings.Contains(string(selectedBody), want) {
			t.Fatalf("单机完成页应包含 %q：\n%s", want, selectedBody)
		}
	}
	if initializer.initializedRole != InitializationRoleStandalone {
		t.Fatalf("应初始化为单机，实际 %q", initializer.initializedRole)
	}
	if strings.Contains(string(selectedBody), `aria-label="一级导航"`) {
		t.Fatalf("初始化完成页仍处于向导阶段，不应显示一级导航：\n%s", selectedBody)
	}

	finished := wizardPost(t, handler, cookie, "/ui/init/standalone/finish", hiddenInputValue(t, string(selectedBody), "csrf_token"), url.Values{"next": {"/ui/servers/new"}})
	finished.Body.Close()
	if finished.StatusCode != http.StatusSeeOther || finished.Header.Get("Location") != "/ui/servers/new" {
		t.Fatalf("完成页应按按钮跳转新增服务器页，状态码=%d 跳转=%q", finished.StatusCode, finished.Header.Get("Location"))
	}

	formal := wizardPage(t, handler, cookie, "/ui/servers/")
	if !strings.Contains(formal, "正式服务器") || strings.Contains(formal, "选择本机角色") {
		t.Fatalf("会话应延续到单机正式首页：\n%s", formal)
	}
}

func TestInitializationWizardReusesLoopbackSecurityAndLimitsRoutes(t *testing.T) {
	handler, startup := newInitializationWizardForTest(t, &stubInitializer{})

	badHost := exchangeStartupTokenWithHost(t, handler, "127.0.0.1.evil.example:18080", startup.URL("127.0.0.1:18080"))
	badHost.Body.Close()
	if badHost.StatusCode != http.StatusMisdirectedRequest || len(badHost.Cookies()) != 0 {
		t.Fatalf("非回环 Host 不得换取会话，状态码=%d cookie=%d", badHost.StatusCode, len(badHost.Cookies()))
	}

	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	start.Body.Close()
	if start.StatusCode != http.StatusSeeOther || len(start.Cookies()) != 1 {
		t.Fatalf("启动令牌应换会话，状态码=%d cookie=%d", start.StatusCode, len(start.Cookies()))
	}
	reused := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	reused.Body.Close()
	if reused.StatusCode != http.StatusForbidden {
		t.Fatalf("启动令牌应只能使用一次，第二次状态码=%d", reused.StatusCode)
	}
	cookie := start.Cookies()[0]

	choiceRequest := httptest.NewRequest(http.MethodGet, "/ui/", nil)
	choiceRequest.Host = "127.0.0.1:18080"
	choiceRequest.AddCookie(cookie)
	choiceRecorder := httptest.NewRecorder()
	handler.ServeHTTP(choiceRecorder, choiceRequest)
	choiceResponse := choiceRecorder.Result()
	choiceBody, _ := io.ReadAll(choiceResponse.Body)
	choiceResponse.Body.Close()
	if choiceResponse.StatusCode != http.StatusOK {
		t.Fatalf("向导首页状态码 = %d，页面：\n%s", choiceResponse.StatusCode, choiceBody)
	}
	if got := choiceResponse.Header.Get("Content-Security-Policy"); got != contentSecurityPolicy {
		t.Fatalf("初始化向导应沿用内容安全策略，实际：%q", got)
	}
	csrfToken := hiddenInputValue(t, string(choiceBody), "csrf_token")

	missingOrigin := httptest.NewRequest(http.MethodPost, "/ui/init/role", strings.NewReader(url.Values{
		"csrf_token": {csrfToken}, "role": {"standalone"},
	}.Encode()))
	missingOrigin.Host = "127.0.0.1:18080"
	missingOrigin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	missingOrigin.AddCookie(cookie)
	missingOriginRecorder := httptest.NewRecorder()
	handler.ServeHTTP(missingOriginRecorder, missingOrigin)
	missingOriginResponse := missingOriginRecorder.Result()
	missingOriginResponse.Body.Close()
	if missingOriginResponse.StatusCode != http.StatusForbidden {
		t.Fatalf("缺少 Origin 的向导表单状态码 = %d，应为 403", missingOriginResponse.StatusCode)
	}

	wrongToken := wizardPost(t, handler, cookie, "/ui/init/role", "wrong-token", url.Values{"role": {"standalone"}})
	wrongToken.Body.Close()
	if wrongToken.StatusCode != http.StatusForbidden {
		t.Fatalf("防跨站请求伪造令牌错误时状态码 = %d，应为 403", wrongToken.StatusCode)
	}

	for _, path := range []string{"/ui/access/profiles", "/ui/ops/", "/ui/servers/import", "/ui/secrets/"} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Host = "127.0.0.1:18080"
		request.AddCookie(cookie)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		resp := recorder.Result()
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("向导模式不应注册正式路由 %s，状态码 = %d", path, resp.StatusCode)
		}
	}
}

func TestInitializationWizardShowsVaultCreationFailureAndAdvice(t *testing.T) {
	initializer := &stubInitializer{initializeErr: errors.New("磁盘没有写入权限")}
	handler, startup := newInitializationWizardForTest(t, initializer)
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()

	choice := wizardPage(t, handler, cookie, "/ui/")
	selected := wizardPost(t, handler, cookie, "/ui/init/role", hiddenInputValue(t, choice, "csrf_token"), url.Values{"role": {"standalone"}})
	selected.Body.Close()
	confirmation := wizardPage(t, handler, cookie, "/ui/init/standalone")
	created := wizardPost(t, handler, cookie, "/ui/init/standalone/create", hiddenInputValue(t, confirmation, "csrf_token"), nil)
	body, _ := io.ReadAll(created.Body)
	created.Body.Close()

	if created.StatusCode != http.StatusInternalServerError {
		t.Fatalf("创建失败状态码 = %d，页面：\n%s", created.StatusCode, body)
	}
	for _, want := range []string{"磁盘没有写入权限", "<code>sshmgr doctor</code>", "创建 vault"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("创建失败页应包含 %q：\n%s", want, body)
		}
	}
	if strings.Contains(string(body), "`") {
		t.Fatalf("创建失败页不应把命令的反引号原样显示：\n%s", body)
	}
}

func TestInitializationWizardStandaloneFinishRequiresCreatedVault(t *testing.T) {
	initializer := &stubInitializer{}
	handler, startup := newInitializationWizardForTest(t, initializer)
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()

	choice := wizardPage(t, handler, cookie, "/ui/")
	finished := wizardPost(t, handler, cookie, "/ui/init/standalone/finish", hiddenInputValue(t, choice, "csrf_token"), nil)
	finished.Body.Close()
	if finished.StatusCode != http.StatusSeeOther || finished.Header.Get("Location") != "/ui/init/standalone" {
		t.Fatalf("未建 vault 时提交完成应回到建 vault 步骤，状态码=%d 跳转=%q",
			finished.StatusCode, finished.Header.Get("Location"))
	}
	if initializer.initializedRole != "" {
		t.Fatalf("未建 vault 时不得切换正式页面，实际调用了初始化：%q", initializer.initializedRole)
	}

	root := wizardGet(t, handler, cookie, "/ui/")
	rootBody, _ := io.ReadAll(root.Body)
	root.Body.Close()
	if !strings.Contains(string(rootBody), "选择本机角色") {
		t.Fatalf("未建 vault 时应停留在向导，页面：\n%s", rootBody)
	}
}

func TestInitializationWizardResumesAtVaultCreation(t *testing.T) {
	initializer := &stubInitializer{
		snapshot: InitializationSnapshot{Role: InitializationRoleStandalone, Step: InitializationStepCreateVault},
	}
	handler, startup := newInitializationWizardForTest(t, initializer)
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()

	root := wizardGet(t, handler, cookie, "/ui/")
	root.Body.Close()
	if root.StatusCode != http.StatusSeeOther || root.Header.Get("Location") != "/ui/init/standalone" {
		t.Fatalf("续做应从创建 vault 开始，状态码=%d 跳转=%q", root.StatusCode, root.Header.Get("Location"))
	}
	if initializer.selectedRole != "" {
		t.Fatalf("续做不应重写角色，实际调用了选角色：%q", initializer.selectedRole)
	}

	confirmation := wizardPage(t, handler, cookie, "/ui/init/standalone")
	if !strings.Contains(confirmation, "创建 vault") {
		t.Fatalf("续做页应是创建 vault 确认页：\n%s", confirmation)
	}
}

func TestInitializationWizardChoosesServerWithoutWritingMachineState(t *testing.T) {
	initializer := &stubInitializer{}
	handler, startup := newInitializationWizardForTest(t, initializer)
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()

	choice := wizardPage(t, handler, cookie, "/ui/")
	selected := wizardPost(t, handler, cookie, "/ui/init/role", hiddenInputValue(t, choice, "csrf_token"), url.Values{"role": {"server"}})
	selected.Body.Close()
	if selected.StatusCode != http.StatusSeeOther || selected.Header.Get("Location") != "/ui/init/server" {
		t.Fatalf("选中心机应进入一条命令安装页，状态码=%d 跳转=%q", selected.StatusCode, selected.Header.Get("Location"))
	}
	if initializer.selectedRole != "" || initializer.initializedRole != "" {
		t.Fatalf("网页选择中心机时不应写角色或数据：选角色=%q 初始化=%q", initializer.selectedRole, initializer.initializedRole)
	}

	confirmation := wizardPage(t, handler, cookie, "/ui/init/server")
	for _, want := range []string{"把这台电脑设为中心机", "中心机要一直开着", "serve setup", "正在等待安装完成"} {
		if !strings.Contains(confirmation, want) {
			t.Fatalf("中心机安装页应包含 %q：\n%s", want, confirmation)
		}
	}
}

func TestInitializationWizardResumesServerAtVaultCreation(t *testing.T) {
	initializer := &stubInitializer{
		snapshot: InitializationSnapshot{Role: InitializationRoleServer, Step: InitializationStepCreateVault},
	}
	handler, startup := newInitializationWizardForTest(t, initializer)
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()

	root := wizardGet(t, handler, cookie, "/ui/")
	root.Body.Close()
	if root.StatusCode != http.StatusSeeOther || root.Header.Get("Location") != "/ui/init/server" {
		t.Fatalf("中心机续做应进入一条命令安装页，状态码=%d 跳转=%q", root.StatusCode, root.Header.Get("Location"))
	}
	if initializer.selectedRole != "" {
		t.Fatalf("权威端续做不应重写角色，实际调用了选角色：%q", initializer.selectedRole)
	}
}

func TestInitializationWizardLegacyServerStepURLsRedirectToSetupPage(t *testing.T) {
	initializer := &stubInitializer{result: InitializationResult{MasterKeyPath: "/tmp/authority.key"}}
	handler, startup := newInitializationWizardForTest(t, initializer)
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()

	for _, path := range []string{
		"/ui/init/server/vault", "/ui/init/server/vault/create",
		"/ui/init/server/password", "/ui/init/server/password/set", "/ui/init/server/install",
	} {
		response := wizardGet(t, handler, cookie, path)
		response.Body.Close()
		if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/ui/init/server" {
			t.Fatalf("旧网址 %s 应跳到新单页，状态码=%d 跳转=%q", path, response.StatusCode, response.Header.Get("Location"))
		}
	}
	if initializer.initializedRole != "" || initializer.password != "" {
		t.Fatalf("旧网址只应跳转，不应写数据：初始化=%q 口令=%q", initializer.initializedRole, initializer.password)
	}
}

func TestInitializationWizardResumesServerAtLaterSteps(t *testing.T) {
	tests := []struct {
		name string
		step InitializationStep
		path string
	}{
		{
			name: "缺管理密码时续做",
			step: InitializationStepSetAdminPassword,
			path: "/ui/init/server",
		},
		{
			name: "密码已设但中心机未运行时续做",
			step: InitializationStepInstallServe,
			path: "/ui/init/server",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			initializer := &stubInitializer{
				snapshot: InitializationSnapshot{Role: InitializationRoleServer, Step: test.step},
			}
			handler, startup := newInitializationWizardForTest(t, initializer)
			start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
			cookie := start.Cookies()[0]
			start.Body.Close()

			root := wizardGet(t, handler, cookie, "/ui/")
			root.Body.Close()
			if root.StatusCode != http.StatusSeeOther || root.Header.Get("Location") != test.path {
				t.Fatalf("中心机续做跳转错误，状态码=%d 地址=%q，应为 %q", root.StatusCode, root.Header.Get("Location"), test.path)
			}
			if initializer.selectedRole != "" || initializer.initializedRole != "" {
				t.Fatalf("续做不得重写角色或 vault：选角色=%q 初始化=%q", initializer.selectedRole, initializer.initializedRole)
			}
		})
	}
}

func TestInitializationWizardSetupPageRendersOperatingSystemCommand(t *testing.T) {
	tests := []struct {
		name            string
		operatingSystem string
		executablePath  string
		wantCommand     string
		wantNotice      string
	}{
		{
			name:            "Linux 显示 sudo 命令",
			operatingSystem: "linux",
			executablePath:  "/usr/local/bin/sshmgr",
			wantCommand:     "sudo '/usr/local/bin/sshmgr' serve setup",
			wantNotice:      "在终端里粘贴这条命令并按回车。需要输入这台电脑的开机密码",
		},
		{
			name:            "macOS 显示 sudo 命令",
			operatingSystem: "darwin",
			executablePath:  "/usr/local/bin/sshmgr",
			wantCommand:     "sudo '/usr/local/bin/sshmgr' serve setup",
			wantNotice:      "在终端里粘贴这条命令并按回车。需要输入这台电脑的开机密码",
		},
		{
			name:            "Windows 显示管理员终端命令",
			operatingSystem: "windows",
			executablePath:  `C:\Program Files\sshmgr.exe`,
			wantCommand:     `& "C:\Program Files\sshmgr.exe" serve setup`,
			wantNotice:      "先打开管理员终端：右键开始菜单，选择「终端（管理员）」。然后粘贴这条命令",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler, startup := newInitializationWizardForTestWithConfig(t, &stubInitializer{
				snapshot: InitializationSnapshot{Role: InitializationRoleServer, Step: InitializationStepInstallServe},
			}, func(config *Config) {
				config.InitializationOperatingSystem = test.operatingSystem
				config.InitializationExecutablePath = test.executablePath
			})
			start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
			cookie := start.Cookies()[0]
			start.Body.Close()

			page := html.UnescapeString(wizardPage(t, handler, cookie, "/ui/init/server"))
			for _, want := range []string{
				test.wantCommand, test.wantNotice,
				`id="server-setup-command"`, `data-copy-target="server-setup-command"`,
				`hx-get="/ui/init/server/probe"`, `hx-trigger="every 2s"`,
			} {
				if !strings.Contains(page, want) {
					t.Fatalf("安装页应包含 %q：\n%s", want, page)
				}
			}
			if test.operatingSystem == "windows" && strings.Contains(page, "sudo ") {
				t.Fatalf("Windows 安装命令不应使用 sudo：\n%s", page)
			}
		})
	}
}

func TestInitializationWizardPollsServeAndCompletesWithOrderedAddresses(t *testing.T) {
	completed := make(chan InitializationCompletion, 1)
	shutdown := make(chan struct{}, 1)
	initializer := &stubInitializer{
		serveAddresses: []string{"127.0.0.1", "192.0.2.10"},
		servePort:      7879,
	}
	handler, startup := newInitializationWizardForTestWithConfig(t, initializer, func(config *Config) {
		config.InitializationComplete = func(completion InitializationCompletion) {
			completed <- completion
		}
		config.RequestShutdown = func(ShutdownReason) { shutdown <- struct{}{} }
	})
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()

	waiting := wizardProbe(t, handler, cookie, false)
	waiting.Body.Close()
	if waiting.StatusCode != http.StatusNoContent {
		t.Fatalf("serve 未运行时轮询应保持页面，状态码=%d", waiting.StatusCode)
	}

	initializer.serveRunning = true
	detected := wizardProbe(t, handler, cookie, true)
	detected.Body.Close()
	if detected.StatusCode != http.StatusOK || detected.Header.Get("HX-Redirect") != "/ui/init/server/finish" {
		t.Fatalf("轮询发现 serve 后应进入完成页，状态码=%d 跳转=%q", detected.StatusCode, detected.Header.Get("HX-Redirect"))
	}

	finishPage := wizardPage(t, handler, cookie, "/ui/init/server/finish")
	for _, want := range []string{
		"中心机安装完成", `href="https://192.0.2.10:7879/ui/"`, "打开管理页面",
		"第一次打开时，浏览器会提示「连接不是私密连接」。这是正常的：中心机用的是自己生成的证书。点「高级」，再点「继续前往」。",
	} {
		if !strings.Contains(finishPage, want) {
			t.Fatalf("完成页应包含 %q：\n%s", want, finishPage)
		}
	}
	if strings.Contains(finishPage, "https://127.0.0.1:7879/ui/") {
		t.Fatalf("完成页的主按钮应优先使用局域网地址：\n%s", finishPage)
	}

	select {
	case completion := <-completed:
		if completion.Port != 7879 ||
			len(completion.Addresses) != 2 ||
			completion.Addresses[0] != "192.0.2.10" ||
			completion.Addresses[1] != "127.0.0.1" {
			t.Fatalf("完成事件地址排序错误：%+v", completion)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("完成页写完后应通知初始化完成")
	}
	select {
	case <-shutdown:
	case <-time.After(2 * time.Second):
		t.Fatal("完成页写完后应触发优雅退出")
	}
}

func TestInitializationWizardFinishDoesNotClaimLocalOnlyForProbedAddresses(t *testing.T) {
	handler, startup := newInitializationWizardForTest(t, &stubInitializer{
		serveRunning:   true,
		serveAddresses: []string{"127.0.0.1"},
		servePort:      7879,
	})
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()

	finishPage := wizardPage(t, handler, cookie, "/ui/init/server/finish")
	if strings.Contains(finishPage, "这个地址只允许这台电脑打开") {
		t.Fatalf("地址来自探测而不是已读取的监听设置时，不应断言只允许本机打开：\n%s", finishPage)
	}
}

func TestInitializationWizardHeadRequestsDoNotScheduleShutdown(t *testing.T) {
	shutdowns := make(chan struct{}, 2)
	handler, startup := newInitializationWizardForTestWithConfig(t, &stubInitializer{
		serveRunning:   true,
		serveAddresses: []string{"127.0.0.1"},
		servePort:      7879,
	}, func(config *Config) {
		config.RequestShutdown = func(ShutdownReason) { shutdowns <- struct{}{} }
		config.Sleep = func(time.Duration) {}
		config.InitializationComplete = func(InitializationCompletion) {}
	})
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()

	for _, path := range []string{"/ui/init/server/finish"} {
		request := httptest.NewRequest(http.MethodHead, path, nil)
		request.Host = "127.0.0.1:18080"
		request.AddCookie(cookie)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		response := recorder.Result()
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("HEAD %s 应渲染页面，状态码=%d", path, response.StatusCode)
		}
	}
	clientRedirect := wizardGet(t, handler, cookie, "/ui/init/client")
	clientRedirect.Body.Close()
	if clientRedirect.StatusCode != http.StatusSeeOther || clientRedirect.Header.Get("Location") != "/ui/join/" {
		t.Fatalf("旧客户端网址应跳转加入页，状态码=%d 跳转=%q",
			clientRedirect.StatusCode, clientRedirect.Header.Get("Location"))
	}
	select {
	case <-shutdowns:
		t.Fatal("HEAD 请求只渲染页面，不应排程进程退出")
	case <-time.After(150 * time.Millisecond):
	}
}

func TestInitializationWizardSchedulesShutdownAndCompletionOnlyOnce(t *testing.T) {
	var completions, shutdowns atomic.Int32
	delays := make(chan time.Duration, 4)
	handler, startup := newInitializationWizardForTestWithConfig(t, &stubInitializer{
		serveRunning:   true,
		serveAddresses: []string{"127.0.0.1"},
		servePort:      7879,
	}, func(config *Config) {
		config.InitializationComplete = func(InitializationCompletion) { completions.Add(1) }
		config.RequestShutdown = func(ShutdownReason) { shutdowns.Add(1) }
		config.Sleep = func(delay time.Duration) { delays <- delay }
	})
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()

	for i := 0; i < 2; i++ {
		response := wizardGet(t, handler, cookie, "/ui/init/server/finish")
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("第 %d 次打开完成页状态码=%d", i+1, response.StatusCode)
		}
	}
	waitForShutdownCount(t, &shutdowns, 1)
	select {
	case delay := <-delays:
		if delay <= 0 {
			t.Fatalf("完成页退出延迟应经注入的睡眠函数传入正数，实际 %v", delay)
		}
	default:
		t.Fatal("完成页退出延迟应经注入的睡眠函数传入，不应直接睡眠")
	}
	time.Sleep(150 * time.Millisecond)
	if got := completions.Load(); got != 1 {
		t.Fatalf("重复刷新完成页只应通知一次完成回调，实际 %d 次", got)
	}
	if got := shutdowns.Load(); got != 1 {
		t.Fatalf("重复刷新完成页只应排程一次退出，实际 %d 次", got)
	}
}

func TestInitializationWizardClientRouteDoesNotScheduleShutdown(t *testing.T) {
	var shutdowns atomic.Int32
	handler, startup := newInitializationWizardForTestWithConfig(t, &stubInitializer{}, func(config *Config) {
		config.RequestShutdown = func(ShutdownReason) { shutdowns.Add(1) }
		config.Sleep = func(time.Duration) {}
	})
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()

	for i := 0; i < 2; i++ {
		response := wizardGet(t, handler, cookie, "/ui/init/client")
		response.Body.Close()
		if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/ui/join/" {
			t.Fatalf("第 %d 次打开旧客户端网址状态码=%d 跳转=%q",
				i+1, response.StatusCode, response.Header.Get("Location"))
		}
	}
	time.Sleep(150 * time.Millisecond)
	if got := shutdowns.Load(); got != 0 {
		t.Fatalf("客户端加入流程不应触发进程退出，实际 %d 次", got)
	}
}

func waitForShutdownCount(t *testing.T, counter *atomic.Int32, want int32) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if counter.Load() >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待进程退出排程超时，实际 %d 次，应为 %d 次", counter.Load(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func wizardProbe(t *testing.T, handler http.Handler, cookie *http.Cookie, htmxRequest bool) *http.Response {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/ui/init/server/probe", nil)
	request.Host = "127.0.0.1:18080"
	request.AddCookie(cookie)
	if htmxRequest {
		request.Header.Set("HX-Request", "true")
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder.Result()
}

func wizardGet(t *testing.T, handler http.Handler, cookie *http.Cookie, path string) *http.Response {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Host = "127.0.0.1:18080"
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder.Result()
}

func TestInitializationWizardClientChoiceEntersJoinFlowWithoutShutdown(t *testing.T) {
	initializer := &stubInitializer{}
	var shutdowns atomic.Int32
	handler, startup := newInitializationWizardForTest(t, initializer, func(config *Config) {
		config.RequestShutdown = func(ShutdownReason) { shutdowns.Add(1) }
		config.Sleep = func(time.Duration) {}
	})
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()
	choice := wizardPage(t, handler, cookie, "/ui/")

	selected := wizardPost(t, handler, cookie, "/ui/init/role", hiddenInputValue(t, choice, "csrf_token"), url.Values{"role": {"client"}})
	selected.Body.Close()
	if selected.StatusCode != http.StatusSeeOther || selected.Header.Get("Location") != "/ui/join/" {
		t.Fatalf("选加入中心机应进入加入页，状态码=%d 跳转=%q", selected.StatusCode, selected.Header.Get("Location"))
	}

	response := wizardGet(t, handler, cookie, "/ui/init/client")
	response.Body.Close()
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/ui/join/" {
		t.Fatalf("旧客户端网址应跳转加入页，状态码=%d 跳转=%q", response.StatusCode, response.Header.Get("Location"))
	}
	if initializer.selectedRole != "" || initializer.initializedRole != "" {
		t.Fatalf("进入加入页不得改写本机状态：选角色=%q 初始化=%q", initializer.selectedRole, initializer.initializedRole)
	}
	if shutdowns.Load() != 0 {
		t.Fatalf("进入加入页不应触发进程退出，实际 %d 次", shutdowns.Load())
	}
}
