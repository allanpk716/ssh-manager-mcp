package webui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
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
		"在那台电脑上打开这个页面，下载对应系统的安装包，解压后运行 sshmgr。",
		"https://github.com/allanpk716/ssh-manager-mcp/releases/latest",
		`id="sshmgr-download-url"`, `data-copy-target="sshmgr-download-url"`,
		"那台电脑自动找不到中心机时",
		`hx-get="/ui/clients/join/requests"`, `hx-trigger="every 2s"`,
		"这台中心机现在只允许本机连接", "sudo sshmgr serve setup",
		"Windows：以管理员身份运行 sshmgr serve setup。",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("让一台电脑加入页缺少 %q：\n%s", want, body)
		}
	}
	for _, forbidden := range []string{
		"https://192.0.2.50:8443#sha256:abcdef", "其他地址", "https://10.0.0.2:8443#sha256:abcdef",
		`<form`, `name="server"`, `name="compared"`,
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("只允许本机连接时不应显示加入地址 %q：\n%s", forbidden, body)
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
		!strings.Contains(fragment, "笔记本 想加入，等你批准") ||
		!strings.Contains(fragment, `href="/ui/clients/pairing/pair-1"`) {
		t.Fatalf("加入页待批准请求片段状态码=%d 片段：\n%s", fragmentRecorder.Code, fragment)
	}
	if !strings.Contains(fragment, "6 位数字 314 159") ||
		!strings.Contains(fragment, `class="home-task-action primary-button"`) {
		t.Fatalf("待批准请求卡应显示 6 位数字并用主按钮去批准：\n%s", fragment)
	}
	if strings.Contains(fragment, `<form`) || strings.Contains(fragment, `name="server"`) ||
		strings.Contains(fragment, `name="compared"`) {
		t.Fatalf("加入页待批准请求片段只能是提示卡，不能包含会被轮询清空的表单：\n%s", fragment)
	}
	if strings.Index(body, `id="client-join-requests"`) > strings.Index(body, `class="standalone-steps client-join-steps"`) {
		t.Fatalf("待批准请求卡应在三个步骤上方：\n%s", body)
	}
}

func TestClientJoinRequestsPutNewestSameNameFirstAndWarnDuplicates(t *testing.T) {
	store := pairingTestStore()
	store.pairings = []AccessPairingSummary{
		{ID: "pair-old", Name: "alex-laptop", TargetURL: "https://192.0.2.50:7878",
			ShortCode: "111111", State: "pending", RemainingSeconds: 120, HasShortCode: true},
		{ID: "pair-new", Name: "alex-laptop", TargetURL: "https://192.0.2.50:7878",
			ShortCode: "222222", State: "pending", RemainingSeconds: 480, HasShortCode: true},
		{ID: "pair-other", Name: "other-laptop", TargetURL: "https://192.0.2.50:7878",
			ShortCode: "333333", State: "pending", RemainingSeconds: 300, HasShortCode: true},
	}
	handler, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: &stubServerSource{rows: []ServerRow{{ID: "srv-web", Name: "web-1"}}},
		Access: store, Auth: &fakeAuthorityAuth{passwordSet: true, password: "correct-password"},
		AllowedHosts: []string{"192.0.2.50"}, Port: 7879,
	})
	if err != nil {
		t.Fatal(err)
	}
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")

	request := httptest.NewRequest(http.MethodGet, "/ui/clients/join/requests", nil)
	request.Host = "192.0.2.50:7879"
	request.Header.Set("HX-Request", "true")
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	fragment := recorder.Body.String()
	if recorder.Code != http.StatusOK {
		t.Fatalf("待批准请求片段状态码=%d 片段：\n%s", recorder.Code, fragment)
	}
	if newAt := strings.Index(fragment, `href="/ui/clients/pairing/pair-new"`); newAt < 0 ||
		newAt > strings.Index(fragment, `href="/ui/clients/pairing/pair-old"`) {
		t.Fatalf("同名请求中最新的一条应排在最前：\n%s", fragment)
	}
	if strings.Count(fragment, "它申请了不止一次，请按 6 位数字认。") != 2 {
		t.Fatalf("同名两条请求都应提示按 6 位数字认：\n%s", fragment)
	}
	for _, want := range []string{"6 位数字 222 222", "6 位数字 111 111", "6 位数字 333 333"} {
		if !strings.Contains(fragment, want) {
			t.Fatalf("待批准请求卡应显示 %q：\n%s", want, fragment)
		}
	}
}

func TestPairingPendingPagesDoNotPollOrReplaceForm(t *testing.T) {
	store := pairingTestStore()
	handler, _ := newServerPagesAuthority(t, &stubServerSource{rows: []ServerRow{{ID: "srv-web", Name: "web-1"}}}, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")

	for _, path := range []string{"/ui/clients/pairing", "/ui/clients/pairing/list", "/ui/clients/pairing/pair-1"} {
		page := authorityGet(t, handler, "192.0.2.50:7879", path, cookie)
		body := readResponseBody(t, page)
		article := body
		if index := strings.Index(body, `id="pairing-pair-1"`); index >= 0 {
			if path == "/ui/clients/pairing/pair-1" {
				article = body[index:]
			} else if end := strings.Index(body, `id="pairing-pair-foreign"`); end > index {
				article = body[index:end]
			}
		}
		if strings.Contains(article, `hx-get="/ui/clients/pairing/pair-1"`) ||
			strings.Contains(article, `hx-trigger="every 2s"`) {
			t.Fatalf("待批准表单不应被轮询替换（%s）：\n%s", path, body)
		}
		if path == "/ui/clients/pairing/pair-1" &&
			(!strings.Contains(article, `name="server"`) || !strings.Contains(article, `name="compared"`)) {
			t.Fatalf("自己的批准页应保留完整表单：\n%s", body)
		}
	}
}

func TestPairingApprovedDetailFragmentReturnsCardOnly(t *testing.T) {
	store := pairingTestStore()
	handler, _ := newServerPagesAuthority(t, &stubServerSource{}, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")

	page := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/pairing/pair-3", cookie)
	body := readResponseBody(t, page)
	if !strings.Contains(body, `hx-get="/ui/clients/pairing/pair-3"`) ||
		!strings.Contains(body, `hx-trigger="every 2s"`) ||
		!strings.Contains(body, "正在等 已批准电脑 完成…") {
		t.Fatalf("批准后的详情页应轮询完成状态：\n%s", body)
	}

	request := httptest.NewRequest(http.MethodGet, "/ui/clients/pairing/pair-3", nil)
	request.Host = "192.0.2.50:7879"
	request.Header.Set("HX-Request", "true")
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	fragment := recorder.Body.String()
	if recorder.Code != http.StatusOK || strings.Contains(fragment, "<html") ||
		strings.Contains(fragment, "<h1>批准电脑</h1>") ||
		strings.Count(fragment, "<article") != 1 ||
		!strings.Contains(fragment, "正在等 已批准电脑 完成…") {
		t.Fatalf("批准详情片段应只返回卡片本身，状态码=%d 片段：\n%s", recorder.Code, fragment)
	}
	if !strings.Contains(fragment, "请到那台电脑上点「数字一样，完成加入」。还剩 2 分钟。") {
		t.Fatalf("批准详情片段应显示下一步与剩余时间：\n%s", fragment)
	}
	if !strings.Contains(fragment, `class="pairing-approved-heading"`) ||
		!strings.Contains(fragment, `class="pairing-approved-next"`) ||
		strings.Contains(fragment, `class="pairing-comparison"><h2 class="pairing-instance">正在等`) {
		t.Fatalf("批准后的等待标题不应放在比对框里，下一步应是主要说明：\n%s", fragment)
	}
}

func TestPairingApprovalChecksSingleServerByDefault(t *testing.T) {
	store := pairingTestStore()
	servers := &stubServerSource{rows: []ServerRow{{ID: "srv-web", Name: "web-1"}}}
	handler, _ := newServerPagesAuthority(t, servers, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")

	page := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/pairing/pair-1", cookie)
	body := readResponseBody(t, page)
	if !strings.Contains(body, `value="srv-web" data-pairing-server checked`) {
		t.Fatalf("只有一台服务器时应默认勾上它：\n%s", body)
	}
	if !strings.Contains(body, `class="pairing-server-fieldset"`) {
		t.Fatalf("批准卡片应保留服务器勾选区：\n%s", body)
	}
}

func TestPairingDeliveredDetailShowsClientActionsOnly(t *testing.T) {
	store := pairingTestStore()
	store.pairings = []AccessPairingSummary{{
		ID: "pair-done", Name: "alex-laptop", TargetURL: "https://192.0.2.50:7878",
		ShortCode: "314159", State: "delivered", RemainingSeconds: 120, HasShortCode: true,
	}}
	store.clients = []ClientSummary{{ID: "client-alex", Name: "alex-laptop"}}
	store.client = &ClientDetail{
		ClientSummary: ClientSummary{ID: "client-alex", Name: "alex-laptop"},
		ProfileID:     "profile-ops", Servers: []AccessServerRef{
			{ID: "srv-web", Name: "web-1"}, {ID: "srv-db", Name: "db-1"},
		},
	}
	handler, _ := newServerPagesAuthority(t, &stubServerSource{}, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")

	page := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/pairing/pair-done", cookie)
	body := readResponseBody(t, page)
	for _, want := range []string{
		`<span aria-hidden="true">✓</span>alex-laptop 已加入`, "它现在能用：web-1、db-1",
		"到那台电脑上，照着页面连接 AI 助手。", `href="/ui/clients/client-alex"`,
		"查看这台电脑", "再加一台",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("完成后的配对卡片缺少 %q：\n%s", want, body)
		}
	}
	for _, forbidden := range []string{
		"我已核对，三项都一样", "和那台电脑屏幕上的一样才批准", "还剩 2 分钟",
		`name="server"`, `name="compared"`, "电脑名", "6 位数字",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("完成后的配对卡片不应显示 %q：\n%s", forbidden, body)
		}
	}
}

func TestServerEditionWithoutTopologyDoesNotCountMissingRoleAsAttention(t *testing.T) {
	store := &stubServerStore{rows: []ServerListEntry{{
		ID: "srv-bare", Name: "bare", User: "root", Host: "192.0.2.11", Port: 22,
		AttentionReasons: []string{models.ReasonNoRole},
	}}}
	access := &stubAccessStore{clients: []ClientSummary{{ID: "client-1", Name: "笔记本"}}}
	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password"}
	handler, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: store, ServerWriter: &stubServerWriter{},
		Access: access, Auth: auth, Topology: emptyServerPagesTopologySource{},
		AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
	})
	if err != nil {
		t.Fatal(err)
	}
	cookie := authoritySuccessfulLogin(t, handler, "127.0.0.1:7879", "correct-password")

	home := authorityGet(t, handler, "127.0.0.1:7879", "/ui/", cookie)
	homeBody := readResponseBody(t, home)
	list := authorityGet(t, handler, "127.0.0.1:7879", "/ui/servers/", cookie)
	listBody := readResponseBody(t, list)
	for _, body := range []string{homeBody, listBody} {
		if strings.Contains(body, "台服务器需要注意") || strings.Contains(body, "需要补齐信息") ||
			strings.Contains(body, "未设角色") || strings.Contains(body, "needs-attention") {
			t.Fatalf("没有登记地点或网络时，只缺用途不应算作需要注意：\n%s", body)
		}
	}
	for _, banned := range []string{
		"地点未登记", "全部地点", "全部网络", "逐台补全需要注意的服务器",
		`aria-label="搜索服务器"`, "新增服务器",
	} {
		if strings.Contains(listBody, banned) {
			t.Fatalf("没有登记地点或网络时的服务器列表不应显示 %q：\n%s", banned, listBody)
		}
	}
	if !strings.Contains(listBody, "添加服务器") {
		t.Fatalf("服务器列表按钮应与主页一致叫「添加服务器」：\n%s", listBody)
	}
	if !strings.Contains(listBody, `href="/ui/clients/">还没有电脑能用它`) {
		t.Fatalf("零台电脑可用时应给出电脑页链接：\n%s", listBody)
	}

	handlerWithTopology, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: store, ServerWriter: &stubServerWriter{},
		Access: access, Auth: auth, Topology: &stubTopologySource{data: machineMapFixture()},
		AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
	})
	if err != nil {
		t.Fatal(err)
	}
	cookieWithTopology := authoritySuccessfulLogin(t, handlerWithTopology, "127.0.0.1:7879", "correct-password")
	listWithTopology := authorityGet(t, handlerWithTopology, "127.0.0.1:7879", "/ui/servers/", cookieWithTopology)
	bodyWithTopology := readResponseBody(t, listWithTopology)
	if !strings.Contains(bodyWithTopology, "未设角色") || !strings.Contains(bodyWithTopology, "needs-attention") {
		t.Fatalf("登记过地点或网络后，缺用途仍应照旧提示：\n%s", bodyWithTopology)
	}
	if !strings.Contains(bodyWithTopology, "全部地点") || !strings.Contains(bodyWithTopology, "全部网络") {
		t.Fatalf("登记过地点或网络后应显示地点与网络筛选：\n%s", bodyWithTopology)
	}
}

func TestServerEditionServerListShowsSearchAndCompleteQueueWhenUseful(t *testing.T) {
	rows := make([]ServerListEntry, 0, 6)
	for index := 0; index < 6; index++ {
		rows = append(rows, ServerListEntry{
			ID: "srv-" + strconv.Itoa(index), Name: "web-" + strconv.Itoa(index),
			User: "root", Host: "192.0.2." + strconv.Itoa(10+index), Port: 22,
		})
	}
	rows[5].AttentionReasons = []string{models.ReasonNoCredential}
	store := &stubServerStore{rows: rows}
	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password"}
	handler, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: store, ServerWriter: &stubServerWriter{},
		Access: &stubAccessStore{}, Auth: auth, Topology: emptyServerPagesTopologySource{},
		AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
	})
	if err != nil {
		t.Fatal(err)
	}
	cookie := authoritySuccessfulLogin(t, handler, "127.0.0.1:7879", "correct-password")
	list := authorityGet(t, handler, "127.0.0.1:7879", "/ui/servers/", cookie)
	body := readResponseBody(t, list)
	if !strings.Contains(body, `aria-label="搜索服务器"`) {
		t.Fatalf("服务器超过 5 台时应显示搜索框：\n%s", body)
	}
	if !strings.Contains(body, "逐台补全需要注意的服务器") {
		t.Fatalf("确实有需要注意的服务器时应显示补全入口：\n%s", body)
	}
	if strings.Contains(body, "全部地点") || strings.Contains(body, "全部网络") {
		t.Fatalf("没有登记地点或网络时不应显示这两个筛选：\n%s", body)
	}
}

func TestServerEditionConnectionSummaryOmitsUnregisteredNetwork(t *testing.T) {
	store := &stubServerStore{rows: []ServerListEntry{{
		ID: "srv-web", Name: "web", User: "root", Host: "192.0.2.10", Port: 22,
		ConnectionTest: &ServerConnectionTestResultView{
			State: ServerConnectionTestSucceeded, Succeeded: true,
			SuccessAddress: "192.0.2.10", SuccessSource: models.DialAddressSourceFallback,
			Duration: 403 * time.Millisecond,
		},
	}}}
	store.details = map[string]*ServerDetailView{"srv-web": {
		ID: "srv-web", Name: "web", User: "root", Host: "192.0.2.10", Port: 22,
		ConnectionTest: &ServerConnectionTestResultView{
			State: ServerConnectionTestSucceeded, Succeeded: true,
			SuccessAddress: "192.0.2.10", SuccessSource: models.DialAddressSourceFallback,
			Duration: 403 * time.Millisecond,
		},
	}}
	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password"}
	handler, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: store, ServerWriter: &stubServerWriter{},
		Access: &stubAccessStore{}, Auth: auth, Topology: emptyServerPagesTopologySource{},
		AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
	})
	if err != nil {
		t.Fatal(err)
	}
	cookie := authoritySuccessfulLogin(t, handler, "127.0.0.1:7879", "correct-password")
	page := authorityGet(t, handler, "127.0.0.1:7879", "/ui/servers/", cookie)
	body := readResponseBody(t, page)
	if !strings.Contains(body, "已连上 · 耗时 403 毫秒") {
		t.Fatalf("中心机没有登记网络时成功提示应只写状态与耗时：\n%s", body)
	}
	if strings.Contains(body, "其他（公网或未登记网络）") {
		t.Fatalf("中心机没有登记网络时不应显示兜底网络文案：\n%s", body)
	}

	detail := authorityGet(t, handler, "127.0.0.1:7879", "/ui/servers/srv-web", cookie)
	detailBody := readResponseBody(t, detail)
	if !strings.Contains(detailBody, "已连上 · 耗时 403 毫秒") ||
		strings.Contains(detailBody, "其他（公网或未登记网络）") {
		t.Fatalf("中心机详情页没有登记网络时成功提示应只写状态与耗时：\n%s", detailBody)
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
		`<details class="tech-details pairing-profile-details">`,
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

func TestPairingApprovalHidesProfileOptionsWhenNoneExist(t *testing.T) {
	store := pairingTestStore()
	store.profiles = nil
	handler, _ := newServerPagesAuthority(t, &stubServerSource{}, store)
	cookie := authoritySuccessfulLogin(t, handler, "192.0.2.50:7879", "correct-password")

	page := authorityGet(t, handler, "192.0.2.50:7879", "/ui/clients/pairing/pair-1", cookie)
	body := readResponseBody(t, page)
	if strings.Contains(body, "使用已有的权限分组") || strings.Contains(body, `name="profile"`) {
		t.Fatalf("没有任何权限分组时不应显示「使用已有的权限分组」：\n%s", body)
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
