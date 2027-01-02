package webuitopology

// 机器地图自动整理入口的测试：进度、单轮互斥、取消、重启后无任务、结
// 果分组与应用建议。整理执行函数用替身注入，不登录任何服务器。

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/netdetect"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

type organizeFixture struct {
	store     *store.Store
	organizer webui.TopologyOrganizer
	run       *fakeOrganizeRun
}

// fakeOrganizeRun 记录整理执行并可控完成。
type fakeOrganizeRun struct {
	mu             chan struct{}
	calls          int
	progress       []netdetect.ProgressEvent
	report         *netdetect.OrganizeReport
	err            error
	waitForContext bool
	started        chan struct{}
}

func (f *fakeOrganizeRun) run(ctx context.Context, opts netdetect.OrganizeOptions) (*netdetect.OrganizeReport, error) {
	f.calls++
	if f.started != nil {
		close(f.started)
	}
	for _, event := range f.progress {
		if opts.Progress != nil {
			opts.Progress(event)
		}
	}
	if f.waitForContext {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.report, f.err
}

func newOrganizeFixture(t *testing.T) *organizeFixture {
	t.Helper()
	st, _, _, _ := seedVault(t)
	fake := &fakeOrganizeRun{}
	organizer := NewOrganizer(OrganizerDeps{
		OpenStore: func() (*store.Store, func(), error) { return st, func() {}, nil },
		Context:   context.Background(),
		Now:       func() time.Time { return time.Now() },
		Run:       fake.run,
	})
	return &organizeFixture{store: st, organizer: organizer, run: fake}
}

func (f *organizeFixture) siteID(t *testing.T, name string) string {
	t.Helper()
	sites, err := f.store.ListSites()
	if err != nil {
		t.Fatal(err)
	}
	for _, site := range sites {
		if site.Name == name {
			return site.ID
		}
	}
	t.Fatalf("找不到地点 %s", name)
	return ""
}

func (f *organizeFixture) deviceID(t *testing.T, name string) string {
	t.Helper()
	device, err := f.store.GetDevice(name)
	if err != nil {
		t.Fatal(err)
	}
	return device.ID
}

func (f *organizeFixture) report() *netdetect.OrganizeReport {
	report := &netdetect.OrganizeReport{
		Results: []netdetect.DetectResult{
			{DeviceID: f.deviceID2("工作站"), DeviceName: "工作站", Status: netdetect.DetectIdentified},
			{DeviceID: f.deviceID2("NAS"), DeviceName: "NAS", Status: netdetect.DetectIdentified},
			{DeviceID: f.deviceID2("游离机器"), DeviceName: "游离机器",
				Status: netdetect.DetectUnreachable, Reason: "全部服务器条目都连不上：没有保存登录信息"},
		},
	}
	report.Summary = netdetect.OrganizeSummary{TotalDevices: 3, IdentifiedDevices: 2}
	return report
}

func (f *organizeFixture) deviceID2(name string) string {
	device, err := f.store.GetDevice(name)
	if err != nil {
		return name
	}
	return device.ID
}

func waitUntil(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("等待条件超时")
}

func TestOrganizeRoundRunsProgressAndStoresResult(t *testing.T) {
	fixture := newOrganizeFixture(t)
	fixture.run.progress = []netdetect.ProgressEvent{
		{Stage: netdetect.StageDetect, Total: 3, Completed: 1, DeviceName: "工作站",
			Message: "已识别 1/3 台机器：工作站"},
		{Stage: netdetect.StageLink, Total: 2, Completed: 2,
			Message: "互通检查完成"},
	}
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{
		{ID: "add-address:NAS:net-home:192.168.1.60", Kind: models.SuggestionAddAddress,
			DeviceID: fixture.deviceID2("NAS"), DeviceName: "NAS",
			Title: "把 NAS 加入家A局域网", Reason: "识别到地址。", DefaultChecked: true,
			NetworkID: "net-home", NetworkName: "家A局域网", Address: "192.168.1.60"},
	}
	fixture.run.report = report

	if err := fixture.organizer.StartTopologyOrganize(webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		round, _ := fixture.organizer.TopologyOrganizeRound()
		return round != nil && round.State == "done"
	})
	round, err := fixture.organizer.TopologyOrganizeRound()
	if err != nil {
		t.Fatal(err)
	}
	if round.Message != "整理完成。" || round.Refreshing || len(round.Events) != 2 ||
		round.Events[0] != "已识别 1/3 台机器：工作站" {
		t.Fatalf("进度页数据错误：%+v", round)
	}
	pending, err := fixture.organizer.TopologyOrganizePending()
	if err != nil {
		t.Fatal(err)
	}
	if !pending {
		t.Fatal("有建议且未处理时应提示待处理")
	}
	result, err := fixture.organizer.TopologyOrganizeResult()
	if err != nil {
		t.Fatal(err)
	}
	if result.SummaryText != "看了 3 台机器，连上 2 台。下面 1 条有把握，已经替你勾好，直接点登记就行。" {
		t.Fatalf("结果摘要错误：%q", result.SummaryText)
	}
	if len(result.Groups) != 1 || result.Groups[0].Title != "补上地址" || result.Groups[0].Count != 1 {
		t.Fatalf("建议分组错误：%+v", result.Groups)
	}
	if len(result.Unreachable) != 1 || result.Unreachable[0].DeviceName != "游离机器" ||
		!strings.Contains(result.Unreachable[0].Reason, "没有保存登录信息") {
		t.Fatalf("连不上的机器应折叠列出：%+v", result.Unreachable)
	}
	if len(result.SiteOptions) == 0 {
		t.Fatalf("新建网络表单应带地点选项：%+v", result.SiteOptions)
	}
}

func TestOrganizeSingleRoundMutex(t *testing.T) {
	fixture := newOrganizeFixture(t)
	fixture.run.waitForContext = true
	fixture.run.started = make(chan struct{})
	if err := fixture.organizer.StartTopologyOrganize(webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	<-fixture.run.started
	// 整理进行中再次发起：不报错，也不新开一轮。
	if err := fixture.organizer.StartTopologyOrganize(webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	if fixture.run.calls != 1 {
		t.Fatalf("同一时间只应有一轮整理，实际执行 %d 次", fixture.run.calls)
	}
	round, err := fixture.organizer.TopologyOrganizeRound()
	if err != nil {
		t.Fatal(err)
	}
	if round.State != "running" {
		t.Fatalf("整理应仍在进行：%+v", round)
	}
	if err := fixture.organizer.CancelTopologyOrganize(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		round, _ := fixture.organizer.TopologyOrganizeRound()
		return round != nil && round.State == "cancelled"
	})
	result, err := fixture.organizer.TopologyOrganizeResult()
	if err != nil {
		t.Fatal(err)
	}
	if result != nil {
		t.Fatalf("取消的整理不应保存结果：%+v", result)
	}
	pending, _ := fixture.organizer.TopologyOrganizePending()
	if pending {
		t.Fatal("取消后不应提示待处理建议")
	}
}

func TestOrganizeRestartHasNoTaskOrResult(t *testing.T) {
	st, _, _, _ := seedVault(t)
	fresh := NewOrganizer(OrganizerDeps{
		OpenStore: func() (*store.Store, func(), error) { return st, func() {}, nil },
		Context:   context.Background(),
	})
	round, err := fresh.TopologyOrganizeRound()
	if err != nil || round != nil {
		t.Fatalf("重启后不应有整理任务：%+v %v", round, err)
	}
	result, err := fresh.TopologyOrganizeResult()
	if err != nil || result != nil {
		t.Fatalf("重启后不应有整理结果：%+v %v", result, err)
	}
	pending, err := fresh.TopologyOrganizePending()
	if err != nil || pending {
		t.Fatalf("重启后不应提示待处理建议：%v", err)
	}
}

func TestOrganizeApplyPartialSelectionWritesStore(t *testing.T) {
	fixture := newOrganizeFixture(t)
	homeID := networkIDByName(t, fixture.store, "家A局域网")
	cloudID := fixture.deviceID2("云主机")
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{
		{ID: "add-address:云主机:" + homeID + ":192.168.1.60", Kind: models.SuggestionAddAddress,
			DeviceID: cloudID, DeviceName: "云主机",
			Title: "把 NAS 加入家A局域网", Reason: "识别到地址。", DefaultChecked: true,
			NetworkID: homeID, NetworkName: "家A局域网", Address: "192.168.1.60"},
		{ID: "add-address:云主机:" + homeID + ":192.168.1.61", Kind: models.SuggestionAddAddress,
			DeviceID: cloudID, DeviceName: "云主机",
			Title: "把 NAS 的另一个地址加入家A局域网", Reason: "识别到地址。",
			NetworkID: homeID, NetworkName: "家A局域网", Address: "192.168.1.61"},
	}
	fixture.run.report = report
	if err := fixture.organizer.StartTopologyOrganize(webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		result, _ := fixture.organizer.TopologyOrganizeResult()
		return result != nil
	})

	result, err := fixture.organizer.ApplyTopologyOrganizeSuggestions(webui.TopologySuggestionSelection{
		IDs: []string{"add-address:云主机:" + homeID + ":192.168.1.60"},
	}, webui.TopologyWriteSource{RemoteAddress: "192.0.2.9"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Applied != 1 {
		t.Fatalf("应只应用勾选的一条建议：%+v", result)
	}
	memberships, err := fixture.store.ListNetworkMemberships("云主机")
	if err != nil {
		t.Fatal(err)
	}
	var sawSelected, sawUnselected bool
	for _, membership := range memberships {
		switch membership.Address {
		case "192.168.1.60":
			sawSelected = true
		case "192.168.1.61":
			sawUnselected = true
		}
	}
	if !sawSelected || sawUnselected {
		t.Fatalf("未勾选的建议不应写入：%+v", memberships)
	}
	pending, _ := fixture.organizer.TopologyOrganizePending()
	if pending {
		t.Fatal("应用后不应再提示待处理")
	}
}

func TestOrganizeApplyCreateNetworkWithOverridesAndLinks(t *testing.T) {
	fixture := newOrganizeFixture(t)
	homeID := networkIDByName(t, fixture.store, "家A局域网")
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{
		{ID: "create-network:physical:192.168.50.0/24", Kind: models.SuggestionCreateNetwork,
			Title: "新建局域网 192.168.50.0/24", Reason: "多台机器在同一网关下。",
			NewNetwork: &models.NetworkSuggestionNetwork{
				Name: "新车间局域网", Type: models.NetworkPhysical,
				SiteID: fixture.siteID(t, "家A"), SiteName: "家A",
				NetworkRange: "192.168.50.0/24",
			}},
		{ID: "add-address:NAS:create-network:physical:192.168.50.0/24:192.168.50.60",
			Kind:     models.SuggestionAddAddress,
			DeviceID: fixture.deviceID2("NAS"), DeviceName: "NAS",
			Title: "把 NAS 加入新车间局域网", Reason: "识别到地址。",
			NetworkID: "create-network:physical:192.168.50.0/24", NetworkName: "新车间局域网",
			Address: "192.168.50.60", DefaultChecked: true},
		{ID: "add-link:" + homeID + ":create-network:physical:192.168.50.0/24",
			Kind:  models.SuggestionAddLink,
			Title: "登记家A局域网到新车间局域网的互通", Reason: "实测连通。",
			DefaultChecked: true,
			FromNetworkID:  homeID, FromNetworkName: "家A局域网",
			ToNetworkID: "create-network:physical:192.168.50.0/24", ToNetworkName: "新车间局域网"},
	}
	fixture.run.report = report
	if err := fixture.organizer.StartTopologyOrganize(webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		result, _ := fixture.organizer.TopologyOrganizeResult()
		return result != nil
	})

	result, err := fixture.organizer.ApplyTopologyOrganizeSuggestions(webui.TopologySuggestionSelection{
		IDs: []string{
			"create-network:physical:192.168.50.0/24",
			"add-address:NAS:create-network:physical:192.168.50.0/24:192.168.50.60",
			"add-link:" + homeID + ":create-network:physical:192.168.50.0/24",
		},
		NetworkNames: map[string]string{
			"create-network:physical:192.168.50.0/24": "改名车间网",
		},
	}, webui.TopologyWriteSource{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Applied != 3 || len(result.CreatedNetworks) != 1 || result.CreatedNetworks[0] != "改名车间网" {
		t.Fatalf("应用结果错误：%+v", result)
	}
	memberships, err := fixture.store.ListNetworkMemberships("NAS")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, membership := range memberships {
		if membership.NetworkName == "改名车间网" && membership.Address == "192.168.50.60" {
			found = true
		}
	}
	if !found {
		t.Fatalf("成员建议应写入改名后的网络：%+v", memberships)
	}
	links, err := fixture.store.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, link := range links {
		if link.FromNetworkName == "家A局域网" && link.ToNetworkName == "改名车间网" {
			found = true
		}
	}
	if !found {
		t.Fatalf("互通建议应按改名后的网络登记：%+v", links)
	}
}

func TestOrganizeApplyLinkWithoutCreateSkipsAndReports(t *testing.T) {
	fixture := newOrganizeFixture(t)
	homeID := networkIDByName(t, fixture.store, "家A局域网")
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{
		{ID: "create-network:physical:192.168.50.0/24", Kind: models.SuggestionCreateNetwork,
			Title: "新建局域网 192.168.50.0/24",
			NewNetwork: &models.NetworkSuggestionNetwork{
				Name: "新车间局域网", Type: models.NetworkPhysical,
				SiteID: fixture.siteID(t, "家A"),
			}},
		{ID: "add-link:" + homeID + ":create-network:physical:192.168.50.0/24",
			Kind: models.SuggestionAddLink, DefaultChecked: true,
			FromNetworkID: homeID, FromNetworkName: "家A局域网",
			ToNetworkID: "create-network:physical:192.168.50.0/24", ToNetworkName: "新车间局域网"},
	}
	fixture.run.report = report
	if err := fixture.organizer.StartTopologyOrganize(webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		result, _ := fixture.organizer.TopologyOrganizeResult()
		return result != nil
	})
	result, err := fixture.organizer.ApplyTopologyOrganizeSuggestions(webui.TopologySuggestionSelection{
		IDs: []string{"add-link:" + homeID + ":create-network:physical:192.168.50.0/24"},
	}, webui.TopologyWriteSource{})
	if err != nil {
		t.Fatalf("漏勾新建网络时不应报错，应自动跳过：%v", err)
	}
	if result.SkippedLinks != 1 || result.Applied != 0 {
		t.Fatalf("漏勾新建网络时应跳过 1 条互通：%+v", result)
	}
	links, err := fixture.store.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 0 {
		t.Fatalf("跳过的互通不应写入：%+v", links)
	}
}

func TestOrganizeApplyRegistrationChanged(t *testing.T) {
	fixture := newOrganizeFixture(t)
	homeID := networkIDByName(t, fixture.store, "家A局域网")
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{
		{ID: "remove-address:工作站:" + homeID + ":192.168.1.20", Kind: models.SuggestionRemoveAddress,
			DeviceID: fixture.deviceID2("工作站"), DeviceName: "工作站",
			OldNetworkID: homeID, OldNetworkName: "家A局域网", OldAddress: "192.168.1.20",
			Title: "删除工作站的旧地址"},
	}
	fixture.run.report = report
	if err := fixture.organizer.StartTopologyOrganize(webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		result, _ := fixture.organizer.TopologyOrganizeResult()
		return result != nil
	})
	// 先改掉登记，让建议里的旧地址失效。
	if _, err := fixture.store.EditNetworkMembershipWithSourceAndWarning(
		"工作站", "家A局域网", "192.168.1.21", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	_, err := fixture.organizer.ApplyTopologyOrganizeSuggestions(webui.TopologySuggestionSelection{
		IDs: []string{"remove-address:工作站:" + homeID + ":192.168.1.20"},
	}, webui.TopologyWriteSource{})
	if !errors.Is(err, store.ErrNetworkSuggestionRegistrationChanged) {
		t.Fatalf("登记变化应返回需要重新整理的错误：%v", err)
	}
}

func TestOrganizeDismissesAndRestoresIssues(t *testing.T) {
	fixture := newOrganizeFixture(t)
	issueID := "invalid-address|device-1|工作站|net-1|家A局域网|说明文字"
	if err := fixture.organizer.DismissTopologyIssue(issueID); err != nil {
		t.Fatal(err)
	}
	ids, err := fixture.organizer.TopologyDismissedIssueIDs()
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != issueID {
		t.Fatalf("不再提示列表应保存问题标识：%v", ids)
	}
	// 重复不再提示不产生重复项。
	if err := fixture.organizer.DismissTopologyIssue(issueID); err != nil {
		t.Fatal(err)
	}
	ids, _ = fixture.organizer.TopologyDismissedIssueIDs()
	if len(ids) != 1 {
		t.Fatalf("重复不再提示不应重复保存：%v", ids)
	}
	if err := fixture.organizer.RestoreTopologyIssue(issueID); err != nil {
		t.Fatal(err)
	}
	ids, err = fixture.organizer.TopologyDismissedIssueIDs()
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 0 {
		t.Fatalf("恢复后列表应清空：%v", ids)
	}
	value, ok, err := fixture.store.GetSetting("topology.dismissed_issues")
	if err != nil {
		t.Fatal(err)
	}
	if ok && value != "" {
		t.Fatalf("清空后应删除设置键：%q", value)
	}
}

func TestOrganizeApplySuggestionsRollsBackWholeBatch(t *testing.T) {
	fixture := newOrganizeFixture(t)
	homeID := networkIDByName(t, fixture.store, "家A局域网")
	createID := "create-network:physical:10.90.0.0/24"
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{
		{ID: createID, Kind: models.SuggestionCreateNetwork, Title: "新建局域网",
			DefaultChecked: true,
			NewNetwork: &models.NetworkSuggestionNetwork{
				Name: "回滚测试局域网", Type: models.NetworkPhysical,
				SiteID: fixture.siteID(t, "家A"), SiteName: "家A",
				NetworkRange: "10.90.0.0/24",
			}},
		{ID: "add-rollback", Kind: models.SuggestionAddAddress, Title: "加入新局域网",
			DefaultChecked: true, DeviceID: fixture.deviceID2("NAS"), DeviceName: "NAS",
			NetworkID: createID, NetworkName: "回滚测试局域网", Address: "10.90.0.5"},
		{ID: "add-link-bad", Kind: models.SuggestionAddLink, Title: "登记互通",
			DefaultChecked: true,
			FromNetworkID:  homeID, FromNetworkName: "家A局域网",
			ToNetworkID: "missing-network-id", ToNetworkName: "不存在的网络"},
	}
	fixture.run.report = report
	if err := fixture.organizer.StartTopologyOrganize(webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		result, _ := fixture.organizer.TopologyOrganizeResult()
		return result != nil
	})
	_, err := fixture.organizer.ApplyTopologyOrganizeSuggestions(webui.TopologySuggestionSelection{
		IDs: []string{createID, "add-rollback", "add-link-bad"},
	}, webui.TopologyWriteSource{})
	if err == nil {
		t.Fatal("互通引用不存在的网络时应整批失败")
	}
	networks, err := fixture.store.ListNetworks(store.NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, network := range networks {
		if network.Name == "回滚测试局域网" {
			t.Fatalf("失败后不应留下新建网络：%+v", network)
		}
	}
	memberships, err := fixture.store.ListNetworkMemberships("NAS")
	if err != nil {
		t.Fatal(err)
	}
	for _, membership := range memberships {
		if membership.NetworkName == "回滚测试局域网" {
			t.Fatalf("失败后不应留下新增成员：%+v", membership)
		}
	}
	links, err := fixture.store.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 0 {
		t.Fatalf("失败后不应留下互通：%+v", links)
	}
}

func TestOrganizeResultViewGroupsSectionsLinksAndUncertainItems(t *testing.T) {
	fixture := newOrganizeFixture(t)
	roomID := networkIDByName(t, fixture.store, "机房局域网")
	homeID := networkIDByName(t, fixture.store, "家A局域网")
	if _, err := fixture.store.AddNetwork(models.Network{Name: "NetBird", Type: models.NetworkVirtual}); err != nil {
		t.Fatal(err)
	}
	createID := "create-network:physical:10.90.0.0/24"
	removeID := "remove-address:甲:" + roomID + ":172.24.200.47"
	addID := "add-address:乙:" + roomID + ":172.24.200.47"
	uncertainID := "add-address:笔记本:" + homeID + ":192.168.1.70"
	report := fixture.report()
	report.Summary.TotalDevices = 21
	report.Summary.IdentifiedDevices = 19
	report.Results = append(report.Results, netdetect.DetectResult{
		DeviceID: "offline", DeviceName: "离线机", Status: netdetect.DetectUnreachable,
		Reason: "ssh dial: ssh: handshake failed: EOF",
	})
	report.Suggestions = []models.NetworkSuggestion{
		{ID: createID, Kind: models.SuggestionCreateNetwork, Title: "新建局域网",
			DefaultChecked: true, Reason: "两台机器在同一个局域网里。",
			NewNetwork: &models.NetworkSuggestionNetwork{
				Name: "默认地点局域网", Type: models.NetworkPhysical,
				CreateSiteName: "默认地点", NetworkRange: "10.90.0.0/24",
			}},
		{ID: removeID, Kind: models.SuggestionRemoveAddress,
			Title: "甲：去掉「机房」里的地址 172.24.200.47", DefaultChecked: true,
			DeviceID: fixture.deviceID2("工作站"), DeviceName: "甲",
			OldNetworkID: roomID, OldNetworkName: "机房", OldAddress: "172.24.200.47",
			Reason: "这是乙的网卡地址；甲是经乙的端口转发登录的。登录方式不受影响。"},
		{ID: addID, Kind: models.SuggestionAddAddress, DefaultChecked: true,
			Title:    "乙：登记到局域网「机房」，地址 172.24.200.47",
			DeviceID: fixture.deviceID2("NAS"), DeviceName: "乙",
			NetworkID: roomID, NetworkName: "机房", Address: "172.24.200.47",
			Reason: "登录 乙 看到它的网卡地址是 172.24.200.47。"},
		{ID: "add-virtual", Kind: models.SuggestionAddAddress, DefaultChecked: true,
			Title:    "工作站：登记到虚拟局域网「NetBird」，地址 100.64.0.8",
			DeviceID: fixture.deviceID2("工作站"), DeviceName: "工作站",
			NetworkID: networkIDByName(t, fixture.store, "NetBird"), NetworkName: "NetBird",
			Address: "100.64.0.8", Reason: "识别到 NetBird 地址。"},
		{ID: "fill-site", Kind: models.SuggestionFillSite, DefaultChecked: true,
			Title: "工作站：登记地点「海边」", DeviceID: fixture.deviceID2("工作站"),
			DeviceName: "工作站", SiteID: fixture.siteID(t, "家A"), SiteName: "海边",
			Reason: "它在「家A局域网」这个局域网里，那里登记的地点是「海边」。"},
		{ID: uncertainID, Kind: models.SuggestionAddAddress, DefaultChecked: false,
			Title:    "笔记本：登记到局域网「家A局域网」，地址 192.168.1.70",
			DeviceID: fixture.deviceID2("云主机"), DeviceName: "笔记本",
			NetworkID: homeID, NetworkName: "家A局域网", Address: "192.168.1.70",
			Reason: "只按网段推断，没有登录核对。"},
		{ID: "add-link:home:room", Kind: models.SuggestionAddLink, DefaultChecked: true,
			Title:         "登记「家A局域网」的机器能直接连到「机房局域网」",
			Reason:        "实测从 工作站 连到 机房机器，1.5 毫秒。",
			FromNetworkID: homeID, FromNetworkName: "家A局域网",
			ToNetworkID: roomID, ToNetworkName: "机房局域网"},
	}
	fixture.run.report = report
	if err := fixture.organizer.StartTopologyOrganize(webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		result, _ := fixture.organizer.TopologyOrganizeResult()
		return result != nil
	})
	result, err := fixture.organizer.TopologyOrganizeResult()
	if err != nil {
		t.Fatal(err)
	}
	if result.SummaryText != "看了 21 台机器，连上 19 台。下面 6 条有把握，已经替你勾好，直接点登记就行。" {
		t.Fatalf("摘要 = %q", result.SummaryText)
	}
	if len(result.Checked.CreateItems) != 1 {
		t.Fatalf("默认勾选的新局域网应排在最前：%+v", result.Checked.CreateItems)
	}
	createItem := result.Checked.CreateItems[0]
	if createItem.CreateSiteName != "默认地点" || !createItem.CreateSiteSelected ||
		createItem.SelectedSiteID != "" {
		t.Fatalf("新建地点应默认选中：%+v", createItem)
	}
	var shortTexts = map[string]bool{}
	var linkedRemove, linkedAdd *webui.TopologySuggestionItemView
	for rowIndex := range result.Checked.MachineRows {
		row := &result.Checked.MachineRows[rowIndex]
		for itemIndex := range row.Items {
			item := &row.Items[itemIndex]
			shortTexts[item.ShortText] = true
			if item.ID == removeID {
				linkedRemove = item
			}
			if item.ID == addID {
				linkedAdd = item
			}
		}
	}
	for _, want := range []string{
		"去掉「机房」里的地址 172.24.200.47",
		"局域网：机房，172.24.200.47",
		"虚拟局域网：NetBird，100.64.0.8",
		"地点：海边",
	} {
		if !shortTexts[want] {
			t.Fatalf("机器卡片短句缺少 %q：%+v", want, shortTexts)
		}
	}
	if linkedRemove == nil || linkedAdd == nil {
		t.Fatalf("缺少地址让出与接手建议：%+v", shortTexts)
	}
	if len(linkedRemove.LinkedSuggestionIDs) != 1 || linkedRemove.LinkedSuggestionIDs[0] != addID ||
		len(linkedAdd.LinkedSuggestionIDs) != 1 || linkedAdd.LinkedSuggestionIDs[0] != removeID {
		t.Fatalf("去掉与新增应互相联动：remove=%v add=%v",
			linkedRemove.LinkedSuggestionIDs, linkedAdd.LinkedSuggestionIDs)
	}
	if result.Unchecked.Count != 1 || len(result.Unchecked.MachineRows) != 1 ||
		result.Unchecked.MachineRows[0].Items[0].ShortText != "局域网：家A局域网，192.168.1.70" {
		t.Fatalf("默认不勾选的建议应放进拿不准的折叠区：%+v", result.Unchecked)
	}
	if len(result.Checked.LinkRows) != 1 || result.Checked.LinkCount != 1 ||
		result.Checked.LinkRows[0].Targets[0].Reason != "实测从 工作站 连到 机房机器，1.5 毫秒。" {
		t.Fatalf("互通建议应保留实测理由：%+v", result.Checked.LinkRows)
	}
	if len(result.Unreachable) == 0 {
		t.Fatal("应列出连不上的机器")
	}
	offline := result.Unreachable[len(result.Unreachable)-1]
	if strings.Contains(offline.Reason, "ssh dial:") ||
		strings.Contains(offline.Reason, "handshake failed") ||
		offline.Detail != "ssh dial: ssh: handshake failed: EOF" {
		t.Fatalf("连不上的原因应分类并把原文放进技术细节：%+v", offline)
	}
}

func TestOrganizeCreateNetworkSiteOverrideSelectsExistingSite(t *testing.T) {
	fixture := newOrganizeFixture(t)
	createID := "create-network:physical:10.90.0.0/24"
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{{
		ID: createID, Kind: models.SuggestionCreateNetwork, Title: "新建局域网",
		DefaultChecked: true,
		NewNetwork: &models.NetworkSuggestionNetwork{
			Name: "默认地点局域网", Type: models.NetworkPhysical,
			CreateSiteName: "默认地点", NetworkRange: "10.90.0.0/24",
		},
	}}
	fixture.run.report = report
	if err := fixture.organizer.StartTopologyOrganize(webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		result, _ := fixture.organizer.TopologyOrganizeResult()
		return result != nil
	})
	view, err := fixture.organizer.TopologyOrganizeResult()
	if err != nil {
		t.Fatal(err)
	}
	if view.Checked.CreateItems[0].CreateSiteName != "默认地点" ||
		!view.Checked.CreateItems[0].CreateSiteSelected {
		t.Fatalf("新建地点应默认选中：%+v", view.Checked.CreateItems[0])
	}
	existingSite := fixture.siteID(t, "家A")
	result, err := fixture.organizer.ApplyTopologyOrganizeSuggestions(webui.TopologySuggestionSelection{
		IDs:          []string{createID},
		NetworkSites: map[string]string{createID: existingSite},
	}, webui.TopologyWriteSource{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Applied != 1 {
		t.Fatalf("应用结果 = %+v", result)
	}
	sites, err := fixture.store.ListSites()
	if err != nil {
		t.Fatal(err)
	}
	for _, site := range sites {
		if site.Name == "默认地点" {
			t.Fatalf("选择已有地点后不应再新建默认地点：%+v", sites)
		}
	}
	networks, err := fixture.store.ListNetworks(store.NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, network := range networks {
		if network.Name == "默认地点局域网" && network.SiteID != existingSite {
			t.Fatalf("网络应建在选择的地点里：%+v", network)
		}
	}
}

// applyOrganizeReport 用固定的整理报告跑完一轮整理并应用结果页提交的
// 选择，返回应用结果。
func applyOrganizeReport(
	t *testing.T, fixture *organizeFixture, report *netdetect.OrganizeReport,
	selection webui.TopologySuggestionSelection,
) webui.TopologyOrganizeApplyResult {
	t.Helper()
	fixture.run.report = report
	if err := fixture.organizer.StartTopologyOrganize(webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		result, _ := fixture.organizer.TopologyOrganizeResult()
		return result != nil
	})
	result, err := fixture.organizer.ApplyTopologyOrganizeSuggestions(
		selection, webui.TopologyWriteSource{})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func siteByName(t *testing.T, fixture *organizeFixture, name string) []*models.Site {
	t.Helper()
	sites, err := fixture.store.ListSites()
	if err != nil {
		t.Fatal(err)
	}
	var matches []*models.Site
	for _, site := range sites {
		if site.Name == name {
			matches = append(matches, site)
		}
	}
	return matches
}

func networkByName(t *testing.T, fixture *organizeFixture, name string) *models.Network {
	t.Helper()
	networks, err := fixture.store.ListNetworks(store.NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, network := range networks {
		if network.Name == name {
			return network
		}
	}
	t.Fatalf("找不到网络 %s", name)
	return nil
}

func TestOrganizeApplyRenamePlaceUpdatesDefaultNetworkName(t *testing.T) {
	fixture := newOrganizeFixture(t)
	createID := "create-network:physical:10.20.0.0/24"
	addID := "add-address:NAS:" + createID + ":10.20.0.9"
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{
		{ID: createID, Kind: models.SuggestionCreateNetwork, Title: "新建局域网",
			DefaultChecked: true,
			NewNetwork: &models.NetworkSuggestionNetwork{
				Name: "地点 1 的局域网", Type: models.NetworkPhysical,
				SiteName: "地点 1", CreateSiteName: "地点 1", NetworkRange: "10.20.0.0/24",
			}},
		{ID: addID, Kind: models.SuggestionAddAddress, Title: "NAS 加入局域网",
			DefaultChecked: true, DeviceID: fixture.deviceID2("NAS"), DeviceName: "NAS",
			NetworkID: createID, NetworkName: "地点 1 的局域网",
			SiteName: "地点 1", Address: "10.20.0.9"},
	}
	result := applyOrganizeReport(t, fixture, report, webui.TopologySuggestionSelection{
		IDs:           []string{createID, addID},
		NetworkNames:  map[string]string{createID: "地点 1 的局域网"},
		NetworkPlaces: map[string]string{createID: "办公室"},
	})
	if result.Applied != 2 || len(result.CreatedNetworks) != 1 ||
		result.CreatedNetworks[0] != "办公室的局域网" {
		t.Fatalf("应用结果错误：%+v", result)
	}
	sites := siteByName(t, fixture, "办公室")
	if len(sites) != 1 {
		t.Fatalf("应新建地点「办公室」：%+v", sites)
	}
	network := networkByName(t, fixture, "办公室的局域网")
	if network.SiteID != sites[0].ID {
		t.Fatalf("网络应覆盖新地点：%+v", network)
	}
	if len(siteByName(t, fixture, "地点 1")) != 0 {
		t.Fatal("改名后不应再新建默认地点「地点 1」")
	}
	device, err := fixture.store.GetDevice("NAS")
	if err != nil {
		t.Fatal(err)
	}
	if device.SiteID != sites[0].ID {
		t.Fatalf("成员机器应落到改名后的地点：%+v", device)
	}
	memberships, err := fixture.store.ListNetworkMemberships("NAS")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, membership := range memberships {
		if membership.NetworkName == "办公室的局域网" && membership.Address == "10.20.0.9" {
			found = true
		}
	}
	if !found {
		t.Fatalf("成员建议应落到改名后的网络：%+v", memberships)
	}
}

func TestOrganizeApplyRenamePlaceAndNetworkKeepsUserNetworkName(t *testing.T) {
	fixture := newOrganizeFixture(t)
	createID := "create-network:physical:10.21.0.0/24"
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{{
		ID: createID, Kind: models.SuggestionCreateNetwork, Title: "新建局域网",
		DefaultChecked: true,
		NewNetwork: &models.NetworkSuggestionNetwork{
			Name: "地点 1 的局域网", Type: models.NetworkPhysical,
			SiteName: "地点 1", CreateSiteName: "地点 1", NetworkRange: "10.21.0.0/24",
		},
	}}
	result := applyOrganizeReport(t, fixture, report, webui.TopologySuggestionSelection{
		IDs:           []string{createID},
		NetworkNames:  map[string]string{createID: "公司网"},
		NetworkPlaces: map[string]string{createID: "办公室"},
	})
	if result.Applied != 1 || len(result.CreatedNetworks) != 1 ||
		result.CreatedNetworks[0] != "公司网" {
		t.Fatalf("应用结果错误：%+v", result)
	}
	sites := siteByName(t, fixture, "办公室")
	if len(sites) != 1 {
		t.Fatalf("应新建地点「办公室」：%+v", sites)
	}
	network := networkByName(t, fixture, "公司网")
	if network.SiteID != sites[0].ID {
		t.Fatalf("网络应覆盖填写的地点：%+v", network)
	}
}

func TestOrganizeApplyExistingSiteNameReusesExistingSite(t *testing.T) {
	fixture := newOrganizeFixture(t)
	existingSiteID := fixture.siteID(t, "家A")
	createID := "create-network:physical:10.22.0.0/24"
	addID := "add-address:NAS:" + createID + ":10.22.0.9"
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{
		{ID: createID, Kind: models.SuggestionCreateNetwork, Title: "新建局域网",
			DefaultChecked: true,
			NewNetwork: &models.NetworkSuggestionNetwork{
				Name: "地点 1 的局域网", Type: models.NetworkPhysical,
				SiteName: "地点 1", CreateSiteName: "地点 1", NetworkRange: "10.22.0.0/24",
			}},
		{ID: addID, Kind: models.SuggestionAddAddress, Title: "NAS 加入局域网",
			DefaultChecked: true, DeviceID: fixture.deviceID2("NAS"), DeviceName: "NAS",
			NetworkID: createID, NetworkName: "地点 1 的局域网",
			SiteName: "地点 1", Address: "10.22.0.9"},
	}
	result := applyOrganizeReport(t, fixture, report, webui.TopologySuggestionSelection{
		IDs:           []string{createID, addID},
		NetworkNames:  map[string]string{createID: "地点 1 的局域网"},
		NetworkPlaces: map[string]string{createID: "家A"},
	})
	if result.Applied != 2 || len(result.CreatedNetworks) != 1 {
		t.Fatalf("应用结果错误：%+v", result)
	}
	if len(siteByName(t, fixture, "家A")) != 1 {
		t.Fatal("提交已有地点名字时应复用已有地点，不应重复新建")
	}
	if len(siteByName(t, fixture, "地点 1")) != 0 {
		t.Fatal("复用已有地点时不应新建默认地点")
	}
	network := networkByName(t, fixture, "家A 的局域网")
	if network.SiteID != existingSiteID {
		t.Fatalf("网络应落到已有地点：%+v", network)
	}
	device, err := fixture.store.GetDevice("NAS")
	if err != nil {
		t.Fatal(err)
	}
	if device.SiteID != existingSiteID {
		t.Fatalf("成员机器应落到已有地点：%+v", device)
	}
}

func TestOrganizeApplyTwoSuggestionsSamePlaceReuseSiteAndUniqueNetworkNames(t *testing.T) {
	fixture := newOrganizeFixture(t)
	createA := "create-network:physical:10.23.0.0/24"
	createB := "create-network:physical:10.24.0.0/24"
	addA := "add-address:NAS:" + createA + ":10.23.0.9"
	addB := "add-address:云主机:" + createB + ":10.24.0.9"
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{
		{ID: createA, Kind: models.SuggestionCreateNetwork, Title: "新建局域网 A",
			DefaultChecked: true,
			NewNetwork: &models.NetworkSuggestionNetwork{
				Name: "地点 1 的局域网", Type: models.NetworkPhysical,
				SiteName: "地点 1", CreateSiteName: "地点 1", NetworkRange: "10.23.0.0/24",
			}},
		{ID: addA, Kind: models.SuggestionAddAddress, Title: "NAS 加入局域网 A",
			DefaultChecked: true, DeviceID: fixture.deviceID2("NAS"), DeviceName: "NAS",
			NetworkID: createA, NetworkName: "地点 1 的局域网",
			SiteName: "地点 1", Address: "10.23.0.9"},
		{ID: createB, Kind: models.SuggestionCreateNetwork, Title: "新建局域网 B",
			DefaultChecked: true,
			NewNetwork: &models.NetworkSuggestionNetwork{
				Name: "地点 2 的局域网", Type: models.NetworkPhysical,
				SiteName: "地点 2", CreateSiteName: "地点 2", NetworkRange: "10.24.0.0/24",
			}},
		{ID: addB, Kind: models.SuggestionAddAddress, Title: "云主机加入局域网 B",
			DefaultChecked: true, DeviceID: fixture.deviceID2("云主机"), DeviceName: "云主机",
			NetworkID: createB, NetworkName: "地点 2 的局域网",
			SiteName: "地点 2", Address: "10.24.0.9"},
	}
	result := applyOrganizeReport(t, fixture, report, webui.TopologySuggestionSelection{
		IDs: []string{createA, addA, createB, addB},
		NetworkNames: map[string]string{
			createA: "地点 1 的局域网",
			createB: "地点 2 的局域网",
		},
		NetworkPlaces: map[string]string{
			createA: "办公室",
			createB: "办公室",
		},
	})
	if result.Applied != 4 || len(result.CreatedNetworks) != 2 {
		t.Fatalf("应用结果错误：%+v", result)
	}
	sites := siteByName(t, fixture, "办公室")
	if len(sites) != 1 {
		t.Fatalf("两条建议填同一个地点名字应只建一个地点：%+v", sites)
	}
	first := networkByName(t, fixture, "办公室的局域网")
	second := networkByName(t, fixture, "办公室的局域网 2")
	if first.SiteID != sites[0].ID || second.SiteID != sites[0].ID || first.ID == second.ID {
		t.Fatalf("两个网络应各自不同且复用同一地点：%+v %+v", first, second)
	}
	for _, check := range []struct {
		device  string
		network string
		address string
	}{
		{device: "NAS", network: "办公室的局域网", address: "10.23.0.9"},
		{device: "云主机", network: "办公室的局域网 2", address: "10.24.0.9"},
	} {
		device, err := fixture.store.GetDevice(check.device)
		if err != nil {
			t.Fatal(err)
		}
		if device.SiteID != sites[0].ID {
			t.Fatalf("%s 应落到「办公室」：%+v", check.device, device)
		}
		memberships, err := fixture.store.ListNetworkMemberships(check.device)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, membership := range memberships {
			if membership.NetworkName == check.network && membership.Address == check.address {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s 的成员应落到「%s」：%+v", check.device, check.network, memberships)
		}
	}
}

func TestOrganizeApplyBlankPlaceUsesSuggestedName(t *testing.T) {
	fixture := newOrganizeFixture(t)
	createID := "create-network:physical:10.25.0.0/24"
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{{
		ID: createID, Kind: models.SuggestionCreateNetwork, Title: "新建局域网",
		DefaultChecked: true,
		NewNetwork: &models.NetworkSuggestionNetwork{
			Name: "地点 1 的局域网", Type: models.NetworkPhysical,
			SiteName: "地点 1", CreateSiteName: "地点 1", NetworkRange: "10.25.0.0/24",
		},
	}}
	result := applyOrganizeReport(t, fixture, report, webui.TopologySuggestionSelection{
		IDs:           []string{createID},
		NetworkNames:  map[string]string{createID: "地点 1 的局域网"},
		NetworkPlaces: map[string]string{createID: "   "},
	})
	if result.Applied != 1 || len(result.CreatedNetworks) != 1 ||
		result.CreatedNetworks[0] != "地点 1 的局域网" {
		t.Fatalf("应用结果错误：%+v", result)
	}
	sites := siteByName(t, fixture, "地点 1")
	if len(sites) != 1 {
		t.Fatalf("留空时应新建默认地点「地点 1」：%+v", sites)
	}
	if network := networkByName(t, fixture, "地点 1 的局域网"); network.SiteID != sites[0].ID {
		t.Fatalf("网络应覆盖默认地点：%+v", network)
	}
}

func TestOrganizeApplyRenamedPlaceAvoidsExistingNetworkName(t *testing.T) {
	fixture := newOrganizeFixture(t)
	if _, err := fixture.store.AddNetwork(models.Network{
		Name: "办公室的局域网", Type: models.NetworkPhysical, SiteName: "家A",
	}); err != nil {
		t.Fatal(err)
	}
	createID := "create-network:physical:10.26.0.0/24"
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{{
		ID: createID, Kind: models.SuggestionCreateNetwork, Title: "新建局域网",
		DefaultChecked: true,
		NewNetwork: &models.NetworkSuggestionNetwork{
			Name: "地点 1 的局域网", Type: models.NetworkPhysical,
			SiteName: "地点 1", CreateSiteName: "地点 1", NetworkRange: "10.26.0.0/24",
		},
	}}
	result := applyOrganizeReport(t, fixture, report, webui.TopologySuggestionSelection{
		IDs:           []string{createID},
		NetworkNames:  map[string]string{createID: "地点 1 的局域网"},
		NetworkPlaces: map[string]string{createID: "办公室"},
	})
	if result.Applied != 1 || len(result.CreatedNetworks) != 1 ||
		result.CreatedNetworks[0] != "办公室的局域网 2" {
		t.Fatalf("重名时应加编号避让：%+v", result)
	}
	if network := networkByName(t, fixture, "办公室的局域网 2"); network.SiteID == "" {
		t.Fatalf("新网络应覆盖地点：%+v", network)
	}
}

func TestOrganizeStartReadsRegistrationView(t *testing.T) {
	st, _, _, _ := seedVault(t)
	var view netdetect.RegistrationView
	var capturedDeviceID string
	organizer := NewOrganizer(OrganizerDeps{
		OpenStore: func() (*store.Store, func(), error) { return st, func() {}, nil },
		Context:   context.Background(),
		Run: func(ctx context.Context, opts netdetect.OrganizeOptions) (*netdetect.OrganizeReport, error) {
			view = opts.View
			if device, err := st.GetDevice("NAS"); err == nil && device != nil {
				capturedDeviceID = device.ID
			}
			return &netdetect.OrganizeReport{}, nil
		},
	})
	if err := organizer.StartTopologyOrganize(webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		result, _ := organizer.TopologyOrganizeResult()
		return result != nil
	})
	if len(view.Networks) == 0 || len(view.Devices) == 0 || len(view.Servers) == 0 {
		t.Fatalf("整理应基于存储里的完整登记视图：%+v", view)
	}
	foundProvider := false
	for _, id := range view.SharedStorageProviderDeviceIDs {
		if id == capturedDeviceID {
			foundProvider = true
		}
	}
	if !foundProvider {
		t.Fatalf("登记视图应包含共享存储提供方：%v", view.SharedStorageProviderDeviceIDs)
	}
}

func networkIDByName(t *testing.T, st *store.Store, name string) string {
	t.Helper()
	networks, err := st.ListNetworks(store.NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, network := range networks {
		if network.Name == name {
			return network.ID
		}
	}
	t.Fatalf("找不到网络 %s", name)
	return ""
}

func (f *organizeFixture) networkID(t *testing.T, name string) string {
	return networkIDByName(t, f.store, name)
}

var _ = fmt.Sprintf
var _ = filepath.Join
