package webuiops

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/ops"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/vaultio"
	"ssh-manager-mcp/internal/webui"
)

type backupTestServerSource struct{}

func (backupTestServerSource) Servers(string) ([]webui.ServerRow, error) { return nil, nil }
func (backupTestServerSource) ServerList(string, bool) ([]webui.ServerListEntry, error) {
	return nil, nil
}
func (backupTestServerSource) ServerDetail(string, string) (*webui.ServerDetailView, error) {
	return nil, nil
}

type backupTestAccessSource struct{ webui.AccessStore }

func TestWebBackupSetupCreatesFileImportCanDecrypt(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SSHMGR_VAULT_ROOT", root)
	t.Setenv("SSHMGR_STORE", "")
	vaultDir := filepath.Join(root, "ssh-manager")
	if err := os.MkdirAll(vaultDir, 0o700); err != nil {
		t.Fatal(err)
	}
	key, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(vaultDir, "store.db"), key)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	manager := ops.New(st)
	handler, startup, err := webui.New(webui.Config{
		Role:    webui.RoleStandalone,
		Servers: backupTestServerSource{},
		Access:  backupTestAccessSource{},
		Ops:     FromManager(manager),
		Port:    18080,
	})
	if err != nil {
		t.Fatal(err)
	}
	cookie := exchangeBackupStartupToken(t, handler, startup.URL("127.0.0.1:18080"))

	page := backupGet(t, handler, cookie, "/ui/ops/backup")
	pageBody := readBody(t, page)
	if !strings.Contains(pageBody, "第一次备份") {
		t.Fatalf("第一次打开应显示第一次备份表单：\n%s", pageBody)
	}
	csrfToken := backupHiddenInput(t, pageBody)
	backupDir := filepath.Join(root, "backups")
	response := backupPost(t, handler, cookie, "/ui/ops/backup/config", url.Values{
		"csrf_token": {csrfToken}, "dir": {backupDir}, "keep": {"7"},
		"passphrase": {"web-passphrase"}, "passphrase_confirm": {"web-passphrase"},
	})
	responseBody := readBody(t, response)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/ui/ops/backup" {
		t.Fatalf("网页设置并备份应回到备份页，状态码=%d 跳转=%q 页面：\n%s",
			response.StatusCode, response.Header.Get("Location"), responseBody)
	}
	flash := backupGet(t, handler, cookie, "/ui/ops/backup")
	flashBody := readBody(t, flash)
	if !strings.Contains(flashBody, "已备份：vault-") {
		t.Fatalf("网页应显示第一次备份成功：\n%s", flashBody)
	}

	matches, err := filepath.Glob(filepath.Join(backupDir, "vault-*.sme"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		t.Fatalf("应生成一个备份文件：%v", matches)
	}
	passphrase, err := os.ReadFile(filepath.Join(vaultDir, "backup.pass"))
	if err != nil {
		t.Fatal(err)
	}
	blob, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	plain, err := vaultio.Decrypt(passphrase, blob)
	if err != nil {
		t.Fatalf("使用 import 同一解密逻辑打开备份失败：%v", err)
	}
	var snapshot store.Snapshot
	if err := json.Unmarshal(plain, &snapshot); err != nil {
		t.Fatalf("使用 import 同一解析逻辑解析备份失败：%v", err)
	}
	if _, err := manager.VerifyLatestBackup(ops.WebUISource("127.0.0.1")); err != nil {
		t.Fatalf("程序自身校验最新备份失败：%v", err)
	}
	rows, err := st.AuditRows(3)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].Action != "backup.verify" || rows[1].Action != "backup.create" ||
		rows[2].Action != "backup.config" || rows[1].Source != store.AuditSourceWebUI ||
		rows[2].Source != store.AuditSourceWebUI {
		t.Fatalf("网页备份应写来源为 web_ui 的审计行：%+v", rows)
	}
}

func exchangeBackupStartupToken(t *testing.T, handler http.Handler, startupURL string) *http.Cookie {
	t.Helper()
	target, err := url.Parse(startupURL)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, target.RequestURI(), nil)
	request.Host = target.Host
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	response := recorder.Result()
	defer response.Body.Close()
	if response.StatusCode != http.StatusSeeOther || len(response.Cookies()) != 1 {
		t.Fatalf("启动令牌应换取会话，状态码=%d cookie=%v", response.StatusCode, response.Cookies())
	}
	return response.Cookies()[0]
}

func backupGet(t *testing.T, handler http.Handler, cookie *http.Cookie, target string) *http.Response {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Host = "127.0.0.1:18080"
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder.Result()
}

func backupPost(t *testing.T, handler http.Handler, cookie *http.Cookie, target string, form url.Values) *http.Response {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	request.Host = "127.0.0.1:18080"
	request.RemoteAddr = "198.51.100.9:45678"
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", "http://127.0.0.1:18080")
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder.Result()
}

func readBody(t *testing.T, response *http.Response) string {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func backupHiddenInput(t *testing.T, body string) string {
	t.Helper()
	match := regexp.MustCompile(`<input type="hidden" name="csrf_token" value="([^"]+)">`).FindStringSubmatch(body)
	if match == nil {
		t.Fatalf("页面缺少防跨站请求伪造令牌：\n%s", body)
	}
	return match[1]
}
