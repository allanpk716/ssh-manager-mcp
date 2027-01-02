package netdetect

import (
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

// TestBuildSuggestionsRemovesAddressOwnedByAnotherMachine 重现端口转发场
// 景：甲登记在机房 172.24.200.47，但它自己的网卡只有 10.66.66.11；这个
// 地址实际在乙的网卡上。整理应建议去掉甲的这条地址，并让乙接手。
func TestBuildSuggestionsRemovesAddressOwnedByAnotherMachine(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddSite("机房", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "机房", Type: models.NetworkPhysical, SiteName: "机房",
		NetworkRange: "172.24.200.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	deviceA, err := st.AddDeviceAtSite("甲", "", "", "机房")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddServer(&models.Server{
		Name: "甲-ssh", Host: "172.24.200.47", Port: 22, User: "root",
		DeviceID: deviceA.ID, ShellType: models.ShellPOSIX,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership("甲", "机房", "172.24.200.47"); err != nil {
		t.Fatal(err)
	}
	deviceB, err := st.AddDeviceAtSite("乙", "", "", "机房")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddServer(&models.Server{
		Name: "乙-ssh", Host: "172.24.200.47", Port: 22, User: "root",
		DeviceID: deviceB.ID, ShellType: models.ShellPOSIX,
	}); err != nil {
		t.Fatal(err)
	}
	results := []DetectResult{
		{
			DeviceID: deviceA.ID, DeviceName: "甲", Status: DetectIdentified,
			Addresses: []DetectedAddress{{
				InterfaceName: "eth0", Address: "10.66.66.11",
				PrefixLength: 24, Kind: AddressPhysical, Primary: true,
			}},
		},
		{
			DeviceID: deviceB.ID, DeviceName: "乙", Status: DetectIdentified,
			Addresses: []DetectedAddress{{
				InterfaceName: "eth0", Address: "172.24.200.47",
				PrefixLength: 24, Kind: AddressPhysical, Primary: true,
			}},
			DefaultGateway: "172.24.200.1", DefaultGatewayInterface: "eth0",
			GatewayMACs: map[string]string{"172.24.200.1": "02:00:00:00:00:01"},
		},
	}
	view := loadTestView(t, st)
	suggestions, _ := BuildSuggestions(results, view)
	var remove, add *models.NetworkSuggestion
	for index := range suggestions {
		suggestion := &suggestions[index]
		if suggestion.Kind == models.SuggestionRemoveAddress && suggestion.DeviceName == "甲" {
			remove = suggestion
		}
		if suggestion.Kind == models.SuggestionAddAddress && suggestion.DeviceName == "乙" &&
			suggestion.Address == "172.24.200.47" {
			add = suggestion
		}
	}
	if remove == nil {
		t.Fatalf("缺少甲去掉地址的建议：%v", suggestionKeys(suggestions))
	}
	if remove.Title != "甲：去掉「机房」里的地址 172.24.200.47" {
		t.Fatalf("标题 = %q", remove.Title)
	}
	if remove.Reason != "这是「乙」的网卡地址；「甲」是经「乙」的端口转发登录的。登录方式不受影响。" {
		t.Fatalf("理由 = %q", remove.Reason)
	}
	if !remove.DefaultChecked {
		t.Fatal("去掉甲的错误地址应默认勾选")
	}
	if add == nil {
		t.Fatalf("缺少乙登记这个地址的建议：%v", suggestionKeys(suggestions))
	}

	// 先应用新增、再应用去掉：存储层按固定次序执行，仍然应一次成功。
	_, err = st.ApplyNetworkSuggestions(store.NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{*add, *remove},
		Source:      store.CLISource(),
	})
	if err != nil {
		t.Fatalf("甲让出的地址应由乙接手，一次应用不应失败：%v", err)
	}
	membershipsA, err := st.ListNetworkMemberships("甲")
	if err != nil {
		t.Fatal(err)
	}
	for _, membership := range membershipsA {
		if membership.NetworkName == "机房" && membership.Address == "172.24.200.47" {
			t.Fatalf("甲的旧登记应已去掉：%+v", membershipsA)
		}
	}
	membershipsB, err := st.ListNetworkMemberships("乙")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, membership := range membershipsB {
		if membership.NetworkName == "机房" && membership.Address == "172.24.200.47" {
			found = true
		}
	}
	if !found {
		t.Fatalf("乙应接手 172.24.200.47：%+v", membershipsB)
	}
}

// TestCheckRegistrationSkipsEntryAddressIssueForPhysicalMember 验证已经登
// 记在别的物理局域网里的机器，不再因为服务器条目地址落在某个网段里而
// 提示「没有登记网络」。
func TestCheckRegistrationSkipsEntryAddressIssueForPhysicalMember(t *testing.T) {
	st := newNetDetectTestStore(t)
	for _, site := range []string{"机房", "办公室"} {
		if _, err := st.AddSite(site, ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, network := range []struct{ name, site, cidr string }{
		{"机房", "机房", "172.24.200.0/24"},
		{"办公室", "办公室", "10.0.0.0/24"},
	} {
		if _, err := st.AddNetwork(models.Network{
			Name: network.name, Type: models.NetworkPhysical,
			SiteName: network.site, NetworkRange: network.cidr,
		}); err != nil {
			t.Fatal(err)
		}
	}
	device, err := st.AddDeviceAtSite("甲", "", "", "办公室")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership("甲", "办公室", "10.0.0.5"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddServer(&models.Server{
		Name: "甲-ssh", Host: "172.24.200.47", Port: 22, User: "root",
		DeviceID: device.ID, ShellType: models.ShellPOSIX,
	}); err != nil {
		t.Fatal(err)
	}
	view := loadTestView(t, st)
	for _, issue := range CheckRegistration(view) {
		if issue.DeviceName == "甲" &&
			(issue.Code == IssueEntryAddressInNetwork || issue.Code == IssueDeviceWithoutNetworkOrSite) {
			t.Fatalf("已经登记物理局域网的机器不应再提示登录地址落在网段：%+v", issue)
		}
	}
}

func TestClassifyDetectReasonCategoriesAndTechnicalDetail(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"ssh dial: connect failed: timed out", "超时"},
		{"ssh dial: connect failed: connection refused", "拒绝"},
		{"connect failed: no route to host", "不在线"},
		{"ssh: handshake failed: EOF", "断开"},
		{"permission denied (publickey)", "登录被拒绝"},
		{"ssh dial: ssh: handshake failed: host key for [REDACTED] is unknown", "连不上"},
		{"登录成功，但没有读出任何可用的网卡地址", "没有读出"},
	}
	forbidden := []string{"ssh dial:", "handshake failed", "[REDACTED]"}
	for _, testCase := range cases {
		friendly, detail := ClassifyDetectReason(testCase.raw)
		if !strings.Contains(friendly, testCase.want) {
			t.Errorf("ClassifyDetectReason(%q) = %q，想要包含 %q", testCase.raw, friendly, testCase.want)
		}
		for _, banned := range forbidden {
			if strings.Contains(friendly, banned) {
				t.Errorf("给使用者看的说明不应包含原文 %q：%q", banned, friendly)
			}
		}
		hasTechnical := false
		for _, banned := range forbidden {
			if strings.Contains(testCase.raw, banned) {
				hasTechnical = true
			}
		}
		if hasTechnical && detail != testCase.raw {
			t.Errorf("技术细节应保留原文：%q，实际 %q", testCase.raw, detail)
		}
	}
}
