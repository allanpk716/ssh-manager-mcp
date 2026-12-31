package webui

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type stubJoiner struct {
	defaultName  string
	centers      []JoinCenter
	start        JoinStart
	status       JoinStatus
	confirmCalls int
	cancelCalls  int
	confirmErr   error
	cancelErr    error
	needsReplace bool
}

func (s *stubJoiner) DefaultComputerName() string {
	if s.defaultName != "" {
		return s.defaultName
	}
	return "my-computer"
}

func (s *stubJoiner) SearchCenters(*http.Request) ([]JoinCenter, error) {
	return s.centers, nil
}

func (s *stubJoiner) StartJoin(request JoinStart) (JoinStatus, error) {
	s.start = request
	if !strings.Contains(request.Address, "#sha256:") {
		return JoinStatus{}, errors.New("join address has no certificate fingerprint")
	}
	if s.needsReplace && !request.ReplaceOld {
		s.status = JoinStatus{
			Phase: JoinPhaseNeedsReplace, ComputerName: request.ComputerName,
			CenterAddress: request.Address, NeedsReplace: true,
		}
		return s.status, nil
	}
	s.status = JoinStatus{
		Phase: JoinPhaseWaiting, ComputerName: request.ComputerName,
		CenterAddress: "https://192.0.2.10:7878", SAS: "482913",
		ExpiresAt: time.Now().Add(10 * time.Minute),
	}
	return s.status, nil
}

func (s *stubJoiner) JoinStatus() JoinStatus { return s.status }

func (s *stubJoiner) ConfirmJoin() (JoinStatus, error) {
	s.confirmCalls++
	if s.confirmErr != nil {
		return s.status, s.confirmErr
	}
	s.status = JoinStatus{
		Phase: JoinPhaseComplete, ComputerName: s.status.ComputerName,
		CenterAddress: s.status.CenterAddress, Finished: true,
	}
	return s.status, nil
}

func (s *stubJoiner) CancelJoin() error {
	s.cancelCalls++
	return s.cancelErr
}

type stubPairTokenSource struct {
	token string
	err   error
}

func (s stubPairTokenSource) PairProjectToken(string) (string, error) {
	return s.token, s.err
}

func TestJoinWizardFlowSearchesConfirmsAndSwitchesSession(t *testing.T) {
	joiner := &stubJoiner{centers: []JoinCenter{{
		Name:    "办公室中心机",
		Address: "https://192.0.2.10:7878#sha256:" + strings.Repeat("a", 64),
	}}}
	clientConfig := &Config{
		Role: RoleClient, Port: 18080,
		Servers: &stubServerSource{rows: []ServerRow{{ID: "srv-1", Name: "web"}}},
		Ops:     &stubOpsStore{},
		AssistantSetup: &stubAssistantSetup{tools: []AssistantTool{
			{ID: "codex", Name: "Codex", Detected: true, SupportsAutoConfigure: true},
		}},
		AssistantExecutablePath: "/opt/sshmgr",
		PairProjectTokenSource:  stubPairTokenSource{token: "pair-token"},
	}
	handler, startup := newInitializationWizardForTestWithConfig(t, &stubInitializer{}, func(config *Config) {
		config.Joiner = joiner
		config.Log = func(format string, arguments ...any) {
			t.Logf(format, arguments...)
		}
		config.InitializationClientConfig = clientConfig
	})
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()

	page := wizardPage(t, handler, cookie, joinPath)
	for _, want := range []string{
		"加入中心机", "这台电脑叫什么", "my-computer", "正在找中心机…",
		"手动填写加入地址", "申请加入", `hx-trigger="load"`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("加入页应包含 %q：\n%s", want, page)
		}
	}

	joinAddress := "https://192.0.2.10:7878#sha256:" + strings.Repeat("a", 64)
	wrongToken := wizardPost(t, handler, cookie, joinStartPath, "wrong-token", url.Values{
		"name": {"office-laptop"}, "manual_address": {joinAddress},
	})
	wrongToken.Body.Close()
	if wrongToken.StatusCode != http.StatusForbidden {
		t.Fatalf("防跨站请求伪造令牌错误时状态码=%d", wrongToken.StatusCode)
	}

	search := httptest.NewRequest(http.MethodGet, joinSearchPath, nil)
	search.Host = "127.0.0.1:18080"
	search.Header.Set("HX-Request", "true")
	search.AddCookie(cookie)
	searchRecorder := httptest.NewRecorder()
	handler.ServeHTTP(searchRecorder, search)
	searchBody := readBody(t, searchRecorder.Result())
	for _, want := range []string{"办公室中心机", "192.0.2.10:7878", "再找一次"} {
		if !strings.Contains(searchBody, want) {
			t.Fatalf("搜索结果应包含 %q：\n%s", want, searchBody)
		}
	}
	if strings.Contains(searchBody, "<html") {
		t.Fatalf("htmx 搜索结果应是片段：\n%s", searchBody)
	}

	started := wizardPost(t, handler, cookie, joinStartPath, hiddenInputValue(t, page, "csrf_token"), url.Values{
		"name": {"office-laptop"}, "manual_address": {joinAddress},
	})
	if started.StatusCode != http.StatusSeeOther || started.Header.Get("Location") != joinWaitingPath {
		t.Fatalf("申请加入状态码=%d 跳转=%q", started.StatusCode, started.Header.Get("Location"))
	}
	started.Body.Close()
	if joiner.start.ComputerName != "office-laptop" || joiner.start.Address != joinAddress {
		t.Fatalf("Joiner 收到的申请不符：%#v", joiner.start)
	}

	waiting := wizardPage(t, handler, cookie, joinWaitingPath)
	for _, want := range []string{
		"482 913", "office-laptop", "https://192.0.2.10:7878",
		"请到中心机的管理页面打开「电脑」", "剩余", `hx-trigger="every 2s"`, "取消",
	} {
		if !strings.Contains(waiting, want) {
			t.Fatalf("等待页应包含 %q：\n%s", want, waiting)
		}
	}
	if strings.Contains(waiting, "pair-token") || strings.Contains(waiting, "device-code") {
		t.Fatalf("等待页不得显示项目令牌或设备码：\n%s", waiting)
	}

	joiner.status.Phase = JoinPhaseApproved
	confirmed := wizardPost(t, handler, cookie, joinConfirmPath, hiddenInputValue(t, waiting, "csrf_token"), nil)
	if confirmed.StatusCode != http.StatusSeeOther || confirmed.Header.Get("Location") != "/ui/assistants/new?joined=1" {
		t.Fatalf("确认状态码=%d 跳转=%q", confirmed.StatusCode, confirmed.Header.Get("Location"))
	}
	confirmed.Body.Close()
	if joiner.confirmCalls != 1 {
		t.Fatalf("确认调用次数=%d", joiner.confirmCalls)
	}

	home := wizardPage(t, handler, cookie, listPath)
	if !strings.Contains(home, "还差一步：连接 AI 助手") || strings.Contains(home, "选择本机角色") {
		t.Fatalf("加入后应切换到客户端主页：\n%s", home)
	}
}

func TestJoinSearchShowsHostAndPortButKeepsFingerprintInValue(t *testing.T) {
	fullAddress := "https://192.0.2.10:7878#sha256:" + strings.Repeat("a", 64)
	joiner := &stubJoiner{centers: []JoinCenter{{
		Name: "办公室中心机", Address: fullAddress, DisplayAddress: "192.0.2.10:7878",
	}}}
	handler, startup := newInitializationWizardForTestWithConfig(t, &stubInitializer{}, func(config *Config) {
		config.Joiner = joiner
		config.InitializationClientConfig = &Config{
			Role: RoleClient, Port: 18080, Servers: &stubServerSource{}, Ops: &stubOpsStore{},
		}
	})
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()
	page := wizardPage(t, handler, cookie, joinSearchPath)
	if !strings.Contains(page, "办公室中心机") || !strings.Contains(page, "192.0.2.10:7878") {
		t.Fatalf("搜索结果应显示名称和主机端口：\n%s", page)
	}
	if strings.Count(page, fullAddress) != 1 {
		t.Fatalf("整串加入地址应只出现在表单值里，不应进入正文：%d 次\n%s", strings.Count(page, fullAddress), page)
	}
	if !strings.Contains(page, `value="`+fullAddress+`"`) {
		t.Fatalf("搜索结果的表单值仍应保留完整加入地址：\n%s", page)
	}
}

func TestJoinStatusStopsPollingAfterTerminalStates(t *testing.T) {
	joiner := &stubJoiner{}
	handler, startup := newInitializationWizardForTestWithConfig(t, &stubInitializer{}, func(config *Config) {
		config.Joiner = joiner
		config.InitializationClientConfig = &Config{
			Role: RoleClient, Port: 18080, Servers: &stubServerSource{}, Ops: &stubOpsStore{},
		}
	})
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()

	joiner.status = JoinStatus{Phase: JoinPhaseWaiting, SAS: "482913"}
	waiting := wizardPage(t, handler, cookie, joinStatusPath)
	if !strings.Contains(waiting, "等待中心机批准") || !strings.Contains(waiting, `hx-trigger="every 2s"`) {
		t.Fatalf("等待状态应显示标题并继续轮询：\n%s", waiting)
	}

	joiner.status = JoinStatus{Phase: JoinPhaseApproved, SAS: "482913"}
	approved := wizardPage(t, handler, cookie, joinStatusPath)
	if !strings.Contains(approved, "核对数字") || strings.Contains(approved, `hx-get="/ui/join/status"`) {
		t.Fatalf("批准状态应显示标题并停止轮询：\n%s", approved)
	}

	joiner.status = JoinStatus{
		Phase: JoinPhaseFailed, Failure: &JoinFailure{Kind: JoinFailureConnection},
	}
	failed := wizardPage(t, handler, cookie, joinStatusPath)
	if !strings.Contains(failed, "加入中心机失败") || strings.Contains(failed, `hx-get="/ui/join/status"`) {
		t.Fatalf("失败状态应显示标题并停止轮询：\n%s", failed)
	}
}

func TestJoinNameUsedFailureReturnsToNameField(t *testing.T) {
	joiner := &stubJoiner{}
	joiner.status = JoinStatus{
		Phase: JoinPhaseFailed, ComputerName: "used-name",
		Failure: &JoinFailure{Kind: JoinFailureNameUsed},
	}
	handler, startup := newInitializationWizardForTestWithConfig(t, &stubInitializer{}, func(config *Config) {
		config.Joiner = joiner
		config.InitializationClientConfig = &Config{
			Role: RoleClient, Port: 18080, Servers: &stubServerSource{}, Ops: &stubOpsStore{},
		}
	})
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()
	page := wizardPage(t, handler, cookie, joinPath+"?focus=name")
	if !strings.Contains(page, `value="used-name"`) || !strings.Contains(page, " autofocus") {
		t.Fatalf("名称被用后应回到第一步并聚焦名称框：\n%s", page)
	}
}

func TestJoinCancelDuringConfirmationIsRefused(t *testing.T) {
	joiner := &stubJoiner{
		cancelErr: errors.New("正在完成加入，请稍等"),
		status:    JoinStatus{Phase: JoinPhaseConfirming, ComputerName: "laptop"},
	}
	handler, startup := newInitializationWizardForTestWithConfig(t, &stubInitializer{}, func(config *Config) {
		config.Joiner = joiner
		config.InitializationClientConfig = &Config{
			Role: RoleClient, Port: 18080, Servers: &stubServerSource{}, Ops: &stubOpsStore{},
		}
	})
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()
	page := wizardPage(t, handler, cookie, joinWaitingPath)
	response := wizardPost(t, handler, cookie, joinCancelPath, hiddenInputValue(t, page, "csrf_token"), nil)
	body := readBody(t, response)
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(body, "正在完成，请稍等。") {
		t.Fatalf("确认阶段取消应被拒绝并说明原因，状态码=%d 页面：\n%s", response.StatusCode, body)
	}
}

func TestJoinWizardMissingFingerprintGetsPlainAdvice(t *testing.T) {
	joiner := &stubJoiner{}
	handler, startup := newInitializationWizardForTestWithConfig(t, &stubInitializer{}, func(config *Config) {
		config.Joiner = joiner
		config.Log = func(format string, arguments ...any) {
			t.Logf(format, arguments...)
		}
		config.InitializationClientConfig = &Config{
			Role: RoleClient, Port: 18080, Servers: &stubServerSource{}, Ops: &stubOpsStore{},
		}
	})
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()
	page := wizardPage(t, handler, cookie, joinPath)

	response := wizardPost(t, handler, cookie, joinStartPath, hiddenInputValue(t, page, "csrf_token"), url.Values{
		"name": {"laptop"}, "manual_address": {"https://192.0.2.10:7878"},
	})
	body := readBody(t, response)
	for _, want := range []string{"加入地址缺少证书指纹", "复制完整的一串", "#sha256:"} {
		if !strings.Contains(body, want) {
			t.Fatalf("缺少指纹错误应包含 %q：\n%s", want, body)
		}
	}
}

func TestJoinWizardExistingComputerNameRequiresReplacementConfirmation(t *testing.T) {
	joiner := &stubJoiner{needsReplace: true}
	handler, startup := newInitializationWizardForTestWithConfig(t, &stubInitializer{}, func(config *Config) {
		config.Joiner = joiner
		config.InitializationClientConfig = &Config{
			Role: RoleClient, Port: 18080, Servers: &stubServerSource{}, Ops: &stubOpsStore{},
		}
	})
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()
	page := wizardPage(t, handler, cookie, joinPath)
	joinAddress := "https://192.0.2.10:7878#sha256:" + strings.Repeat("a", 64)

	first := wizardPost(t, handler, cookie, joinStartPath, hiddenInputValue(t, page, "csrf_token"), url.Values{
		"name": {"laptop"}, "manual_address": {joinAddress},
	})
	body := readBody(t, first)
	for _, want := range []string{
		"继续会替换这台电脑上同名电脑的旧授权", "旧授权立即失效",
		`name="replace_old" value="1"`,
		`name="manual_address" value="` + joinAddress + `"`,
		`class="join-manual-address" open`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("重加入确认页应包含 %q：\n%s", want, body)
		}
	}

	second := wizardPost(t, handler, cookie, joinStartPath, hiddenInputValue(t, body, "csrf_token"), url.Values{
		"name": {"laptop"}, "manual_address": {joinAddress}, "replace_old": {"1"},
	})
	second.Body.Close()
	if second.StatusCode != http.StatusSeeOther || second.Header.Get("Location") != joinWaitingPath {
		t.Fatalf("确认替换后应进入等待页，状态码=%d 跳转=%q", second.StatusCode, second.Header.Get("Location"))
	}
	if !joiner.start.ReplaceOld {
		t.Fatalf("确认替换后应带替换标记：%#v", joiner.start)
	}
}

func TestJoinWaitingPageCoversClassifiedFailures(t *testing.T) {
	joiner := &stubJoiner{}
	handler, startup := newInitializationWizardForTestWithConfig(t, &stubInitializer{}, func(config *Config) {
		config.Joiner = joiner
		config.Log = func(format string, arguments ...any) {
			t.Logf(format, arguments...)
		}
		config.InitializationClientConfig = &Config{
			Role: RoleClient, Port: 18080, Servers: &stubServerSource{}, Ops: &stubOpsStore{},
		}
	})
	start := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := start.Cookies()[0]
	start.Body.Close()

	tests := []struct {
		kind JoinFailureKind
		want string
	}{
		{JoinFailureConnection, "防火墙"},
		{JoinFailureNameUsed, "换个名字再申请"},
		{JoinFailureEnded, "被拒绝或已经过期"},
		{JoinFailureTimeout, "10 分钟"},
		{JoinFailureFingerprint, "证书指纹不一致"},
		{JoinFailureMissingFingerpr, "缺少证书指纹"},
		{JoinFailureBusy, "太忙"},
		{JoinFailureWriteInterrupted, "最后一步中断"},
		{JoinFailureCanceled, "取消"},
		{JoinFailureOther, "技术细节"},
	}
	for _, test := range tests {
		joiner.status = JoinStatus{
			Phase: JoinPhaseFailed, ComputerName: "laptop", CenterAddress: "https://192.0.2.10:7878",
			Failure: &JoinFailure{Kind: test.kind, TechnicalDetail: "classified failure"},
		}
		page := wizardPage(t, handler, cookie, joinWaitingPath)
		if !strings.Contains(page, test.want) || !strings.Contains(page, "技术细节") {
			t.Fatalf("失败类型 %s 应显示 %q 和技术细节：\n%s", test.kind, test.want, page)
		}
	}
}

func readBody(t *testing.T, response *http.Response) string {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
