package clientops

import (
	"encoding/json"
	"os"
	"path/filepath"

	"bytes"
	"context"
	"net/http"
	"testing"

	"ssh-manager-mcp/internal/mcpserver"
)

type autoUpdatePollRefresher struct {
	mcpserver.CacheRefresher
}

func TestSnapshotPollerTriggersAutoUpdateOnlyAfterSuccessfulSync(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("SSHMGR_CACHE_DIR", cacheDir)
	blob, err := json.Marshal(CacheCred{URL: "https://authority.invalid", Token: "devcode", Pin: "sha256:aa"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "cache.auth.json"), blob, 0o600); err != nil {
		t.Fatal(err)
	}
	var triggered int
	poller := &snapshotPoller{cfg: SnapshotPollerConfig{
		Instance:  "laptop",
		Refresher: autoUpdatePollRefresher{},
		RevisionSyncer: &fakeRevisionSyncer{
			err: errNoPullCredential,
			autoUpdate: func() {
				triggered++
			},
		},
	}, logw: &bytes.Buffer{}, stopC: make(chan struct{})}
	if poller.round() != true {
		t.Fatal("poller should continue after a sync failure")
	}
	if triggered != 0 {
		t.Fatalf("failed sync must not trigger automatic update, got %d", triggered)
	}

	poller.cfg.RevisionSyncer = &fakeRevisionSyncer{autoUpdate: func() { triggered++ }}
	if poller.round() != true {
		t.Fatal("successful poll should continue")
	}
	if triggered != 1 {
		t.Fatalf("successful sync must trigger automatic update once, got %d", triggered)
	}
}

type fakeRevisionSyncer struct {
	err        error
	autoUpdate func()
}

func (s *fakeRevisionSyncer) SyncBeforeRead(context.Context, mcpserver.CacheRefresher) {}

func (s *fakeRevisionSyncer) syncForPoll(context.Context, mcpserver.CacheRefresher) error {
	if s.err != nil {
		return s.err
	}
	if s.autoUpdate != nil {
		s.autoUpdate()
	}
	return nil
}

func TestAuthorityRequestHeadersCarryWhitelistedUpdateStatus(t *testing.T) {
	SetUpdateStatusProvider(nil)
	t.Cleanup(func() { SetUpdateStatusProvider(nil) })
	req, err := http.NewRequest(http.MethodGet, "https://example.invalid/snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	setAuthorityRequestHeaders(req, "device-code")
	if got := req.Header.Get("X-Sshmgr-Update-Status"); got != "none" {
		t.Fatalf("a new client without failure must report none, got %q", got)
	}

	SetUpdateStatusProvider(func() string { return "download_failed" })
	req, err = http.NewRequest(http.MethodGet, "https://example.invalid/snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	setAuthorityRequestHeaders(req, "device-code")
	if got := req.Header.Get("X-Sshmgr-Update-Status"); got != "download_failed" {
		t.Fatalf("update status header = %q", got)
	}

	SetUpdateStatusProvider(func() string { return "owner says everything is fine" })
	req, err = http.NewRequest(http.MethodGet, "https://example.invalid/snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	setAuthorityRequestHeaders(req, "device-code")
	if got := req.Header.Get("X-Sshmgr-Update-Status"); got != "none" {
		t.Fatalf("unknown status must be dropped and reported as none, got %q", got)
	}

	SetUpdateStatusProvider(func() string { return "" })
	req, err = http.NewRequest(http.MethodGet, "https://example.invalid/snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	setAuthorityRequestHeaders(req, "device-code")
	if got := req.Header.Get("X-Sshmgr-Update-Status"); got != "none" {
		t.Fatalf("an empty status must be reported as none, got %q", got)
	}
}
