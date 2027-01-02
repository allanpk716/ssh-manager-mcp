package netdetect

import (
	"testing"

	"ssh-manager-mcp/internal/models"
)

func assertUniqueSuggestionIDs(t *testing.T, suggestions []models.NetworkSuggestion) {
	t.Helper()
	seen := make(map[string]bool, len(suggestions))
	for _, suggestion := range suggestions {
		if suggestion.ID == "" {
			t.Fatalf("建议缺少标识符：%+v", suggestion)
		}
		if seen[suggestion.ID] {
			t.Fatalf("同一份建议列表里出现重复标识符 %q：%+v", suggestion.ID, suggestions)
		}
		seen[suggestion.ID] = true
	}
}

func TestBuildSuggestionsSameSoftwareVirtualNetworkReasonAndMembers(t *testing.T) {
	t.Run("两台机器", func(t *testing.T) {
		st := newNetDetectTestStore(t)
		gpu, _ := addDetectServer(t, st, "gpu-1", "gpu-1-a", models.ShellPOSIX)
		web, _ := addDetectServer(t, st, "web-1", "web-1-a", models.ShellPOSIX)
		results := []DetectResult{
			{
				DeviceID: gpu.ID, DeviceName: "gpu-1", Status: DetectIdentified,
				Addresses: []DetectedAddress{{InterfaceName: "tailscale0", Address: "100.64.0.10", PrefixLength: 16, Kind: AddressVirtual, SoftwareName: "Tailscale"}},
			},
			{
				DeviceID: web.ID, DeviceName: "web-1", Status: DetectIdentified,
				Addresses: []DetectedAddress{{InterfaceName: "tailscale0", Address: "100.64.0.11", PrefixLength: 16, Kind: AddressVirtual, SoftwareName: "Tailscale"}},
			},
		}
		suggestions, _ := BuildSuggestions(results, loadTestView(t, st))
		assertUniqueSuggestionIDs(t, suggestions)
		create := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
			return s.Kind == models.SuggestionCreateNetwork && s.NewNetwork != nil &&
				s.NewNetwork.Type == models.NetworkVirtual
		})
		if create == nil {
			t.Fatalf("缺少新建虚拟局域网建议：%+v", suggestions)
		}
		if create.ID != "create-network:virtual:Tailscale" ||
			create.NewNetwork.Name != "Tailscale" ||
			create.NewNetwork.NetworkRange != "100.64.0.0/10" {
			t.Fatalf("新建虚拟局域网建议 = %+v", create)
		}
		if create.Reason != "有 2 台机器装了 Tailscale（「gpu-1」「web-1」），这个虚拟局域网还没登记。" {
			t.Fatalf("新建理由 = %q", create.Reason)
		}
		var adds []models.NetworkSuggestion
		for _, suggestion := range suggestions {
			if suggestion.Kind == models.SuggestionAddAddress && suggestion.NetworkID == create.ID {
				adds = append(adds, suggestion)
			}
		}
		if len(adds) != 2 {
			t.Fatalf("两台机器都应登记到同一条新建网络，实际 %d 条：%+v", len(adds), adds)
		}
		got := map[string]string{}
		for _, add := range adds {
			got[add.DeviceName] = add.Address
			if add.NetworkName != "Tailscale" {
				t.Fatalf("登记目标网络 = %q，想要 Tailscale", add.NetworkName)
			}
		}
		if got["gpu-1"] != "100.64.0.10" || got["web-1"] != "100.64.0.11" {
			t.Fatalf("登记地址 = %+v", got)
		}
	})
	t.Run("一台机器", func(t *testing.T) {
		st := newNetDetectTestStore(t)
		gpu, _ := addDetectServer(t, st, "gpu-1", "gpu-1-a", models.ShellPOSIX)
		results := []DetectResult{{
			DeviceID: gpu.ID, DeviceName: "gpu-1", Status: DetectIdentified,
			Addresses: []DetectedAddress{{InterfaceName: "tailscale0", Address: "100.64.0.10", PrefixLength: 16, Kind: AddressVirtual, SoftwareName: "Tailscale"}},
		}}
		suggestions, _ := BuildSuggestions(results, loadTestView(t, st))
		assertUniqueSuggestionIDs(t, suggestions)
		create := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
			return s.Kind == models.SuggestionCreateNetwork && s.NewNetwork != nil &&
				s.NewNetwork.Type == models.NetworkVirtual
		})
		if create == nil {
			t.Fatalf("缺少新建虚拟局域网建议：%+v", suggestions)
		}
		if create.Reason != "「gpu-1」装了 Tailscale，这个虚拟局域网还没登记。" {
			t.Fatalf("只有一台机器时的新建理由 = %q", create.Reason)
		}
	})
}

func TestBuildSuggestionsVirtualNetworksWithDifferentSoftwareOnSameSubnet(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddNetwork(models.Network{
		Name: "NetBird", Type: models.NetworkVirtual, NetworkRange: "100.64.0.0/10",
	}); err != nil {
		t.Fatal(err)
	}
	member, _ := addDetectServer(t, st, "netbird-member", "netbird-member-a", models.ShellPOSIX)
	if _, err := st.AddNetworkMembership("netbird-member", "NetBird", "100.90.0.1"); err != nil {
		t.Fatal(err)
	}
	tailscale, _ := addDetectServer(t, st, "tailscale-1", "tailscale-1-a", models.ShellPOSIX)
	netbird, _ := addDetectServer(t, st, "netbird-1", "netbird-1-a", models.ShellPOSIX)
	results := []DetectResult{
		{
			DeviceID: member.ID, DeviceName: "netbird-member", Status: DetectIdentified,
			Addresses: []DetectedAddress{{InterfaceName: "wt0", Address: "100.90.0.1", PrefixLength: 16, Kind: AddressVirtual, SoftwareName: "NetBird"}},
		},
		{
			DeviceID: tailscale.ID, DeviceName: "tailscale-1", Status: DetectIdentified,
			Addresses: []DetectedAddress{{InterfaceName: "tailscale0", Address: "100.64.0.10", PrefixLength: 16, Kind: AddressVirtual, SoftwareName: "Tailscale"}},
		},
		{
			DeviceID: netbird.ID, DeviceName: "netbird-1", Status: DetectIdentified,
			Addresses: []DetectedAddress{{InterfaceName: "wt0", Address: "100.64.0.20", PrefixLength: 16, Kind: AddressVirtual, SoftwareName: "NetBird"}},
		},
	}
	suggestions, _ := BuildSuggestions(results, loadTestView(t, st))
	assertUniqueSuggestionIDs(t, suggestions)
	for _, suggestion := range suggestions {
		if suggestion.Kind == models.SuggestionAddAddress &&
			suggestion.DeviceName == "tailscale-1" && suggestion.NetworkName == "NetBird" {
			t.Fatalf("Tailscale 地址不应登记到 NetBird：%+v", suggestion)
		}
	}
	create := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
		return s.Kind == models.SuggestionCreateNetwork && s.ID == "create-network:virtual:Tailscale"
	})
	if create == nil {
		t.Fatalf("已登记的 NetBird 与 Tailscale 同网段时仍应建议新建 Tailscale：%+v", suggestions)
	}
	if create.Reason != "「tailscale-1」装了 Tailscale，这个虚拟局域网还没登记。" {
		t.Fatalf("新建 Tailscale 理由 = %q", create.Reason)
	}
	if add := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
		return s.Kind == models.SuggestionAddAddress && s.DeviceName == "tailscale-1"
	}); add == nil || add.NetworkID != create.ID {
		t.Fatalf("Tailscale 地址应登记到新建的 Tailscale：%+v", suggestions)
	}
	if add := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
		return s.Kind == models.SuggestionAddAddress && s.DeviceName == "netbird-1"
	}); add == nil || add.NetworkName != "NetBird" {
		t.Fatalf("NetBird 地址应登记到已登记的 NetBird：%+v", suggestions)
	}
}

func TestBuildSuggestionsVirtualNetworkMatchesRegisteredNameCaseInsensitive(t *testing.T) {
	st := newNetDetectTestStore(t)
	for _, network := range []models.Network{
		{Name: "NetBird", Type: models.NetworkVirtual, NetworkRange: "100.64.0.0/10"},
		{Name: "办公室 TAILSCALE", Type: models.NetworkVirtual, NetworkRange: "100.64.0.0/10"},
	} {
		if _, err := st.AddNetwork(network); err != nil {
			t.Fatal(err)
		}
	}
	tailscale, _ := addDetectServer(t, st, "tailscale-1", "tailscale-1-a", models.ShellPOSIX)
	netbird, _ := addDetectServer(t, st, "netbird-1", "netbird-1-a", models.ShellPOSIX)
	results := []DetectResult{
		{
			DeviceID: tailscale.ID, DeviceName: "tailscale-1", Status: DetectIdentified,
			Addresses: []DetectedAddress{{InterfaceName: "tailscale0", Address: "100.64.0.10", PrefixLength: 16, Kind: AddressVirtual, SoftwareName: "Tailscale"}},
		},
		{
			DeviceID: netbird.ID, DeviceName: "netbird-1", Status: DetectIdentified,
			Addresses: []DetectedAddress{{InterfaceName: "wt0", Address: "100.64.0.20", PrefixLength: 16, Kind: AddressVirtual, SoftwareName: "NetBird"}},
		},
	}
	suggestions, _ := BuildSuggestions(results, loadTestView(t, st))
	assertUniqueSuggestionIDs(t, suggestions)
	for _, suggestion := range suggestions {
		if suggestion.Kind == models.SuggestionCreateNetwork {
			t.Fatalf("已登记同名网络时不应再建议新建：%+v", suggestion)
		}
	}
	for deviceName, wantNetwork := range map[string]string{
		"tailscale-1": "办公室 TAILSCALE",
		"netbird-1":   "NetBird",
	} {
		add := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
			return s.Kind == models.SuggestionAddAddress && s.DeviceName == deviceName
		})
		if add == nil || add.NetworkName != wantNetwork {
			t.Fatalf("%s 应登记到「%s」：%+v", deviceName, wantNetwork, suggestions)
		}
	}
}

func TestBuildSuggestionsVirtualNetworkMatchesRecognizedMemberSoftware(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddNetwork(models.Network{
		Name: "公司虚拟网", Type: models.NetworkVirtual, NetworkRange: "100.64.0.0/10",
	}); err != nil {
		t.Fatal(err)
	}
	member, _ := addDetectServer(t, st, "member-1", "member-1-a", models.ShellPOSIX)
	newcomer, _ := addDetectServer(t, st, "newcomer-1", "newcomer-1-a", models.ShellPOSIX)
	if _, err := st.AddNetworkMembership("member-1", "公司虚拟网", "100.64.0.10"); err != nil {
		t.Fatal(err)
	}
	results := []DetectResult{
		{
			DeviceID: member.ID, DeviceName: "member-1", Status: DetectIdentified,
			Addresses: []DetectedAddress{{InterfaceName: "tailscale0", Address: "100.64.0.10", PrefixLength: 16, Kind: AddressVirtual, SoftwareName: "Tailscale"}},
		},
		{
			DeviceID: newcomer.ID, DeviceName: "newcomer-1", Status: DetectIdentified,
			Addresses: []DetectedAddress{{InterfaceName: "tailscale0", Address: "100.64.0.11", PrefixLength: 16, Kind: AddressVirtual, SoftwareName: "Tailscale"}},
		},
	}
	suggestions, _ := BuildSuggestions(results, loadTestView(t, st))
	assertUniqueSuggestionIDs(t, suggestions)
	for _, suggestion := range suggestions {
		if suggestion.Kind == models.SuggestionCreateNetwork {
			t.Fatalf("已有成员被识别为 Tailscale 时不应新建网络：%+v", suggestion)
		}
	}
	add := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
		return s.Kind == models.SuggestionAddAddress && s.DeviceName == "newcomer-1"
	})
	if add == nil || add.NetworkName != "公司虚拟网" || add.Address != "100.64.0.11" {
		t.Fatalf("应按已有成员识别出的软件登记到公司虚拟网：%+v", suggestions)
	}
}

func TestBuildSuggestionsVirtualNetworkFallsBackToSubnetForGenericName(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddNetwork(models.Network{
		Name: "公司虚拟网", Type: models.NetworkVirtual, NetworkRange: "100.64.0.0/10",
	}); err != nil {
		t.Fatal(err)
	}
	device, _ := addDetectServer(t, st, "tailscale-1", "tailscale-1-a", models.ShellPOSIX)
	results := []DetectResult{{
		DeviceID: device.ID, DeviceName: "tailscale-1", Status: DetectIdentified,
		Addresses: []DetectedAddress{{InterfaceName: "tailscale0", Address: "100.64.0.10", PrefixLength: 16, Kind: AddressVirtual, SoftwareName: "Tailscale"}},
	}}
	suggestions, _ := BuildSuggestions(results, loadTestView(t, st))
	assertUniqueSuggestionIDs(t, suggestions)
	for _, suggestion := range suggestions {
		if suggestion.Kind == models.SuggestionCreateNetwork {
			t.Fatalf("名字不含软件名的已登记网络应按网段匹配，不应新建：%+v", suggestion)
		}
	}
	add := findSuggestion(suggestions, func(s models.NetworkSuggestion) bool {
		return s.Kind == models.SuggestionAddAddress && s.DeviceName == "tailscale-1"
	})
	if add == nil || add.NetworkName != "公司虚拟网" {
		t.Fatalf("应按网段登记到公司虚拟网：%+v", suggestions)
	}
}

func TestDropDuplicateSuggestionIDsKeepsFirstForEveryKind(t *testing.T) {
	kinds := []models.NetworkSuggestionKind{
		models.SuggestionAddAddress,
		models.SuggestionCreateNetwork,
		models.SuggestionMoveAddress,
		models.SuggestionUpdateAddress,
		models.SuggestionRemoveAddress,
		models.SuggestionFillSite,
		models.SuggestionAddLink,
		models.SuggestionCreateLocalDevice,
		models.SuggestionLinkLocalDevice,
	}
	for _, kind := range kinds {
		id := "duplicate-" + string(kind)
		got := dropDuplicateSuggestionIDs([]models.NetworkSuggestion{
			{ID: id, Kind: kind, Title: "first"},
			{ID: "other-" + string(kind), Kind: kind, Title: "other"},
			{ID: id, Kind: kind, Title: "second"},
		})
		if len(got) != 2 || got[0].Title != "first" || got[1].Title != "other" {
			t.Fatalf("种类 %s 去重结果 = %+v", kind, got)
		}
	}
}
