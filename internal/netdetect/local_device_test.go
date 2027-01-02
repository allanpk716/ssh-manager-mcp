package netdetect

import (
	"context"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

func linuxDetectOutput(address, gateway, mac string) string {
	sections := [][2]string{
		{sectionIPAddr, "2: eth0    inet " + address + "/24 brd 192.168.1.255 scope global eth0"},
		{sectionIPRoute, "default via " + gateway + " dev eth0"},
	}
	if mac != "" {
		sections = append(sections, [2]string{sectionIPNeigh, gateway + " dev eth0 lladdr " + mac + " REACHABLE"})
	}
	return wrapSections(sections...)
}

func findSuggestion(
	suggestions []models.NetworkSuggestion, match func(models.NetworkSuggestion) bool,
) *models.NetworkSuggestion {
	for index := range suggestions {
		if match(suggestions[index]) {
			return &suggestions[index]
		}
	}
	return nil
}

func TestDetectorRunDetectsUnregisteredLocalComputer(t *testing.T) {
	st := newNetDetectTestStore(t)
	addDetectServer(t, st, "server-a", "server-a", models.ShellPOSIX)
	localOutput := wrapSections(
		[2]string{sectionIPAddr, strings.Join([]string{
			"2: eth0    inet 192.168.50.10/24 brd 192.168.50.255 scope global eth0",
			"3: tailscale0    inet 100.64.0.10/16 brd 100.64.255.255 scope global tailscale0",
		}, "\n")},
		[2]string{sectionIPRoute, "default via 192.168.50.1 dev eth0"},
		[2]string{sectionIPNeigh, "192.168.50.1 dev eth0 lladdr aa:bb:cc:dd:ee:01 REACHABLE"},
	)
	detector := &Detector{
		Store: st,
		RemoteRun: func(context.Context, *models.Server, models.ShellType, string) (string, error) {
			return "", context.DeadlineExceeded
		},
		LocalRun:    func(context.Context) (string, error) { return localOutput, nil },
		LocalDevice: func() (*models.Device, error) { return nil, nil },
		Hostname:    func() string { return "test-mac.local" },
	}
	results, err := detector.Run(context.Background(), nil)
	if err != nil {
		t.Fatalf("识别失败：%v", err)
	}
	var local *DetectResult
	for index := range results {
		if results[index].Local {
			local = &results[index]
			break
		}
	}
	if local == nil || !local.LocalUnregistered || local.LocalLabel != "这台电脑" || local.DeviceName != "test-mac" {
		t.Fatalf("本机识别结果应标明「这台电脑」：%+v", local)
	}
	suggestions, _ := BuildSuggestions(results, loadTestView(t, st))
	create := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
		return s.Kind == models.SuggestionCreateLocalDevice
	})
	if create == nil {
		t.Fatalf("缺少把本机加进机器地图的建议：%+v", suggestions)
	}
	if create.Title != "把这台电脑「test-mac」加进机器地图" ||
		create.Reason != "有了它，才能算出这台电脑连服务器走哪条线路最快。" ||
		!create.DefaultChecked || create.DeviceName != "test-mac" {
		t.Fatalf("本机设备建议 = %+v", create)
	}
	if add := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
		return s.Kind == models.SuggestionAddAddress && s.DeviceID == LocalDeviceSuggestionID &&
			s.Address == "192.168.50.10"
	}); add == nil || add.NetworkName != "局域网" {
		t.Fatalf("本机网卡地址应随带登记建议：%+v", suggestions)
	}
	if add := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
		return s.Kind == models.SuggestionAddAddress && s.DeviceID == LocalDeviceSuggestionID &&
			s.Address == "100.64.0.10"
	}); add == nil || add.NetworkName != "Tailscale" {
		t.Fatalf("本机虚拟地址应随带虚拟局域网登记建议：%+v", suggestions)
	}
}

func TestOrganizeUsesUnregisteredLocalComputerAsLinkStart(t *testing.T) {
	st := newNetDetectTestStore(t)
	remoteOutputs := map[string]string{
		"a1": linuxDetectOutput("192.168.1.11", "192.168.1.1", "aa:aa:aa:aa:aa:01"),
		"a2": linuxDetectOutput("192.168.1.12", "192.168.1.1", "aa:aa:aa:aa:aa:01"),
		"b1": linuxDetectOutput("10.0.0.11", "10.0.0.1", "bb:bb:bb:bb:bb:02"),
		"b2": linuxDetectOutput("10.0.0.12", "10.0.0.1", "bb:bb:bb:bb:bb:02"),
	}
	for name := range remoteOutputs {
		addDetectServer(t, st, name, name, models.ShellPOSIX)
	}
	localOutput := linuxDetectOutput("192.168.1.50", "192.168.1.1", "aa:aa:aa:aa:aa:01")
	var localProbes []string
	var progress []ProgressEvent
	report, err := Organize(context.Background(), OrganizeOptions{
		View:        loadTestView(t, st),
		Store:       st,
		LocalDevice: func() (*models.Device, error) { return nil, nil },
		LocalRun:    func(context.Context) (string, error) { return localOutput, nil },
		Hostname:    func() string { return "test-mac.local" },
		LocalLabel:  "这台电脑",
		RemoteRun: func(_ context.Context, server *models.Server, _ models.ShellType, _ string) (string, error) {
			return remoteOutputs[server.Name], nil
		},
		LinkLocalProbe: func(_ context.Context, address string, port int, _ time.Duration) (time.Duration, error) {
			localProbes = append(localProbes, address)
			if strings.HasPrefix(address, "10.0.0.") {
				return 2 * time.Millisecond, nil
			}
			return 0, context.DeadlineExceeded
		},
		LinkRemoteProbe: func(context.Context, *models.Server, models.ShellType, string) (string, error) {
			return "SSHMGR-PROBE 0 ok 1\n", nil
		},
		Progress: func(event ProgressEvent) { progress = append(progress, event) },
	})
	if err != nil {
		t.Fatalf("整理失败：%v", err)
	}
	create := findSuggestion(report.Suggestions, func(s models.NetworkSuggestion) bool {
		return s.Kind == models.SuggestionCreateLocalDevice
	})
	if create == nil {
		t.Fatalf("缺少本机设备建议：%+v", report.Suggestions)
	}
	link := findSuggestion(report.Suggestions, func(s models.NetworkSuggestion) bool {
		return s.Kind == models.SuggestionAddLink &&
			strings.Contains(s.Reason, "实测从「test-mac」连到「b1」")
	})
	if link == nil {
		for _, suggestion := range report.Suggestions {
			if suggestion.Kind == models.SuggestionAddLink {
				t.Logf("互通建议理由：%s", suggestion.Reason)
			}
		}
		t.Fatalf("缺少以本机为起点的互通实测建议：%+v", report.Suggestions)
	}
	if len(localProbes) == 0 {
		t.Fatal("本机起点应直接在各目标端口上测试")
	}
	if len(progress) == 0 || !strings.Contains(progress[0].Message, "开始识别") {
		t.Fatalf("进度回调 = %+v", progress)
	}
}

func TestDetectorLocalAllIgnoredProducesNoSuggestion(t *testing.T) {
	st := newNetDetectTestStore(t)
	localOutput := wrapSections([2]string{sectionIPAddr, "1: lo    inet 127.0.0.1/8 scope host lo"})
	detector := &Detector{
		Store:       st,
		LocalRun:    func(context.Context) (string, error) { return localOutput, nil },
		LocalDevice: func() (*models.Device, error) { return nil, nil },
		Hostname:    func() string { return "container" },
	}
	results, err := detector.Run(context.Background(), nil)
	if err != nil {
		t.Fatalf("识别失败：%v", err)
	}
	if len(results) != 0 {
		t.Fatalf("本机网卡全是忽略类型时不应留下识别结果：%+v", results)
	}
	suggestions, _ := BuildSuggestions(results, loadTestView(t, st))
	if len(suggestions) != 0 {
		t.Fatalf("本机网卡全是忽略类型时不应给建议：%+v", suggestions)
	}
}

func TestBuildSuggestionsCreatesOrLinksLocalDevice(t *testing.T) {
	t.Run("同名同地址只关联", func(t *testing.T) {
		st := newNetDetectTestStore(t)
		if _, err := st.AddSite("家", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddNetwork(models.Network{
			Name: "家局域网", Type: models.NetworkPhysical, SiteName: "家", NetworkRange: "192.168.50.0/24",
		}); err != nil {
			t.Fatal(err)
		}
		device, _ := addDetectServer(t, st, "test-mac", "test-mac-a", models.ShellPOSIX)
		if _, err := st.AddNetworkMembership(device.Name, "家局域网", "192.168.50.10"); err != nil {
			t.Fatal(err)
		}
		view := loadTestView(t, st)
		result := DetectResult{
			DeviceID: LocalDeviceSuggestionID, DeviceName: "test-mac.local", Status: DetectIdentified,
			Local: true, LocalUnregistered: true, LocalLabel: "这台电脑",
			Addresses: []DetectedAddress{{InterfaceName: "eth0", Address: "192.168.50.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
		}
		suggestions, _ := BuildSuggestions([]DetectResult{result}, view)
		link := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
			return s.Kind == models.SuggestionLinkLocalDevice
		})
		if link == nil || link.Title != "这台电脑就是地图里的「test-mac」" || link.DeviceID != device.ID || !link.DefaultChecked {
			t.Fatalf("同名同地址应只建议关联：%+v", suggestions)
		}
		if findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
			return s.Kind == models.SuggestionCreateLocalDevice
		}) != nil {
			t.Fatalf("不应再建议新建本机设备：%+v", suggestions)
		}
	})
	t.Run("重名但地址不同加后缀", func(t *testing.T) {
		st := newNetDetectTestStore(t)
		addDetectServer(t, st, "test-mac", "test-mac-a", models.ShellPOSIX)
		view := loadTestView(t, st)
		result := DetectResult{
			DeviceID: LocalDeviceSuggestionID, DeviceName: "test-mac.local", Status: DetectIdentified,
			Local: true, LocalUnregistered: true, LocalLabel: "这台电脑",
			Addresses: []DetectedAddress{{InterfaceName: "eth0", Address: "192.168.50.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
		}
		suggestions, _ := BuildSuggestions([]DetectResult{result}, view)
		create := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
			return s.Kind == models.SuggestionCreateLocalDevice
		})
		if create == nil || create.DeviceName != "test-mac（这台电脑）" ||
			create.Title != "把这台电脑「test-mac」加进机器地图" {
			t.Fatalf("重名但地址不同时应加「（这台电脑）」：%+v", create)
		}
	})
	t.Run("服务器条目地址判定为本机", func(t *testing.T) {
		st := newNetDetectTestStore(t)
		addDetectServer(t, st, "nas", "nas-a", models.ShellPOSIX)
		view := loadTestView(t, st)
		view.Servers[0].Host = "192.168.50.10"
		result := DetectResult{
			DeviceID: LocalDeviceSuggestionID, DeviceName: "test-mac.local", Status: DetectIdentified,
			Local: true, LocalUnregistered: true, LocalLabel: "这台电脑",
			Addresses: []DetectedAddress{{InterfaceName: "eth0", Address: "192.168.50.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
		}
		suggestions, _ := BuildSuggestions([]DetectResult{result}, view)
		link := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
			return s.Kind == models.SuggestionLinkLocalDevice
		})
		if link == nil || link.DeviceName != "nas" ||
			link.Title != "这台电脑就是地图里的「nas」" {
			t.Fatalf("服务器条目地址就是本机地址时应建议关联已有设备：%+v", suggestions)
		}
	})
	t.Run("中心机说法", func(t *testing.T) {
		st := newNetDetectTestStore(t)
		view := loadTestView(t, st)
		result := DetectResult{
			DeviceID: LocalDeviceSuggestionID, DeviceName: "center.local", Status: DetectIdentified,
			Local: true, LocalUnregistered: true, LocalLabel: "这台中心机",
			Addresses: []DetectedAddress{{InterfaceName: "eth0", Address: "192.168.50.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
		}
		suggestions, _ := BuildSuggestions([]DetectResult{result}, view)
		create := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
			return s.Kind == models.SuggestionCreateLocalDevice
		})
		if create == nil || create.Title != "把这台中心机「center」加进机器地图" ||
			!strings.Contains(create.Reason, "这台中心机连服务器走哪条线路最快") {
			t.Fatalf("中心机上的说法 = %+v", create)
		}
	})
}

func TestBuildSuggestionsNoNeedConfirmWhenGatewayMACMissingButNotAmbiguous(t *testing.T) {
	st := newNetDetectTestStore(t)
	left, _ := addDetectServer(t, st, "left", "left-a", models.ShellPOSIX)
	right, _ := addDetectServer(t, st, "right", "right-a", models.ShellPOSIX)
	results := []DetectResult{
		{
			DeviceID: left.ID, DeviceName: "left", Status: DetectIdentified,
			Addresses:      []DetectedAddress{{InterfaceName: "eth0", Address: "10.5.0.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
			DefaultGateway: "10.5.0.1", DefaultGatewayInterface: "eth0",
			GatewayMACs: map[string]string{"10.5.0.1": "aa:aa:aa:aa:aa:01"},
		},
		{
			DeviceID: right.ID, DeviceName: "right", Status: DetectIdentified,
			Addresses:      []DetectedAddress{{InterfaceName: "eth0", Address: "10.5.0.11", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
			DefaultGateway: "10.5.0.1", DefaultGatewayInterface: "eth0",
			GatewayMACs: map[string]string{},
		},
	}
	suggestions, _ := BuildSuggestions(results, loadTestView(t, st))
	for _, suggestion := range suggestions {
		if strings.Contains(suggestion.Reason, "多组网关硬件地址不同") {
			t.Fatalf("只有一组已知网关硬件地址时不应提示核对：%s", suggestion.Reason)
		}
		if suggestion.Kind == models.SuggestionCreateNetwork && !suggestion.DefaultChecked {
			t.Fatalf("没有歧义且有两台机器的新局域网应默认勾选：%+v", suggestion)
		}
	}
	// 完全没有网关硬件地址记录时也不应误报。
	for index := range results {
		results[index].GatewayMACs = map[string]string{}
	}
	suggestions, _ = BuildSuggestions(results, loadTestView(t, st))
	for _, suggestion := range suggestions {
		if strings.Contains(suggestion.Reason, "多组网关硬件地址不同") || !suggestion.DefaultChecked {
			t.Fatalf("没有网关硬件地址记录时不应误报或取消勾选：%+v", suggestion)
		}
	}
}

func TestBuildSuggestionsNeedConfirmWhenTwoKnownGatewaysAndMissingMAC(t *testing.T) {
	st := newNetDetectTestStore(t)
	left, _ := addDetectServer(t, st, "left", "left-a", models.ShellPOSIX)
	right, _ := addDetectServer(t, st, "right", "right-a", models.ShellPOSIX)
	lost, _ := addDetectServer(t, st, "lost", "lost-a", models.ShellPOSIX)
	results := []DetectResult{
		{
			DeviceID: left.ID, DeviceName: "left", Status: DetectIdentified,
			Addresses:      []DetectedAddress{{InterfaceName: "eth0", Address: "10.6.0.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
			DefaultGateway: "10.6.0.1", DefaultGatewayInterface: "eth0",
			GatewayMACs: map[string]string{"10.6.0.1": "aa:aa:aa:aa:aa:01"},
		},
		{
			DeviceID: right.ID, DeviceName: "right", Status: DetectIdentified,
			Addresses:      []DetectedAddress{{InterfaceName: "eth0", Address: "10.6.0.11", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
			DefaultGateway: "10.6.0.1", DefaultGatewayInterface: "eth0",
			GatewayMACs: map[string]string{"10.6.0.1": "bb:bb:bb:bb:bb:02"},
		},
		{
			DeviceID: lost.ID, DeviceName: "lost", Status: DetectIdentified,
			Addresses:      []DetectedAddress{{InterfaceName: "eth0", Address: "10.6.0.12", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
			DefaultGateway: "10.6.0.1", DefaultGatewayInterface: "eth0",
			GatewayMACs: map[string]string{},
		},
	}
	suggestions, _ := BuildSuggestions(results, loadTestView(t, st))
	foundLost := false
	for _, suggestion := range suggestions {
		if suggestion.DeviceName != "lost" {
			continue
		}
		foundLost = true
		if !strings.Contains(suggestion.Reason, "这个网段有多组网关硬件地址不同的机器，请核对后再确认") {
			t.Fatalf("分不清属于哪组时应提示核对：%+v", suggestion)
		}
		if suggestion.DefaultChecked {
			t.Fatalf("分不清属于哪组时不应默认勾选：%+v", suggestion)
		}
	}
	if !foundLost {
		t.Fatalf("没有给出读不到网关硬件地址那台机器的建议：%+v", suggestions)
	}
}

func TestBuildSuggestionsLocalFillSiteAndUpdateAreNotDuplicated(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddSite("默认地点", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "老局域网", Type: models.NetworkPhysical, SiteName: "默认地点",
		NetworkRange: "10.20.0.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	device, _ := addDetectServer(t, st, "dual", "dual-a", models.ShellPOSIX)
	if _, err := st.AddNetworkMembership("dual", "老局域网", "10.20.0.9"); err != nil {
		t.Fatal(err)
	}
	peerOld, _ := addDetectServer(t, st, "peer-old", "peer-old-a", models.ShellPOSIX)
	if _, err := st.AddNetworkMembership("peer-old", "老局域网", "10.20.0.10"); err != nil {
		t.Fatal(err)
	}
	peerNew, _ := addDetectServer(t, st, "peer-new", "peer-new-a", models.ShellPOSIX)
	results := []DetectResult{
		{
			DeviceID: device.ID, DeviceName: "dual", Status: DetectIdentified,
			Addresses: []DetectedAddress{
				{InterfaceName: "eth1", Address: "10.21.0.5", PrefixLength: 24, Kind: AddressPhysical, Primary: true},
				{InterfaceName: "eth0", Address: "10.20.0.9", PrefixLength: 24, Kind: AddressPhysical},
			},
			DefaultGateway: "10.21.0.1", DefaultGatewayInterface: "eth1",
			GatewayMACs: map[string]string{"10.21.0.1": "cc:cc:cc:cc:cc:03"},
		},
		{
			DeviceID: peerOld.ID, DeviceName: "peer-old", Status: DetectIdentified,
			Addresses:      []DetectedAddress{{InterfaceName: "eth0", Address: "10.20.0.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
			DefaultGateway: "10.20.0.1", DefaultGatewayInterface: "eth0",
			GatewayMACs: map[string]string{"10.20.0.1": "aa:aa:aa:aa:aa:01"},
		},
		{
			DeviceID: peerNew.ID, DeviceName: "peer-new", Status: DetectIdentified,
			Addresses:      []DetectedAddress{{InterfaceName: "eth0", Address: "10.21.0.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
			DefaultGateway: "10.21.0.1", DefaultGatewayInterface: "eth0",
			GatewayMACs: map[string]string{"10.21.0.1": "cc:cc:cc:cc:cc:03"},
		},
	}
	suggestions, _ := BuildSuggestions(results, loadTestView(t, st))
	fillSites := 0
	addWithSite := 0
	for _, suggestion := range suggestions {
		if suggestion.Kind == models.SuggestionFillSite && suggestion.DeviceID == device.ID {
			fillSites++
		}
		if suggestion.Kind == models.SuggestionAddAddress && suggestion.DeviceID == device.ID &&
			(strings.TrimSpace(suggestion.SiteID) != "" || strings.TrimSpace(suggestion.SiteName) != "") {
			addWithSite++
		}
	}
	if addWithSite != 1 || fillSites != 0 {
		t.Fatalf("加地址建议已经补地点时不应再给重复的补地点建议：add=%d fill=%d %+v",
			addWithSite, fillSites, suggestions)
	}
}

func TestBuildSuggestionsCreatesOneVirtualNetworkForSameSoftware(t *testing.T) {
	st := newNetDetectTestStore(t)
	left, _ := addDetectServer(t, st, "left", "left-a", models.ShellPOSIX)
	right, _ := addDetectServer(t, st, "right", "right-a", models.ShellPOSIX)
	results := []DetectResult{
		{
			DeviceID: left.ID, DeviceName: "left", Status: DetectIdentified,
			Addresses: []DetectedAddress{{InterfaceName: "tailscale0", Address: "100.64.0.10", PrefixLength: 16, Kind: AddressVirtual, SoftwareName: "Tailscale"}},
		},
		{
			DeviceID: right.ID, DeviceName: "right", Status: DetectIdentified,
			Addresses: []DetectedAddress{{InterfaceName: "tailscale0", Address: "100.64.0.11", PrefixLength: 16, Kind: AddressVirtual, SoftwareName: "Tailscale"}},
		},
	}
	suggestions, _ := BuildSuggestions(results, loadTestView(t, st))
	creates := 0
	for _, suggestion := range suggestions {
		if suggestion.Kind == models.SuggestionCreateNetwork && suggestion.NewNetwork != nil &&
			suggestion.NewNetwork.Type == models.NetworkVirtual {
			creates++
		}
	}
	if creates != 1 {
		t.Fatalf("同一款虚拟组网软件只应建议新建一个虚拟局域网：%+v", suggestions)
	}
}

func TestBuildSuggestionsSuffixesOccupiedNetworkName(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddSite("老地方", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "局域网", Type: models.NetworkPhysical, SiteName: "老地方", NetworkRange: "10.90.0.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	device, _ := addDetectServer(t, st, "single", "single-a", models.ShellPOSIX)
	result := DetectResult{
		DeviceID: device.ID, DeviceName: "single", Status: DetectIdentified,
		Addresses:      []DetectedAddress{{InterfaceName: "eth0", Address: "10.91.0.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
		DefaultGateway: "10.91.0.1", DefaultGatewayInterface: "eth0",
		GatewayMACs: map[string]string{"10.91.0.1": "aa:aa:aa:aa:aa:01"},
	}
	suggestions, _ := BuildSuggestions([]DetectResult{result}, loadTestView(t, st))
	create := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
		return s.Kind == models.SuggestionCreateNetwork
	})
	if create == nil || create.NewNetwork.Name != "局域网 2" ||
		create.NewNetwork.CreateSiteName != "默认地点" {
		t.Fatalf("重名网络应在后面加空格和数字：%+v", create)
	}
}

func TestBuildSuggestionsUpdateAddressDoesNotAlsoRemoveSameMembership(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddSite("机房", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "机房局域网", Type: models.NetworkPhysical, SiteName: "机房", NetworkRange: "192.168.1.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "Tailscale", Type: models.NetworkVirtual, NetworkRange: "100.64.0.0/10",
	}); err != nil {
		t.Fatal(err)
	}
	device, _ := addDetectServer(t, st, "nuc", "nuc-a", models.ShellPOSIX)
	// 物理局域网里错登记了虚拟地址，虚拟局域网里也登记了这个地址。
	if _, err := st.AddNetworkMembership("nuc", "机房局域网", "100.64.0.10"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership("nuc", "Tailscale", "100.64.0.10"); err != nil {
		t.Fatal(err)
	}
	result := DetectResult{
		DeviceID: device.ID, DeviceName: "nuc", Status: DetectIdentified,
		Addresses: []DetectedAddress{
			{InterfaceName: "eth0", Address: "192.168.1.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true},
			{InterfaceName: "tailscale0", Address: "100.64.0.10", PrefixLength: 16, Kind: AddressVirtual, SoftwareName: "Tailscale"},
		},
		DefaultGateway: "192.168.1.1", DefaultGatewayInterface: "eth0",
		GatewayMACs: map[string]string{"192.168.1.1": "aa:aa:aa:aa:aa:01"},
	}
	view := loadTestView(t, st)
	suggestions, _ := BuildSuggestions([]DetectResult{result}, view)
	foundUpdate := false
	for _, suggestion := range suggestions {
		if suggestion.Kind == models.SuggestionRemoveAddress &&
			suggestion.DeviceName == "nuc" && suggestion.OldNetworkName == "机房局域网" {
			t.Fatalf("同一成员已经要改地址，不应再给去掉它的建议：%+v", suggestions)
		}
		if suggestion.Kind == models.SuggestionUpdateAddress && suggestion.DeviceName == "nuc" &&
			suggestion.OldNetworkName == "机房局域网" && suggestion.Address == "192.168.1.10" {
			foundUpdate = true
		}
	}
	if !foundUpdate {
		t.Fatalf("应把物理局域网里的虚拟地址改成局域网地址：%+v", suggestions)
	}
	// 同一批建议一起应用不应因为互相冲突失败。
	if _, err := st.ApplyNetworkSuggestions(store.NetworkSuggestionApplyRequest{
		Suggestions: suggestions, Source: store.CLISource(),
	}); err != nil {
		t.Fatalf("应用建议失败：%v", err)
	}
}
