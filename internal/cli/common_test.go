package cli

import (
	"os"
	"path/filepath"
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
