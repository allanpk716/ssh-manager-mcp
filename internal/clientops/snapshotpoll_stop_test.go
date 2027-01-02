package clientops

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ssh-manager-mcp/internal/mcpserver"
)

func TestSnapshotPollerStopWaitsForSoftwareInventoryCollector(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("SSHMGR_CACHE_DIR", cacheDir)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]int64{"snapshot_revision": 7})
	}))
	defer srv.Close()
	pin := mcpserver.SPKIFingerprint(srv.Certificate())
	blob, err := json.Marshal(CacheCred{URL: srv.URL, Token: "devcode", Pin: pin})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "cache.auth.json"), blob, 0o600); err != nil {
		t.Fatal(err)
	}

	collectStarted := make(chan struct{})
	collectRelease := make(chan struct{})
	stop := StartSnapshotPoller(SnapshotPollerConfig{
		Interval:  15 * time.Millisecond,
		Refresher: fixedRefresher{revision: 7},
		SoftwareInventoryCollect: func() {
			close(collectStarted)
			<-collectRelease
		},
	})
	defer stop()
	select {
	case <-collectStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("软件清单采集没有开始")
	}

	stopReturned := make(chan struct{})
	go func() {
		stop()
		close(stopReturned)
	}()
	select {
	case <-stopReturned:
		t.Fatal("停止函数必须等正在执行的软件清单采集结束")
	case <-time.After(50 * time.Millisecond):
	}
	close(collectRelease)
	select {
	case <-stopReturned:
	case <-time.After(2 * time.Second):
		t.Fatal("停止函数在采集结束后没有返回")
	}
}
