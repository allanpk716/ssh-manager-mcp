package cli

import (
	"errors"
	"fmt"
	"os"

	"ssh-manager-mcp/internal/instname"
	"ssh-manager-mcp/internal/paths"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/vault"
)

// checkInstanceFlag enforces the §2.2 env×flag mutex and the name whitelist
// at the CLI layer: the single-file/dir CACHE envs fully override path
// resolution, so combining one with --instance would silently route the
// command to the wrong instance (or make all instances share one DEK).
// SSHMGR_CACHE_DEK_DIR deliberately composes — it is a directory-level seam
// that derives per-instance paths.
func checkInstanceFlag(instance string) error {
	if instance == "" {
		return nil
	}
	for _, env := range []string{"SSHMGR_CACHE_DIR", "SSHMGR_CACHE_DEK"} {
		if os.Getenv(env) != "" {
			return fmt.Errorf("--instance and %s are mutually exclusive — %s fully overrides the cache path/DEK resolution and would silently route this command to the wrong instance; unset the env or drop --instance", env, env)
		}
	}
	return instname.Valid(instance)
}

// storePath resolves the vault path (env override > default).
func storePath() (string, error) {
	if p := os.Getenv("SSHMGR_STORE"); p != "" {
		return p, nil
	}
	return store.DefaultStorePath()
}

func metaFilePath() (string, error) {
	p, err := storePath()
	if err != nil {
		return "", err
	}
	// meta.json lives next to the store file
	return p + ".meta.json", nil
}

// errVaultNotInitialized 是「本机还没有初始化」的统一引导。store.db 与主密
// 钥文件都不存在时，把「vault locked」这类会误导新手的报错换成这条。
var errVaultNotInitialized = errors.New("本机还没有初始化 sshmgr：运行 `sshmgr ui`（浏览器向导）或 `sshmgr init --role standalone`")

// vaultNotInitialized 报告本机是否既没有保险库数据库、也没有主密钥文件。
// 路径解析失败或无法判断时返回 false，让调用方保留原始错误。
func vaultNotInitialized() bool {
	storeFile, err := paths.StorePath()
	if err != nil {
		return false
	}
	keyFile, err := paths.MasterKeyPath()
	if err != nil {
		return false
	}
	storeExists, err := fileExists(storeFile)
	if err != nil || storeExists {
		return false
	}
	keyExists, err := fileExists(keyFile)
	return err == nil && !keyExists
}

// notInitializedVaultError 在「本机从未初始化」时把原始失败换成上面的新手
// 引导；其余情形（例如已存在但锁定的保险库）原样返回，internal/eval 依赖
// 锁定时的原有字面量。
func notInitializedVaultError(err error) error {
	if err != nil && vaultNotInitialized() {
		return errVaultNotInitialized
	}
	return err
}

// openUnlockedStore fails the command with guidance if the vault is locked.
// Delegates to the shared vault package (env → FileProvider), used by both CLI
// and MCP server. The master-key KeyProvider (store.FileKeyProvider{}) is
// injected here so vault stays OS-agnostic and doesn't import cli. Plan 16:
// the build-tag `keychain` seam is gone; FileKeyProvider is the sole master-key
// backend (spec §4.2).
func openUnlockedStore() (*store.Store, error) {
	st, err := vault.OpenStore(store.FileKeyProvider{})
	if err != nil {
		return nil, notInitializedVaultError(err)
	}
	return st, nil
}
