package cli

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"html"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"ssh-manager-mcp/internal/clientops"
	"ssh-manager-mcp/internal/joinaddress"
	"ssh-manager-mcp/internal/mcpserver"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

// joinEndToEndPairServer is a real pairing service on a random loopback port. It
// uses a real store, the real pairing HTTP handler, and a real TLS certificate;
// only the approval decision is driven by the test.
type joinEndToEndPairServer struct {
	baseURL string
	pin     string
	store   *store.Store
}

func newJoinEndToEndPairServer(t *testing.T, decide func(store.PendingPairing) string) *joinEndToEndPairServer {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "join-end-to-end"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	certificateDER, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(certificateDER)
	if err != nil {
		t.Fatal(err)
	}
	certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificateDER})
	privateKeyDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	privateKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateKeyDER})
	certificateDirectory := t.TempDir()
	certificatePath := filepath.Join(certificateDirectory, "cert.pem")
	privateKeyPath := filepath.Join(certificateDirectory, "key.pem")
	if err := os.WriteFile(certificatePath, certificatePEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(privateKeyPath, privateKeyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	masterKey, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	pairStore, err := store.Open(filepath.Join(t.TempDir(), "center.db"), masterKey)
	if err != nil {
		t.Fatal(err)
	}
	credentialID, err := pairStore.SetCredential(&models.Credential{Type: models.CredPassword, Secret: []byte("secret")})
	if err != nil {
		t.Fatal(err)
	}
	serverID, err := pairStore.AddServer(&models.Server{
		Name: "web", Host: "192.0.2.20", Port: 22, User: "deploy",
		AuthMethod: models.AuthPassword, CredentialID: credentialID,
	})
	if err != nil {
		t.Fatal(err)
	}
	profileID, err := pairStore.AddProfile("team-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := pairStore.GrantServers(profileID, []string{serverID}); err != nil {
		t.Fatal(err)
	}

	runner, err := mcpserver.NewServeRunner(pairStore)
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.LoadPairingSigner(certificatePath, privateKeyPath); err != nil {
		t.Fatal(err)
	}
	server := newUnstartedTLSServerForJoinTest(runner.HTTPHandler(), certificateDER, privateKey)
	t.Cleanup(server.Close)
	t.Cleanup(runner.Close)
	t.Cleanup(func() { _ = pairStore.Close() })

	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-done:
				return
			default:
			}
			rows, listErr := pairStore.ListPendingPairing()
			if listErr == nil {
				for index := range rows {
					if rows[index].State != "pending" {
						continue
					}
					switch decide(rows[index]) {
					case "approve":
						_, _ = pairStore.ApprovePairing(rows[index].ID, profileID)
					case "reject":
						_, _ = pairStore.RejectPairing(rows[index].ID)
					}
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
	}()
	return &joinEndToEndPairServer{baseURL: server.URL, pin: mcpserver.SPKIFingerprint(certificate), store: pairStore}
}

func newUnstartedTLSServerForJoinTest(handler http.Handler, certificateDER []byte, privateKey ed25519.PrivateKey) *httptest.Server {
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{certificateDER}, PrivateKey: privateKey}}}
	server.StartTLS()
	return server
}

func (s *joinEndToEndPairServer) joinAddress() string {
	return joinaddress.Format(s.baseURL, s.pin)
}

func approveEveryJoiningComputer(store.PendingPairing) string { return "approve" }
func rejectEveryJoiningComputer(store.PendingPairing) string  { return "reject" }

// joinEndToEndAssistantSetup records the configuration request. It does not execute
// an external AI tool command.
type joinEndToEndAssistantSetup struct {
	mutex    sync.Mutex
	requests []webui.AssistantSetupRequest
}

func (s *joinEndToEndAssistantSetup) DetectTools() ([]webui.AssistantTool, error) {
	return []webui.AssistantTool{
		{ID: "claude-code", Name: "Claude Code", SupportsAutoConfigure: true},
		{ID: "codex", Name: "Codex", Detected: true, SupportsAutoConfigure: true},
		{ID: "cursor", Name: "Cursor", Detected: true},
		{ID: "other", Name: "其他工具"},
	}, nil
}

func (s *joinEndToEndAssistantSetup) Configure(request webui.AssistantSetupRequest) (webui.AssistantSetupResult, error) {
	s.mutex.Lock()
	s.requests = append(s.requests, request)
	s.mutex.Unlock()
	return webui.AssistantSetupResult{Configured: true}, nil
}

func (s *joinEndToEndAssistantSetup) ManualGuide(request webui.AssistantSetupRequest) (webui.AssistantManualGuide, error) {
	arguments := append([]string(nil), request.CommandArguments...)
	if len(arguments) == 0 {
		arguments = []string{"mcp"}
	}
	return webui.AssistantManualGuide{
		Command: strings.Join(append([]string{
			"codex mcp add sshmgr --env SSHMGR_TOKEN=" + request.Token, "--", request.ExecutablePath,
		}, arguments...), " "),
		CommandName: "配置命令",
		CommandNote: "在终端运行。",
		ConfigPath:  "/tmp/.cursor/mcp.json",
		JSON:        `{"mcpServers":{"ssh-manager":{"command":"` + request.ExecutablePath + `","args":` + argumentsJSONForJoinTest(arguments) + `,"env":{"SSHMGR_TOKEN":"` + request.Token + `"}}}}`,
		JSONNote:    "把 JSON 中 ssh-manager 这一段放进工具的 MCP 服务器配置。",
	}, nil
}

func (s *joinEndToEndAssistantSetup) recordedRequests() []webui.AssistantSetupRequest {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return append([]webui.AssistantSetupRequest(nil), s.requests...)
}

func argumentsJSONForJoinTest(values []string) string {
	return `["` + strings.Join(values, `","`) + `"]`
}

type joinEndToEndBrowser struct {
	t      *testing.T
	client *http.Client
	base   string
	cookie *http.Cookie
}

func newJoinEndToEndBrowser(t *testing.T, startupURL *url.URL) *joinEndToEndBrowser {
	t.Helper()
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{DisableKeepAlives: true},
	}
	response, err := client.Get(startupURL.String())
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusSeeOther || len(response.Cookies()) != 1 {
		t.Fatalf("启动链接应换会话，状态码=%d cookie=%d 页面=%s", response.StatusCode, len(response.Cookies()), body)
	}
	return &joinEndToEndBrowser{t: t, client: client, base: "http://" + startupURL.Host, cookie: response.Cookies()[0]}
}

func (b *joinEndToEndBrowser) get(path string) (int, string) {
	b.t.Helper()
	request, err := http.NewRequest(http.MethodGet, b.base+path, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	request.AddCookie(b.cookie)
	response, err := b.client.Do(request)
	if err != nil {
		b.t.Fatal(err)
	}
	body := readJoinEndToEndBody(b.t, response)
	return response.StatusCode, body
}

func (b *joinEndToEndBrowser) post(path, csrfToken string, form url.Values) *http.Response {
	b.t.Helper()
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf_token", csrfToken)
	request, err := http.NewRequest(http.MethodPost, b.base+path, strings.NewReader(form.Encode()))
	if err != nil {
		b.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", b.base)
	request.AddCookie(b.cookie)
	response, err := b.client.Do(request)
	if err != nil {
		b.t.Fatal(err)
	}
	return response
}

func (b *joinEndToEndBrowser) postAndRead(path, csrfToken string, form url.Values) (int, string) {
	b.t.Helper()
	response := b.post(path, csrfToken, form)
	return response.StatusCode, readJoinEndToEndBody(b.t, response)
}

func readJoinEndToEndBody(t *testing.T, response *http.Response) string {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// joinFormValuesFromPage submits the join form exactly as a browser would:
// every rendered input value, including the backfilled join address.
func joinFormValuesFromPage(t *testing.T, page string) url.Values {
	t.Helper()
	values := url.Values{}
	tagPattern := regexp.MustCompile(`<input[^>]*>`)
	attributePattern := regexp.MustCompile(`(name|value)="([^"]*)"`)
	for _, tag := range tagPattern.FindAllString(page, -1) {
		var name, value string
		for _, attribute := range attributePattern.FindAllStringSubmatch(tag, -1) {
			switch attribute[1] {
			case "name":
				name = attribute[2]
			case "value":
				value = html.UnescapeString(attribute[2])
			}
		}
		if name != "" && name != "csrf_token" {
			values.Set(name, value)
		}
	}
	for _, required := range []string{"name", "manual_address", "replace_old"} {
		if values.Get(required) == "" {
			t.Fatalf("替换确认页缺少表单字段 %s：\n%s", required, page)
		}
	}
	return values
}

func prepareJoinEndToEndEnvironment(t *testing.T, setup *joinEndToEndAssistantSetup) {
	t.Helper()
	prepareUninitializedUIEnv(t)
	injectServeProbeIgnoredOnDefaultPort(t)
	t.Setenv("SSHMGR_VAULT_ROOT", t.TempDir())
	previousDiscover := clientUIDiscoverCenters
	clientUIDiscoverCenters = func() ([]clientops.Discovered, error) { return nil, nil }
	previousAssistantSetup := uiAssistantSetup
	uiAssistantSetup = func() webui.AssistantSetupStore { return setup }
	t.Cleanup(func() {
		clientUIDiscoverCenters = previousDiscover
		uiAssistantSetup = previousAssistantSetup
	})
}

func startJoinEndToEndUI(t *testing.T) (*joinEndToEndBrowser, func(t *testing.T) error) {
	t.Helper()
	urlChannel, _, _, finish := startUICommand(t, nil)
	startupURL := waitUIStartupURL(t, urlChannel)
	return newJoinEndToEndBrowser(t, startupURL), finish
}

func waitJoinEndToEndStatus(browser *joinEndToEndBrowser, want string) string {
	browser.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_, page := browser.get("/ui/join/waiting")
		if strings.Contains(page, want) {
			return page
		}
		if strings.Contains(page, "加入中心机失败") {
			browser.t.Fatalf("加入提前失败，等待 %q：\n%s", want, page)
		}
		time.Sleep(25 * time.Millisecond)
	}
	browser.t.Fatalf("等待加入状态 %q 超时", want)
	return ""
}

func waitJoinEndToEndStatusAny(browser *joinEndToEndBrowser, wants ...string) string {
	browser.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_, page := browser.get("/ui/join/waiting")
		for _, want := range wants {
			if strings.Contains(page, want) {
				return page
			}
		}
		if strings.Contains(page, "加入中心机失败") {
			browser.t.Fatalf("加入提前失败，等待 %v：\n%s", wants, page)
		}
		time.Sleep(25 * time.Millisecond)
	}
	browser.t.Fatalf("等待加入状态 %v 超时", wants)
	return ""
}

func readPairProjectTokenForJoinEndToEnd(t *testing.T, instance string) string {
	t.Helper()
	token, err := clientops.ReadPairProjectToken(instance)
	if err != nil {
		t.Fatalf("读取配对产物中的项目令牌失败：%v", err)
	}
	return token
}

func readPairArtifactTokenFromFile(t *testing.T, instance string) string {
	t.Helper()
	directory, _, _, _, err := clientops.CachePathsFor(instance)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := os.ReadFile(filepath.Join(directory, "pair."+instance+".mcp.json"))
	if err != nil {
		t.Fatalf("读取配对产物失败：%v", err)
	}
	var artifact struct {
		MCPServers map[string]struct {
			Env map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(blob, &artifact); err != nil {
		t.Fatalf("解析配对产物失败：%v", err)
	}
	server := artifact.MCPServers["ssh-manager"]
	if server.Env["SSHMGR_TOKEN"] == "" {
		t.Fatalf("配对产物缺少项目令牌：%s", blob)
	}
	return server.Env["SSHMGR_TOKEN"]
}

func TestUIJoinEndToEndFromRoleChoiceToAssistantAndHome(t *testing.T) {
	pairServer := newJoinEndToEndPairServer(t, approveEveryJoiningComputer)
	assistantSetup := &joinEndToEndAssistantSetup{}
	prepareJoinEndToEndEnvironment(t, assistantSetup)
	browser, finish := startJoinEndToEndUI(t)
	defer func() {
		if err := finish(t); err != nil {
			t.Fatalf("关闭 ui 命令失败：%v", err)
		}
	}()

	status, choice := browser.get("/ui/")
	if status != http.StatusOK || !strings.Contains(choice, "几台电脑一起用") {
		t.Fatalf("角色选择页状态码=%d 页面：\n%s", status, choice)
	}
	selectedResponse := browser.post("/ui/init/role", hiddenInputValueForUITest(t, choice), url.Values{"role": {"client"}})
	selectedBody := readJoinEndToEndBody(t, selectedResponse)
	if selectedResponse.StatusCode != http.StatusSeeOther || selectedResponse.Header.Get("Location") != "/ui/join/" {
		t.Fatalf("选择加入中心机应进入加入页，状态码=%d 跳转=%q 页面：\n%s", selectedResponse.StatusCode, selectedResponse.Header.Get("Location"), selectedBody)
	}

	joinStatus, joinPage := browser.get("/ui/join/")
	if joinStatus != http.StatusOK || !strings.Contains(joinPage, "加入中心机") {
		t.Fatalf("加入页状态码=%d 页面：\n%s", joinStatus, joinPage)
	}
	startedResponse := browser.post("/ui/join/start", hiddenInputValueForUITest(t, joinPage), url.Values{
		"name":           {"office-laptop"},
		"manual_address": {pairServer.joinAddress()},
	})
	startedBody := readJoinEndToEndBody(t, startedResponse)
	if startedResponse.StatusCode != http.StatusSeeOther || startedResponse.Header.Get("Location") != "/ui/join/waiting" {
		t.Fatalf("申请加入应进入等待页，状态码=%d 跳转=%q 页面：\n%s", startedResponse.StatusCode, startedResponse.Header.Get("Location"), startedBody)
	}

	waiting := waitJoinEndToEndStatus(browser, "中心机已经批准")
	confirmedResponse := browser.post("/ui/join/confirm", hiddenInputValueForUITest(t, waiting), nil)
	confirmedBody := readJoinEndToEndBody(t, confirmedResponse)
	confirmedResponse.Body.Close()
	if confirmedResponse.StatusCode != http.StatusSeeOther ||
		confirmedResponse.Header.Get("Location") != "/ui/assistants/new?joined=1" {
		t.Fatalf("确认数字应进入 AI 助手页，状态码=%d 跳转=%q 页面：\n%s", confirmedResponse.StatusCode, confirmedResponse.Header.Get("Location"), confirmedBody)
	}

	assistantStatus, assistantPage := browser.get("/ui/assistants/new?joined=1")
	if assistantStatus != http.StatusOK || !strings.Contains(assistantPage, "还差一步：连接 AI 助手") {
		t.Fatalf("加入后的 AI 助手页状态码=%d 页面：\n%s", assistantStatus, assistantPage)
	}
	for _, want := range []string{`data-auto-for="codex"`, "帮我自动写好配置", "Cursor"} {
		if !strings.Contains(assistantPage, want) {
			t.Fatalf("AI 助手页应包含 %q：\n%s", want, assistantPage)
		}
	}

	realToken := readPairArtifactTokenFromFile(t, "office-laptop")
	configuredStatus, configuredPage := browser.postAndRead("/ui/assistants/new", hiddenInputValueForUITest(t, assistantPage), url.Values{
		"tool": {"codex"}, "auto_configure": {"1"},
	})
	if configuredStatus != http.StatusOK || !strings.Contains(configuredPage, "Codex 已接好") {
		t.Fatalf("自动写配置结果页状态码=%d 页面：\n%s", configuredStatus, configuredPage)
	}
	requests := assistantSetup.recordedRequests()
	if len(requests) != 1 {
		t.Fatalf("自动配置调用次数=%d", len(requests))
	}
	if requests[0].Token != realToken || requests[0].Token != readPairProjectTokenForJoinEndToEnd(t, "office-laptop") {
		t.Fatalf("自动配置令牌应等于配对产物中的真实令牌：%#v", requests[0])
	}
	if strings.Join(requests[0].CommandArguments, " ") != "mcp --cache --instance office-laptop" {
		t.Fatalf("自动配置参数不符：%#v", requests[0])
	}

	completedResponse := browser.post("/ui/assistants/complete", hiddenInputValueForUITest(t, configuredPage), nil)
	completedBody := readJoinEndToEndBody(t, completedResponse)
	completedResponse.Body.Close()
	if completedResponse.StatusCode != http.StatusSeeOther || completedResponse.Header.Get("Location") != "/ui/" {
		t.Fatalf("完成 AI 助手配置应回主页，状态码=%d 跳转=%q 页面：\n%s", completedResponse.StatusCode, completedResponse.Header.Get("Location"), completedBody)
	}
	_, home := browser.get("/ui/")
	for _, want := range []string{
		"已加入中心机", "web", "让 AI 试一次", "列出我可以用的服务器",
		"看看 web 的磁盘还剩多少",
	} {
		if !strings.Contains(home, want) {
			t.Fatalf("加入并配置后的主页应包含 %q：\n%s", want, home)
		}
	}

	// The center administrator removes the old computer authorization before
	// the replacement request; the web flow still has to ask the user first.
	if err := pairServer.store.RevokeCacheToken("office-laptop"); err != nil {
		t.Fatalf("移除旧电脑授权失败：%v", err)
	}
	replacement, replacementBody := browser.postAndRead("/ui/join/start", hiddenInputValueForUITest(t, joinPage), url.Values{
		"name": {"office-laptop"}, "manual_address": {pairServer.joinAddress()},
	})
	if replacement != http.StatusOK || !strings.Contains(replacementBody, "继续会替换这台电脑上同名电脑的旧授权") {
		t.Fatalf("重名应先要求确认替换，状态码=%d 页面：\n%s", replacement, replacementBody)
	}
	// 走真实页面路径：用户看到替换确认后离开加入页，再从「加入中心机」
	// 页面回来，直接提交页面表单。表单必须回填带证书指纹的完整加入地址，
	// 否则手动地址会覆盖搜索结果并因缺少指纹被拒绝。
	confirmStatus, confirmPage := browser.get("/ui/join/")
	if confirmStatus != http.StatusOK || !strings.Contains(confirmPage, "继续会替换这台电脑上同名电脑的旧授权") {
		t.Fatalf("重新打开的加入页应保留替换确认，状态码=%d 页面：\n%s", confirmStatus, confirmPage)
	}
	if !strings.Contains(confirmPage, `value="`+pairServer.joinAddress()+`"`) {
		t.Fatalf("替换确认页应回填完整加入地址：\n%s", confirmPage)
	}
	replacedResponse := browser.post("/ui/join/start", hiddenInputValueForUITest(t, confirmPage), joinFormValuesFromPage(t, confirmPage))
	replacedBody := readJoinEndToEndBody(t, replacedResponse)
	replacedResponse.Body.Close()
	if replacedResponse.StatusCode != http.StatusSeeOther || replacedResponse.Header.Get("Location") != "/ui/join/waiting" {
		t.Fatalf("确认替换后应重新申请，状态码=%d 跳转=%q 页面：\n%s", replacedResponse.StatusCode, replacedResponse.Header.Get("Location"), replacedBody)
	}
	waiting = waitJoinEndToEndStatus(browser, "中心机已经批准")
	confirmed := browser.post("/ui/join/confirm", hiddenInputValueForUITest(t, waiting), nil)
	confirmedBody = readJoinEndToEndBody(t, confirmed)
	confirmed.Body.Close()
	if confirmed.StatusCode != http.StatusSeeOther || confirmed.Header.Get("Location") != "/ui/assistants/new?joined=1" {
		t.Fatalf("替换后的确认应成功，状态码=%d 跳转=%q 页面：\n%s", confirmed.StatusCode, confirmed.Header.Get("Location"), confirmedBody)
	}
}

func TestUIJoinCancelThenReapplySucceeds(t *testing.T) {
	pairServer := newJoinEndToEndPairServer(t, approveEveryJoiningComputer)
	assistantSetup := &joinEndToEndAssistantSetup{}
	prepareJoinEndToEndEnvironment(t, assistantSetup)
	browser, finish := startJoinEndToEndUI(t)
	defer func() {
		if err := finish(t); err != nil {
			t.Fatalf("关闭 ui 命令失败：%v", err)
		}
	}()

	_, choice := browser.get("/ui/")
	selected := browser.post("/ui/init/role", hiddenInputValueForUITest(t, choice), url.Values{"role": {"client"}})
	selectedBody := readJoinEndToEndBody(t, selected)
	selected.Body.Close()
	if selected.StatusCode != http.StatusSeeOther || selected.Header.Get("Location") != "/ui/join/" {
		t.Fatalf("选择加入中心机失败，状态码=%d 跳转=%q 页面：\n%s", selected.StatusCode, selected.Header.Get("Location"), selectedBody)
	}
	_, joinPage := browser.get("/ui/join/")
	joinAddress := pairServer.joinAddress()
	started := browser.post("/ui/join/start", hiddenInputValueForUITest(t, joinPage), url.Values{
		"name": {"cancel-laptop"}, "manual_address": {joinAddress},
	})
	startedBody := readJoinEndToEndBody(t, started)
	started.Body.Close()
	if started.StatusCode != http.StatusSeeOther || started.Header.Get("Location") != "/ui/join/waiting" {
		t.Fatalf("第一次申请应进入等待页，状态码=%d 跳转=%q 页面：\n%s", started.StatusCode, started.Header.Get("Location"), startedBody)
	}
	waiting := waitJoinEndToEndStatusAny(browser, "请核对这 6 位数字", "中心机已经批准")
	canceled := browser.post("/ui/join/cancel", hiddenInputValueForUITest(t, waiting), nil)
	canceledBody := readJoinEndToEndBody(t, canceled)
	canceled.Body.Close()
	if canceled.StatusCode != http.StatusSeeOther || canceled.Header.Get("Location") != "/ui/join/" {
		t.Fatalf("取消应回到加入页，状态码=%d 跳转=%q 页面：\n%s", canceled.StatusCode, canceled.Header.Get("Location"), canceledBody)
	}

	_, rejoinPage := browser.get("/ui/join/")
	reapplied := browser.post("/ui/join/start", hiddenInputValueForUITest(t, rejoinPage), url.Values{
		"name": {"cancel-laptop"}, "manual_address": {joinAddress},
	})
	reappliedBody := readJoinEndToEndBody(t, reapplied)
	reapplied.Body.Close()
	if reapplied.StatusCode != http.StatusSeeOther || reapplied.Header.Get("Location") != "/ui/join/waiting" {
		t.Fatalf("取消后重新申请应进入等待页，状态码=%d 跳转=%q 页面：\n%s", reapplied.StatusCode, reapplied.Header.Get("Location"), reappliedBody)
	}
	waiting = waitJoinEndToEndStatus(browser, "中心机已经批准")
	if strings.Contains(waiting, "这次申请已经取消") {
		t.Fatalf("新申请不应被旧协程覆盖为取消状态：\n%s", waiting)
	}
	confirmed := browser.post("/ui/join/confirm", hiddenInputValueForUITest(t, waiting), nil)
	confirmedBody := readJoinEndToEndBody(t, confirmed)
	confirmed.Body.Close()
	if confirmed.StatusCode != http.StatusSeeOther || confirmed.Header.Get("Location") != "/ui/assistants/new?joined=1" {
		t.Fatalf("重新申请后的确认应成功，状态码=%d 跳转=%q 页面：\n%s", confirmed.StatusCode, confirmed.Header.Get("Location"), confirmedBody)
	}
}

func TestUIJoinRejectedShowsPlainFailure(t *testing.T) {
	pairServer := newJoinEndToEndPairServer(t, rejectEveryJoiningComputer)
	prepareJoinEndToEndEnvironment(t, &joinEndToEndAssistantSetup{})
	browser, finish := startJoinEndToEndUI(t)
	defer func() {
		if err := finish(t); err != nil {
			t.Fatalf("关闭 ui 命令失败：%v", err)
		}
	}()

	_, choice := browser.get("/ui/")
	selected := browser.post("/ui/init/role", hiddenInputValueForUITest(t, choice), url.Values{"role": {"client"}})
	selected.Body.Close()
	if selected.StatusCode != http.StatusSeeOther {
		t.Fatalf("选择加入中心机状态码=%d", selected.StatusCode)
	}
	_, joinPage := browser.get("/ui/join/")
	started := browser.post("/ui/join/start", hiddenInputValueForUITest(t, joinPage), url.Values{
		"name": {"rejected-laptop"}, "manual_address": {pairServer.joinAddress()},
	})
	startedBody := readJoinEndToEndBody(t, started)
	started.Body.Close()
	if started.StatusCode != http.StatusSeeOther || started.Header.Get("Location") != "/ui/join/waiting" {
		t.Fatalf("申请加入应进入等待页，状态码=%d 跳转=%q 页面：\n%s", started.StatusCode, started.Header.Get("Location"), startedBody)
	}
	failed := waitJoinEndToEndStatusForFailure(browser)
	for _, want := range []string{"被拒绝或已经过期", "重新申请加入", "技术细节"} {
		if !strings.Contains(failed, want) {
			t.Fatalf("被拒绝页面应包含 %q：\n%s", want, failed)
		}
	}
}

func waitJoinEndToEndStatusForFailure(browser *joinEndToEndBrowser) string {
	browser.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_, page := browser.get("/ui/join/waiting")
		if strings.Contains(page, "加入中心机失败") {
			return page
		}
		time.Sleep(25 * time.Millisecond)
	}
	browser.t.Fatal("等待加入失败状态超时")
	return ""
}
