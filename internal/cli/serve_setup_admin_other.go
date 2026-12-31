//go:build !windows

package cli

import "os"

// serveSetupAdminAllowed 检查 Unix 有效用户是否为 root。检查本身只读，不
// 触碰任何数据。
func serveSetupAdminAllowed() (bool, error) {
	return os.Geteuid() == 0, nil
}
