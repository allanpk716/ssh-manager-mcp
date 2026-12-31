package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"ssh-manager-mcp/internal/clientops"
	"ssh-manager-mcp/internal/mcpserver"
	"ssh-manager-mcp/internal/store"
)

func resetCliQuarantineFlag(t *testing.T) {
	t.Helper()
	clientops.ResetCacheQuarantineForTest()
	t.Cleanup(clientops.ResetCacheQuarantineForTest)
}

func newRevocationBroker(
	t *testing.T, fx *cacheFwdFixture, cred clientops.CacheCred, snap *store.Snapshot,
	reload func() (*store.Snapshot, bool, error), syncer mcpserver.SnapshotReadSyncer,
) (*mcp.ClientSession, mcpserver.CacheRefresher, *mcpserver.TunnelManager, *mcpserver.TaskManager) {
	t.Helper()
	srv, tunnels, tasks, refresher, cleanup, err := mcpserver.NewCacheBrokerWithReadSyncerAndDeliveryRecorder(
		fx.projToken, snap, filepath.Join(t.TempDir(), "audit.log"), reload,
		clientops.ForwardingHostKeys(mustForwarder(t, cred)), "laptop", nil, nil, syncer, nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	t.Cleanup(func() {
		tunnels.CloseAll()
		tasks.CloseAll()
	})
	return attachMCPClient(t, srv), refresher, tunnels, tasks
}

func openTestTunnel(t *testing.T, sess *mcp.ClientSession, fx *cacheFwdFixture, tunnels *mcpserver.TunnelManager) {
	t.Helper()
	text, isErr := callTool(t, sess, "forward_port", map[string]any{
		"server_id": fx.targetID, "remote_host": "127.0.0.1", "remote_port": 80,
	})
	if isErr {
		t.Fatalf("打开通道失败：%s", text)
	}
	waitForTrue(t, "通道已打开", func() bool { return tunnels.ActiveTunnels() == 1 })
}

func assertRevokedToolResult(t *testing.T, sess *mcp.ClientSession, name string, args map[string]any) {
	t.Helper()
	texts, isErr, _ := callToolResultTexts(t, sess, name, args)
	if !isErr || len(texts) != 1 || texts[0] != mcpserver.SessionRevokedToolMessage {
		t.Fatalf("%s 应返回停用错误，实际 texts=%#v isErr=%v", name, texts, isErr)
	}
}

// TestMCPCacheRevoke_ExistingSessionRejectedAndChannelsClosed 覆盖完整流程：
// 会话正常 → 中心机移除 → 下一次 list_servers 被拒绝，exec_command 也被
// 拒绝且没有连到目标服务器，已打开的通道被关闭；重新加入后模拟新进程的
// 新会话正常，已停用的旧会话继续保持停用。
func TestMCPCacheRevoke_ExistingSessionRejectedAndChannelsClosed(t *testing.T) {
	resetCliQuarantineFlag(t)
	fx := newCacheFwdFixture(t)
	setUpPollableCache(t, fx)

	snap, err := clientops.LoadCacheSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	rel := clientops.NewCacheReloader(30 * time.Minute)
	syncer := clientops.NewSnapshotRevisionSyncerFor("", true)
	syncer.SetLogOutput(io.Discard)
	sess, _, tunnels, tasks := newRevocationBroker(t, fx, fx.cred, snap, rel.Check, syncer)

	text, isErr := callExec(t, sess, fx.targetID, "before-revoke")
	if isErr || text == "" {
		t.Fatalf("移除前的 exec_command 应成功：%s", text)
	}
	openTestTunnel(t, sess, fx, tunnels)

	if err := fx.serve.RevokeCacheToken("laptop"); err != nil {
		t.Fatalf("中心机移除电脑失败：%v", err)
	}

	assertRevokedToolResult(t, sess, "list_servers", map[string]any{})
	if cacheBinExistsForCLITest(t, fx) {
		t.Fatal("确认被移除后本机缓存副本应被销毁")
	}

	beforeCommands := fx.targetCommandCount()
	assertRevokedToolResult(t, sess, "exec_command", map[string]any{
		"server_id": fx.targetID, "command": "must-not-run",
	})
	if got := fx.targetCommandCount(); got != beforeCommands {
		t.Fatalf("停用后的 exec_command 不应真的连到服务器，执行次数 %d -> %d", beforeCommands, got)
	}
	assertRevokedToolResult(t, sess, "list_secrets", map[string]any{})
	assertRevokedToolResult(t, sess, "close_port", map[string]any{"tunnel_id": "any"})

	waitForTrue(t, "已打开的通道被关闭", func() bool { return tunnels.ActiveTunnels() == 0 })
	waitForTrue(t, "后台任务管理器停止", func() bool { return tasks.Closed() })

	// 重新加入：模拟新进程（清掉进程级隔离标记），新会话应正常；旧会话的
	// 停用状态在会话内锁定，即使标记被清掉也保持停用。
	_, newToken, err := fx.serve.AddCacheToken("laptop-rejoined", fx.profID)
	if err != nil {
		t.Fatalf("重新加入并签发新的设备码失败：%v", err)
	}
	newCred := fx.cred
	newCred.Token = newToken
	if err := clientops.WriteCacheCred(&newCred); err != nil {
		t.Fatal(err)
	}
	if _, err := clientops.DoPull(newCred.URL, newCred.Token, newCred.Pin, clientops.PullOpts{}); err != nil {
		t.Fatalf("重新加入后的首次拉取失败：%v", err)
	}
	clientops.ResetCacheQuarantineForTest()
	newSnap, err := clientops.LoadCacheSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	newRel := clientops.NewCacheReloader(30 * time.Minute)
	newSyncer := clientops.NewSnapshotRevisionSyncerFor("", true)
	newSyncer.SetLogOutput(io.Discard)
	newSess, _, _, _ := newRevocationBroker(t, fx, newCred, newSnap, newRel.Check, newSyncer)

	newTexts := callToolTexts(t, newSess, "list_servers", map[string]any{})
	if len(newTexts) == 0 || !strings.Contains(strings.Join(newTexts, ""), `"name":"target"`) {
		t.Fatalf("重新加入后的新会话应能看到 target：%#v", newTexts)
	}

	assertRevokedToolResult(t, sess, "list_servers", map[string]any{})
}

func cacheBinExistsForCLITest(t *testing.T, fx *cacheFwdFixture) bool {
	t.Helper()
	_, bin, _, _, err := clientops.CachePathsFor("")
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(bin); statErr == nil {
		return true
	} else if !os.IsNotExist(statErr) {
		t.Fatalf("查看缓存文件失败：%v", statErr)
	}
	return false
}

// TestMCPCacheRevoke_BackgroundPollDisablesWithoutToolCall 验证只有后台
// 轮询、没有任何读工具调用时，也会在一个轮询周期内停用并完成清理。
func TestMCPCacheRevoke_BackgroundPollDisablesWithoutToolCall(t *testing.T) {
	for _, tc := range []struct {
		name      string
		useSyncer bool
	}{
		{name: "共用修订号同步器", useSyncer: true},
		{name: "直接查询修订号", useSyncer: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetCliQuarantineFlag(t)
			fx := newCacheFwdFixture(t)
			setUpPollableCache(t, fx)

			snap, err := clientops.LoadCacheSnapshot()
			if err != nil {
				t.Fatal(err)
			}
			rel := clientops.NewCacheReloader(30 * time.Minute)
			syncer := clientops.NewSnapshotRevisionSyncerFor("", true)
			syncer.SetLogOutput(io.Discard)
			sess, refresher, tunnels, tasks := newRevocationBroker(t, fx, fx.cred, snap, rel.Check, syncer)
			openTestTunnel(t, sess, fx, tunnels)

			cfg := clientops.SnapshotPollerConfig{
				Interval:  20 * time.Millisecond,
				Refresher: refresher,
				LogOutput: io.Discard,
			}
			if tc.useSyncer {
				cfg.RevisionSyncer = syncer
			}
			stop := clientops.StartSnapshotPoller(cfg)
			t.Cleanup(stop)
			waitForCount(t, "停机前的修订号查询", 1, fx.versionCount)

			if err := fx.serve.RevokeCacheToken("laptop"); err != nil {
				t.Fatalf("中心机移除电脑失败：%v", err)
			}
			waitForTrue(t, "后台轮询确认移除并停用", func() bool {
				return syncer.Revoked() && tunnels.ActiveTunnels() == 0 && tasks.Closed()
			})
			if cacheBinExistsForCLITest(t, fx) {
				t.Fatal("后台轮询确认被移除后本机缓存副本应被销毁")
			}

			beforeCommands := fx.targetCommandCount()
			assertRevokedToolResult(t, sess, "exec_command", map[string]any{
				"server_id": fx.targetID, "command": "must-not-run",
			})
			if got := fx.targetCommandCount(); got != beforeCommands {
				t.Fatalf("停用后的 exec_command 不应连到服务器，执行次数 %d -> %d", beforeCommands, got)
			}
		})
	}
}

// TestMCPCacheRevoke_ConcurrentToolsAllRejected 验证多个工具调用同时进行并
// 触发停用时，所有调用都被拒绝且不执行。
func TestMCPCacheRevoke_ConcurrentToolsAllRejected(t *testing.T) {
	resetCliQuarantineFlag(t)
	fx := newCacheFwdFixture(t)
	setUpPollableCache(t, fx)

	snap, err := clientops.LoadCacheSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	rel := clientops.NewCacheReloader(30 * time.Minute)
	syncer := clientops.NewSnapshotRevisionSyncerFor("", true)
	syncer.SetLogOutput(io.Discard)
	sess, _, _, _ := newRevocationBroker(t, fx, fx.cred, snap, rel.Check, syncer)

	if err := fx.serve.RevokeCacheToken("laptop"); err != nil {
		t.Fatalf("中心机移除电脑失败：%v", err)
	}

	const calls = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	texts := make([][]string, calls)
	isErrs := make([]bool, calls)
	errs := make([]error, calls)
	for i := 0; i < calls; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			name := "list_servers"
			if index%2 == 1 {
				name = "list_secrets"
			}
			res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
			if err != nil {
				errs[index] = err
				return
			}
			isErrs[index] = res.IsError
			for _, content := range res.Content {
				if text, ok := content.(*mcp.TextContent); ok {
					texts[index] = append(texts[index], text.Text)
				}
			}
		}(i)
	}
	close(start)
	wg.Wait()
	for i := 0; i < calls; i++ {
		if errs[i] != nil {
			t.Fatalf("并发调用 %d 返回协议错误：%v", i, errs[i])
		}
		if !isErrs[i] || len(texts[i]) != 1 || texts[i][0] != mcpserver.SessionRevokedToolMessage {
			t.Fatalf("并发调用 %d 应被拒绝，实际 texts=%#v isErr=%v", i, texts[i], isErrs[i])
		}
	}
	if got := fx.versionCount(); got != 1 {
		t.Fatalf("并发读工具只应查询一次修订号，实际次数 = %d", got)
	}
	if got := fx.targetCommandCount(); got != 0 {
		t.Fatalf("并发切换期间不应执行任何服务器命令，实际次数 = %d", got)
	}
}
