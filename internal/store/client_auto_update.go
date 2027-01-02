package store

import (
	"database/sql"
	"errors"

	"ssh-manager-mcp/internal/switchstate"
)

// ClientAutoUpdateSettingKey 是权威端控制客户端自动升级的设置项键名。
const ClientAutoUpdateSettingKey = "serve.client_auto_update"

// EnsureServedProgramVersion 记录权威端最后一次运行的程序版本。版本变化时，
// 记录与快照修订号加一在同一个数据库事务里提交；版本相同则零写入。
// 这张本机运行记录不进入快照，也不会随导入导出传播。
func (s *Store) EnsureServedProgramVersion(version string) (bool, error) {
	if s.readOnly {
		return false, ErrReadOnly
	}
	if version == "" {
		return false, errors.New("program version is empty")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var old string
	err = tx.QueryRow(`SELECT last_program_version FROM serve_runtime WHERE singleton=1`).Scan(&old)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err = tx.Exec(`INSERT INTO serve_runtime(singleton,last_program_version) VALUES(1,?)`, version); err != nil {
			return false, err
		}
	} else if err != nil {
		return false, err
	} else if old == version {
		return false, nil
	} else if _, err = tx.Exec(`UPDATE serve_runtime SET last_program_version=? WHERE singleton=1`, version); err != nil {
		return false, err
	}
	if _, err = tx.Exec(`UPDATE snapshot_revision SET revision=revision+1 WHERE id=1`); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// SetSettingAndBumpSnapshotRevision 写入设置并让快照修订号加一，两者在同一个
// 事务里提交。值没有变化时不写入、不加一。专供会影响客户端快照内容的设置使用。
func (s *Store) SetSettingAndBumpSnapshotRevision(key, value string) error {
	if s.readOnly {
		return ErrReadOnly
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var old string
	var present bool
	err = tx.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&old)
	if errors.Is(err, sql.ErrNoRows) {
		present = false
	} else if err != nil {
		return err
	} else {
		present = true
	}
	if present && old == value {
		return nil
	}
	if value == "" {
		if _, err = tx.Exec(`DELETE FROM settings WHERE key=?`, key); err != nil {
			return err
		}
	} else if _, err = tx.Exec(
		`INSERT OR REPLACE INTO settings(key,value,updated_at) VALUES(?,?,?)`, key, value, now(),
	); err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE snapshot_revision SET revision=revision+1 WHERE id=1`); err != nil {
		return err
	}
	return tx.Commit()
}

// ClientAutoUpdateEnabled 读取客户端自动升级开关。空串与未知写法按未设置
// 处理，默认开启，与其他 serve 开关共用 switchstate.Parse 的解析规则。
func (s *Store) ClientAutoUpdateEnabled() (bool, error) {
	value, present, err := s.GetSetting(ClientAutoUpdateSettingKey)
	if err != nil || !present {
		return true, err
	}
	switch switchstate.Parse(value) {
	case switchstate.On:
		return true, nil
	case switchstate.Off:
		return false, nil
	default:
		return true, nil
	}
}
