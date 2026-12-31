package webui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type emptyServerPagesTopologySource struct{}

func (emptyServerPagesTopologySource) Topology(string, string) (*TopologyData, error) {
	return &TopologyData{}, nil
}

func newServerPagesAuthority(
	t *testing.T, servers ServerSource, access AccessStore,
) (http.Handler, *fakeAuthorityAuth) {
	t.Helper()
	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password", now: time.Unix(1800000000, 0)}
	handler, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: servers, Access: access, Auth: auth,
		AllowedHosts: []string{"192.0.2.50"}, Port: 7879,
		Now: func() time.Time { return auth.now },
	})
	if err != nil {
		t.Fatalf("构造中心机 Web UI 失败：%v", err)
	}
	return handler, auth
}

func TestClientJoinPageShowsStepsAddressAndPollingRequests(t *testing.T) {
	store := pairingTestStore()
	handler, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: &stubServerSource{rows: []ServerRow{{ID: "srv-web", Name: "web-1"}}},
		Access: store, Auth: &fakeAuthorityAuth{passwordSet: true, password: "correct-password"},
		AllowedHosts: []string{"192.0.2.50"}, Port: 7879,
		CertificateFingerprint: "sha256:abcdef", ServePort: 8443,
		ServeAddresses: []string{"192.0.2.50", "10.0.0.2"}, ServeLoopbackOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")

	page := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/join", cookie)
	body := readResponseBody(t, page)
	for _, want := range []string{
		"<h1>让一台电脑加入</h1>", "下载 sshmgr", "选择「加入已有的中心机」", "回到这里批准",
		"https://github.com/allanpk716/ssh-manager-mcp/releases/latest",
		"https://192.0.2.50:8443#sha256:abcdef", `data-copy-target="join-address"`,
		`hx-get="/ui/clients/join/requests"`, `hx-trigger="every 2s"`,
		"其他地址", "https://10.0.0.2:8443#sha256:abcdef",
		"重新运行", "sshmgr serve setup",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("让一台电脑加入页缺少 %q：\n%s", want, body)
		}
	}

	fragmentRequest := httptest.NewRequest(http.MethodGet, "/ui/clients/join/requests", nil)
	fragmentRequest.Host = "192.0.2.50:7879"
	fragmentRequest.Header.Set("HX-Request", "true")
	fragmentRequest.AddCookie(cookie)
	fragmentRecorder := httptest.NewRecorder()
	handler.ServeHTTP(fragmentRecorder, fragmentRequest)
	fragment := fragmentRecorder.Body.String()
	if fragmentRecorder.Code != http.StatusOK || strings.Contains(fragment, "<html") ||
		!strings.Contains(fragment, "笔记本 想加入") || !strings.Contains(fragment, `value="srv-web"`) {
		t.Fatalf("加入页待批准请求片段状态码=%d 片段：\n%s", fragmentRecorder.Code, fragment)
	}
}

func TestPairingApprovalUsesServerCheckboxesAndRequiresSecondConfirmWhenEmpty(t *testing.T) {
	store := pairingTestStore()
	servers := &stubServerSource{rows: []ServerRow{{ID: "srv-web", Name: "web-1"}, {ID: "srv-db", Name: "db-1"}}}
	handler, _ := newServerPagesAuthority(t, servers, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")
	page := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/pairing", cookie)
	body := readResponseBody(t, page)
	for _, want := range []string{
		`name="server" value="srv-web"`, `name="server" value="srv-db"`,
		`data-pairing-select-all`, `name="use_profile"`, `name="profile"`,
		`<details class="tech-details pairing-profile-details" open`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("批准卡片缺少 %q：\n%s", want, body)
		}
	}
	if strings.Contains(body, `name="server" value="srv-web" checked`) {
		t.Fatalf("服务器默认都不应勾选：\n%s", body)
	}
	csrfToken := hiddenInputValue(t, body, "csrf_token")

	first := authorityPostForm(t, handler, "192.0.2.50:7879", "/ui/clients/pairing/pair-1/approve", url.Values{
		"csrf_token": {csrfToken}, "compared": {"1"},
	}, cookie)
	firstBody := readResponseBody(t, first)
	if first.StatusCode != http.StatusBadRequest ||
		!strings.Contains(firstBody, "没有勾选服务器，批准后它暂时用不了任何服务器") ||
		!strings.Contains(firstBody, `name="confirm_empty" value="1"`) ||
		store.approveWithServerID != "" {
		t.Fatalf("空勾选第一次提交应要求确认，状态码=%d 页面：\n%s", first.StatusCode, firstBody)
	}

	second := authorityPostForm(t, handler, "192.0.2.50:7879", "/ui/clients/pairing/pair-1/approve", url.Values{
		"csrf_token": {csrfToken}, "compared": {"1"}, "confirm_empty": {"1"},
	}, cookie)
	secondBody := readResponseBody(t, second)
	if second.StatusCode != http.StatusSeeOther || second.Header.Get("Location") != "/ui/clients/pairing/pair-1?done=approve" {
		t.Fatalf("确认后应允许空勾选，状态码=%d 跳转=%q 页面：\n%s", second.StatusCode, second.Header.Get("Location"), secondBody)
	}
	if store.approveWithServerID != "pair-1" || len(store.approveServers) != 0 || !store.approveCompared ||
		store.approveAllowForeign || store.approveSrc.RemoteAddress != "198.51.100.9" {
		t.Fatalf("空勾选确认后的批准参数不正确：%+v", store)
	}
}

func TestPairingApprovalSendsOnlyOneFormAndSelectedServers(t *testing.T) {
	store := pairingTestStore()
	store.pairings = []AccessPairingSummary{
		{ID: "pair-1", Name: "笔记本", TargetURL: "https://192.0.2.50:7878", ShortCode: "314159", State: "pending", RemainingSeconds: 600, HasShortCode: true},
		{ID: "pair-4", Name: "台式机", TargetURL: "https://192.0.2.50:7878", ShortCode: "271828", State: "pending", RemainingSeconds: 540, HasShortCode: true},
	}
	servers := &stubServerSource{rows: []ServerRow{{ID: "srv-web", Name: "web-1"}, {ID: "srv-db", Name: "db-1"}}}
	handler, _ := newServerPagesAuthority(t, servers, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")
	page := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/pairing", cookie)
	body := readResponseBody(t, page)
	if !strings.Contains(body, `action="/ui/clients/pairing/pair-1/approve"`) ||
		!strings.Contains(body, `action="/ui/clients/pairing/pair-4/approve"`) ||
		strings.Count(body, `data-pairing-form`) != 2 {
		t.Fatalf("两个待批准请求应有各自独立表单：\n%s", body)
	}
	csrfToken := hiddenInputValue(t, body, "csrf_token")

	response := authorityPostForm(t, handler, "192.0.2.50:7879", "/ui/clients/pairing/pair-4/approve", url.Values{
		"csrf_token": {csrfToken}, "server": {"srv-web"}, "compared": {"1"},
	}, cookie)
	responseBody := readResponseBody(t, response)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/ui/clients/pairing/pair-4?done=approve" {
		t.Fatalf("按服务器批准状态码=%d 跳转=%q 页面：\n%s", response.StatusCode, response.Header.Get("Location"), responseBody)
	}
	if store.approveWithServerID != "pair-4" || len(store.approveServers) != 1 ||
		store.approveServers[0] != "srv-web" || store.approveProfile != "" || !store.approveCompared {
		t.Fatalf("按服务器批准参数不正确：%+v", store)
	}
}

func TestClientServerSaveRequiresRecentPasswordAndWarnsSharedProfile(t *testing.T) {
	store := pairingTestStore()
	store.client = &ClientDetail{
		ClientSummary: ClientSummary{ID: "client-1", Name: "笔记本", ProfileID: "profile-ops", ProfileName: "运维"},
		ProfileID:     "profile-ops",
		Servers:       []AccessServerRef{{ID: "srv-web", Name: "web-1"}},
	}
	store.clients = []ClientSummary{
		{ID: "client-1", Name: "笔记本", ProfileID: "profile-ops"},
		{ID: "client-2", Name: "台式机", ProfileID: "profile-ops"},
	}
	servers := &stubServerSource{rows: []ServerRow{{ID: "srv-web", Name: "web-1"}, {ID: "srv-db", Name: "db-1"}}}
	handler, auth := newServerPagesAuthority(t, servers, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")

	detail := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/client-1", cookie)
	body := readResponseBody(t, detail)
	for _, want := range []string{
		"能用的服务器", "台式机", "直接保存会同时改变它们", "只改这一台（为它新建独立分组）",
		`name="server" value="srv-web" checked`, `name="server" value="srv-db"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("电脑详情缺少 %q：\n%s", want, body)
		}
	}
	csrfToken := hiddenInputValue(t, body, "csrf_token")
	auth.now = auth.now.Add(6 * time.Minute)
	refused := authorityPostForm(t, handler, "192.0.2.50:7879", "/ui/clients/client-1/servers", url.Values{
		"csrf_token": {csrfToken}, "server": {"srv-db"},
	}, cookie)
	refusedBody := readResponseBody(t, refused)
	if refused.StatusCode != http.StatusSeeOther || !strings.Contains(refused.Header.Get("Location"), "/ui/reverify") ||
		store.grantProfileID != "" {
		t.Fatalf("超过重新验证窗口不得保存服务器，状态码=%d 跳转=%q 页面：\n%s", refused.StatusCode, refused.Header.Get("Location"), refusedBody)
	}
}

func TestClientServerSaveCanCreateIndependentProfile(t *testing.T) {
	store := pairingTestStore()
	store.client = &ClientDetail{
		ClientSummary: ClientSummary{ID: "client-1", Name: "笔记本", ProfileID: "profile-ops", ProfileName: "运维"},
		ProfileID:     "profile-ops",
		Servers:       []AccessServerRef{{ID: "srv-web", Name: "web-1"}},
	}
	store.clients = []ClientSummary{{ID: "client-1", Name: "笔记本", ProfileID: "profile-ops"}}
	servers := &stubServerSource{rows: []ServerRow{{ID: "srv-web", Name: "web-1"}, {ID: "srv-db", Name: "db-1"}}}
	handler, _ := newServerPagesAuthority(t, servers, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")
	page := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/client-1", cookie)
	csrfToken := hiddenInputValue(t, readResponseBody(t, page), "csrf_token")

	response := authorityPostForm(t, handler, "192.0.2.50:7879", "/ui/clients/client-1/servers", url.Values{
		"csrf_token": {csrfToken}, "server": {"srv-db"}, "only_this_client": {"1"},
	}, cookie)
	responseBody := readResponseBody(t, response)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/ui/clients/client-1?notice=servers" {
		t.Fatalf("只改这一台状态码=%d 跳转=%q 页面：\n%s", response.StatusCode, response.Header.Get("Location"), responseBody)
	}
	if store.addName != "笔记本" || store.grantProfileID != "new-profile" ||
		len(store.grantDesired) != 1 || store.grantDesired[0] != "srv-db" ||
		store.changeProfileClientID != "client-1" || store.changeProfileExpected != "profile-ops" ||
		store.changeProfileDesired != "new-profile" {
		t.Fatalf("独立分组保存参数不正确：%+v", store)
	}
}

func TestAuthorityServerWizardUsesSimpleFormWithoutLocationsOrNetworks(t *testing.T) {
	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password", now: time.Unix(1800000000, 0)}
	serverStore := newStubServerStore()
	serverStore.details["srv-new"] = &ServerDetailView{ID: "srv-new", Name: "web", User: "deploy", Host: "192.0.2.20", Port: 22}
	writer := &stubServerWriter{}
	tester := &stubServerConnectionTester{}
	access := &stubAccessStore{
		profiles: []AccessProfileSummary{{ID: "profile-1", Name: "笔记本"}},
		clients:  []ClientSummary{{ID: "client-1", Name: "笔记本", ProfileID: "profile-1", ProfileName: "笔记本"}},
	}
	handler, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: serverStore, ServerWriter: writer,
		ServerConnectionTester: tester, Topology: emptyServerPagesTopologySource{}, Access: access,
		Auth: auth, AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
		Now: func() time.Time { return auth.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	cookie := authoritySuccessfulLogin(t, handler, "127.0.0.1:7879", "correct-password")

	form := authorityGet(t, handler, "127.0.0.1:7879", "/ui/servers/new", cookie)
	formBody := readResponseBody(t, form)
	for _, want := range []string{
		"<h1>添加服务器</h1>", "服务器要能从使用它的电脑直接连到", "命令是从那台电脑连出去的",
		"名称（可不填）", "保存并测试连接",
	} {
		if !strings.Contains(formBody, want) {
			t.Fatalf("中心机简单新增表单缺少 %q：\n%s", want, formBody)
		}
	}
	csrfToken := hiddenInputValue(t, formBody, "csrf_token")
	response := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/servers/new", url.Values{
		"csrf_token": {csrfToken}, "user": {"deploy"}, "port": {"22"},
		"address_network": {"other"}, "address": {"192.0.2.20"},
		"credential_action": {"none"}, "shell": {"auto"},
	}, cookie)
	responseBody := readResponseBody(t, response)
	if response.StatusCode != http.StatusSeeOther || !strings.Contains(response.Header.Get("Location"), "/ui/servers/new/test?") {
		t.Fatalf("简单表单提交状态码=%d 跳转=%q 页面：\n%s", response.StatusCode, response.Header.Get("Location"), responseBody)
	}

	tester.status = &ServerConnectionTestStatus{State: ServerConnectionTestSucceeded, ServerID: "srv-new"}
	testPage := authorityGet(t, handler, "127.0.0.1:7879", response.Header.Get("Location"), cookie)
	testBody := readResponseBody(t, testPage)
	for _, want := range []string{
		"哪些电脑可以使用它", `name="profile_id" value="profile-1"`, "笔记本",
		"勾选后这台电脑可以使用它",
	} {
		if !strings.Contains(testBody, want) {
			t.Fatalf("中心机新增完成选择电脑缺少 %q：\n%s", want, testBody)
		}
	}
	if strings.Contains(testBody, `value="profile-1" checked`) {
		t.Fatalf("电脑默认不应勾选，必须由使用者明确选择：\n%s", testBody)
	}
}

func TestAuthorityServerWizardSimpleCompletionWithoutClientsGuidesJoin(t *testing.T) {
	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password", now: time.Unix(1800000000, 0)}
	serverStore := newStubServerStore()
	serverStore.details["srv-new"] = &ServerDetailView{ID: "srv-new", Name: "web", User: "deploy", Host: "192.0.2.20", Port: 22}
	writer := &stubServerWriter{}
	tester := &stubServerConnectionTester{status: &ServerConnectionTestStatus{
		State: ServerConnectionTestSucceeded, ServerID: "srv-new",
	}}
	handler, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: serverStore, ServerWriter: writer,
		ServerConnectionTester: tester, Topology: emptyServerPagesTopologySource{},
		Access: &stubAccessStore{}, Auth: auth, AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
		Now: func() time.Time { return auth.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	cookie := authoritySuccessfulLogin(t, handler, "127.0.0.1:7879", "correct-password")

	page := authorityGet(t, handler, "127.0.0.1:7879", "/ui/servers/new/test?server=srv-new&task=task-1", cookie)
	body := readResponseBody(t, page)
	for _, want := range []string{
		"web 已添加", "从这台中心机测试连接已通过", "下一步：让一台电脑加入", `href="/ui/clients/join"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("没有电脑时的完成页缺少 %q：\n%s", want, body)
		}
	}
}
