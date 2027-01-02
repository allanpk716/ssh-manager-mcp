package webui

// 机器地图页面的处理器测试：分组规则、空状态、登记问题、实测表单、自
// 动整理入口与权限。断言只看页面输出与接口行为，不关心视图组装内部。

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

// stubTopologySource 是测试用的机器地图来源，记录收到的客户端实例名并
// 返回固定数据。
type stubTopologySource struct {
	instance string
	from     string
	data     *TopologyData
	err      error
}

func (s *stubTopologySource) Topology(instance, from string) (*TopologyData, error) {
	s.instance = instance
	s.from = from
	return s.data, s.err
}

func machineMapFixture() *TopologyData {
	return &TopologyData{
		Sites: []TopologySite{
			{ID: "site-1", Name: "公司", LocationPath: "公司"},
			{ID: "site-2", Name: "机房", LocationPath: "机房"},
		},
		Networks: []TopologyNetwork{
			{ID: "net-1", Name: "办公网", Type: "physical", SiteID: "site-1", SiteName: "公司",
				LocationPath: "公司", NetworkRange: "192.0.2.0/24"},
			{ID: "net-2", Name: "机房网", Type: "physical", SiteID: "site-2", SiteName: "机房",
				LocationPath: "机房"},
			{ID: "net-3", Name: "虚拟网", Type: "virtual", NetworkRange: "100.64.0.0/24"},
		},
		Devices: []TopologyDevice{
			{ID: "device-1", Name: "工作站", Kind: "server", SiteID: "site-1", LocationPath: "公司",
				Servers: []TopologyDeviceServer{{
					ID: "server-1", Name: "web-1", Host: "192.0.2.10", Port: 2202, HasCredential: true,
				}}},
			{ID: "device-2", Name: "无地点机器", Kind: "unmanaged"},
			{ID: "device-3", Name: "跨地点机器", Kind: "unmanaged", SiteID: "site-1", LocationPath: "公司"},
			{ID: "device-4", Name: "无网络机器", Kind: "server", SiteID: "site-2", LocationPath: "机房",
				Servers: []TopologyDeviceServer{{ID: "server-2", Name: "cloud-1", Host: "203.0.113.5", Port: 22}}},
			{ID: "device-5", Name: "游离机器", Kind: "unmanaged"},
			{ID: "device-6", Name: "NAS", Kind: "unmanaged",
				SharedStorages: []TopologySharedStorage{{ID: "share-1", Name: "共享"}}},
			{ID: "device-7", Name: "笔记本", Kind: "client", ClientName: "laptop"},
		},
		Memberships: []TopologyMembership{
			{DeviceID: "device-1", NetworkID: "net-1", Address: "192.0.2.10", RegistrationOrder: 1},
			{DeviceID: "device-1", NetworkID: "net-3", Address: "100.64.0.10", RegistrationOrder: 2},
			{DeviceID: "device-2", NetworkID: "net-1", Address: "192.0.2.30", RegistrationOrder: 3},
			{DeviceID: "device-3", NetworkID: "net-2", Address: "10.0.0.5", RegistrationOrder: 4},
			{DeviceID: "device-5", NetworkID: "net-3", Address: "100.64.0.50", RegistrationOrder: 5},
			{DeviceID: "device-6", NetworkID: "net-1", Address: "192.0.2.60", RegistrationOrder: 6},
			{DeviceID: "device-7", NetworkID: "net-3", Address: "100.64.0.70", RegistrationOrder: 7},
		},
		Links:       []TopologyNetworkLink{{FromNetworkID: "net-1", ToNetworkID: "net-2"}},
		LocalDevice: TopologyLocalDevice{Known: true, DeviceID: "device-1", DeviceName: "工作站"},
	}
}

// stubIssueSource 返回固定的登记问题。
type stubIssueSource struct {
	issues []TopologyRegistrationIssueView
	err    error
}

func (s stubIssueSource) TopologyRegistrationIssues(*TopologyData) ([]TopologyRegistrationIssueView, error) {
	return s.issues, s.err
}

func machineMapIssuesFixture() []TopologyRegistrationIssueView {
	return []TopologyRegistrationIssueView{
		{
			Code: "invalid-address", Title: "「工作站」在「办公网」里的地址「说明文字」不是合法的 IP 或域名",
			Action:   "把说明文字移到备注里，地址栏只写 IP 或域名；这条登记建议删除。",
			DeviceID: "device-1", DeviceName: "工作站", NetworkID: "net-1",
			NetworkName: "办公网", Address: "说明文字",
			SuggestionID: "remove-address:工作站:net-1:说明文字",
		},
		{
			Code: "device-without-network-or-site", Title: "「游离机器」没有登记任何网络，也没有登记地点",
			Action:   "登录这台机器识别地址，或先登记地点，再补充所在局域网。",
			DeviceID: "device-5", DeviceName: "游离机器",
		},
	}
}

// stubRouteMeasurer 记录调用并返回固定实测结果。
type stubRouteMeasurer struct {
	instance string
	from     string
	to       string
	measure  bool
	result   *TopologyRouteResult
	err      error
}

func (s *stubRouteMeasurer) MeasureRoute(instance, from, to string, measure bool) (*TopologyRouteResult, error) {
	s.instance, s.from, s.to, s.measure = instance, from, to, measure
	return s.result, s.err
}

func routeResultFixture() *TopologyRouteResult {
	return &TopologyRouteResult{
		FromLabel: "工作站", ToLabel: "NAS",
		Verdict:      "能直接连。走局域网「办公网」最快，1.2 毫秒。",
		VerdictKind:  "direct",
		JustMeasured: true,
		Footnote:     "刚刚测的。",
		Lines: []TopologyRouteLine{
			{TypeLabel: "局域网", NetworkName: "办公网", Address: "192.0.2.60",
				DurationText: "1.2 毫秒", BarClass: "w5", OK: true, Recommended: true},
			{TypeLabel: "虚拟局域网", NetworkName: "虚拟网", Address: "100.64.0.60",
				DurationText: "64 毫秒", BarClass: "w100", OK: true},
		},
	}
}

// stubTopologyOrganizer 记录调用并返回固定整理状态。
type stubTopologyOrganizer struct {
	started   int
	cancelled int
	round     *TopologyOrganizeRoundView
	result    *TopologyOrganizeResultView
	pending   bool

	selection   TopologySuggestionSelection
	applyResult TopologyOrganizeApplyResult
	applyErr    error
	applied     []models.NetworkSuggestion

	dismissedIDs []string
	dismissed    string
	restored     string
}

func (s *stubTopologyOrganizer) StartTopologyOrganize(TopologyWriteSource) error {
	s.started++
	return nil
}

func (s *stubTopologyOrganizer) TopologyOrganizeRound() (*TopologyOrganizeRoundView, error) {
	return s.round, nil
}

func (s *stubTopologyOrganizer) CancelTopologyOrganize() error {
	s.cancelled++
	return nil
}

func (s *stubTopologyOrganizer) TopologyOrganizeResult() (*TopologyOrganizeResultView, error) {
	return s.result, nil
}

func (s *stubTopologyOrganizer) TopologyOrganizePending() (bool, error) {
	return s.pending, nil
}

func (s *stubTopologyOrganizer) ApplyTopologyOrganizeSuggestions(
	selection TopologySuggestionSelection, _ TopologyWriteSource,
) (TopologyOrganizeApplyResult, error) {
	s.selection = selection
	return s.applyResult, s.applyErr
}

func (s *stubTopologyOrganizer) ApplyTopologySuggestions(
	suggestions []models.NetworkSuggestion, _ TopologyWriteSource,
) (TopologyOrganizeApplyResult, error) {
	s.applied = append(s.applied, suggestions...)
	return s.applyResult, s.applyErr
}

func (s *stubTopologyOrganizer) TopologyDismissedIssueIDs() ([]string, error) {
	return s.dismissedIDs, nil
}

func (s *stubTopologyOrganizer) DismissTopologyIssue(issueID string) error {
	s.dismissed = issueID
	return nil
}

func (s *stubTopologyOrganizer) RestoreTopologyIssue(issueID string) error {
	s.restored = issueID
	return nil
}

type machineMapTestDeps struct {
	source    *stubTopologySource
	issues    stubIssueSource
	measure   *stubRouteMeasurer
	organizer *stubTopologyOrganizer
	logf      func(format string, arguments ...any)
}

func newMachineMapTestHandler(
	t *testing.T, role Role, deps machineMapTestDeps,
) (http.Handler, *http.Cookie) {
	t.Helper()
	var organizer TopologyOrganizer
	if deps.organizer != nil {
		organizer = deps.organizer
	}
	if role == RoleServer {
		handler, _, err := NewAuthority(Config{
			Role: RoleServer, Servers: &stubServerSource{}, Access: &stubAccessStore{},
			Topology: deps.source, TopologyIssues: deps.issues,
			TopologyRouteMeasure: deps.measure, TopologyOrganizer: organizer,
			Auth:         &fakeAuthorityAuth{passwordSet: true, password: "correct-password"},
			AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
		})
		if err != nil {
			t.Fatalf("构造中心机 Web UI 失败：%v", err)
		}
		cookie := authoritySuccessfulLogin(t, handler, "127.0.0.1:7879", "correct-password")
		return handler, cookie
	}
	logf := deps.logf
	if logf == nil {
		logf = func(format string, arguments ...any) {
			t.Logf(format, arguments...)
		}
	}
	handler, startup, err := New(Config{
		Role: role, Servers: &stubServerSource{}, Access: &stubAccessStore{},
		Topology: deps.source, TopologyIssues: deps.issues,
		TopologyRouteMeasure: deps.measure, TopologyOrganizer: organizer,
		Log:         logf,
		VersionHint: func() string { return "" }, Port: 18080,
	})
	if err != nil {
		t.Fatalf("构造 Web UI 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()
	return handler, cookie
}

func machineMapGet(t *testing.T, h http.Handler, cookie *http.Cookie, target string) string {
	t.Helper()
	response := doGetWithCookie(t, h, cookie, target)
	return readResponseBody(t, response)
}

func machineMapPost(
	t *testing.T, h http.Handler, cookie *http.Cookie, target, csrf string, form url.Values,
) *http.Response {
	t.Helper()
	return postWithCookie(t, h, cookie, target, csrf, form)
}

func machineMapCSRF(t *testing.T, h http.Handler, cookie *http.Cookie) string {
	t.Helper()
	body := machineMapGet(t, h, cookie, "/ui/topology/")
	return hiddenInputMetaOrHiddenValue(t, body)
}

func TestMachineMapPageGroupsMachinesBySiteAndNetwork(t *testing.T) {
	deps := machineMapTestDeps{
		source:    &stubTopologySource{data: machineMapFixture()},
		measure:   &stubRouteMeasurer{},
		organizer: &stubTopologyOrganizer{},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	body := machineMapGet(t, handler, cookie, "/ui/topology/")

	for _, want := range []string{
		"<h1>机器地图</h1>", "机器在哪里、彼此能不能直接连、走哪条线路最快。",
		"自动整理", "两台机器怎么连", "按地点看", "虚拟局域网",
		"手动管理地点和网络", "登记路由器、网络硬盘等设备",
		// 公司卡片：工作站、无地点机器在办公网块；跨地点机器在自己的地
		// 点卡片里，块标题用机房网。
		"<h2>公司</h2>", "<h3>办公网</h3>", "192.0.2.0/24 · 3 台",
		"<h3>机房网</h3>", "10.0.0.5",
		// 机房卡片：无网络机器进「没登记局域网」块并显示公网地址。
		"<h2>机房</h2>", "<h3>没登记局域网</h3>", "只有公网地址", "203.0.113.5",
		// 游离机器进「还没登记地点」卡片。
		"<h2>还没登记地点</h2>", "游离机器",
		// 互通登记显示在办公网块底部。
		"能直接连到", "<b>机房网</b>",
		// 机器标签与链接。
		`href="/ui/servers/server-1"`, `href="/ui/more/locations-networks/"`,
		"本机", "提供共享", "电脑", `<span class="map-tag map-tag-virtual">虚拟网</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("机器地图页缺少 %q：\n%s", want, body)
		}
	}
	if strings.Contains(body, "还没发现能直接连到别的局域网") {
		// 办公网有互通登记，不应显示「还没发现」。
		if strings.Count(body, "还没发现能直接连到别的局域网") != 1 {
			t.Fatalf("只有机房网块应显示「还没发现能直接连到别的局域网」：\n%s", body)
		}
	}
	// 一台机器只在它登记的地点卡片出现：跨地点机器不应出现在机房卡片。
	companyPart := body[strings.Index(body, "<h2>公司</h2>"):strings.Index(body, "<h2>机房</h2>")]
	if !strings.Contains(companyPart, "跨地点机器") {
		t.Fatalf("跨地点机器应留在自己的地点卡片里：\n%s", companyPart)
	}
	sitesPart := body[strings.Index(body, `<div class="map-sites">`):strings.Index(body, `<p class="map-manage">`)]
	if strings.Count(sitesPart, "跨地点机器") != 1 {
		t.Fatalf("跨地点机器应只在公司卡片出现一次：\n%s", sitesPart)
	}
	if strings.Contains(body, "拓扑") {
		t.Fatalf("机器地图页不应出现「拓扑」二字：\n%s", body)
	}
}

func TestMachineMapPageShowsIssuesAndActionButtons(t *testing.T) {
	deps := machineMapTestDeps{
		source:    &stubTopologySource{data: machineMapFixture()},
		issues:    stubIssueSource{issues: machineMapIssuesFixture()},
		organizer: &stubTopologyOrganizer{},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	body := machineMapGet(t, handler, cookie, "/ui/topology/")
	for _, want := range []string{
		"有 2 处登记需要看一下", "「工作站」在「办公网」里的地址",
		"一键修正", "去修改", "不再提示", "action=\"/ui/topology/issues/fix\"",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("登记问题区缺少 %q：\n%s", want, body)
		}
	}

	csrf := hiddenInputMetaOrHiddenValue(t, body)
	response := machineMapPost(t, handler, cookie, "/ui/topology/issues/fix", csrf,
		url.Values{"issue": {"invalid-address|device-1|工作站|net-1|办公网|说明文字"}})
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("一键修正状态码 = %d，应为 303", response.StatusCode)
	}
	if location := response.Header.Get("Location"); !strings.Contains(location, "notice=issue-fixed") {
		t.Fatalf("一键修正应回到机器地图并提示：\n%s", location)
	}
	if len(deps.organizer.applied) != 1 {
		t.Fatalf("一键修正应只应用一条建议：%+v", deps.organizer.applied)
	}
	fixed := deps.organizer.applied[0]
	if fixed.Kind != models.SuggestionRemoveAddress || fixed.DeviceID != "device-1" ||
		fixed.OldNetworkID != "net-1" || fixed.OldAddress != "说明文字" {
		t.Fatalf("一键修正生成的建议错误：%+v", fixed)
	}

	response = machineMapPost(t, handler, cookie, "/ui/topology/issues/dismiss", csrf,
		url.Values{"issue": {"device-without-network-or-site|device-5|游离机器|||"}})
	if response.StatusCode != http.StatusSeeOther ||
		!strings.Contains(response.Header.Get("Location"), "notice=issue-dismissed") {
		t.Fatalf("不再提示应回到机器地图并提示：%d %s", response.StatusCode, response.Header.Get("Location"))
	}
	if deps.organizer.dismissed != "device-without-network-or-site|device-5|游离机器|||" {
		t.Fatalf("不再提示应传问题标识：%q", deps.organizer.dismissed)
	}
}

func TestMachineMapIssueHintTextAppearsUnderIssueTitle(t *testing.T) {
	deps := machineMapTestDeps{
		source:    &stubTopologySource{data: machineMapFixture()},
		issues:    stubIssueSource{issues: machineMapIssuesFixture()},
		organizer: &stubTopologyOrganizer{},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	body := machineMapGet(t, handler, cookie, "/ui/topology/")
	if !strings.Contains(body, "点「自动整理」通常能一次改好大部分。") {
		t.Fatalf("问题框标题下应说明自动整理能改好大部分：\n%s", body)
	}
}

func TestMachineMapRouteFootnoteIsClosedParagraph(t *testing.T) {
	deps := machineMapTestDeps{
		source:  &stubTopologySource{data: machineMapFixture()},
		measure: &stubRouteMeasurer{result: routeResultFixture()},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	body := machineMapGet(t, handler, cookie, "/ui/topology/?from=self&to=NAS")
	if !strings.Contains(body, "比较的是建立连接要多久，不是下载速度。刚刚测的。</p>") {
		t.Fatalf("map-foot 段落应正确结束：\n%s", body)
	}
}

func TestMachineMapMeasuredEmptyResultShowsFallbackConclusion(t *testing.T) {
	deps := machineMapTestDeps{
		source:  &stubTopologySource{data: machineMapFixture()},
		measure: &stubRouteMeasurer{},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	body := machineMapGet(t, handler, cookie, "/ui/topology/?from=self&to=NAS&measured=1")
	for _, want := range []string{
		"登记里没有能从「工作站」直接连到「NAS」的线路。",
		"如果它们其实能连，点「自动整理」重新检查；如果不在一个地方，给两边装上同一个虚拟局域网软件（例如 Tailscale 或 NetBird）。",
		"刚刚测的。",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("按了测一下后的空结果应显示兜底结论 %q：\n%s", want, body)
		}
	}
}

func TestMachineMapRouteRendersLoginAddressLine(t *testing.T) {
	result := routeResultFixture()
	result.Verdict = "能直接连。用服务器的登录地址最快，不到 1 毫秒。"
	result.Lines = []TopologyRouteLine{{
		TypeLabel: "登录地址", IsLoginAddress: true, Address: "203.0.113.5",
		DurationText: "不到 1 毫秒", OK: true, Recommended: true,
	}}
	deps := machineMapTestDeps{
		source:  &stubTopologySource{data: machineMapFixture()},
		measure: &stubRouteMeasurer{result: result},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	body := machineMapGet(t, handler, cookie, "/ui/topology/?from=self&to=NAS")
	if !strings.Contains(body, `<span class="map-line-name">登录地址</span>`) {
		t.Fatalf("登录地址线路应只显示「登录地址」：\n%s", body)
	}
	if strings.Contains(body, "登录地址 · ") {
		t.Fatalf("登录地址线路不应带空网络名：\n%s", body)
	}
}

func TestMachineMapAssetsHaveColumnLayoutAndRouteHistoryWiring(t *testing.T) {
	cssBytes, err := os.ReadFile("static/machine-map.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(cssBytes)
	for _, want := range []string{
		"column-count: 2", "break-inside: avoid", "column-count: 1",
		".map-issue-actions .button-link", "align-items: center", "min-height: 44px",
	} {
		if !strings.Contains(css, want) {
			t.Fatalf("machine-map.css 缺少 %q", want)
		}
	}
	jsBytes, err := os.ReadFile("static/machine-map.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(jsBytes)
	if !strings.Contains(js, "function initMachineMap()") ||
		!strings.Contains(js, "wireSuggestionDependencies();\n    wireRouteHistory();") ||
		!strings.Contains(js, `document.addEventListener("DOMContentLoaded", initMachineMap)`) {
		t.Fatalf("页面加载时两种增强都应接线：\n%s", js)
	}
	if !strings.Contains(js, "data-linked") ||
		!strings.Contains(js, "登记勾选的 ") {
		t.Fatalf("脚本缺少联动勾选或按钮数字变化：\n%s", js)
	}
}

func TestMachineMapIssueFixUnknownIssueReturnsNotFound(t *testing.T) {
	deps := machineMapTestDeps{
		source: &stubTopologySource{data: machineMapFixture()},
		issues: stubIssueSource{issues: machineMapIssuesFixture()},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	csrf := machineMapCSRF(t, handler, cookie)
	response := machineMapPost(t, handler, cookie, "/ui/topology/issues/fix", csrf,
		url.Values{"issue": {"missing"}})
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("不存在的问题应返回 404，实际 %d", response.StatusCode)
	}
}

func TestMachineMapIssuesFoldAfterThreeRows(t *testing.T) {
	issues := make([]TopologyRegistrationIssueView, 0, 5)
	for index := 0; index < 5; index++ {
		issues = append(issues, TopologyRegistrationIssueView{
			Code: "invalid-address", Title: "问题 " + string(rune('A'+index)),
			Action: "把说明文字移到备注里。", DeviceID: "device-1", DeviceName: "工作站",
		})
	}
	deps := machineMapTestDeps{
		source: &stubTopologySource{data: machineMapFixture()},
		issues: stubIssueSource{issues: issues},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	body := machineMapGet(t, handler, cookie, "/ui/topology/")
	if !strings.Contains(body, "有 5 处登记需要看一下") {
		t.Fatalf("登记问题标题应显示总数：\n%s", body)
	}
	for _, title := range []string{"问题 A", "问题 B", "问题 C"} {
		if !strings.Contains(body, title) {
			t.Fatalf("前三条问题应直接显示 %q：\n%s", title, body)
		}
	}
	if !strings.Contains(body, "还有 2 处") || !strings.Contains(body, "问题 D") ||
		!strings.Contains(body, "问题 E") {
		t.Fatalf("第 4 条起的问题应折叠显示：\n%s", body)
	}
}

func TestMachineMapEmptyStates(t *testing.T) {
	emptyNetworks := &TopologyData{
		Devices: []TopologyDevice{{ID: "device-1", Name: "工作站", Kind: "server",
			Servers: []TopologyDeviceServer{{ID: "server-1", Name: "web-1", Host: "192.0.2.10"}}}},
	}
	deps := machineMapTestDeps{source: &stubTopologySource{data: emptyNetworks},
		organizer: &stubTopologyOrganizer{}}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	body := machineMapGet(t, handler, cookie, "/ui/topology/")
	for _, want := range []string{
		"还没有登记网络。点自动整理，程序会登录每台服务器读出地址并帮你分好。",
		`action="/ui/topology/organize"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("空网络状态缺少 %q：\n%s", want, body)
		}
	}

	noServers := &TopologyData{}
	deps = machineMapTestDeps{source: &stubTopologySource{data: noServers}}
	handler, cookie = newMachineMapTestHandler(t, RoleStandalone, deps)
	body = machineMapGet(t, handler, cookie, "/ui/topology/")
	for _, want := range []string{
		"还没有服务器。先把要管理的服务器加进来，机器地图才有东西可看。",
		`href="/ui/servers/new"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("空服务器状态缺少 %q：\n%s", want, body)
		}
	}
}

func TestMachineMapMeasureFormSubmitsAndShowsResult(t *testing.T) {
	deps := machineMapTestDeps{
		source:  &stubTopologySource{data: machineMapFixture()},
		measure: &stubRouteMeasurer{result: routeResultFixture()},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	body := machineMapGet(t, handler, cookie, "/ui/topology/")
	for _, want := range []string{
		`action="/ui/topology/measure"`, `name="from"`, `name="to"`, "测一下",
		`<option value="self" selected>工作站（本机）</option>`, `<option value="server-1">web-1</option>`,
		`<option value="NAS">NAS</option>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("实测表单缺少 %q：\n%s", want, body)
		}
	}
	if strings.Contains(body, `<option value="工作站"`) {
		t.Fatalf("终点下拉不应包含起点自己：\n%s", body)
	}

	csrf := hiddenInputMetaOrHiddenValue(t, body)
	response := machineMapPost(t, handler, cookie, "/ui/topology/measure", csrf,
		url.Values{"from": {"self"}, "to": {"NAS"}})
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("实测提交状态码 = %d，应为 303", response.StatusCode)
	}
	if location := response.Header.Get("Location"); location != "/ui/topology/?from=self&measured=1&to=NAS" {
		t.Fatalf("实测后应带起终点回到机器地图：%s", location)
	}
	if !deps.measure.measure || deps.measure.from != "self" || deps.measure.to != "NAS" {
		t.Fatalf("实测入口参数错误：%+v", deps.measure)
	}

	body = machineMapGet(t, handler, cookie, "/ui/topology/?from=self&to=NAS&measured=1")
	for _, want := range []string{
		"能直接连。走局域网「办公网」最快，1.2 毫秒。", "推荐", "64 毫秒",
		"比较的是建立连接要多久，不是下载速度。刚刚测的。",
		`class="w5"`, `class="w100"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("实测结果缺少 %q：\n%s", want, body)
		}
	}
	if deps.measure.measure {
		t.Fatal("打开结果页只读历史，不应再次实测")
	}
}

func TestMachineMapMeasureErrorKeepsForm(t *testing.T) {
	deps := machineMapTestDeps{
		source:  &stubTopologySource{data: machineMapFixture()},
		measure: &stubRouteMeasurer{err: &TopologyInvalidInputError{Message: "机器地图里没有这台机器：不存在"}},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	csrf := machineMapCSRF(t, handler, cookie)
	response := machineMapPost(t, handler, cookie, "/ui/topology/measure", csrf,
		url.Values{"from": {"self"}, "to": {"不存在"}})
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("实测错误状态码 = %d，应为 400", response.StatusCode)
	}
	body := readResponseBody(t, response)
	if !strings.Contains(body, "机器地图里没有这台机器：不存在") {
		t.Fatalf("错误提示应显示在表单区：\n%s", body)
	}
}

func TestMachineMapOrganizeFlowAndMutualExclusionInterfaces(t *testing.T) {
	deps := machineMapTestDeps{
		source: &stubTopologySource{data: machineMapFixture()},
		organizer: &stubTopologyOrganizer{
			round: &TopologyOrganizeRoundView{
				State: "running", StageText: "识别每台机器的网卡地址", Message: "已识别 1/3 台机器：工作站",
				Total: 3, Completed: 1, Refreshing: true,
				Events: []string{"已识别 1/3 台机器：工作站"},
			},
			result: &TopologyOrganizeResultView{
				SummaryText: "看了 3 台机器，连上 2 台。下面 1 条有把握，已经替你勾好，直接点登记就行。",
				Checked: TopologySuggestionSectionView{
					Count: 1,
					MachineRows: []TopologySuggestionMachineRowView{{
						DeviceName: "NAS",
						Items: []TopologySuggestionItemView{{
							ID:        "add-address:NAS:net-1:192.0.2.60",
							Title:     "把 NAS 加入办公网",
							ShortText: "局域网：办公网，192.0.2.60",
							Reason:    "识别到地址。", Checked: true,
						}},
					}},
				},
				Unreachable: []TopologyOrganizeUnreachableView{{
					DeviceName: "游离机器", Reason: "没有保存登录信息，无法登录。",
					Detail: "全部服务器条目都连不上：没有保存登录信息",
				}},
				SiteOptions: []TopologySiteOptionView{{SiteID: "site-1", Path: "公司"}},
			},
			applyResult: TopologyOrganizeApplyResult{Applied: 1, Skipped: 1},
		},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	csrf := machineMapCSRF(t, handler, cookie)

	response := machineMapPost(t, handler, cookie, "/ui/topology/organize", csrf, url.Values{})
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/ui/topology/organize/round" {
		t.Fatalf("发起整理应跳转进度页：%d %s", response.StatusCode, response.Header.Get("Location"))
	}
	if deps.organizer.started != 1 {
		t.Fatalf("整理只应发起一次，实际 %d 次", deps.organizer.started)
	}

	body := machineMapGet(t, handler, cookie, "/ui/topology/organize/round")
	for _, want := range []string{
		"识别每台机器的网卡地址 · 已识别 1/3 台机器：工作站",
		"已完成 1/3 台", `hx-get="/ui/topology/organize/round" hx-trigger="every 1s"`,
		"取消整理", "逐台结果", "已识别 1/3 台机器：工作站",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("进度页缺少 %q：\n%s", want, body)
		}
	}
	if strings.Contains(body, "拓扑") {
		t.Fatalf("进度页不应出现「拓扑」二字：\n%s", body)
	}

	response = machineMapPost(t, handler, cookie, "/ui/topology/organize/cancel", csrf, url.Values{})
	if response.StatusCode != http.StatusSeeOther || deps.organizer.cancelled != 1 {
		t.Fatalf("取消整理状态码 = %d，取消调用 %d 次", response.StatusCode, deps.organizer.cancelled)
	}

	body = machineMapGet(t, handler, cookie, "/ui/topology/organize/result")
	for _, want := range []string{
		"看了 3 台机器，连上 2 台。下面 1 条有把握，已经替你勾好，直接点登记就行。",
		"NAS", "局域网：办公网，192.0.2.60", "识别到地址。",
		"连不上的机器（1 台）", "没有保存登录信息，无法登录。", "技术细节",
		"全部服务器条目都连不上：没有保存登录信息",
		`name="suggestion" value="add-address:NAS:net-1:192.0.2.60"`,
		"登记勾选的建议", `action="/ui/topology/organize/apply"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("结果页缺少 %q：\n%s", want, body)
		}
	}
	if strings.Contains(body, "拓扑") {
		t.Fatalf("结果页不应出现「拓扑」二字：\n%s", body)
	}

	response = machineMapPost(t, handler, cookie, "/ui/topology/organize/apply", csrf, url.Values{
		"suggestion": {"add-address:NAS:net-1:192.0.2.60"},
	})
	if response.StatusCode != http.StatusSeeOther ||
		response.Header.Get("Location") != "/ui/topology/?notice=applied&count=1&skipped=1" {
		t.Fatalf("应用建议应回到机器地图并提示条数：%d %s",
			response.StatusCode, response.Header.Get("Location"))
	}
	if len(deps.organizer.selection.IDs) != 1 {
		t.Fatalf("应把勾选建议交给整理入口：%+v", deps.organizer.selection)
	}
}

func TestMachineMapResultGroupsCheckedUncheckedLinksAndSiteOptions(t *testing.T) {
	createID := "create-network:physical:192.168.50.0/24"
	deps := machineMapTestDeps{
		source: &stubTopologySource{data: machineMapFixture()},
		organizer: &stubTopologyOrganizer{
			result: &TopologyOrganizeResultView{
				SummaryText:         "看了 21 台机器，连上 19 台。下面 28 条有把握，已经替你勾好，直接点登记就行。",
				DefaultCheckedCount: 1,
				Checked: TopologySuggestionSectionView{
					Count: 2,
					CreateItems: []TopologySuggestionItemView{{
						ID: createID, Title: "新建局域网", ShortText: "新建物理局域网「默认地点局域网」，网段 192.168.50.0/24",
						Reason: "两台机器在同一个局域网里。", Checked: true,
						IsCreateNetwork: true, NewNetworkName: "默认地点局域网",
						NewNetworkRange: "192.168.50.0/24", CreateSiteName: "默认地点",
						CreateSiteSelected: true, NewNetworkPhysical: true,
						NetworkTypeLabel: "物理局域网", SiteOptions: []TopologySiteOptionView{
							{SiteID: "site-1", Path: "公司"},
						},
						SiteNameOptions: []string{"公司"},
					}},
					MachineRows: []TopologySuggestionMachineRowView{{
						DeviceName: "NAS",
						Items: []TopologySuggestionItemView{{
							ID: "add-address:NAS:net-1:192.0.2.60", Title: "把 NAS 加入办公网",
							ShortText: "局域网：办公网，192.0.2.60", Reason: "识别到地址。", Checked: true,
							LinkedSuggestionIDs: []string{"remove-address:NAS:东区机房:192.0.2.60"},
						}},
					}},
					LinkRows: []TopologySuggestionLinkRowView{{
						FromNetworkName: "家A局域网",
						Targets: []TopologySuggestionLinkTargetView{{
							ID: "add-link:a:b", Network: "机房局域网",
							Reason: "实测从 工作站 连到 机房机器，1.5 毫秒。", Checked: true,
						}},
					}},
					LinkCount: 1,
				},
				Unchecked: TopologySuggestionSectionView{
					Count: 2,
					MachineRows: []TopologySuggestionMachineRowView{{
						DeviceName: "笔记本",
						Items: []TopologySuggestionItemView{{
							ID: "add-address:笔记本:net-1:192.0.2.70", Title: "把笔记本加入办公网",
							ShortText: "局域网：办公网，192.0.2.70", Reason: "只按网段推断，没有登录核对。",
							Checked: false,
						}},
					}},
					LinkRows: []TopologySuggestionLinkRowView{{
						FromNetworkName: "虚拟网",
						Targets: []TopologySuggestionLinkTargetView{{
							ID: "add-link:c:d", Network: "办公网",
							Reason: "可能是经虚拟局域网转过去的。", Checked: false,
						}},
					}},
					LinkCount: 1,
				},
				SiteOptions: []TopologySiteOptionView{{SiteID: "site-1", Path: "公司"}},
			},
		},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	body := machineMapGet(t, handler, cookie, "/ui/topology/organize/result")
	for _, want := range []string{
		"新局域网（1 条）", "这是哪里？",
		`name="network_place_` + createID + `" value="默认地点"`,
		`placeholder="例如：家、公司、机房"`, `maxlength="40"`, `autocomplete="off"`,
		`<datalist id="map-site-options-create-network-physical-192-168-50-0-24">`,
		`<option value="公司">`,
		"还有 2 条拿不准，默认不登记", "局域网：办公网，192.0.2.70",
		"只按网段推断，没有登录核对。", "可能是经虚拟局域网转过去的。",
		"实测从 工作站 连到 机房机器，1.5 毫秒。",
		`data-linked=`,
		"登记勾选的建议",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("结果页缺少 %q：\n%s", want, body)
		}
	}
	// 地点文字输入框应排在网络名字前面。
	placeIndex := strings.Index(body, `name="network_place_`+createID+`"`)
	nameIndex := strings.Index(body, `name="network_name_`+createID+`"`)
	if placeIndex < 0 || nameIndex < 0 || placeIndex > nameIndex {
		t.Fatalf("地点输入框应排在网络名字前面：\n%s", body)
	}
	if strings.Contains(body, `<select name="network_site_`+createID+`"`) {
		t.Fatalf("要新建地点时不应再输出地点下拉框：\n%s", body)
	}
}

func TestMachineMapResultPlaceInputDatalistAndLegacySiteSelect(t *testing.T) {
	placeID := "create-network:physical:192.168.51.0/24"
	noSiteID := "create-network:physical:192.168.52.0/24"
	legacyID := "create-network:physical:192.168.53.0/24"
	placeItem := TopologySuggestionItemView{
		ID: placeID, Title: "新建局域网", ShortText: "新建物理局域网「地点 1 的局域网」",
		Checked: true, IsCreateNetwork: true, NewNetworkName: "地点 1 的局域网",
		CreateSiteName: "地点 1", NewNetworkPhysical: true,
		NetworkTypeLabel: "物理局域网", SiteNameOptions: []string{"家A"},
	}
	noSiteItem := TopologySuggestionItemView{
		ID: noSiteID, Title: "新建局域网", ShortText: "新建物理局域网「地点 2 的局域网」",
		Checked: true, IsCreateNetwork: true, NewNetworkName: "地点 2 的局域网",
		CreateSiteName: "地点 2", NewNetworkPhysical: true,
		NetworkTypeLabel: "物理局域网",
	}
	legacyItem := TopologySuggestionItemView{
		ID: legacyID, Title: "新建局域网", ShortText: "新建物理局域网「默认地点局域网」",
		Checked: true, IsCreateNetwork: true, NewNetworkName: "默认地点局域网",
		NewNetworkPhysical: true, NetworkTypeLabel: "物理局域网",
		SiteOptions:    []TopologySiteOptionView{{SiteID: "site-1", Path: "公司"}},
		SelectedSiteID: "site-1",
	}
	deps := machineMapTestDeps{
		source: &stubTopologySource{data: machineMapFixture()},
		organizer: &stubTopologyOrganizer{
			result: &TopologyOrganizeResultView{
				SummaryText: "看了 2 台机器，连上 2 台。下面 3 条有把握，已经替你勾好，直接点登记就行。",
				Checked: TopologySuggestionSectionView{
					Count:       3,
					CreateItems: []TopologySuggestionItemView{placeItem, noSiteItem, legacyItem},
				},
			},
		},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	body := machineMapGet(t, handler, cookie, "/ui/topology/organize/result")
	for _, want := range []string{
		`name="network_place_` + placeID + `" value="地点 1"`,
		`list="map-site-options-create-network-physical-192-168-51-0-24"`,
		`<datalist id="map-site-options-create-network-physical-192-168-51-0-24">`,
		`<option value="家A">`,
		`name="network_place_` + noSiteID + `" value="地点 2"`,
		`<select name="network_site_` + legacyID + `">`,
		`<option value="site-1" selected>公司</option>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("结果页缺少 %q：\n%s", want, body)
		}
	}
	if strings.Count(body, "<datalist") != 1 {
		t.Fatalf("没有已有地点的建议不应输出 datalist：\n%s", body)
	}
	start := strings.Index(body, `name="network_place_`+noSiteID+`"`)
	if start < 0 {
		t.Fatalf("缺少地点输入框：\n%s", body)
	}
	end := start + strings.Index(body[start:], ">")
	if strings.Contains(body[start:end], "list=") {
		t.Fatalf("没有已有地点时输入框不应指向 datalist：\n%s", body)
	}
	if strings.Contains(body, `<select name="network_site_`+placeID+`"`) ||
		strings.Contains(body, `<select name="network_site_`+noSiteID+`"`) {
		t.Fatalf("要新建地点的建议不应输出地点下拉框：\n%s", body)
	}
}

func TestMachineMapApplyErrorReturnsToResultPageAndKeepsSelection(t *testing.T) {
	createID := "create-network:physical:192.168.50.0/24"
	addID := "add-address:乙:机房:172.24.200.47"
	removeID := "remove-address:甲:机房:172.24.200.47"
	resultView := &TopologyOrganizeResultView{
		SummaryText: "看了 2 台机器，连上 2 台。下面 2 条有把握，已经替你勾好，直接点登记就行。",
		Checked: TopologySuggestionSectionView{
			Count: 2,
			CreateItems: []TopologySuggestionItemView{{
				ID: createID, Title: "新建局域网", ShortText: "新建物理局域网「默认地点局域网」",
				Checked: true, IsCreateNetwork: true, NewNetworkName: "默认地点局域网",
				CreateSiteName: "默认地点", CreateSiteSelected: true,
				NewNetworkPhysical: true, NetworkTypeLabel: "物理局域网",
				SiteOptions: []TopologySiteOptionView{{SiteID: "site-1", Path: "公司"}},
			}},
			MachineRows: []TopologySuggestionMachineRowView{
				{
					DeviceName: "甲",
					Items: []TopologySuggestionItemView{{
						ID: removeID, Title: "甲：去掉「机房」里的地址 172.24.200.47",
						ShortText: "去掉「机房」里的地址 172.24.200.47",
						Checked:   true, Kind: string(models.SuggestionRemoveAddress),
						DeviceName: "甲", OldNetworkName: "机房", OldAddress: "172.24.200.47",
					}},
				},
				{
					DeviceName: "乙",
					Items: []TopologySuggestionItemView{{
						ID: addID, Title: "乙：登记到局域网「机房」，地址 172.24.200.47",
						ShortText: "局域网：机房，172.24.200.47",
						Checked:   true, Kind: string(models.SuggestionAddAddress),
						DeviceName: "乙", NetworkName: "机房", Address: "172.24.200.47",
					}},
				},
			},
		},
		SiteOptions: []TopologySiteOptionView{{SiteID: "site-1", Path: "公司"}},
	}
	deps := machineMapTestDeps{
		source: &stubTopologySource{data: machineMapFixture()},
		organizer: &stubTopologyOrganizer{
			result: resultView,
			applyErr: &store.SuggestionApplyError{
				SuggestionID: addID, SuggestionTitle: "乙：登记到局域网「机房」，地址 172.24.200.47",
				Err: &store.TopologyValidationError{Message: "网络 机房 的地址 172.24.200.47 已被设备 甲 占用"},
			},
		},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	csrf := machineMapCSRF(t, handler, cookie)
	response := machineMapPost(t, handler, cookie, "/ui/topology/organize/apply", csrf, url.Values{
		"suggestion":                {createID, addID},
		"network_name_" + createID:  {"机房新名字"},
		"network_place_" + createID: {"办公室"},
		"network_site_" + createID:  {"site-1"},
	})
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("校验类失败状态码 = %d，应为 400", response.StatusCode)
	}
	body := readResponseBody(t, response)
	for _, want := range []string{
		"一条都没有登记", "哪条建议：乙：登记到局域网「机房」，地址 172.24.200.47",
		"网络「机房」的地址 172.24.200.47 已经登记给设备「甲」了。",
		"先勾上“甲：去掉「机房」里的地址 172.24.200.47”，或取消这一条。",
		`value="` + addID + `" checked`,
		`value="` + createID + `" checked`,
		`name="network_name_` + createID + `" value="机房新名字"`,
		`name="network_place_` + createID + `" value="办公室"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("失败后结果页缺少 %q：\n%s", want, body)
		}
	}
	if deps.organizer.selection.NetworkPlaces[createID] != "办公室" ||
		deps.organizer.selection.NetworkSites[createID] != "site-1" {
		t.Fatalf("表单应同时保留地点文字与既有地点选项解析：%+v", deps.organizer.selection)
	}
	if strings.Contains(body, `value="`+removeID+`" checked`) {
		t.Fatalf("没有勾选的「去掉」建议不应被重新勾上：\n%s", body)
	}
}

func TestMachineMapApplyInternalErrorUsesGenericTextAndLogs(t *testing.T) {
	addID := "add-address:NAS:net-1:192.0.2.60"
	var logged []string
	deps := machineMapTestDeps{
		source: &stubTopologySource{data: machineMapFixture()},
		logf: func(format string, arguments ...any) {
			logged = append(logged, fmt.Sprintf(format, arguments...))
		},
		organizer: &stubTopologyOrganizer{
			result: &TopologyOrganizeResultView{
				SummaryText: "看了 3 台机器，连上 2 台。下面 1 条有把握，已经替你勾好，直接点登记就行。",
				Checked: TopologySuggestionSectionView{
					Count: 1,
					MachineRows: []TopologySuggestionMachineRowView{{
						DeviceName: "NAS",
						Items: []TopologySuggestionItemView{{
							ID: addID, Title: "把 NAS 加入办公网", ShortText: "局域网：办公网，192.0.2.60",
							Checked: true,
						}},
					}},
				},
			},
			applyErr: errors.New("database is locked"),
		},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	csrf := machineMapCSRF(t, handler, cookie)
	response := machineMapPost(t, handler, cookie, "/ui/topology/organize/apply", csrf, url.Values{
		"suggestion": {addID},
	})
	if response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("内部错误状态码 = %d，应为 500", response.StatusCode)
	}
	body := readResponseBody(t, response)
	for _, want := range []string{"一条都没有登记", "登记建议失败，请稍后重试。"} {
		if !strings.Contains(body, want) {
			t.Fatalf("内部错误页面缺少 %q：\n%s", want, body)
		}
	}
	if strings.Contains(body, "database is locked") {
		t.Fatalf("内部错误原文不应显示给使用者：\n%s", body)
	}
	joined := strings.Join(logged, "\n")
	if !strings.Contains(joined, "database is locked") {
		t.Fatalf("内部错误原文应写进日志，实际日志：%q", joined)
	}
}

func TestMachineMapAppliedNoticeExplainsSkippedLinks(t *testing.T) {
	deps := machineMapTestDeps{
		source: &stubTopologySource{data: machineMapFixture()},
		organizer: &stubTopologyOrganizer{
			applyResult: TopologyOrganizeApplyResult{Applied: 1, SkippedLinks: 2},
		},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	csrf := machineMapCSRF(t, handler, cookie)
	response := machineMapPost(t, handler, cookie, "/ui/topology/organize/apply", csrf, url.Values{
		"suggestion": {"add-address:NAS:net-1:192.0.2.60"},
	})
	wantLocation := "/ui/topology/?notice=applied&count=1&skipped_links=2"
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != wantLocation {
		t.Fatalf("应用后应带跳过条数回到机器地图：%d %s",
			response.StatusCode, response.Header.Get("Location"))
	}
	body := machineMapGet(t, handler, cookie, wantLocation)
	for _, want := range []string{
		"已登记 1 条。", "已跳过 2 条依赖未勾选新建局域网的互通建议。",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("完成提示缺少 %q：\n%s", want, body)
		}
	}
}

func TestMachineMapPendingSuggestionBanner(t *testing.T) {
	deps := machineMapTestDeps{
		source:    &stubTopologySource{data: machineMapFixture()},
		organizer: &stubTopologyOrganizer{pending: true},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	body := machineMapGet(t, handler, cookie, "/ui/topology/")
	if !strings.Contains(body, "上次整理的建议还没处理") ||
		!strings.Contains(body, `href="/ui/topology/organize/result"`) {
		t.Fatalf("机器地图应显示待处理建议横幅：\n%s", body)
	}
}

func TestMachineMapClientPageIsReadOnly(t *testing.T) {
	deps := machineMapTestDeps{
		source:  &stubTopologySource{data: machineMapFixture()},
		measure: &stubRouteMeasurer{},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleClient, deps)
	body := machineMapGet(t, handler, cookie, "/ui/topology/")
	for _, want := range []string{
		"这台电脑只能查看机器地图；修改请到中心机的管理页面。",
		"从 工作站（本机） 测", `<input type="hidden" name="from" value="self">`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("电脑实例机器地图缺少 %q：\n%s", want, body)
		}
	}
	for _, hidden := range []string{
		`action="/ui/topology/organize"`, "自动整理", "一键修正", "不再提示",
		`href="/ui/devices/new"`,
	} {
		if strings.Contains(body, hidden) {
			t.Fatalf("电脑实例机器地图不应出现 %q：\n%s", hidden, body)
		}
	}

	csrf := hiddenInputMetaOrHiddenValue(t, body)
	response := machineMapPost(t, handler, cookie, "/ui/topology/organize", csrf, url.Values{})
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("电脑不应有自动整理接口，状态码 = %d", response.StatusCode)
	}
}

func TestMachineMapWriteRoutesRequireSessionAndCSRF(t *testing.T) {
	deps := machineMapTestDeps{
		source:    &stubTopologySource{data: machineMapFixture()},
		organizer: &stubTopologyOrganizer{},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)

	// 无会话：页面与写接口都被拦下。
	response := doGet(t, handler, "127.0.0.1:18080", "/ui/topology/organize/round")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("无会话访问进度页状态码 = %d，应为 401", response.StatusCode)
	}
	request := httptest.NewRequest(http.MethodPost, "/ui/topology/organize", strings.NewReader(""))
	request.Host = "127.0.0.1:18080"
	request.Header.Set("Origin", "http://127.0.0.1:18080")
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Result().StatusCode != http.StatusForbidden {
		t.Fatalf("缺防跨站请求伪造令牌状态码 = %d，应为 403", recorder.Result().StatusCode)
	}

	// 缺起点或终点时表单错误返回 400。
	csrf := machineMapCSRF(t, handler, cookie)
	response = machineMapPost(t, handler, cookie, "/ui/topology/measure", csrf, url.Values{"from": {"self"}})
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("缺终点状态码 = %d，应为 400", response.StatusCode)
	}
}

func TestMachineMapNavigationAvailableForEveryRole(t *testing.T) {
	for _, role := range []Role{RoleStandalone, RoleClient} {
		deps := machineMapTestDeps{source: &stubTopologySource{data: machineMapFixture()}}
		handler, cookie := newMachineMapTestHandler(t, role, deps)
		body := machineMapGet(t, handler, cookie, "/ui/more/")
		if !strings.Contains(body, "机器地图") || !strings.Contains(body, `/ui/topology/`) {
			t.Fatalf("%v 的更多菜单应包含机器地图入口：\n%s", role, body)
		}
	}
}
