package store

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
)

func TestAddSharedStorageWithSetupCreatesEverythingInOneTransaction(t *testing.T) {
	s := newTestStore(t)
	server, err := s.AddServerWithCredentialsToDevice(&models.Server{
		Name: "linux-web", Host: "192.0.2.20", Port: 22, User: "deploy",
		AuthMethod: models.AuthPassword, ShellType: models.ShellPOSIX,
	}, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}

	share, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "192.0.2.30", User: "mount-user",
		Password: []byte("mount-password"), Drive: "z",
		Note: "训练数据集", ServerIDs: []string{server.ServerID},
	}, CLISource())
	if err != nil {
		t.Fatal(err)
	}
	if share.DeviceName != "192.0.2.30" || share.PasswordSecretName != "SHARE_DATASETS_PASSWORD" {
		t.Fatalf("一页新建后的设备或密码名不正确：%+v", share)
	}

	views, err := s.ListSecretsInScope(ScopeAllServers())
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || len(views[0].AllowedServers) != 1 ||
		views[0].AllowedServers[0] != "linux-web" || views[0].EnvironmentName != "" {
		t.Fatalf("一页新建后的密码机密项或授权不正确：%+v", views)
	}

	devices, err := s.ListDevices(DeviceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 2 {
		t.Fatalf("应新增一台网络硬盘设备，实际设备数=%d：%+v", len(devices), devices)
	}
	networks, err := s.ListNetworks(NetworkFilter{Type: models.NetworkPhysical})
	if err != nil {
		t.Fatal(err)
	}
	foundDefault := false
	for _, network := range networks {
		if network.Name == "默认局域网" && network.SiteName == "默认地点" {
			foundDefault = true
		}
	}
	if !foundDefault {
		t.Fatalf("应自动登记默认地点与默认局域网：%+v", networks)
	}
	members, err := s.ListNetworkMembershipsForNetwork("默认局域网")
	if err != nil {
		t.Fatal(err)
	}
	addresses := make([]string, 0, len(members))
	for _, member := range members {
		addresses = append(addresses, member.Address)
	}
	if !contains(addresses, "192.0.2.20") || !contains(addresses, "192.0.2.30") {
		t.Fatalf("默认局域网成员地址不正确：%v", addresses)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestAddSharedStorageWithSetupRollsBackAfterLateFailure(t *testing.T) {
	s := newTestStore(t)
	server, err := s.AddServerWithCredentialsToDevice(&models.Server{
		Name: "linux-web", Host: "192.0.2.20", Port: 22, User: "deploy",
		AuthMethod: models.AuthPassword, ShellType: models.ShellPOSIX,
	}, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "192.0.2.30", User: "mount-user",
		Password: []byte("mount-password"), Drive: "z", Note: "训练数据集",
		ServerIDs: []string{server.ServerID},
	}, CLISource())
	if err != nil {
		t.Fatal(err)
	}
	_ = first

	_, err = s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "192.0.2.31", User: "mount-user",
		Password: []byte("second-password"), Drive: "y", Note: "重复名字",
		ServerIDs: []string{server.ServerID},
	}, CLISource())
	if err == nil || !strings.Contains(err.Error(), "共享名已存在") {
		t.Fatalf("重复共享名应失败并说明原因，实际：%v", err)
	}

	devices, err := s.ListDevices(DeviceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(devices))
	for _, device := range devices {
		names = append(names, device.Name)
	}
	if len(names) != 2 || !contains(names, "192.0.2.30") {
		t.Fatalf("失败后不应留下新设备：%v", names)
	}
	views, err := s.ListSecretsInScope(ScopeAllServers())
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 {
		t.Fatalf("失败后不应留下第二个密码机密项：%+v", views)
	}
}

func TestAddSharedStorageWithSetupReusesAddressDeviceAndSavedPassword(t *testing.T) {
	s := newTestStore(t)
	server, err := s.AddServerWithCredentialsToDevice(&models.Server{
		Name: "linux-web", Host: "192.0.2.20", Port: 22, User: "deploy",
		AuthMethod: models.AuthPassword, ShellType: models.ShellPOSIX,
	}, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "192.0.2.30", User: "mount-user",
		Password: []byte("mount-password"), Drive: "z", Note: "训练数据集",
		ServerIDs: []string{server.ServerID},
	}, CLISource())
	if err != nil {
		t.Fatal(err)
	}

	second, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "archive", Address: "192.0.2.30", User: "mount-user",
		PasswordSecret: first.PasswordSecretName, Drive: "y", Note: "归档数据",
		ServerIDs: []string{server.ServerID},
	}, CLISource())
	if err != nil {
		t.Fatal(err)
	}
	if second.DeviceName != first.DeviceName || second.PasswordSecretName != first.PasswordSecretName {
		t.Fatalf("第二次登记应复用设备与已保存密码：%+v %+v", first, second)
	}
	devices, err := s.ListDevices(DeviceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 2 {
		t.Fatalf("同地址应复用设备，实际设备数=%d", len(devices))
	}
	views, err := s.ListSecretsInScope(ScopeAllServers())
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 {
		t.Fatalf("复用已保存密码时不应新增机密项，实际=%d", len(views))
	}
}

func TestAddSharedStorageWithSetupReusesExistingCommonNetwork(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.AddSite("办公室", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetwork(models.Network{
		Name: "办公室局域网", Type: models.NetworkPhysical, SiteName: "办公室",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDevice("网络硬盘", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDevice("服务器机器", "", ""); err != nil {
		t.Fatal(err)
	}
	server, err := s.AddServerWithCredentialsToDevice(&models.Server{
		Name: "linux-web", Host: "192.0.2.20", Port: 22, User: "user",
		AuthMethod: models.AuthPassword, ShellType: models.ShellPOSIX,
	}, nil, nil, "服务器机器")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetworkMembership("网络硬盘", "办公室局域网", "192.0.2.30"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetworkMembership("服务器机器", "办公室局域网", "192.0.2.20"); err != nil {
		t.Fatal(err)
	}

	_, err = s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "192.0.2.30", User: "mount-user",
		Password: []byte("mount-password"), Drive: "Z", Note: "训练数据集",
		ServerIDs: []string{server.ServerID},
	}, CLISource())
	if err != nil {
		t.Fatal(err)
	}
	networks, err := s.ListNetworks(NetworkFilter{Type: models.NetworkPhysical})
	if err != nil {
		t.Fatal(err)
	}
	if len(networks) != 1 || networks[0].Name != "办公室局域网" {
		t.Fatalf("已有共同网络时不应新建默认局域网：%+v", networks)
	}
	members, err := s.ListNetworkMembershipsForNetwork("办公室局域网")
	if err != nil || len(members) != 2 {
		t.Fatalf("已有共同网络时不应新增成员：%v %+v", err, members)
	}
}

func addShareSetupTestServer(t *testing.T, s *Store, serverName, host, deviceName string) string {
	t.Helper()
	if _, err := s.AddDevice(deviceName, "", ""); err != nil {
		t.Fatal(err)
	}
	server, err := s.AddServerWithCredentialsToDevice(&models.Server{
		Name: serverName, Host: host, Port: 22, User: "deploy",
		AuthMethod: models.AuthPassword, ShellType: models.ShellPOSIX,
	}, nil, nil, deviceName)
	if err != nil {
		t.Fatal(err)
	}
	return server.ServerID
}

func networkMembershipAddresses(t *testing.T, s *Store, networkName string) []string {
	t.Helper()
	members, err := s.ListNetworkMembershipsForNetwork(networkName)
	if err != nil {
		t.Fatal(err)
	}
	addresses := make([]string, 0, len(members))
	for _, member := range members {
		addresses = append(addresses, member.Address)
	}
	return addresses
}

func mustListNetworks(t *testing.T, s *Store) []*models.Network {
	t.Helper()
	networks, err := s.ListNetworks(NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return networks
}

// TestAddSharedStorageWithSetupRegistersLinkWhenMeasuredReachable verifies
// the save-time confirmation: a server without any registered route but
// measured reachable gets a one-direction network link from its physical
// LAN to the NAS physical LAN, with the fixed note.
func TestAddSharedStorageWithSetupRegistersLinkWhenMeasuredReachable(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.AddSite("公司", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddSite("机房", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetwork(models.Network{
		Name: "公司局域网", Type: models.NetworkPhysical, SiteName: "公司",
		NetworkRange: "192.168.50.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetwork(models.Network{
		Name: "机房局域网", Type: models.NetworkPhysical, SiteName: "机房",
		NetworkRange: "10.0.0.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	serverID := addShareSetupTestServer(t, s, "web-1", "192.168.50.10", "web-1")
	if _, err := s.AddNetworkMembership("web-1", "公司局域网", "192.168.50.10"); err != nil {
		t.Fatal(err)
	}
	nasAddress := "10.0.0.30"

	if _, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: nasAddress, User: "mount-user",
		Password: []byte("mount-password"), Drive: "z", Note: "训练数据集",
		ServerIDs: []string{serverID},
		ReachChecks: []SharedStorageSetupReachCheck{{
			ServerID: serverID, Checked: true, Reachable: true,
			SuccessAddress: nasAddress,
		}},
	}, CLISource()); err != nil {
		t.Fatal(err)
	}

	links, err := s.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 {
		t.Fatalf("应登记一条互通：%+v", links)
	}
	link := links[0]
	if link.FromNetworkName != "公司局域网" || link.ToNetworkName != "机房局域网" {
		t.Fatalf("互通方向不正确（应为 公司局域网 → 机房局域网）：%+v", link)
	}
	if link.Note != "共享存储 datasets 保存时由 web-1 实测" {
		t.Fatalf("互通备注不正确：%q", link.Note)
	}
	if containsNetworkName(mustListNetworks(t, s), "默认局域网") {
		t.Fatal("实测能连时不应创建默认局域网")
	}
}

func TestAddShareMeasuredLinkRegistersDirectionAndRejectsVirtualTarget(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.AddSite("公司", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddSite("机房", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetwork(models.Network{
		Name: "公司局域网", Type: models.NetworkPhysical, SiteName: "公司",
		NetworkRange: "192.168.50.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetwork(models.Network{
		Name: "机房局域网", Type: models.NetworkPhysical, SiteName: "机房",
		NetworkRange: "10.0.0.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetwork(models.Network{
		Name: "机房虚拟局域网", Type: models.NetworkVirtual,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDevice("服务器机器", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDevice("网络硬盘", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetworkMembership("服务器机器", "公司局域网", "192.168.50.10"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetworkMembership("网络硬盘", "机房虚拟局域网", "100.64.0.30"); err != nil {
		t.Fatal(err)
	}

	_, err := s.AddShareMeasuredLink(
		"服务器机器", "网络硬盘", "100.64.0.30", "测试虚拟地址", CLISource(),
	)
	if err == nil || !strings.Contains(err.Error(), "不在任何物理局域网") {
		t.Fatalf("虚拟局域网地址不能自动登记互通，实际：%v", err)
	}
	links, listErr := s.ListNetworkLinks()
	if listErr != nil {
		t.Fatal(listErr)
	}
	if len(links) != 0 {
		t.Fatalf("虚拟目标不应留下互通登记：%+v", links)
	}

	if _, err := s.AddNetworkMembership("网络硬盘", "机房局域网", "10.0.0.30"); err != nil {
		t.Fatal(err)
	}
	link, err := s.AddShareMeasuredLink(
		"服务器机器", "网络硬盘", "10.0.0.30", "共享存储 datasets 登记互通并挂上时由 web-1 实测", CLISource(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if link.FromNetworkName != "公司局域网" || link.ToNetworkName != "机房局域网" {
		t.Fatalf("互通方向不正确（应为 公司局域网 → 机房局域网）：%+v", link)
	}
	if _, err := s.AddShareMeasuredLink(
		"服务器机器", "网络硬盘", "10.0.0.30", "重复", CLISource(),
	); !errors.Is(err, ErrNetworkLinkExists) {
		t.Fatalf("重复登记应返回已存在错误，实际：%v", err)
	}
}

func TestAddSharedStorageWithSetupRejectsInvalidReachCheckInput(t *testing.T) {
	s := newTestStore(t)
	serverID := addShareSetupTestServer(t, s, "linux-web", "192.0.2.20", "服务器机器")
	invalidCases := []SharedStorageSetupReachCheck{
		{ServerID: serverID, Reachable: true},
		{ServerID: serverID, Checked: true, Reachable: true, Unchecked: true, SuccessAddress: "192.0.2.30"},
		{ServerID: serverID, Reachable: true, SuccessAddress: "192.0.2.30"},
	}
	for _, check := range invalidCases {
		_, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
			Name: "datasets", Address: "192.0.2.30", User: "mount-user",
			Password: []byte("mount-password"), Drive: "Z", Note: "训练数据集",
			ServerIDs: []string{serverID}, ReachChecks: []SharedStorageSetupReachCheck{check},
		}, CLISource())
		if err == nil || !strings.Contains(err.Error(), "连通检查结论") {
			t.Fatalf("不完整的检查输入应拒绝保存，check=%+v 实际：%v", check, err)
		}
	}
	if _, err := s.GetSharedStorage("datasets"); err == nil {
		t.Fatal("检查输入无效时不应保存共享存储")
	}
}

// TestAddSharedStorageWithSetupJoinsUniqueRangeNetworkEvenWithoutServer:
// the NAS address inside exactly one registered network range joins that
// network even when the selected server is not a member.
func TestAddSharedStorageWithSetupJoinsUniqueRangeNetworkEvenWithoutServer(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.AddSite("机房", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetwork(models.Network{
		Name: "机房局域网", Type: models.NetworkPhysical, SiteName: "机房",
		NetworkRange: "10.0.0.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddSite("公司", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetwork(models.Network{
		Name: "公司局域网", Type: models.NetworkPhysical, SiteName: "公司",
		NetworkRange: "192.168.50.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	serverID := addShareSetupTestServer(t, s, "web-1", "192.168.50.10", "web-1")
	if _, err := s.AddNetworkMembership("web-1", "公司局域网", "192.168.50.10"); err != nil {
		t.Fatal(err)
	}

	if _, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "10.0.0.30", User: "mount-user",
		Password: []byte("mount-password"), Drive: "z", Note: "训练数据集",
		ServerIDs: []string{serverID},
		ReachChecks: []SharedStorageSetupReachCheck{{
			ServerID: serverID, Checked: true, Unchecked: true,
		}},
	}, CLISource()); err != nil {
		t.Fatal(err)
	}

	addresses := networkMembershipAddresses(t, s, "机房局域网")
	if !contains(addresses, "10.0.0.30") {
		t.Fatalf("网络硬盘应按唯一网段登记到机房局域网：%v", addresses)
	}
	// 没法检查不拦保存，也不自动登记互通。
	links, err := s.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 0 {
		t.Fatalf("没法检查时不应登记互通：%+v", links)
	}
}

// TestAddSharedStorageWithSetupRejectsOverlappingRanges: two physical LANs
// with overlapping CIDRs must not get an automatic link; the error tells
// the owner to confirm manually.
func TestAddSharedStorageWithSetupRejectsOverlappingRanges(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.AddSite("公司", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddSite("分公司", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetwork(models.Network{
		Name: "公司局域网", Type: models.NetworkPhysical, SiteName: "公司",
		NetworkRange: "192.168.50.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetwork(models.Network{
		Name: "分公司局域网", Type: models.NetworkPhysical, SiteName: "分公司",
		NetworkRange: "192.168.50.0/25",
	}); err != nil {
		t.Fatal(err)
	}
	serverID := addShareSetupTestServer(t, s, "web-1", "192.168.50.10", "web-1")
	if _, err := s.AddNetworkMembership("web-1", "公司局域网", "192.168.50.10"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDevice("nas", "网络硬盘", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetworkMembership("nas", "分公司局域网", "192.168.50.30"); err != nil {
		t.Fatal(err)
	}

	_, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "192.168.50.30", Device: "nas", User: "mount-user",
		Password: []byte("mount-password"), Drive: "z", Note: "训练数据集",
		ServerIDs: []string{serverID},
		ReachChecks: []SharedStorageSetupReachCheck{{
			ServerID: serverID, Checked: true, Reachable: true,
			SuccessAddress: "192.168.50.30",
		}},
	}, CLISource())
	if err == nil || !strings.Contains(err.Error(), "网段重叠") || !strings.Contains(err.Error(), "手动确认") {
		t.Fatalf("网段重叠应拒绝自动登记互通并提示手动确认，实际：%v", err)
	}
	links, linksErr := s.ListNetworkLinks()
	if linksErr != nil {
		t.Fatal(linksErr)
	}
	if len(links) != 0 {
		t.Fatalf("网段重叠时不得登记互通：%+v", links)
	}
}

// TestAddSharedStorageWithSetupDefaultLanRules covers the default LAN
// fallback: only reachable servers and the NAS itself; unchecked servers
// follow the old first-three-octets rule; measured-unreachable and
// different-octet servers stay out.
func TestAddSharedStorageWithSetupDefaultLanRules(t *testing.T) {
	s := newTestStore(t)
	reachable := addShareSetupTestServer(t, s, "reach-1", "192.0.2.10", "reach-1")
	uncheckedSame := addShareSetupTestServer(t, s, "unchecked-same", "192.0.2.11", "unchecked-same")
	uncheckedFar := addShareSetupTestServer(t, s, "unchecked-far", "198.51.100.12", "unchecked-far")
	unreachableSame := addShareSetupTestServer(t, s, "unreachable", "192.0.2.13", "unreachable")

	if _, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "192.0.2.30", User: "mount-user",
		Password: []byte("mount-password"), Drive: "z", Note: "训练数据集",
		ServerIDs: []string{reachable, uncheckedSame, uncheckedFar, unreachableSame},
		ReachChecks: []SharedStorageSetupReachCheck{
			{ServerID: reachable, Checked: true, Reachable: true, SuccessAddress: "192.0.2.30"},
			{ServerID: uncheckedSame, Checked: true, Unchecked: true},
			{ServerID: uncheckedFar, Checked: true, Unchecked: true},
			{ServerID: unreachableSame, Checked: true},
		},
	}, CLISource()); err != nil {
		t.Fatal(err)
	}

	addresses := networkMembershipAddresses(t, s, "默认局域网")
	want := []string{"192.0.2.30", "192.0.2.10", "192.0.2.11"}
	if len(addresses) != len(want) {
		t.Fatalf("默认局域网应只收实测能连、没法检查且前三段相同的服务器与网络硬盘：%v", addresses)
	}
	for _, address := range want {
		if !contains(addresses, address) {
			t.Fatalf("默认局域网缺少 %s：%v", address, addresses)
		}
	}
	if contains(addresses, "198.51.100.12") {
		t.Fatalf("前三段不同的没法检查服务器不应进入默认局域网：%v", addresses)
	}
	if contains(addresses, "192.0.2.13") {
		t.Fatalf("实测连不上的服务器不应进入默认局域网：%v", addresses)
	}
}

// TestAddSharedStorageWithSetupNoDefaultLanForDifferentOctetsWithoutCheck:
// a server with no physical LAN, no measurement and different first three
// octets must not share the default LAN with the NAS.
func TestAddSharedStorageWithSetupNoDefaultLanForDifferentOctetsWithoutCheck(t *testing.T) {
	s := newTestStore(t)
	serverID := addShareSetupTestServer(t, s, "web-1", "198.51.100.10", "web-1")

	if _, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "192.0.2.30", User: "mount-user",
		Password: []byte("mount-password"), Drive: "z", Note: "训练数据集",
		ServerIDs: []string{serverID},
	}, CLISource()); err != nil {
		t.Fatal(err)
	}
	if containsNetworkName(mustListNetworks(t, s), "默认局域网") {
		t.Fatal("前三段不同并且没有实测结果时，不应把两台机器登记进同一个默认局域网")
	}
}

func TestAddSharedStorageWithSetupJoinsPhysicalNetworkByRange(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.AddSite("公司", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetwork(models.Network{
		Name: "公司局域网", Type: models.NetworkPhysical, SiteName: "公司",
		NetworkRange: "192.168.50.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	serverID := addShareSetupTestServer(t, s, "web-1", "192.168.50.10", "web-1")
	if _, err := s.AddNetworkMembership("web-1", "公司局域网", "192.168.50.10"); err != nil {
		t.Fatal(err)
	}

	if _, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "192.168.50.30", User: "mount-user",
		Password: []byte("mount-password"), Drive: "z", Note: "训练数据集",
		ServerIDs: []string{serverID},
	}, CLISource()); err != nil {
		t.Fatal(err)
	}

	networks, err := s.ListNetworks(NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(networks) != 1 || networks[0].Name != "公司局域网" {
		t.Fatalf("网段匹配时应只把硬盘加入已有物理局域网，不创建默认局域网：%+v", networks)
	}
	addresses := networkMembershipAddresses(t, s, "公司局域网")
	if len(addresses) != 2 || !contains(addresses, "192.168.50.10") || !contains(addresses, "192.168.50.30") {
		t.Fatalf("公司局域网应只多出网络硬盘成员：%v", addresses)
	}
}

func TestAddSharedStorageWithSetupJoinsPhysicalNetworkByFirstThreeOctets(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.AddSite("公司", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetwork(models.Network{
		Name: "公司局域网", Type: models.NetworkPhysical, SiteName: "公司",
	}); err != nil {
		t.Fatal(err)
	}
	serverID := addShareSetupTestServer(t, s, "web-1", "192.168.50.10", "web-1")
	if _, err := s.AddNetworkMembership("web-1", "公司局域网", "192.168.50.10"); err != nil {
		t.Fatal(err)
	}

	if _, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "192.168.50.30", User: "mount-user",
		Password: []byte("mount-password"), Drive: "z", Note: "训练数据集",
		ServerIDs: []string{serverID},
	}, CLISource()); err != nil {
		t.Fatal(err)
	}

	networks, err := s.ListNetworks(NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(networks) != 1 || networks[0].Name != "公司局域网" {
		t.Fatalf("网段未填写但前三段相同时应加入已有物理局域网：%+v", networks)
	}
	addresses := networkMembershipAddresses(t, s, "公司局域网")
	if len(addresses) != 2 || !contains(addresses, "192.168.50.30") {
		t.Fatalf("公司局域网应加入网络硬盘地址：%v", addresses)
	}
}

func TestAddSharedStorageWithSetupFallsBackWhenRangeDoesNotMatch(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.AddSite("公司", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetwork(models.Network{
		Name: "公司局域网", Type: models.NetworkPhysical, SiteName: "公司",
		NetworkRange: "10.0.0.0/8",
	}); err != nil {
		t.Fatal(err)
	}
	serverID := addShareSetupTestServer(t, s, "web-1", "192.168.50.10", "web-1")
	if _, err := s.AddNetworkMembership("web-1", "公司局域网", "192.168.50.10"); err != nil {
		t.Fatal(err)
	}

	if _, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "192.168.50.30", User: "mount-user",
		Password: []byte("mount-password"), Drive: "z", Note: "训练数据集",
		ServerIDs: []string{serverID},
	}, CLISource()); err != nil {
		t.Fatal(err)
	}

	networks, err := s.ListNetworks(NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(networks) != 2 || !containsNetworkName(networks, "datasets所在局域网") {
		t.Fatalf("服务器有物理局域网且地址对不上网段时，应给网络硬盘新建所在局域网：%+v", networks)
	}
	addresses := networkMembershipAddresses(t, s, "datasets所在局域网")
	if len(addresses) != 1 || !contains(addresses, "192.168.50.30") {
		t.Fatalf("网络硬盘应加入自己的所在局域网：%v", addresses)
	}
	links, err := s.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 0 {
		t.Fatalf("没有实测结果时不应登记互通：%+v", links)
	}
}

func TestAddSharedStorageWithSetupFallsBackForHostnameAddress(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.AddSite("公司", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetwork(models.Network{
		Name: "公司局域网", Type: models.NetworkPhysical, SiteName: "公司",
		NetworkRange: "192.168.50.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	serverID := addShareSetupTestServer(t, s, "web-1", "192.168.50.10", "web-1")
	if _, err := s.AddNetworkMembership("web-1", "公司局域网", "192.168.50.10"); err != nil {
		t.Fatal(err)
	}

	if _, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "nas.example.com", User: "mount-user",
		Password: []byte("mount-password"), Drive: "z", Note: "训练数据集",
		ServerIDs: []string{serverID},
	}, CLISource()); err != nil {
		t.Fatal(err)
	}

	networks, err := s.ListNetworks(NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(networks) != 2 || !containsNetworkName(networks, "datasets所在局域网") {
		t.Fatalf("服务器有物理局域网且地址是主机名时，应给网络硬盘新建所在局域网：%+v", networks)
	}
	addresses := networkMembershipAddresses(t, s, "datasets所在局域网")
	if !contains(addresses, "nas.example.com") {
		t.Fatalf("网络硬盘所在局域网应登记主机名地址：%v", addresses)
	}
	if containsNetworkName(mustListNetworks(t, s), "默认局域网") {
		t.Fatal("不应再创建默认局域网")
	}
}

func TestAddSharedStorageWithSetupIgnoresVirtualNetwork(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.AddNetwork(models.Network{
		Name: "虚拟网", Type: models.NetworkVirtual, NetworkRange: "192.168.50.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	serverID := addShareSetupTestServer(t, s, "web-1", "192.168.50.10", "web-1")
	if _, err := s.AddNetworkMembership("web-1", "虚拟网", "192.168.50.10"); err != nil {
		t.Fatal(err)
	}

	if _, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "192.168.50.30", User: "mount-user",
		Password: []byte("mount-password"), Drive: "z", Note: "训练数据集",
		ServerIDs: []string{serverID},
	}, CLISource()); err != nil {
		t.Fatal(err)
	}

	networks, err := s.ListNetworks(NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(networks) != 1 {
		t.Fatalf("地址落在虚拟局域网网段内时不应新建网络：%+v", networks)
	}
	virtualAddresses := networkMembershipAddresses(t, s, "虚拟网")
	if len(virtualAddresses) != 2 || !contains(virtualAddresses, "192.168.50.10") ||
		!contains(virtualAddresses, "192.168.50.30") {
		t.Fatalf("网络硬盘地址落在唯一已登记网段内时应加入该网络：%v", virtualAddresses)
	}
}

func TestAddSharedStorageWithSetupAddsDeviceToSharedNetworkOnce(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.AddSite("公司", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetwork(models.Network{
		Name: "公司局域网", Type: models.NetworkPhysical, SiteName: "公司",
		NetworkRange: "192.168.50.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	webID := addShareSetupTestServer(t, s, "web-1", "192.168.50.10", "web-1")
	dbID := addShareSetupTestServer(t, s, "db-1", "192.168.50.11", "db-1")
	if _, err := s.AddNetworkMembership("web-1", "公司局域网", "192.168.50.10"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetworkMembership("db-1", "公司局域网", "192.168.50.11"); err != nil {
		t.Fatal(err)
	}

	if _, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "192.168.50.30", User: "mount-user",
		Password: []byte("mount-password"), Drive: "z", Note: "训练数据集",
		ServerIDs: []string{webID, dbID},
	}, CLISource()); err != nil {
		t.Fatal(err)
	}

	networks, err := s.ListNetworks(NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(networks) != 1 || networks[0].Name != "公司局域网" {
		t.Fatalf("两台服务器在同一网络时不应创建默认局域网：%+v", networks)
	}
	addresses := networkMembershipAddresses(t, s, "公司局域网")
	if len(addresses) != 3 || !contains(addresses, "192.168.50.30") {
		t.Fatalf("两台服务器共用的物理局域网只能加入一次网络硬盘：%v", addresses)
	}
}

func TestAddSharedStorageWithSetupPicksEarliestRegisteredMatchingNetwork(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.AddSite("公司", ""); err != nil {
		t.Fatal(err)
	}
	for _, network := range []string{"先加入的网", "后加入的网"} {
		if _, err := s.AddNetwork(models.Network{
			Name: network, Type: models.NetworkPhysical, SiteName: "公司",
			NetworkRange: "192.168.50.0/24",
		}); err != nil {
			t.Fatal(err)
		}
	}
	serverID := addShareSetupTestServer(t, s, "web-1", "192.168.50.10", "web-1")
	if _, err := s.AddNetworkMembership("web-1", "先加入的网", "192.168.50.10"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNetworkMembership("web-1", "后加入的网", "192.168.50.11"); err != nil {
		t.Fatal(err)
	}

	if _, err := s.AddSharedStorageWithSetup(SharedStorageSetupInput{
		Name: "datasets", Address: "192.168.50.30", User: "mount-user",
		Password: []byte("mount-password"), Drive: "z", Note: "训练数据集",
		ServerIDs: []string{serverID},
	}, CLISource()); err != nil {
		t.Fatal(err)
	}
	if addresses := networkMembershipAddresses(t, s, "先加入的网"); len(addresses) != 2 {
		t.Fatalf("应把网络硬盘加入登记顺序最早且匹配的网络：%v", addresses)
	}
	if addresses := networkMembershipAddresses(t, s, "后加入的网"); len(addresses) != 1 {
		t.Fatalf("登记顺序较晚的匹配网络不应加入网络硬盘：%v", addresses)
	}
}

func TestShareSetupNetworkAcceptsAddress(t *testing.T) {
	cases := []struct {
		name          string
		networkRange  string
		serverAddress string
		deviceAddress string
		want          bool
	}{
		{name: "网段内匹配", networkRange: "192.168.50.0/24", deviceAddress: "192.168.50.30", want: true},
		{name: "网段外不匹配", networkRange: "10.0.0.0/8", deviceAddress: "192.168.50.30", want: false},
		{name: "多段网段按不匹配", networkRange: "192.168.50.0/24,10.0.0.0/8", deviceAddress: "192.168.50.30", want: false},
		{name: "写错的网段按不匹配", networkRange: "not-a-network", deviceAddress: "192.168.50.30", want: false},
		{name: "主机位不为零的网段按不匹配", networkRange: "192.168.50.1/24", deviceAddress: "192.168.50.30", want: false},
		{name: "没填网段前三段相同", serverAddress: "192.168.50.10", deviceAddress: "192.168.50.30", want: true},
		{name: "没填网段第三段不同", serverAddress: "192.168.51.10", deviceAddress: "192.168.50.30", want: false},
		{name: "没填网段但服务器地址是主机名", serverAddress: "web-1", deviceAddress: "192.168.50.30", want: false},
		{name: "没填网段但服务器地址是 IPv6", serverAddress: "2001:db8::10", deviceAddress: "192.168.50.30", want: false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			deviceIP, err := netip.ParseAddr(testCase.deviceAddress)
			if err != nil {
				t.Fatal(err)
			}
			if got := shareSetupNetworkAcceptsAddress(testCase.networkRange, testCase.serverAddress, deviceIP); got != testCase.want {
				t.Fatalf("匹配结果 = %v，应为 %v", got, testCase.want)
			}
		})
	}
}

func containsNetworkName(networks []*models.Network, name string) bool {
	for _, network := range networks {
		if network.Name == name {
			return true
		}
	}
	return false
}
