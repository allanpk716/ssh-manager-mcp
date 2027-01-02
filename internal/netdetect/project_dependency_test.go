package netdetect

import (
	"context"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
)

func TestDefaultCheckedSuggestionsDoNotDependOnUncheckedSuggestions(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddSite("已登记地点", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "已登记局域网", Type: models.NetworkPhysical,
		SiteName: "已登记地点", NetworkRange: "10.30.0.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"target-a", "target-b"} {
		addDetectServer(t, st, name, name+"-a", models.ShellPOSIX)
	}
	if _, err := st.AddNetworkMembership("target-a", "已登记局域网", "10.30.0.2"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership("target-b", "已登记局域网", "10.30.0.3"); err != nil {
		t.Fatal(err)
	}
	_, server := addDetectServer(t, st, "single", "single-a", models.ShellPOSIX)
	result := DetectResult{
		DeviceID: server.DeviceID, DeviceName: "single", Status: DetectIdentified,
		Addresses: []DetectedAddress{{
			InterfaceName: "eth0", Address: "10.40.0.2",
			PrefixLength: 24, Kind: AddressPhysical, Primary: true,
		}},
		DefaultGateway: "10.40.0.1", DefaultGatewayInterface: "eth0",
		GatewayMACs: map[string]string{"10.40.0.1": "12:34:56:78:9a:bc"},
	}
	view := loadTestView(t, st)
	suggestions, _ := BuildSuggestions([]DetectResult{result}, view)
	projected := ProjectRegistration(view, suggestions)
	plans := PlanLinkChecks(projected, []DetectResult{result})
	linkSuggestions, _, err := RunLinkChecks(context.Background(), plans, projected, LinkRunOptions{
		RemoteProbe: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			return "SSHMGR-PROBE 0 ok 1\n", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	suggestions = append(suggestions, linkSuggestions...)
	foundSingleNetworkLink := false
	for _, suggestion := range suggestions {
		if suggestion.Kind != models.SuggestionAddLink || suggestion.FromNetworkName != "局域网" {
			continue
		}
		foundSingleNetworkLink = true
		if suggestion.DefaultChecked {
			t.Fatalf("只有一台机器的新局域网作为起点时，互通建议不应默认勾选：%+v", suggestion)
		}
		if !strings.Contains(suggestion.Reason, "这个局域网目前只有这一台，登记了暂时用不上") {
			t.Fatalf("只有一台机器的新局域网互通理由应说明暂时用不上：%s", suggestion.Reason)
		}
	}
	if !foundSingleNetworkLink {
		t.Fatalf("没有找到以只有一台机器的新局域网为起点的互通建议：%+v", suggestions)
	}
	assertDefaultCheckedSuggestionsIndependent(t, view, suggestions)
}

func assertDefaultCheckedSuggestionsIndependent(
	t *testing.T, view RegistrationView, suggestions []models.NetworkSuggestion,
) {
	t.Helper()
	checked := make([]models.NetworkSuggestion, 0, len(suggestions))
	for _, suggestion := range suggestions {
		if suggestion.DefaultChecked {
			checked = append(checked, suggestion)
		}
	}
	projected := ProjectRegistration(view, checked)
	index := newViewIndex(projected)
	for _, suggestion := range checked {
		switch suggestion.Kind {
		case models.SuggestionAddAddress, models.SuggestionMoveAddress, models.SuggestionUpdateAddress:
			if index.networkForID(suggestion.NetworkID) == nil {
				t.Errorf("默认勾选建议 %s 依赖没有勾选的新建网络", suggestion.ID)
			}
			if suggestion.SiteID != "" && index.sitesByID[suggestion.SiteID] == nil {
				t.Errorf("默认勾选建议 %s 依赖没有勾选的新建地点", suggestion.ID)
			}
			if suggestion.SiteID == "" && strings.TrimSpace(suggestion.SiteName) != "" && index.sitesByName[suggestion.SiteName] == nil {
				t.Errorf("默认勾选建议 %s 依赖没有勾选的新建地点 %s", suggestion.ID, suggestion.SiteName)
			}
		case models.SuggestionFillSite:
			if index.sitesByID[suggestion.SiteID] == nil {
				t.Errorf("默认勾选建议 %s 依赖没有勾选的新建地点", suggestion.ID)
			}
		case models.SuggestionAddLink:
			if index.networkForID(suggestion.FromNetworkID) == nil || index.networkForID(suggestion.ToNetworkID) == nil {
				t.Errorf("默认勾选互通建议 %s 依赖没有勾选的新建网络", suggestion.ID)
			}
		}
	}
}
