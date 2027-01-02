package netdetect

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/sshbroker"
	"ssh-manager-mcp/internal/store"
)

const (
	testJiaLoginAddress = "172.24.200.47"
	testJiaLocalAddress = "10.66.66.11"
)

// jiaYiSeed 是「甲」靠宿主机「乙」的网卡地址经端口转发登录的登记。
type jiaYiSeed struct {
	store       *store.Store
	deviceA     *models.Device
	deviceB     *models.Device
	serverA     *models.Server
	serverB     *models.Server
	roomNetwork string
}

// seedJiaYiScenario 建一个地点与两个物理局域网：甲在机房登记了乙的网卡
// 地址 172.24.200.47，同时在另一个局域网登记了自己的 10.66.66.11；甲的
// 服务器条目登录地址为空，端口 30000。乙的网卡地址就是 172.24.200.47。
func seedJiaYiScenario(t *testing.T, extraServers ...*models.Server) *jiaYiSeed {
	t.Helper()
	st := newNetDetectTestStore(t)
	for _, name := range []string{"机房", "旁路"} {
		if _, err := st.AddSite(name, ""); err != nil {
			t.Fatalf("登记地点 %s 失败：%v", name, err)
		}
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "机房", Type: models.NetworkPhysical, SiteName: "机房", NetworkRange: "172.24.200.0/24",
	}); err != nil {
		t.Fatalf("登记机房局域网失败：%v", err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "旁路", Type: models.NetworkPhysical, SiteName: "旁路", NetworkRange: "10.66.66.0/24",
	}); err != nil {
		t.Fatalf("登记旁路局域网失败：%v", err)
	}
	deviceA, err := st.AddDeviceAtSite("甲", "", "", "机房")
	if err != nil {
		t.Fatalf("登记设备甲失败：%v", err)
	}
	if _, err := st.AddNetworkMembership("甲", "机房", testJiaLoginAddress); err != nil {
		t.Fatalf("登记甲的机房地址失败：%v", err)
	}
	if _, err := st.AddNetworkMembership("甲", "旁路", testJiaLocalAddress); err != nil {
		t.Fatalf("登记甲的旁路地址失败：%v", err)
	}
	serverA := &models.Server{
		Name: "甲", Host: "", Port: 30000, User: "root",
		DeviceID: deviceA.ID, ShellType: models.ShellPOSIX,
	}
	serverAID, err := st.AddServer(serverA)
	if err != nil {
		t.Fatalf("登记甲的服务器条目失败：%v", err)
	}
	serverA.ID = serverAID
	for _, extra := range extraServers {
		extra.DeviceID = deviceA.ID
		if extra.Port == 0 {
			extra.Port = 22
		}
		if extra.User == "" {
			extra.User = "root"
		}
		if extra.ShellType == "" {
			extra.ShellType = models.ShellPOSIX
		}
		id, err := st.AddServer(extra)
		if err != nil {
			t.Fatalf("登记甲的附加服务器条目失败：%v", err)
		}
		extra.ID = id
	}
	deviceB, err := st.AddDeviceAtSite("乙", "", "", "机房")
	if err != nil {
		t.Fatalf("登记设备乙失败：%v", err)
	}
	serverB := &models.Server{
		Name: "乙", Host: testJiaLoginAddress, Port: 22, User: "root",
		DeviceID: deviceB.ID, ShellType: models.ShellPOSIX,
	}
	serverBID, err := st.AddServer(serverB)
	if err != nil {
		t.Fatalf("登记乙的服务器条目失败：%v", err)
	}
	serverB.ID = serverBID
	networks, err := st.ListNetworks(store.NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	roomNetwork := ""
	for _, network := range networks {
		if network.Name == "机房" {
			roomNetwork = network.ID
		}
	}
	return &jiaYiSeed{
		store: st, deviceA: deviceA, deviceB: deviceB,
		serverA: serverA, serverB: serverB, roomNetwork: roomNetwork,
	}
}

func jiaLinuxOutput() string {
	return wrapSections(
		[2]string{sectionIPAddr, "2: eth0    inet " + testJiaLocalAddress + "/24 brd 10.66.66.255 scope global eth0\\ ..."},
		[2]string{sectionIPRoute, "default via 10.66.66.1 dev eth0 proto static "},
		[2]string{sectionIPNeigh, "10.66.66.1 dev eth0 lladdr aa:bb:cc:dd:ee:01 REACHABLE "},
	)
}

func yiLinuxOutput() string {
	return wrapSections(
		[2]string{sectionIPAddr, "2: eno1    inet " + testJiaLoginAddress + "/24 brd 172.24.200.255 scope global eno1\\ ..."},
		[2]string{sectionIPRoute, "default via 172.24.200.1 dev eno1 proto static "},
		[2]string{sectionIPNeigh, "172.24.200.1 dev eno1 lladdr 02:00:5e:3b:49:76 REACHABLE "},
	)
}

// jiaYiRemoteRun 返回甲、乙的固定识别输出与这次登录实际用的地址。
func jiaYiRemoteRun(outputs, loginAddresses map[string]string) RemoteRunWithResultFunc {
	return func(
		_ context.Context, server *models.Server, _ models.ShellType, _ string,
	) (RemoteRunOutput, error) {
		output, ok := outputs[server.Name]
		if !ok {
			return RemoteRunOutput{}, errors.New("连接失败：没有已保存的登录信息")
		}
		return RemoteRunOutput{Output: output, LoginAddress: loginAddresses[server.Name]}, nil
	}
}

func jiaYiOutputs(extraServerNames ...string) (map[string]string, map[string]string) {
	outputs := map[string]string{"甲": jiaLinuxOutput(), "乙": yiLinuxOutput()}
	logins := map[string]string{"甲": testJiaLoginAddress, "乙": testJiaLoginAddress}
	for _, name := range extraServerNames {
		outputs[name] = jiaLinuxOutput()
		logins[name] = testJiaLoginAddress
	}
	return outputs, logins
}

func organizeJiaYi(t *testing.T, st *store.Store, outputs, logins map[string]string) *OrganizeReport {
	t.Helper()
	report, err := Organize(t.Context(), OrganizeOptions{
		View:                loadTestView(t, st),
		Store:               st,
		RemoteRunWithResult: jiaYiRemoteRun(outputs, logins),
		LocalRun:            noLocalDetectOutput,
		LocalDevice:         func() (*models.Device, error) { return nil, nil },
		LinkRemoteProbe: func(
			context.Context, *models.Server, models.ShellType, string,
		) (string, error) {
			return "", errors.New("互通检查没有可登录的起点服务器")
		},
	})
	if err != nil {
		t.Fatalf("Organize 出错：%v", err)
	}
	return report
}

func defaultSuggestionsForTest(suggestions []models.NetworkSuggestion) []models.NetworkSuggestion {
	out := make([]models.NetworkSuggestion, 0, len(suggestions))
	for _, suggestion := range suggestions {
		if suggestion.DefaultChecked {
			out = append(out, suggestion)
		}
	}
	return out
}

func findJiaRemoveSuggestion(
	t *testing.T, suggestions []models.NetworkSuggestion,
) *models.NetworkSuggestion {
	t.Helper()
	for index := range suggestions {
		suggestion := &suggestions[index]
		if suggestion.Kind == models.SuggestionRemoveAddress &&
			suggestion.DeviceName == "甲" &&
			suggestion.OldAddress == testJiaLoginAddress {
			return suggestion
		}
	}
	t.Fatalf("没有找到甲去掉 %s 的建议：%+v", testJiaLoginAddress, suggestions)
	return nil
}

func jiaServerCandidatePlan(
	t *testing.T, st *store.Store, serverID string,
) ([]sshbroker.DialAddress, *models.Server) {
	t.Helper()
	server, err := st.GetServer(serverID)
	if err != nil {
		t.Fatalf("读取服务器条目失败：%v", err)
	}
	memberships, err := st.ListNetworkMemberships("甲")
	if err != nil {
		t.Fatalf("读取甲的成员失败：%v", err)
	}
	networks, err := st.ListNetworks(store.NetworkFilter{})
	if err != nil {
		t.Fatalf("读取网络失败：%v", err)
	}
	var dialerMemberships []*models.NetworkMembership
	for _, network := range networks {
		if network.Name == "机房" {
			dialerMemberships = []*models.NetworkMembership{{
				DeviceID: "test-dialer", NetworkID: network.ID, NetworkName: network.Name,
				NetworkType: models.NetworkPhysical, Address: "172.24.200.99",
			}}
			break
		}
	}
	planned, err := sshbroker.PlanServerDialCandidates(sshbroker.ServerDialPlanInput{
		Server: server, HostKeys: st,
		Topology: sshbroker.DialTopology{
			TargetMemberships: memberships, DialerMemberships: dialerMemberships, DialerKnown: true,
		},
		Now: time.Now(),
	})
	if err != nil {
		t.Fatalf("规划候选地址失败：%v", err)
	}
	return planned.Plan.Candidates, server
}

func candidateHasAddress(candidates []sshbroker.DialAddress, address string) bool {
	for _, candidate := range candidates {
		if candidate.Address == address {
			return true
		}
	}
	return false
}

// TestOrganizeJiaYiLoginAddressKeptEndToEnd 重现甲、乙场景：识别、应用默认
// 建议后，甲条目的登录地址被记为 172.24.200.47，端口不变，候选地址仍包
// 含这个地址；主机密钥锚保留、审计与快照修订号推进，应用结果列出改动。
func TestOrganizeJiaYiLoginAddressKeptEndToEnd(t *testing.T) {
	seed := seedJiaYiScenario(t)
	outputs, logins := jiaYiOutputs()
	report := organizeJiaYi(t, seed.store, outputs, logins)

	remove := findJiaRemoveSuggestion(t, report.Suggestions)
	if remove.Title != "甲：去掉「机房」里的地址 172.24.200.47" {
		t.Fatalf("建议标题 = %q", remove.Title)
	}
	wantReason := "这是「乙」的网卡地址；「甲」是经「乙」的端口转发登录的。登录地址会保留，不影响登录。"
	if remove.Reason != wantReason {
		t.Fatalf("理由 = %q，想要 %q", remove.Reason, wantReason)
	}
	if !remove.DefaultChecked {
		t.Fatal("登录地址为空的条目应保留默认勾选")
	}
	if remove.LoginAddressToKeep != testJiaLoginAddress || remove.LoginServerID != seed.serverA.ID {
		t.Fatalf("建议携带的登录地址信息 = %q/%q", remove.LoginAddressToKeep, remove.LoginServerID)
	}

	if err := seed.store.SaveEntryPin(seed.serverA, []byte("test-host-key")); err != nil {
		t.Fatalf("保存主机密钥锚失败：%v", err)
	}
	revisionBefore, err := seed.store.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}
	selected := defaultSuggestionsForTest(report.Suggestions)
	applied, err := seed.store.ApplyNetworkSuggestions(store.NetworkSuggestionApplyRequest{
		Suggestions: selected, Source: store.CLISource(),
	})
	if err != nil {
		t.Fatalf("应用默认建议失败：%v", err)
	}
	if len(applied.LoginAddressAssignments) != 1 ||
		applied.LoginAddressAssignments[0].Message() != "「甲」的登录地址已记为 172.24.200.47" {
		t.Fatalf("应用结果里的登录地址改动 = %+v", applied.LoginAddressAssignments)
	}
	revisionAfter, err := seed.store.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}
	if revisionAfter <= revisionBefore {
		t.Fatalf("快照修订号应推进：%d -> %d", revisionBefore, revisionAfter)
	}

	candidates, server := jiaServerCandidatePlan(t, seed.store, seed.serverA.ID)
	if server.Host != testJiaLoginAddress {
		t.Fatalf("甲的登录地址 = %q，想要 %q", server.Host, testJiaLoginAddress)
	}
	if server.Port != 30000 {
		t.Fatalf("甲的端口 = %d，想要 30000", server.Port)
	}
	if server.Revision <= seed.serverA.Revision {
		t.Fatalf("服务器条目修订号应增加：%d -> %d", seed.serverA.Revision, server.Revision)
	}
	if !candidateHasAddress(candidates, testJiaLoginAddress) {
		t.Fatalf("甲的候选地址缺少登录地址 %s：%+v", testJiaLoginAddress, candidates)
	}
	if pin, err := seed.store.GetEntryPin(server); err != nil || pin == nil ||
		!pin.Matches([]byte("test-host-key")) {
		t.Fatalf("主机密钥锚应保留：pin=%+v err=%v", pin, err)
	}
	rows, err := seed.store.AuditRows(20)
	if err != nil {
		t.Fatal(err)
	}
	foundAudit := false
	for _, row := range rows {
		if row.Action == "server.edit" && row.Source == store.AuditSourceCLI &&
			strings.Contains(row.Command, `"changed":["host"]`) {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatalf("应写入修改服务器登录地址的审计：%+v", rows)
	}
}

// TestOrganizeJiaYiAnySubsetKeepsLoginAddress 对全部默认建议子集断言：无论
// 勾选哪些组合（包括因地址占用整体回滚的组合），应用后甲的候选地址都仍
// 包含这次成功登录用的 172.24.200.47，端口保持 30000。
func TestOrganizeJiaYiAnySubsetKeepsLoginAddress(t *testing.T) {
	probeSeed := seedJiaYiScenario(t)
	probeOutputs, probeLogins := jiaYiOutputs()
	probeReport := organizeJiaYi(t, probeSeed.store, probeOutputs, probeLogins)
	suggestionCount := len(probeReport.Suggestions)
	if suggestionCount < 2 {
		t.Fatalf("场景应至少有两条建议：%+v", probeReport.Suggestions)
	}
	for mask := 0; mask < (1 << suggestionCount); mask++ {
		seed := seedJiaYiScenario(t)
		outputs, logins := jiaYiOutputs()
		report := organizeJiaYi(t, seed.store, outputs, logins)
		selected := make([]models.NetworkSuggestion, 0, suggestionCount)
		for index := range report.Suggestions {
			if mask&(1<<index) != 0 {
				selected = append(selected, report.Suggestions[index])
			}
		}
		if len(selected) > 0 {
			if _, err := seed.store.ApplyNetworkSuggestions(store.NetworkSuggestionApplyRequest{
				Suggestions: selected, Source: store.CLISource(),
			}); err != nil {
				// 地址被占用等失败必须整批回滚，不能留下半成品。
				memberships, listErr := seed.store.ListNetworkMemberships("甲")
				if listErr != nil {
					t.Fatal(listErr)
				}
				found := false
				for _, membership := range memberships {
					if membership.Address == testJiaLoginAddress {
						found = true
					}
				}
				if !found {
					t.Fatalf("子集 %d 应用失败后应按原样回滚，成员 = %+v", mask, memberships)
				}
			}
		}
		candidates, server := jiaServerCandidatePlan(t, seed.store, seed.serverA.ID)
		if !candidateHasAddress(candidates, testJiaLoginAddress) {
			t.Fatalf("子集 %d 应用后甲的候选地址缺少登录地址 %s：%+v（建议=%v）",
				mask, testJiaLoginAddress, candidates, selected)
		}
		if server.Port != 30000 {
			t.Fatalf("子集 %d 应用后甲的端口 = %d，想要 30000", mask, server.Port)
		}
	}
}

// TestOrganizeJiaYiMultipleServerEntries 一台设备有多个服务器条目时逐个
// 处理：登录地址为空的条目都记为登录时用过的地址；有使用者填写的不同
// 登录地址时不覆盖，建议改为默认不勾选。
func TestOrganizeJiaYiMultipleServerEntries(t *testing.T) {
	secondEmpty := &models.Server{Name: "甲-2", Host: "", Port: 30001}
	seed := seedJiaYiScenario(t, secondEmpty)
	outputs, logins := jiaYiOutputs("甲-2")
	report := organizeJiaYi(t, seed.store, outputs, logins)
	remove := findJiaRemoveSuggestion(t, report.Suggestions)
	if !remove.DefaultChecked {
		t.Fatal("多个空登录地址条目都应保留默认勾选")
	}
	selected := defaultSuggestionsForTest(report.Suggestions)
	if _, err := seed.store.ApplyNetworkSuggestions(store.NetworkSuggestionApplyRequest{
		Suggestions: selected, Source: store.CLISource(),
	}); err != nil {
		t.Fatalf("应用默认建议失败：%v", err)
	}
	for _, serverID := range []string{seed.serverA.ID, secondEmpty.ID} {
		candidates, server := jiaServerCandidatePlan(t, seed.store, serverID)
		if server.Host != testJiaLoginAddress {
			t.Fatalf("条目 %s 的登录地址 = %q，想要 %q", server.Name, server.Host, testJiaLoginAddress)
		}
		if !candidateHasAddress(candidates, testJiaLoginAddress) {
			t.Fatalf("条目 %s 的候选地址缺少 %s：%+v", server.Name, testJiaLoginAddress, candidates)
		}
	}
	if server, _ := seed.store.GetServer(seed.serverA.ID); server.Port != 30000 {
		t.Fatalf("甲的端口 = %d，想要 30000", server.Port)
	}
	if server, _ := seed.store.GetServer(secondEmpty.ID); server.Port != 30001 {
		t.Fatalf("甲-2 的端口 = %d，想要 30001", server.Port)
	}

	// 使用者给另一个条目填了不同的登录地址：不能覆盖它，建议默认不勾选。
	secondDifferent := &models.Server{Name: "甲-2", Host: "10.66.66.11", Port: 30001}
	seed = seedJiaYiScenario(t, secondDifferent)
	outputs, logins = jiaYiOutputs("甲-2")
	report = organizeJiaYi(t, seed.store, outputs, logins)
	remove = findJiaRemoveSuggestion(t, report.Suggestions)
	if remove.DefaultChecked {
		t.Fatal("有条目的登录地址非空且不同时，建议应改为默认不勾选")
	}
	wantWarning := "现在就是用这个地址登录「甲」的，去掉后可能登录不上。"
	if !strings.Contains(remove.Reason, wantWarning) {
		t.Fatalf("理由 = %q，应包含 %q", remove.Reason, wantWarning)
	}
	// 使用者强行勾选时，不覆盖非空登录地址，但空登录地址的条目仍记下登录地址。
	if _, err := seed.store.ApplyNetworkSuggestions(store.NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{*remove}, Source: store.CLISource(),
	}); err != nil {
		t.Fatalf("强行应用去掉建议失败：%v", err)
	}
	first, _ := seed.store.GetServer(seed.serverA.ID)
	second, _ := seed.store.GetServer(secondDifferent.ID)
	if first.Host != testJiaLoginAddress {
		t.Fatalf("空的条目应记下登录地址：%q", first.Host)
	}
	if second.Host != "10.66.66.11" {
		t.Fatalf("使用者填写的登录地址不应被覆盖：%q", second.Host)
	}
}

// TestOrganizeJiaYiExistingDifferentLoginAddress 条目登录地址非空且不同于
// 登录时用过的地址：不能覆盖，建议默认不勾选，默认应用后成员地址保留。
func TestOrganizeJiaYiExistingDifferentLoginAddress(t *testing.T) {
	seed := seedJiaYiScenario(t)
	server, err := seed.store.GetServer(seed.serverA.ID)
	if err != nil {
		t.Fatal(err)
	}
	server.Host = "10.66.66.11"
	if err := seed.store.UpdateServer(server); err != nil {
		t.Fatal(err)
	}
	outputs, logins := jiaYiOutputs()
	report := organizeJiaYi(t, seed.store, outputs, logins)
	remove := findJiaRemoveSuggestion(t, report.Suggestions)
	if remove.DefaultChecked {
		t.Fatal("条目登录地址不同时，建议应改为默认不勾选")
	}
	wantReason := "这是「乙」的网卡地址；「甲」是经「乙」的端口转发登录的。现在就是用这个地址登录「甲」的，去掉后可能登录不上。"
	if remove.Reason != wantReason {
		t.Fatalf("理由 = %q，想要 %q", remove.Reason, wantReason)
	}
	if _, err := seed.store.ApplyNetworkSuggestions(store.NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{*remove}, Source: store.CLISource(),
	}); err != nil {
		t.Fatalf("强行应用去掉建议失败：%v", err)
	}
	loaded, _ := seed.store.GetServer(seed.serverA.ID)
	if loaded.Host != "10.66.66.11" {
		t.Fatalf("不该覆盖使用者填的登录地址：%q", loaded.Host)
	}
}

// TestOrganizeJiaYiExistingSameLoginAddress 条目登录地址非空且就是登录时
// 用过的地址：维持现状，理由写明登录地址会保留。
func TestOrganizeJiaYiExistingSameLoginAddress(t *testing.T) {
	seed := seedJiaYiScenario(t)
	server, err := seed.store.GetServer(seed.serverA.ID)
	if err != nil {
		t.Fatal(err)
	}
	server.Host = testJiaLoginAddress
	if err := seed.store.UpdateServer(server); err != nil {
		t.Fatal(err)
	}
	outputs, logins := jiaYiOutputs()
	report := organizeJiaYi(t, seed.store, outputs, logins)
	remove := findJiaRemoveSuggestion(t, report.Suggestions)
	if !remove.DefaultChecked {
		t.Fatal("条目登录地址就是登录时用过的地址时应维持默认勾选")
	}
	wantReason := "这是「乙」的网卡地址；「甲」是经「乙」的端口转发登录的。登录地址会保留，不影响登录。"
	if remove.Reason != wantReason {
		t.Fatalf("理由 = %q，想要 %q", remove.Reason, wantReason)
	}
	selected := defaultSuggestionsForTest(report.Suggestions)
	if _, err := seed.store.ApplyNetworkSuggestions(store.NetworkSuggestionApplyRequest{
		Suggestions: selected, Source: store.CLISource(),
	}); err != nil {
		t.Fatalf("应用默认建议失败：%v", err)
	}
	candidates, loaded := jiaServerCandidatePlan(t, seed.store, seed.serverA.ID)
	if loaded.Host != testJiaLoginAddress {
		t.Fatalf("登录地址 = %q，想要 %q", loaded.Host, testJiaLoginAddress)
	}
	if !candidateHasAddress(candidates, testJiaLoginAddress) {
		t.Fatalf("候选地址缺少 %s：%+v", testJiaLoginAddress, candidates)
	}
}

// TestBuildSuggestionsUpdatePhysicalNetworkVirtualAddressKeepsLogin 覆盖
// 其他会让登录受影响的建议：把误登记在物理局域网里的虚拟地址改成局域网
// 地址时，同样按登录地址规则处理。
func TestBuildSuggestionsUpdatePhysicalNetworkVirtualAddressKeepsLogin(t *testing.T) {
	seedStore := func(t *testing.T, host string) (*store.Store, *models.Device, *models.Server, *models.Network) {
		t.Helper()
		st := newNetDetectTestStore(t)
		if _, err := st.AddSite("机房", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddNetwork(models.Network{
			Name: "机房", Type: models.NetworkPhysical, SiteName: "机房", NetworkRange: "172.24.200.0/24",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddNetwork(models.Network{
			Name: "NetBird", Type: models.NetworkVirtual, NetworkRange: "100.64.0.0/10",
		}); err != nil {
			t.Fatal(err)
		}
		device, err := st.AddDeviceAtSite("甲", "", "", "机房")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddNetworkMembership("甲", "机房", "100.64.1.5"); err != nil {
			t.Fatal(err)
		}
		server := &models.Server{
			Name: "甲", Host: host, Port: 22, User: "root",
			DeviceID: device.ID, ShellType: models.ShellPOSIX,
		}
		id, err := st.AddServer(server)
		if err != nil {
			t.Fatal(err)
		}
		server.ID = id
		networks, err := st.ListNetworks(store.NetworkFilter{})
		if err != nil {
			t.Fatal(err)
		}
		var room *models.Network
		for _, network := range networks {
			if network.Name == "机房" {
				room = network
			}
		}
		return st, device, server, room
	}
	resultFor := func(device *models.Device, server *models.Server) DetectResult {
		return DetectResult{
			DeviceID: device.ID, DeviceName: "甲", Status: DetectIdentified,
			ServerID: server.ID, ServerName: server.Name,
			LoginAddress: "100.64.1.5",
			Addresses: []DetectedAddress{
				{
					InterfaceName: "utun0", Address: "100.64.1.5", PrefixLength: 10,
					Kind: AddressVirtual, SoftwareName: "NetBird",
				},
				{
					InterfaceName: "eth0", Address: "172.24.200.50", PrefixLength: 24,
					Kind: AddressPhysical, Primary: true,
				},
			},
			DefaultGateway: "172.24.200.1", DefaultGatewayInterface: "eth0",
			GatewayMACs: map[string]string{"172.24.200.1": "02:00:00:00:00:01"},
		}
	}

	st, device, server, _ := seedStore(t, "")
	view := loadTestView(t, st)
	suggestions, _ := BuildSuggestions([]DetectResult{resultFor(device, server)}, view)
	var update *models.NetworkSuggestion
	for index := range suggestions {
		if suggestions[index].Kind == models.SuggestionUpdateAddress &&
			suggestions[index].OldAddress == "100.64.1.5" &&
			suggestions[index].Address == "172.24.200.50" {
			update = &suggestions[index]
		}
	}
	if update == nil {
		t.Fatalf("缺少把虚拟地址改成局域网地址的建议：%+v", suggestions)
	}
	if !update.DefaultChecked {
		t.Fatal("登录地址为空的条目应保持默认勾选")
	}
	if !strings.Contains(update.Reason, "登录地址会保留，不影响登录。") {
		t.Fatalf("理由 = %q，应说明登录地址会保留", update.Reason)
	}
	if update.LoginAddressToKeep != "100.64.1.5" || update.LoginServerID != server.ID {
		t.Fatalf("建议携带的登录地址 = %q/%q", update.LoginAddressToKeep, update.LoginServerID)
	}
	if _, err := st.ApplyNetworkSuggestions(store.NetworkSuggestionApplyRequest{
		Suggestions: []models.NetworkSuggestion{*update}, Source: store.CLISource(),
	}); err != nil {
		t.Fatalf("应用改地址建议失败：%v", err)
	}
	loaded, _ := st.GetServer(server.ID)
	if loaded.Host != "100.64.1.5" {
		t.Fatalf("条目登录地址应记为 100.64.1.5：%q", loaded.Host)
	}

	// 条目已经填了不同的登录地址：不覆盖，建议默认不勾选。
	st2, device2, server2, _ := seedStore(t, "192.0.2.99")
	view2 := loadTestView(t, st2)
	suggestions2, _ := BuildSuggestions([]DetectResult{resultFor(device2, server2)}, view2)
	update2 := (*models.NetworkSuggestion)(nil)
	for index := range suggestions2 {
		if suggestions2[index].Kind == models.SuggestionUpdateAddress &&
			suggestions2[index].OldAddress == "100.64.1.5" {
			update2 = &suggestions2[index]
		}
	}
	if update2 == nil {
		t.Fatalf("缺少改地址建议：%+v", suggestions2)
	}
	if update2.DefaultChecked {
		t.Fatal("登录地址非空且不同时，改地址建议应默认不勾选")
	}
	if !strings.Contains(update2.Reason, "现在就是用这个地址登录「甲」的，去掉后可能登录不上。") {
		t.Fatalf("理由 = %q，应包含登录不上警告", update2.Reason)
	}
}

// TestProtectLoginAddressSkipsSameAddressMoveAndOtherMembership 旧地址同时
// 登记在另一个网络，或者只是把同一个地址换到另一个网络时，不需要处理。
func TestProtectLoginAddressSkipsSameAddressMoveAndOtherMembership(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddSite("机房", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "机房", Type: models.NetworkPhysical, SiteName: "机房", NetworkRange: "172.24.200.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "旁路", Type: models.NetworkPhysical, SiteName: "机房", NetworkRange: "10.0.0.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	device, err := st.AddDeviceAtSite("甲", "", "", "机房")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership("甲", "机房", testJiaLoginAddress); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership("甲", "旁路", testJiaLoginAddress); err != nil {
		t.Fatal(err)
	}
	server := &models.Server{Name: "甲", Host: "", Port: 30000, User: "root", DeviceID: device.ID}
	if _, err := st.AddServer(server); err != nil {
		t.Fatal(err)
	}
	view := loadTestView(t, st)
	index := newViewIndex(view)
	results := []DetectResult{{
		DeviceID: device.ID, DeviceName: "甲", Status: DetectIdentified,
		LoginAddress: testJiaLoginAddress,
	}}
	suggestions := []models.NetworkSuggestion{
		{
			ID: "move-same", Kind: models.SuggestionMoveAddress,
			DeviceID: device.ID, DeviceName: "甲",
			OldAddress: testJiaLoginAddress, Address: testJiaLoginAddress,
			OldNetworkID: view.Networks[0].ID, NetworkID: view.Networks[1].ID,
			DefaultChecked: true, Reason: "只是换网络。",
		},
		{
			ID: "update-other", Kind: models.SuggestionUpdateAddress,
			DeviceID: device.ID, DeviceName: "甲",
			OldAddress: testJiaLoginAddress, Address: "10.0.0.9",
			OldNetworkID: view.Networks[0].ID, NetworkID: view.Networks[0].ID,
			DefaultChecked: true, Reason: "地址仍登记在别处。",
		},
	}
	got := protectLoginAddressSuggestions(results, index, suggestions)
	for _, suggestion := range got {
		if !suggestion.DefaultChecked {
			t.Fatalf("不应改变默认勾选：%+v", suggestion)
		}
		if suggestion.LoginAddressToKeep != "" {
			t.Fatalf("不应携带要保留的登录地址：%+v", suggestion)
		}
		if suggestion.Reason == "只是换网络。" || suggestion.Reason == "地址仍登记在别处。" {
			continue
		}
		t.Fatalf("不应改动理由：%+v", suggestion)
	}
}
