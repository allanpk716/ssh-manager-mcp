//go:build !windows

package paths

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// The three environment-dependent inputs of the vault-directory decision are
// package-level seams so tests can drive every branch without touching the
// operator's real /var/lib or home directory.
var (
	// vaultSystemDirFn returns the machine-level vault directory.
	vaultSystemDirFn = defaultVaultSystemDir
	// vaultUserIsRootFn reports whether the effective user ID is root.
	vaultUserIsRootFn = defaultVaultUserIsRoot
	// vaultCanCreateDirInFn reports whether the effective user may create a
	// directory directly inside parent, WITHOUT creating anything.
	vaultCanCreateDirInFn = defaultVaultCanCreateDirIn
)

func defaultVaultSystemDir() (string, error) {
	root, err := vaultRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "ssh-manager"), nil
}

func defaultVaultUserIsRoot() bool {
	return unix.Geteuid() == 0
}

// defaultVaultCanCreateDirIn uses access(2) so the probe has no filesystem
// side effect: it must never leave a directory behind on a machine that ends
// up using the per-user vault.
func defaultVaultCanCreateDirIn(parent string) bool {
	return unix.Access(parent, unix.W_OK) == nil
}

// vaultRoot returns the platform data root (Linux/macOS: /var/lib).
// See spec §3.1. macOS uses /var/lib too (not Homebrew-tied) — xcheck consensus F.
func vaultRoot() (string, error) {
	return "/var/lib", nil
}

// platformVaultDir resolves the vault directory on Linux/macOS:
//
//  1. root → the system directory (unchanged).
//  2. the per-user vault already holds store.db or master.key.plain → the
//     per-user vault (existing user-level data wins).
//  3. the system directory exists (Lstat succeeds, readable or not) → the
//     system directory (existing installations are unchanged).
//  4. the system directory is absent but the user can create it → the system
//     directory (unchanged for users with /var/lib write access).
//  5. otherwise → the per-user vault.
func platformVaultDir() (string, error) {
	systemDir, err := vaultSystemDirFn()
	if err != nil {
		return "", err
	}
	// root 先返回：系统服务没有 HOME，不能要求它算得出用户级目录。
	if vaultUserIsRootFn() {
		return systemDir, nil
	}
	userDir, err := userLevelVaultDir()
	if err != nil {
		return "", err
	}
	if userLevelVaultDataPresent(userDir) {
		return userDir, nil
	}
	if pathExists(systemDir) {
		return systemDir, nil
	}
	if vaultCanCreateDirInFn(filepath.Dir(systemDir)) {
		return systemDir, nil
	}
	return userDir, nil
}

// userLevelVaultDataPresent reports whether dir already holds one of the files
// that makes it an existing vault. role.json does not count: migrate-path moves
// the two data files but leaves role.json, which must not shadow the new vault.
// An error other than "not exists" (for example an unreadable parent) is
// treated as present so an undecidable location is never silently abandoned.
func userLevelVaultDataPresent(dir string) bool {
	for _, name := range []string{StoreFilename, MasterKeyFilename} {
		if fileExistsOrUndecidable(filepath.Join(dir, name)) {
			return true
		}
	}
	return false
}

func fileExistsOrUndecidable(path string) bool {
	_, err := os.Stat(path)
	return err == nil || !errors.Is(err, fs.ErrNotExist)
}

func pathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
