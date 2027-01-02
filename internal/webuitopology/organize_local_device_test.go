package webuitopology

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/dialdevice"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/netdetect"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

func rawDetectOutput(address, gateway, mac string) string {
	return strings.Join([]string{
		"SSHMGR-NET ip-addr begin",
		fmt.Sprintf("2: eth0    inet %s/24 scope global eth0", address),
		"SSHMGR-NET ip-addr end",
		"SSHMGR-NET ip-route begin",
		fmt.Sprintf("default via %s dev eth0", gateway),
		"SSHMGR-NET ip-route end",
		"SSHMGR-NET ip-neigh begin",
		fmt.Sprintf("%s dev eth0 lladdr %s REACHABLE", gateway, mac),
		"SSHMGR-NET ip-neigh end",
	}, "\n")
}

// TestOrganizeLocalDeviceEndToEnd 从全新数据出发，识别本机、应用建议、写本机
// 设备设定，最后确认 dialdevice 能解析出本机设备。
func TestOrganizeLocalDeviceEndToEnd(t *testing.T) {
	dir := t.TempDir()
	configRoot := t.TempDir()
	storePath := filepath.Join(dir, "store.db")
	t.Setenv("SSHMGR_STORE", storePath)
	t.Setenv("SSHMGR_CONFIG_ROOT", configRoot)
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	t.Setenv("APPDATA", configRoot)
	key, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storePath, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := roles.Save(roles.State{Role: roles.RoleStandalone, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := roles.ClearLocalDevice(); err != nil {
		t.Fatal(err)
	}
	remoteOutputs := map[string]string{
		"a-1": rawDetectOutput("192.168.1.11", "192.168.1.1", "aa:aa:aa:aa:aa:01"),
		"a-2": rawDetectOutput("192.168.1.12", "192.168.1.1", "aa:aa:aa:aa:aa:01"),
		"b-1": rawDetectOutput("10.0.0.11", "10.0.0.1", "bb:bb:bb:bb:bb:02"),
		"b-2": rawDetectOutput("10.0.0.12", "10.0.0.1", "bb:bb:bb:bb:bb:02"),
	}
	for _, name := range []string{"a-1", "a-2", "b-1", "b-2"} {
		device, err := st.AddDevice(name, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddServer(&models.Server{
			Name: name, Host: "192.0.2.10", Port: 22, User: "root",
			DeviceID: device.ID, ShellType: models.ShellPOSIX,
		}); err != nil {
			t.Fatal(err)
		}
	}
	localOutput := rawDetectOutput("192.168.1.50", "192.168.1.1", "aa:aa:aa:aa:aa:01")
	var captured *netdetect.OrganizeReport
	organizer := NewOrganizer(OrganizerDeps{
		OpenStore:  func() (*store.Store, func(), error) { return st, func() {}, nil },
		Context:    context.Background(),
		LocalLabel: "这台电脑",
		Run: func(ctx context.Context, opts netdetect.OrganizeOptions) (*netdetect.OrganizeReport, error) {
			opts.LocalDevice = func() (*models.Device, error) { return nil, nil }
			opts.LocalRun = func(context.Context) (string, error) { return localOutput, nil }
			opts.Hostname = func() string { return "fresh-mac.local" }
			opts.RemoteRun = func(_ context.Context, server *models.Server, _ models.ShellType, _ string) (string, error) {
				return remoteOutputs[server.Name], nil
			}
			opts.LinkLocalProbe = func(_ context.Context, address string, _ int, _ time.Duration) (time.Duration, error) {
				if strings.HasPrefix(address, "10.0.0.") {
					return 2 * time.Millisecond, nil
				}
				return 0, context.DeadlineExceeded
			}
			opts.LinkRemoteProbe = func(context.Context, *models.Server, models.ShellType, string) (string, error) {
				return "SSHMGR-PROBE 0 ok 1\n", nil
			}
			report, err := netdetect.Organize(ctx, opts)
			captured = report
			return report, err
		},
	})
	if err := organizer.StartTopologyOrganize(webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		round, _ := organizer.TopologyOrganizeRound()
		return round != nil && round.State == "done"
	})
	if captured == nil {
		t.Fatal("没有拿到整理报告")
	}
	ids := make([]string, 0, len(captured.Suggestions))
	foundCreateLocal := false
	foundLocalLink := false
	for _, suggestion := range captured.Suggestions {
		ids = append(ids, suggestion.ID)
		if suggestion.Kind == models.SuggestionCreateLocalDevice {
			foundCreateLocal = true
		}
		if suggestion.Kind == models.SuggestionAddLink &&
			strings.Contains(suggestion.Reason, "实测从「fresh-mac」连到") {
			foundLocalLink = true
		}
	}
	if !foundCreateLocal || !foundLocalLink {
		t.Fatalf("应从本机识别到设备并做本地互通实测：%+v", captured.Suggestions)
	}
	result, err := organizer.ApplyTopologyOrganizeSuggestions(
		webui.TopologySuggestionSelection{IDs: ids}, webui.TopologyWriteSource{})
	if err != nil {
		t.Fatalf("应用本机设备建议失败：%v", err)
	}
	if result.LocalDeviceError != "" {
		t.Fatalf("写本机设备关联失败：%s", result.LocalDeviceError)
	}
	localID, err := roles.ReadLocalDeviceID()
	if err != nil || localID == "" {
		t.Fatalf("没有写入本机设备设定：%q %v", localID, err)
	}
	current, err := dialdevice.Current(st, "")
	if err != nil {
		t.Fatal(err)
	}
	if !current.Known || current.Device == nil || current.Device.ID != localID ||
		current.Device.Name != "fresh-mac" {
		t.Fatalf("dialdevice 应解析出本机设备：%+v", current)
	}
	memberships, err := st.ListNetworkMemberships("fresh-mac")
	if err != nil {
		t.Fatal(err)
	}
	foundAddress := false
	for _, membership := range memberships {
		if membership.Address == "192.168.1.50" {
			foundAddress = true
		}
	}
	if !foundAddress {
		t.Fatalf("本机网卡地址没有登记：%+v", memberships)
	}
}
