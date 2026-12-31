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

func TestStandaloneOpsUpgradeServerShowsCommandAndWaitsForCompletion(t *testing.T) {
	initializer := &upgradeServerInitializer{port: 7879}
	shutdown := make(chan struct{}, 1)
	handler, startup, err := New(Config{
		Role:                          RoleStandalone,
		Servers:                       &stubServerSource{rows: []ServerRow{{ID: "srv-1", Name: "web"}}},
		Access:                        &nextStepAccessStore{},
		MachineInit:                   initializer,
		RequestShutdown:               func(ShutdownReason) { shutdown <- struct{}{} },
		Sleep:                         func(time.Duration) {},
		Port:                          18080,
		InitializationOperatingSystem: "linux",
		InitializationExecutablePath:  "/usr/local/bin/sshmgr",
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	page := doGetWithCookie(t, handler, cookie, opsUpgradeServerPath)
	pageBody := readResponseBody(t, page)
	if page.StatusCode != http.StatusOK {
		t.Fatalf("共用服务器页状态码 = %d，应为 200：\n%s", page.StatusCode, pageBody)
	}
	pageText := html.UnescapeString(pageBody)
	for _, want := range []string{
		"让多台电脑共用这份服务器", "它要一直开着", "sudo '/usr/local/bin/sshmgr' serve setup",
		`id="ops-upgrade-server-command"`, `data-copy-target="ops-upgrade-server-command"`,
		`hx-get="/ui/ops/upgrade-server/probe"`, `hx-trigger="every 2s"`, "正在等待安装完成",
	} {
		if !strings.Contains(pageText, want) {
			t.Fatalf("共用服务器页应包含 %q：\n%s", want, pageBody)
		}
	}
	if initializer.calls != 0 {
		t.Fatalf("打开页面不应写本机状态，实际调用探测 %d 次", initializer.calls)
	}

	waiting := doGetWithCookie(t, handler, cookie, opsUpgradeServerProbePath)
	waiting.Body.Close()
	if waiting.StatusCode != http.StatusNoContent {
		t.Fatalf("中心机未运行时轮询应保持页面，状态码 = %d", waiting.StatusCode)
	}

	initializer.running = true
	initializer.addresses = []string{"127.0.0.1", "192.0.2.10"}
	detected := htmxGetWithCookie(t, handler, cookie, opsUpgradeServerProbePath)
	if detected.StatusCode != http.StatusOK || detected.Header.Get("HX-Redirect") != opsUpgradeServerFinishPath {
		t.Fatalf("轮询发现中心机后应进入完成页，状态码=%d 跳转=%q", detected.StatusCode, detected.Header.Get("HX-Redirect"))
	}
	detected.Body.Close()

	finish := doGetWithCookie(t, handler, cookie, opsUpgradeServerFinishPath)
	finishBody := readResponseBody(t, finish)
	if finish.StatusCode != http.StatusOK {
		t.Fatalf("完成页状态码 = %d，应为 200：\n%s", finish.StatusCode, finishBody)
	}
	for _, want := range []string{
		"已经可以多台电脑共用", `href="https://192.0.2.10:7879/ui/"`, "打开管理页面",
		"第一次打开时，浏览器会提示「连接不是私密连接」。这是正常的：中心机用的是自己生成的证书。点「高级」，再点「继续前往」。",
	} {
		if !strings.Contains(finishBody, want) {
			t.Fatalf("完成页应包含 %q：\n%s", want, finishBody)
		}
	}

	select {
	case <-shutdown:
	case <-time.After(2 * time.Second):
		t.Fatal("完成页返回后应触发 Web UI 退出")
	}
}

func TestOpsUpgradeServerLegacyConfirmRedirectsAndDoesNotWrite(t *testing.T) {
	initializer := &upgradeServerInitializer{}
	handler, startup, err := New(Config{
		Role:        RoleStandalone,
		Servers:     &stubServerSource{},
		Access:      &stubAccessStore{},
		MachineInit: initializer,
		Port:        18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	pageBody := readResponseBody(t, doGetWithCookie(t, handler, cookie, opsUpgradeServerPath))
	match := regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)"`).FindStringSubmatch(pageBody)
	if match == nil {
		t.Fatalf("页面应带防跨站请求伪造令牌：\n%s", pageBody)
	}
	response := postAccessWrite(t, handler, cookie, opsUpgradeServerConfirmPath, url.Values{},
		"http://127.0.0.1:18080", match[1])
	responseBody := readResponseBody(t, response)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != opsUpgradeServerPath {
		t.Fatalf("旧确认网址应跳到新单页，状态码=%d 跳转=%q 页面：\n%s", response.StatusCode, response.Header.Get("Location"), responseBody)
	}
	if initializer.calls != 0 {
		t.Fatalf("旧确认网址不应写本机状态，实际调用 %d 次", initializer.calls)
	}
}

func TestOpsUpgradeServerRouteAndEntryOnlyForStandalone(t *testing.T) {
	client, clientStartup, err := New(Config{
		Role:        RoleClient,
		Servers:     &stubServerSource{},
		MachineInit: &upgradeServerInitializer{},
		Port:        18080,
	})
	if err != nil {
		t.Fatalf("构造客户端 Web UI 失败：%v", err)
	}
	clientSession := exchangeStartupToken(t, client, clientStartup.URL("127.0.0.1:18080"))
	clientCookie := clientSession.Cookies()[0]
	clientSession.Body.Close()
	clientHome := readResponseBody(t, doGetWithCookie(t, client, clientCookie, "/ui/"))
	if strings.Contains(clientHome, "让多台电脑共用这份服务器") {
		t.Fatalf("客户端不应显示共用服务器入口：\n%s", clientHome)
	}
	clientRoute := doGetWithCookie(t, client, clientCookie, opsUpgradeServerPath)
	clientRoute.Body.Close()
	if clientRoute.StatusCode != http.StatusNotFound {
		t.Fatalf("客户端访问共用服务器路由状态码 = %d，应为 404", clientRoute.StatusCode)
	}

	authority, _, err := NewAuthority(Config{
		Role:         RoleServer,
		Servers:      &stubServerSource{},
		Access:       &stubAccessStore{},
		Auth:         &fakeAuthorityAuth{passwordSet: true, password: "correct-password"},
		MachineInit:  &upgradeServerInitializer{},
		AllowedHosts: []string{"127.0.0.1"},
		Port:         7879,
	})
	if err != nil {
		t.Fatalf("构造权威端 Web UI 失败：%v", err)
	}
	authorityCookie := authoritySuccessfulLogin(t, authority, "127.0.0.1:7879", "correct-password")
	authorityHome := readResponseBody(t, authorityGet(t, authority, "127.0.0.1:7879", "/ui/", authorityCookie))
	if strings.Contains(authorityHome, "让多台电脑共用这份服务器") {
		t.Fatalf("权威端不应显示共用服务器入口：\n%s", authorityHome)
	}
	authorityRoute := authorityGet(t, authority, "127.0.0.1:7879", opsUpgradeServerPath, authorityCookie)
	authorityRoute.Body.Close()
	if authorityRoute.StatusCode != http.StatusNotFound {
		t.Fatalf("权威端访问共用服务器路由状态码 = %d，应为 404", authorityRoute.StatusCode)
	}
}

func TestStandaloneOpsAuditPageShowsUpgradeServerEntry(t *testing.T) {
	handler, startup, err := New(Config{
		Role:        RoleStandalone,
		Servers:     &stubServerSource{},
		Access:      &stubAccessStore{},
		Ops:         &stubOpsStore{},
		MachineInit: &upgradeServerInitializer{},
		Port:        18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	page := readResponseBody(t, doGetWithCookie(t, handler, cookie, opsAuditPath))
	if !strings.Contains(page, `id="ops-upgrade-server-entry"`) ||
		!strings.Contains(page, `href="/ui/ops/upgrade-server"`) ||
		!strings.Contains(page, "让多台电脑共用这份服务器") {
		t.Fatalf("单机运维页应提供共用服务器入口：\n%s", page)
	}
}

type upgradeServerInitializer struct {
	calls     int
	running   bool
	addresses []string
	port      int
	needs     bool
}

func (s *upgradeServerInitializer) ProbeServeWebUI() (ServeWebUIProbe, error) {
	s.calls++
	return ServeWebUIProbe{
		Running: s.running, Addresses: s.addresses, Port: s.port, NeedsManualListen: s.needs,
	}, nil
}

func htmxGetWithCookie(t *testing.T, handler http.Handler, cookie *http.Cookie, path string) *http.Response {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Host = "127.0.0.1:18080"
	request.AddCookie(cookie)
	request.Header.Set("HX-Request", "true")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder.Result()
}
