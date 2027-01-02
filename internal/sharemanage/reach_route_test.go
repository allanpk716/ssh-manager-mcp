package sharemanage

import (
	"crypto/rand"
	"path/filepath"
	"testing"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/sharereach"
	"ssh-manager-mcp/internal/store"
)

func newReachRouteTestStore(t *testing.T) *store.Store {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "share.db"), key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestReachCandidatesNewAddressUsesServerLAN(t *testing.T) {
	st := newReachRouteTestStore(t)
	if _, err := st.AddSite("家A", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "家A局域网", Type: models.NetworkPhysical, SiteName: "家A", NetworkRange: "192.168.1.0/24",
	}); err != nil {
		t.Fatal(err)
	}
	device, err := st.AddDevice("服务器设备", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership(device.Name, "家A局域网", "192.168.1.20"); err != nil {
		t.Fatal(err)
	}
	serverID, err := st.AddServer(&models.Server{
		Name: "linux-web", Host: "192.168.1.20", Port: 22, User: "root",
		DeviceID: device.ID, ShellType: models.ShellPOSIX,
	})
	if err != nil {
		t.Fatal(err)
	}
	server, err := st.GetServer(serverID)
	if err != nil {
		t.Fatal(err)
	}
	candidates, err := reachCandidates(st, server, nil, nil, "192.168.1.30")
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].Route != sharereach.RouteSameLAN ||
		candidates[0].NetworkName != "家A局域网" {
		t.Fatalf("新地址落在服务器自己的局域网时应判为走局域网：%+v", candidates)
	}
	outside, err := reachCandidates(st, server, nil, nil, "203.0.113.30")
	if err != nil {
		t.Fatal(err)
	}
	if len(outside) != 1 || outside[0].Route != sharereach.RouteNone {
		t.Fatalf("不在任何已登记网段里的新地址不应猜线路：%+v", outside)
	}
}
