package ops

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"ssh-manager-mcp/internal/store"
)

// BackupConfigError 标明备份配置的哪个字段没有通过校验；界面据此把错误放
// 回对应表单项。
type BackupConfigError struct {
	Field string
	Err   error
}

func (e *BackupConfigError) Error() string { return e.Err.Error() }
func (e *BackupConfigError) Unwrap() error { return e.Err }

// BackupConfigErrorField 从错误里取备份配置字段名；不是配置字段错误时返回
// 空串。
func BackupConfigErrorField(err error) string {
	var configErr *BackupConfigError
	if errors.As(err, &configErr) {
		return configErr.Field
	}
	return ""
}

// ReadBackupConfig 读取标准位置的备份配置。配置缺失或有误时返回错误；
// 调用方需要引导信息时可改用 BackupStatus。
func (m *Manager) ReadBackupConfig() (BackupConfig, string, error) {
	path, err := m.backupConfigPath()
	if err != nil {
		return BackupConfig{}, "", fmt.Errorf("定位备份配置失败：%w", err)
	}
	cfg, err := LoadBackupConfig(path)
	if err != nil {
		return BackupConfig{}, path, err
	}
	if cfg == nil {
		return BackupConfig{}, path, errors.New("backup config path is empty")
	}
	return *cfg, path, nil
}

// SaveBackupConfig 校验并保存备份配置，然后写 backup.config 审计行。修改
// 口令文件路径时，会先用新口令试解现有最新备份，避免后续备份分属两套口令。
func (m *Manager) SaveBackupConfig(config BackupConfig, source Source) error {
	if err := validateBackupConfigFields(config); err != nil {
		return err
	}
	path, err := m.backupConfigPath()
	if err != nil {
		return fmt.Errorf("定位备份配置失败：%w", err)
	}
	// 当前配置有误时也允许按表单值修复；没有旧值时按新目录寻找既有备份。
	current, _ := LoadBackupConfig(path)
	previous := config
	if current != nil {
		previous = *current
	}
	if current == nil || previous.PassphraseFile != config.PassphraseFile {
		if err := checkNewPassphraseForExistingBackups(previous, config); err != nil {
			return &BackupConfigError{Field: "passphrase_file", Err: err}
		}
	}
	if current != nil && *current == config {
		return nil
	}
	if err := SaveBackupConfig(path, config.Dir, config.Keep, config.PassphraseFile); err != nil {
		return err
	}
	return m.writeAudit("backup.config", backupConfigChanges(current, config), nil, source)
}

// SetupBackupConfig 为 Web UI 准备备份设置。密码非空时写入数据目录里的新
// 私密文件；备份文件夹和确认文件不存在时由这里创建。
func (m *Manager) SetupBackupConfig(config BackupConfig, passphrase []byte, source Source) (BackupConfig, error) {
	if len(passphrase) > 0 && len(passphrase) < 8 {
		return config, &BackupConfigError{
			Field: "passphrase",
			Err:   errors.New("backup passphrase must be at least 8 characters"),
		}
	}
	configPath, err := m.backupConfigPath()
	if err != nil {
		return config, fmt.Errorf("定位备份配置失败：%w", err)
	}
	current, _ := LoadBackupConfig(configPath)
	createdPassFile := ""
	if len(passphrase) > 0 {
		if config.PassphraseFile != "" {
			if _, err := os.Stat(config.PassphraseFile); err != nil {
				return config, &BackupConfigError{Field: "passphrase_file", Err: fmt.Errorf("read prepared passphrase file %s: %w", config.PassphraseFile, err)}
			}
		} else {
			config.PassphraseFile, err = m.newBackupPassphrasePath(current != nil)
			if err != nil {
				return config, err
			}
			createdPassFile = config.PassphraseFile
		}
	} else if config.PassphraseFile != "" {
		if _, err := os.Stat(config.PassphraseFile); err != nil {
			return config, &BackupConfigError{Field: "passphrase_file", Err: fmt.Errorf("read prepared passphrase file %s: %w", config.PassphraseFile, err)}
		}
	}
	if err := prepareBackupDirectory(config.Dir); err != nil {
		_ = removeCreatedPassphraseFile(createdPassFile)
		return config, &BackupConfigError{Field: "dir", Err: err}
	}
	if createdPassFile != "" {
		if err := writePrivatePassphraseFile(createdPassFile, passphrase); err != nil {
			return config, &BackupConfigError{Field: "passphrase", Err: err}
		}
	}
	if err := m.SaveBackupConfig(config, source); err != nil {
		if createdPassFile != "" && !backupConfigSaved(configPath, config) {
			_ = removeCreatedPassphraseFile(createdPassFile)
		}
		return config, err
	}
	return config, nil
}

// backupConfigSaved 判断一次失败的保存是否已经把请求值写入。文件写入成功
// 但审计写入失败时，不能删除配置已经指向的密码文件。
func backupConfigSaved(path string, config BackupConfig) bool {
	saved, err := LoadBackupConfig(path)
	return err == nil && saved != nil && *saved == config
}

// newBackupPassphrasePath 首次设置使用默认密码文件；修改已有设置时另用一个
// 新文件，避免覆盖旧密码。
func (m *Manager) newBackupPassphrasePath(configured bool) (string, error) {
	vaultDir, err := m.backupConfigDir()
	if err != nil {
		return "", err
	}
	defaultPath := filepath.Join(vaultDir, "backup.pass")
	if !configured {
		if _, statErr := os.Stat(defaultPath); errors.Is(statErr, os.ErrNotExist) {
			return defaultPath, nil
		} else if statErr != nil {
			return "", statErr
		}
		// 配置丢了但旧密码文件还在时，不能覆盖它；另用一个新文件。
	}
	base := filepath.Join(vaultDir, "backup-"+strconv.FormatInt(m.now().UnixNano(), 10)+".pass")
	for suffix := 2; ; suffix++ {
		if _, err := os.Stat(base); errors.Is(err, os.ErrNotExist) {
			return base, nil
		} else if err != nil {
			return "", err
		}
		base = filepath.Join(vaultDir, "backup-"+strconv.FormatInt(m.now().UnixNano(), 10)+"-"+strconv.Itoa(suffix)+".pass")
	}
}

func (m *Manager) backupConfigDir() (string, error) {
	path, err := m.backupConfigPath()
	if err != nil {
		return "", err
	}
	return filepath.Dir(path), nil
}

// prepareBackupDirectory 创建备份文件夹与确认文件，并把新文件夹收紧到本人
// 使用。确认文件沿用原有备份安全检查。
func prepareBackupDirectory(dir string) error {
	_, statErr := os.Stat(dir)
	created := errors.Is(statErr, os.ErrNotExist)
	if statErr != nil && !created {
		return fmt.Errorf("check backup dir: %w", statErr)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return fmt.Errorf("--dir %s contains a .git directory — refusing to write credentials into a git working tree", dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create backup dir: %w", err)
	}
	if created {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("restrict backup dir: %w", err)
		}
		if err := store.HardenACL(dir); err != nil {
			return fmt.Errorf("restrict backup dir: %w", err)
		}
	}
	marker := filepath.Join(dir, backupMarkerName)
	if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
		if _, err := AtomicWriteFile(dir, backupMarkerName, nil); err != nil {
			return fmt.Errorf("create backup marker: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("check backup marker: %w", err)
	}
	if err := store.HardenACL(marker); err != nil {
		return fmt.Errorf("restrict backup marker: %w", err)
	}
	return CheckBackupTargetDir(dir)
}

// writePrivatePassphraseFile 原子写入密码，并沿用其它私密文件的平台权限加
// 固工具。
func writePrivatePassphraseFile(path string, passphrase []byte) error {
	if _, err := AtomicWriteFile(filepath.Dir(path), filepath.Base(path), passphrase); err != nil {
		return fmt.Errorf("write passphrase file: %w", err)
	}
	return store.HardenACL(path)
}

func removeCreatedPassphraseFile(path string) error {
	if path == "" {
		return nil
	}
	return os.Remove(path)
}

// validateBackupConfigFields 把三项配置的值校验包成带字段名的错误。
func validateBackupConfigFields(config BackupConfig) error {
	if config.Keep < 0 {
		return &BackupConfigError{
			Field: "keep",
			Err:   fmt.Errorf("backup config: %q must be zero or a positive integer, got %d", "keep", config.Keep),
		}
	}
	if err := ValidateBackupConfigValues(config.Dir, config.PassphraseFile); err != nil {
		field := "dir"
		if config.Dir != "" && filepath.IsAbs(config.Dir) {
			field = "passphrase_file"
		}
		return &BackupConfigError{Field: field, Err: err}
	}
	return nil
}

// checkNewPassphraseForExistingBackups 用新口令文件试解旧配置目录与新配置
// 目录里的最新备份。目录里没有备份时不拦截，允许首次配置。
func checkNewPassphraseForExistingBackups(current, next BackupConfig) error {
	dirs := []string{current.Dir}
	if next.Dir != current.Dir {
		dirs = append(dirs, next.Dir)
	}
	for _, dir := range dirs {
		latest, ok := LatestEncryptedBackup(dir, backupPrefix)
		if !ok {
			continue
		}
		blob, err := os.ReadFile(latest.Path)
		if err != nil {
			return fmt.Errorf("读取现有最新备份 %s 失败：%w", latest.Name, err)
		}
		if err := VerifyEncryptedBackupBlob(latest.Path, blob, next.PassphraseFile); err != nil {
			return fmt.Errorf("新口令无法解开现有最新备份 %s，已拒绝修改配置：%w", latest.Name, err)
		}
	}
	return nil
}

// backupConfigChanges 只把发生变化的字段放进审计摘要。口令文件路径可以记，
// 但绝不读取或记录口令内容。
func backupConfigChanges(current *BackupConfig, next BackupConfig) map[string]any {
	changes := make(map[string]any)
	if current == nil || current.Dir != next.Dir {
		changes["dir"] = next.Dir
	}
	if current == nil || current.Keep != next.Keep {
		changes["keep"] = next.Keep
	}
	if current == nil || current.PassphraseFile != next.PassphraseFile {
		changes["passphrase_file"] = next.PassphraseFile
	}
	return changes
}
