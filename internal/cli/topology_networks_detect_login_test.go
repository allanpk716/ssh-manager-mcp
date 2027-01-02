package cli

import (
	"context"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/netdetect"
	"ssh-manager-mcp/internal/store"
)

// TestNetworksDetectApplyDefaultsPrintsLoginAddressRecorded 命令行应用默认
// 建议后，应在应用结果里列出把甲条目的登录地址记为 172.24.200.47。
func TestNetworksDetectApplyDefaultsPrintsLoginAddressRecorded(t *testing.T) {
	path, masterKey := withNetworkDetectCLIEnv(t)
	st, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSite("机房", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "机房", Type: models.NetworkPhysical, SiteName: "机房", NetworkRange: "172.24.200.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	device, err := st.AddDeviceAtSite("甲", "", "", "机房")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership("甲", "机房", "172.24.200.47"); err != nil {
		t.Fatal(err)
	}
	server := &models.Server{
		Name: "甲", Host: "", Port: 30000, User: "root",
		DeviceID: device.ID, ShellType: models.ShellPOSIX,
	}
	serverID, err := st.AddServer(server)
	if err != nil {
		t.Fatal(err)
	}
	networks, err := st.ListNetworks(store.NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	networkID := ""
	for _, network := range networks {
		if network.Name == "机房" {
			networkID = network.ID
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	original := networkDetectOrganize
	t.Cleanup(func() { networkDetectOrganize = original })
	networkDetectOrganize = func(context.Context, netdetect.OrganizeOptions) (*netdetect.OrganizeReport, error) {
		return &netdetect.OrganizeReport{Suggestions: []models.NetworkSuggestion{{
			ID: "remove-甲", Kind: models.SuggestionRemoveAddress,
			Title: "甲：去掉「机房」里的地址 172.24.200.47", DefaultChecked: true,
			DeviceID: device.ID, DeviceName: "甲",
			OldAddress: "172.24.200.47", OldNetworkID: networkID, OldNetworkName: "机房",
			Reason:             "这是「乙」的网卡地址；「甲」是经「乙」的端口转发登录的。登录地址会保留，不影响登录。",
			LoginAddressToKeep: "172.24.200.47", LoginServerID: serverID,
		}}}, nil
	}
	out := runCli(t, "networks", "detect", "--apply-defaults")
	if !strings.Contains(out, "「甲」的登录地址已记为 172.24.200.47") {
		t.Fatalf("命令行输出缺少登录地址改动：\n%s", out)
	}
	check, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	loaded, err := check.GetServer(serverID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Host != "172.24.200.47" || loaded.Port != 30000 {
		t.Fatalf("服务器条目 = host %q port %d，想要 172.24.200.47:30000", loaded.Host, loaded.Port)
	}
}
