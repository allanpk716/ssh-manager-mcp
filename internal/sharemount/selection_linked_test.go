package sharemount

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

func TestSelectCandidateUsesLinkedNetworkAndMeasuredDuration(t *testing.T) {
	st := newShareMountLinkStore(t)
	_, provider, server := shareMountLinkDevices(t, st)
	service := &Service{
		Store: st,
		RemoteExec: func(context.Context, *models.Server, RemoteExecRequest) (RemoteExecResult, error) {
			return RemoteExecResult{Stdout: strings.Join([]string{
				"SSHMGR-PROBE 0 ok 100",
				"SSHMGR-PROBE 1 ok 5",
			}, "\n")}, nil
		},
	}

	selection, err := service.selectCandidate(context.Background(), server, &models.SharedStorage{DeviceName: provider.Name})
	if err != nil {
		t.Fatal(err)
	}
	if len(selection.Reachable) != 2 {
		t.Fatalf("reachable candidates = %+v", selection.Reachable)
	}
	if selection.Reachable[0].Network != "家A局域网" || selection.Reachable[0].Physical ||
		selection.Reachable[1].Network != "公司局域网" {
		t.Fatalf("measured duration must put the faster linked network first: %+v", selection.Reachable)
	}
}

func TestSelectCandidateWithoutLinkDirectionDoesNotProbe(t *testing.T) {
	st := newShareMountLinkStore(t)
	_, provider, server := shareMountLinkDevices(t, st)
	if err := st.RemoveNetworkLink("公司局域网", "家A局域网", store.WriteSource{}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RemoveNetworkMembership(provider.Name, "公司局域网"); err != nil {
		t.Fatal(err)
	}
	service := &Service{Store: st, RemoteExec: func(context.Context, *models.Server, RemoteExecRequest) (RemoteExecResult, error) {
		t.Fatal("without a usable link no probe command should run")
		return RemoteExecResult{}, nil
	}}

	_, err := service.selectCandidate(context.Background(), server, &models.SharedStorage{DeviceName: provider.Name})
	var selectionFailure *SelectionFailure
	if err == nil || !strings.Contains(err.Error(), "没有已知线路") ||
		!errors.As(err, &selectionFailure) {
		t.Fatalf("missing direction must explain that there is no known route: %v", err)
	}
}

// TestSelectCandidateIgnoresServerLoginAddress: 共享存储选址只看登记网络
// 成员，不把服务器条目的登录地址当成候选项。
func TestSelectCandidateIgnoresServerLoginAddress(t *testing.T) {
	st := newShareMountLinkStore(t)
	_, provider, server := shareMountLinkDevices(t, st)
	if err := st.RemoveNetworkLink("公司局域网", "家A局域网", store.WriteSource{}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RemoveNetworkMembership(provider.Name, "家A局域网"); err != nil {
		t.Fatal(err)
	}
	server.Host = "198.51.100.99"
	var probedCommand string
	service := &Service{
		Store: st,
		RemoteExec: func(_ context.Context, _ *models.Server, request RemoteExecRequest) (RemoteExecResult, error) {
			probedCommand = request.Command
			return RemoteExecResult{Stdout: "SSHMGR-PROBE 0 ok 50"}, nil
		},
	}

	selection, err := service.selectCandidate(context.Background(), server, &models.SharedStorage{DeviceName: provider.Name})
	if err != nil {
		t.Fatal(err)
	}
	if len(selection.Reachable) != 1 || selection.Reachable[0].Network != "公司局域网" {
		t.Fatalf("共享存储只应选登记网络里的候选：%+v", selection.Reachable)
	}
	if strings.Contains(probedCommand, server.Host) {
		t.Fatalf("共享存储选址不应探测服务器条目的登录地址：%s", probedCommand)
	}
}

func newShareMountLinkStore(t *testing.T) *store.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store.db")
	key, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(path, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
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
	return st
}

func shareMountLinkDevices(t *testing.T, st *store.Store) (*models.Device, *models.Device, *models.Server) {
	t.Helper()
	target, err := st.AddDevice("目标服务器", "", "")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := st.AddDevice("网络硬盘", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership(provider.Name, "公司局域网", "192.0.2.20"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership(provider.Name, "家A局域网", "192.0.2.21"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership(target.Name, "公司局域网", "192.0.2.10"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkLink("公司局域网", "家A局域网", "专线", store.WriteSource{}); err != nil {
		t.Fatal(err)
	}
	return target, provider, &models.Server{
		ID: "server-target", Name: "目标服务器", Port: 22, User: "u",
		AuthMethod: models.AuthPassword, DeviceID: target.ID, ShellType: models.ShellPOSIX,
	}
}
