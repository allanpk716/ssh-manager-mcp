package ops

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/vaultio"
)

func TestManagerSetupBackupConfigCreatesPrivateFilesAndAudit(t *testing.T) {
	m, st, root := newBackupTestManager(t)
	backupDir := filepath.Join(root, "backups")

	config, err := m.SetupBackupConfig(BackupConfig{Dir: backupDir, Keep: 7}, []byte("correct-passphrase"), WebUISource("192.0.2.23"))
	if err != nil {
		t.Fatal(err)
	}
	passFile := filepath.Join(root, "backup.pass")
	if config.Dir != backupDir || config.Keep != 7 || config.PassphraseFile != passFile {
		t.Fatalf("设置后的备份配置不符：%+v", config)
	}
	if content, err := os.ReadFile(passFile); err != nil || string(content) != "correct-passphrase" {
		t.Fatalf("口令文件内容不符：content=%q err=%v", content, err)
	}
	assertOwnerOnlyFile(t, passFile)
	assertOwnerOnlyFile(t, filepath.Join(backupDir, backupMarkerName))
	info, err := os.Stat(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Fatalf("备份目录权限应为本人可读写执行：%v", info.Mode().Perm())
	}
	got, _, err := m.ReadBackupConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got != config {
		t.Fatalf("保存后的配置不符：%+v", got)
	}
	rows, err := st.AuditRows(1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Action != "backup.config" || rows[0].Source != store.AuditSourceWebUI ||
		rows[0].SourceIP != "192.0.2.23" || strings.Contains(rows[0].Command, "correct-passphrase") {
		t.Fatalf("设置备份的审计行不符：%+v", rows)
	}
}

func TestManagerSetupBackupConfigRejectsUnwritableDirectory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("Windows 和 root 用户不受目录写权限位限制")
	}
	m, _, root := newBackupTestManager(t)
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(backupDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(backupDir, 0o700) })

	_, err := m.SetupBackupConfig(BackupConfig{Dir: backupDir, Keep: 7}, []byte("correct-passphrase"), CLISource())
	if err == nil || BackupConfigErrorField(err) != "dir" {
		t.Fatalf("不可写目录应标明 dir 字段：%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "backup.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("失败后不应写入配置：%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "backup.pass")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("失败后不应留下口令文件：%v", err)
	}
}

func TestManagerSetupBackupConfigChangingPassphraseKeepsOldBackupReadable(t *testing.T) {
	m, _, root := newBackupTestManager(t)
	backupDir := filepath.Join(root, "backups")
	config, err := m.SetupBackupConfig(BackupConfig{Dir: backupDir, Keep: 7}, []byte("old-passphrase"), CLISource())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateBackup(CLISource()); err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return time.Unix(1800000000, 0) }

	_, err = m.SetupBackupConfig(BackupConfig{Dir: backupDir, Keep: 7}, []byte("new-passphrase"), CLISource())
	if err == nil || BackupConfigErrorField(err) != "passphrase_file" {
		t.Fatalf("旧备份解不开新密码时应拒绝修改：%v", err)
	}
	got, _, err := m.ReadBackupConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got != config {
		t.Fatalf("拒绝后不应改写原配置：%+v", got)
	}
	newPassFiles, err := filepath.Glob(filepath.Join(root, "backup-*.pass"))
	if err != nil {
		t.Fatal(err)
	}
	if len(newPassFiles) != 0 {
		t.Fatalf("拒绝后不应留下未生效的新密码文件：%v", newPassFiles)
	}
}

func TestManagerSetupBackupConfigDoesNotOverwriteOrphanPassphraseFile(t *testing.T) {
	m, _, root := newBackupTestManager(t)
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldPassFile := filepath.Join(root, "backup.pass")
	if err := os.WriteFile(oldPassFile, []byte("old-passphrase"), 0o600); err != nil {
		t.Fatal(err)
	}
	blob, err := vaultio.Encrypt([]byte("old-passphrase"), []byte(`{"version":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, "vault-20260101-000000.sme"), blob, 0o600); err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return time.Unix(1800000000, 0) }

	_, err = m.SetupBackupConfig(BackupConfig{Dir: backupDir, Keep: 7}, []byte("new-passphrase"), CLISource())
	if err == nil || BackupConfigErrorField(err) != "passphrase_file" {
		t.Fatalf("目录里已有旧备份时应拒绝新密码：%v", err)
	}
	if content, readErr := os.ReadFile(oldPassFile); readErr != nil || string(content) != "old-passphrase" {
		t.Fatalf("配置缺失时也不得覆盖旧密码文件：content=%q err=%v", content, readErr)
	}
	newPassFiles, err := filepath.Glob(filepath.Join(root, "backup-*.pass"))
	if err != nil {
		t.Fatal(err)
	}
	if len(newPassFiles) != 0 {
		t.Fatalf("拒绝后不应留下新密码文件：%v", newPassFiles)
	}
}

func assertOwnerOnlyFile(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("文件权限应只有本人可读写：%s %v", path, info.Mode().Perm())
	}
}

func TestManagerSaveBackupConfigWritesChangedFieldsAndAudit(t *testing.T) {
	m, st, root := newBackupTestManager(t)
	backupDir := filepath.Join(root, "backups")
	passFile := filepath.Join(root, "backup.pass")
	newPassFile := filepath.Join(root, "new-backup.pass")
	writeBackupJSON(t, filepath.Join(root, "backup.json"), filepath.Join(root, "old-backups"), 5, passFile)

	err := m.SaveBackupConfig(BackupConfig{
		Dir: backupDir, Keep: 9, PassphraseFile: newPassFile,
	}, WebUISource("192.0.2.23"))
	if err != nil {
		t.Fatalf("首次通过运维模块修改配置应成功：%v", err)
	}
	got, configPath, err := m.ReadBackupConfig()
	if err != nil {
		t.Fatal(err)
	}
	if configPath != filepath.Join(root, "backup.json") || got.Dir != backupDir || got.Keep != 9 ||
		got.PassphraseFile != newPassFile {
		t.Fatalf("保存后的配置不符：path=%q config=%+v", configPath, got)
	}

	rows, err := st.AuditRows(1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Action != "backup.config" || rows[0].Status != "ok" ||
		rows[0].Source != store.AuditSourceWebUI || rows[0].SourceIP != "192.0.2.23" {
		t.Fatalf("修改配置应写 Web UI 来源审计行：%+v", rows)
	}
	var summary struct {
		Dir            string `json:"dir"`
		Keep           int    `json:"keep"`
		PassphraseFile string `json:"passphrase_file"`
	}
	if err := json.Unmarshal([]byte(rows[0].Command), &summary); err != nil {
		t.Fatalf("配置审计摘要应是 JSON：%v（%s）", err, rows[0].Command)
	}
	if summary.Dir != backupDir || summary.Keep != 9 || summary.PassphraseFile != newPassFile {
		t.Fatalf("配置审计摘要应记录变化的字段与新值：%s；got=%+v want dir=%q pass=%q",
			rows[0].Command, summary, backupDir, newPassFile)
	}
	if strings.Contains(rows[0].Command, "correct-passphrase") {
		t.Fatalf("配置审计摘要不得包含口令内容：%s", rows[0].Command)
	}
}

func TestManagerSaveBackupConfigRejectsInvalidValues(t *testing.T) {
	m, _, root := newBackupTestManager(t)
	backupDir := filepath.Join(root, "backups")
	passFile := filepath.Join(root, "backup.pass")

	cases := []struct {
		name   string
		config BackupConfig
		field  string
	}{
		{
			name:   "备份目录不是绝对路径",
			config: BackupConfig{Dir: "backups", Keep: 7, PassphraseFile: passFile},
			field:  "dir",
		},
		{
			name:   "备份目录为空",
			config: BackupConfig{Dir: "", Keep: 7, PassphraseFile: passFile},
			field:  "dir",
		},
		{
			name:   "口令文件不是绝对路径",
			config: BackupConfig{Dir: backupDir, Keep: 7, PassphraseFile: "backup.pass"},
			field:  "passphrase_file",
		},
		{
			name:   "口令文件为空",
			config: BackupConfig{Dir: backupDir, Keep: 7, PassphraseFile: ""},
			field:  "passphrase_file",
		},
		{
			name:   "口令文件位于备份目录里",
			config: BackupConfig{Dir: backupDir, Keep: 7, PassphraseFile: filepath.Join(backupDir, "backup.pass")},
			field:  "passphrase_file",
		},
		{
			name:   "保留份数是负数",
			config: BackupConfig{Dir: backupDir, Keep: -1, PassphraseFile: passFile},
			field:  "keep",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := m.SaveBackupConfig(tc.config, CLISource())
			if err == nil {
				t.Fatal("非法配置应被拒绝")
			}
			if BackupConfigErrorField(err) != tc.field {
				t.Fatalf("错误应标明字段 %s，得到 %q：%v", tc.field, BackupConfigErrorField(err), err)
			}
			if _, err := os.Stat(filepath.Join(root, "backup.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("非法配置不应写入文件：%v", err)
			}
		})
	}
}

func TestManagerSaveBackupConfigChecksNewPassphraseAgainstLatestBackup(t *testing.T) {
	m, _, root := newBackupTestManager(t)
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	correctPassFile := filepath.Join(root, "correct.pass")
	wrongPassFile := filepath.Join(root, "wrong.pass")
	if err := os.WriteFile(correctPassFile, []byte("correct-passphrase"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrongPassFile, []byte("wrong-passphrase"), 0o600); err != nil {
		t.Fatal(err)
	}
	blob, err := vaultio.Encrypt([]byte("correct-passphrase"), []byte(`{"version":1}`))
	if err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(backupDir, "vault-20260101-000000.sme")
	if err := os.WriteFile(backupPath, blob, 0o600); err != nil {
		t.Fatal(err)
	}
	writeBackupJSON(t, filepath.Join(root, "backup.json"), backupDir, 5, correctPassFile)

	err = m.SaveBackupConfig(BackupConfig{
		Dir: backupDir, Keep: 6, PassphraseFile: wrongPassFile,
	}, WebUISource("192.0.2.23"))
	if err == nil {
		t.Fatal("新口令解不开现有最新备份时应拒绝")
	}
	if BackupConfigErrorField(err) != "passphrase_file" ||
		!strings.Contains(err.Error(), "新口令无法解开现有最新备份") {
		t.Fatalf("拒绝原因应指向口令文件并说明试解失败：%v", err)
	}
	got, _, err := m.ReadBackupConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got.PassphraseFile != correctPassFile || got.Keep != 5 {
		t.Fatalf("拒绝后不应改写原配置：%+v", got)
	}
}

func TestManagerSaveFirstBackupConfigChecksPassphraseAgainstExistingLatestBackup(t *testing.T) {
	m, _, root := newBackupTestManager(t)
	backupDir := filepath.Join(root, "backups")
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	correctPassFile := filepath.Join(root, "correct.pass")
	wrongPassFile := filepath.Join(root, "wrong.pass")
	if err := os.WriteFile(correctPassFile, []byte("correct-passphrase"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrongPassFile, []byte("wrong-passphrase"), 0o600); err != nil {
		t.Fatal(err)
	}
	blob, err := vaultio.Encrypt([]byte("correct-passphrase"), []byte(`{"version":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, "vault-20260101-000000.sme"), blob, 0o600); err != nil {
		t.Fatal(err)
	}

	err = m.SaveBackupConfig(BackupConfig{
		Dir: backupDir, Keep: 5, PassphraseFile: wrongPassFile,
	}, CLISource())
	if err == nil || BackupConfigErrorField(err) != "passphrase_file" {
		t.Fatalf("首次配置也应对已有最新备份做口令试解：%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "backup.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("试解失败不应写入配置：%v", err)
	}
}
