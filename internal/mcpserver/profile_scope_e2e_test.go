package mcpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/testsshd"
)

type profileSwitchFixture struct {
	store     *store.Store
	database  string
	webID     string
	dbID      string
	profileA  string
	profileB  string
	projectID string
	token     string
	snapA     *store.Snapshot
	snapB     *store.Snapshot
	dbAddress string
}

func seedProfileSwitchFixture(t *testing.T) profileSwitchFixture {
	t.Helper()
	database := filepath.Join(t.TempDir(), "vault.db")
	st := newStoreAt(t, database)

	profileA, err := st.AddProfile("分组 A")
	if err != nil {
		t.Fatal(err)
	}
	profileB, err := st.AddProfile("分组 B")
	if err != nil {
		t.Fatal(err)
	}
	webID, err := st.AddServer(&models.Server{
		Name: "web", Host: "192.0.2.10", Port: 22, User: "u", AuthMethod: models.AuthPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	dbAddress, hostKey, cleanup := testsshd.Start(t, testsshd.Options{
		Password: "pw",
		Exec:     func(_ string, _ io.Reader) (string, string, int) { return "DB_OK\n", "", 0 },
	})
	t.Cleanup(cleanup)
	dbID := seedRealServer(t, st, "db", dbAddress, hostKey, "")

	if err := st.GrantServers(profileA, []string{webID, dbID}); err != nil {
		t.Fatal(err)
	}
	if err := st.GrantServers(profileB, []string{webID}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddSecret("WEB_ONLY", "网页机密项", []byte("web-secret"), store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AddSecret("DB_ONLY", "数据库机密项", []byte("db-secret"), store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AllowSecrets([]string{"WEB_ONLY"}, []string{"web"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AllowSecrets([]string{"DB_ONLY"}, []string{"db"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddDevice("NAS", "数据库共享", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.AddSecret("DB_SHARE_PASSWORD", "数据库共享的挂载密码", []byte("db-share-password"), store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AllowSecrets([]string{"DB_SHARE_PASSWORD"}, []string{"db"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSharedStorage(store.SharedStorageInput{
		Name: "db-share", Device: "NAS", User: "mount-user",
		PasswordSecret: "DB_SHARE_PASSWORD", Drive: "Z", Note: "只有数据库服务器可挂载",
	}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	projectID, token, err := st.AddProject("AI 会话项目", profileA)
	if err != nil {
		t.Fatal(err)
	}

	snapA, err := st.ExportSnapshotForProfile(profileA, true, "")
	if err != nil {
		t.Fatal(err)
	}
	snapB, err := st.ExportSnapshotForProfile(profileB, true, "")
	if err != nil {
		t.Fatal(err)
	}
	snapB.Projects = append([]store.SnapshotProject{}, snapA.Projects...)
	snapB.Projects[0].ProfileID = profileB
	snapB.SnapshotRevision = snapA.SnapshotRevision + 1

	return profileSwitchFixture{
		store: st, database: database, webID: webID, dbID: dbID,
		profileA: profileA, profileB: profileB, projectID: projectID, token: token,
		snapA: snapA, snapB: snapB, dbAddress: dbAddress,
	}
}

func copySnapshot(snapshot *store.Snapshot, revision int64, profileID string) *store.Snapshot {
	copied := *snapshot
	copied.SnapshotRevision = revision
	if profileID != "" {
		copied.Projects = append([]store.SnapshotProject{}, snapshot.Projects...)
		copied.Projects[0].ProfileID = profileID
	}
	return &copied
}

func connectProfileSwitchClient(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v0"}, nil)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	clientSession, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clientSession.Close() })
	return clientSession
}

func callProfileSwitchTool(
	t *testing.T, session *mcp.ClientSession, name string, arguments map[string]any,
) (string, bool) {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: name, Arguments: arguments,
	})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for _, content := range result.Content {
		if textContent, ok := content.(*mcp.TextContent); ok {
			text.WriteString(textContent.Text)
			text.WriteString("\n")
		}
	}
	return text.String(), result.IsError
}

func listServerNamesFromTool(t *testing.T, session *mcp.ClientSession) []string {
	t.Helper()
	text, isErr := callProfileSwitchTool(t, session, "list_servers", map[string]any{})
	if isErr {
		t.Fatalf("list_servers 失败：%s", text)
	}
	var output ListServersOutput
	if err := json.Unmarshal([]byte(strings.TrimSpace(text)), &output); err != nil {
		var decoded bool
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, `{"servers":`) {
				continue
			}
			if err := json.Unmarshal([]byte(line), &output); err != nil {
				t.Fatalf("解析 list_servers 输出失败：%v\n%s", err, text)
			}
			decoded = true
			break
		}
		if !decoded {
			t.Fatalf("list_servers 输出里没有 JSON：%s", text)
		}
	}
	names := make([]string, 0, len(output.Servers))
	for _, server := range output.Servers {
		names = append(names, server.Name)
	}
	return names
}

func assertStringSliceEqual(t *testing.T, got, want []string) {
	t.Helper()
	sort.Strings(got)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("结果数量不符：got=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("结果第 %d 项不符：got=%v want=%v", i, got, want)
		}
	}
}

func requireProfileSwitchToolError(
	t *testing.T, session *mcp.ClientSession, name string, arguments map[string]any,
) string {
	t.Helper()
	text, isErr := callProfileSwitchTool(t, session, name, arguments)
	if !isErr {
		t.Fatalf("%s 应被拒绝，实际成功：%s", name, text)
	}
	return text
}

func assertRemovedDBIsInvisible(t *testing.T, session *mcp.ClientSession, fixture profileSwitchFixture) {
	t.Helper()
	for name, arguments := range map[string]map[string]any{
		"exec_command":  {"server_id": fixture.dbID, "command": "true"},
		"download_file": {"server_id": fixture.dbID, "path": "/tmp/data"},
		"forward_port": {
			"server_id": fixture.dbID, "remote_host": "127.0.0.1", "remote_port": 80,
		},
		"relay_file": {
			"from_server_id": fixture.dbID, "from_path": "/tmp/source",
			"to_server_id": fixture.webID, "to_path": "/tmp/destination",
		},
		"mount_share": {"share": "db-share", "server_id": fixture.dbID},
	} {
		text := requireProfileSwitchToolError(t, session, name, arguments)
		if strings.Contains(text, fixture.dbAddress) || strings.Contains(text, "db-share-password") {
			t.Fatalf("%s 的拒绝结果泄露了无权信息：%s", name, text)
		}
	}

	secrets, isErr := callProfileSwitchTool(t, session, "list_secrets", map[string]any{})
	if isErr {
		t.Fatalf("list_secrets 失败：%s", secrets)
	}
	if !strings.Contains(secrets, "WEB_ONLY") || strings.Contains(secrets, "DB_ONLY") {
		t.Fatalf("分组 B 的机密项列表不正确：%s", secrets)
	}

	sharesText, isErr := callProfileSwitchTool(t, session, "list_shares", map[string]any{})
	if isErr {
		t.Fatalf("list_shares 失败：%s", sharesText)
	}
	var shares ListSharesOutput
	foundJSON := false
	for _, line := range strings.Split(sharesText, "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, `"shares":`) {
			if err := json.Unmarshal([]byte(line), &shares); err != nil {
				t.Fatalf("解析 list_shares 输出失败：%v\n%s", err, sharesText)
			}
			foundJSON = true
			break
		}
	}
	if !foundJSON {
		t.Fatalf("list_shares 输出里没有 JSON：%s", sharesText)
	}
	for _, share := range shares.Shares {
		if share.Name == "db-share" {
			t.Fatalf("分组 B 不应看到只属于数据库服务器的共享：%+v", share)
		}
	}
}

func TestCacheProfileSwitchAtoB(t *testing.T) {
	fixture := seedProfileSwitchFixture(t)
	var next atomic.Pointer[store.Snapshot]
	server, tunnels, tasks, cleanup, err := NewCacheBroker(
		fixture.token, fixture.snapA, filepath.Join(t.TempDir(), "audit.log"),
		func() (*store.Snapshot, bool, error) {
			if fresh := next.Load(); fresh != nil {
				return fresh, true, nil
			}
			return nil, false, nil
		}, nil, "laptop", nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	t.Cleanup(func() { tunnels.CloseAll(); tasks.CloseAll() })
	session := connectProfileSwitchClient(t, server)

	assertStringSliceEqual(t, listServerNamesFromTool(t, session), []string{"db", "web"})
	next.Store(fixture.snapB)
	text, _ := callProfileSwitchTool(t, session, "list_servers", map[string]any{})
	if !strings.Contains(text, "不能再用服务器 db（已删除，或权限已收回）") {
		t.Fatalf("换到分组 B 后应提示删除 db，实际：%s", text)
	}
	assertStringSliceEqual(t, listServerNamesFromTool(t, session), []string{"web"})
	assertRemovedDBIsInvisible(t, session, fixture)
}

func TestCacheProfileSwitchBtoA(t *testing.T) {
	fixture := seedProfileSwitchFixture(t)
	snapA := copySnapshot(fixture.snapA, fixture.snapB.SnapshotRevision+1, fixture.profileA)
	var next atomic.Pointer[store.Snapshot]
	server, tunnels, tasks, cleanup, err := NewCacheBroker(
		fixture.token, fixture.snapB, filepath.Join(t.TempDir(), "audit.log"),
		func() (*store.Snapshot, bool, error) {
			if fresh := next.Load(); fresh != nil {
				return fresh, true, nil
			}
			return nil, false, nil
		}, nil, "laptop", nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	t.Cleanup(func() { tunnels.CloseAll(); tasks.CloseAll() })
	session := connectProfileSwitchClient(t, server)

	assertStringSliceEqual(t, listServerNamesFromTool(t, session), []string{"web"})
	next.Store(snapA)
	text, _ := callProfileSwitchTool(t, session, "list_servers", map[string]any{})
	if !strings.Contains(text, "新增服务器 db") {
		t.Fatalf("换到分组 A 后应提示新增 db，实际：%s", text)
	}
	assertStringSliceEqual(t, listServerNamesFromTool(t, session), []string{"db", "web"})
	result, isErr := callProfileSwitchTool(t, session, "exec_command", map[string]any{
		"server_id": fixture.dbID, "command": "echo db-ready",
	})
	if isErr {
		t.Fatalf("分组 A 新增的数据库服务器应立即可用：%s", result)
	}
	if !strings.Contains(result, "DB_OK") {
		t.Fatalf("数据库服务器命令结果不正确：%s", result)
	}
}

func rebindProjectRaw(t *testing.T, database, projectID, profileID string) {
	t.Helper()
	db, err := sql.Open("sqlite", database+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE projects SET profile_id=? WHERE id=?`, profileID, projectID); err != nil {
		t.Fatalf("更新项目分组失败：%v", err)
	}
}

func TestLocalProfileSwitchAtoBAndBtoA(t *testing.T) {
	fixture := seedProfileSwitchFixture(t)
	server, tunnels, tasks, err := newLocalVaultServer(fixture.store, fixture.projectID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tunnels.CloseAll(); tasks.CloseAll() })
	session := connectProfileSwitchClient(t, server)

	assertStringSliceEqual(t, listServerNamesFromTool(t, session), []string{"db", "web"})
	rebindProjectRaw(t, fixture.database, fixture.projectID, fixture.profileB)
	text, _ := callProfileSwitchTool(t, session, "list_servers", map[string]any{})
	if !strings.Contains(text, "不能再用服务器 db（已删除，或权限已收回）") {
		t.Fatalf("单机换到分组 B 后应提示删除 db，实际：%s", text)
	}
	assertStringSliceEqual(t, listServerNamesFromTool(t, session), []string{"web"})
	assertRemovedDBIsInvisible(t, session, fixture)

	rebindProjectRaw(t, fixture.database, fixture.projectID, fixture.profileA)
	text, _ = callProfileSwitchTool(t, session, "list_servers", map[string]any{})
	if !strings.Contains(text, "新增服务器 db") {
		t.Fatalf("单机换回分组 A 后应提示新增 db，实际：%s", text)
	}
	assertStringSliceEqual(t, listServerNamesFromTool(t, session), []string{"db", "web"})
	result, isErr := callProfileSwitchTool(t, session, "exec_command", map[string]any{
		"server_id": fixture.dbID, "command": "echo db-ready",
	})
	if isErr {
		t.Fatalf("单机分组 A 新增的数据库服务器应立即可用：%s", result)
	}
	if !strings.Contains(result, "DB_OK") {
		t.Fatalf("单机数据库服务器命令结果不正确：%s", result)
	}
}

func TestMissingProjectRowRefusesToolCall(t *testing.T) {
	database := filepath.Join(t.TempDir(), "vault.db")
	st := newStoreAt(t, database)
	profileID, err := st.AddProfile("缺少项目行")
	if err != nil {
		t.Fatal(err)
	}
	serverID, err := st.AddServer(&models.Server{
		Name: "web", Host: "192.0.2.10", Port: 22, User: "u", AuthMethod: models.AuthPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantServers(profileID, []string{serverID}); err != nil {
		t.Fatal(err)
	}
	projectID, _, err := st.AddProject("缺少项目行", profileID)
	if err != nil {
		t.Fatal(err)
	}
	server, tunnels, tasks, err := newLocalVaultServer(st, projectID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tunnels.CloseAll(); tasks.CloseAll() })
	session := connectProfileSwitchClient(t, server)

	db, err := sql.Open("sqlite", database+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM projects WHERE id=?`, projectID); err != nil {
		t.Fatalf("删除项目行失败：%v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	text, isErr := callProfileSwitchTool(t, session, "list_servers", map[string]any{})
	if !isErr {
		t.Fatalf("项目行不存在时不应继续使用旧分组：%s", text)
	}
	if !strings.Contains(text, "已拒绝本次调用") || !strings.Contains(text, "不会使用旧分组") {
		t.Fatalf("项目行不存在时的错误不清楚：%s", text)
	}
}

func TestConcurrentProfileSwitchHasWholeSnapshots(t *testing.T) {
	fixture := seedProfileSwitchFixture(t)
	snapA := copySnapshot(fixture.snapA, fixture.snapB.SnapshotRevision+1, fixture.profileA)
	var useB atomic.Bool
	server, tunnels, tasks, refresher, cleanup, err := NewCacheBrokerWithRefresher(
		fixture.token, fixture.snapA, filepath.Join(t.TempDir(), "audit.log"),
		func() (*store.Snapshot, bool, error) {
			if useB.CompareAndSwap(false, true) {
				return fixture.snapB, true, nil
			}
			useB.Store(false)
			return snapA, true, nil
		}, nil, "laptop", nil, nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	t.Cleanup(func() { tunnels.CloseAll(); tasks.CloseAll() })
	session := connectProfileSwitchClient(t, server)

	stop := make(chan struct{})
	var reloads sync.WaitGroup
	reloads.Add(1)
	go func() {
		defer reloads.Done()
		for i := 0; i < 20; i++ {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			refresher.ReloadNow()
		}
	}()

	const workers, callsPerWorker = 4, 8
	results := make([][]string, workers*callsPerWorker)
	var calls sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		for call := 0; call < callsPerWorker; call++ {
			calls.Add(1)
			index := worker*callsPerWorker + call
			go func(index int) {
				defer calls.Done()
				results[index] = listServerNamesFromTool(t, session)
			}(index)
		}
	}
	calls.Wait()
	close(stop)
	reloads.Wait()

	allowed := map[string]bool{fmt.Sprint([]string{"db", "web"}): true, fmt.Sprint([]string{"web"}): true}
	for index, names := range results {
		sort.Strings(names)
		if !allowed[fmt.Sprint(names)] {
			t.Fatalf("第 %d 次结果不是完整分组：%v", index, names)
		}
	}
}
