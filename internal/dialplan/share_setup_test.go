package dialplan

import (
	"context"
	"net"
	"path/filepath"
	"strconv"
	"testing"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/sshbroker"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/testsshd"
)

func TestShareSetupDefaultNetworkKeepsDialCandidatesAndConnection(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("APPDATA", configRoot)
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	t.Setenv("SSHMGR_CONFIG_ROOT", configRoot)
	t.Setenv("SSHMGR_CACHE_DIR", "")
	storeDir := t.TempDir()
	t.Setenv("SSHMGR_STORE", filepath.Join(storeDir, "store.db"))
	if err := roles.Save(roles.State{Role: roles.RoleStandalone, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	key, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(storeDir, "store.db"), key)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	address, _, cleanup := testsshd.Start(t, testsshd.Options{Password: "pw"})
	defer cleanup()
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := st.AddSite("现有地点", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "现有局域网", Type: models.NetworkPhysical, SiteName: "现有地点",
	}); err != nil {
		t.Fatal(err)
	}
	targetDevice, err := st.AddDevice("目标机器", "", "")
	if err != nil {
		t.Fatal(err)
	}
	localDevice, err := st.AddDevice("本机", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := roles.SetLocalDeviceID(localDevice.ID); err != nil {
		t.Fatal(err)
	}
	serverAdded, err := st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "目标 SSH", Host: host, Port: port, User: "u",
		AuthMethod: models.AuthPassword, ShellType: models.ShellPOSIX,
	}, &models.Credential{Type: models.CredPassword, Secret: []byte("pw")}, nil, targetDevice.Name)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := st.GetServer(serverAdded.ServerID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership(targetDevice.Name, "现有局域网", "198.51.100.10"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership(localDevice.Name, "现有局域网", "198.51.100.2"); err != nil {
		t.Fatal(err)
	}

	source := NewStoreSource(st, "")
	beforeTopology, err := source.ServerDialTopology(srv)
	if err != nil {
		t.Fatal(err)
	}
	beforePlan := sshbroker.PlanServerDialAddresses(
		beforeTopology.TargetMemberships, beforeTopology.DialerMemberships, srv.Host,
	)
	beforeAddresses := planAddresses(beforePlan)
	if len(beforeAddresses) != 2 || beforeAddresses[0] != "198.51.100.10" || beforeAddresses[1] != host {
		t.Fatalf("加入默认网络前的候选地址不正确：%v", beforeAddresses)
	}
	client, _, err := sshbroker.ConnectServerEntry(context.Background(), sshbroker.ServerDialRequest{
		Server: srv, Auth: sshbroker.PasswordAuth("pw"), HostKeys: st, Topology: source,
	})
	if err != nil {
		t.Fatalf("加入默认网络前应能连接：%v", err)
	}
	_ = client.Close()
	beforePin, err := st.GetEntryPin(srv)
	if err != nil || beforePin == nil {
		t.Fatalf("加入默认网络前应保存主机密钥锚：%v %+v", err, beforePin)
	}

	if _, err := st.AddSharedStorageWithSetup(store.SharedStorageSetupInput{
		Name: "datasets", Address: "192.0.2.30", User: "mount-user",
		Password: []byte("mount-password"), Drive: "Z", Note: "训练数据集",
		ServerIDs: []string{srv.ID},
	}, store.CLISource()); err != nil {
		t.Fatal(err)
	}

	afterTopology, err := source.ServerDialTopology(srv)
	if err != nil {
		t.Fatal(err)
	}
	afterPlan := sshbroker.PlanServerDialAddresses(
		afterTopology.TargetMemberships, afterTopology.DialerMemberships, srv.Host,
	)
	afterAddresses := planAddresses(afterPlan)
	if len(afterAddresses) != len(beforeAddresses) {
		t.Fatalf("加入默认网络后候选地址数量变差：%v -> %v", beforeAddresses, afterAddresses)
	}
	for index, want := range beforeAddresses {
		if afterAddresses[index] != want {
			t.Fatalf("加入默认网络后候选地址顺序变差：%v -> %v", beforeAddresses, afterAddresses)
		}
	}
	afterPin, err := st.GetEntryPin(srv)
	if err != nil || afterPin == nil || string(afterPin.Blob) != string(beforePin.Blob) {
		t.Fatalf("加入默认网络后主机密钥锚不应变化：%v %+v %+v", err, beforePin, afterPin)
	}
	client, _, err = sshbroker.ConnectServerEntry(context.Background(), sshbroker.ServerDialRequest{
		Server: srv, Auth: sshbroker.PasswordAuth("pw"), HostKeys: st, Topology: source,
	})
	if err != nil {
		t.Fatalf("加入默认网络后仍应能连接：%v", err)
	}
	_ = client.Close()
}

func planAddresses(plan sshbroker.DialAddressPlan) []string {
	out := make([]string, 0, len(plan.Candidates))
	for _, candidate := range plan.Candidates {
		out = append(out, candidate.Address)
	}
	return out
}
