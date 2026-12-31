package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// snapshotReadSyncTools 列出读工具调用前需要同步快照修订号的工具。这里只放
// 配置发现类工具；执行、文件传输和挂载保持原有行为。
var snapshotReadSyncTools = map[string]bool{
	BrokerTools[0]:  true, // "list_servers"
	BrokerTools[14]: true, // "list_secrets"
	BrokerTools[16]: true, // "list_shares"
	BrokerTools[20]: true, // "query_topology"
}

// attachSnapshotReadSyncer 在指定读工具进入处理器前核对权威端快照修订号。
// 中间件在会话提示中间体外层执行：同步完成后换上新快照，本次工具结果生成
// 后，会话提示中间体把新快照的变更提示插在最前面。
func attachSnapshotReadSyncer(srv *mcp.Server, refresher CacheRefresher, syncer SnapshotReadSyncer) {
	if srv == nil || refresher == nil || syncer == nil {
		return
	}
	srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/call" {
				if params, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok &&
					params != nil && snapshotReadSyncTools[params.Name] {
					syncer.SyncBeforeRead(ctx, refresher)
				}
			}
			return next(ctx, method, req)
		}
	})
}
