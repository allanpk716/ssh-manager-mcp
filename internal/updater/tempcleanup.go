package updater

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 程序目录里两类固定前缀的临时目录：升级链的下载/解压/校验目录，以及自动
// 升级写入权限检查目录。正常路径都会立即删除；宿主直接杀掉进程时会残留。
const updateTempDirPrefix = ".sshmgr-update-tmp-"
const autoUpdateCheckDirPrefix = ".sshmgr-auto-update-check-"

const staleUpdateTempDirAge = time.Hour

// CleanStaleUpdateTempDirs 尽力清理程序目录里超过 1 小时、名字匹配本程序
// 两类固定前缀的真实目录。它不跟随符号链接；删除失败忽略，不影响升级结果。
// 调用方必须已经取得程序文件锁，保证与同程序的并发升级互斥。
func CleanStaleUpdateTempDirs(programPath string, now time.Time) {
	dir := filepath.Dir(programPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, updateTempDirPrefix) && !strings.HasPrefix(name, autoUpdateCheckDirPrefix) {
			continue
		}
		// 显式用不解析符号链接的元数据：名字匹配的符号链接跳过，不删除
		// 它指向的内容；普通文件也不是这两类临时目录的创建形态。
		info, statErr := os.Lstat(filepath.Join(dir, name))
		if statErr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if now.Sub(info.ModTime()) < staleUpdateTempDirAge {
			continue
		}
		_ = os.RemoveAll(filepath.Join(dir, name))
	}
}
