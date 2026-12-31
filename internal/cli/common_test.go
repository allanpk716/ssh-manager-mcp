package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestOpenUnlockedStoreGuidesUninitializedMachine(t *testing.T) {
	dir := t.TempDir()
	withEnv(t, map[string]string{
		"SSHMGR_STORE":        filepath.Join(dir, "store.db"),
		"SSHMGR_FILEKEY_PATH": filepath.Join(dir, "master.key.plain"),
	})

	_, err := openUnlockedStore()
	if err == nil || err != errVaultNotInitialized {
		t.Fatalf("未初始化的机器应得到初始化引导，实际：%v", err)
	}
}

func TestOpenUnlockedStoreKeepsLockedVaultWording(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.db")
	if err := os.WriteFile(storePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	withEnv(t, map[string]string{
		"SSHMGR_STORE":        storePath,
		"SSHMGR_FILEKEY_PATH": filepath.Join(dir, "missing.key"),
	})

	_, err := openUnlockedStore()
	if err == nil || !strings.Contains(err.Error(), "vault locked: run `sshmgr unlock`") {
		t.Fatalf("已存在但锁定的保险库必须保留原有报错：%v", err)
	}
}

func TestOpenUnlockedStorePermissionDeniedSuggestsSudo(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("普通用户权限提示只在 Linux 与 macOS 的非 root 会话测试")
	}
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "master.key.plain")
	if err := os.WriteFile(keyPath, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keyPath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(keyPath, 0o600) })
	withEnv(t, map[string]string{
		"SSHMGR_STORE":        filepath.Join(dir, "store.db"),
		"SSHMGR_FILEKEY_PATH": keyPath,
	})

	_, err := openUnlockedStore()
	if err == nil || err != errVaultPermissionDenied {
		t.Fatalf("读不了主密钥时应提示加 sudo，实际：%v", err)
	}
}

func TestOpenUnlockedStoreDataDirectoryPermissionDeniedSuggestsSudo(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("普通用户权限提示只在 Linux 与 macOS 的非 root 会话测试")
	}
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "ssh-manager")
	if err := os.Mkdir(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dataDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dataDir, 0o700) })
	withEnv(t, map[string]string{
		"SSHMGR_STORE":        filepath.Join(dataDir, "store.db"),
		"SSHMGR_FILEKEY_PATH": filepath.Join(dataDir, "master.key.plain"),
	})

	_, err := openUnlockedStore()
	if err == nil || err != errVaultPermissionDenied {
		t.Fatalf("读不了数据目录时应提示加 sudo，实际：%v", err)
	}
}
