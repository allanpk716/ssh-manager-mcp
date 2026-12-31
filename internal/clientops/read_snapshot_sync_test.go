package clientops

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"ssh-manager-mcp/internal/mcpserver"
)

// TestSnapshotRevisionSyncerStopsAfterQuarantine 设备码被权威端拒绝后，进
// 程级隔离标志会让读工具调用前同步立即停止，不再发任何自动请求。
func TestSnapshotRevisionSyncerStopsAfterQuarantine(t *testing.T) {
	ResetCacheQuarantineForTest()
	t.Cleanup(ResetCacheQuarantineForTest)
	cacheQuarantinedFlag.Store(true)

	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)

	cacheDir := t.TempDir()
	t.Setenv("SSHMGR_CACHE_DIR", cacheDir)
	if err := WriteCacheCred(&CacheCred{
		URL: server.URL, Token: "device-code", Pin: mcpserver.SPKIFingerprint(server.Certificate()),
	}); err != nil {
		t.Fatal(err)
	}
	syncer := NewSnapshotRevisionSyncerFor("", true)
	syncer.SyncBeforeRead(context.Background(), fixedRefresher{revision: 1})

	if got := requests.Load(); got != 0 {
		t.Fatalf("隔离后的读工具同步请求数 = %d，应为 0", got)
	}
}

// TestSyncBeforeReadDoesNotWaitForBusyPoller：后台轮询卡在连不上的中心机时，
// 读工具不能跟着等到它超时。
func TestSyncBeforeReadDoesNotWaitForBusyPoller(t *testing.T) {
	s := NewSnapshotRevisionSyncerFor("", true)
	s.syncSlot <- struct{}{} // 模拟后台轮询正占用同步
	start := time.Now()
	s.SyncBeforeRead(context.Background(), busyTestRefresher{})
	if took := time.Since(start); took > 4*time.Second {
		t.Fatalf("SyncBeforeRead waited %s", took)
	}
	start = time.Now()
	s.SyncBeforeRead(context.Background(), busyTestRefresher{})
	if took := time.Since(start); took > time.Second {
		t.Fatalf("second call must back off, waited %s", took)
	}
}

type busyTestRefresher struct{}

func (busyTestRefresher) CurrentRevision() int64 { return 0 }
func (busyTestRefresher) ReloadNow()             {}
