//go:build windows

package cli

import "golang.org/x/sys/windows"

// serveSetupAdminAllowed 检查当前进程是否持有已提升的管理员令牌。
func serveSetupAdminAllowed() (bool, error) {
	return windows.GetCurrentProcessToken().IsElevated(), nil
}
