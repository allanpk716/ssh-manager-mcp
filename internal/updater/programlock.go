package updater

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrProgramUpdateBusy 表示同一个程序文件已有另一个进程正在升级。
var ErrProgramUpdateBusy = errors.New("同一个 sshmgr 程序文件正在被另一个升级占用，请稍后再试")

// ErrProgramUpdateNoPermission 表示无法在程序文件所在目录创建锁文件。
var ErrProgramUpdateNoPermission = errors.New("没有权限写入 sshmgr 程序目录，无法升级")

// ProgramUpdateLock 是一个以程序文件为单位的操作系统级锁。
type ProgramUpdateLock struct {
	file *os.File
	path string
}

// AcquireProgramUpdateLock 非阻塞获取升级锁。锁文件放在被升级程序的同一目录，
// 名称由规范后的程序路径决定；进程退出时操作系统会自动释放文件锁。
func AcquireProgramUpdateLock(programPath string) (*ProgramUpdateLock, error) {
	lockPath, err := ProgramUpdateLockPath(programPath)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, classifyLockError(err)
	}
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, classifyLockError(err)
	}
	if err := lockProgramFile(file); err != nil {
		_ = file.Close()
		if errors.Is(err, ErrProgramUpdateBusy) {
			return nil, err
		}
		return nil, err
	}
	return &ProgramUpdateLock{file: file, path: lockPath}, nil
}

// ProgramUpdateLockPath 返回程序文件的升级锁文件路径。导出给测试与诊断使用。
func ProgramUpdateLockPath(programPath string) (string, error) {
	absolute, err := filepath.Abs(programPath)
	if err != nil {
		return "", fmt.Errorf("定位程序文件 %s: %w", programPath, err)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err == nil {
		absolute = resolved
	}
	base := filepath.Base(absolute)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "", fmt.Errorf("程序文件路径 %s 没有文件名", programPath)
	}
	return filepath.Join(filepath.Dir(absolute), "."+base+".sshmgr-update.lock"), nil
}

// Unlock 释放锁。文件保留；后续升级继续复用同一个锁键。
func (l *ProgramUpdateLock) Unlock() {
	if l == nil || l.file == nil {
		return
	}
	_ = unlockProgramFile(l.file)
	_ = l.file.Close()
	l.file = nil
}

func classifyLockError(err error) error {
	if errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("%w: %v", ErrProgramUpdateNoPermission, err)
	}
	return err
}
