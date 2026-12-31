package mcpserver

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// SessionRevocation 是客户端缓存桥的进程级停用判据，由命令行层经
// SnapshotReadSyncer 实现注入（clientops 依赖本包，本包不反向引用）。
// Revoked 返回真表示本进程已经确认被中心机移除。未注入时单机版与测试的
// 工具行为保持不变。
type SessionRevocation interface {
	Revoked() bool
}

// SessionRevocationNotifier 是可选的停用通知能力：实现后，确认被移除时
// （包括后台轮询确认）会立即调用注册的回调，不必等到下一次工具调用。
type SessionRevocationNotifier interface {
	SetRevokedHandler(func())
}

// SessionRevokedToolMessage 是被中心机移除后所有工具调用统一返回的错误文字。
const SessionRevokedToolMessage = "这台电脑已被中心机移除，不能再使用这些服务器。如需恢复，请在这台电脑运行 sshmgr ui，点「重新加入」。重新加入后，请重启 AI 工具。"

// attachSessionRevocationGuard 在所有工具进入处理器前检查本进程是否已被
// 中心机移除。一旦确认为真，本次调用（包括刚完成同步才进入处理器的调用）
// 立即返回错误，不再执行；停止过程只触发一次，并放到独立 goroutine 中，
// 避免阻塞工具调用或与处理器里的锁互相等待。
func attachSessionRevocationGuard(srv *mcp.Server, revocation SessionRevocation, shutdown func()) {
	if srv == nil || revocation == nil {
		return
	}
	var latched atomic.Bool
	var triggerOnce sync.Once
	triggerShutdown := func() {
		if shutdown == nil {
			return
		}
		triggerOnce.Do(func() { go shutdown() })
	}
	srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/call" && sessionRevoked(revocation, &latched) {
				triggerShutdown()
				return &mcp.CallToolResult{
					IsError: true,
					Content: []mcp.Content{&mcp.TextContent{Text: SessionRevokedToolMessage}},
				}, nil
			}
			return next(ctx, method, req)
		}
	})
	if notifier, ok := revocation.(SessionRevocationNotifier); ok {
		notifier.SetRevokedHandler(triggerShutdown)
	}
}

// sessionRevoked 返回本会话是否已被停用。一旦观察到移除就记住结果：即使
// 之后进程级标记被清掉（仅测试会发生），已经停用的旧会话也保持停用。
func sessionRevoked(revocation SessionRevocation, latched *atomic.Bool) bool {
	if latched.Load() {
		return true
	}
	if revocation.Revoked() {
		latched.Store(true)
		return true
	}
	return false
}
