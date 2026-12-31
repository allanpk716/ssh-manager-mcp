package mcpserver

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type testRevocation struct {
	revoked atomic.Bool
}

func (r *testRevocation) Revoked() bool { return r.revoked.Load() }

func revocationResultText(res *mcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	var text string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	return text
}

// TestAttachSessionRevocationGuard_RejectsAndRunsShutdownOnce 验证中间件在
// 停用后拒绝所有工具调用、不执行处理器、不阻塞调用，并且清理只触发一次。
func TestAttachSessionRevocationGuard_RejectsAndRunsShutdownOnce(t *testing.T) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	var handlerCalls atomic.Int32
	mcp.AddTool(srv, &mcp.Tool{Name: "noop", Description: "noop"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, struct{}, error) {
			handlerCalls.Add(1)
			return nil, struct{}{}, nil
		})
	revocation := &testRevocation{}
	shutdownStarted := make(chan struct{})
	releaseShutdown := make(chan struct{})
	var shutdownCalls atomic.Int32
	attachSessionRevocationGuard(srv, revocation, func() {
		shutdownCalls.Add(1)
		close(shutdownStarted)
		<-releaseShutdown
	})
	sess := connectInMemoryMCPClient(t, srv)

	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "noop", Arguments: map[string]any{}})
	if err != nil || res.IsError || handlerCalls.Load() != 1 {
		t.Fatalf("停用前工具应正常执行：res=%+v err=%v calls=%d", res, err, handlerCalls.Load())
	}

	revocation.revoked.Store(true)
	start := time.Now()
	res, err = sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "noop", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("停用后的工具调用不应返回协议错误：%v", err)
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("停用后的工具调用被清理阻塞了 %s", took)
	}
	if !res.IsError || revocationResultText(res) != SessionRevokedToolMessage {
		t.Fatalf("停用后的结果 = %q IsError=%v，应为固定错误文字", revocationResultText(res), res.IsError)
	}
	if handlerCalls.Load() != 1 {
		t.Fatalf("停用后不应执行处理器，处理器调用次数 = %d", handlerCalls.Load())
	}
	select {
	case <-shutdownStarted:
	case <-time.After(time.Second):
		t.Fatal("停用后应立即触发清理")
	}

	res, err = sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "noop", Arguments: map[string]any{}})
	if err != nil || !res.IsError || revocationResultText(res) != SessionRevokedToolMessage {
		t.Fatalf("连续调用应继续被拒绝：res=%+v err=%v", res, err)
	}
	close(releaseShutdown)
	time.Sleep(20 * time.Millisecond)
	if shutdownCalls.Load() != 1 {
		t.Fatalf("清理回调应只执行一次，实际次数 = %d", shutdownCalls.Load())
	}
}

type revokingReadSyncer struct {
	revoked   atomic.Bool
	syncCalls atomic.Int32
	mu        sync.Mutex
	handler   func()
}

func (s *revokingReadSyncer) SyncBeforeRead(context.Context, CacheRefresher) {
	s.syncCalls.Add(1)
	s.revoked.Store(true)
}

func (s *revokingReadSyncer) Revoked() bool { return s.revoked.Load() }

func (s *revokingReadSyncer) SetRevokedHandler(fn func()) {
	s.mu.Lock()
	s.handler = fn
	s.mu.Unlock()
}

// TestSessionRevocationAfterReadSync_RejectsAllTools 验证读工具同步确认
// 被拒绝后，同一次调用在进入处理器前就被拒绝，之后的执行工具也一律拒绝，
// 并触发会话清理。
func TestSessionRevocationAfterReadSync_RejectsAllTools(t *testing.T) {
	snap, token, _ := seedSnap(t, 1)
	syncer := &revokingReadSyncer{}
	srv, _, tasks, _, cleanup, err := NewCacheBrokerWithReadSyncerAndDeliveryRecorder(
		token, snap, filepath.Join(t.TempDir(), "audit.log"), nil, nil, "", nil, nil, syncer, nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	sess := connectInMemoryMCPClient(t, srv)

	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_servers", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || revocationResultText(res) != SessionRevokedToolMessage {
		t.Fatalf("触发销毁的 list_servers 应被拒绝，实际：%q IsError=%v", revocationResultText(res), res.IsError)
	}
	if syncer.syncCalls.Load() != 1 {
		t.Fatalf("读工具同步次数 = %d，应为 1", syncer.syncCalls.Load())
	}

	res, err = sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "exec_command", Arguments: map[string]any{"server_id": snap.Servers[0].ID, "command": "true"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || revocationResultText(res) != SessionRevokedToolMessage {
		t.Fatalf("停用后的 exec_command 应被拒绝，实际：%q IsError=%v", revocationResultText(res), res.IsError)
	}
	deadline := time.Now().Add(time.Second)
	for !tasks.Closed() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !tasks.Closed() {
		t.Fatal("停用后应停掉后台任务管理器")
	}
}
