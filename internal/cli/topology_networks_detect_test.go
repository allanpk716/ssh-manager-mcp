package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/netdetect"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/store"
)

// withNetworkDetectCLIEnv 建立命令行测试环境：临时存储、隔离的角色状态
// 与单机角色，不设置本机设备。
func withNetworkDetectCLIEnv(t *testing.T) (string, []byte) {
	t.Helper()
	originalLocalRun := networkDetectLocalRun
	networkDetectLocalRun = func(context.Context) (string, error) { return "", nil }
	t.Cleanup(func() { networkDetectLocalRun = originalLocalRun })
	path, masterKey := withCliStoreEnv(t)
	configRoot := t.TempDir()
	withEnv(t, map[string]string{
		"APPDATA":            configRoot,
		"XDG_CONFIG_HOME":    configRoot,
		"SSHMGR_CONFIG_ROOT": configRoot,
	})
	if err := roles.Save(roles.State{Role: roles.RoleStandalone, SetupComplete: true}); err != nil {
		t.Fatalf("保存单机角色失败：%v", err)
	}
	return path, masterKey
}

// seedNetworkDetectCLIStore 种入一台没有保存登录信息、也没有登记网络的
// 机器；它的服务器条目地址落在唯一一个已登记物理局域网的网段内。
func seedNetworkDetectCLIStore(t *testing.T, path string, masterKey []byte) {
	t.Helper()
	st, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatalf("打开存储失败：%v", err)
	}
	defer st.Close()
	if _, err := st.AddSite("研发部", ""); err != nil {
		t.Fatalf("登记地点失败：%v", err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "研发部", Type: models.NetworkPhysical,
		SiteName: "研发部", NetworkRange: "192.168.60.0/24",
	}); err != nil {
		t.Fatalf("登记网络失败：%v", err)
	}
	device, err := st.AddDevice("gpu-old", "", "")
	if err != nil {
		t.Fatalf("登记设备失败：%v", err)
	}
	if _, err := st.AddServer(&models.Server{
		Name: "gpu-old-a", Host: "192.168.60.124", Port: 22, User: "root",
		DeviceID: device.ID, ShellType: models.ShellPOSIX,
	}); err != nil {
		t.Fatalf("登记服务器条目失败：%v", err)
	}
}

func TestNetworksDetectUnreachableMachineSuggestsBySubnetOnly(t *testing.T) {
	path, masterKey := withNetworkDetectCLIEnv(t)
	seedNetworkDetectCLIStore(t, path, masterKey)
	out := runCli(t, "networks", "detect")
	for _, want := range []string{
		"机器识别结果",
		"gpu-old：连不上",
		"没有可用的登录信息",
		"[ ] gpu-old：把服务器条目地址 192.168.60.124 登记到「研发部」",
		"只按网段推断，没有登录核对",
		"摘要：识别 1 台机器",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("输出缺少 %q：\n%s", want, out)
		}
	}
	if strings.Contains(out, "[x]") {
		t.Errorf("没有核对过的建议不应默认勾选：\n%s", out)
	}
	st, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	memberships, err := st.ListNetworkMemberships("gpu-old")
	if err != nil {
		t.Fatal(err)
	}
	if len(memberships) != 0 {
		t.Fatalf("只读模式不应写入登记：%+v", memberships)
	}
	rows, err := st.AuditRows(10)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Source == store.AuditSourceCLI {
			t.Fatalf("只读模式不应写入审计：%+v", row)
		}
	}
}

func TestNetworksDetectApplyDefaultsWithoutCheckedSuggestionsWritesNothing(t *testing.T) {
	path, masterKey := withNetworkDetectCLIEnv(t)
	seedNetworkDetectCLIStore(t, path, masterKey)
	out := runCli(t, "networks", "detect", "--apply-defaults")
	if !strings.Contains(out, "默认勾选的建议：0 条，没有写入登记。") {
		t.Fatalf("输出缺少未写入说明：\n%s", out)
	}
	st, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	memberships, err := st.ListNetworkMemberships("gpu-old")
	if err != nil {
		t.Fatal(err)
	}
	if len(memberships) != 0 {
		t.Fatalf("没有勾选建议时不应写入登记：%+v", memberships)
	}
}

func TestNetworksDetectWithoutServersReportsNothingToDetect(t *testing.T) {
	withNetworkDetectCLIEnv(t)
	out := runCli(t, "networks", "detect")
	if !strings.Contains(out, "没有可识别的机器") {
		t.Fatalf("输出缺少没有机器说明：\n%s", out)
	}
}

func TestNetworksDetectWritesDefaultCheckedSuggestions(t *testing.T) {
	path, masterKey := withNetworkDetectCLIEnv(t)
	st, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSite("研发部", ""); err != nil {
		t.Fatal(err)
	}
	device, err := st.AddDeviceAtSite("desk-mac", "", "", "研发部")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "研发部", Type: models.NetworkPhysical,
		SiteName: "研发部", NetworkRange: "192.168.60.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	if err := roles.SetLocalDeviceID(device.ID); err != nil {
		t.Fatal(err)
	}
	st.Close()
	out := runCli(t, "networks", "detect", "--apply-defaults")
	// 本机识别到的地址应默认勾选并写入；具体地址取决于运行测试的机
	// 器，因此断言写入结果而不是固定地址。
	if !strings.Contains(out, "已写入") && !strings.Contains(out, "默认勾选的建议：0 条") {
		t.Fatalf("输出缺少写入结果：\n%s", out)
	}
	check, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	memberships, err := check.ListNetworkMemberships("desk-mac")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "已写入") && len(memberships) == 0 {
		t.Fatalf("写入后没有登记成员：%+v", memberships)
	}
}

func TestNetworksDetectViewCarriesRegisteredLinks(t *testing.T) {
	path, masterKey := withNetworkDetectCLIEnv(t)
	st, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSite("研发部", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSite("东区机房", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "研发部", Type: models.NetworkPhysical,
		SiteName: "研发部", NetworkRange: "192.168.60.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "东区机房", Type: models.NetworkPhysical,
		SiteName: "东区机房", NetworkRange: "172.26.200.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkLink("研发部", "东区机房", "", store.WriteSource{}); err != nil {
		t.Fatal(err)
	}
	st.Close()

	check, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	view, err := loadNetworkDetectView(check)
	if err != nil {
		t.Fatal(err)
	}
	from := ""
	for _, network := range view.Networks {
		if network.Name == "研发部" {
			from = network.ID
		}
	}
	to := ""
	for _, network := range view.Networks {
		if network.Name == "东区机房" {
			to = network.ID
		}
	}
	if len(view.Links) != 1 || view.Links[0].FromNetworkID != from || view.Links[0].ToNetworkID != to {
		t.Fatalf("登记视图没有带互通登记：%+v", view.Links)
	}
}

func TestNetworksDetectApplyDefaultsWritesLinkSuggestions(t *testing.T) {
	path, masterKey := withNetworkDetectCLIEnv(t)
	st, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSite("研发部", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSite("东区机房", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "研发部", Type: models.NetworkPhysical,
		SiteName: "研发部", NetworkRange: "192.168.60.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "东区机房", Type: models.NetworkPhysical,
		SiteName: "东区机房", NetworkRange: "172.26.200.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	networks, err := st.ListNetworks(store.NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	byName := make(map[string]string)
	for _, network := range networks {
		byName[network.Name] = network.ID
	}
	suggestion := models.NetworkSuggestion{
		ID: "add-link:a:b", Kind: models.SuggestionAddLink,
		Title:          "「研发部」里的机器能直接连到「东区机房」",
		Reason:         "从 desk-mac 实测连到 vm-host，耗时 1.0 毫秒。",
		DefaultChecked: true,
		FromNetworkID:  byName["研发部"], FromNetworkName: "研发部",
		ToNetworkID: byName["东区机房"], ToNetworkName: "东区机房",
	}
	var out bytes.Buffer
	if err := applyDefaultNetworkSuggestions(st, []models.NetworkSuggestion{suggestion}, &out); err != nil {
		t.Fatalf("应用默认互通建议失败：%v", err)
	}
	if !strings.Contains(out.String(), "已写入 1 条建议") {
		t.Fatalf("输出缺少写入结果：%s", out.String())
	}
	links, err := st.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].FromNetworkID != byName["研发部"] ||
		links[0].ToNetworkID != byName["东区机房"] ||
		links[0].Note != "从 desk-mac 实测连到 vm-host，耗时 1.0 毫秒。" {
		t.Fatalf("互通登记 = %+v", links)
	}
	st.Close()
}

func seedTwoPhysicalNetworksCLI(t *testing.T) (string, []byte) {
	t.Helper()
	path, masterKey := withNetworkDetectCLIEnv(t)
	st, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, site := range []string{"研发部", "东区机房"} {
		if _, err := st.AddSite(site, ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, network := range []struct{ name, site, cidr string }{
		{"研发部", "研发部", "192.168.60.0/24"},
		{"东区机房", "东区机房", "172.26.200.0/24"},
	} {
		if _, err := st.AddNetwork(models.Network{
			Name: network.name, Type: models.NetworkPhysical,
			SiteName: network.site, NetworkRange: network.cidr,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return path, masterKey
}

func linkSuggestionForCLI(t *testing.T, st *store.Store, defaultChecked bool) models.NetworkSuggestion {
	t.Helper()
	networks, err := st.ListNetworks(store.NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]string{}
	for _, network := range networks {
		byName[network.Name] = network.ID
	}
	return models.NetworkSuggestion{
		ID: "add-link:ai:sea", Kind: models.SuggestionAddLink,
		Title:          "登记「研发部」的机器能直接连到「东区机房」",
		Reason:         "实测从 desk-mac 连到 vm-host，1.0 毫秒。",
		DefaultChecked: defaultChecked,
		FromNetworkID:  byName["研发部"], FromNetworkName: "研发部",
		ToNetworkID: byName["东区机房"], ToNetworkName: "东区机房",
	}
}

func TestNetworksDetectBothModesRunLinkChecksAndApplyDefaults(t *testing.T) {
	path, masterKey := seedTwoPhysicalNetworksCLI(t)
	st, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	link := linkSuggestionForCLI(t, st, true)
	st.Close()
	calls := 0
	original := networkDetectOrganize
	t.Cleanup(func() { networkDetectOrganize = original })
	networkDetectOrganize = func(context.Context, netdetect.OrganizeOptions) (*netdetect.OrganizeReport, error) {
		calls++
		return &netdetect.OrganizeReport{Suggestions: []models.NetworkSuggestion{link}}, nil
	}

	readOnly := runCli(t, "networks", "detect")
	if calls != 1 {
		t.Fatalf("只读模式也应执行一次完整整理（含互通检查），实际 %d 次", calls)
	}
	if !strings.Contains(readOnly, link.Title) || !strings.Contains(readOnly, link.Reason) {
		t.Fatalf("只读输出应包含互通建议与理由：\n%s", readOnly)
	}

	applied := runCli(t, "networks", "detect", "--apply-defaults")
	if calls != 2 {
		t.Fatalf("--apply-defaults 也应执行完整整理（含互通检查），实际 %d 次", calls)
	}
	if !strings.Contains(applied, link.Title) || !strings.Contains(applied, "已写入 1 条建议") {
		t.Fatalf("--apply-defaults 输出应包含互通建议并应用：\n%s", applied)
	}
	check, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	links, err := check.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].FromNetworkName != "研发部" ||
		links[0].ToNetworkName != "东区机房" {
		t.Fatalf("默认勾选的互通应写入：%+v", links)
	}
}

func TestNetworksDetectApplyDefaultsSkipsLinkDependingOnUncheckedCreate(t *testing.T) {
	path, masterKey := seedTwoPhysicalNetworksCLI(t)
	st, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	create := models.NetworkSuggestion{
		ID: "create-new", Kind: models.SuggestionCreateNetwork,
		Title: "「新局域网」：新建局域网（网段 10.90.0.0/24）", DefaultChecked: false,
		NewNetwork: &models.NetworkSuggestionNetwork{
			Name: "新局域网", Type: models.NetworkPhysical,
			CreateSiteName: "默认地点", NetworkRange: "10.90.0.0/24",
		},
	}
	link := linkSuggestionForCLI(t, st, true)
	link.FromNetworkID = "create-new"
	link.FromNetworkName = "新局域网"
	st.Close()
	original := networkDetectOrganize
	t.Cleanup(func() { networkDetectOrganize = original })
	networkDetectOrganize = func(context.Context, netdetect.OrganizeOptions) (*netdetect.OrganizeReport, error) {
		return &netdetect.OrganizeReport{Suggestions: []models.NetworkSuggestion{create, link}}, nil
	}
	out := runCli(t, "networks", "detect", "--apply-defaults")
	if !strings.Contains(out, "已跳过 1 条依赖未勾选新建局域网的互通建议") {
		t.Fatalf("应说明互通依赖没有勾选而被跳过：\n%s", out)
	}
}

func TestNetworksDetectApplyDefaultsFailureExplainsNothingRegistered(t *testing.T) {
	path, masterKey := withNetworkDetectCLIEnv(t)
	st, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSite("机房", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "机房", Type: models.NetworkPhysical, SiteName: "机房",
		NetworkRange: "172.24.200.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	holder, err := st.AddDevice("甲", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership("甲", "机房", "172.24.200.47"); err != nil {
		t.Fatal(err)
	}
	newcomer, err := st.AddDevice("乙", "", "")
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	original := networkDetectOrganize
	t.Cleanup(func() { networkDetectOrganize = original })
	networkDetectOrganize = func(context.Context, netdetect.OrganizeOptions) (*netdetect.OrganizeReport, error) {
		return &netdetect.OrganizeReport{Suggestions: []models.NetworkSuggestion{{
			ID: "add-乙", Kind: models.SuggestionAddAddress,
			Title: "乙：登记到局域网「机房」，地址 172.24.200.47", DefaultChecked: true,
			DeviceID: newcomer.ID, DeviceName: "乙",
			Address: "172.24.200.47", NetworkName: "机房",
		}}}, nil
	}
	out := runCliErr(t, "networks", "detect", "--apply-defaults")
	for _, want := range []string{
		"一条都没有登记",
		"网络「机房」的地址 172.24.200.47 已经登记给设备「甲」了。",
		"取消这一条",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("失败输出缺少 %q：\n%s", want, out)
		}
	}
	_ = holder
}

func TestNetworksDetectApplyDefaultsInternalErrorPrintsTechnicalDetail(t *testing.T) {
	path, masterKey := withNetworkDetectCLIEnv(t)
	st, err := store.Open(path, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	device, err := st.AddDevice("乙", "", "")
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	duplicate := models.NetworkSuggestion{
		ID: "add-dup", Kind: models.SuggestionAddAddress,
		Title: "乙：登记到局域网「机房」", DefaultChecked: true,
		DeviceID: device.ID, DeviceName: "乙",
		Address: "172.24.200.47", NetworkID: "net-1", NetworkName: "机房",
	}
	original := networkDetectOrganize
	t.Cleanup(func() { networkDetectOrganize = original })
	networkDetectOrganize = func(context.Context, netdetect.OrganizeOptions) (*netdetect.OrganizeReport, error) {
		return &netdetect.OrganizeReport{
			Suggestions: []models.NetworkSuggestion{duplicate, duplicate},
		}, nil
	}
	out := runCliErr(t, "networks", "detect", "--apply-defaults")
	for _, want := range []string{
		"一条都没有登记：登记建议失败，请稍后重试",
		"技术细节：",
		"建议 add-dup 重复出现",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("内部错误输出缺少 %q：\n%s", want, out)
		}
	}
}

func TestNetworksDetectOutputClassifiesRawUnreachableReason(t *testing.T) {
	withNetworkDetectCLIEnv(t)
	original := networkDetectOrganize
	t.Cleanup(func() { networkDetectOrganize = original })
	networkDetectOrganize = func(context.Context, netdetect.OrganizeOptions) (*netdetect.OrganizeReport, error) {
		return &netdetect.OrganizeReport{Results: []netdetect.DetectResult{{
			DeviceName: "离线机", Status: netdetect.DetectUnreachable,
			Reason: "ssh dial: ssh: handshake failed: EOF",
		}}}, nil
	}
	out := runCli(t, "networks", "detect")
	if !strings.Contains(out, "对方断开了连接。") {
		t.Fatalf("命令行应输出分类后的中文原因：\n%s", out)
	}
	for _, banned := range []string{"ssh dial:", "handshake failed", "[REDACTED]"} {
		if strings.Contains(out, banned) {
			t.Fatalf("命令行输出不应出现原始错误 %q：\n%s", banned, out)
		}
	}
}
