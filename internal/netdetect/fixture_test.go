package netdetect

import (
	"context"
	"errors"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

// loadTestView 从测试存储构造登记视图。
func loadTestView(t *testing.T, st *store.Store) RegistrationView {
	t.Helper()
	networks, err := st.ListNetworks(store.NetworkFilter{})
	if err != nil {
		t.Fatalf("读取网络失败：%v", err)
	}
	sites, err := st.ListSites()
	if err != nil {
		t.Fatalf("读取地点失败：%v", err)
	}
	devices, err := st.ListDevices(store.DeviceFilter{})
	if err != nil {
		t.Fatalf("读取设备失败：%v", err)
	}
	servers, err := st.ListServers()
	if err != nil {
		t.Fatalf("读取服务器条目失败：%v", err)
	}
	return RegistrationView{Networks: networks, Sites: sites, Devices: devices, Servers: servers}
}

// seedRealWorldRegistration 重现规格里的真实登记：5 个网络与 7 台有问题的
// 机器。返回按设备名索引的固定识别命令输出；gpu-old 没有输出，表示识
// 别失败。
func seedRealWorldRegistration(t *testing.T) (*store.Store, map[string]string) {
	t.Helper()
	st := newNetDetectTestStore(t)
	for _, name := range []string{"研发部", "东区机房", "西区机房", "南门店"} {
		if _, err := st.AddSite(name, ""); err != nil {
			t.Fatalf("登记地点 %s 失败：%v", name, err)
		}
	}
	networks := []struct {
		name string
		kind models.NetworkType
		site string
		cidr string
	}{
		{"NetBird", models.NetworkVirtual, "", "100.64.0.0/10"},
		{"研发部", models.NetworkPhysical, "研发部", "192.168.60.0/24"},
		{"东区机房", models.NetworkPhysical, "东区机房", "172.26.200.0/24"},
		{"西区机房", models.NetworkPhysical, "西区机房", "172.25.65.0/24"},
		{"南门店局域网", models.NetworkPhysical, "南门店", "192.168.50.0/24"},
	}
	for _, network := range networks {
		if _, err := st.AddNetwork(models.Network{
			Name: network.name, Type: network.kind, SiteName: network.site, NetworkRange: network.cidr,
		}); err != nil {
			t.Fatalf("登记网络 %s 失败：%v", network.name, err)
		}
	}
	seed := func(device, site, serverName, host string, memberships ...[2]string) {
		t.Helper()
		created, err := st.AddDeviceAtSite(device, "", "", site)
		if err != nil {
			t.Fatalf("登记设备 %s 失败：%v", device, err)
		}
		for _, membership := range memberships {
			if _, err := st.AddNetworkMembership(device, membership[0], membership[1]); err != nil {
				t.Fatalf("登记 %s 的网络成员失败：%v", device, err)
			}
		}
		if serverName != "" {
			if _, err := st.AddServer(&models.Server{
				Name: serverName, Host: host, Port: 22, User: "root",
				DeviceID: created.ID, ShellType: models.ShellPOSIX,
			}); err != nil {
				t.Fatalf("登记服务器条目 %s 失败：%v", serverName, err)
			}
		}
	}
	seed("desk-mac", "研发部", "desk-mac-a", "192.168.60.137",
		[2]string{"东区机房", "192.168.60.137"},
		[2]string{"研发部", "192.168.60.137"},
	)
	seed("minipc", "研发部", "minipc-a", "192.168.60.206",
		[2]string{"研发部", "100.90.212.206"},
	)
	seed("build-vm", "东区机房", "build-vm-a", "10.80.80.111",
		[2]string{"东区机房", "172.26.200.47:18022(经虚拟机宿主DNAT)"},
	)
	seed("code-host", "东区机房", "code-host-a", "192.168.70.46",
		[2]string{"东区机房", "192.168.70.46"},
	)
	seed("vm-host", "", "vm-host-a", "172.26.200.47")
	seed("gpu-old", "", "gpu-old-a", "192.168.60.124")
	seed("soft-router", "研发部", "soft-router-a", "172.27.14.11")

	outputs := map[string]string{
		"desk-mac": wrapSections(
			[2]string{sectionIfconfig, strings.Join([]string{
				"en0: flags=8863<UP,BROADCAST,SMART,RUNNING,SIMPLEX,MULTICAST> mtu 1500",
				"\tinet 192.168.60.137 netmask 0xffffff00 broadcast 192.168.60.255",
				"utun8: flags=8051<UP,POINTOPOINT,RUNNING,MULTICAST> mtu 1380",
				"\tinet 100.90.176.28 --> 100.90.176.28 netmask 0xff000000",
			}, "\n")},
			[2]string{sectionRoute, "default            192.168.60.1       UGSc              en0"},
			[2]string{sectionArp, "? (192.168.60.1) at 2:0:5e:5:0:39 on en0 ifscope [ethernet]"},
		),
		"minipc": wrapSections(
			[2]string{sectionIPAddr, strings.Join([]string{
				"2: eno1    inet 192.168.60.206/24 brd 192.168.60.255 scope global eno1\\ ...",
				"9: wt0    inet 100.90.212.206/16 brd 100.90.255.255 scope global wt0\\ ...",
			}, "\n")},
			[2]string{sectionIPRoute, "default via 192.168.60.1 dev eno1 proto static "},
			[2]string{sectionIPNeigh, "192.168.60.1 dev eno1 lladdr 02:00:5e:05:00:39 REACHABLE "},
		),
		"build-vm": wrapSections(
			[2]string{sectionIPAddr, "2: ens18    inet 10.80.80.111/24 brd 10.80.80.255 scope global ens18\\ ..."},
			[2]string{sectionIPRoute, "default via 10.80.80.1 dev ens18 proto static "},
			[2]string{sectionIPNeigh, "10.80.80.1 dev ens18 lladdr aa:bb:cc:dd:ee:01 REACHABLE "},
		),
		"code-host": wrapSections(
			[2]string{sectionIPAddr, "2: ens18    inet 192.168.70.46/24 brd 192.168.70.255 scope global ens18\\ ..."},
			[2]string{sectionIPRoute, "default via 192.168.70.1 dev ens18 proto static "},
			[2]string{sectionIPNeigh, "192.168.70.1 dev ens18 lladdr 11:22:33:44:55:66 REACHABLE "},
		),
		"vm-host": wrapSections(
			[2]string{sectionIPAddr, strings.Join([]string{
				"2: vmbr0    inet 172.26.200.47/24 brd 172.26.200.255 scope global vmbr0\\ ...",
				"11: wt0    inet 100.90.199.10/16 brd 100.90.255.255 scope global wt0\\ ...",
			}, "\n")},
			[2]string{sectionIPRoute, "default via 172.26.200.1 dev vmbr0 proto static "},
			[2]string{sectionIPNeigh, "172.26.200.1 dev vmbr0 lladdr 02:00:5e:3b:49:76 REACHABLE "},
		),
		"soft-router": wrapSections(
			[2]string{sectionIPAddr, strings.Join([]string{
				"2: eth0    inet 172.27.14.11/24 brd 172.27.14.255 scope global eth0\\ ...",
				"7: br-lan    inet 192.168.60.1/24 brd 192.168.60.255 scope global br-lan\\ ...",
			}, "\n")},
			[2]string{sectionIPRoute, "default via 172.27.14.1 dev eth0"},
			[2]string{sectionIPNeigh, "172.27.14.1 dev eth0 lladdr 22:33:44:55:66:77 REACHABLE "},
		),
	}
	return st, outputs
}

// realWorldRemoteRun 按设备返回固定输出；没有输出的设备表示连不上。
func realWorldRemoteRun(outputs map[string]string) RemoteRunFunc {
	return func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
		deviceName := strings.TrimSuffix(server.Name, "-a")
		output, ok := outputs[deviceName]
		if !ok {
			return "", errors.New("连接失败：没有已保存的登录信息")
		}
		return output, nil
	}
}

// noLocalDetectOutput 让测试里的本机识别不依赖运行测试的机器网卡：不返
// 回任何可用地址，识别阶段就不会生成本机建议。
func noLocalDetectOutput(context.Context) (string, error) {
	return "", nil
}
