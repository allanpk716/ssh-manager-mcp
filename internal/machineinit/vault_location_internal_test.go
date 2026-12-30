package machineinit

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/roles"
)

// stubVaultLocation fixes the vault-location decision for one test.
func stubVaultLocation(t *testing.T, userLevel bool, dir string) {
	t.Helper()
	previous := resolveVaultLocation
	resolveVaultLocation = func() (bool, string, error) { return userLevel, dir, nil }
	t.Cleanup(func() { resolveVaultLocation = previous })
}

func TestValidateAuthorityVaultLocation_UserLevelWithVault(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "store.db"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	stubVaultLocation(t, true, dir)

	err := ValidateAuthorityVaultLocation()
	if err == nil {
		t.Fatal("权威端使用用户级目录应被拒绝")
	}
	for _, want := range []string{
		"系统目录 /var/lib/ssh-manager",
		"用户目录：" + dir,
		"sudo sshmgr migrate-path --from \"" + dir + "\"",
		"sudo sshmgr init --role server",
		"sudo sshmgr serve install",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误应包含 %q：%v", want, err)
		}
	}
}

func TestValidateAuthorityVaultLocation_UserLevelWithoutVault(t *testing.T) {
	dir := t.TempDir()
	stubVaultLocation(t, true, dir)

	err := ValidateAuthorityVaultLocation()
	if err == nil {
		t.Fatal("权威端使用用户级目录应被拒绝")
	}
	for _, want := range []string{"用户目录：" + dir, "sudo sshmgr init --role server"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误应包含 %q：%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "migrate-path") {
		t.Fatalf("空机器不应建议迁移：%v", err)
	}
}

func TestValidateAuthorityVaultLocation_UnreadableSystemDir(t *testing.T) {
	dir := t.TempDir()
	stubVaultLocation(t, false, dir)
	previous := systemVaultDirReadable
	systemVaultDirReadable = func(string) error {
		return errors.New("无法读取系统目录 " + dir + "：这个目录属于其他用户")
	}
	t.Cleanup(func() { systemVaultDirReadable = previous })

	err := ValidateAuthorityVaultLocation()
	if err == nil || !strings.Contains(err.Error(), "这个目录属于其他用户") {
		t.Fatalf("系统目录不可读应给出归属提示：%v", err)
	}
}

func TestValidateAuthorityVaultLocation_SystemDirPasses(t *testing.T) {
	stubVaultLocation(t, false, t.TempDir())
	if err := ValidateAuthorityVaultLocation(); err != nil {
		t.Fatalf("系统目录不应被拒绝：%v", err)
	}
}

func TestInitializeServerRefusesBeforeWriting(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "store.db"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	stubVaultLocation(t, true, dir)

	if _, err := Initialize(roles.RoleServer); err == nil {
		t.Fatal("权威端初始化应被拒绝")
	} else if !strings.Contains(err.Error(), "migrate-path") {
		t.Fatalf("错误应给出迁移命令：%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "role.json")); !os.IsNotExist(err) {
		t.Fatalf("拒绝不应写 role.json：%v", err)
	}
}

func TestSelectRoleWithoutVaultServerRefusesBeforeWriting(t *testing.T) {
	dir := t.TempDir()
	stubVaultLocation(t, true, dir)

	if err := SelectRoleWithoutVault(roles.RoleServer); err == nil {
		t.Fatal("权威端选角色应被拒绝")
	}
	if _, err := os.Stat(filepath.Join(dir, "role.json")); !os.IsNotExist(err) {
		t.Fatalf("拒绝不应留下 role.json：%v", err)
	}
}
