package netdetect

import (
	"fmt"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

// suggestionKey 把建议压缩成可比较的短键，方便整表断言。
func suggestionKey(suggestion models.NetworkSuggestion) string {
	switch suggestion.Kind {
	case models.SuggestionCreateNetwork:
		return fmt.Sprintf("create:%s:%s:%s", suggestion.NewNetwork.Name, suggestion.NewNetwork.NetworkRange, suggestion.NewNetwork.SiteName)
	case models.SuggestionRemoveAddress:
		return fmt.Sprintf("remove:%s:%s:%s", suggestion.DeviceName, suggestion.OldNetworkName, suggestion.OldAddress)
	case models.SuggestionUpdateAddress:
		return fmt.Sprintf("update:%s:%s:%s:%s", suggestion.DeviceName, suggestion.NetworkName, suggestion.OldAddress, suggestion.Address)
	case models.SuggestionMoveAddress:
		return fmt.Sprintf("move:%s:%s:%s:%s", suggestion.DeviceName, suggestion.OldNetworkName, suggestion.NetworkName, suggestion.Address)
	case models.SuggestionAddAddress:
		return fmt.Sprintf("add:%s:%s:%s", suggestion.DeviceName, suggestion.NetworkName, suggestion.Address)
	case models.SuggestionFillSite:
		return fmt.Sprintf("fill:%s:%s", suggestion.DeviceName, suggestion.SiteName)
	case models.SuggestionAddLink:
		return fmt.Sprintf("link:%s:%s", suggestion.FromNetworkName, suggestion.ToNetworkName)
	}
	return string(suggestion.Kind) + ":" + suggestion.ID
}

// suggestionKeys 把建议列表转成键集合。
func suggestionKeys(suggestions []models.NetworkSuggestion) map[string]bool {
	keys := make(map[string]bool, len(suggestions))
	for _, suggestion := range suggestions {
		keys[suggestionKey(suggestion)] = true
	}
	return keys
}

func TestBuildSuggestionsRealWorldRegistration(t *testing.T) {
	st, outputs := seedRealWorldRegistration(t)
	view := loadTestView(t, st)
	detector := &Detector{
		Store:       st,
		RemoteRun:   realWorldRemoteRun(outputs),
		LocalRun:    noLocalDetectOutput,
		LocalDevice: func() (*models.Device, error) { return nil, nil },
	}
	results, err := detector.Run(t.Context(), nil)
	if err != nil {
		t.Fatalf("识别失败：%v", err)
	}
	if len(results) != 7 {
		t.Fatalf("识别结果数量 = %d，想要 7", len(results))
	}
	suggestions, other := BuildSuggestions(results, view)
	assertUniqueSuggestionIDs(t, suggestions)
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
	got := suggestionKeys(suggestions)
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
	// 只按网段推断的建议默认不勾选，其余默认勾选。
	for _, suggestion := range suggestions {
		wantChecked := true
		if suggestion.DeviceName == "gpu-old" {
			wantChecked = false
		}
		if suggestion.Kind == models.SuggestionCreateNetwork &&
			(suggestion.NewNetwork.Name == "东区机房局域网" ||
				suggestion.NewNetwork.Name == "研发部局域网" ||
				suggestion.NewNetwork.Name == "东区机房局域网 2") {
			wantChecked = false
		}
		if suggestion.DeviceName == "build-vm" && suggestion.NetworkName == "东区机房局域网" {
			wantChecked = false
		}
		if suggestion.DeviceName == "soft-router" && suggestion.NetworkName == "研发部局域网" {
			wantChecked = false
		}
		if suggestion.DefaultChecked != wantChecked {
			t.Errorf("建议 %s 默认勾选 = %v，想要 %v", suggestionKey(suggestion), suggestion.DefaultChecked, wantChecked)
		}
		if !wantChecked && suggestion.Kind == models.SuggestionCreateNetwork &&
			!strings.Contains(suggestion.Reason, "这个局域网目前只有这一台，登记了暂时用不上") {
			t.Errorf("只有一台机器的新建局域网理由应说明暂时用不上：%s", suggestion.Reason)
		}
		if !wantChecked && suggestion.Kind == models.SuggestionAddAddress &&
			((suggestion.DeviceName == "build-vm" && suggestion.NetworkName == "东区机房局域网") ||
				(suggestion.DeviceName == "soft-router" && suggestion.NetworkName == "研发部局域网")) &&
			!strings.Contains(suggestion.Reason, "这个局域网目前只有这一台，登记了暂时用不上") {
			t.Errorf("只有一台机器的新局域网成员理由应说明暂时用不上：%s", suggestion.Reason)
		}
		for _, banned := range []string{"服务器条目", "网络成员", "覆盖", "绕过限制", "虚拟组网软件", "目标网络网段"} {
			if strings.Contains(suggestion.Reason, banned) {
				t.Errorf("建议 %s 的理由不应出现 %q：%s", suggestionKey(suggestion), banned, suggestion.Reason)
			}
		}
		if count := strings.Count(suggestion.Reason, "。"); count > 2 {
			t.Errorf("建议 %s 的理由最多两句，实际 %d 句：%s", suggestionKey(suggestion), count, suggestion.Reason)
		}
		switch {
		case suggestion.Kind == models.SuggestionUpdateAddress && suggestion.DeviceName == "minipc":
			if suggestion.Reason != "100.90.212.206 是 NetBird 的地址；它的局域网地址是 192.168.60.206。" {
				t.Errorf("改地址理由 = %q", suggestion.Reason)
			}
		case suggestion.Kind == models.SuggestionFillSite && suggestion.DeviceName == "vm-host":
			if suggestion.Reason != "它在「东区机房」这个局域网里，那里登记的地点是「东区机房」。" {
				t.Errorf("补地点理由 = %q", suggestion.Reason)
			}
		case suggestion.Kind == models.SuggestionMoveAddress && suggestion.DeviceName == "code-host":
			if suggestion.Reason != "登录看到它在 192.168.70.0/24，不在「东区机房」的 172.26.200.0/24 里。" {
				t.Errorf("移动理由 = %q", suggestion.Reason)
			}
		}
	}
	if len(other) != 0 {
		t.Errorf("不应有其他地址：%+v", other)
	}
}

func TestBuildSuggestionsListsNonPrimaryUnmatchedAddressAsOther(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddSite("东区机房", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{Name: "东区机房", Type: models.NetworkPhysical, SiteName: "东区机房", NetworkRange: "172.26.200.0/24"}); err != nil {
		t.Fatal(err)
	}
	device, _ := addDetectServer(t, st, "pve", "pve-a", models.ShellPOSIX)
	result := DetectResult{
		DeviceID: device.ID, DeviceName: "pve", Status: DetectIdentified,
		Addresses: []DetectedAddress{
			{InterfaceName: "vmbr0", Address: "172.26.200.47", PrefixLength: 24, Kind: AddressPhysical, Primary: true},
			{InterfaceName: "vmbr1", Address: "10.80.80.1", PrefixLength: 24, Kind: AddressPhysical},
		},
		DefaultGateway: "172.26.200.1", DefaultGatewayInterface: "vmbr0",
		GatewayMACs: map[string]string{"172.26.200.1": "02:00:5e:3b:49:76"},
	}
	view := loadTestView(t, st)
	suggestions, other := BuildSuggestions([]DetectResult{result}, view)
	got := suggestionKeys(suggestions)
	if !got["add:pve:东区机房:172.26.200.47"] {
		t.Errorf("默认路由网卡上的地址应建议登记：%v", got)
	}
	if len(other) != 1 || other[0].DeviceName != "pve" || other[0].Address != "10.80.80.1" {
		t.Fatalf("非默认路由且对不上已登记网络的地址应列为其他地址：%+v", other)
	}
	if !strings.Contains(other[0].Note, "默认只列为其他地址") {
		t.Errorf("其他地址说明 = %q", other[0].Note)
	}
}

func TestBuildSuggestionsIncludesGatewayAddressAsGroupMember(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddSite("东区机房", ""); err != nil {
		t.Fatal(err)
	}
	pve, _ := addDetectServer(t, st, "pve", "pve-a", models.ShellPOSIX)
	client, _ := addDetectServer(t, st, "client", "client-a", models.ShellPOSIX)
	results := []DetectResult{
		{
			DeviceID: pve.ID, DeviceName: "pve", Status: DetectIdentified,
			Addresses: []DetectedAddress{
				{InterfaceName: "vmbr0", Address: "172.26.200.47", PrefixLength: 24, Kind: AddressPhysical, Primary: true},
				{InterfaceName: "vmbr1", Address: "10.80.80.1", PrefixLength: 24, Kind: AddressPhysical},
			},
			DefaultGateway: "172.26.200.1", DefaultGatewayInterface: "vmbr0",
			GatewayMACs: map[string]string{"172.26.200.1": "02:00:5e:3b:49:76"},
		},
		{
			DeviceID: client.ID, DeviceName: "client", Status: DetectIdentified,
			Addresses: []DetectedAddress{
				{InterfaceName: "eth0", Address: "10.80.80.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true},
			},
			DefaultGateway: "10.80.80.1", DefaultGatewayInterface: "eth0",
			GatewayMACs: map[string]string{"10.80.80.1": "aa:bb:cc:dd:ee:ff"},
		},
	}
	view := loadTestView(t, st)
	suggestions, other := BuildSuggestions(results, view)
	got := suggestionKeys(suggestions)
	if !got["add:pve:地点 1 的局域网:10.80.80.1"] {
		t.Errorf("等于组内网关的地址应作为成员给出建议：%v", got)
	}
	for _, address := range other {
		if address.DeviceName == "pve" && address.Address == "10.80.80.1" {
			t.Errorf("等于组内网关的地址不应列为其他地址：%+v", address)
		}
	}
}

func TestBuildSuggestionsSplitsSameSubnetByGatewayMAC(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddSite("办公室", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{Name: "办公室局域网", Type: models.NetworkPhysical, SiteName: "办公室", NetworkRange: "10.1.0.0/24"}); err != nil {
		t.Fatal(err)
	}
	left, _ := addDetectServer(t, st, "left", "left-a", models.ShellPOSIX)
	right, _ := addDetectServer(t, st, "right", "right-a", models.ShellPOSIX)
	results := []DetectResult{
		{
			DeviceID: left.ID, DeviceName: "left", Status: DetectIdentified,
			Addresses:      []DetectedAddress{{InterfaceName: "eth0", Address: "10.1.0.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
			DefaultGateway: "10.1.0.1", DefaultGatewayInterface: "eth0",
			GatewayMACs: map[string]string{"10.1.0.1": "aa:aa:aa:aa:aa:01"},
		},
		{
			DeviceID: right.ID, DeviceName: "right", Status: DetectIdentified,
			Addresses:      []DetectedAddress{{InterfaceName: "eth0", Address: "10.1.0.11", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
			DefaultGateway: "10.1.0.1", DefaultGatewayInterface: "eth0",
			GatewayMACs: map[string]string{"10.1.0.1": "bb:bb:bb:bb:bb:02"},
		},
	}
	view := loadTestView(t, st)
	suggestions, _ := BuildSuggestions(results, view)
	// 两个组的网段相同、网关硬件地址不同；已登记网络的网段相同，不能证
	// 明属于同一个局域网，两组都不按网段归入已登记网络。
	got := suggestionKeys(suggestions)
	if got["add:left:办公室局域网:10.1.0.10"] || got["add:right:办公室局域网:10.1.0.11"] {
		t.Fatalf("网关硬件地址不同的两组不应直接归入同一个已登记网络：%v", got)
	}
	// 设备都没有登记地点：两组分别建议新建「地点 1」与「地点 2」，
	// 局域网名字带上各自的地点。
	if !got["create:地点 1 的局域网:10.1.0.0/24:地点 1"] || !got["create:地点 2 的局域网:10.1.0.0/24:地点 2"] {
		t.Fatalf("没有地点的两组应分别建议地点 1 与地点 2：%v", got)
	}
	if !got["add:left:地点 1 的局域网:10.1.0.10"] || !got["add:right:地点 2 的局域网:10.1.0.11"] {
		t.Fatalf("两组机器应分别登记到新建局域网：%v", got)
	}
}

func TestBuildSuggestionsPublicAddressIsOtherNotLan(t *testing.T) {
	st := newNetDetectTestStore(t)
	device, _ := addDetectServer(t, st, "edge", "edge-a", models.ShellPOSIX)
	result := DetectResult{
		DeviceID: device.ID, DeviceName: "edge", Status: DetectIdentified,
		Addresses: []DetectedAddress{
			{InterfaceName: "eth0", Address: "203.0.113.5", PrefixLength: 24, Kind: AddressPublic, Primary: true},
		},
		DefaultGateway: "203.0.113.1", DefaultGatewayInterface: "eth0",
	}
	view := loadTestView(t, st)
	suggestions, other := BuildSuggestions([]DetectResult{result}, view)
	if len(suggestions) != 0 {
		t.Fatalf("公网地址不应生成局域网建议：%+v", suggestions)
	}
	if len(other) != 1 || other[0].DeviceName != "edge" || other[0].Address != "203.0.113.5" {
		t.Fatalf("公网地址应列为其他地址：%+v", other)
	}
	if other[0].Note != "公网地址，不属于局域网" {
		t.Fatalf("其他地址说明 = %q", other[0].Note)
	}
}

func TestBuildSuggestionsNoSiteCreatesDefaultSite(t *testing.T) {
	st := newNetDetectTestStore(t)
	nuc, _ := addDetectServer(t, st, "MINIPC", "minipc-a", models.ShellPOSIX)
	mini, _ := addDetectServer(t, st, "desk-mac", "desk-mac-a", models.ShellPOSIX)
	result := DetectResult{
		DeviceID: nuc.ID, DeviceName: "MINIPC", Status: DetectIdentified,
		Addresses:      []DetectedAddress{{InterfaceName: "eth0", Address: "192.168.60.235", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
		DefaultGateway: "192.168.60.1", DefaultGatewayInterface: "eth0",
		GatewayMACs: map[string]string{"192.168.60.1": "aa:bb:cc:dd:ee:01"},
	}
	peer := DetectResult{
		DeviceID: mini.ID, DeviceName: "desk-mac", Status: DetectIdentified,
		Addresses:      []DetectedAddress{{InterfaceName: "eth0", Address: "192.168.60.136", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
		DefaultGateway: "192.168.60.1", DefaultGatewayInterface: "eth0",
		GatewayMACs: map[string]string{"192.168.60.1": "aa:bb:cc:dd:ee:01"},
	}
	view := loadTestView(t, st)
	suggestions, other := BuildSuggestions([]DetectResult{result, peer}, view)
	if len(other) != 0 {
		t.Fatalf("不应有其他地址：%+v", other)
	}
	var create *models.NetworkSuggestion
	var nucAdd, miniAdd *models.NetworkSuggestion
	for index := range suggestions {
		if suggestions[index].Kind == models.SuggestionCreateNetwork {
			create = &suggestions[index]
		}
		if suggestions[index].Kind == models.SuggestionAddAddress && suggestions[index].DeviceName == "MINIPC" {
			nucAdd = &suggestions[index]
		}
		if suggestions[index].Kind == models.SuggestionAddAddress && suggestions[index].DeviceName == "desk-mac" {
			miniAdd = &suggestions[index]
		}
	}
	if create == nil || nucAdd == nil || miniAdd == nil {
		t.Fatalf("应给出新建网络与两条加地址建议：%+v", suggestions)
	}
	if create.NewNetwork.Name != "局域网" || create.NewNetwork.CreateSiteName != "默认地点" ||
		create.NewNetwork.SiteID != "" || create.NewNetwork.SiteName != "默认地点" {
		t.Fatalf("新建网络建议 = %+v，想要随建议新建「默认地点」", create.NewNetwork)
	}
	for _, add := range []*models.NetworkSuggestion{nucAdd, miniAdd} {
		if add.SiteID != "" || add.SiteName != "默认地点" {
			t.Fatalf("加地址建议应并入默认地点 = %+v", add)
		}
		if !strings.HasPrefix(add.Title, add.DeviceName+"：") {
			t.Fatalf("建议标题应以机器名开头 = %q", add.Title)
		}
	}
	if !strings.HasPrefix(create.Title, "「局域网」：") {
		t.Fatalf("新建建议标题应以局域网名开头 = %q", create.Title)
	}
	if strings.Contains(nucAdd.Reason, "网关硬件地址为 ") {
		t.Fatalf("理由不应出现空白网关硬件地址 = %q", nucAdd.Reason)
	}
	if !strings.Contains(nucAdd.Reason, "登录「MINIPC」看到它的网卡地址是 192.168.60.235") ||
		!strings.Contains(nucAdd.Reason, "和「desk-mac」等 2 台在同一个局域网") {
		t.Fatalf("加地址理由 = %q", nucAdd.Reason)
	}
}

func TestBuildSuggestionsMajoritySiteTiePicksFirstByName(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddSite("二号机房", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSite("一号机房", ""); err != nil {
		t.Fatal(err)
	}
	left, _ := addDetectServer(t, st, "left", "left-a", models.ShellPOSIX)
	site := "二号机房"
	if _, err := st.EditDevice("left", store.DeviceChanges{Site: &site}); err != nil {
		t.Fatal(err)
	}
	right, _ := addDetectServer(t, st, "right", "right-a", models.ShellPOSIX)
	site = "一号机房"
	if _, err := st.EditDevice("right", store.DeviceChanges{Site: &site}); err != nil {
		t.Fatal(err)
	}
	results := []DetectResult{
		{
			DeviceID: left.ID, DeviceName: "left", Status: DetectIdentified,
			Addresses:      []DetectedAddress{{InterfaceName: "eth0", Address: "10.9.0.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
			DefaultGateway: "10.9.0.1", DefaultGatewayInterface: "eth0",
			GatewayMACs: map[string]string{"10.9.0.1": "aa:aa:aa:aa:aa:01"},
		},
		{
			DeviceID: right.ID, DeviceName: "right", Status: DetectIdentified,
			Addresses:      []DetectedAddress{{InterfaceName: "eth0", Address: "10.9.0.11", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
			DefaultGateway: "10.9.0.1", DefaultGatewayInterface: "eth0",
			GatewayMACs: map[string]string{"10.9.0.1": "aa:aa:aa:aa:aa:01"},
		},
	}
	view := loadTestView(t, st)
	suggestions, _ := BuildSuggestions(results, view)
	found := false
	for _, suggestion := range suggestions {
		if suggestion.Kind != models.SuggestionCreateNetwork {
			continue
		}
		found = true
		if suggestion.NewNetwork.SiteName != "一号机房" {
			t.Fatalf("地点并列时应取名字排序第一个 = %+v", suggestion.NewNetwork)
		}
	}
	if !found {
		t.Fatalf("地点并列时仍应给出新建局域网建议：%+v", suggestions)
	}
}

func TestBuildSuggestionsPrefersPrimaryAddressInSameSubnet(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddSite("办公室", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{Name: "办公室局域网", Type: models.NetworkPhysical, SiteName: "办公室", NetworkRange: "10.2.0.0/24"}); err != nil {
		t.Fatal(err)
	}
	device, _ := addDetectServer(t, st, "mac-two-nics", "mac-two-nics-a", models.ShellPOSIX)
	result := DetectResult{
		DeviceID: device.ID, DeviceName: "mac-two-nics", Status: DetectIdentified,
		Addresses: []DetectedAddress{
			{InterfaceName: "en0", Address: "10.2.0.5", PrefixLength: 24, Kind: AddressPhysical, Primary: true},
			{InterfaceName: "en1", Address: "10.2.0.6", PrefixLength: 24, Kind: AddressPhysical},
		},
		DefaultGateway: "10.2.0.1", DefaultGatewayInterface: "en0",
		GatewayMACs: map[string]string{"10.2.0.1": "cc:cc:cc:cc:cc:03"},
	}
	view := loadTestView(t, st)
	suggestions, _ := BuildSuggestions([]DetectResult{result}, view)
	got := suggestionKeys(suggestions)
	if !got["add:mac-two-nics:办公室局域网:10.2.0.5"] {
		t.Errorf("同一网段应优先默认路由网卡上的地址：%v", got)
	}
	if got["add:mac-two-nics:办公室局域网:10.2.0.6"] {
		t.Errorf("同一网段的第二块网卡地址不应再登记：%v", got)
	}
}

func TestBuildSuggestionsUpdatesReallocatedAddress(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddSite("办公室", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{Name: "办公室局域网", Type: models.NetworkPhysical, SiteName: "办公室", NetworkRange: "10.3.0.0/24"}); err != nil {
		t.Fatal(err)
	}
	device, _ := addDetectServer(t, st, "moved", "moved-a", models.ShellPOSIX)
	if _, err := st.AddNetworkMembership("moved", "办公室局域网", "10.3.0.9"); err != nil {
		t.Fatal(err)
	}
	result := DetectResult{
		DeviceID: device.ID, DeviceName: "moved", Status: DetectIdentified,
		Addresses:      []DetectedAddress{{InterfaceName: "eth0", Address: "10.3.0.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
		DefaultGateway: "10.3.0.1", DefaultGatewayInterface: "eth0",
		GatewayMACs: map[string]string{"10.3.0.1": "dd:dd:dd:dd:dd:04"},
	}
	view := loadTestView(t, st)
	suggestions, _ := BuildSuggestions([]DetectResult{result}, view)
	got := suggestionKeys(suggestions)
	if !got["update:moved:办公室局域网:10.3.0.9:10.3.0.10"] {
		t.Errorf("重新分配的地址应生成改地址建议：%v", got)
	}
	for _, suggestion := range suggestions {
		if suggestion.Kind == models.SuggestionUpdateAddress && !strings.Contains(suggestion.Reason, "重新分配") {
			t.Errorf("改地址原因应说明重新分配：%s", suggestion.Reason)
		}
	}
}
