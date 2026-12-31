package cli

import (
	"ssh-manager-mcp/internal/machineinit"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/webui"
)

// machineInitializer 把初始化模块适配成 Web UI 注入的窄接口。Web UI 包不
// 导入 machineinit，避免页面层与 serve Web UI 适配层形成导入环。
type machineInitializer struct{}

func (machineInitializer) ReadSnapshot() (webui.InitializationSnapshot, error) {
	snapshot, err := machineinit.ReadSnapshot()
	if err != nil {
		return webui.InitializationSnapshot{}, err
	}
	destination, err := machineinit.DecideUIDestination(snapshot)
	if err != nil {
		return webui.InitializationSnapshot{}, err
	}
	return initializationSnapshotView(snapshot, destination), nil
}

// initializationSnapshotView 把机器初始化快照与去向转换成向导需要的视图。
func initializationSnapshotView(snapshot machineinit.StateSnapshot, destination machineinit.UIDestination) webui.InitializationSnapshot {
	out := webui.InitializationSnapshot{}
	out.VaultReady = snapshot.VaultExists && snapshot.VaultOpenable
	if destination.Kind == machineinit.UIDestinationStandaloneWebUI {
		// 单机正式页面的去向不携带角色字段；它本身就说明本机角色是单机。
		out.Role = webui.InitializationRoleStandalone
	}
	switch destination.Step {
	case machineinit.WizardStepCreateVault:
		out.Step = webui.InitializationStepCreateVault
	case machineinit.WizardStepSetAdminPassword:
		out.Step = webui.InitializationStepSetAdminPassword
	case machineinit.WizardStepInstallServe:
		out.Step = webui.InitializationStepInstallServe
	default:
		out.Step = webui.InitializationStepChooseRole
	}
	switch destination.Role {
	case roles.RoleStandalone:
		out.Role = webui.InitializationRoleStandalone
	case roles.RoleServer:
		out.Role = webui.InitializationRoleServer
	case roles.RoleClient:
		out.Role = webui.InitializationRoleClient
	}
	return out
}

func (machineInitializer) SelectRoleWithoutVault(role webui.InitializationRole) error {
	return machineinit.SelectRoleWithoutVault(machineRole(role))
}

func (machineInitializer) Initialize(role webui.InitializationRole) (webui.InitializationResult, error) {
	result, err := machineinit.Initialize(machineRole(role))
	return webui.InitializationResult{MasterKeyPath: result.MasterKeyPath}, err
}

func (machineInitializer) ValidateAdminPassword(password, confirmation []byte) error {
	return machineinit.ValidateAdminPassword(password, confirmation)
}

func (machineInitializer) SetAdminPassword(password, confirmation []byte, source webui.InitializationWriteSource) (int64, error) {
	return machineinit.SetAdminPasswordForWebUI(password, confirmation, source.RemoteAddress)
}

func (machineInitializer) ProbeServeWebUI() (webui.ServeWebUIProbe, error) {
	state, err := machineinit.ProbeServeWebUI()
	if err != nil {
		return webui.ServeWebUIProbe{}, err
	}
	return webui.ServeWebUIProbe{
		Port: state.Port, Addresses: state.Addresses, AddressesKnown: state.Known,
		NeedsManualListen: state.NeedsManualListen, Running: state.Running,
	}, nil
}

func machineRole(role webui.InitializationRole) roles.Role {
	return roles.Role(role)
}
