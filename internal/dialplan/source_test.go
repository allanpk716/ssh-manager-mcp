package dialplan

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/sshbroker"
	"ssh-manager-mcp/internal/store"
)

// TestStoreSourceReadsCurrentTopology: 存储来源每次被询问时都从当前存储读
// 设备与网络成员；成员地址热更新后，同一次进程里的下一次询问立即看到新
// 地址。
func TestStoreSourceReadsCurrentTopology(t *testing.T) {
	vaultDir := t.TempDir()
	t.Setenv("SSHMGR_STORE", filepath.Join(vaultDir, "store.db"))
	if err := roles.Save(roles.State{Role: roles.RoleStandalone, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	masterKey, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(vaultDir, "store.db"), masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := st.AddSite("家A", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{Name: "家A局域网", Type: models.NetworkPhysical, SiteName: "家A"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddDevice("工作站", "", ""); err != nil {
		t.Fatal(err)
	}
	local, err := st.AddDevice("笔记本", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := roles.SetLocalDeviceID(local.ID); err != nil {
		t.Fatal(err)
	}
	serverResult, err := st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "工作站 SSH", Host: "198.51.100.10", Port: 22, User: "u",
	}, nil, nil, "工作站")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership("工作站", "家A局域网", "192.0.2.10"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership("笔记本", "家A局域网", "192.0.2.2"); err != nil {
		t.Fatal(err)
	}
	srv, err := st.GetServer(serverResult.ServerID)
	if err != nil {
		t.Fatal(err)
	}

	source := NewStoreSource(st, "")
	topology, err := source.ServerDialTopology(srv)
	if err != nil {
		t.Fatal(err)
	}
	if !topology.DialerKnown || len(topology.TargetMemberships) != 1 || topology.TargetMemberships[0].Address != "192.0.2.10" {
		t.Fatalf("topology = %+v, want the current target membership", topology)
	}

	if _, err := st.EditNetworkMembership("工作站", "家A局域网", "192.0.2.11"); err != nil {
		t.Fatal(err)
	}
	topology, err = source.ServerDialTopology(srv)
	if err != nil {
		t.Fatal(err)
	}
	if len(topology.TargetMemberships) != 1 || topology.TargetMemberships[0].Address != "192.0.2.11" {
		t.Fatalf("refreshed topology = %+v, want the edited address", topology)
	}
}

// TestStoreSourceAddingTargetNetworkKeepsFallbackConnection 钉住空页快速
// 建网络的安全边界：只把目标服务器放进网络、本机不在同一网络时，拨号计
// 划仍只使用服务器条目原来的兜底地址，不改变既有连接。
func TestStoreSourceAddingTargetNetworkKeepsFallbackConnection(t *testing.T) {
	vaultDir := t.TempDir()
	t.Setenv("SSHMGR_STORE", filepath.Join(vaultDir, "store.db"))
	if err := roles.Save(roles.State{Role: roles.RoleStandalone, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	masterKey, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(vaultDir, "store.db"), masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := st.AddSite("默认地点", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "默认局域网", Type: models.NetworkPhysical, SiteName: "默认地点",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddDevice("工作站", "", ""); err != nil {
		t.Fatal(err)
	}
	local, err := st.AddDevice("笔记本", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := roles.SetLocalDeviceID(local.ID); err != nil {
		t.Fatal(err)
	}
	result, err := st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "工作站入口", Host: "192.0.2.10", Port: 22, User: "owner",
	}, nil, nil, "工作站")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := st.GetServer(result.ServerID)
	if err != nil {
		t.Fatal(err)
	}
	source := NewStoreSource(st, "")
	before, err := source.ServerDialTopology(srv)
	if err != nil {
		t.Fatal(err)
	}
	beforePlan := sshbroker.PlanServerDialAddresses(before.TargetMemberships, before.DialerMemberships, srv.Host)
	if len(beforePlan.Candidates) != 1 || beforePlan.Candidates[0].Address != srv.Host ||
		beforePlan.Candidates[0].Source != sshbroker.DialAddressFallback {
		t.Fatalf("加入网络前应只尝试原兜底地址：%+v", beforePlan)
	}

	if _, err := st.AddNetworkMembership("工作站", "默认局域网", srv.Host); err != nil {
		t.Fatal(err)
	}
	after, err := source.ServerDialTopology(srv)
	if err != nil {
		t.Fatal(err)
	}
	afterPlan := sshbroker.PlanServerDialAddresses(after.TargetMemberships, after.DialerMemberships, srv.Host)
	if len(afterPlan.Candidates) != 1 || afterPlan.Candidates[0].Address != srv.Host ||
		afterPlan.Candidates[0].Source != sshbroker.DialAddressFallback {
		t.Fatalf("目标加入网络后仍应只尝试原兜底地址：%+v", afterPlan)
	}
	if refreshed, err := st.GetServer(srv.ID); err != nil || refreshed.Host != srv.Host {
		t.Fatalf("加入网络不应修改服务器条目连接地址：%+v %v", refreshed, err)
	}
}

// TestStoreSourceSuccessCacheLocationByRole: 客户端实例的成功地址缓存放
// 实例目录；单机部署与权威端放在本机状态目录（role.json 所在目录）。
func TestStoreSourceSuccessCacheLocationByRole(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("APPDATA", configRoot)
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	t.Setenv("SSHMGR_CONFIG_ROOT", configRoot)
	t.Setenv("SSHMGR_CACHE_DIR", "")

	vaultDir := t.TempDir()
	t.Setenv("SSHMGR_STORE", filepath.Join(vaultDir, "store.db"))
	server := &models.Server{ID: "srv-a", Host: "192.0.2.10"}
	record := sshbroker.DialSuccessRecord{
		Address: "192.0.2.10", SucceededAt: time.Now(), Duration: 10 * time.Millisecond,
	}

	for _, role := range []roles.Role{roles.RoleStandalone, roles.RoleServer} {
		if err := roles.Save(roles.State{Role: role, SetupComplete: true}); err != nil {
			t.Fatal(err)
		}
		source := NewStoreSource(nil, "")
		if err := source.RecordServerDialSuccess(server, record); err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(vaultDir, "ssh-dial-successes.json")
		if _, err := os.Stat(want); err != nil {
			t.Fatalf("role %s success cache: %v", role, err)
		}
	}

	t.Setenv("SSHMGR_STORE", filepath.Join(t.TempDir(), "absent-store.db"))
	if err := roles.Save(roles.State{Role: roles.RoleClient, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	source := NewStoreSource(nil, "laptop")
	if err := source.RecordServerDialSuccess(server, record); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(configRoot, "ssh-manager", "instances", "laptop", "ssh-dial-successes.json")
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("named client instance success cache: %v", err)
	}

	override := t.TempDir()
	t.Setenv("SSHMGR_CACHE_DIR", override)
	source = NewStoreSource(nil, "")
	if err := source.RecordServerDialSuccess(server, record); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(override, "ssh-dial-successes.json")); err != nil {
		t.Fatalf("cache directory override success cache: %v", err)
	}
}

func TestStoreSourceNamedInstanceSuccessCacheOnAuthorityMachine(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("APPDATA", configRoot)
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	t.Setenv("SSHMGR_CONFIG_ROOT", configRoot)
	t.Setenv("SSHMGR_CACHE_DIR", "")
	vaultDir := t.TempDir()
	t.Setenv("SSHMGR_STORE", filepath.Join(vaultDir, "store.db"))
	if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}

	source := NewStoreSource(nil, "agent")
	server := &models.Server{ID: "srv-a", Host: "192.0.2.10"}
	if err := source.RecordServerDialSuccess(server, sshbroker.DialSuccessRecord{
		Address: "192.0.2.10", SucceededAt: time.Now(), Duration: 10 * time.Millisecond,
	}); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(configRoot, "ssh-manager", "instances", "agent", "ssh-dial-successes.json")
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("named instance success cache: %v", err)
	}
	if _, err := os.Stat(filepath.Join(vaultDir, "ssh-dial-successes.json")); !os.IsNotExist(err) {
		t.Fatalf("authority directory must not receive the named instance cache, stat err = %v", err)
	}
}

func TestStoreSourceServerDialTopologyCarriesNetworkLinks(t *testing.T) {
	vaultDir := t.TempDir()
	storePath := filepath.Join(vaultDir, "store.db")
	t.Setenv("SSHMGR_STORE", storePath)
	if err := roles.Save(roles.State{Role: roles.RoleStandalone, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	key, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(storePath, key)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.AddSite("家A", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSite("公司", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{Name: "家A局域网", Type: models.NetworkPhysical, SiteName: "家A"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{Name: "公司局域网", Type: models.NetworkPhysical, SiteName: "公司"}); err != nil {
		t.Fatal(err)
	}
	local, err := st.AddDevice("本机", "", "")
	if err != nil {
		t.Fatal(err)
	}
	target, err := st.AddDevice("目标服务器", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership(local.Name, "家A局域网", "192.0.2.2"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership(target.Name, "公司局域网", "192.0.2.10"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkLink("家A局域网", "公司局域网", "", store.WriteSource{}); err != nil {
		t.Fatal(err)
	}
	if err := roles.SetLocalDeviceID(local.ID); err != nil {
		t.Fatal(err)
	}
	added, err := st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "目标 SSH", Host: "198.51.100.10", Port: 22, User: "u", AuthMethod: models.AuthPassword,
	}, nil, nil, target.Name)
	if err != nil {
		t.Fatal(err)
	}
	server, err := st.GetServer(added.ServerID)
	if err != nil {
		t.Fatal(err)
	}

	topology, err := NewStoreSource(st, "").ServerDialTopology(server)
	if err != nil {
		t.Fatal(err)
	}
	plan := sshbroker.PlanDirectAddresses(
		topology.TargetMemberships, topology.DialerMemberships, topology.NetworkLinks,
	)
	if len(plan.Candidates) != 1 || plan.Candidates[0].Source != sshbroker.DialAddressLinked ||
		plan.Candidates[0].NetworkName != "公司局域网" {
		t.Fatalf("topology source must carry links for dial planning: %+v", plan.Candidates)
	}
}

// TestStoreSourceMarksDeletedLocalDevice: 单机部署与权威端的本机设备设定指向
// 已删除设备时，拓扑结果保留这个原因，统一拨号入口才能给出重新设定提示。
func TestStoreSourceMarksDeletedLocalDevice(t *testing.T) {
	vaultDir := t.TempDir()
	t.Setenv("SSHMGR_STORE", filepath.Join(vaultDir, "store.db"))
	if err := roles.Save(roles.State{Role: roles.RoleStandalone, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	masterKey, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(vaultDir, "store.db"), masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.AddDevice("工作站", "", ""); err != nil {
		t.Fatal(err)
	}
	result, err := st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "工作站 SSH", Host: "198.51.100.10", Port: 22, User: "u",
	}, nil, nil, "工作站")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := st.GetServer(result.ServerID)
	if err != nil {
		t.Fatal(err)
	}
	if err := roles.SetLocalDeviceID("device-removed"); err != nil {
		t.Fatal(err)
	}

	source := NewStoreSource(st, "")
	topology, err := source.ServerDialTopology(srv)
	if err != nil {
		t.Fatal(err)
	}
	if topology.DialerKnown || topology.DialerUnknownReason != sshbroker.FallbackOnlyLocalDeviceDeleted {
		t.Fatalf("topology = %+v, want the deleted-local-device reason", topology)
	}
}
