package paths

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"ssh-manager-mcp/internal/instname"
)

// MasterKeyFilename is the on-disk master key file (plaintext under L1+ threat model).
const MasterKeyFilename = "master.key.plain"

// CacheDekFilename is the offline-cache DEK file.
const CacheDekFilename = "cache-dek.key"

// CacheDekDirEnv relocates the WHOLE cache-DEK directory (default + every
// per-instance variant). The single-file SSHMGR_CACHE_DEK override still wins
// over it. Added with Plan 40: per-instance DEK paths are new production paths
// and must keep an env seam (the SSHMGR_CACHE_DEK lesson) — tests and
// migrations point this at a temp dir instead of the real vault dir.
const CacheDekDirEnv = "SSHMGR_CACHE_DEK_DIR"

// UserConfigRootEnv replaces the platform-specific user configuration root
// used by client data such as the offline cache and client role state.
const UserConfigRootEnv = "SSHMGR_CONFIG_ROOT"

// VaultRootEnv replaces the platform-specific root directory that contains the
// program's vault directory.
const VaultRootEnv = "SSHMGR_VAULT_ROOT"

// StoreFilename is the encrypted vault database.
const StoreFilename = "store.db"

// ServeLogFilename is the serve process log.
const ServeLogFilename = "serve.log"

// ServeCertFilename / ServeKeyFilename are the self-signed serve TLS cert + key
// (auto-generated on first `serve` start when no --tls-cert is given).
const (
	ServeCertFilename = "serve-cert.pem"
	ServeKeyFilename  = "serve-key.pem"
)

// ServeCertMarkerFilename is the "cert already initialized once" sentinel that
// lives ALONGSIDE the serve cert (same dir). Its presence with an ABSENT cert
// file means the cert was deleted out-of-band; LoadOrCreateServeCert refuses to
// silently regenerate in that case (a regen would invalidate every client's
// pin and look like a MITM). (xcheck F10)
const ServeCertMarkerFilename = ".serve-cert-initialized"

// userLevelVaultDirName is the last path element of the per-user vault
// directory. It is intentionally a SIBLING of the client cache directory
// (<user config root>/ssh-manager/), never the same directory: the client
// cache belongs to the user-level role state, while the per-user vault is the
// single-machine fallback used when the system directory is not usable.
const userLevelVaultDirName = "vault"

// VaultDir returns the program's vault directory. The SSHMGR_VAULT_ROOT
// environment variable replaces the platform-specific root directory, and
// "ssh-manager" is always appended. On Windows the system directory is always
// used; on Linux/macOS a non-root user without a usable system directory falls
// back to the per-user vault directory. See spec §3.1. Per-file overrides such
// as SSHMGR_STORE are handled by their own path functions, not here.
func VaultDir() (string, error) {
	if v := os.Getenv(VaultRootEnv); v != "" {
		return filepath.Join(v, "ssh-manager"), nil
	}
	if testing.Testing() {
		return "", errors.New("SSHMGR_VAULT_ROOT must be set in tests; refusing to use the real vault dir")
	}
	return platformVaultDir()
}

// VaultDirIsUserLevel reports whether VaultDir resolved to the per-user vault
// directory (the single-machine fallback). It returns false for the system
// directory and for an explicit SSHMGR_VAULT_ROOT override. Authority-side
// entry points use this to refuse a user-level vault, because a multi-machine
// authority must live in the system directory.
func VaultDirIsUserLevel() (bool, error) {
	dir, err := VaultDir()
	if err != nil {
		return false, err
	}
	userDir, err := userLevelVaultDir()
	if err != nil {
		// systemd 等系统服务没有 HOME，此时不存在用户级目录。
		return false, nil
	}
	return samePath(dir, userDir), nil
}

// userLevelVaultDir returns the per-user vault directory:
// <os.UserConfigDir()>/ssh-manager/vault. SSHMGR_CONFIG_ROOT is honored
// through UserConfigDir.
func userLevelVaultDir() (string, error) {
	base, err := UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "ssh-manager", userLevelVaultDirName), nil
}

// samePath compares two paths without touching the filesystem.
func samePath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}

// StorePath returns the store.db path. SSHMGR_STORE overrides (test/migrate).
func StorePath() (string, error) {
	if v := os.Getenv("SSHMGR_STORE"); v != "" {
		return v, nil
	}
	dir, err := VaultDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, StoreFilename), nil
}

// UserConfigDir returns the user configuration root. SSHMGR_CONFIG_ROOT takes
// precedence over the operating-system default. Test binaries must set it so a
// test cannot silently read or write the operator's real configuration
// directory; outside tests the operating-system default is used.
func UserConfigDir() (string, error) {
	if v := os.Getenv(UserConfigRootEnv); v != "" {
		return v, nil
	}
	if testing.Testing() {
		return "", errors.New("SSHMGR_CONFIG_ROOT must be set in tests; refusing to use the real user config dir")
	}
	return os.UserConfigDir()
}

// MasterKeyPath returns the master.key path. SSHMGR_FILEKEY_PATH overrides (test/migrate).
func MasterKeyPath() (string, error) {
	if v := os.Getenv("SSHMGR_FILEKEY_PATH"); v != "" {
		return v, nil
	}
	dir, err := VaultDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, MasterKeyFilename), nil
}

// CacheDekPathFor returns the cache-DEK path for one cache instance
// ("" = default instance). Priority: SSHMGR_CACHE_DEK (single-file full
// override — mutually exclusive with --instance at the CLI layer) >
// SSHMGR_CACHE_DEK_DIR > VaultDir(). A named instance must pass the device-name
// whitelist before it reaches filepath.Join (path-traversal backstop, spec §4).
func CacheDekPathFor(instance string) (string, error) {
	if v := os.Getenv("SSHMGR_CACHE_DEK"); v != "" {
		return v, nil
	}
	root := os.Getenv(CacheDekDirEnv)
	if root == "" {
		vd, err := VaultDir()
		if err != nil {
			return "", err
		}
		root = vd
	}
	if instance == "" {
		return filepath.Join(root, CacheDekFilename), nil
	}
	if verr := instname.Valid(instance); verr != nil {
		return "", verr
	}
	return filepath.Join(root, "cache-dek-"+instance+".key"), nil
}

// CacheDekPath returns the DEFAULT instance's cache-DEK path (existing callers unchanged).
func CacheDekPath() (string, error) { return CacheDekPathFor("") }

// ServeLogPath returns the serve log path. SSHMGR_SERVE_LOG overrides
// (test/relocate seam — same pattern as SSHMGR_CACHE_DEK; Plan 22 T4: the
// service path's rotating file sink lives here, and its tests pin the path
// so they never touch the operator's real vault dir).
func ServeLogPath() (string, error) {
	if v := os.Getenv("SSHMGR_SERVE_LOG"); v != "" {
		return v, nil
	}
	dir, err := VaultDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, ServeLogFilename), nil
}

// ServeCertPath returns the auto-generated serve TLS cert path. SSHMGR_SERVE_CERT overrides (test).
func ServeCertPath() (string, error) {
	if v := os.Getenv("SSHMGR_SERVE_CERT"); v != "" {
		return v, nil
	}
	dir, err := VaultDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, ServeCertFilename), nil
}

// ServeKeyPath returns the auto-generated serve TLS private key path. SSHMGR_SERVE_KEY overrides (test).
func ServeKeyPath() (string, error) {
	if v := os.Getenv("SSHMGR_SERVE_KEY"); v != "" {
		return v, nil
	}
	dir, err := VaultDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, ServeKeyFilename), nil
}

// ServeCertMarkerPath returns the "cert already initialized once" sentinel path.
// It lives ALONGSIDE the serve cert (same dir), so it automatically follows the
// cert wherever it lands — including temp dirs in tests when SSHMGR_SERVE_CERT
// is overridden. SSHMGR_SERVE_MARKER overrides the location entirely (test).
//
// Presence of this marker with an ABSENT cert file means the cert was deleted
// out-of-band; LoadOrCreateServeCert refuses to silently regenerate in that
// case, because a regen would mint a new key → new fingerprint → invalidate
// every client's pin (looks like a MITM). (xcheck F10)
func ServeCertMarkerPath() (string, error) {
	if v := os.Getenv("SSHMGR_SERVE_MARKER"); v != "" {
		return v, nil
	}
	certPath, err := ServeCertPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(certPath), ServeCertMarkerFilename), nil
}
