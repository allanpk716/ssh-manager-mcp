//go:build !windows && !unix

package hotswap

import (
	"os"
	"time"
)

// peek_fallback.go — 平台不支持窥视:调用方退回阻塞读(feeder 的 Park
// 收尾由 ReloadService 的兜底路径处理)。
func peekReadable(*os.File) (readable, ok bool) { return false, false }

// waitReadable 在不支持窥视的平台退回阻塞读,本函数不会被调用;保留同名
// 平台函数是为了输入转发循环的等待调用在所有平台都有同一形态。
func waitReadable(f *os.File, idle time.Duration) {
	time.Sleep(feederIdleBackoff(idle))
}
