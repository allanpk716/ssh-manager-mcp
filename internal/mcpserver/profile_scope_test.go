package mcpserver

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"ssh-manager-mcp/internal/sshbroker"
	"ssh-manager-mcp/internal/store"
)

var testProjectSequence atomic.Int64

func testProjectForServer(t *testing.T, st *store.Store, profileID, requestedName string) (projectID, token string) {
	t.Helper()
	name := fmt.Sprintf("%s-%d", requestedName, testProjectSequence.Add(1))
	if profileID != "" {
		if profile, err := st.GetProfile(profileID); err != nil {
			t.Fatalf("读取测试权限分组失败：%v", err)
		} else if profile == nil {
			profileID, err = st.AddProfile(name + "-profile")
			if err != nil {
				t.Fatalf("创建测试权限分组失败：%v", err)
			}
		}
	}
	projectID, token, err := st.AddProject(name, profileID)
	if err == nil {
		return projectID, token
	}
	if !errors.Is(err, store.ErrReadOnly) {
		t.Fatalf("创建测试项目失败：%v", err)
	}
	projects, listErr := st.ListProjects()
	if listErr != nil {
		t.Fatalf("列出只读测试项目失败：%v", listErr)
	}
	for _, project := range projects {
		if project.ProfileID == profileID {
			return project.ID, ""
		}
	}
	t.Fatalf("只读测试库中没有绑定 %q 的项目", profileID)
	return "", ""
}

func newServerWithProject(
	t *testing.T, st *store.Store, profileID, projectName string,
) (*mcp.Server, *TunnelManager, *TaskManager, error) {
	t.Helper()
	projectID, _ := testProjectForServer(t, st, profileID, projectName)
	return NewServer(st, profileID, projectID)
}

func newServerFromSourceWithProject(
	t *testing.T, storeFn func() *store.Store, profileID, projectName string,
	hkFn func() sshbroker.HostKeyStore, meta MetadataEditor,
) (*mcp.Server, *TunnelManager, *TaskManager, error) {
	t.Helper()
	st := storeFn()
	projectID, _ := testProjectForServer(t, st, profileID, projectName)
	return NewServerFromSource(storeFn, profileID, projectID, hkFn, meta)
}
