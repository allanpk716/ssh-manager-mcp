package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
)

// seedNetworkSuggestionStore 建一个最小登记：一个地点、一个物理局域网、
// 一台设备与它的一条网络成员。
func seedNetworkSuggestionStore(t *testing.T) (*Store, string, string, string) {
	t.Helper()
	st := newTestStore(t)
	if _, err := st.AddSite("东区机房", ""); err != nil {
		t.Fatalf("登记地点失败：%v", err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "东区机房", Type: models.NetworkPhysical, SiteName: "东区机房", NetworkRange: "172.26.200.0/24",
	}); err != nil {
		t.Fatalf("登记网络失败：%v", err)
	}
	device, err := st.AddDeviceAtSite("desk-mac", "", "", "东区机房")
	if err != nil {
		t.Fatalf("登记设备失败：%v", err)
	}
	if _, err := st.AddNetworkMembership("desk-mac", "东区机房", "172.26.200.81"); err != nil {
		t.Fatalf("登记网络成员失败：%v", err)
	}
	return st, firstSiteID(t, st, "东区机房"), firstNetworkID(t, st, "东区机房"), device.ID
}

func firstSiteID(t *testing.T, st *Store, name string) string {
	t.Helper()
	sites, err := st.ListSites()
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

func firstNetworkID(t *testing.T, st *Store, name string) string {
	t.Helper()
	networks, err := st.ListNetworks(NetworkFilter{})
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

func TestApplyNetworkSuggestionsCreatesNetworkAndMember(t *testing.T) {
	st, siteID, _, deviceID := seedNetworkSuggestionStore(t)
	create := models.NetworkSuggestion{
		ID:    "create-1",
		Kind:  models.SuggestionCreateNetwork,
		Title: "新建物理局域网",
		NewNetwork: &models.NetworkSuggestionNetwork{
			Name: "研发部局域网", Type: models.NetworkPhysical,
			SiteID: siteID, SiteName: "东区机房", NetworkRange: "192.168.60.0/24",
		},
	}
	add := models.NetworkSuggestion{
		ID: "add-1", Kind: models.SuggestionAddAddress, Title: "登记地址",
		DeviceID: deviceID, DeviceName: "desk-mac", Address: "192.168.60.137",
		NetworkID: "create-1", NetworkName: "研发部局域网",
	}
	result, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{create, add},
		Source:      CLISource(),
	})
	if err != nil {
		t.Fatalf("应用建议失败：%v", err)
	}
	if result.Applied != 2 || len(result.CreatedNetworks) != 1 {
		t.Fatalf("应用结果 = %+v", result)
	}
	memberships, err := st.ListNetworkMemberships("desk-mac")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, membership := range memberships {
		if membership.NetworkName == "研发部局域网" && membership.Address == "192.168.60.137" {
			found = true
		}
	}
	if !found {
		t.Fatalf("没有写入新成员：%+v", memberships)
	}
	rows, err := st.AuditRows(10)
	if err != nil {
		t.Fatal(err)
	}
	actions := make(map[string]int)
	for _, row := range rows {
		if row.Source != AuditSourceCLI {
			continue
		}
		actions[row.Action]++
	}
	if len(actions) != 2 {
		t.Fatalf("应用写入的审计 = %v", actions)
	}
	if actions["network.add"] != 1 || actions["device.member-add"] != 1 {
		t.Fatalf("审计动作 = %v", actions)
	}
}

func TestApplyNetworkSuggestionsCreatesLocalDeviceAndMemberships(t *testing.T) {
	st, siteID, _, _ := seedNetworkSuggestionStore(t)
	createDevice := models.NetworkSuggestion{
		ID: "create-local-device", Kind: models.SuggestionCreateLocalDevice,
		Title: "把这台电脑「mac」加进机器地图", DeviceName: "mac",
		DefaultChecked: true,
	}
	createNetwork := models.NetworkSuggestion{
		ID: "create-net", Kind: models.SuggestionCreateNetwork, Title: "新建局域网",
		NewNetwork: &models.NetworkSuggestionNetwork{
			Name: "局域网", Type: models.NetworkPhysical, SiteID: siteID,
			SiteName: "东区机房", NetworkRange: "192.168.60.0/24",
		},
	}
	addAddress := models.NetworkSuggestion{
		ID: "add-local", Kind: models.SuggestionAddAddress, Title: "登记本机地址",
		DeviceID: "create-local-device", DeviceName: "mac",
		Address: "192.168.60.9", NetworkID: "create-net", NetworkName: "局域网",
		OldAddress: "",
	}
	result, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{addAddress, createNetwork, createDevice},
		Source:      CLISource(),
	})
	if err != nil {
		t.Fatalf("应用本机设备建议失败：%v", err)
	}
	if result.LocalDeviceID == "" || result.Applied != 3 {
		t.Fatalf("应用结果 = %+v", result)
	}
	device, err := st.GetDeviceByID(result.LocalDeviceID)
	if err != nil || device == nil || device.Name != "mac" {
		t.Fatalf("没有新建本机设备：%v %+v", err, device)
	}
	memberships, err := st.ListNetworkMemberships("mac")
	if err != nil || len(memberships) != 1 || memberships[0].Address != "192.168.60.9" {
		t.Fatalf("本机地址登记不正确：%v %+v", err, memberships)
	}
}

func TestApplyNetworkSuggestionsLinksExistingLocalDevice(t *testing.T) {
	st, _, _, deviceID := seedNetworkSuggestionStore(t)
	link := models.NetworkSuggestion{
		ID: "link-local-device:" + deviceID, Kind: models.SuggestionLinkLocalDevice,
		Title: "这台电脑就是地图里的「desk-mac」", DeviceID: deviceID, DeviceName: "desk-mac",
		DefaultChecked: true,
	}
	result, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{link}, Source: CLISource(),
	})
	if err != nil {
		t.Fatalf("关联现有设备失败：%v", err)
	}
	if result.LocalDeviceID != deviceID || result.Applied != 1 {
		t.Fatalf("应用结果 = %+v", result)
	}
}

func TestApplyNetworkSuggestionsLocalDeviceRollsBackOnFailure(t *testing.T) {
	st, _, _, _ := seedNetworkSuggestionStore(t)
	createDevice := models.NetworkSuggestion{
		ID: "create-local-device", Kind: models.SuggestionCreateLocalDevice,
		Title: "把这台电脑「mac」加进机器地图", DeviceName: "mac", DefaultChecked: true,
	}
	addAddress := models.NetworkSuggestion{
		ID: "add-local", Kind: models.SuggestionAddAddress, Title: "登记本机地址",
		DeviceID: "create-local-device", DeviceName: "mac",
		Address: "192.168.60.9", NetworkID: "missing-network", NetworkName: "不存在",
	}
	_, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{createDevice, addAddress}, Source: CLISource(),
	})
	if err == nil {
		t.Fatal("后续建议失败时应整体回滚")
	}
	if device, _ := st.GetDevice("mac"); device != nil {
		t.Fatalf("失败后不应留下本机设备：%+v", device)
	}
}

func TestApplyNetworkSuggestionsRejectsMissingCreateSelection(t *testing.T) {
	st, _, _, deviceID := seedNetworkSuggestionStore(t)
	add := models.NetworkSuggestion{
		ID: "add-1", Kind: models.SuggestionAddAddress, Title: "登记地址",
		DeviceID: deviceID, DeviceName: "desk-mac", Address: "192.168.60.137",
		NetworkID: "create-1", NetworkName: "研发部局域网",
	}
	_, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{add},
		Source:      CLISource(),
	})
	if err == nil {
		t.Fatal("只勾选成员建议、不勾选新建网络建议时应报错")
	}
	for _, want := range []string{"建议 add-1", "请同时勾选那条新建网络建议"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误 %q 缺少 %q", err.Error(), want)
		}
	}
	networks, _ := st.ListNetworks(NetworkFilter{})
	if len(networks) != 1 {
		t.Fatalf("失败后不应新建网络：%+v", networks)
	}
}

func TestApplyNetworkSuggestionsReportsRegistrationChange(t *testing.T) {
	st, _, networkID, deviceID := seedNetworkSuggestionStore(t)
	update := models.NetworkSuggestion{
		ID: "update-1", Kind: models.SuggestionUpdateAddress, Title: "改地址",
		DeviceID: deviceID, DeviceName: "desk-mac",
		Address: "172.26.200.82", OldAddress: "172.26.200.99",
		NetworkID: networkID, NetworkName: "东区机房",
		OldNetworkID: networkID, OldNetworkName: "东区机房",
	}
	_, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{update},
		Source:      CLISource(),
	})
	if err == nil {
		t.Fatal("登记变化后应用应报错")
	}
	if !errors.Is(err, ErrNetworkSuggestionRegistrationChanged) {
		t.Errorf("错误 = %v，想要登记已经变化", err)
	}
	if !strings.Contains(err.Error(), "建议 update-1") {
		t.Errorf("错误应指出是哪一条建议：%v", err)
	}
}

func TestApplyNetworkSuggestionsRollsBackOnFailure(t *testing.T) {
	st, siteID, _, _ := seedNetworkSuggestionStore(t)
	create := models.NetworkSuggestion{
		ID:   "create-1",
		Kind: models.SuggestionCreateNetwork,
		NewNetwork: &models.NetworkSuggestionNetwork{
			Name: "西区机房局域网", Type: models.NetworkPhysical,
			SiteID: siteID, SiteName: "东区机房", NetworkRange: "172.25.65.0/24",
		},
	}
	broken := models.NetworkSuggestion{
		ID: "add-broken", Kind: models.SuggestionAddAddress, Title: "登记地址",
		DeviceID: "missing-device", DeviceName: "missing",
		NetworkID: "create-1", NetworkName: "西区机房局域网", Address: "172.25.65.5",
	}
	_, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{create, broken},
		Source:      CLISource(),
	})
	if err == nil {
		t.Fatal("第二条失败时整体应失败")
	}
	networks, _ := st.ListNetworks(NetworkFilter{})
	if len(networks) != 1 {
		t.Fatalf("失败后应整体回滚，网络数量 = %d", len(networks))
	}
	rows, _ := st.AuditRows(10)
	for _, row := range rows {
		if row.Source == AuditSourceCLI {
			t.Fatalf("失败后不应留下本次应用的审计：%+v", row)
		}
	}
}

func TestApplyNetworkSuggestionsWritesLinkAndSkipsExisting(t *testing.T) {
	st, _, networkID, _ := seedNetworkSuggestionStore(t)
	if _, err := st.AddNetwork(models.Network{
		Name: "研发部", Type: models.NetworkPhysical, SiteName: "东区机房", NetworkRange: "192.168.60.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	toID := firstNetworkID(t, st, "研发部")
	link := models.NetworkSuggestion{
		ID: "link-1", Kind: models.SuggestionAddLink, Title: "登记互通", Reason: "实测连通",
		FromNetworkID: networkID, ToNetworkID: toID,
	}
	result, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{link},
		Source:      CLISource(),
	})
	if err != nil {
		t.Fatalf("应用互通建议失败：%v", err)
	}
	if result.Applied != 1 || len(result.Skipped) != 0 {
		t.Fatalf("应用结果 = %+v，想要写入 1 条互通", result)
	}
	links, err := st.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].FromNetworkID != networkID || links[0].ToNetworkID != toID ||
		links[0].Note != "实测连通" {
		t.Fatalf("互通登记 = %+v", links)
	}
	again, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{link},
		Source:      CLISource(),
	})
	if err != nil {
		t.Fatalf("重复应用互通建议失败：%v", err)
	}
	if again.Applied != 0 || len(again.Skipped) != 1 || again.Skipped[0] != "link-1" {
		t.Fatalf("重复应用结果 = %+v，想要跳过已登记互通", again)
	}
	links, err = st.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 {
		t.Fatalf("重复应用后互通登记 = %+v", links)
	}
}

func TestApplyNetworkSuggestionsLinkResolvesCreatedNetwork(t *testing.T) {
	st, _, networkID, _ := seedNetworkSuggestionStore(t)
	create := models.NetworkSuggestion{
		ID: "create-net", Kind: models.SuggestionCreateNetwork, Title: "新建局域网",
		NewNetwork: &models.NetworkSuggestionNetwork{
			Name: "新研究部局域网", Type: models.NetworkPhysical,
			SiteName: "东区机房", CreateSiteName: "东区机房", NetworkRange: "10.80.80.0/24",
		},
	}
	link := models.NetworkSuggestion{
		ID: "link-1", Kind: models.SuggestionAddLink, Title: "登记互通", Reason: "实测连通",
		FromNetworkID: "create-net", FromNetworkName: "新研究部局域网",
		ToNetworkID: networkID, ToNetworkName: "东区机房",
	}
	result, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{create, link},
		Source:      CLISource(),
	})
	if err != nil {
		t.Fatalf("应用互通建议失败：%v", err)
	}
	if result.Applied != 2 || len(result.CreatedNetworks) != 1 {
		t.Fatalf("应用结果 = %+v", result)
	}
	links, err := st.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].FromNetworkID != result.CreatedNetworks[0].ID ||
		links[0].ToNetworkID != networkID {
		t.Fatalf("互通登记 = %+v，想要引用新建网络的真实标识符", links)
	}
}

func TestApplyNetworkSuggestionsCreatesSiteAndFillsDevices(t *testing.T) {
	st := newTestStore(t)
	device, err := st.AddDevice("MINIPC", "", "")
	if err != nil {
		t.Fatal(err)
	}
	create := models.NetworkSuggestion{
		ID: "create-net", Kind: models.SuggestionCreateNetwork, Title: "新建局域网",
		NewNetwork: &models.NetworkSuggestionNetwork{
			Name: "默认地点局域网", Type: models.NetworkPhysical,
			CreateSiteName: "默认地点", NetworkRange: "10.90.0.0/24",
		},
	}
	add := models.NetworkSuggestion{
		ID: "add-nuc", Kind: models.SuggestionAddAddress, Title: "加入局域网",
		DeviceID: device.ID, DeviceName: "MINIPC",
		Address: "10.90.0.2", NetworkID: "create-net", NetworkName: "默认地点局域网",
		SiteName: "默认地点",
	}
	result, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{create, add},
		Source:      CLISource(),
	})
	if err != nil {
		t.Fatalf("应用建议失败：%v", err)
	}
	if result.Applied != 2 || len(result.CreatedNetworks) != 1 {
		t.Fatalf("应用结果 = %+v", result)
	}
	sites, err := st.ListSites()
	if err != nil {
		t.Fatal(err)
	}
	var site *models.Site
	for _, candidate := range sites {
		if candidate.Name == "默认地点" {
			site = candidate
		}
	}
	if site == nil {
		t.Fatalf("地点「默认地点」没有建立：%v", sites)
	}
	updated, err := st.GetDevice("MINIPC")
	if err != nil {
		t.Fatal(err)
	}
	if updated.SiteID != site.ID || updated.SiteName != "默认地点" {
		t.Fatalf("设备地点 = %s/%s，想要默认地点", updated.SiteID, updated.SiteName)
	}
	memberships, err := st.ListNetworkMembershipsByRegistration("MINIPC")
	if err != nil {
		t.Fatal(err)
	}
	if len(memberships) != 1 || memberships[0].NetworkName != "默认地点局域网" ||
		memberships[0].Address != "10.90.0.2" {
		t.Fatalf("网络成员 = %+v", memberships)
	}
}

// TestApplyNetworkSuggestionsFindsRenamedSiteThroughCreatedNetwork: 新建
// 地点在结果页改名后，成员建议里仍是原来的默认地点名，但仍要落到新
// 网络实际覆盖的地点，网络也按新建建议的标识符找到。
func TestApplyNetworkSuggestionsFindsRenamedSiteThroughCreatedNetwork(t *testing.T) {
	st := newTestStore(t)
	device, err := st.AddDevice("MINIPC", "", "")
	if err != nil {
		t.Fatal(err)
	}
	create := models.NetworkSuggestion{
		ID: "create-net", Kind: models.SuggestionCreateNetwork, Title: "新建局域网",
		NewNetwork: &models.NetworkSuggestionNetwork{
			Name: "办公室的局域网", Type: models.NetworkPhysical,
			SiteName: "办公室", CreateSiteName: "办公室", NetworkRange: "10.91.0.0/24",
		},
	}
	add := models.NetworkSuggestion{
		ID: "add-nuc", Kind: models.SuggestionAddAddress, Title: "加入局域网",
		DeviceID: device.ID, DeviceName: "MINIPC",
		Address: "10.91.0.2", NetworkID: "create-net", NetworkName: "地点 1 的局域网",
		SiteName: "地点 1",
	}
	result, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{create, add},
		Source:      CLISource(),
	})
	if err != nil {
		t.Fatalf("应用建议失败：%v", err)
	}
	if result.Applied != 2 || len(result.CreatedNetworks) != 1 ||
		result.CreatedNetworks[0].Name != "办公室的局域网" {
		t.Fatalf("应用结果 = %+v", result)
	}
	sites, err := st.ListSites()
	if err != nil {
		t.Fatal(err)
	}
	var site *models.Site
	for _, candidate := range sites {
		if candidate.Name == "办公室" {
			site = candidate
		}
	}
	if site == nil {
		t.Fatalf("地点「办公室」没有建立：%v", sites)
	}
	updated, err := st.GetDevice("MINIPC")
	if err != nil {
		t.Fatal(err)
	}
	if updated.SiteID != site.ID {
		t.Fatalf("设备地点 = %s，想要改名后的办公室", updated.SiteName)
	}
	memberships, err := st.ListNetworkMembershipsByRegistration("MINIPC")
	if err != nil {
		t.Fatal(err)
	}
	if len(memberships) != 1 || memberships[0].NetworkName != "办公室的局域网" ||
		memberships[0].Address != "10.91.0.2" {
		t.Fatalf("网络成员 = %+v", memberships)
	}
}

// TestApplyNetworkSuggestionsRemoveBeforeAddHandsOverAddress: 同一个事务
// 里，甲让出的地址可以由乙接手；请求里新增排在去掉前面也按存储层固定
// 次序执行。只勾新增时会因地址被占用整体回滚。
func TestApplyNetworkSuggestionsRemoveBeforeAddHandsOverAddress(t *testing.T) {
	st, _, networkID, deviceA := seedNetworkSuggestionStore(t)
	deviceB, err := st.AddDeviceAtSite("乙", "", "", "东区机房")
	if err != nil {
		t.Fatal(err)
	}
	add := models.NetworkSuggestion{
		ID: "add-乙", Kind: models.SuggestionAddAddress, Title: "乙：登记到局域网「东区机房」，地址 172.26.200.81",
		DeviceID: deviceB.ID, DeviceName: "乙",
		Address: "172.26.200.81", NetworkID: networkID, NetworkName: "东区机房",
	}
	remove := models.NetworkSuggestion{
		ID: "remove-甲", Kind: models.SuggestionRemoveAddress, Title: "甲：去掉「东区机房」里的地址 172.26.200.81",
		DeviceID: deviceA, DeviceName: "desk-mac",
		OldAddress: "172.26.200.81", OldNetworkID: networkID, OldNetworkName: "东区机房",
	}
	if _, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{add},
		Source:      CLISource(),
	}); err == nil {
		t.Fatal("只勾新增时地址被占用，应整体失败")
	}
	membershipsA, err := st.ListNetworkMemberships("desk-mac")
	if err != nil {
		t.Fatal(err)
	}
	if len(membershipsA) != 1 || membershipsA[0].Address != "172.26.200.81" {
		t.Fatalf("失败后应整体回滚：%+v", membershipsA)
	}

	result, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{add, remove},
		Source:      CLISource(),
	})
	if err != nil {
		t.Fatalf("先去掉再新增应一次成功：%v", err)
	}
	if result.Applied != 2 {
		t.Fatalf("应用结果 = %+v", result)
	}
	membershipsA, err = st.ListNetworkMemberships("desk-mac")
	if err != nil {
		t.Fatal(err)
	}
	for _, membership := range membershipsA {
		if membership.NetworkName == "东区机房" {
			t.Fatalf("甲在「东区机房」的登记应已去掉：%+v", membershipsA)
		}
	}
	membershipsB, err := st.ListNetworkMemberships("乙")
	if err != nil {
		t.Fatal(err)
	}
	if len(membershipsB) != 1 || membershipsB[0].NetworkName != "东区机房" ||
		membershipsB[0].Address != "172.26.200.81" {
		t.Fatalf("乙应接手这个地址：%+v", membershipsB)
	}
}

func TestExplainNetworkSuggestionApplyErrorClassifiesValidationErrors(t *testing.T) {
	occupied := &SuggestionApplyError{
		SuggestionID: "add-1", SuggestionTitle: "乙：登记到局域网「机房」，地址 172.24.200.47",
		Err: &TopologyValidationError{Message: "网络 机房 的地址 172.24.200.47 已被设备 甲 占用"},
	}
	failure := ExplainNetworkSuggestionApplyError(occupied)
	if failure.Internal || failure.SuggestionTitle != occupied.SuggestionTitle ||
		failure.NetworkName != "机房" || failure.Address != "172.24.200.47" ||
		failure.OccupiedByDevice != "甲" {
		t.Fatalf("地址占用说明 = %+v", failure)
	}
	if !strings.Contains(failure.Reason, "已经登记给设备「甲」") ||
		!strings.Contains(failure.Action, "取消这一条") {
		t.Fatalf("地址占用文案 = %+v", failure)
	}

	nameTaken := ExplainNetworkSuggestionApplyError(&SuggestionApplyError{
		SuggestionID: "create-1", SuggestionTitle: "新建局域网",
		Err: fmt.Errorf("%w：新机房", ErrNetworkNameTaken),
	})
	if nameTaken.Internal || !strings.Contains(nameTaken.Action, "换一个名字") {
		t.Fatalf("名字重复说明 = %+v", nameTaken)
	}

	missing := ExplainNetworkSuggestionApplyError(&SuggestionApplyError{
		SuggestionID: "add-2", SuggestionTitle: "加入新局域网",
		Err: fmt.Errorf("%w：net-1", ErrNetworkNotFound),
	})
	if missing.Internal || !strings.Contains(missing.Action, "同时勾选") {
		t.Fatalf("网络不存在说明 = %+v", missing)
	}

	changed := ExplainNetworkSuggestionApplyError(&SuggestionApplyError{
		SuggestionID: "remove-1", SuggestionTitle: "去掉旧地址",
		Err: ErrNetworkSuggestionRegistrationChanged,
	})
	if changed.Internal || !changed.RegistrationChanged ||
		!strings.Contains(changed.Action, "重新点自动整理") {
		t.Fatalf("登记变化说明 = %+v", changed)
	}

	internal := ExplainNetworkSuggestionApplyError(errors.New("database is locked"))
	if !internal.Internal || !strings.Contains(internal.Reason, "请稍后重试") {
		t.Fatalf("内部错误应归为通用文案：%+v", internal)
	}
}
