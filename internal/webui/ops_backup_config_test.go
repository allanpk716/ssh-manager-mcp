package webui

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type backupConfigStubOpsStore struct {
	*stubOpsStore
	backupConfig    OpsBackupConfig
	backupConfigErr error
	setupResult     OpsBackupConfig
	setupCalls      int
	setupPassphrase []byte
	savedConfig     OpsBackupConfig
	saveSource      OpsWriteSource
	saveCalls       int
	saveErr         error
}

func (s *backupConfigStubOpsStore) ReadBackupConfig() (OpsBackupConfig, error) {
	return s.backupConfig, s.backupConfigErr
}

func (s *backupConfigStubOpsStore) SetupBackupConfig(config OpsBackupConfig, passphrase []byte, source OpsWriteSource) (OpsBackupConfig, error) {
	s.setupCalls++
	s.setupPassphrase = append([]byte(nil), passphrase...)
	s.savedConfig = config
	s.saveSource = source
	return s.setupResult, s.saveErr
}

func (s *backupConfigStubOpsStore) SaveBackupConfig(config OpsBackupConfig, source OpsWriteSource) error {
	s.saveCalls++
	s.savedConfig = config
	s.saveSource = source
	return s.saveErr
}

func newBackupConfigStub(status OpsBackupStatus) *backupConfigStubOpsStore {
	return &backupConfigStubOpsStore{
		stubOpsStore: &stubOpsStore{backupStatus: status},
		backupConfig: OpsBackupConfig{Dir: status.ConfigDir, Keep: status.ConfigKeep, PassphraseFile: status.ConfigPassphraseFile},
		setupResult:  OpsBackupConfig{Dir: status.ConfigDir, Keep: status.ConfigKeep, PassphraseFile: status.ConfigPassphraseFile},
	}
}

func TestOpsBackupPageRendersConfigForm(t *testing.T) {
	status := opsBackupStatusFixture()
	status.LatestPath = filepath.Join(status.ConfigDir, status.LatestBackup)
	status.LatestSize = 2048
	ops := newBackupConfigStub(status)
	handler, cookie := newOpsBackupHandler(t, ops)

	resp := doGetWithCookie(t, handler, cookie, "/ui/ops/backup")
	body := readResponseBody(t, resp)
	for _, want := range []string{
		`action="/ui/ops/backup/config"`, `name="dir"`, `name="keep"`,
		`name="passphrase"`, `name="passphrase_confirm"`, `name="passphrase_file"`,
		`value="/backups"`, `value="7"`, `value="/vault/backup.pass"`,
		"修改备份设置", "保存备份设置", "2.0 KB", "检查最新备份能不能用",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("备份页设置表单缺少 %q：\n%s", want, body)
		}
	}
	if ops.saveCalls != 0 || ops.setupCalls != 0 {
		t.Fatal("打开备份页不应保存设置")
	}
}

func TestOpsBackupFirstTimePageUsesSimpleForm(t *testing.T) {
	status := OpsBackupStatus{ConfigPath: "/vault/backup.json", ConfigMissing: true, ConfigError: "file not found"}
	ops := newBackupConfigStub(status)
	handler, cookie := newOpsBackupHandler(t, ops)

	resp := doGetWithCookie(t, handler, cookie, "/ui/ops/backup")
	body := readResponseBody(t, resp)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"第一次备份", "备份放在哪个文件夹", "给备份设一个密码", "再输入一遍密码",
		"最多保留几份", "保存并立即备份", "使用我自己准备的密码文件",
		`value="` + filepath.Join(home, "sshmgr-backup") + `"`,
		`value="7"`, "备份密码丢了就打不开。请抄在安全的地方",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("第一次备份表单缺少 %q：\n%s", want, body)
		}
	}
	if strings.Contains(body, "备份配置文件不存在") || strings.Contains(body, `action="/ui/ops/backup/create"`) {
		t.Fatalf("第一次打开不应显示原始错误或未配置的立即备份按钮：\n%s", body)
	}
}

func TestOpsBackupFirstTimePasswordMismatchStaysOnPage(t *testing.T) {
	ops := newBackupConfigStub(OpsBackupStatus{ConfigPath: "/vault/backup.json", ConfigMissing: true})
	handler, cookie := newOpsBackupHandler(t, ops)
	dir := filepath.Join(t.TempDir(), "backups")

	resp := postStandaloneForm(t, handler, cookie, "/ui/ops/backup/config", url.Values{
		"dir": {dir}, "keep": {"7"}, "passphrase": {"12345678"},
		"passphrase_confirm": {"87654321"},
	})
	body := readResponseBody(t, resp)
	if resp.StatusCode != http.StatusBadRequest || ops.setupCalls != 0 || ops.createCalls != 0 {
		t.Fatalf("两次密码不一致应留在页面且不写入，状态码=%d 调用=%+v 页面：\n%s", resp.StatusCode, ops, body)
	}
	if !strings.Contains(body, "两次输入的密码不一样。请重新输入两遍。") {
		t.Fatalf("应说明两次密码不一致：\n%s", body)
	}
}

func TestOpsBackupDefaultDirFollowsRole(t *testing.T) {
	server := &handler{cfg: Config{Role: RoleServer}}
	status := OpsBackupStatus{ConfigPath: "/var/lib/ssh-manager/backup.json"}
	if got := server.opsBackupDefaultDir(status); got != filepath.FromSlash("/var/lib/ssh-manager-backup") {
		t.Fatalf("中心机默认备份文件夹不符：%q", got)
	}

	standalone := &handler{cfg: Config{Role: RoleStandalone}}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if got := standalone.opsBackupDefaultDir(OpsBackupStatus{}); got != filepath.Join(home, "sshmgr-backup") {
		t.Fatalf("单机默认备份文件夹不符：%q", got)
	}
}

func TestOpsBackupFirstTimeSaveRunsBackup(t *testing.T) {
	status := OpsBackupStatus{ConfigPath: "/vault/backup.json", ConfigMissing: true}
	ops := newBackupConfigStub(status)
	ops.createResult = OpsBackupCreateResult{File: "vault-20260102-000000.sme"}
	handler, cookie := newOpsBackupHandler(t, ops)
	dir := filepath.Join(t.TempDir(), "backups")

	resp := postStandaloneForm(t, handler, cookie, "/ui/ops/backup/config", url.Values{
		"dir": {dir}, "keep": {"7"}, "passphrase": {"12345678"},
		"passphrase_confirm": {"12345678"},
	})
	body := readResponseBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/ui/ops/backup" ||
		ops.setupCalls != 1 || ops.createCalls != 1 || string(ops.setupPassphrase) != "12345678" ||
		ops.savedConfig.Dir != dir || ops.savedConfig.Keep != 7 {
		t.Fatalf("第一次设置应保存并立即备份，状态码=%d 跳转=%q 调用=%+v 页面：\n%s",
			resp.StatusCode, resp.Header.Get("Location"), ops, body)
	}
	page := doGetWithCookie(t, handler, cookie, "/ui/ops/backup")
	pageBody := readResponseBody(t, page)
	if !strings.Contains(pageBody, "已备份：vault-20260102-000000.sme") {
		t.Fatalf("第一次备份成功提示应显示：\n%s", pageBody)
	}
}

func TestOpsBackupConfigSaveWithoutReverifyForStandalone(t *testing.T) {
	ops := newBackupConfigStub(opsBackupStatusFixture())
	handler, cookie := newOpsBackupHandler(t, ops)
	newDir, _ := testBackupConfigSavePaths(t)

	resp := postStandaloneForm(t, handler, cookie, "/ui/ops/backup/config", url.Values{
		"dir": {newDir}, "keep": {"9"}, "passphrase_file": {"/vault/backup.pass"},
	})
	body := readResponseBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/ui/ops/backup" ||
		ops.saveCalls != 1 || ops.savedConfig.Dir != newDir || ops.savedConfig.Keep != 9 ||
		ops.savedConfig.PassphraseFile != "/vault/backup.pass" ||
		ops.saveSource.RemoteAddress != "198.51.100.9" {
		t.Fatalf("单机保存备份设置不应要求重新验证，状态码=%d 跳转=%q 调用=%+v 页面：\n%s",
			resp.StatusCode, resp.Header.Get("Location"), ops, body)
	}
	page := doGetWithCookie(t, handler, cookie, "/ui/ops/backup")
	pageBody := readResponseBody(t, page)
	if !strings.Contains(pageBody, "备份设置已保存") {
		t.Fatalf("保存成功后应显示提示：\n%s", pageBody)
	}
}

func TestOpsBackupConfigInvalidValuesRerenderFieldErrors(t *testing.T) {
	ops := newBackupConfigStub(opsBackupStatusFixture())
	handler, cookie := newOpsBackupHandler(t, ops)
	invalidDir, invalidPassFile := testBackupConfigInvalidPaths(t)

	resp := postStandaloneForm(t, handler, cookie, "/ui/ops/backup/config", url.Values{
		"dir": {invalidDir}, "keep": {"abc"}, "passphrase_file": {invalidPassFile},
	})
	body := readResponseBody(t, resp)
	if resp.StatusCode != http.StatusBadRequest || ops.saveCalls != 0 {
		t.Fatalf("非法设置应重新渲染且不调用保存，状态码=%d 调用=%d 页面：\n%s", resp.StatusCode, ops.saveCalls, body)
	}
	for _, want := range []string{
		`id="backup-config-keep-error"`, "最多保留几份必须是 0 或正整数。",
		`id="backup-config-passphrase-file-error"`, "密码文件不能放在备份文件夹里。",
		`value="` + invalidDir + `"`, `value="abc"`, `value="` + invalidPassFile + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("非法设置重新渲染缺少 %q：\n%s", want, body)
		}
	}
}

func TestAuthorityOpsBackupConfigRequiresReverify(t *testing.T) {
	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password", now: time.Unix(1800000000, 0)}
	ops := newBackupConfigStub(opsBackupStatusFixture())
	handler, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: &stubServerSource{}, Access: &stubAccessStore{}, Ops: ops,
		Auth: auth, AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
		Now: func() time.Time { return auth.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	cookie := authoritySuccessfulLogin(t, handler, "127.0.0.1:7879", "correct-password")
	auth.now = auth.now.Add(6 * time.Minute)
	newDir, _ := testBackupConfigSavePaths(t)
	page := authorityGet(t, handler, "127.0.0.1:7879", "/ui/ops/backup", cookie)
	pageBody := readResponseBody(t, page)
	csrfToken := hiddenInputValue(t, pageBody, "csrf_token")
	form := url.Values{
		"csrf_token": {csrfToken}, "dir": {newDir}, "keep": {"9"},
		"passphrase": {"new-password"}, "passphrase_confirm": {"new-password"},
	}

	rejected := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/ops/backup/config", form, cookie)
	rejectedBody := readResponseBody(t, rejected)
	wantRedirect := `/ui/reverify?next=` + url.QueryEscape("/ui/ops/backup")
	if rejected.StatusCode != http.StatusSeeOther || rejected.Header.Get("Location") != wantRedirect ||
		ops.setupCalls != 0 {
		t.Fatalf("中心机保存设置应先重新验证，状态码=%d 跳转=%q 调用=%d 页面：\n%s",
			rejected.StatusCode, rejected.Header.Get("Location"), ops.setupCalls, rejectedBody)
	}

	reverifyPage := authorityGet(t, handler, "127.0.0.1:7879", wantRedirect, cookie)
	reverifyBody := readResponseBody(t, reverifyPage)
	reverifyCSRF := hiddenInputValue(t, reverifyBody, "csrf_token")
	reverified := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/reverify", url.Values{
		"csrf_token": {reverifyCSRF}, "password": {"correct-password"}, "next": {"/ui/ops/backup"},
	}, cookie)
	reverifiedBody := readResponseBody(t, reverified)
	if reverified.StatusCode != http.StatusSeeOther || reverified.Header.Get("Location") != "/ui/ops/backup" {
		t.Fatalf("重新验证后应回到备份页，状态码=%d 页面：\n%s", reverified.StatusCode, reverifiedBody)
	}

	accepted := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/ops/backup/config", form, cookie)
	acceptedBody := readResponseBody(t, accepted)
	if accepted.StatusCode != http.StatusSeeOther || ops.setupCalls != 1 ||
		ops.saveSource.RemoteAddress != "198.51.100.9" {
		t.Fatalf("重新验证后应能保存设置，状态码=%d 调用=%+v 页面：\n%s", accepted.StatusCode, ops, acceptedBody)
	}
}

func TestOpsBackupConfigWriteRequiresOriginAndCSRFToken(t *testing.T) {
	ops := newBackupConfigStub(opsBackupStatusFixture())
	handler, cookie := newOpsBackupHandler(t, ops)
	form := url.Values{"dir": {"/new-backups"}, "keep": {"9"}, "passphrase_file": {"/vault/backup.pass"}}
	missingToken := url.Values{}
	for key, values := range form {
		missingToken[key] = append([]string(nil), values...)
	}

	missing := postAccessWrite(t, handler, cookie, "/ui/ops/backup/config", missingToken, "http://127.0.0.1:18080", "")
	missingBody := readResponseBody(t, missing)
	if missing.StatusCode != http.StatusForbidden || ops.saveCalls != 0 {
		t.Fatalf("缺少防跨站请求伪造令牌应拒绝，状态码=%d 调用=%d 页面：\n%s", missing.StatusCode, ops.saveCalls, missingBody)
	}

	page := doGetWithCookie(t, handler, cookie, "/ui/ops/backup")
	pageBody := readResponseBody(t, page)
	csrfToken := hiddenInputValue(t, pageBody, "csrf_token")
	wrongOrigin := postAccessWrite(t, handler, cookie, "/ui/ops/backup/config", form, "https://evil.example", csrfToken)
	wrongOriginBody := readResponseBody(t, wrongOrigin)
	if wrongOrigin.StatusCode != http.StatusForbidden || ops.saveCalls != 0 {
		t.Fatalf("来源不对应拒绝，状态码=%d 调用=%d 页面：\n%s", wrongOrigin.StatusCode, ops.saveCalls, wrongOriginBody)
	}
}

func testBackupConfigSavePaths(t *testing.T) (dir, passphraseFile string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "new-backups")
	passphraseFile = filepath.Join(t.TempDir(), "new-backup.pass")
	return dir, passphraseFile
}

func testBackupConfigInvalidPaths(t *testing.T) (dir, passphraseFile string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "backups")
	passphraseFile = filepath.Join(dir, "backup.pass")
	return dir, passphraseFile
}
