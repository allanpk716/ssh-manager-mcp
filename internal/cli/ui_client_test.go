package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"ssh-manager-mcp/internal/mcpserver"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
	"ssh-manager-mcp/internal/webuiops"
)

func TestUIClientSyncUsesCachePullPathOverPinnedTLS(t *testing.T) {
	cacheDir := t.TempDir()
	keyPath := filepath.Join(t.TempDir(), "cache-dek.key")
	userDir := t.TempDir()
	t.Setenv("SSHMGR_CONFIG_ROOT", userDir)
	t.Setenv("SSHMGR_CACHE_DIR", cacheDir)
	t.Setenv("SSHMGR_CACHE_DEK", keyPath)

	snapshot := &store.Snapshot{
		Version: 1, SnapshotRevision: 77, RecommendedVersion: "1.2.0",
		Servers: []store.SnapshotServer{
			{ID: "one", Name: "一"}, {ID: "two", Name: "二"},
		},
		Profiles: []store.SnapshotProfile{{ID: "profile-id", Name: "团队"}},
	}
	body, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/snapshot" || r.Header.Get("Authorization") != "Bearer device-code" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("X-Sshmgr-Snapshot-Scope", "profile")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	pin := mcpserver.SPKIFingerprint(server.Certificate())
	credential := `{"url":"` + server.URL + `","token":"device-code","pin":"` + pin + `"}`
	if err := os.WriteFile(filepath.Join(cacheDir, "cache.auth.json"), []byte(credential), 0o600); err != nil {
		t.Fatal(err)
	}

	source := webuiops.ClientPageStoreWithUpdates(nil, uiClientPull)
	status, err := source.SyncClient("", "127.0.0.1")
	if err != nil {
		t.Fatalf("Web UI 立即同步失败：%v", err)
	}
	if status.SnapshotRevision != 77 || status.ServerCount != 2 || status.Profile != "团队" {
		t.Fatalf("同步后的状态不符：%+v", status)
	}
	for _, name := range []string{"cache.bin", "cache.meta.json", "cache-audit.log"} {
		if _, statErr := os.Stat(filepath.Join(cacheDir, name)); statErr != nil {
			t.Fatalf("同步后缺少 %s：%v", name, statErr)
		}
	}
	audit, err := os.ReadFile(filepath.Join(cacheDir, "cache-audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(audit), `"action":"cache.pull"`) ||
		!strings.Contains(string(audit), `"source":"web_ui"`) {
		t.Fatalf("立即同步审计行不符：%s", audit)
	}

	wrongPin := "sha256:" + strings.Repeat("0", 64)
	wrongCredential := `{"url":"` + server.URL + `","token":"device-code","pin":"` + wrongPin + `"}`
	if err := os.WriteFile(filepath.Join(cacheDir, "cache.auth.json"), []byte(wrongCredential), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = source.SyncClient("", "127.0.0.1")
	var syncErr *webui.OpsClientSyncError
	if !errors.As(err, &syncErr) || syncErr.Kind != "certificate_fingerprint" {
		t.Fatalf("证书公钥指纹不符应按分类返回，实际：%v", err)
	}
}

// TestUIClientSyncRevokedDeviceDestroysCache 验证网页「立即同步」直接走
// DoPull：设备码被中心机移除后，同步返回设备码已移除分类并销毁本机副本。
func TestUIClientSyncRevokedDeviceDestroysCache(t *testing.T) {
	cacheDir := t.TempDir()
	keyPath := filepath.Join(t.TempDir(), "cache-dek.key")
	userDir := t.TempDir()
	t.Setenv("SSHMGR_CONFIG_ROOT", userDir)
	t.Setenv("SSHMGR_CACHE_DIR", cacheDir)
	t.Setenv("SSHMGR_CACHE_DEK", keyPath)

	snapshot := &store.Snapshot{
		Version: 1, SnapshotRevision: 12,
		Servers:  []store.SnapshotServer{{ID: "one", Name: "一"}},
		Profiles: []store.SnapshotProfile{{ID: "profile-id", Name: "团队"}},
	}
	body, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var revoked atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if revoked.Load() || r.URL.Path != "/snapshot" || r.Header.Get("Authorization") != "Bearer device-code" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("X-Sshmgr-Snapshot-Scope", "profile")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	pin := mcpserver.SPKIFingerprint(server.Certificate())
	credential := `{"url":"` + server.URL + `","token":"device-code","pin":"` + pin + `"}`
	if err := os.WriteFile(filepath.Join(cacheDir, "cache.auth.json"), []byte(credential), 0o600); err != nil {
		t.Fatal(err)
	}

	source := webuiops.ClientPageStoreWithUpdates(nil, uiClientPull)
	if _, err := source.SyncClient("", "127.0.0.1"); err != nil {
		t.Fatalf("移除前立即同步失败：%v", err)
	}
	revoked.Store(true)
	_, err = source.SyncClient("", "127.0.0.1")
	var syncErr *webui.OpsClientSyncError
	if !errors.As(err, &syncErr) || syncErr.Kind != "device_code_revoked" {
		t.Fatalf("设备码被移除后立即同步应返回设备码已移除分类，实际：%v", err)
	}
	if _, statErr := os.Stat(filepath.Join(cacheDir, "cache.bin")); !os.IsNotExist(statErr) {
		t.Fatalf("设备码被移除后本机缓存副本应被销毁，stat 错误：%v", statErr)
	}
}
