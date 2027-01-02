package netdetect

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

// TestOrganizeRealWorldEndToEnd 重现规格要求的真实登记与错误，断言一次整
// 理给出全部建议；把建议全部应用后再跑一遍，建议为空（幂等）。
func TestOrganizeRealWorldEndToEnd(t *testing.T) {
	st, outputs := seedRealWorldRegistration(t)
	view := loadTestView(t, st)
	var progressMessages []string
	report, err := Organize(t.Context(), OrganizeOptions{
		View:        view,
		Store:       st,
		RemoteRun:   realWorldRemoteRun(outputs),
		LocalRun:    noLocalDetectOutput,
		LocalDevice: func() (*models.Device, error) { return nil, nil },
		LinkRemoteProbe: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			return "", errors.New("互通检查没有可登录的起点服务器")
		},
		Progress: func(event ProgressEvent) {
			progressMessages = append(progressMessages, event.Message)
		},
	})
	if err != nil {
		t.Fatalf("Organize 出错：%v", err)
	}
	if report.Summary.TotalDevices != 7 || report.Summary.IdentifiedDevices != 6 {
		t.Fatalf("识别摘要 = %+v", report.Summary)
	}
	if report.Summary.UnreachableDevices != 1 {
		t.Fatalf("应有一台机器连不上：%+v", report.Summary)
	}
	want := map[string]bool{
		"create:研发部局域网:172.27.14.0/24:研发部":                     true,
		"create:东区机房局域网:10.80.80.0/24:东区机房":                    true,
		"create:东区机房局域网 2:192.168.70.0/24:东区机房":                true,
		"remove:desk-mac:东区机房:192.168.60.137":                  true,
		"remove:build-vm:东区机房:172.26.200.47:18022(经虚拟机宿主DNAT)": true,
		"update:minipc:研发部:100.90.212.206:192.168.60.206":      true,
		"move:code-host:东区机房:东区机房局域网 2:192.168.70.46":          true,
		"add:desk-mac:NetBird:100.90.176.28":                   true,
		"add:minipc:NetBird:100.90.212.206":                    true,
		"add:vm-host:NetBird:100.90.199.10":                    true,
		"add:vm-host:东区机房:172.26.200.47":                       true,
		"add:build-vm:东区机房局域网:10.80.80.111":                    true,
		"add:soft-router:研发部:192.168.60.1":                     true,
		"add:soft-router:研发部局域网:172.27.14.11":                  true,
		"add:gpu-old:研发部:192.168.60.124":                       true,
		"fill:vm-host:东区机房":                                    true,
	}
	got := suggestionKeys(report.Suggestions)
	for key := range got {
		if !want[key] {
			t.Errorf("多余的建议：%s", key)
		}
	}
	for key := range want {
		if !got[key] {
			t.Errorf("缺少建议：%s", key)
		}
	}
	if report.Summary.Suggestions != len(want) || report.Summary.RegistrationIssues == 0 {
		t.Fatalf("报告摘要 = %+v", report.Summary)
	}
	if len(progressMessages) == 0 || !strings.Contains(progressMessages[0], "开始识别") {
		t.Fatalf("进度回调 = %v", progressMessages)
	}

	// 把全部建议应用到存储，模拟使用者勾选了所有建议。
	applied, err := st.ApplyNetworkSuggestions(store.NetworkSuggestionApplyRequest{
		Suggestions: report.Suggestions,
		Source:      store.CLISource(),
	})
	if err != nil {
		t.Fatalf("应用建议失败：%v", err)
	}
	if applied.Applied != len(want) || len(applied.Skipped) != 0 {
		t.Fatalf("应用结果 = %+v，想要全部 %d 条写入", applied, len(want))
	}
	if len(applied.CreatedNetworks) != 3 {
		t.Fatalf("新建网络数量 = %d，想要 3", len(applied.CreatedNetworks))
	}

	// 重新加载登记并再跑一遍：建议应为空（幂等）。
	freshView := loadTestView(t, st)
	secondReport, err := Organize(t.Context(), OrganizeOptions{
		View:        freshView,
		Store:       st,
		RemoteRun:   realWorldRemoteRun(outputs),
		LocalRun:    noLocalDetectOutput,
		LocalDevice: func() (*models.Device, error) { return nil, nil },
	})
	if err != nil {
		t.Fatalf("第二次 Organize 出错：%v", err)
	}
	if len(secondReport.Suggestions) != 0 {
		for _, suggestion := range secondReport.Suggestions {
			t.Errorf("应用后不应再给出的建议：%s（%s）", suggestionKey(suggestion), suggestion.Reason)
		}
	}
	if len(secondReport.OtherAddresses) != 0 {
		t.Errorf("应用后不应再有其他地址：%+v", secondReport.OtherAddresses)
	}
}

// TestOrganizeVirtualNetworksDetectAndApplyToStore 从真实网卡命令输出识别
// 到虚拟局域网地址，再把建议写入存储：同一软件两台机器只建一个网络，
// 两种软件同网段也能各建各的网络，写入后再次整理不再给建议。
func TestOrganizeVirtualNetworksDetectAndApplyToStore(t *testing.T) {
	st := newNetDetectTestStore(t)
	for _, name := range []string{"gpu-1", "web-1", "nb-1"} {
		addDetectServer(t, st, name, name+"-a", models.ShellPOSIX)
	}
	virtualOnlyOutput := func(interfaceName, address string) string {
		return wrapSections([2]string{
			sectionIPAddr,
			fmt.Sprintf("3: %s    inet %s/16 brd 100.127.255.255 scope global %s\\ ...",
				interfaceName, address, interfaceName),
		})
	}
	outputs := map[string]string{
		"gpu-1": virtualOnlyOutput("tailscale0", "100.64.0.10"),
		"web-1": virtualOnlyOutput("tailscale0", "100.64.0.11"),
		"nb-1":  virtualOnlyOutput("wt0", "100.64.0.20"),
	}
	report, err := Organize(t.Context(), OrganizeOptions{
		View:        loadTestView(t, st),
		Store:       st,
		RemoteRun:   realWorldRemoteRun(outputs),
		LocalRun:    noLocalDetectOutput,
		LocalDevice: func() (*models.Device, error) { return nil, nil },
	})
	if err != nil {
		t.Fatalf("Organize 出错：%v", err)
	}
	assertUniqueSuggestionIDs(t, report.Suggestions)
	tailscaleCreate := findSuggestion(report.Suggestions, func(s models.NetworkSuggestion) bool {
		return s.Kind == models.SuggestionCreateNetwork && s.ID == "create-network:virtual:Tailscale"
	})
	if tailscaleCreate == nil || tailscaleCreate.Reason !=
		"有 2 台机器装了 Tailscale（「gpu-1」「web-1」），这个虚拟局域网还没登记。" {
		t.Fatalf("Tailscale 新建建议 = %+v", tailscaleCreate)
	}
	netbirdCreate := findSuggestion(report.Suggestions, func(s models.NetworkSuggestion) bool {
		return s.Kind == models.SuggestionCreateNetwork && s.ID == "create-network:virtual:NetBird"
	})
	if netbirdCreate == nil || netbirdCreate.Reason !=
		"「nb-1」装了 NetBird，这个虚拟局域网还没登记。" {
		t.Fatalf("NetBird 新建建议 = %+v", netbirdCreate)
	}
	if len(report.Suggestions) != 5 {
		t.Fatalf("建议数量 = %d，想要 2 条新建网络与 3 条加地址：%+v",
			len(report.Suggestions), report.Suggestions)
	}
	applied, err := st.ApplyNetworkSuggestions(store.NetworkSuggestionApplyRequest{
		Suggestions: report.Suggestions, Source: store.CLISource(),
	})
	if err != nil {
		t.Fatalf("应用建议失败：%v", err)
	}
	if applied.Applied != 5 || len(applied.CreatedNetworks) != 2 {
		t.Fatalf("应用结果 = %+v", applied)
	}
	networks, err := st.ListNetworks(store.NetworkFilter{Type: models.NetworkVirtual})
	if err != nil {
		t.Fatal(err)
	}
	if len(networks) != 2 {
		t.Fatalf("虚拟局域网数量 = %d，想要 2：%+v", len(networks), networks)
	}
	networkNames := map[string]bool{}
	networkIDs := map[string]bool{}
	for _, network := range networks {
		if network.NetworkRange != "100.64.0.0/10" {
			t.Fatalf("新建虚拟局域网网段 = %q：%+v", network.NetworkRange, network)
		}
		networkNames[network.Name] = true
		networkIDs[network.ID] = true
	}
	if !networkNames["Tailscale"] || !networkNames["NetBird"] || len(networkIDs) != 2 {
		t.Fatalf("同网段的两个虚拟局域网应是两个不同网络：%+v", networks)
	}
	tailscaleMembers, err := st.ListNetworkMembershipsForNetwork("Tailscale")
	if err != nil {
		t.Fatal(err)
	}
	if len(tailscaleMembers) != 2 {
		t.Fatalf("Tailscale 成员数量 = %d，想要 2：%+v", len(tailscaleMembers), tailscaleMembers)
	}
	addresses := map[string]string{}
	for _, membership := range tailscaleMembers {
		addresses[membership.DeviceName] = membership.Address
	}
	if addresses["gpu-1"] != "100.64.0.10" || addresses["web-1"] != "100.64.0.11" {
		t.Fatalf("Tailscale 成员地址 = %+v", addresses)
	}
	netbirdMembers, err := st.ListNetworkMembershipsForNetwork("NetBird")
	if err != nil {
		t.Fatal(err)
	}
	if len(netbirdMembers) != 1 || netbirdMembers[0].DeviceName != "nb-1" ||
		netbirdMembers[0].Address != "100.64.0.20" {
		t.Fatalf("NetBird 成员 = %+v", netbirdMembers)
	}
	// 再次整理应为空，确认应用后登记完全对得上。
	second, err := Organize(t.Context(), OrganizeOptions{
		View:        loadTestView(t, st),
		Store:       st,
		RemoteRun:   realWorldRemoteRun(outputs),
		LocalRun:    noLocalDetectOutput,
		LocalDevice: func() (*models.Device, error) { return nil, nil },
	})
	if err != nil {
		t.Fatalf("第二次 Organize 出错：%v", err)
	}
	if len(second.Suggestions) != 0 {
		t.Fatalf("应用后再次整理不应再有建议：%+v", second.Suggestions)
	}
}
