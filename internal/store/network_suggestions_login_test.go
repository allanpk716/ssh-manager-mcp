package store

import (
	"errors"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
)

func seedLoginSafetyStore(t *testing.T, serverHosts ...string) (*Store, *models.Device, string, []*models.Server) {
	t.Helper()
	st := newTestStore(t)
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
	if len(serverHosts) == 0 {
		serverHosts = []string{""}
	}
	var servers []*models.Server
	for index, host := range serverHosts {
		server := &models.Server{
			Name: "甲-" + string(rune('a'+index)), Host: host, Port: 30000 + index,
			User: "root", DeviceID: device.ID, ShellType: models.ShellPOSIX,
		}
		id, err := st.AddServer(server)
		if err != nil {
			t.Fatal(err)
		}
		server.ID = id
		servers = append(servers, server)
	}
	return st, device, firstNetworkID(t, st, "机房"), servers
}

func removeLoginAddressSuggestion(device *models.Device, networkID string, serverID string) models.NetworkSuggestion {
	return models.NetworkSuggestion{
		ID: "remove-甲", Kind: models.SuggestionRemoveAddress,
		Title: "甲：去掉「机房」里的地址 172.24.200.47", DefaultChecked: true,
		DeviceID: device.ID, DeviceName: device.Name,
		OldAddress: "172.24.200.47", OldNetworkID: networkID, OldNetworkName: "机房",
		LoginAddressToKeep: "172.24.200.47", LoginServerID: serverID,
	}
}

// TestApplyNetworkSuggestionsRejectsEmptyLoginAddressWithNoMembership 存储层
// 兜底：建议没有携带要保留的登录地址，应用后条目登录地址为空且设备没有
// 任何网络成员时整批拒绝，原登记不动。
func TestApplyNetworkSuggestionsRejectsEmptyLoginAddressWithNoMembership(t *testing.T) {
	st, device, networkID, servers := seedLoginSafetyStore(t)
	suggestion := removeLoginAddressSuggestion(device, networkID, servers[0].ID)
	suggestion.LoginAddressToKeep = ""
	suggestion.LoginServerID = ""
	_, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{suggestion}, Source: CLISource(),
	})
	if err == nil {
		t.Fatal("会让登录地址为空的条目失去所有地址时，应整批拒绝")
	}
	var safety *NetworkSuggestionLoginSafetyError
	if !errors.As(err, &safety) {
		t.Fatalf("错误类型 = %T，想要 *NetworkSuggestionLoginSafetyError：%v", err, err)
	}
	for _, want := range []string{"甲", "没有任何可用地址", "整批取消"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误说明 %q 缺少 %q", err.Error(), want)
		}
	}
	failure := ExplainNetworkSuggestionApplyError(err)
	if failure.Internal || !strings.Contains(failure.Reason, "没有任何可用地址") ||
		!strings.Contains(failure.Action, "登录地址") {
		t.Fatalf("给使用者的说明 = %+v", failure)
	}
	memberships, err := st.ListNetworkMemberships("甲")
	if err != nil {
		t.Fatal(err)
	}
	if len(memberships) != 1 || memberships[0].Address != "172.24.200.47" {
		t.Fatalf("拒绝后应整批回滚：%+v", memberships)
	}
	loaded, err := st.GetServer(servers[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Host != "" {
		t.Fatalf("拒绝后登录地址不应被改：%q", loaded.Host)
	}
}

// TestApplyNetworkSuggestionsRecordsLoginAddressForEmptyEntries 建议携带
// 登录地址时，在同一事务里把它写进所有登录地址为空的服务器条目；保留
// 主机密钥锚，并产生审计与快照修订号变化。
func TestApplyNetworkSuggestionsRecordsLoginAddressForEmptyEntries(t *testing.T) {
	st, device, networkID, servers := seedLoginSafetyStore(t, "", "")
	if err := st.SaveEntryPin(servers[0], []byte("test-host-key")); err != nil {
		t.Fatal(err)
	}
	revisionBefore, err := st.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}
	suggestion := removeLoginAddressSuggestion(device, networkID, servers[0].ID)
	result, err := st.ApplyNetworkSuggestions(NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{suggestion}, Source: CLISource(),
	})
	if err != nil {
		t.Fatalf("应用建议失败：%v", err)
	}
	if len(result.LoginAddressAssignments) != 1 ||
		result.LoginAddressAssignments[0].Message() != "「甲」的登录地址已记为 172.24.200.47" {
		t.Fatalf("应用结果里的登录地址改动 = %+v", result.LoginAddressAssignments)
	}
	for _, server := range servers {
		loaded, err := st.GetServer(server.ID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Host != "172.24.200.47" {
			t.Fatalf("条目 %s 的登录地址 = %q", loaded.Name, loaded.Host)
		}
		if loaded.Port != server.Port {
			t.Fatalf("条目 %s 的端口 = %d，想要 %d", loaded.Name, loaded.Port, server.Port)
		}
	}
	revisionAfter, err := st.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}
	if revisionAfter <= revisionBefore {
		t.Fatalf("快照修订号应推进：%d -> %d", revisionBefore, revisionAfter)
	}
	loaded, err := st.GetServer(servers[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if pin, err := st.GetEntryPin(loaded); err != nil || pin == nil ||
		!pin.Matches([]byte("test-host-key")) {
		t.Fatalf("主机密钥锚应保留：pin=%+v err=%v", pin, err)
	}
	rows, err := st.AuditRows(20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows {
		if row.Action == "server.edit" && row.Source == AuditSourceCLI &&
			strings.Contains(row.Command, `"changed":["host"]`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("应写入修改服务器登录地址的审计：%+v", rows)
	}
}
