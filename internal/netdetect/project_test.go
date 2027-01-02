package netdetect

import (
	"testing"

	"ssh-manager-mcp/internal/models"
)

func TestProjectRegistrationAppliesSuggestionsInView(t *testing.T) {
	st, _ := seedRealWorldRegistration(t)
	view := loadTestView(t, st)
	original := loadTestView(t, st)
	suggestions := []models.NetworkSuggestion{
		{
			ID: "create-network:physical:10.80.80.0/24:site-x", Kind: models.SuggestionCreateNetwork,
			NewNetwork: &models.NetworkSuggestionNetwork{
				Name: "东区机房局域网", Type: models.NetworkPhysical,
				SiteID: "site-haimoke", SiteName: "东区机房", NetworkRange: "10.80.80.0/24",
			},
		},
		{
			ID: "remove-address:desk-mac:东区机房:192.168.60.137", Kind: models.SuggestionRemoveAddress,
			DeviceID: deviceIDFor(t, view, "desk-mac"), DeviceName: "desk-mac",
			OldAddress:   "192.168.60.137",
			OldNetworkID: networkIDFor(t, view, "东区机房"), OldNetworkName: "东区机房",
		},
		{
			ID: "update-address:minipc:研发部:100.90.212.206", Kind: models.SuggestionUpdateAddress,
			DeviceID: deviceIDFor(t, view, "minipc"), DeviceName: "minipc",
			Address: "192.168.60.206", OldAddress: "100.90.212.206",
			NetworkID: networkIDFor(t, view, "研发部"), NetworkName: "研发部",
		},
		{
			ID: "move-address:code-host:东区机房:new", Kind: models.SuggestionMoveAddress,
			DeviceID: deviceIDFor(t, view, "code-host"), DeviceName: "code-host",
			Address: "192.168.70.46", OldAddress: "192.168.70.46",
			NetworkID: "create-network:physical:10.80.80.0/24:site-x", NetworkName: "东区机房局域网",
			OldNetworkID: networkIDFor(t, view, "东区机房"), OldNetworkName: "东区机房",
		},
		{
			ID: "add-address:vm-host:NetBird:100.90.199.10", Kind: models.SuggestionAddAddress,
			DeviceID: deviceIDFor(t, view, "vm-host"), DeviceName: "vm-host",
			Address:   "100.90.199.10",
			NetworkID: networkIDFor(t, view, "NetBird"), NetworkName: "NetBird",
		},
		{
			ID: "fill-site:vm-host:site-haimoke", Kind: models.SuggestionFillSite,
			DeviceID: deviceIDFor(t, view, "vm-host"), DeviceName: "vm-host",
			SiteID: siteIDFor(t, view, "东区机房"), SiteName: "东区机房",
		},
		{
			ID: "add-link:netbird:haimoke", Kind: models.SuggestionAddLink,
			FromNetworkID: networkIDFor(t, view, "NetBird"), FromNetworkName: "NetBird",
			ToNetworkID: networkIDFor(t, view, "东区机房"), ToNetworkName: "东区机房",
		},
	}
	projected := ProjectRegistration(view, suggestions)

	// 原视图不被修改。
	if len(view.Networks) != len(original.Networks) || len(view.Links) != len(original.Links) {
		t.Fatal("投影不应修改输入视图")
	}
	if len(projected.Networks) != len(original.Networks)+1 {
		t.Fatalf("投影网络数量 = %d，想要新建 1 个", len(projected.Networks))
	}
	if got := membershipFor(t, projected, "desk-mac", networkIDFor(t, view, "研发部")); got == nil || got.Address != "192.168.60.137" {
		t.Errorf("desk-mac 保留研发部成员：%+v", got)
	}
	if got := membershipFor(t, projected, "desk-mac", networkIDFor(t, view, "东区机房")); got != nil {
		t.Errorf("desk-mac 的重复成员没有被移除：%+v", got)
	}
	if got := membershipFor(t, projected, "minipc", networkIDFor(t, view, "研发部")); got == nil || got.Address != "192.168.60.206" {
		t.Errorf("minipc 的地址没有被修改：%+v", got)
	}
	if got := membershipFor(t, projected, "code-host", "create-network:physical:10.80.80.0/24:site-x"); got == nil || got.Address != "192.168.70.46" {
		t.Errorf("code-host 没有移动到新建网络：%+v", got)
	}
	if got := membershipFor(t, projected, "code-host", networkIDFor(t, view, "东区机房")); got != nil {
		t.Errorf("code-host 的旧成员没有被移除：%+v", got)
	}
	if got := membershipFor(t, projected, "vm-host", networkIDFor(t, view, "NetBird")); got == nil || got.Address != "100.90.199.10" {
		t.Errorf("vm-host 没有加入 NetBird：%+v", got)
	}
	for _, device := range projected.Devices {
		if device.Name == "vm-host" && device.SiteName != "东区机房" {
			t.Errorf("vm-host 的地点没有被补上：%+v", device)
		}
	}
	foundLink := false
	for _, link := range projected.Links {
		if link.FromNetworkID == networkIDFor(t, view, "NetBird") && link.ToNetworkID == networkIDFor(t, view, "东区机房") {
			foundLink = true
		}
	}
	if !foundLink {
		t.Errorf("互通关系没有被投影：%v", projected.Links)
	}
}

func TestProjectRegistrationCreatesSiteAndFillsDevices(t *testing.T) {
	st, _ := seedRealWorldRegistration(t)
	view := loadTestView(t, st)
	view.SharedStorageProviderDeviceIDs = []string{"device-share"}
	suggestions := []models.NetworkSuggestion{
		{
			ID: "create-network:physical:10.90.0.0/24:new:默认地点:aa:bb:cc", Kind: models.SuggestionCreateNetwork,
			NewNetwork: &models.NetworkSuggestionNetwork{
				Name: "默认地点局域网", Type: models.NetworkPhysical,
				SiteName: "默认地点", CreateSiteName: "默认地点", NetworkRange: "10.90.0.0/24",
			},
		},
		{
			ID: "add-address:vm-host:default:10.90.0.2", Kind: models.SuggestionAddAddress,
			DeviceID: deviceIDFor(t, view, "vm-host"), DeviceName: "vm-host",
			Address: "10.90.0.2", NetworkID: "create-network:physical:10.90.0.0/24:new:默认地点:aa:bb:cc",
			NetworkName: "默认地点局域网", SiteName: "默认地点",
		},
	}
	projected := ProjectRegistration(view, suggestions)
	if len(projected.Sites) != len(view.Sites)+1 {
		t.Fatalf("投影地点数量 = %d，想要新建 1 个", len(projected.Sites))
	}
	var network *models.Network
	for _, candidate := range projected.Networks {
		if candidate.ID == "create-network:physical:10.90.0.0/24:new:默认地点:aa:bb:cc" {
			network = candidate
		}
	}
	if network == nil || network.SiteName != "默认地点" {
		t.Fatalf("新建网络没有挂上新建地点：%+v", network)
	}
	if network.SiteID == "" {
		t.Fatalf("新建网络应带投影地点标识符：%+v", network)
	}
	for _, device := range projected.Devices {
		if device.Name != "vm-host" {
			continue
		}
		if device.SiteID != network.SiteID || device.SiteName != "默认地点" {
			t.Fatalf("vm-host 的地点没有被并入加地址建议：%+v", device)
		}
	}
	if len(projected.SharedStorageProviderDeviceIDs) != 1 ||
		projected.SharedStorageProviderDeviceIDs[0] != "device-share" {
		t.Fatalf("投影应保留共享存储提供方设备：%v", projected.SharedStorageProviderDeviceIDs)
	}
}

func deviceIDFor(t *testing.T, view RegistrationView, name string) string {
	t.Helper()
	for _, device := range view.Devices {
		if device.Name == name {
			return device.ID
		}
	}
	t.Fatalf("找不到设备 %s", name)
	return ""
}

func networkIDFor(t *testing.T, view RegistrationView, name string) string {
	t.Helper()
	for _, network := range view.Networks {
		if network.Name == name {
			return network.ID
		}
	}
	t.Fatalf("找不到网络 %s", name)
	return ""
}

func siteIDFor(t *testing.T, view RegistrationView, name string) string {
	t.Helper()
	for _, site := range view.Sites {
		if site.Name == name {
			return site.ID
		}
	}
	t.Fatalf("找不到地点 %s", name)
	return ""
}

func membershipFor(t *testing.T, view RegistrationView, deviceName, networkID string) *models.NetworkMembership {
	t.Helper()
	for _, device := range view.Devices {
		if device.Name != deviceName {
			continue
		}
		for _, membership := range device.Memberships {
			if membership.NetworkID == networkID {
				return membership
			}
		}
	}
	return nil
}
