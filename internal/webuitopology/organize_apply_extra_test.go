package webuitopology

import (
	"os"
	"path/filepath"
	"testing"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/webui"
)

func TestOrganizeApplyReportsSkippedSuggestionTitles(t *testing.T) {
	fixture := newOrganizeFixture(t)
	homeID := networkIDByName(t, fixture.store, "家A局域网")
	cloudID := fixture.deviceID2("云主机")
	nasID := fixture.deviceID2("NAS")
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{
		{ID: "add-cloud", Kind: models.SuggestionAddAddress,
			DeviceID: cloudID, DeviceName: "云主机", Title: "云主机：登记地址",
			NetworkID: homeID, NetworkName: "家A局域网", Address: "192.168.1.99", DefaultChecked: true},
		{ID: "add-nas-dup", Kind: models.SuggestionAddAddress,
			DeviceID: nasID, DeviceName: "NAS", Title: "NAS：重复地址",
			NetworkID: homeID, NetworkName: "家A局域网", Address: "192.168.1.30", DefaultChecked: true},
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
		IDs: []string{"add-cloud", "add-nas-dup"},
	}, webui.TopologyWriteSource{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Applied != 1 || result.Skipped != 1 ||
		len(result.SkippedTitles) != 1 || result.SkippedTitles[0] != "NAS：重复地址" {
		t.Fatalf("应用结果应带跳过建议标题：%+v", result)
	}
}

func TestOrganizeApplyReportsLocalDeviceAssociationFailure(t *testing.T) {
	fixture := newOrganizeFixture(t)
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSHMGR_STORE", filepath.Join(blocker, "store.db"))
	nasID := fixture.deviceID2("NAS")
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{{
		ID: "link-local-device:" + nasID, Kind: models.SuggestionLinkLocalDevice,
		DeviceID: nasID, DeviceName: "NAS",
		Title: "这台电脑就是地图里的「NAS」", Reason: "识别到的地址一致。", DefaultChecked: true,
	}}
	fixture.run.report = report
	if err := fixture.organizer.StartTopologyOrganize(webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		result, _ := fixture.organizer.TopologyOrganizeResult()
		return result != nil
	})
	result, err := fixture.organizer.ApplyTopologyOrganizeSuggestions(webui.TopologySuggestionSelection{
		IDs: []string{"link-local-device:" + nasID},
	}, webui.TopologyWriteSource{})
	if err != nil {
		t.Fatalf("写本机关联失败不应回滚登记：%v", err)
	}
	if result.LocalDeviceError == "" || result.Applied != 1 {
		t.Fatalf("应报告本机关联失败但保留登记：%+v", result)
	}
}

// TestOrganizeApplyReportsLoginAddressRecorded 网页应用结果应带出把原本为空
// 的条目登录地址记为识别时用过地址的说明。
func TestOrganizeApplyReportsLoginAddressRecorded(t *testing.T) {
	fixture := newOrganizeFixture(t)
	device, err := fixture.store.AddDeviceAtSite("甲", "", "", "家A")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.AddNetworkMembership("甲", "家A局域网", "192.168.1.99"); err != nil {
		t.Fatal(err)
	}
	server := &models.Server{
		Name: "甲", Host: "", Port: 30000, User: "root",
		DeviceID: device.ID, ShellType: models.ShellPOSIX,
	}
	serverID, err := fixture.store.AddServer(server)
	if err != nil {
		t.Fatal(err)
	}
	homeID := networkIDByName(t, fixture.store, "家A局域网")
	report := fixture.report()
	report.Suggestions = []models.NetworkSuggestion{{
		ID: "remove-甲", Kind: models.SuggestionRemoveAddress,
		Title: "甲：去掉「家A局域网」里的地址 192.168.1.99", DefaultChecked: true,
		DeviceID: device.ID, DeviceName: "甲",
		OldAddress: "192.168.1.99", OldNetworkID: homeID, OldNetworkName: "家A局域网",
		Reason:             "这是「乙」的网卡地址；「甲」是经「乙」的端口转发登录的。登录地址会保留，不影响登录。",
		LoginAddressToKeep: "192.168.1.99", LoginServerID: serverID,
	}}
	fixture.run.report = report
	if err := fixture.organizer.StartTopologyOrganize(webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		result, _ := fixture.organizer.TopologyOrganizeResult()
		return result != nil
	})
	result, err := fixture.organizer.ApplyTopologyOrganizeSuggestions(webui.TopologySuggestionSelection{
		IDs: []string{"remove-甲"},
	}, webui.TopologyWriteSource{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.LoginAddressNotices) != 1 ||
		result.LoginAddressNotices[0] != "「甲」的登录地址已记为 192.168.1.99" {
		t.Fatalf("应用结果里的登录地址改动 = %+v", result.LoginAddressNotices)
	}
	loaded, err := fixture.store.GetServer(serverID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Host != "192.168.1.99" || loaded.Port != 30000 {
		t.Fatalf("服务器条目 = host %q port %d", loaded.Host, loaded.Port)
	}
}
