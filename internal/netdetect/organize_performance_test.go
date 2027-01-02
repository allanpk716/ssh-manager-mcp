package netdetect

import (
	"context"
	"fmt"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
)

func TestOrganizeFinishesTwentyMachinesWithinBudget(t *testing.T) {
	st := newNetDetectTestStore(t)
	for _, siteName := range []string{"一号机房", "二号机房"} {
		if _, err := st.AddSite(siteName, ""); err != nil {
			t.Fatal(err)
		}
	}
	networks := []struct {
		name string
		site string
		cidr string
		base string
	}{
		{"一号局域网", "一号机房", "10.10.0.0/24", "10.10.0."},
		{"二号局域网", "二号机房", "10.20.0.0/24", "10.20.0."},
	}
	for _, network := range networks {
		if _, err := st.AddNetwork(models.Network{
			Name: network.name, Type: models.NetworkPhysical,
			SiteName: network.site, NetworkRange: network.cidr,
		}); err != nil {
			t.Fatal(err)
		}
	}

	remoteOutputs := make(map[string]string, 20)
	unreachable := make(map[string]bool, 3)
	for networkIndex, network := range networks {
		for machineIndex := 0; machineIndex < 10; machineIndex++ {
			deviceName := fmt.Sprintf("machine-%02d", networkIndex*10+machineIndex+1)
			_, server := addDetectServer(t, st, deviceName, deviceName+"-a", models.ShellPOSIX)
			address := fmt.Sprintf("%s%d", network.base, machineIndex+2)
			if _, err := st.AddNetworkMembership(deviceName, network.name, address); err != nil {
				t.Fatal(err)
			}
			if machineIndex < 3 && networkIndex == 0 {
				unreachable[server.ID] = true
				continue
			}
			remoteOutputs[server.ID] = performanceDetectOutput(address)
		}
	}

	view := loadTestView(t, st)
	options := OrganizeOptions{
		View: view, Store: st,
		LocalRun: noLocalDetectOutput,
		RemoteRun: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			if unreachable[server.ID] {
				time.Sleep(time.Second)
				return "", fmt.Errorf("连接失败：超时")
			}
			time.Sleep(50 * time.Millisecond)
			return remoteOutputs[server.ID], nil
		},
		LinkRemoteProbe: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			time.Sleep(50 * time.Millisecond)
			return "SSHMGR-PROBE 0 ok 1\n", nil
		},
		Concurrency: 5, Timeout: time.Second, LinkTimeout: time.Second,
	}

	startedAt := time.Now()
	report, err := Organize(t.Context(), options)
	if err != nil {
		t.Fatalf("自动整理失败：%v", err)
	}
	elapsed := time.Since(startedAt)
	if elapsed >= 3*time.Second {
		t.Fatalf("20 台机器（3 台超时）耗时 %s，超过 3 秒", elapsed)
	}
	if report.Summary.TotalDevices != 20 || report.Summary.UnreachableDevices != 3 {
		t.Fatalf("识别摘要 = %+v，想要 20 台机器且 3 台连不上", report.Summary)
	}
}

func performanceDetectOutput(address string) string {
	return wrapSections(
		[2]string{sectionIPAddr, "2: eth0    inet " + address + "/24 brd 10.0.0.255 scope global eth0"},
		[2]string{sectionIPRoute, "default via " + defaultGatewayForAddress(address) + " dev eth0"},
		[2]string{sectionIPNeigh, defaultGatewayForAddress(address) + " dev eth0 lladdr 12:34:56:78:9a:bc REACHABLE"},
	)
}

func defaultGatewayForAddress(address string) string {
	if len(address) >= len("10.20.0.") && address[:len("10.20.0.")] == "10.20.0." {
		return "10.20.0.1"
	}
	return "10.10.0.1"
}
