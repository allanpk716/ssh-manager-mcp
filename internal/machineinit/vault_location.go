package machineinit

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"ssh-manager-mcp/internal/paths"
)

// resolveVaultLocation 是「当前保险库目录及其级别」的解析入口，测试注入
// 替身，不读取真实机器目录。
var resolveVaultLocation = defaultResolveVaultLocation

// systemVaultDirReadable 是「系统目录能否被当前用户读取」的探测入口，
// 测试注入替身。真实实现只列目录名，不读取文件内容。
var systemVaultDirReadable = defaultSystemVaultDirReadable

// ValidateAuthorityVaultLocation 校验权威端的数据位置：多机部署的中心机
// 必须使用系统目录。返回 nil 表示位置可用；返回错误时调用方必须在任何
// 写入之前停止。
func ValidateAuthorityVaultLocation() error {
	userLevel, dir, err := resolveVaultLocation()
	if err != nil {
		// 路径解析失败（测试进程没有设置路径环境变量时也会走到这里）。
		// 这里不拦截：后续真正的读写会带着原始错误失败，把它伪装成
		// 角色位置问题反而会误导排障。
		return nil
	}
	if !userLevel {
		return systemVaultDirReadable(dir)
	}
	return authorityUserLevelVaultError(dir)
}

// defaultResolveVaultLocation 读取真实解析结果：用户级目录返回 true，系统
// 目录或环境变量显式指定的目录返回 false。
func defaultResolveVaultLocation() (userLevel bool, dir string, err error) {
	userLevel, err = paths.VaultDirIsUserLevel()
	if err != nil {
		return false, "", err
	}
	dir, err = paths.VaultDir()
	if err != nil {
		return false, "", err
	}
	return userLevel, dir, nil
}

// authorityUserLevelVaultError 说明为什么权威端不能使用用户级目录，并给出
// 可执行的迁移命令。有数据时引导 migrate-path；空机器直接引导提权初始化。
func authorityUserLevelVaultError(dir string) error {
	if vaultFilesPresent(dir) {
		return fmt.Errorf(`多机部署的中心机（权威端）必须把数据放在系统目录 /var/lib/ssh-manager，当前解析到的是用户目录：%s

这台机器的用户目录里已有保险库数据，迁移做法：
  1. sudo sshmgr migrate-path --from "%s"
     （复制 store.db 和 master.key.plain，校验通过后默认删除旧文件；不要加 --keep-old，否则普通用户仍会使用旧的一份。）
  2. sudo sshmgr init --role server
  3. sudo sshmgr serve install
如果 sudo 找不到 sshmgr，请把 sshmgr 换成它的完整路径。`, dir, dir)
	}
	return fmt.Errorf(`多机部署的中心机（权威端）必须把数据放在系统目录 /var/lib/ssh-manager，当前解析到的是用户目录：%s

这台机器还没有保险库数据，请用提权方式初始化：
  sudo sshmgr init --role server
（root 用户会自动使用系统目录。）
如果 sudo 找不到 sshmgr，请把 sshmgr 换成它的完整路径。`, dir)
}

// vaultFilesPresent 报告目录里是否已有保险库数据文件。
func vaultFilesPresent(dir string) bool {
	if dir == "" {
		return false
	}
	for _, name := range []string{paths.StoreFilename, paths.MasterKeyFilename} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}

// defaultSystemVaultDirReadable 只在目录无法读取时给出带路径的说明。
// 目录不存在是全新机器的正常状态，不算错误。
func defaultSystemVaultDirReadable(dir string) error {
	if _, err := os.ReadDir(dir); err != nil && errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("无法读取系统目录 %s：这个目录属于其他用户。请让目录的所有者或管理员处理，或者改用管理员/root 身份运行本命令", dir)
	}
	return nil
}
