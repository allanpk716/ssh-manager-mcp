package paths

import "path/filepath"

// vaultRoot returns the platform data root (Windows: ProgramData).
// See spec §3.1.
func vaultRoot() (string, error) {
	return "C:\\ProgramData", nil
}

// platformVaultDir keeps the Windows behavior unchanged: the vault always
// lives in the machine-level ProgramData directory.
func platformVaultDir() (string, error) {
	root, err := vaultRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "ssh-manager"), nil
}
