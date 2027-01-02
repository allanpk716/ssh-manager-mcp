// Package webuiops 把运维模块适配成 Web UI 的窄接口，页面处理器因此不接
// 触数据库结构和文件布局。
package webuiops

import (
	"context"

	"errors"

	"ssh-manager-mcp/internal/ops"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/updater"
	"ssh-manager-mcp/internal/webui"
)

type managerStore struct {
	manager  *ops.Manager
	updates  *ops.UpdateService
	restarts *ops.RestartService
}

type openerStore struct {
	open    func() (*ops.Manager, func(), error)
	updates *ops.UpdateService
}

// FromManager 把一个已挂在解锁存储上的运维模块适配给 Web UI。
func FromManager(manager *ops.Manager) webui.OpsStore {
	return managerStore{manager: manager}
}

// errUpdatesNotWired 表示适配器未挂升级服务；权威端升级页接入前不会走到。
var errUpdatesNotWired = errors.New("升级服务未接线")

// errRestartNotWired 表示权威端适配器未挂服务重启服务。
var errRestartNotWired = errors.New("服务重启未接线")

// FromManagerWithUpdates 在运维模块上挂升级服务；升级服务由调用方在进程内
// 共享，保证同一时间只允许一个升级。
func FromManagerWithUpdates(manager *ops.Manager, updates *ops.UpdateService) webui.OpsStore {
	return managerStore{manager: manager, updates: updates}
}

// FromManagerWithAuthorityUpdates 同时挂上升级服务与服务重启服务，供权威
// 端 Web UI 使用。
func FromManagerWithAuthorityUpdates(manager *ops.Manager, updates *ops.UpdateService, restarts *ops.RestartService) webui.OpsStore {
	return managerStore{manager: manager, updates: updates, restarts: restarts}
}

// RestartStore 把服务重启服务显式适配成 Web UI 的重启能力。
type RestartStore struct {
	restarts *ops.RestartService
}

// NewRestartStore 返回权威端 Web UI 可直接注入的重启能力。
func NewRestartStore(restarts *ops.RestartService) RestartStore {
	return RestartStore{restarts: restarts}
}

func (s RestartStore) RequestServiceRestart(sourceIP string, afterResponse func(func())) error {
	if s.restarts == nil {
		return errRestartNotWired
	}
	err := s.restarts.Request(ops.WebUISource(sourceIP), afterResponse)
	var auditErr *ops.RestartAuditWriteError
	if errors.As(err, &auditErr) {
		return &webui.OpsRestartAuditWriteError{Err: auditErr}
	}
	return err
}

// FromOpenerWithUpdates 组合按请求打开存储的运维模块与进程内共享的升级服务。
func FromOpenerWithUpdates(open func() (*ops.Manager, func(), error), updates *ops.UpdateService) webui.OpsStore {
	return openerStore{open: open, updates: updates}
}

// FromOpener 每次页面请求重新打开存储并挂上运维模块，调用结束后关闭。单
// 机回环 Web UI 没有常驻进程持有存储句柄，用这个入口避免长期占用。
func FromOpener(open func() (*ops.Manager, func(), error)) webui.OpsStore {
	return openerStore{open: open}
}

// clientAuditStore 只提供客户端本机审计读取，给客户端角色的回环 Web UI 使
// 用；权威 vault 审计在客户端角色没有入口，调用时返回明确错误。
type clientAuditStore struct {
	updates *ops.UpdateService
	pull    ops.ClientPullFunction
}

// ClientAuditStore 返回客户端角色的运维窄接口适配器。
func ClientAuditStore() webui.OpsStore {
	return clientAuditStore{}
}

// ClientAuditStoreWithUpdates 在客户端适配器上挂升级服务；客户端本机审计
// 仍读实例审计日志文件，升级按进程内共享的服务执行。
func ClientAuditStoreWithUpdates(updates *ops.UpdateService) webui.OpsStore {
	return clientAuditStore{updates: updates}
}

// ClientPageStoreWithUpdates 在客户端适配器上接入客户端页与立即同步；pull 由
// 命令行层注入，映射到 `cache pull` 共用的实现，避免包之间形成循环依赖。
func ClientPageStoreWithUpdates(updates *ops.UpdateService, pull ops.ClientPullFunction) webui.OpsStore {
	return clientAuditStore{updates: updates, pull: pull}
}

func (clientAuditStore) QueryAudit(query webui.OpsAuditQuery) ([]webui.OpsAuditRow, error) {
	return nil, errors.New("客户端角色没有权威 vault 审计入口")
}

func (clientAuditStore) QueryClientAudit(instance string, query webui.OpsAuditQuery) ([]webui.OpsAuditRow, error) {
	return clientAuditRows(instance, query)
}

func (clientAuditStore) ListSettings() ([]webui.OpsSetting, error) {
	return nil, errors.New("客户端角色没有设置管理入口")
}

func (clientAuditStore) ValidateSetting(key, value string) error {
	return errors.New("客户端角色没有设置管理入口")
}

func (clientAuditStore) SetSetting(key, value string, source webui.OpsWriteSource) error {
	return errors.New("客户端角色没有设置管理入口")
}

func (clientAuditStore) UnsetSetting(key string, source webui.OpsWriteSource) error {
	return errors.New("客户端角色没有设置管理入口")
}

func (clientAuditStore) ReadRole() (webui.OpsRole, error) {
	return webui.OpsRole{}, errors.New("客户端角色没有设置管理入口")
}

func (s clientAuditStore) CheckUpdate(instance string) (webui.OpsUpdateStatus, error) {
	if s.updates == nil {
		return webui.OpsUpdateStatus{}, errUpdatesNotWired
	}
	status, err := s.updates.Check(context.Background(), instance)
	if err != nil {
		return webui.OpsUpdateStatus{}, err
	}
	return webuiUpdateStatus(status), nil
}

func (s clientAuditStore) ApplyUpdate(instance, sourceIP string) (webui.OpsUpdateApplyResult, error) {
	if s.updates == nil {
		return webui.OpsUpdateApplyResult{}, errUpdatesNotWired
	}
	result, err := s.updates.Apply(context.Background(), ops.UpdateApplyRequest{
		Instance: instance, Source: ops.WebUISource(sourceIP),
	})
	if err != nil {
		return webui.OpsUpdateApplyResult{}, webuiUpdateError(err)
	}
	return webui.OpsUpdateApplyResult{
		OldVersion: result.OldVersion, NewVersion: result.NewVersion, Warning: result.Warning,
	}, nil
}

func (clientAuditStore) BackupStatus() (webui.OpsBackupStatus, error) {
	return webui.OpsBackupStatus{}, errors.New("客户端角色没有备份管理入口")
}

func (clientAuditStore) ReadBackupConfig() (webui.OpsBackupConfig, error) {
	return webui.OpsBackupConfig{}, errors.New("客户端角色没有备份管理入口")
}

func (clientAuditStore) SetupBackupConfig(config webui.OpsBackupConfig, passphrase []byte, source webui.OpsWriteSource) (webui.OpsBackupConfig, error) {
	return webui.OpsBackupConfig{}, errors.New("客户端角色没有备份管理入口")
}

func (clientAuditStore) SaveBackupConfig(config webui.OpsBackupConfig, source webui.OpsWriteSource) error {
	return errors.New("客户端角色没有备份管理入口")
}

func (clientAuditStore) CreateBackup(source webui.OpsWriteSource) (webui.OpsBackupCreateResult, error) {
	return webui.OpsBackupCreateResult{}, errors.New("客户端角色没有备份管理入口")
}

func (clientAuditStore) VerifyLatestBackup(source webui.OpsWriteSource) (webui.OpsBackupVerifyResult, error) {
	return webui.OpsBackupVerifyResult{}, errors.New("客户端角色没有备份管理入口")
}

func (s managerStore) QueryClientAudit(instance string, query webui.OpsAuditQuery) ([]webui.OpsAuditRow, error) {
	return clientAuditRows(instance, query)
}

func (s openerStore) QueryClientAudit(instance string, query webui.OpsAuditQuery) ([]webui.OpsAuditRow, error) {
	return clientAuditRows(instance, query)
}

// clientAuditRows 把运维模块读到的客户端本机审计行转换成 Web UI 展示行。
func clientAuditRows(instance string, query webui.OpsAuditQuery) ([]webui.OpsAuditRow, error) {
	rows, err := ops.ReadClientAuditMatching(instance, clientAuditMatcher(query), query.BeforeID, query.Limit)
	if err != nil {
		return nil, err
	}
	projectNames := ops.ReadClientProjectNames(instance)
	out := make([]webui.OpsAuditRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, webui.OpsAuditRow{
			ID: row.ID, TS: row.TS, ProjectID: row.ProjectID, ProjectName: projectNames[row.ProjectID],
			ServerID: row.ServerID,
			Action:   row.Action, Command: row.Command, Sudo: row.Sudo, Status: row.Status,
			ExitCode: row.ExitCode, DurationMS: row.DurationMS,
			Source: clientAuditSource(row), SourceIP: row.SourceIP,
		})
	}
	return out, nil
}

// clientAuditSource 补全电脑本机日志的来源：AI 会话写的行只有 AI 助手编号，
// 没有来源；不补的话，按「AI 执行的命令」筛选永远是空的。
func clientAuditSource(row store.AuditRow) string {
	if row.Source == "" && row.ProjectID != "" {
		return store.AuditSourceAgent
	}
	return row.Source
}

// clientAuditMatcher 把 Web UI 的查询条件换成电脑本机日志行的判断函数。
func clientAuditMatcher(query webui.OpsAuditQuery) func(row store.AuditRow) bool {
	return func(row store.AuditRow) bool {
		if query.Since != 0 && row.TS.Unix() < query.Since {
			return false
		}
		if query.Source != "" && clientAuditSource(row) != query.Source {
			return false
		}
		if query.SourceIP != "" && row.SourceIP != query.SourceIP {
			return false
		}
		if query.OwnerOnly && row.ProjectID != "" {
			return false
		}
		if !opsAuditValueMatches(query.Servers, row.ServerID) ||
			!opsAuditValueMatches(query.Projects, row.ProjectID) ||
			!opsAuditValueMatches(query.Actions, row.Action) ||
			!opsAuditValueMatches(query.Statuses, row.Status) {
			return false
		}
		if len(query.ExcludeActions) > 0 && opsAuditValueMatches(query.ExcludeActions, row.Action) {
			return false
		}
		return true
	}
}

func opsAuditValueMatches(values []string, value string) bool {
	if len(values) == 0 {
		return true
	}
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func (s openerStore) withManager(operation func(*ops.Manager) error) error {
	manager, closeStore, err := s.open()
	if err != nil {
		return err
	}
	defer closeStore()
	return operation(manager)
}

func (s managerStore) QueryAudit(query webui.OpsAuditQuery) ([]webui.OpsAuditRow, error) {
	rows, err := s.manager.QueryAudit(opsAuditQuery(query))
	if err != nil {
		return nil, err
	}
	out := make([]webui.OpsAuditRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, webui.OpsAuditRow{
			ID: row.ID, TS: row.TS, ProjectID: row.ProjectID, ProjectName: row.ProjectName,
			ServerID: row.ServerID, ServerName: row.ServerName, Action: row.Action,
			Command: row.Command, Sudo: row.Sudo, Status: row.Status,
			ExitCode: row.ExitCode, DurationMS: row.DurationMS,
			Source: row.Source, SourceIP: row.SourceIP,
		})
	}
	return out, nil
}

func (s managerStore) ListSettings() ([]webui.OpsSetting, error) {
	rows, err := s.manager.ListSettings()
	if err != nil {
		return nil, err
	}
	out := make([]webui.OpsSetting, 0, len(rows))
	for _, row := range rows {
		out = append(out, webui.OpsSetting{
			Key: row.Key, Type: webui.OpsSettingType(row.Type),
			StoredValue: row.StoredValue, CurrentValue: row.CurrentValue,
			DefaultValue: row.DefaultValue, Source: webui.OpsSettingSource(row.Source),
			Overridden: row.Overridden, CanBeOverridden: row.CanBeOverridden,
			Effect: row.Effect, Choices: opsChoices(row.Choices),
		})
	}
	return out, nil
}

func (s managerStore) ValidateSetting(key, value string) error {
	return s.manager.ValidateSetting(key, value)
}

func (s managerStore) SetSetting(key, value string, source webui.OpsWriteSource) error {
	return s.manager.SetSetting(key, value, ops.WebUISource(source.RemoteAddress))
}

func (s managerStore) UnsetSetting(key string, source webui.OpsWriteSource) error {
	return s.manager.UnsetSetting(key, ops.WebUISource(source.RemoteAddress))
}

func (s managerStore) ReadRole() (webui.OpsRole, error) {
	role, err := ops.ReadRole()
	if err != nil {
		return webui.OpsRole{}, err
	}
	return webui.OpsRole{
		RoleName: string(role.Role), SetupComplete: role.SetupComplete, Path: role.Path,
	}, nil
}

func (s openerStore) QueryAudit(query webui.OpsAuditQuery) ([]webui.OpsAuditRow, error) {
	var rows []webui.OpsAuditRow
	err := s.withManager(func(manager *ops.Manager) error {
		got, err := managerStore{manager: manager}.QueryAudit(query)
		rows = got
		return err
	})
	return rows, err
}

func (s managerStore) BackupStatus() (webui.OpsBackupStatus, error) {
	status, err := s.manager.BackupStatus()
	if err != nil {
		return webui.OpsBackupStatus{}, err
	}
	return webuiOpsBackupStatus(status), nil
}

func (s openerStore) BackupStatus() (webui.OpsBackupStatus, error) {
	var status webui.OpsBackupStatus
	err := s.withManager(func(manager *ops.Manager) error {
		got, err := managerStore{manager: manager}.BackupStatus()
		status = got
		return err
	})
	return status, err
}

func (s managerStore) ReadBackupConfig() (webui.OpsBackupConfig, error) {
	config, _, err := s.manager.ReadBackupConfig()
	return webuiOpsBackupConfig(config), err
}

func (s openerStore) ReadBackupConfig() (webui.OpsBackupConfig, error) {
	var config webui.OpsBackupConfig
	err := s.withManager(func(manager *ops.Manager) error {
		got, err := managerStore{manager: manager}.ReadBackupConfig()
		config = got
		return err
	})
	return config, err
}

func (s managerStore) SaveBackupConfig(config webui.OpsBackupConfig, source webui.OpsWriteSource) error {
	err := s.manager.SaveBackupConfig(opsBackupConfig(config), ops.WebUISource(source.RemoteAddress))
	return webuiOpsBackupConfigError(err)
}

func (s managerStore) SetupBackupConfig(config webui.OpsBackupConfig, passphrase []byte, source webui.OpsWriteSource) (webui.OpsBackupConfig, error) {
	got, err := s.manager.SetupBackupConfig(opsBackupConfig(config), passphrase, ops.WebUISource(source.RemoteAddress))
	return webuiOpsBackupConfig(got), webuiOpsBackupConfigError(err)
}

func (s openerStore) SetupBackupConfig(config webui.OpsBackupConfig, passphrase []byte, source webui.OpsWriteSource) (webui.OpsBackupConfig, error) {
	var got webui.OpsBackupConfig
	err := s.withManager(func(manager *ops.Manager) error {
		result, err := managerStore{manager: manager}.SetupBackupConfig(config, passphrase, source)
		got = result
		return err
	})
	return got, err
}

func (s openerStore) SaveBackupConfig(config webui.OpsBackupConfig, source webui.OpsWriteSource) error {
	return s.withManager(func(manager *ops.Manager) error {
		return managerStore{manager: manager}.SaveBackupConfig(config, source)
	})
}

func webuiOpsBackupConfig(config ops.BackupConfig) webui.OpsBackupConfig {
	return webui.OpsBackupConfig{
		Dir: config.Dir, Keep: config.Keep, PassphraseFile: config.PassphraseFile,
	}
}

func opsBackupConfig(config webui.OpsBackupConfig) ops.BackupConfig {
	return ops.BackupConfig{
		Dir: config.Dir, Keep: config.Keep, PassphraseFile: config.PassphraseFile,
	}
}

func webuiOpsBackupConfigError(err error) error {
	if err == nil {
		return nil
	}
	var configErr *ops.BackupConfigError
	if errors.As(err, &configErr) {
		return &webui.OpsBackupConfigError{Field: configErr.Field, Err: configErr.Err}
	}
	return err
}

func (s managerStore) CreateBackup(source webui.OpsWriteSource) (webui.OpsBackupCreateResult, error) {
	result, err := s.manager.CreateBackup(ops.WebUISource(source.RemoteAddress))
	return webui.OpsBackupCreateResult{File: result.File, Skipped: result.Skipped}, err
}

func (s openerStore) CreateBackup(source webui.OpsWriteSource) (webui.OpsBackupCreateResult, error) {
	var result webui.OpsBackupCreateResult
	err := s.withManager(func(manager *ops.Manager) error {
		got, err := managerStore{manager: manager}.CreateBackup(source)
		result = got
		return err
	})
	return result, err
}

func (s managerStore) VerifyLatestBackup(source webui.OpsWriteSource) (webui.OpsBackupVerifyResult, error) {
	result, err := s.manager.VerifyLatestBackup(ops.WebUISource(source.RemoteAddress))
	return webui.OpsBackupVerifyResult{
		File: result.File, OK: result.OK, FailureKind: result.FailureKind,
	}, err
}

func (s openerStore) VerifyLatestBackup(source webui.OpsWriteSource) (webui.OpsBackupVerifyResult, error) {
	var result webui.OpsBackupVerifyResult
	err := s.withManager(func(manager *ops.Manager) error {
		got, err := managerStore{manager: manager}.VerifyLatestBackup(source)
		result = got
		return err
	})
	return result, err
}

func webuiOpsBackupStatus(status ops.BackupStatus) webui.OpsBackupStatus {
	out := webui.OpsBackupStatus{
		ConfigPath: status.ConfigPath, ConfigError: status.ConfigError,
		ConfigMissing: status.ConfigMissing,
		TaskInstalled: status.TaskInstalled, TaskProbed: status.TaskProbed,
		TotalBackups: status.Total, LatestBackup: status.LatestName,
		LatestPath: status.LatestPath, LatestSize: status.LatestSize,
		LatestTime: status.LatestTime, HasLatest: status.HasLatest, Stale: status.Stale,
	}
	if status.Config != nil {
		out.ConfigDir = status.Config.Dir
		out.ConfigKeep = status.Config.Keep
		out.ConfigPassphraseFile = status.Config.PassphraseFile
	}
	if status.Verify != nil {
		out.Verify = &webui.OpsBackupVerifyState{
			File: status.Verify.File, OK: status.Verify.OK,
			FailureKind: status.Verify.FailureKind, At: status.Verify.At,
		}
	}
	return out
}

func (s openerStore) ListSettings() ([]webui.OpsSetting, error) {
	var rows []webui.OpsSetting
	err := s.withManager(func(manager *ops.Manager) error {
		got, err := managerStore{manager: manager}.ListSettings()
		rows = got
		return err
	})
	return rows, err
}

func (s openerStore) ValidateSetting(key, value string) error {
	return s.withManager(func(manager *ops.Manager) error {
		return managerStore{manager: manager}.ValidateSetting(key, value)
	})
}

func (s openerStore) SetSetting(key, value string, source webui.OpsWriteSource) error {
	return s.withManager(func(manager *ops.Manager) error {
		return managerStore{manager: manager}.SetSetting(key, value, source)
	})
}

func (s openerStore) UnsetSetting(key string, source webui.OpsWriteSource) error {
	return s.withManager(func(manager *ops.Manager) error {
		return managerStore{manager: manager}.UnsetSetting(key, source)
	})
}

func (s openerStore) ReadRole() (webui.OpsRole, error) {
	var role webui.OpsRole
	err := s.withManager(func(manager *ops.Manager) error {
		got, err := managerStore{manager: manager}.ReadRole()
		role = got
		return err
	})
	return role, err
}

func opsChoices(choices []ops.SettingChoice) []webui.OpsSettingChoice {
	if len(choices) == 0 {
		return nil
	}
	out := make([]webui.OpsSettingChoice, 0, len(choices))
	for _, choice := range choices {
		out = append(out, webui.OpsSettingChoice{Value: choice.Value, Label: choice.Label})
	}
	return out
}

func opsAuditQuery(query webui.OpsAuditQuery) ops.AuditQuery {
	return ops.AuditQuery{
		Since: query.Since, Servers: query.Servers, Projects: query.Projects,
		OwnerOnly: query.OwnerOnly, Actions: query.Actions, ExcludeActions: query.ExcludeActions,
		Statuses: query.Statuses, Source: query.Source, SourceIP: query.SourceIP,
		BeforeID: query.BeforeID, Limit: query.Limit,
	}
}

func (s managerStore) CheckUpdate(instance string) (webui.OpsUpdateStatus, error) {
	if s.updates == nil {
		return webui.OpsUpdateStatus{}, errUpdatesNotWired
	}
	status, err := s.updates.Check(context.Background(), instance)
	if err != nil {
		return webui.OpsUpdateStatus{}, err
	}
	return webuiUpdateStatus(status), nil
}

func (s managerStore) ApplyUpdate(instance, sourceIP string) (webui.OpsUpdateApplyResult, error) {
	if s.updates == nil {
		return webui.OpsUpdateApplyResult{}, errUpdatesNotWired
	}
	result, err := s.updates.Apply(context.Background(), ops.UpdateApplyRequest{
		Instance: instance, Source: ops.WebUISource(sourceIP),
	})
	if err != nil {
		return webui.OpsUpdateApplyResult{}, webuiUpdateError(err)
	}
	return webui.OpsUpdateApplyResult{
		OldVersion: result.OldVersion, NewVersion: result.NewVersion, Warning: result.Warning,
	}, nil
}

func (s managerStore) RequestServiceRestart(sourceIP string, afterResponse func(func())) error {
	if s.restarts == nil {
		return errRestartNotWired
	}
	err := s.restarts.Request(ops.WebUISource(sourceIP), afterResponse)
	var auditErr *ops.RestartAuditWriteError
	if errors.As(err, &auditErr) {
		return &webui.OpsRestartAuditWriteError{Err: auditErr}
	}
	return err
}

func (s openerStore) CheckUpdate(instance string) (webui.OpsUpdateStatus, error) {
	var status webui.OpsUpdateStatus
	err := s.withManager(func(manager *ops.Manager) error {
		got, err := managerStore{manager: manager, updates: s.updates}.CheckUpdate(instance)
		status = got
		return err
	})
	return status, err
}

func (s openerStore) ApplyUpdate(instance, sourceIP string) (webui.OpsUpdateApplyResult, error) {
	var result webui.OpsUpdateApplyResult
	err := s.withManager(func(manager *ops.Manager) error {
		got, err := managerStore{manager: manager, updates: s.updates}.ApplyUpdate(instance, sourceIP)
		result = got
		return err
	})
	return result, err
}

func webuiUpdateStatus(status ops.UpdateStatus) webui.OpsUpdateStatus {
	return webui.OpsUpdateStatus{
		CurrentVersion: status.CurrentVersion, RecommendedVersion: status.RecommendedVersion,
		LatestVersion: status.LatestVersion, LatestError: status.LatestError,
		TargetVersion: status.TargetVersion, AssetName: status.AssetName,
		CanUpgrade: status.CanUpgrade, Reason: status.Reason, Downgrade: status.Downgrade,
		NewerThanAuthority: status.NewerThanAuthority, IsClient: status.IsClient,
		PendingRestart: status.PendingRestart, PendingRestartVersion: status.PendingRestartVersion,
	}
}

// webuiUpdateError 把运维模块的升级错误换成 Web 窄接口的错误形态。
func webuiUpdateError(err error) error {
	if errors.Is(err, ops.ErrUpdateInProgress) {
		return &webui.OpsUpdateError{Step: webui.OpsUpdateStepInProgress, Message: "升级正在进行，请等待当前升级完成后重试。"}
	}
	if errors.Is(err, updater.ErrProgramUpdateBusy) {
		return &webui.OpsUpdateError{Step: webui.OpsUpdateStepInProgress, Message: "另一个升级正在替换同一个 sshmgr 程序文件；请等它结束后再试。"}
	}
	var updateErr *ops.UpdateError
	if errors.As(err, &updateErr) {
		return &webui.OpsUpdateError{Step: webui.OpsUpdateStep(updateErr.Step), Message: updateErr.Err.Error()}
	}
	return err
}
