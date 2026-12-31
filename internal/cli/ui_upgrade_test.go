package cli

import (
	"bytes"
	"crypto/sha256"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/access"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

func TestUICommandStandaloneProvidesUpgradeServerPage(t *testing.T) {
	createVaultStore(t)
	urlCh, _, _, finish := startUICommand(t, nil)
	startupURL := waitUIStartupURL(t, urlCh)

	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{DisableKeepAlives: true},
	}
	startupResponse, err := noRedirect.Get(startupURL.String())
	if err != nil {
		t.Fatalf("访问启动网址失败：%v", err)
	}
	startupResponse.Body.Close()
	if startupResponse.StatusCode != http.StatusSeeOther || len(startupResponse.Cookies()) == 0 {
		t.Fatalf("启动网址应换取会话，状态码=%d cookie=%d", startupResponse.StatusCode, len(startupResponse.Cookies()))
	}

	upgradeRequest, err := http.NewRequest(http.MethodGet, "http://"+startupURL.Host+"/ui/ops/upgrade-server", nil)
	if err != nil {
		t.Fatal(err)
	}
	upgradeRequest.AddCookie(startupResponse.Cookies()[0])
	upgradeResponse, err := noRedirect.Do(upgradeRequest)
	if err != nil {
		t.Fatalf("访问共用服务器页失败：%v", err)
	}
	upgradeBody, _ := io.ReadAll(upgradeResponse.Body)
	upgradeResponse.Body.Close()
	if upgradeResponse.StatusCode != http.StatusOK || !strings.Contains(string(upgradeBody), "让多台电脑共用这份服务器") {
		t.Fatalf("单机应提供共用服务器页，状态码=%d 页面：\n%s", upgradeResponse.StatusCode, upgradeBody)
	}
	for _, want := range []string{"serve setup", `id="ops-upgrade-server-command"`, `hx-get="/ui/ops/upgrade-server/probe"`} {
		if !strings.Contains(string(upgradeBody), want) {
			t.Fatalf("共用服务器页应包含 %q：\n%s", want, upgradeBody)
		}
	}
	if !regexp.MustCompile(`<meta name="csrf-token" content="[^"]+"`).Match(upgradeBody) {
		t.Fatalf("共用服务器页应包含防跨站请求伪造令牌：\n%s", upgradeBody)
	}
	if strings.Contains(string(upgradeBody), `name="confirm"`) {
		t.Fatalf("共用服务器页不应再提供网页写入表单：\n%s", upgradeBody)
	}

	if err := finish(t); err != nil {
		t.Fatalf("ui 命令退出失败：%v", err)
	}
}

func TestUICommandUpgradeServerWaitsForServiceAndDoesNotWriteMachineState(t *testing.T) {
	dbPath, masterKey := withCliStoreEnv(t)
	st, err := store.Open(dbPath, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddServer(&models.Server{Name: "web", User: "root", Host: "192.0.2.10", Port: 22}); err != nil {
		t.Fatal(err)
	}
	accessManager := access.New(st)
	profileID, err := accessManager.AddProfile("运维", access.CLISource())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accessManager.AddProject("agent", profileID, access.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := roles.Save(roles.State{Role: roles.RoleStandalone, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	databaseBefore, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}

	initializer := &uiUpgradeInitializer{}
	previous := uiStandaloneInitializer
	uiStandaloneInitializer = initializer
	t.Cleanup(func() { uiStandaloneInitializer = previous })

	urlCh := make(chan string, 1)
	prevOpenBrowser := uiOpenBrowser
	uiOpenBrowser = func(startupURL string) error {
		urlCh <- startupURL
		return nil
	}
	t.Cleanup(func() { uiOpenBrowser = prevOpenBrowser })
	root := NewRootCmd()
	stdout := &bytes.Buffer{}
	stderr := &bytes.Buffer{}
	stdinReader, stdinWriter := io.Pipe()
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetIn(stdinReader)
	root.SetArgs([]string{"ui"})
	commandErr := make(chan error, 1)
	go func() { commandErr <- root.Execute() }()
	t.Cleanup(func() { _ = stdinWriter.Close() })

	startupURL := waitUIStartupURL(t, urlCh).String()
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{DisableKeepAlives: true},
	}
	startupResponse, err := client.Get(startupURL)
	if err != nil {
		t.Fatalf("访问启动网址失败：%v", err)
	}
	startupResponse.Body.Close()
	if startupResponse.StatusCode != http.StatusSeeOther || len(startupResponse.Cookies()) == 0 {
		t.Fatalf("启动网址应换取会话，状态码=%d cookie=%d", startupResponse.StatusCode, len(startupResponse.Cookies()))
	}

	initializer.running = true
	initializer.addresses = []string{"127.0.0.1", "192.0.2.10"}
	initializer.port = 7879
	startup, err := url.Parse(startupURL)
	if err != nil {
		t.Fatal(err)
	}
	finishRequest, err := http.NewRequest(http.MethodGet, "http://"+startup.Host+"/ui/ops/upgrade-server/finish", nil)
	if err != nil {
		t.Fatal(err)
	}
	finishRequest.AddCookie(startupResponse.Cookies()[0])
	finishResponse, err := client.Do(finishRequest)
	if err != nil {
		t.Fatalf("访问完成页失败：%v", err)
	}
	finishBody, _ := io.ReadAll(finishResponse.Body)
	finishResponse.Body.Close()
	if finishResponse.StatusCode != http.StatusOK ||
		!strings.Contains(string(finishBody), "已经可以多台电脑共用") ||
		!strings.Contains(string(finishBody), `href="https://192.0.2.10:7879/ui/"`) {
		t.Fatalf("共用服务器完成页状态码=%d，页面：\n%s", finishResponse.StatusCode, finishBody)
	}

	select {
	case err := <-commandErr:
		if err != nil {
			t.Fatalf("中心机运行后 ui 命令应成功退出：%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("共用服务器完成页返回后 ui 命令应自行退出")
	}
	_ = stdinReader.Close()

	state, err := roles.Load()
	if err != nil {
		t.Fatal(err)
	}
	if state == nil || state.Role != roles.RoleStandalone || !state.SetupComplete {
		t.Fatalf("网页等待安装时不应改写角色文件，实际 %+v", state)
	}
	databaseAfter, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(databaseBefore) != sha256.Sum256(databaseAfter) {
		t.Fatal("网页等待安装时不应修改加密存储数据库文件")
	}
}

type uiUpgradeInitializer struct {
	running   bool
	addresses []string
	port      int
	needs     bool
}

func (s *uiUpgradeInitializer) ProbeServeWebUI() (webui.ServeWebUIProbe, error) {
	return webui.ServeWebUIProbe{
		Running: s.running, Addresses: s.addresses, Port: s.port, NeedsManualListen: s.needs,
	}, nil
}
