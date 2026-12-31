package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"ssh-manager-mcp/internal/clientops"
	"ssh-manager-mcp/internal/mcpserver"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

// newBrokerWithReadSyncer 构建带读工具调用前快照同步的缓存桥。这里不启动
// 后台轮询，测试完全由工具调用驱动。
func (fx *cacheFwdFixture) newBrokerWithReadSyncer(
	t *testing.T, snap *store.Snapshot, reload func() (*store.Snapshot, bool, error),
	syncer mcpserver.SnapshotReadSyncer,
) *mcp.ClientSession {
	sess, _ := fx.newBrokerWithReadSyncerAndRefresher(t, snap, reload, syncer)
	return sess
}

func (fx *cacheFwdFixture) newBrokerWithReadSyncerAndRefresher(
	t *testing.T, snap *store.Snapshot, reload func() (*store.Snapshot, bool, error),
	syncer mcpserver.SnapshotReadSyncer,
) (*mcp.ClientSession, mcpserver.CacheRefresher) {
	t.Helper()
	srv, tunnels, tasks, refresher, cleanup, err := mcpserver.NewCacheBrokerWithReadSyncerAndDeliveryRecorder(
		fx.projToken, snap, filepath.Join(t.TempDir(), "audit.log"), reload,
		clientops.ForwardingHostKeys(mustForwarder(t, fx.cred)), "laptop", nil, nil,
		syncer, nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	t.Cleanup(func() { tunnels.CloseAll(); tasks.CloseAll() })
	return attachMCPClient(t, srv), refresher
}

// TestSnapshotReadSyncE2E_NewSecretVisibleOnFirstList 覆盖新增机密项后的
// 第一次 list_secrets：读工具先同步快照，再解析本次输出，机密项立即可见，
// 变更提示出现在同一份结果里且第二次不重复。
func TestSnapshotReadSyncE2E_NewSecretVisibleOnFirstList(t *testing.T) {
	fx := newCacheFwdFixture(t)
	setUpPollableCache(t, fx)

	snap, err := clientops.LoadCacheSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	rel := clientops.NewCacheReloader(30 * time.Minute)
	syncer := clientops.NewSnapshotRevisionSyncerFor("", true)
	syncer.SetLogOutput(io.Discard)
	sess := fx.newBrokerWithReadSyncer(t, snap, rel.Check, syncer)

	before, err := fx.serve.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.serve.AddSecret("DB_PASSWORD", "数据库密码", []byte("secret-value"), store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := fx.serve.AllowSecrets([]string{"DB_PASSWORD"}, []string{"target"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	after, err := fx.serve.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}

	texts := callToolTexts(t, sess, "list_secrets", map[string]any{})
	wantHint := fmt.Sprintf("权威端配置已更新（修订号 %d → %d）：新增机密项 DB_PASSWORD", before, after)
	if len(texts) != 2 || texts[0] != wantHint || !strings.Contains(texts[1], "DB_PASSWORD") {
		t.Fatalf("新增机密项后的第一次 list_secrets = %#v，应为提示 %q 加机密项列表", texts, wantHint)
	}
	again := callToolTexts(t, sess, "list_secrets", map[string]any{})
	if len(again) != 1 || !strings.Contains(again[0], "DB_PASSWORD") || strings.Contains(again[0], "权威端配置已更新") {
		t.Fatalf("第二次 list_secrets 不应重复提示：%#v", again)
	}
}

// TestSnapshotReadSyncE2E_RevokedGrantInvisibleOnFirstList 覆盖撤销服务器授
// 权后的第一次 list_servers：工具先热加载新快照，再按新权限输出。
func TestSnapshotReadSyncE2E_RevokedGrantInvisibleOnFirstList(t *testing.T) {
	fx := newCacheFwdFixture(t)
	setUpPollableCache(t, fx)

	snap, err := clientops.LoadCacheSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	rel := clientops.NewCacheReloader(30 * time.Minute)
	syncer := clientops.NewSnapshotRevisionSyncerFor("", true)
	syncer.SetLogOutput(io.Discard)
	sess := fx.newBrokerWithReadSyncer(t, snap, rel.Check, syncer)

	before, err := fx.serve.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := fx.serve.SyncServers(fx.profID, nil); err != nil {
		t.Fatal(err)
	}
	after, err := fx.serve.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}

	texts := callToolTexts(t, sess, "list_servers", map[string]any{})
	wantHint := fmt.Sprintf("权威端配置已更新（修订号 %d → %d）：不能再用服务器 target（已删除，或权限已收回）", before, after)
	if len(texts) != 2 || texts[0] != wantHint || strings.Contains(texts[1], `"name":"target"`) {
		t.Fatalf("撤销授权后的第一次 list_servers = %#v，应为提示 %q 且不包含 target", texts, wantHint)
	}
}

// TestSnapshotReadSyncE2E_AuthorityUnreachableReturnsQuickly 核对请求被限制
// 在 2 秒内失败；失败后的 60 秒退避让下一次读工具调用不再等待，并继续返回
// 旧快照。
func TestSnapshotReadSyncE2E_AuthorityUnreachableReturnsQuickly(t *testing.T) {
	fx := newCacheFwdFixture(t)
	setUpPollableCache(t, fx)

	snap, err := clientops.LoadCacheSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	var versionCalls atomic.Int32
	delayed := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		versionCalls.Add(1)
		select {
		case <-r.Context().Done():
			return
		case <-time.After(5 * time.Second):
		}
		w.Header().Set("Date", time.Now().UTC().Format(http.TimeFormat))
		_ = json.NewEncoder(w).Encode(struct {
			SnapshotRevision int64 `json:"snapshot_revision"`
		}{SnapshotRevision: snap.SnapshotRevision})
	}))
	t.Cleanup(delayed.Close)
	cred := fx.cred
	cred.URL = delayed.URL
	cred.Pin = mcpserver.SPKIFingerprint(delayed.Certificate())
	if err := clientops.WriteCacheCred(&cred); err != nil {
		t.Fatal(err)
	}

	rel := clientops.NewCacheReloader(30 * time.Minute)
	syncer := clientops.NewSnapshotRevisionSyncerFor("", true)
	syncer.SetLogOutput(io.Discard)
	sess := fx.newBrokerWithReadSyncer(t, snap, rel.Check, syncer)

	start := time.Now()
	texts := callToolTexts(t, sess, "list_servers", map[string]any{})
	firstElapsed := time.Since(start)
	if firstElapsed >= 3*time.Second {
		t.Fatalf("权威端不可达时第一次 list_servers 用时 %s，应小于 3 秒", firstElapsed)
	}
	if len(texts) != 1 || !strings.Contains(texts[0], `"name":"target"`) {
		t.Fatalf("权威端不可达时应用旧快照返回 target：%#v", texts)
	}
	if got := versionCalls.Load(); got != 1 {
		t.Fatalf("第一次核对请求数 = %d，应为 1", got)
	}

	start = time.Now()
	texts = callToolTexts(t, sess, "list_servers", map[string]any{})
	secondElapsed := time.Since(start)
	if secondElapsed >= 500*time.Millisecond {
		t.Fatalf("失败退避后的第二次 list_servers 用时 %s，应小于 500 毫秒", secondElapsed)
	}
	if got := versionCalls.Load(); got != 1 {
		t.Fatalf("失败退避后的核对请求数 = %d，应保持 1", got)
	}
	if len(texts) != 1 || !strings.Contains(texts[0], `"name":"target"`) {
		t.Fatalf("失败退避后仍应用旧快照返回 target：%#v", texts)
	}
}

// TestSnapshotReadSyncE2E_ConcurrentCallsMakeOneRequest 同时到达的多个读工具
// 调用合并成一次修订号核对。
func TestSnapshotReadSyncE2E_ConcurrentCallsMakeOneRequest(t *testing.T) {
	fx := newCacheFwdFixture(t)
	setUpPollableCache(t, fx)

	snap, err := clientops.LoadCacheSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	rel := clientops.NewCacheReloader(30 * time.Minute)
	syncer := clientops.NewSnapshotRevisionSyncerFor("", true)
	syncer.SetLogOutput(io.Discard)
	sess := fx.newBrokerWithReadSyncer(t, snap, rel.Check, syncer)

	const calls = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([][]string, calls)
	errs := make([]error, calls)
	for i := 0; i < calls; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
				Name: "list_servers", Arguments: map[string]any{},
			})
			if err != nil {
				errs[index] = err
				return
			}
			for _, content := range res.Content {
				if text, ok := content.(*mcp.TextContent); ok {
					results[index] = append(results[index], text.Text)
				}
			}
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("并发调用 %d 失败：%v", i, err)
		}
		if len(results[i]) != 1 || !strings.Contains(results[i][0], `"name":"target"`) {
			t.Fatalf("并发调用 %d 的结果 = %#v，应返回旧快照中的 target", i, results[i])
		}
	}
	if got := fx.versionCount(); got != 1 {
		t.Fatalf("并发读工具触发的修订号请求数 = %d，应为 1", got)
	}
}

// TestSnapshotReadSyncE2E_BackgroundAndReadShareOneDownload 后台轮询先完成
// 同步后，读工具调用复用 5 秒成功窗口，不再重复查询，也不会重复下载。
func TestSnapshotReadSyncE2E_BackgroundAndReadShareOneDownload(t *testing.T) {
	fx := newCacheFwdFixture(t)
	setUpPollableCache(t, fx)

	snap, err := clientops.LoadCacheSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	rel := clientops.NewCacheReloader(30 * time.Minute)
	syncer := clientops.NewSnapshotRevisionSyncerFor("", true)
	syncer.SetLogOutput(io.Discard)
	sess, refresher := fx.newBrokerWithReadSyncerAndRefresher(t, snap, rel.Check, syncer)

	boxID, err := fx.serve.AddServer(&models.Server{
		Name: "sync-box", Host: "192.0.2.70", Port: 22, User: "u", AuthMethod: models.AuthPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.serve.GrantServers(fx.profID, []string{boxID}); err != nil {
		t.Fatal(err)
	}
	stop := clientops.StartSnapshotPoller(clientops.SnapshotPollerConfig{
		Interval:       time.Hour,
		Refresher:      refresher,
		RevisionSyncer: syncer,
		LogOutput:      io.Discard,
	})
	t.Cleanup(stop)
	waitForCount(t, "后台轮询的全量快照请求", 2, fx.snapshotCount)
	stop()

	texts := callToolTexts(t, sess, "list_servers", map[string]any{})
	if len(texts) != 2 || !strings.Contains(texts[1], `"name":"sync-box"`) {
		t.Fatalf("后台同步后的 list_servers = %#v，应返回新服务器并携带一次变更提示", texts)
	}
	if got := fx.versionCount(); got != 1 {
		t.Fatalf("后台同步后的读工具修订号请求数 = %d，应为 1", got)
	}
	if got := fx.snapshotCount(); got != 2 {
		t.Fatalf("后台与读工具共存时的全量快照请求数 = %d，应为 2", got)
	}
}

// TestSnapshotReadSyncE2E_DisabledMakesNoRequest 对应 --cache-max-age=0 等
// 明确禁止读前自动拉取的配置：读工具不向权威端发请求。
func TestSnapshotReadSyncE2E_DisabledMakesNoRequest(t *testing.T) {
	fx := newCacheFwdFixture(t)
	setUpPollableCache(t, fx)

	snap, err := clientops.LoadCacheSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	rel := clientops.NewCacheReloader(30 * time.Minute)
	syncer := clientops.NewSnapshotRevisionSyncerFor("", false)
	sess := fx.newBrokerWithReadSyncer(t, snap, rel.Check, syncer)

	texts := callToolTexts(t, sess, "list_servers", map[string]any{})
	if len(texts) != 1 || !strings.Contains(texts[0], `"name":"target"`) {
		t.Fatalf("禁用同步后的 list_servers = %#v，应返回旧快照中的 target", texts)
	}
	if got := fx.versionCount(); got != 0 {
		t.Fatalf("禁用同步后的修订号请求数 = %d，应为 0", got)
	}
}
