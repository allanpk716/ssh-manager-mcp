//go:build !windows

package paths

import (
	"os"
	"path/filepath"
	"testing"
)

// useUserConfigRoot pins the per-user configuration root so UserConfigDir (and
// therefore userLevelVaultDir) resolves inside the test's temporary directory.
func useUserConfigRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv(UserConfigRootEnv, root)
	t.Setenv(VaultRootEnv, "")
	return root
}

// stubVaultSeams replaces the three environment-dependent decision inputs and
// restores them when the test ends.
func stubVaultSeams(t *testing.T, systemDir string, isRoot, canCreate bool) {
	t.Helper()
	prevSystem, prevRoot, prevCreate := vaultSystemDirFn, vaultUserIsRootFn, vaultCanCreateDirInFn
	vaultSystemDirFn = func() (string, error) { return systemDir, nil }
	vaultUserIsRootFn = func() bool { return isRoot }
	vaultCanCreateDirInFn = func(string) bool { return canCreate }
	t.Cleanup(func() {
		vaultSystemDirFn, vaultUserIsRootFn, vaultCanCreateDirInFn = prevSystem, prevRoot, prevCreate
	})
}

func TestPlatformVaultDir_RootUsesSystemDir(t *testing.T) {
	useUserConfigRoot(t)
	systemDir := filepath.Join(t.TempDir(), "ssh-manager")
	stubVaultSeams(t, systemDir, true, false)

	got, err := platformVaultDir()
	if err != nil {
		t.Fatalf("platformVaultDir: %v", err)
	}
	if got != systemDir {
		t.Fatalf("root must use the system directory %q, got %q", systemDir, got)
	}
}

func TestPlatformVaultDir_ExistingUserDataWins(t *testing.T) {
	configRoot := useUserConfigRoot(t)
	userDir := filepath.Join(configRoot, "ssh-manager", "vault")
	if err := os.MkdirAll(userDir, 0o700); err != nil {
		t.Fatal(err)
	}
	systemDir := filepath.Join(t.TempDir(), "ssh-manager")
	if err := os.MkdirAll(systemDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stubVaultSeams(t, systemDir, false, true)

	for _, marker := range []string{StoreFilename, MasterKeyFilename} {
		t.Run(marker, func(t *testing.T) {
			path := filepath.Join(userDir, marker)
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			defer os.Remove(path)

			got, err := platformVaultDir()
			if err != nil {
				t.Fatalf("platformVaultDir: %v", err)
			}
			if got != userDir {
				t.Fatalf("existing user-level data %q must win, got %q", marker, got)
			}
		})
	}
}

// migrate-path leaves role.json behind; it must not shadow the migrated vault.
func TestPlatformVaultDir_LeftoverRoleFileDoesNotWin(t *testing.T) {
	userDir := filepath.Join(useUserConfigRoot(t), "ssh-manager", "vault")
	systemDir := filepath.Join(t.TempDir(), "ssh-manager")
	for _, dir := range []string{userDir, systemDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(userDir, "role.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	stubVaultSeams(t, systemDir, false, true)
	if got, err := platformVaultDir(); err != nil || got != systemDir {
		t.Fatalf("platformVaultDir = %q, %v; want %q", got, err, systemDir)
	}
}

func TestPlatformVaultDir_ExistingSystemDirWins(t *testing.T) {
	configRoot := useUserConfigRoot(t)
	systemDir := filepath.Join(t.TempDir(), "ssh-manager")
	// 0o000 models a system directory owned by another user: Lstat still
	// succeeds, and that is exactly what must keep the old path stable.
	if err := os.MkdirAll(systemDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(systemDir, 0o700) })
	stubVaultSeams(t, systemDir, false, false)

	got, err := platformVaultDir()
	if err != nil {
		t.Fatalf("platformVaultDir: %v", err)
	}
	if got != systemDir {
		t.Fatalf("existing system directory must win, got %q", got)
	}
	if _, statErr := os.Stat(filepath.Join(configRoot, "ssh-manager")); statErr == nil {
		t.Fatal("resolving must not create the user-level directory")
	}
}

// TestPlatformVaultDir_ClientFilesAreNotVaultMarkers pins the client-machine
// compatibility rule: client state (role.json / cache files) lives in the
// PARENT ssh-manager directory, so it must never make the per-user vault win
// over an existing system directory. Existing clients keep their cache-DEK
// path unchanged.
func TestPlatformVaultDir_ClientFilesAreNotVaultMarkers(t *testing.T) {
	configRoot := useUserConfigRoot(t)
	clientDir := filepath.Join(configRoot, "ssh-manager")
	if err := os.MkdirAll(clientDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"role.json", "cache.auth.json", "cache.bin"} {
		if err := os.WriteFile(filepath.Join(clientDir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	systemDir := filepath.Join(t.TempDir(), "ssh-manager")
	if err := os.MkdirAll(systemDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stubVaultSeams(t, systemDir, false, false)

	got, err := platformVaultDir()
	if err != nil {
		t.Fatalf("platformVaultDir: %v", err)
	}
	if got != systemDir {
		t.Fatalf("client files must keep the system directory %q, got %q", systemDir, got)
	}
}

func TestPlatformVaultDir_CreatableSystemDirWins(t *testing.T) {
	useUserConfigRoot(t)
	systemDir := filepath.Join(t.TempDir(), "ssh-manager")
	stubVaultSeams(t, systemDir, false, true)

	got, err := platformVaultDir()
	if err != nil {
		t.Fatalf("platformVaultDir: %v", err)
	}
	if got != systemDir {
		t.Fatalf("a user who can create the system directory must keep it, got %q", got)
	}
}

func TestPlatformVaultDir_UnprivilegedUserFallsBackToUserDir(t *testing.T) {
	configRoot := useUserConfigRoot(t)
	systemDir := filepath.Join(t.TempDir(), "ssh-manager")
	stubVaultSeams(t, systemDir, false, false)

	got, err := platformVaultDir()
	if err != nil {
		t.Fatalf("platformVaultDir: %v", err)
	}
	want := filepath.Join(configRoot, "ssh-manager", "vault")
	if got != want {
		t.Fatalf("unprivileged user without a usable system directory must use %q, got %q", want, got)
	}
	if _, statErr := os.Stat(systemDir); statErr == nil {
		t.Fatal("resolving must not create the system directory")
	}
}

func TestVaultDirIsUserLevel_EnvOverrideIsNotUserLevel(t *testing.T) {
	root := useTestVaultRoot(t)
	t.Setenv(UserConfigRootEnv, t.TempDir())

	got, err := VaultDirIsUserLevel()
	if err != nil {
		t.Fatalf("VaultDirIsUserLevel: %v", err)
	}
	if got {
		t.Fatalf("SSHMGR_VAULT_ROOT=%q is an explicit override, not the user-level directory", root)
	}
}

// 测试进程没有设置 SSHMGR_CONFIG_ROOT 时，用户配置目录解析必然失败，正好对应
// systemd 系统服务没有 HOME 的真实环境：root 仍必须得到系统目录。
func TestVaultDirWithoutUserConfigDir(t *testing.T) {
	t.Setenv(UserConfigRootEnv, "")
	systemDir := filepath.Join(t.TempDir(), "ssh-manager")
	stubVaultSeams(t, systemDir, true, false)
	dir, err := platformVaultDir()
	if err != nil || dir != systemDir {
		t.Fatalf("platformVaultDir() = %q, %v; want %q", dir, err, systemDir)
	}
	t.Setenv(VaultRootEnv, t.TempDir())
	if userLevel, err := VaultDirIsUserLevel(); err != nil || userLevel {
		t.Fatalf("VaultDirIsUserLevel() = %v, %v; want false, nil", userLevel, err)
	}
}
