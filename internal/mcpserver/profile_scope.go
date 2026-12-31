package mcpserver

import (
	"fmt"

	"ssh-manager-mcp/internal/store"
)

// sessionProfileID 从本次工具调用已经取到的同一个数据库连接里，读取项目
// 当前绑定的权限分组。调用方必须只取一次数据库连接，把它传进来，并让授
// 权检查继续使用同一个连接；这样权限分组和授权数据不会来自两代数据。
func sessionProfileID(st *store.Store, projectID string) (string, error) {
	if st == nil || projectID == "" {
		return "", fmt.Errorf("找不到这次 AI 会话对应的授权记录，或它还没有绑定权限分组；已拒绝本次调用，不会使用旧分组")
	}
	project, err := st.GetProject(projectID)
	if err != nil {
		return "", fmt.Errorf("读取这次 AI 会话的权限分组失败；已拒绝本次调用：%w", err)
	}
	if project == nil || project.ProfileID == "" {
		return "", fmt.Errorf("找不到这次 AI 会话对应的授权记录，或它还没有绑定权限分组；已拒绝本次调用，不会使用旧分组")
	}
	return project.ProfileID, nil
}
