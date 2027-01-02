package netdetect

import (
	"strconv"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
)

// wrapSections 把系统工具原文包进固定识别命令的输出协议。
func wrapSections(sections ...[2]string) string {
	var builder strings.Builder
	for _, section := range sections {
		builder.WriteString(OutputMarker + " " + section[0] + " begin\n")
		for _, line := range strings.Split(section[1], "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			builder.WriteString(line + "\n")
		}
		builder.WriteString(OutputMarker + " " + section[0] + " end\n")
	}
	return builder.String()
}

func TestParseDetectOutputLinuxIPSamples(t *testing.T) {
	tests := []struct {
		name      string
		ipAddr    string
		ipRoute   string
		ipNeigh   string
		wantAddr  map[string]string
		wantGW    string
		wantGWDev string
		wantGWMAC string
	}{
		{
			name: "PVE 宿主与容器与 NetBird",
			ipAddr: strings.Join([]string{
				"2: eno2    inet 172.26.200.81/24 brd 172.26.200.255 scope global eno2\\       valid_lft forever preferred_lft forever",
				"5: br-9cc1f59e7e11    inet 10.210.1.1/24 brd 10.210.1.255 scope global br-9cc1f59e7e11\\ ...",
				"11: wt0    inet 100.90.221.77/16 brd 100.90.255.255 scope global wt0\\ ...",
			}, "\n"),
			ipRoute:   "default via 172.26.200.1 dev eno2 proto static ",
			ipNeigh:   "172.26.200.1 dev eno2 lladdr 02:00:5e:3b:49:76 REACHABLE ",
			wantAddr:  map[string]string{"eno2": "172.26.200.81/24", "br-9cc1f59e7e11": "10.210.1.1/24", "wt0": "100.90.221.77/16"},
			wantGW:    "172.26.200.1",
			wantGWDev: "eno2",
			wantGWMAC: "02:00:5e:3b:49:76",
		},
		{
			name: "PVE 虚拟机私网无默认路由",
			ipAddr: strings.Join([]string{
				"6: vmbr0    inet 172.26.200.47/24 brd 172.26.200.255 scope global vmbr0\\ ...",
				"7: vmbr1    inet 10.80.80.1/24 brd 10.80.80.255 scope global vmbr1\\ ...",
			}, "\n"),
			ipRoute:  "172.26.200.0/24 dev vmbr0 proto kernel scope link src 172.26.200.47",
			wantAddr: map[string]string{"vmbr0": "172.26.200.47/24", "vmbr1": "10.80.80.1/24"},
		},
		{
			name: "iStoreOS 路由器",
			ipAddr: strings.Join([]string{
				"2: eth0    inet 172.27.14.11/24 brd 172.27.14.255 scope global eth0\\ ...",
				"7: br-lan    inet 192.168.60.1/24 brd 192.168.60.255 scope global br-lan\\ ...",
			}, "\n"),
			ipRoute:   "default via 172.27.14.1 dev eth0",
			wantAddr:  map[string]string{"eth0": "172.27.14.11/24", "br-lan": "192.168.60.1/24"},
			wantGW:    "172.27.14.1",
			wantGWDev: "eth0",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output := wrapSections(
				[2]string{sectionIPAddr, test.ipAddr},
				[2]string{sectionIPRoute, test.ipRoute},
				[2]string{sectionIPNeigh, test.ipNeigh},
			)
			obs := ParseDetectOutput(models.ShellPOSIX, output)
			got := make(map[string]string)
			for _, iface := range obs.Interfaces {
				for _, address := range iface.addresses {
					got[iface.name] = address.address + "/" + strconv.Itoa(address.prefixLength)
				}
			}
			for name, want := range test.wantAddr {
				if got[name] != want {
					t.Errorf("网卡 %s 的地址 = %q，想要 %q", name, got[name], want)
				}
			}
			if obs.DefaultGateway != test.wantGW {
				t.Errorf("默认网关 = %q，想要 %q", obs.DefaultGateway, test.wantGW)
			}
			if obs.DefaultGatewayInterface != test.wantGWDev {
				t.Errorf("默认网关网卡 = %q，想要 %q", obs.DefaultGatewayInterface, test.wantGWDev)
			}
			if test.wantGWMAC != "" && obs.GatewayMACs[test.wantGW] != test.wantGWMAC {
				t.Errorf("网关硬件地址 = %q，想要 %q", obs.GatewayMACs[test.wantGW], test.wantGWMAC)
			}
		})
	}
}

func TestParseDetectOutputIfconfigSamples(t *testing.T) {
	tests := []struct {
		name         string
		raw          string
		wantAddr     map[string]string
		wantInactive []string
	}{
		{
			name: "群晖 net-tools 与 ovs_bond0",
			raw: strings.Join([]string{
				"ovs_bond0: flags=4163<UP,BROADCAST,RUNNING,MULTICAST>  mtu 1500",
				"        inet 192.168.50.240  netmask 255.255.255.0  broadcast 192.168.50.255",
				"docker0: flags=4099<UP,BROADCAST,MULTICAST>  mtu 1500",
				"        inet 172.17.0.1  netmask 255.255.0.0  broadcast 172.17.255.255",
				"docker_gwbridge: flags=4163<UP,BROADCAST,RUNNING,MULTICAST>  mtu 1500",
				"        inet 172.18.0.1  netmask 255.255.0.0  broadcast 172.18.255.255",
			}, "\n"),
			wantAddr: map[string]string{
				"ovs_bond0": "192.168.50.240/24",
				"docker0":   "172.17.0.1/16",
			},
		},
		{
			name: "busybox ifconfig",
			raw: strings.Join([]string{
				"eth0      Link encap:Ethernet  HWaddr 11:22:33:44:55:66",
				"          inet addr:192.168.60.10  Bcast:192.168.60.255  Mask:255.255.255.0",
				"lo        Link encap:Local Loopback",
				"          inet addr:127.0.0.1  Mask:255.0.0.0",
			}, "\n"),
			wantAddr: map[string]string{"eth0": "192.168.60.10/24"},
		},
		{
			name: "macOS 两块网卡与虚拟网卡",
			raw: strings.Join([]string{
				"en0: flags=8863<UP,BROADCAST,SMART,RUNNING,SIMPLEX,MULTICAST> mtu 1500",
				"\tinet 192.168.60.137 netmask 0xffffff00 broadcast 192.168.60.255",
				"en1: flags=8863<UP,BROADCAST,SMART,RUNNING,SIMPLEX,MULTICAST> mtu 1500",
				"\tinet 192.168.60.138 netmask 0xffffff00 broadcast 192.168.60.255",
				"utun8: flags=8051<UP,POINTOPOINT,RUNNING,MULTICAST> mtu 1380",
				"\tinet 100.90.176.28 --> 100.90.176.28 netmask 0xff000000",
				"en5: flags=8963<UP,BROADCAST,SMART,RUNNING,PROMISC,SIMPLEX,MULTICAST> mtu 1500",
				"\tstatus: inactive",
			}, "\n"),
			wantAddr: map[string]string{
				"en0":   "192.168.60.137/24",
				"en1":   "192.168.60.138/24",
				"utun8": "100.90.176.28/8",
			},
			wantInactive: []string{"en5"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			obs := ParseDetectOutput(models.ShellPOSIX, wrapSections([2]string{sectionIfconfig, test.raw}))
			got := make(map[string]string)
			for _, iface := range obs.Interfaces {
				for _, address := range iface.addresses {
					got[iface.name] = address.address + "/" + strconv.Itoa(address.prefixLength)
				}
			}
			for name, want := range test.wantAddr {
				if got[name] != want {
					t.Errorf("网卡 %s 的地址 = %q，想要 %q", name, got[name], want)
				}
			}
			for _, name := range test.wantInactive {
				found := false
				for _, iface := range obs.Interfaces {
					if iface.name == name {
						found = true
						if !iface.inactive {
							t.Errorf("网卡 %s 应标记为未连接", name)
						}
					}
				}
				if !found {
					t.Errorf("没有解析到网卡 %s", name)
				}
			}
		})
	}
}

func TestParseDetectOutputRouteAndArpSamples(t *testing.T) {
	macOSRoute := strings.Join([]string{
		"Routing tables",
		"",
		"Internet:",
		"Destination        Gateway            Flags           Netif Expire",
		"default            172.26.200.1       UGSc              en0",
		"172.18.200/24      link#14            UCS               en0      !",
	}, "\n")
	macOSArp := "? (192.168.60.1) at 2:0:5e:5:0:39 on en0 ifscope [ethernet]"
	output := wrapSections(
		[2]string{sectionRoute, macOSRoute},
		[2]string{sectionArp, macOSArp},
	)
	obs := ParseDetectOutput(models.ShellPOSIX, output)
	if obs.DefaultGateway != "172.26.200.1" || obs.DefaultGatewayInterface != "en0" {
		t.Fatalf("macOS 默认路由 = %q/%q，想要 172.26.200.1/en0", obs.DefaultGateway, obs.DefaultGatewayInterface)
	}
	if want := "02:00:5e:05:00:39"; obs.GatewayMACs["192.168.60.1"] != want {
		t.Errorf("macOS 网关硬件地址 = %q，想要 %q（需要补齐省略的前导零）", obs.GatewayMACs["192.168.60.1"], want)
	}

	linuxRoute := strings.Join([]string{
		"Kernel IP routing table",
		"Destination     Gateway         Genmask         Flags Metric Ref    Use Iface",
		"0.0.0.0         172.25.65.1    0.0.0.0         UG    0      0        0 eth0",
		"172.25.65.0     0.0.0.0        255.255.255.0   U     0      0        0 eth0",
	}, "\n")
	linuxArp := "? (172.25.65.1) at 3c:84:6a:12:34:56 [ether] ON eth0"
	output = wrapSections(
		[2]string{sectionRoute, linuxRoute},
		[2]string{sectionArp, linuxArp},
	)
	obs = ParseDetectOutput(models.ShellPOSIX, output)
	if obs.DefaultGateway != "172.25.65.1" || obs.DefaultGatewayInterface != "eth0" {
		t.Fatalf("Linux netstat 默认路由 = %q/%q，想要 172.25.65.1/eth0", obs.DefaultGateway, obs.DefaultGatewayInterface)
	}
	if obs.GatewayMACs["172.25.65.1"] != "3c:84:6a:12:34:56" {
		t.Errorf("Linux 网关硬件地址 = %q", obs.GatewayMACs["172.25.65.1"])
	}

	busyboxRoute := strings.Join([]string{
		"Kernel IP routing table",
		"Destination     Gateway         Genmask         Flags Metric Ref    Use Iface",
		"default         192.168.50.1    0.0.0.0         UG    0      0        0 br-lan",
	}, "\n")
	obs = ParseDetectOutput(models.ShellPOSIX, wrapSections([2]string{sectionRoute, busyboxRoute}))
	if obs.DefaultGateway != "192.168.50.1" || obs.DefaultGatewayInterface != "br-lan" {
		t.Fatalf("busybox route 默认路由 = %q/%q，想要 192.168.50.1/br-lan", obs.DefaultGateway, obs.DefaultGatewayInterface)
	}
}

func TestParseDetectOutputWindowsStructuredLines(t *testing.T) {
	raw := strings.Join([]string{
		"ADDR|12|以太网|192.168.60.235|24|Realtek PCIe GbE Family Controller",
		"ADDR|44|wt0|100.90.212.206|16|NetBird Tunneler",
		"ADDR|32|vEthernet (WSL)|172.29.32.1|20|WSL Hyper-V Virtual Adapter",
		"ADDR|18|Loopback Pseudo-Interface 1|127.0.0.1|8|Software Loopback Interface 1",
		"ADDR|20|本地连接* 3|169.254.88.7|24|Microsoft Wi-Fi Direct Virtual Adapter",
	}, "\n")
	output := wrapSections(
		[2]string{sectionWinAddr, raw},
		[2]string{sectionWinRoute, "GW|以太网|192.168.60.1"},
		[2]string{sectionWinNeigh, "MAC|192.168.60.1|02-00-5E-05-00-39"},
	)
	obs := ParseDetectOutput(models.ShellPowerShell, output)
	got := map[string]string{}
	for _, iface := range obs.Interfaces {
		if iface.name == "以太网" && iface.index != "12" {
			t.Errorf("以太网接口序号 = %q，想要 12", iface.index)
		}
		for _, address := range iface.addresses {
			got[iface.name] = address.address
		}
	}
	if got["以太网"] != "192.168.60.235" || got["wt0"] != "100.90.212.206" {
		t.Errorf("Windows 地址解析结果 = %#v", got)
	}
	if obs.DefaultGateway != "192.168.60.1" || obs.DefaultGatewayInterface != "以太网" {
		t.Errorf("Windows 默认路由 = %q/%q", obs.DefaultGateway, obs.DefaultGatewayInterface)
	}
	if want := "02:00:5e:05:00:39"; obs.GatewayMACs["192.168.60.1"] != want {
		t.Errorf("Windows 网关硬件地址 = %q，想要 %q", obs.GatewayMACs["192.168.60.1"], want)
	}
}

func TestNormalizeMAC(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"2:0:5e:5:0:39", "02:00:5e:05:00:39"},
		{"02-00-5E-05-00-39", "02:00:5e:05:00:39"},
		{"02.00.5e.3b.49.76", "02:00:5e:3b:49:76"},
		{"not-a-mac", ""},
	}
	for _, test := range tests {
		if got := NormalizeMAC(test.input); got != test.want {
			t.Errorf("NormalizeMAC(%q) = %q，想要 %q", test.input, got, test.want)
		}
	}
}

// itoa 避免在测试里额外导入 strconv。
func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}
