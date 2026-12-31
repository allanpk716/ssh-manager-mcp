package webui

import (
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

// ServerListEntry 是服务器页列表与过滤视图的一行；AttentionReasons 携带注
// 意原因代号（no-credential、no-role、needs-passphrase），模板负责换成人
// 能读懂的文案。
type ServerListEntry struct {
	ID               string
	Name             string
	User             string
	Host             string
	Port             int
	AttentionReasons []string
	// ConnectionTest 是这台服务器条目最近一次完成的连接测试结果；从未
	// 测试时为空，列表卡片显示短状态行。
	ConnectionTest *ServerConnectionTestResultView
}

// ServerAddressNetworkOther 表示地址编辑行选择「其他（公网或未登记网络）」。
// 模板与浏览器脚本也使用字面值 other，两处改动时必须与这个常量同步。
const ServerAddressNetworkOther = "other"

// ServerCard 是服务器列表的一张卡片。它在列表行的基础上补充拓扑、授权与
// 同机账号数；字段名由模板逐项展示。
type ServerCard struct {
	ServerListEntry
	SiteID       string
	SitePath     string
	NetworkIDs   []string
	NetworkNames []string
	// NetworkAddresses 是设备全部网络成员地址，供列表搜索与展示复用。
	NetworkAddresses []string
	// PreferredNetworkAddress 是条目主机为空时卡片显示的首选网络地址，来
	// 自设备连接候选。
	PreferredNetworkAddress string
	SameMachineCount        int
	ClientCount             int
	// AssistantCount 是单机里能使用这台服务器的 AI 助手数量：各授权权
	// 限分组（Profile）上未吊销项目令牌的数量之和。
	AssistantCount   int
	SecretCount      int
	SharedStoreCount int
	SearchText       string
	// Standalone 表示这张卡片按单机口径渲染：AI 助手行、隐藏零值计数
	// 与口语化的注意原因。
	Standalone bool
}

// AttentionLabelList 把注意原因代号换成单机列表的口语化文案；未知代号
// 沿用通用映射。
func (c ServerCard) AttentionLabelList() []string {
	labels := make([]string, 0, len(c.AttentionReasons))
	for _, code := range c.AttentionReasons {
		switch code {
		case models.ReasonNoCredential:
			labels = append(labels, "还没有登录方式")
		case models.ReasonNeedsPassphrase:
			labels = append(labels, "私钥口令缺失")
		case serverAttentionConnectionTestFailed:
			labels = append(labels, "连接测试失败")
		default:
			labels = append(labels, attentionReasonLabel(code))
		}
	}
	return labels
}

// serverAttentionConnectionTestFailed 是单机列表专用的注意原因代号：最
// 近一次连接测试失败。它不出现在存储层，命令行 --attention 口径不变。
const serverAttentionConnectionTestFailed = "connection-test-failed"

// standaloneAttentionReasons 返回单机界面层的注意原因：只保留真正影响
// 使用的情形，过滤「未填用途」。底层 AttentionReasons 与命令行
// --attention 的口径不变；主页在合并后可复用这个函数。
func standaloneAttentionReasons(reasons []string) []string {
	out := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		if reason == models.ReasonNoRole {
			continue
		}
		out = append(out, reason)
	}
	return out
}

// isNoRoleAttentionReason 同时识别注意原因代号和页面文案。电脑的本地数据
// 来源会提前把代号换成文案；这里两种都认，避免只读页面提示只有中心机能
// 补全的信息。
func isNoRoleAttentionReason(reason string) bool {
	return reason == models.ReasonNoRole || reason == attentionReasonLabel(models.ReasonNoRole)
}

// standaloneListEntryAttentionReasons 在过滤「未填用途」之外，把最近一次
// 连接测试失败也计入单机列表的注意原因。
func standaloneListEntryAttentionReasons(
	reasons []string, connectionTest *ServerConnectionTestResultView,
) []string {
	out := standaloneAttentionReasons(reasons)
	if connectionTest != nil && connectionTest.State == ServerConnectionTestFailed {
		out = append(out, serverAttentionConnectionTestFailed)
	}
	return out
}

// serverEditionListEntryAttentionReasons 返回中心机列表的注意原因。没有
// 登记过地点或网络时，「未设角色」不当作问题；未挂凭据、待补私钥口令与
// 最近一次连接失败仍然照旧提示。
func serverEditionListEntryAttentionReasons(
	reasons []string, connectionTest *ServerConnectionTestResultView, hasTopology bool,
) []string {
	out := make([]string, 0, len(reasons)+1)
	for _, reason := range reasons {
		if !hasTopology && isNoRoleAttentionReason(reason) {
			continue
		}
		out = append(out, reason)
	}
	if connectionTest != nil && connectionTest.State == ServerConnectionTestFailed {
		out = append(out, serverAttentionConnectionTestFailed)
	}
	return out
}

// ServerListFilterView 是服务器列表搜索与筛选的当前值与可选项。
type ServerListFilterView struct {
	Query        string
	Site         string
	Network      string
	Attention    bool
	Sites        []ServerListOption
	Networks     []ServerListOption
	HasTopology  bool
	SiteLabel    string
	NetworkLabel string
	Pills        []ServerListFilterPill
	ClearAllHref string
	// Standalone 表示单机列表口径：少于 6 台隐藏搜索框、零服务器空状
	// 态、卡片显示 AI 助手行。
	Standalone bool
	// ShowSearch 控制搜索框是否显示；单机在服务器少于 6 台且没有搜索
	// 词时隐藏。
	ShowSearch bool
	// ShowAttentionFilter 控制「只看需要注意」是否显示：单机要有多于一
	// 台服务器，电脑要登记过地点或网络，中心机始终显示。
	ShowAttentionFilter bool
}

// ServerListOption 是服务器列表一个筛选选项；Note 说明地点层级或网络类
// 型，Count 是在其它条件不变时选择它会留下的服务器条目数。
type ServerListOption struct {
	Value string
	Label string
	Note  string
	Count int
}

// ServerListFilterPill 是列表上方一个可单独清除的当前筛选条件。
type ServerListFilterPill struct {
	Label string
	Href  string
}

// serverListUnregisteredSite 是「未登记地点」选项的保留值；真实地点标识
// 符不会使用两侧双下划线包裹的形式。
const serverListUnregisteredSite = "__unregistered__"

// ServerBatchResourceView 是批量操作抽屉里一个可继续选择的资源；Path 指
// 向加入 profile、授权密码、密钥与授权共享存储共用的服务器勾选页。
type ServerBatchResourceView struct {
	ID   string
	Name string
	Note string
	Path string
}

// ServerBatchView 是服务器列表多选后可继续的批量授权入口。
type ServerBatchView struct {
	Profiles     []ServerBatchResourceView
	Secrets      []ServerBatchResourceView
	SharedStores []ServerBatchResourceView
}

// ServerDetailView 是服务器详情页的展示数据，只含凭据状态，绝不含凭据内
// 容；AttentionReasons 携带注意原因代号，模板负责换成文案。
type ServerDetailView struct {
	ID               string
	Name             string
	User             string
	Host             string
	Port             int
	Shell            string
	CredentialType   string
	HasKeyPassphrase bool
	HasSudoPassword  bool
	Description      string
	Hardware         string
	Services         string
	Role             string
	Caveats          string
	Tags             []string
	ExposeHost       bool
	DeviceName       string
	HasDevice        bool
	// AttentionReasons 是注意原因代号列表，取值见 models 包的注意原因常
	// 量；页面判断不得依赖界面文案。
	AttentionReasons []string
	Revision         int64
	// Secrets 是这台服务器条目可写入的普通密码与密钥，不包含共享存储的挂载
	// 密码对应的密码与密钥，也不包含任何密码或密钥内容。
	Secrets []ServerDetailSecret
	// SecretChoices 是这台服务器条目可调整的全部普通密码、密钥与当前授权
	// 状态；电脑来源可以不填充，模板不向电脑显示表单。
	SecretChoices []ServerDetailSecretChoice
	// SharedStorages 是这台服务器条目可挂载的共享存储；同一个挂载密码机
	// 密项驱动多个共享时逐项展示。
	SharedStorages []ServerDetailSharedStorage
	// SharedStorageChoices 是这台服务器条目可调整的全部共享存储；同一
	// 个挂载密码对应的密码与密钥驱动的共享在同一勾选项里一起呈现。
	SharedStorageChoices []ServerDetailSharedStorageChoice
	// Profiles 是授予这台服务器条目的访问配置组。
	Profiles []ServerDetailProfile
	// ProfileChoices 是这台服务器条目可调整的全部访问配置组与当前授权
	// 状态；电脑来源可以不填充，模板不向电脑显示表单。
	ProfileChoices []ServerDetailProfileChoice
	// ShowDeliveryRecords 表示当前角色能否查看写入记录；单机与中心机为真，
	// 电脑为假。
	ShowDeliveryRecords bool
	// DeliveryRecords 是写到这台服务器条目的最新写入记录；只读展示，不携
	// 带任何密码或密钥内容。
	DeliveryRecords []SecretDeliveryRecordRow
	// SiblingSharedStorages 是同一台设备的其他服务器条目带来的共享存储
	// 可见性提示，不并入这台条目自己的授权分组。
	SiblingSharedStorages []ServerDetailSiblingSharedStorage
	// SiblingDeliveryRecords 是同一台设备的其他服务器条目写出的文件，仅
	// 作为整台机器上的可见性提示。
	SiblingDeliveryRecords []ServerDetailSiblingDeliveryRecord
	// ShowHostKeyAnchor 表示当前角色能否查看主机密钥锚信息区；电脑只
	// 读显示本地快照里的锚，不显示覆盖或删除入口。
	ShowHostKeyAnchor bool
	// HostKeyAnchor 是这个服务器条目自己的主机密钥锚；条目尚无锚时为
	// 空，模板显示还没有记录。
	HostKeyAnchor *ServerDetailHostKeyAnchor
	// ConnectionTest 是这个服务器条目最近一次完成的连接测试结果；从未
	// 测试时为空。该视图同时供页头短状态与连接卡片结果区复用。
	ConnectionTest *ServerConnectionTestResultView
}

// ShellTypeLabel 返回详情页「系统类型」一行的中文文案；未知代号原样返回。
func (d *ServerDetailView) ShellTypeLabel() string {
	if d == nil {
		return ""
	}
	switch d.Shell {
	case "posix":
		return "Linux 或 macOS"
	case "powershell":
		return "Windows（PowerShell）"
	case "cmd":
		return "Windows（cmd）"
	case "", "auto":
		return "自动识别"
	default:
		return d.Shell
	}
}

// ServerDetailHostKeyAnchor 是服务器详情页主机密钥锚信息区的展示数据：
// 指纹按存储里的锚完整渲染，不缩写。
type ServerDetailHostKeyAnchor struct {
	Fingerprint string
	// KeyAlgorithm 是这把主机密钥锚的算法；只有指纹且算法未知时使用固定
	// 中文说明。
	KeyAlgorithm string
	SourceLabel  string
	Device       string
	// HandshakeAddr 是学到这把锚时实际握手的地址；手工指纹锚没有这个
	// 地址，模板显示占位符。
	HandshakeAddr string
	PinnedAt      time.Time
}

// HostKeyAnchorSourceLabel 把存储里的主机密钥锚来源代码换成页面文案；未
// 知代码原样显示，避免把页面不认识的既有来源记录改成错误说法。
func HostKeyAnchorSourceLabel(code string) string {
	switch code {
	case store.PinSourceTofu:
		return "首次信任"
	case store.PinSourceForward:
		return "锚定转发"
	case store.PinSourceManual:
		return "手工锚定"
	case "":
		return "-"
	default:
		return code
	}
}

// ServerDetailSecret 是服务器详情页密码与密钥组的一行，不携带值、哈希或版本
// 号。
type ServerDetailSecret struct {
	ID              string
	Name            string
	Note            string
	EnvironmentName string
}

// ServerDetailSecretChoice 是固定服务器条目上一个普通密码与密钥的编辑勾选项。
type ServerDetailSecretChoice struct {
	ServerDetailSecret
	Checked bool
}

// ServerDetailSharedStorage 是服务器详情页共享存储组的一行。
type ServerDetailSharedStorage struct {
	ID                 string
	Name               string
	Note               string
	ProviderDeviceName string
	MountUser          string
	PasswordSecretID   string
	PasswordSecretName string
	Drive              string
	MountPoint         string
}

// ServerDetailSharedStorageChoice 是固定服务器条目上一组共享存储挂载能
// 力的编辑勾选项。
type ServerDetailSharedStorageChoice struct {
	PasswordSecretID   string
	PasswordSecretName string
	SharedStorages     []ServerDetailSharedStorage
	Checked            bool
}

// ServerDetailProfile 是服务器详情页 profile 授权组的一行。
type ServerDetailProfile struct {
	ID   string
	Name string
}

// ServerDetailProfileChoice 是固定服务器条目上一个访问配置组的编辑勾选项。
type ServerDetailProfileChoice struct {
	ServerDetailProfile
	Checked bool
}

// ServerDetailSiblingSharedStorage 是同设备共享存储提示区的一行，并注明
// 授权来源的服务器条目。
type ServerDetailSiblingSharedStorage struct {
	ServerDetailSharedStorage
	SourceServerID   string
	SourceServerName string
}

// ServerDetailSiblingDeliveryRecord 是同设备写入文件提示区的一行，并注明
// 授权来源的服务器条目。
type ServerDetailSiblingDeliveryRecord struct {
	SecretDeliveryRecordRow
	SourceServerID   string
	SourceServerName string
}

// ServerWriteSource 描述一次服务器写操作的来源地址；适配器把它写进审计行
// 的 Web UI 来源列。
type ServerWriteSource struct {
	RemoteAddress string
}

// ServerAddForm 是新增服务器表单的提交值。凭据字段只在处理器内存中短暂保
// 留，用于中心机重新验证后的一次续交；模板与审计都不回显它们。
type ServerAddForm struct {
	Name        string
	User        string
	Host        string
	Port        int
	Shell       string
	Description string
	Hardware    string
	Services    string
	Role        string
	Caveats     string
	Tags        []string
	ExposeHost  bool

	CredentialAction string
	Password         string
	KeySource        string
	KeyContent       string
	KeyPassphrase    string
	SudoPassword     string
	KeyFileError     error

	DeviceChoice        string
	SiteName            string
	DeviceName          string
	ExistingDeviceName  string
	AddressNetworks     []string
	AddressValues       []string
	PhysicalNetwork     string
	PhysicalAddress     string
	VirtualNetworkNames []string
	VirtualAddresses    []string
	// VirtualMemberRows 只在按下「再添加一个虚拟局域网成员」后使用，控制
	// 服务端渲染的行数；正常保存请求不携带它。
	VirtualMemberRows int
	ProfileIDs        []string
	DeviceNote        string
	ReturnTo          string
	// StagedCredential 表示这份表单值来自重新验证后的一次性暂存；只控制页
	// 面提示，不随表单提交。
	StagedCredential bool
}

// OtherDeviceAddForm 是新增不受管设备的提交值；只包含设备备注与地点信息，
// 不携带 SSH、凭据、profile、shell 或连接测试字段。
type OtherDeviceAddForm struct {
	Name                string
	Note                string
	SiteName            string
	PhysicalNetwork     string
	PhysicalAddress     string
	VirtualNetworkNames []string
	VirtualAddresses    []string
}

// OtherDeviceAddResultView 是不受管设备保存后的结果数据。
type OtherDeviceAddResultView struct {
	DeviceName string
	ReturnTo   string
}

// ServerAddResultView 是新增成功后的结果页数据；连接测试任务提供轮询状态
// 与保存事务携带的锚复制事实。
type ServerAddResultView struct {
	Detail     *ServerDetailView
	DeviceName string
	// PreferredNetworkAddress 是空主机条目的首选网络地址（本机起点）；
	// 主机非空或没有局域网候选时为空串，「连接」行照旧或退为「用户 · 端口 N」。
	PreferredNetworkAddress  string
	ProfileNames             []string
	ProfileNamesUnavailable  bool
	ConnectionTest           *ServerConnectionTestStatus
	ConnectionTestNotice     string
	ConnectionTestPollPath   string
	AnchorCopied             bool
	AnchorCopyFromServerName string
	AnchorCopyConflict       bool
	ReturnTo                 string
	FromServerDetail         bool
	ConnectionNetwork        string
	ConnectionAddress        string
	// Standalone 表示单机简化流程的完成页；有 AI 助手时主按钮回列表，
	// 没有时引导去连接第一个 AI 助手。
	Standalone    bool
	HasAssistants bool
	// ServerEdition 表示中心机简化流程的完成页；有电脑时主按钮回列表，
	// 没有时引导去让第一台电脑加入。
	ServerEdition bool
	HasClients    bool
}

// ConnectionTestResultView 返回共享结果片段使用的页面数据；结果缺失时按
// 状态给占位结果，避免空指针。
func (v *ServerAddResultView) ConnectionTestResultView() *ServerConnectionTestResultView {
	if v == nil || v.ConnectionTest == nil {
		return nil
	}
	if v.ConnectionTest.Result != nil {
		return v.ConnectionTest.Result
	}
	result := &ServerConnectionTestResultView{State: v.ConnectionTest.State}
	if v.ConnectionTest.State == ServerConnectionTestSucceeded {
		result.Succeeded = true
		return result
	}
	result.FailureLabel = firstNonEmpty(v.ConnectionTest.Message, "其他连接失败")
	return result
}

// ShellDetectedLabel 返回技术细节里系统类型探测结果的中文文案。
func (v *ServerAddResultView) ShellDetectedLabel() string {
	if v == nil || v.ConnectionTest == nil {
		return ""
	}
	return ServerShellTypeLabel(v.ConnectionTest.ShellDetected)
}

// ServerShellTypeLabel 把系统类型代号换成页面文案；未知代号原样返回，
// 供新增表单、完成页与详情页共用。
func ServerShellTypeLabel(shell string) string {
	switch shell {
	case "", "auto":
		return "自动识别"
	case "posix":
		return "Linux·macOS"
	case "powershell":
		return "Windows PowerShell"
	case "cmd":
		return "Windows 命令提示符"
	default:
		return shell
	}
}

// ServerAddFinishForm 是分步新增第 2、3 步的提交值。地点与 profile 都可
// 跳过；新地点在第 3 步最终提交时随授权一并保存。
type ServerAddFinishForm struct {
	ServerID      string
	SiteAction    string
	SiteID        string
	NewSiteParent string
	NewSiteName   string
	NewSiteNote   string
	ProfileIDs    []string
	ReturnTo      string
}

// ServerEditForm 是编辑提交。指针字段为 nil 表示这个字段没有变化；凭据动
// 作是 keep、password、key、key-passphrase、clear 之一。
type ServerEditForm struct {
	Name        *string
	Host        *string
	Port        *int
	User        *string
	Shell       *string
	Description *string
	Hardware    *string
	Services    *string
	Role        *string
	Caveats     *string
	// Tags 是解析后的标签列表；nil 表示这个字段没有变化。
	Tags       []string
	ExposeHost *bool

	CredentialAction string
	Password         string
	KeyContent       string
	KeyPassphrase    string
	SudoPassword     string
	ExpectedRevision int64
}

// ServerAddressRow 是服务器详情地址编辑弹层里的一行；Network 为 other 时表
// 示这行是服务器条目的其他地址。
type ServerAddressRow struct {
	Network string
	Address string
}

// ServerAddressListForm 是整份地址列表提交。空列表与空其他地址会真实表
// 示「没有地址」，由处理器先做整份校验。
type ServerAddressListForm struct {
	Rows             []ServerAddressRow
	ExpectedRevision int64
}

// ServerAddressListResultView 是地址列表保存后的页面结果。
type ServerAddressListResultView struct {
	Detail  *ServerDetailView
	Warning string
}

// NameValue 等取值方法给测试与模板读取可选字段，空值返回空串。
func (f ServerEditForm) NameValue() string        { return stringValue(f.Name) }
func (f ServerEditForm) DescriptionValue() string { return stringValue(f.Description) }
func (f ServerEditForm) RoleValue() string        { return stringValue(f.Role) }
func (f ServerEditForm) PasswordValue() string    { return f.Password }

func stringValue(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

// ServerEditResultView 是一次成功编辑后的结果；受影响服务器是共用凭据的
// 那批条目名字。
type ServerEditResultView struct {
	Detail          *ServerDetailView
	AffectedServers []string
}

// ServerFormError 表示服务器表单的提交内容校验失败；Message 是可直接显示
// 的中文提示，不含命令行参数名，也不含任何凭据内容。
type ServerFormError struct {
	Message string
}

func (e *ServerFormError) Error() string { return e.Message }

// ServerEditConflictView 表示编辑表单打开后服务器条目已被别的入口修改。
type ServerEditConflictView struct {
	Current *ServerDetailView
}

// ServerAccountNoteEdit 是同机账号说明保存里的一台条目：Note 是显示说明的
// 最终值，Revision 是表单打开时那台条目的修订号。
type ServerAccountNoteEdit struct {
	ServerID string
	Note     string
	Revision int64
}

// ServerDeletePreviewView 是删除影响清单。
type ServerDeletePreviewView struct {
	ServerID           string
	ServerName         string
	HasDevice          bool
	DeviceName         string
	AnchorCount        int
	ProfileNames       []string
	SharedStorageNames []string
	SecretNames        []string
	DeletedCredentials []string
	KeptCredentials    []string
	DeliveryRecords    []DeliveryRecordImpactView
	Digest             string
}

// DeliveryRecordImpactView 是删除影响清单里的一条密码与密钥写入记录。
type DeliveryRecordImpactView struct {
	ServerName  string
	Path        string
	SecretNames []string
}

// ErrServerNotFound 表示要操作的服务器条目不存在，页面按 404 处理。
var ErrServerNotFound = errors.New("服务器不存在")

// ServerDeletePreviewChanged 表示 owner 确认的删除预览与执行时的最新预览不
// 一致；Preview 是执行时重新组装的最新预览，页面直接渲染它供再次确认。
type ServerDeletePreviewChanged struct {
	Preview *ServerDeletePreviewView
}

func (e *ServerDeletePreviewChanged) Error() string {
	return "服务器删除预览已变化，未删除任何数据"
}

// ServerImportCandidateView 是导入候选清单里的一台机器。
type ServerImportCandidateView struct {
	Name string
	User string
	Host string
	Port int
	Note string
}

// ServerImportSkipView 是计划阶段跳过的一条记录。
type ServerImportSkipView struct {
	Name   string
	Reason string
}

// ServerProfileOption 是导入表单里的一个可选 profile。
type ServerProfileOption struct {
	ID   string
	Name string
}

// ServerImportPlanView 是导入候选页数据。
type ServerImportPlanView struct {
	Path         string
	MatchWarning bool
	ProfileID    string
	Candidates   []ServerImportCandidateView
	VaultSkipped []ServerImportSkipView
	ParseSkipped []ServerImportSkipView
	// Failed 是计划阶段已能确定会失败的候选。当前导入实现里失败都发生在
	// 执行阶段（插入写入），计划阶段无法判定任何失败，因此恒为空；页面
	// 仍显示这一组，计数为 0。
	Failed   []ServerImportSkipView
	Profiles []ServerProfileOption
}

// ServerImportEntryView 是导入结果里的一台机器状态。
type ServerImportEntryView struct {
	Name   string
	Status string
}

// ServerImportRunView 是导入执行结果：四类计数与补全队列。
type ServerImportRunView struct {
	Imported    int
	Skipped     int
	Failed      int
	Pending     int
	Entries     []ServerImportEntryView
	ImportedIDs []string
}

// ServerCompleteForm 是补全提交；凭据与 sudo 输入为空表示不变。
type ServerCompleteForm struct {
	Description   string
	Hardware      string
	Services      string
	Role          string
	Caveats       string
	SudoPassword  string
	Password      string
	KeyPassphrase string
}

func (f ServerCompleteForm) RoleValue() string { return f.Role }

// ServerCompleteResultView 是补全保存结果。
type ServerCompleteResultView struct {
	Detail          *ServerDetailView
	AffectedServers []string
}

// ServerWriter 是 Web UI 修改服务器数据的唯一入口。单机与中心机由服务器管
// 理模块适配实现；电脑不注册写路由，也不实现这个接口。
type ServerWriter interface {
	AddServer(form ServerAddForm, source ServerWriteSource) (*ServerAddResultView, error)
	FinishServerAdd(form ServerAddFinishForm, source ServerWriteSource) error
	AddOtherDevice(form OtherDeviceAddForm, source ServerWriteSource) (*OtherDeviceAddResultView, error)
	EditServer(id string, form ServerEditForm, source ServerWriteSource) (*ServerEditResultView, *ServerEditConflictView, error)
	// EditAccountNotes 在一个事务内保存多台同机账号的显示说明；任一台修订
	// 号不符整批回滚，冲突时返回那台条目的最新页面数据。
	EditAccountNotes(edits []ServerAccountNoteEdit, source ServerWriteSource) (*ServerEditConflictView, error)
	// EditServerAddresses 用一份最终清单同时保存网络成员与其他地址。
	EditServerAddresses(id string, form ServerAddressListForm, source ServerWriteSource) (*ServerAddressListResultView, *ServerEditConflictView, error)
	DeleteServerPreview(identifier string) (*ServerDeletePreviewView, error)
	DeleteServer(identifier, digest string, source ServerWriteSource) error
	// SharedCredentialServers 返回与这台服务器共用同一份登录凭据的服务器
	// 名字，补私钥口令前的提示需要它；列表含目标服务器本身。
	SharedCredentialServers(identifier string) ([]string, error)
	ImportPlan(path, profile string) (*ServerImportPlanView, error)
	ImportRun(path string, selected []string, profile string, source ServerWriteSource) (*ServerImportRunView, error)
	CompleteServer(id string, form ServerCompleteForm, source ServerWriteSource) (*ServerCompleteResultView, error)
	// ReplaceHostKeyPin 用 owner 输入的主机密钥指纹覆盖这个服务器条目的
	// 主机密钥锚；语义与 servers pin-hostkey 的 --fingerprint --force 一致。
	ReplaceHostKeyPin(id, fingerprint string, force bool, source ServerWriteSource) error
	// ClearHostKeyPin 删除这个服务器条目的主机密钥锚，幂等。
	ClearHostKeyPin(id string, source ServerWriteSource) error
}

const (
	serversPrefix           = "/ui/servers/"
	serverAddTypePath       = "/ui/add"
	serverAddFormPath       = "/ui/servers/new"
	serverWizardTestPath    = serverAddFormPath + "/test"
	serverWizardSitePath    = serverAddFormPath + "/site"
	serverWizardProfilePath = serverAddFormPath + "/profile"
	serverAddResultPath     = "/ui/servers/new/result"
	deviceAddFormPath       = "/ui/devices/new"
	// serverAddFormMaxRequestBody 是服务器与其他设备新增表单自己的请求体
	// 上限；密码与密钥上传沿用更小的机密值上限与专属错误说明。
	serverAddFormMaxRequestBody = 128 * 1024
	deviceAddResultPath         = "/ui/devices/new/result"
	serversImportPath           = "/ui/servers/import"
	serversPlanPath             = "/ui/servers/import/plan"
	serversRunPath              = "/ui/servers/import/run"
	serversCompletePath         = "/ui/servers/complete"
	serversResultPath           = "/ui/servers/complete/result"
)

// registerServerRoutes 注册服务器页路由。列表与详情所有角色可用；写路由只
// 在提供了写来源的角色注册，电脑的写路由不存在。
func (h *handler) registerServerRoutes() {
	h.mux.HandleFunc(serversPrefix, h.requireSession(h.handleServerEntry))
	if h.cfg.ServerWriter == nil {
		return
	}
	h.mux.HandleFunc(serverAddTypePath, h.requireSession(h.handleServerAddType))
	h.mux.HandleFunc(serverAddFormPath, h.requireSession(h.handleServerAddForm))
	h.mux.HandleFunc(serverWizardTestPath, h.requireSession(h.handleServerWizardTest))
	h.mux.HandleFunc(serverWizardSitePath, h.requireSession(h.handleServerWizardSite))
	h.mux.HandleFunc(serverWizardProfilePath, h.requireSession(h.handleServerWizardProfile))
	h.mux.HandleFunc(serverAddResultPath, h.requireSession(h.handleServerAddResult))
	h.mux.HandleFunc(deviceAddFormPath, h.requireSession(h.handleOtherDeviceAddForm))
	h.mux.HandleFunc(deviceAddResultPath, h.requireSession(h.handleOtherDeviceAddResult))
	h.mux.HandleFunc(serversImportPath, h.requireSession(h.handleServerImport))
	h.mux.HandleFunc(serversPlanPath, h.requireSession(h.handleServerImportPlan))
	h.mux.HandleFunc(serversRunPath, h.requireSession(h.handleServerImportRun))
	h.mux.HandleFunc(serversCompletePath, h.requireSession(h.handleServerComplete))
	h.mux.HandleFunc(serversResultPath, h.requireSession(h.handleServerCompleteResult))
}

// handleServerList 渲染服务器列表；attention=1 时只显示需要注意的服务器并
// 置顶。
func (h *handler) handleServerList(w http.ResponseWriter, r *http.Request) {
	rows, err := h.cfg.Servers.ServerList(h.requestClientInstance(r), false)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取服务器列表失败", "读取服务器列表失败，请稍后重试。")
		return
	}
	if h.cfg.Role == RoleStandalone {
		// 单机界面层过滤「未填用途」这类不影响使用的注意原因，并把连接
		// 测试失败计入；补全队列随同一口径生成。
		standaloneRows := make([]ServerListEntry, len(rows))
		copy(standaloneRows, rows)
		for index := range standaloneRows {
			standaloneRows[index].AttentionReasons = standaloneListEntryAttentionReasons(
				standaloneRows[index].AttentionReasons, standaloneRows[index].ConnectionTest)
		}
		rows = standaloneRows
	} else if h.cfg.Role == RoleServer {
		serverRows := make([]ServerListEntry, len(rows))
		copy(serverRows, rows)
		hasTopology := h.serverHasRegisteredTopology(r)
		for index := range serverRows {
			serverRows[index].AttentionReasons = serverEditionListEntryAttentionReasons(
				serverRows[index].AttentionReasons, serverRows[index].ConnectionTest, hasTopology,
			)
		}
		rows = serverRows
	} else if h.cfg.Role == RoleClient {
		// 电脑端看不到「未设角色」这类只在中心机补全时有意义的提示。
		clientRows := make([]ServerListEntry, len(rows))
		copy(clientRows, rows)
		for index := range clientRows {
			clientRows[index].AttentionReasons = serverEditionListEntryAttentionReasons(
				clientRows[index].AttentionReasons, clientRows[index].ConnectionTest, false,
			)
		}
		rows = clientRows
	}
	nextSteps, err := h.standaloneNextSteps(r)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取下一步引导失败", "读取服务器、权限分组与 MCP 访问令牌失败，请稍后重试。")
		return
	}
	cards, filter, batch, err := h.serverListViews(r, rows)
	if err != nil {
		h.logError(r, "组装服务器列表", err)
		h.renderError(w, r, http.StatusInternalServerError, "读取服务器列表失败", "读取地点、授权或电脑失败，请稍后重试。")
		return
	}
	cards = sortServerCardsAttentionFirst(cards)
	h.renderPage(w, r, http.StatusOK, "servers.tmpl", pageData{
		Title: "服务器", ServerList: rows, ServerCards: cards,
		ServerListFilter: filter, ServerBatch: batch, NextSteps: nextSteps,
		AttentionFilter: filter.Attention,
	})
}

// sortServerAttentionFirst 稳定地把需要注意的服务器排到最前。
func sortServerAttentionFirst(rows []ServerListEntry) []ServerListEntry {
	sorted := append([]ServerListEntry(nil), rows...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return len(sorted[i].AttentionReasons) > 0 && len(sorted[j].AttentionReasons) == 0
	})
	return sorted
}

func (h *handler) serverListViews(
	r *http.Request, rows []ServerListEntry,
) ([]ServerCard, *ServerListFilterView, *ServerBatchView, error) {
	query := r.URL.Query()
	filter := &ServerListFilterView{
		Query: strings.TrimSpace(query.Get("query")), Site: strings.TrimSpace(query.Get("site")),
		Network: strings.TrimSpace(query.Get("network")), Attention: query.Get("attention") == "1",
	}
	if h.cfg.Role == RoleStandalone {
		filter.Standalone = true
	}
	var topology *TopologyData
	if h.cfg.Topology != nil {
		var err error
		topology, err = h.cfg.Topology.Topology(h.requestClientInstance(r), TopologyProbeOriginSelf)
		if err != nil {
			return nil, nil, nil, err
		}
		filter.HasTopology = true
		// 只有登记过地点或网络才显示这两个筛选；没有登记过时空筛选只会
		// 制造噪音。
		filter.HasTopology = topologyHasFilterOptions(topology)
	}
	plainSuccessSummary := h.standaloneUsesPlainConnectionSummary(r, topology)
	if plainSuccessSummary {
		for index := range rows {
			if rows[index].ConnectionTest != nil {
				rows[index].ConnectionTest.PlainSuccessSummary = true
			}
		}
	}
	if !filter.HasTopology {
		filter.Site, filter.Network = "", ""
	}
	indexes := serverListTopologyIndexes(topology)
	filter.Sites, filter.Networks = indexes.siteOptions(topology), indexes.networkOptions(topology)
	profiles, clients, secrets, shares, err := h.serverListAuthorizationRows(r)
	if err != nil {
		return nil, nil, nil, err
	}
	profileIDsByServer, clientCountByProfile := serverProfileAuthorizationIndexes(profiles, clients)
	assistantCountByProfile := standaloneAssistantCountByProfile(profiles)
	secretCounts, shareCounts := serverResourceCounts(secrets, shares)
	allCards := make([]ServerCard, 0, len(rows))
	for _, row := range rows {
		card := ServerCard{
			ServerListEntry: row, SecretCount: secretCounts[row.Name],
			SharedStoreCount: shareCounts[row.ID],
		}
		if device, ok := indexes.deviceByServer[row.ID]; ok {
			card.SiteID, card.SitePath = device.SiteID, device.LocationPath
			card.NetworkIDs = indexes.networkIndexes.idsByDevice[device.ID]
			card.NetworkNames = indexes.networkIndexes.namesByDevice[device.ID]
			card.NetworkAddresses = indexes.networkIndexes.addressesByDevice[device.ID]
			if row.Host == "" {
				card.PreferredNetworkAddress = preferredNetworkAddress(device.Candidates)
			}
			card.SameMachineCount = len(device.Servers)
		}
		for _, profileID := range profileIDsByServer[row.ID] {
			card.ClientCount += clientCountByProfile[profileID]
			if h.cfg.Role == RoleStandalone {
				card.AssistantCount += assistantCountByProfile[profileID]
			}
		}
		if h.cfg.Role == RoleStandalone {
			card.Standalone = true
			card.AttentionReasons = standaloneListEntryAttentionReasons(
				card.AttentionReasons, card.ConnectionTest)
		}
		card.SearchText = strings.ToLower(strings.Join([]string{
			row.Name, row.User, row.Host, strconv.Itoa(row.Port), card.SitePath,
			strings.Join(card.NetworkNames, " "), strings.Join(card.NetworkAddresses, " "),
			strings.Join(row.AttentionReasons, " "),
		}, " "))
		allCards = append(allCards, card)
	}
	cards := make([]ServerCard, 0, len(allCards))
	for _, card := range allCards {
		if serverCardMatches(card, filter, indexes.siteTree) {
			cards = append(cards, card)
		}
	}
	countServerListOptions(allCards, filter, indexes.siteTree)
	filter.SiteLabel = serverListSelectedOptionLabel(filter.Sites, filter.Site)
	filter.NetworkLabel = serverListSelectedOptionLabel(filter.Networks, filter.Network)
	filter.Pills = serverListFilterPills(filter)
	filter.ClearAllHref = serverListFilterHref(filter, "all")
	filter.ShowSearch = true
	if len(rows) < 6 && filter.Query == "" {
		// 服务器不超过 5 台时搜索框帮不上忙，先把屏幕留给内容；带搜索词
		// 时照常显示，便于清除筛选。
		filter.ShowSearch = false
	}
	filter.ShowAttentionFilter = h.cfg.Role != RoleClient || filter.HasTopology
	if filter.Standalone {
		filter.ShowAttentionFilter = len(rows) > 1
	}
	return cards, filter, h.serverBatchView(profiles, secrets, shares), nil
}

// topologyHasFilterOptions 判断拓扑里是否有可用的地点或网络筛选选项；空
// 标识符的占位数据不算。
func topologyHasFilterOptions(topology *TopologyData) bool {
	if topology == nil {
		return false
	}
	sites, networks := 0, 0
	for _, site := range topology.Sites {
		if site.ID != "" {
			sites++
		}
	}
	for _, network := range topology.Networks {
		if network.ID != "" {
			networks++
		}
	}
	return sites > 0 || networks > 0
}

// standaloneAssistantCountByProfile 统计每个权限分组（Profile）上未吊销
// 的项目令牌数量，即单机口径的 AI 助手数量。
func standaloneAssistantCountByProfile(profiles []AccessProfileSummary) map[string]int {
	counts := map[string]int{}
	for _, profile := range profiles {
		for _, project := range profile.Projects {
			if project.Status != "revoked" && project.Name != "" {
				counts[profile.ID]++
			}
		}
	}
	return counts
}

type serverListNetworkIndexes struct {
	idsByDevice       map[string][]string
	namesByDevice     map[string][]string
	addressesByDevice map[string][]string
}

type serverListTopologyOptions struct {
	sites          []ServerListOption
	networks       []ServerListOption
	siteTree       *models.SiteTree
	deviceByServer map[string]TopologyDevice
	networkIndexes serverListNetworkIndexes
}

func serverListTopologyIndexes(topology *TopologyData) serverListTopologyOptions {
	networks := map[string]TopologyNetwork{}
	options := serverListTopologyOptions{}
	if topology == nil {
		return options
	}
	siteModels := make([]*models.Site, 0, len(topology.Sites))
	for _, site := range topology.Sites {
		if site.ID == "" {
			continue
		}
		siteModels = append(siteModels, &models.Site{ID: site.ID, ParentID: site.ParentID, Name: site.Name})
	}
	// 地点包含判断复用领域层的 SiteTree，不另写一套父子遍历；页面选项
	// 顺序复用 eachSiteTreeNode，让下级地点跟在自己的上级后面。
	options.siteTree = models.NewSiteTree(siteModels)
	for _, network := range topology.Networks {
		networks[network.ID] = network
		if network.ID != "" {
			options.networks = append(options.networks, ServerListOption{
				Value: network.ID, Label: network.Name, Note: serverListNetworkNote(network),
			})
		}
	}
	options.deviceByServer = serverDeviceIndex(topology)
	options.networkIndexes = networkIndexesByDevice(topology.Memberships, networks)
	hasChildren := map[string]bool{}
	for _, site := range topology.Sites {
		hasChildren[site.ParentID] = true
	}
	eachSiteTreeNode(topology.Sites, func(site TopologySite, depth int) {
		note := ""
		if hasChildren[site.ID] {
			note = "包含全部下级地点"
		}
		options.sites = append(options.sites, ServerListOption{
			Value: site.ID, Label: site.LocationPath, Note: note,
		})
	})
	sort.Slice(options.networks, func(i, j int) bool { return options.networks[i].Label < options.networks[j].Label })
	return options
}

func (options serverListTopologyOptions) siteOptions(topology *TopologyData) []ServerListOption {
	if topology == nil {
		return nil
	}
	out := []ServerListOption{{Value: "", Label: "全部地点", Note: "不按地点限制"}}
	out = append(out, options.sites...)
	out = append(out, ServerListOption{
		Value: serverListUnregisteredSite, Label: "未登记地点",
		Note: "没有关联机器，或机器尚未选择地点",
	})
	return out
}

func (options serverListTopologyOptions) networkOptions(topology *TopologyData) []ServerListOption {
	if topology == nil {
		return nil
	}
	out := []ServerListOption{{Value: "", Label: "全部网络", Note: "不按网络限制"}}
	return append(out, options.networks...)
}

func serverListSelectedOptionLabel(options []ServerListOption, value string) string {
	if value == "" && len(options) > 0 {
		return options[0].Label
	}
	for _, option := range options {
		if option.Value == value {
			return option.Label
		}
	}
	return value
}

func serverListFilterPills(filter *ServerListFilterView) []ServerListFilterPill {
	var pills []ServerListFilterPill
	if filter.Site != "" {
		pills = append(pills, ServerListFilterPill{
			Label: "地点：" + serverListSelectedOptionLabel(filter.Sites, filter.Site),
			Href:  serverListFilterHref(filter, "site"),
		})
	}
	if filter.Network != "" {
		pills = append(pills, ServerListFilterPill{
			Label: "网络：" + serverListSelectedOptionLabel(filter.Networks, filter.Network),
			Href:  serverListFilterHref(filter, "network"),
		})
	}
	if filter.Query != "" {
		pills = append(pills, ServerListFilterPill{
			Label: "搜索：" + filter.Query,
			Href:  serverListFilterHref(filter, "query"),
		})
	}
	return pills
}

// serverListFilterHref 返回清掉 omit 后仍会生效的列表网址。omit 为
// query、site、network 时只清对应一项；omit 为 all 时清掉地点、网络与
// 搜索，保留不在胶囊里的「只看需要注意」开关。
func serverListFilterHref(filter *ServerListFilterView, omit string) string {
	values := url.Values{}
	if filter.Query != "" && omit != "query" && omit != "all" {
		values.Set("query", filter.Query)
	}
	if filter.Site != "" && omit != "site" && omit != "all" {
		values.Set("site", filter.Site)
	}
	if filter.Network != "" && omit != "network" && omit != "all" {
		values.Set("network", filter.Network)
	}
	if filter.Attention {
		values.Set("attention", "1")
	}
	if len(values) == 0 {
		return "/ui/servers/"
	}
	return "/ui/servers/?" + values.Encode()
}

func serverDeviceIndex(topology *TopologyData) map[string]TopologyDevice {
	deviceByServer := map[string]TopologyDevice{}
	for _, device := range topology.Devices {
		deviceByServer[device.ID] = device
		for _, server := range device.Servers {
			deviceByServer[server.ID] = device
		}
	}
	return deviceByServer
}

func networkIndexesByDevice(
	memberships []TopologyMembership, networks map[string]TopologyNetwork,
) serverListNetworkIndexes {
	indexes := serverListNetworkIndexes{
		idsByDevice: map[string][]string{}, namesByDevice: map[string][]string{},
		addressesByDevice: map[string][]string{},
	}
	for _, membership := range memberships {
		// 成员地址属于设备：即使网络行缺失，地址也要能被列表搜索命中。
		indexes.addressesByDevice[membership.DeviceID] = append(
			indexes.addressesByDevice[membership.DeviceID], membership.Address)
		if network, ok := networks[membership.NetworkID]; ok {
			indexes.idsByDevice[membership.DeviceID] = append(indexes.idsByDevice[membership.DeviceID], network.ID)
			indexes.namesByDevice[membership.DeviceID] = append(indexes.namesByDevice[membership.DeviceID], network.Name)
		}
	}
	return indexes
}

// serverPreferredNetworkAddress 返回空主机条目详情视图的首选网络地址：
// 以本机为起点读拓扑（与列表卡片、详情页页头同一起点），在设备连接候选
// 里取第一个物理局域网或虚拟局域网地址。主机非空、拓扑不可用、找不到设
// 备或没有候选时返回空串，调用方按退化形态显示。
func (h *handler) serverPreferredNetworkAddress(r *http.Request, detail *ServerDetailView) string {
	if detail == nil || detail.Host != "" || h.cfg.Topology == nil {
		return ""
	}
	data, err := h.cfg.Topology.Topology(h.requestClientInstance(r), TopologyProbeOriginSelf)
	if err != nil {
		return ""
	}
	for index := range data.Devices {
		if data.Devices[index].Name != detail.DeviceName {
			continue
		}
		return preferredNetworkAddress(data.Devices[index].Candidates)
	}
	return ""
}

// standaloneUsesPlainConnectionSummary 判断单机与中心机成功连接说明是否
// 需要省略地址与网络：只有完全没有登记网络时才使用这个短说明。
func (h *handler) standaloneUsesPlainConnectionSummary(r *http.Request, topology *TopologyData) bool {
	if h.cfg.Role != RoleStandalone && h.cfg.Role != RoleServer {
		return false
	}
	if topology == nil {
		if h.cfg.Topology == nil {
			return true
		}
		var err error
		if topology, err = h.cfg.Topology.Topology(h.requestClientInstance(r), TopologyProbeOriginSelf); err != nil {
			return false
		}
	}
	return len(topology.Networks) == 0
}

// serverHasRegisteredTopology 判断中心机是否登记过地点或网络。读取失败时
// 按已有数据处理，不因展示层错误扩大「需要注意」的范围。
func (h *handler) serverHasRegisteredTopology(r *http.Request) bool {
	if h.cfg.Topology == nil {
		return false
	}
	topology, err := h.cfg.Topology.Topology(h.requestClientInstance(r), TopologyProbeOriginSelf)
	if err != nil {
		return true
	}
	return topologyHasFilterOptions(topology)
}

// preferredNetworkAddress 把拓扑数据里的设备连接候选转成共享函数的
// 输入，取第一个物理局域网或虚拟局域网地址；列表卡片与详情页页头共
// 用，保证同一个条目在两处算出同一个结果。
func preferredNetworkAddress(candidates []TopologyCandidate) string {
	converted := make([]models.NetworkAddressCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		converted = append(converted, models.NetworkAddressCandidate{
			Address: candidate.Address, Source: models.DialAddressSource(candidate.Source),
		})
	}
	return models.PreferredNetworkAddress(converted)
}

func serverListNetworkNote(network TopologyNetwork) string {
	if network.Type != string(models.NetworkPhysical) {
		return "虚拟局域网 · 横跨多个地点"
	}
	networkRange := network.NetworkRange
	if networkRange == "" {
		networkRange = "未登记网段"
	}
	location := network.LocationPath
	if location == "" {
		location = "未登记覆盖地点"
	}
	return "物理局域网 · 网段 " + networkRange + " · 覆盖 " + location
}

func countServerListOptions(cards []ServerCard, filter *ServerListFilterView, siteTree *models.SiteTree) {
	for index, option := range filter.Sites {
		candidate := *filter
		candidate.Site = option.Value
		filter.Sites[index].Count = countServerCards(cards, &candidate, siteTree)
	}
	for index, option := range filter.Networks {
		candidate := *filter
		candidate.Network = option.Value
		filter.Networks[index].Count = countServerCards(cards, &candidate, siteTree)
	}
}

func countServerCards(cards []ServerCard, filter *ServerListFilterView, siteTree *models.SiteTree) int {
	count := 0
	for _, card := range cards {
		if serverCardMatches(card, filter, siteTree) {
			count++
		}
	}
	return count
}

func (h *handler) serverListAuthorizationRows(
	r *http.Request,
) ([]AccessProfileSummary, []ClientSummary, []SecretRow, []ShareRow, error) {
	if h.cfg.Access == nil {
		return nil, nil, nil, nil, nil
	}
	profiles, err := h.cfg.Access.ListProfiles()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	clients, err := h.cfg.Access.ListClients()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	var secrets []SecretRow
	if h.cfg.Secrets != nil {
		if secrets, err = h.cfg.Secrets.ListSecrets(h.requestClientInstance(r), "", ""); err != nil {
			return nil, nil, nil, nil, err
		}
	}
	var shares []ShareRow
	if h.cfg.Shares != nil {
		if shares, err = h.cfg.Shares.ListShares(h.requestClientInstance(r), "", ""); err != nil {
			return nil, nil, nil, nil, err
		}
	}
	return profiles, clients, secrets, shares, nil
}

func serverProfileAuthorizationIndexes(profiles []AccessProfileSummary, clients []ClientSummary) (
	map[string][]string, map[string]int,
) {
	profileIDsByServer := map[string][]string{}
	for _, profile := range profiles {
		for _, server := range profile.Servers {
			profileIDsByServer[server.ID] = append(profileIDsByServer[server.ID], profile.ID)
		}
	}
	clientCountByProfile := map[string]int{}
	for _, client := range clients {
		if !client.Revoked {
			clientCountByProfile[client.ProfileID]++
		}
	}
	return profileIDsByServer, clientCountByProfile
}

func serverResourceCounts(secrets []SecretRow, shares []ShareRow) (map[string]int, map[string]int) {
	secretCounts := map[string]int{}
	for _, secret := range secrets {
		for _, name := range secret.AllowedServers {
			secretCounts[name]++
		}
	}
	shareCounts := map[string]int{}
	for _, share := range shares {
		for _, server := range share.MountableServers {
			shareCounts[server.ID]++
		}
	}
	return secretCounts, shareCounts
}

func serverCardMatches(card ServerCard, filter *ServerListFilterView, siteTree *models.SiteTree) bool {
	if filter.Attention && len(card.AttentionReasons) == 0 {
		return false
	}
	if filter.Query != "" && !strings.Contains(card.SearchText, strings.ToLower(filter.Query)) {
		return false
	}
	if filter.Site != "" {
		if filter.Site == serverListUnregisteredSite {
			if card.SiteID != "" {
				return false
			}
		} else if siteTree == nil || !siteTree.Covers(filter.Site, card.SiteID) {
			return false
		}
	}
	if filter.Network != "" && !serverCardContains(card.NetworkIDs, filter.Network) {
		return false
	}
	return true
}

func serverCardContains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func (h *handler) serverBatchView(
	profiles []AccessProfileSummary, secrets []SecretRow, shares []ShareRow,
) *ServerBatchView {
	if !h.caps.CanWrite {
		return nil
	}
	view := &ServerBatchView{}
	for _, profile := range profiles {
		view.Profiles = append(view.Profiles, ServerBatchResourceView{
			ID: profile.ID, Name: profile.Name,
			Path: authorizationProfilesPath + "/" + profile.ID + authorizationServersSuffix,
		})
	}
	for _, secret := range secrets {
		view.Secrets = append(view.Secrets, ServerBatchResourceView{
			ID: secret.ID, Name: secret.Name, Note: secret.Note,
			Path: authorizationSecretsPath + "/" + secret.ID + authorizationServersSuffix,
		})
	}
	for _, share := range shares {
		view.SharedStores = append(view.SharedStores, ServerBatchResourceView{
			ID: share.ID, Name: share.Name, Note: share.Note,
			Path: authorizationSharesPath + "/" + share.ID + authorizationServersSuffix,
		})
	}
	return view
}

func sortServerCardsAttentionFirst(cards []ServerCard) []ServerCard {
	sorted := append([]ServerCard(nil), cards...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return len(sorted[i].AttentionReasons) > 0 && len(sorted[j].AttentionReasons) == 0
	})
	return sorted
}

// handleServerEntry 分发 /ui/servers/{id} 与 /ui/servers/{id}/edit|delete。
func (h *handler) handleServerEntry(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, serversPrefix)
	if rest == "" {
		h.handleServerList(w, r)
		return
	}
	id, action, hasAction := strings.Cut(rest, "/")
	if id == "" || strings.Contains(id, "/") {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	// batch 是服务器列表批量入口的保留路径段；存储生成的服务器条目标识
	// 符是 11 位 base64url 随机串，不会正好等于这个固定英文单词。
	if id == "batch" && hasAction {
		switch action {
		case "connection-test":
			if h.cfg.ServerWriter == nil || !h.caps.CanWrite {
				h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
				return
			}
			h.handleServerBatchConnectionTest(w, r)
			return
		case "location":
			if h.cfg.TopologyWriter == nil || !h.caps.CanWrite {
				h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
				return
			}
			h.handleServerBatchLocation(w, r)
			return
		}
	}
	if !hasAction {
		h.handleServerDetail(w, r, id)
		return
	}
	switch action {
	case "edit":
		if h.cfg.ServerWriter == nil {
			h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
			return
		}
		h.handleServerEdit(w, r, id)
	case "delete":
		if h.cfg.ServerWriter == nil {
			h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
			return
		}
		h.handleServerDelete(w, r, id)
	case "hostkey-pin":
		if h.cfg.ServerWriter == nil {
			h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
			return
		}
		h.handleServerHostKeyPin(w, r, id)
	case "hostkey-clear":
		if h.cfg.ServerWriter == nil {
			h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
			return
		}
		h.handleServerHostKeyClear(w, r, id)
	case "location":
		if h.cfg.TopologyWriter == nil {
			h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
			return
		}
		h.handleServerDetailLocation(w, r, id)
	case "address":
		if h.cfg.ServerWriter == nil {
			h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
			return
		}
		h.handleServerDetailAddressList(w, r, id)
	case "move":
		if h.cfg.TopologyWriter == nil {
			h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
			return
		}
		h.handleServerDetailMove(w, r, id)
	case "test":
		if h.cfg.ServerWriter == nil {
			h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
			return
		}
		h.handleServerDetailTest(w, r, id)
	default:
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
	}
}

// handleServerHostKeyPin 处理服务器详情页的主机密钥锚覆盖表单：中心机要
// 求最近重新输入过管理密码，指纹校验失败时回到详情页显示原因。
func (h *handler) handleServerHostKeyPin(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "覆盖服务器身份只接受 POST 请求。")
		return
	}
	detail, err := h.cfg.Servers.ServerDetail(h.requestClientInstance(r), id)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取服务器详情失败", "读取服务器详情失败，请稍后重试。")
		return
	}
	if detail == nil {
		h.renderError(w, r, http.StatusNotFound, "服务器不存在", "请求的服务器不存在。")
		return
	}
	if detail.HostKeyAnchor == nil {
		h.renderServerDetailNotice(w, r, detail, http.StatusBadRequest, "条目还没有服务器身份，不能覆盖。")
		return
	}
	detailPath := "/ui/servers/" + url.PathEscape(detail.ID)
	if !h.requireRecentReverify(w, r, detailPath) {
		return
	}
	if strings.TrimSpace(r.PostFormValue("fingerprint")) == "" {
		h.renderServerDetailNotice(w, r, detail, http.StatusBadRequest, "请输入要使用的主机密钥指纹。")
		return
	}
	err = h.cfg.ServerWriter.ReplaceHostKeyPin(detail.ID, r.PostFormValue("fingerprint"), true, ServerWriteSource{RemoteAddress: remoteIP(r)})
	if err != nil {
		var formErr *ServerFormError
		if errors.As(err, &formErr) {
			h.renderServerDetailNotice(w, r, detail, http.StatusBadRequest, formErr.Message)
			return
		}
		if errors.Is(err, ErrServerNotFound) {
			h.renderError(w, r, http.StatusNotFound, "服务器不存在", "请求的服务器不存在。")
			return
		}
		h.renderError(w, r, http.StatusInternalServerError, "覆盖服务器身份失败", "覆盖服务器身份失败，请稍后重试。")
		return
	}
	http.Redirect(w, r, detailPath+"?hostkey=updated", http.StatusSeeOther)
}

// handleServerHostKeyClear 处理服务器详情页的主机密钥锚删除表单：必须勾选
// 确认，中心机要求最近重新输入过管理密码。
func (h *handler) handleServerHostKeyClear(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "删除服务器身份只接受 POST 请求。")
		return
	}
	detail, err := h.cfg.Servers.ServerDetail(h.requestClientInstance(r), id)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取服务器详情失败", "读取服务器详情失败，请稍后重试。")
		return
	}
	if detail == nil {
		h.renderError(w, r, http.StatusNotFound, "服务器不存在", "请求的服务器不存在。")
		return
	}
	detailPath := "/ui/servers/" + url.PathEscape(detail.ID)
	if !h.requireRecentReverify(w, r, detailPath) {
		return
	}
	if r.PostFormValue("confirm") != "1" {
		h.renderServerDetailNotice(w, r, detail, http.StatusBadRequest, "请先勾选确认删除服务器身份。")
		return
	}
	if err := h.cfg.ServerWriter.ClearHostKeyPin(detail.ID, ServerWriteSource{RemoteAddress: remoteIP(r)}); err != nil {
		if errors.Is(err, ErrServerNotFound) {
			h.renderError(w, r, http.StatusNotFound, "服务器不存在", "请求的服务器不存在。")
			return
		}
		h.renderError(w, r, http.StatusInternalServerError, "删除服务器身份失败", "删除服务器身份失败，请稍后重试。")
		return
	}
	http.Redirect(w, r, detailPath+"?hostkey=cleared", http.StatusSeeOther)
}

// renderServerDetailNotice 带提示重新渲染服务器详情页；提示类型为空时按错
// 误提示样式显示。
func (h *handler) renderServerDetailNotice(
	w http.ResponseWriter, r *http.Request, detail *ServerDetailView, status int, notice string,
) {
	h.renderServerDetailPage(w, r, status, detail, notice, "")
}

// handleServerEdit 处理连接块内联编辑表单的提交。GET 只回到连接块并展开
// 表单；中心机未在 5 分钟内验证过管理密码时，凭据区域显示重新验证提
// 示，提交凭据时再检查一次。
func (h *handler) handleServerEdit(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method == http.MethodPost {
		h.handleServerEditPost(w, r, id)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "编辑页只接受 GET 与 POST 请求。")
		return
	}
	detail, err := h.cfg.Servers.ServerDetail(h.requestClientInstance(r), id)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取服务器详情失败", "读取服务器详情失败，请稍后重试。")
		return
	}
	if detail == nil {
		h.renderError(w, r, http.StatusNotFound, "服务器不存在", "请求的服务器不存在。")
		return
	}
	http.Redirect(w, r, serverDetailEditPath(detail.ID, serverDetailEditConnection), http.StatusSeeOther)
}

type serverEditView struct {
	Detail             *ServerDetailView
	Notice             string
	NeedsReverify      bool
	ReverifyPath       string
	SharedKeyServers   []string
	HasSharedKeyNotice bool
}

func (h *handler) serverEditView(r *http.Request, detail *ServerDetailView, notice string) *serverEditView {
	view := &serverEditView{Detail: detail, Notice: notice}
	if detail.CredentialType == string(models.CredPrivateKey) {
		if names, err := h.cfg.ServerWriter.SharedCredentialServers(detail.ID); err == nil {
			view.SharedKeyServers = names
			view.HasSharedKeyNotice = len(names) > 0
		}
	}
	if h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
		view.NeedsReverify = true
		view.ReverifyPath = reverifyPath("/ui/servers/" + url.PathEscape(detail.ID) + "/edit")
	}
	return view
}

func (h *handler) handleServerEditPost(w http.ResponseWriter, r *http.Request, id string) {
	detail, err := h.cfg.Servers.ServerDetail(h.requestClientInstance(r), id)
	if err != nil || detail == nil {
		h.renderError(w, r, http.StatusNotFound, "服务器不存在", "请求的服务器不存在。")
		return
	}
	scope := serverDetailEditScopeFromForm(r)
	switch scope {
	case serverDetailEditDescription:
		h.handleServerDescriptionEditPost(w, r, detail)
	case serverDetailEditAccounts:
		h.handleServerAccountNotesEditPost(w, r, detail)
	default:
		h.handleServerConnectionEditPost(w, r, detail)
	}
}

// handleServerConnectionEditPost 处理连接编辑弹层的提交：只解析连接字
// 段，缺省的说明与地址字段不会被清空。
func (h *handler) handleServerConnectionEditPost(w http.ResponseWriter, r *http.Request, detail *ServerDetailView) {
	if !h.mergeServerEditUpload(w, r) {
		return
	}
	form := h.parseServerEditForm(r, detail, serverDetailEditConnection)
	if serverFormWritesCredential(form) && h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
		http.Redirect(w, r, reverifyPath("/ui/servers/"+url.PathEscape(detail.ID)+"/edit"), http.StatusSeeOther)
		return
	}
	result, conflict, err := h.cfg.ServerWriter.EditServer(detail.ID, form, ServerWriteSource{RemoteAddress: remoteIP(r)})
	if err != nil {
		var formErr *ServerFormError
		if errors.As(err, &formErr) {
			view := h.serverEditView(
				r, editErrorDetail(r, detail, serverDetailEditConnection), formErr.Message,
			)
			h.renderServerDetailPageView(w, r, view.Detail, serverDetailRenderOptions{
				status: http.StatusBadRequest, drawer: serverDetailEditConnection, edit: view,
			})
			return
		}
		h.renderError(w, r, http.StatusInternalServerError, "保存服务器失败", "保存服务器失败，请稍后重试。")
		return
	}
	if conflict != nil {
		view := h.serverEditView(r, conflict.Current, "服务器条目已被其他入口修改，以下为最新值；请核对后重新提交。")
		h.renderServerDetailPageView(w, r, conflict.Current, serverDetailRenderOptions{
			status: http.StatusConflict, drawer: serverDetailEditConnection, edit: view,
		})
		return
	}
	h.redirectServerDetailSaved(w, r, result.Detail.ID, serverDetailEditConnection)
}

// handleServerDescriptionEditPost 处理说明编辑弹层的提交：只解析五个说明
// 字段，允许提交空值清空，不触碰连接与凭据字段。
func (h *handler) handleServerDescriptionEditPost(w http.ResponseWriter, r *http.Request, detail *ServerDetailView) {
	form := h.parseServerEditForm(r, detail, serverDetailEditDescription)
	result, conflict, err := h.cfg.ServerWriter.EditServer(detail.ID, form, ServerWriteSource{RemoteAddress: remoteIP(r)})
	if err != nil {
		var formErr *ServerFormError
		if errors.As(err, &formErr) {
			current := editErrorDetail(r, detail, serverDetailEditDescription)
			h.renderServerDetailPageView(w, r, current, serverDetailRenderOptions{
				status: http.StatusBadRequest, notice: formErr.Message, drawer: serverDetailEditDescription,
			})
			return
		}
		h.renderError(w, r, http.StatusInternalServerError, "保存服务器失败", "保存服务器失败，请稍后重试。")
		return
	}
	if conflict != nil {
		h.renderServerDetailPageView(w, r, conflict.Current, serverDetailRenderOptions{
			status: http.StatusConflict,
			notice: "服务器条目已被其他入口修改，以下为最新值；请核对后重新提交。",
			drawer: serverDetailEditDescription,
		})
		return
	}
	h.redirectServerDetailSaved(w, r, result.Detail.ID, serverDetailEditDescription)
}

// handleServerAccountNotesEditPost 处理同机账号说明弹层：只过滤出同一台
// 机器上有变化的账号并校验修订号，然后在一个事务内整批写入说明；登录信
// 息不在这一层提交。
func (h *handler) handleServerAccountNotesEditPost(w http.ResponseWriter, r *http.Request, detail *ServerDetailView) {
	drafts := map[string]string{}
	edits := make([]ServerAccountNoteEdit, 0, len(r.PostForm))
	for key, values := range r.PostForm {
		if !strings.HasPrefix(key, "account_note_") || len(values) == 0 {
			continue
		}
		accountID := strings.TrimPrefix(key, "account_note_")
		if accountID == "" {
			continue
		}
		sibling, err := h.cfg.Servers.ServerDetail(h.requestClientInstance(r), accountID)
		if err != nil || sibling == nil || !sibling.HasDevice ||
			sibling.DeviceName == "" || sibling.DeviceName != detail.DeviceName {
			continue
		}
		note := strings.TrimSpace(values[0])
		drafts[accountID] = note
		if note == sibling.Description {
			continue
		}
		rawRevision := strings.TrimSpace(r.PostFormValue("account_revision_" + accountID))
		revision, err := strconv.ParseInt(rawRevision, 10, 64)
		if err != nil {
			h.renderAccountNotesError(w, r, detail, &ServerFormError{
				Message: "账号说明的修订号无效，请重新打开编辑层后再保存。",
			}, nil, drafts)
			return
		}
		if revision != sibling.Revision {
			h.renderAccountNotesError(w, r, detail, nil, &ServerEditConflictView{Current: sibling}, drafts)
			return
		}
		edits = append(edits, ServerAccountNoteEdit{ServerID: accountID, Note: note, Revision: revision})
	}
	sort.Slice(edits, func(left, right int) bool { return edits[left].ServerID < edits[right].ServerID })
	conflict, err := h.cfg.ServerWriter.EditAccountNotes(edits, ServerWriteSource{RemoteAddress: remoteIP(r)})
	if err != nil {
		h.renderAccountNotesError(w, r, detail, err, nil, drafts)
		return
	}
	if conflict != nil {
		h.renderAccountNotesError(w, r, detail, nil, conflict, drafts)
		return
	}
	http.Redirect(
		w, r, serverDetailPath(detail.ID)+"?notice=saved-accounts"+serverDetailCardAnchor(serverDetailEditAccounts),
		http.StatusSeeOther,
	)
}

// renderAccountNotesError 按错误类型重新渲染账号说明弹层并保留输入。
func (h *handler) renderAccountNotesError(
	w http.ResponseWriter, r *http.Request, detail *ServerDetailView,
	err error, conflict *ServerEditConflictView, drafts map[string]string,
) {
	notice := "保存账号说明失败，请稍后重试。"
	status := http.StatusInternalServerError
	if conflict != nil {
		notice = "服务器条目已被其他入口修改，以下为最新值；请核对后重新提交。"
		status = http.StatusConflict
	} else {
		var formErr *ServerFormError
		if errors.As(err, &formErr) {
			notice = formErr.Message
			status = http.StatusBadRequest
		}
	}
	h.renderServerDetailPageView(w, r, detail, serverDetailRenderOptions{
		status: status, notice: notice, drawer: serverDetailEditAccounts, accountDrafts: drafts,
	})
}

// redirectServerDetailSaved 保存成功后回到统一详情页并定位对应卡片。
func (h *handler) redirectServerDetailSaved(w http.ResponseWriter, r *http.Request, id, scope string) {
	http.Redirect(
		w, r, serverDetailPath(id)+"?notice=saved-"+scope+serverDetailCardAnchor(scope), http.StatusSeeOther,
	)
}

// editErrorDetail 用提交值覆盖当前详情里属于指定编辑分区的字段，供校验
// 失败后重新渲染弹层时保留 owner 刚输入的内容；凭据字段一律不回显。
func editErrorDetail(r *http.Request, current *ServerDetailView, scope string) *ServerDetailView {
	submitted := *current
	_ = r.ParseForm()
	switch scope {
	case serverDetailEditDescription:
		submitted.Description = r.PostFormValue("description")
		submitted.Hardware = r.PostFormValue("hardware")
		submitted.Services = r.PostFormValue("services")
		submitted.Role = r.PostFormValue("role")
		submitted.Caveats = r.PostFormValue("special_handling")
	default:
		if v := r.PostFormValue("name"); v != "" {
			submitted.Name = v
		}
		if port, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("port"))); err == nil && port > 0 {
			submitted.Port = port
		}
		if v := r.PostFormValue("user"); v != "" {
			submitted.User = v
		}
		if v := r.PostFormValue("shell"); v != "" {
			submitted.Shell = v
		}
		if tags := parseTags(r.PostFormValue("tags")); tags != nil {
			submitted.Tags = tags
		}
		submitted.ExposeHost = r.PostFormValue("expose_host") == "1"
	}
	return &submitted
}

// parseServerEditForm 按编辑分区把提交值与当前值比对，只保留变化过的字
// 段，避免把没提交的字段当成空值清空。修订号取表单隐藏字段携带的值做乐
// 观锁；与当前修订号不一致时由写来源按冲突拒绝。
func (h *handler) parseServerEditForm(r *http.Request, current *ServerDetailView, scope string) ServerEditForm {
	form := ServerEditForm{CredentialAction: "keep"}
	if revision, err := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("revision")), 10, 64); err == nil {
		form.ExpectedRevision = revision
	}
	_ = r.ParseForm()
	changedString := func(submitted, current string) *string {
		if submitted != current {
			return &submitted
		}
		return nil
	}
	if scope == serverDetailEditDescription {
		form.Description = changedString(r.PostFormValue("description"), current.Description)
		form.Hardware = changedString(r.PostFormValue("hardware"), current.Hardware)
		form.Services = changedString(r.PostFormValue("services"), current.Services)
		form.Role = changedString(r.PostFormValue("role"), current.Role)
		form.Caveats = changedString(r.PostFormValue("special_handling"), current.Caveats)
		return form
	}
	if v := r.PostFormValue("name"); v != "" {
		form.Name = changedString(v, current.Name)
	}
	if v := r.PostFormValue("user"); v != "" {
		form.User = changedString(v, current.User)
	}
	if v := r.PostFormValue("shell"); v != "" {
		form.Shell = changedString(v, current.Shell)
	}
	if tags := parseTags(r.PostFormValue("tags")); strings.Join(tags, ",") != strings.Join(current.Tags, ",") {
		form.Tags = tags
	}
	if port, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("port"))); err == nil && port > 0 && port != current.Port {
		form.Port = &port
	}
	expose := r.PostFormValue("expose_host") == "1"
	if expose != current.ExposeHost {
		form.ExposeHost = &expose
	}
	action := r.PostFormValue("credential_action")
	switch action {
	case "password", "key", "key-passphrase", "clear":
		form.CredentialAction = action
	}

	form.Password = r.PostFormValue("password")
	form.KeyContent = r.PostFormValue("key")
	form.KeyPassphrase = r.PostFormValue("key_passphrase")
	form.SudoPassword = r.PostFormValue("sudo_password")
	return form
}

// serverFormWritesCredential 判断一次编辑提交是否写入密码、私钥、私钥口令
// 或 sudo 密码。
func serverFormWritesCredential(form ServerEditForm) bool {
	if form.SudoPassword != "" {
		return true
	}
	switch form.CredentialAction {
	case "password":
		return form.Password != ""
	case "key":
		return form.KeyContent != ""
	case "key-passphrase":
		return form.KeyPassphrase != ""
	case "clear":
		return true
	}
	return false
}

func parseTags(raw string) []string {
	var tags []string
	for _, item := range strings.Split(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			tags = append(tags, item)
		}
	}
	return tags
}

// handleServerDelete 渲染删除预览或处理确认提交。
func (h *handler) handleServerDelete(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method == http.MethodPost {
		if h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
			http.Redirect(w, r, reverifyPath("/ui/servers/"+url.PathEscape(id)+"/delete"), http.StatusSeeOther)
			return
		}
		digest := r.PostFormValue("digest")
		if digest == "" {
			h.renderError(w, r, http.StatusBadRequest, "删除服务器失败", "缺少预览摘要，请重新查看删除预览。")
			return
		}
		if err := h.cfg.ServerWriter.DeleteServer(id, digest, ServerWriteSource{RemoteAddress: remoteIP(r)}); err != nil {
			var changed *ServerDeletePreviewChanged
			if errors.As(err, &changed) && changed.Preview != nil {
				h.renderPage(w, r, http.StatusConflict, "servers-delete.tmpl", pageData{
					Title:               "删除 " + changed.Preview.ServerName,
					ServerDeletePreview: changed.Preview,
					ServerDeleteNotice:  "删除预览已变化，未删除任何数据。以下是最新的影响预览，请核对后重新确认。",
				})
				return
			}
			if errors.Is(err, ErrServerNotFound) {
				h.renderError(w, r, http.StatusNotFound, "服务器不存在", "请求的服务器不存在。")
				return
			}
			h.renderError(w, r, http.StatusInternalServerError, "删除服务器失败", "删除服务器失败，请稍后重试。")
			return
		}
		http.Redirect(w, r, serversPrefix, http.StatusSeeOther)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "删除确认页只接受 GET 与 POST 请求。")
		return
	}
	preview, err := h.cfg.ServerWriter.DeleteServerPreview(id)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取删除预览失败", "读取删除预览失败，请稍后重试。")
		return
	}
	if preview == nil {
		h.renderError(w, r, http.StatusNotFound, "服务器不存在", "请求的服务器不存在。")
		return
	}
	h.renderPage(w, r, http.StatusOK, "servers-delete.tmpl", pageData{
		Title: "删除 " + preview.ServerName, ServerDeletePreview: preview,
	})
}

// handleServerImport 是导入第一步：填写运行 Web UI 进程所在机器上的 SSH 配
// 置路径。
func (h *handler) handleServerImport(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != serversImportPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "导入页只接受 GET 请求。")
		return
	}
	h.renderPage(w, r, http.StatusOK, "servers-import.tmpl", pageData{Title: "导入 SSH 配置"})
}

// handleServerImportPlan 是导入第二步：候选清单，默认全选。POST 提交路径；
// GET 携带路径与 profile 查询参数时恢复同一张候选页。
func (h *handler) handleServerImportPlan(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		path := strings.TrimSpace(r.URL.Query().Get("path"))
		if path == "" {
			http.Redirect(w, r, serversImportPath, http.StatusSeeOther)
			return
		}
		h.renderServerImportPlan(w, r, path, r.URL.Query().Get("profile"))
		return
	}
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "候选清单只接受 GET 与 POST 请求。")
		return
	}
	h.renderServerImportPlan(w, r, strings.TrimSpace(r.PostFormValue("path")), r.PostFormValue("profile"))
}

// renderServerImportPlan 解析 SSH 配置并渲染候选页；GET 用于重新验证后按原
// 路径与 profile 恢复表单。
func (h *handler) renderServerImportPlan(w http.ResponseWriter, r *http.Request, path, profile string) {
	if path == "" {
		h.renderError(w, r, http.StatusBadRequest, "读取 SSH 配置失败", "SSH 配置路径不能为空。")
		return
	}
	plan, err := h.cfg.ServerWriter.ImportPlan(path, profile)
	if err != nil {
		h.renderPage(w, r, http.StatusBadRequest, "servers-import-plan.tmpl", pageData{
			Title: "导入 SSH 配置", ServerImportError: err.Error(),
		})
		return
	}
	h.renderPage(w, r, http.StatusOK, "servers-import-plan.tmpl", pageData{
		Title: "导入候选", ServerImportPlan: plan,
	})
}

// handleServerImportRun 是导入第三步：执行并显示四类计数与补全入口。
func (h *handler) handleServerImportRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "导入执行只接受 POST 请求。")
		return
	}
	path := strings.TrimSpace(r.PostFormValue("path"))
	if path == "" {
		h.renderError(w, r, http.StatusBadRequest, "导入失败", "SSH 配置路径不能为空。")
		return
	}
	profile := r.PostFormValue("profile")
	if profile != "" && h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
		resume := url.Values{"path": {path}, "profile": {profile}}
		http.Redirect(w, r, reverifyPath(serversPlanPath+"?"+resume.Encode()), http.StatusSeeOther)
		return
	}
	run, err := h.cfg.ServerWriter.ImportRun(path, r.PostForm["candidate"], profile, ServerWriteSource{RemoteAddress: remoteIP(r)})
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "导入失败", err.Error())
		return
	}
	queue := strings.Join(run.ImportedIDs, ",")
	h.renderPage(w, r, http.StatusOK, "servers-import-run.tmpl", pageData{
		Title: "导入结果", ServerImportRun: run, ServerCompleteQueue: queue,
		ImportedCount: run.Imported, SkippedCount: run.Skipped, FailedCount: run.Failed,
	})
}

// handleServerComplete 是逐台补全表单；队列与当前位置都在链接和表单里，服
// 务端不保存补全会话。
func (h *handler) handleServerComplete(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		h.handleServerCompletePost(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "补全页只接受 GET 与 POST 请求。")
		return
	}
	queue, position := completeQueueFromRequest(r)
	h.renderCompleteForm(w, r, queue, position, "", nil, http.StatusOK)
}

func completeQueueFromRequest(r *http.Request) (queue []string, position int) {
	queue = parseCompleteQueue(r.URL.Query().Get("queue"))
	position, _ = strconv.Atoi(r.URL.Query().Get("position"))
	if position < 0 {
		position = 0
	}
	return queue, position
}

// parseCompleteQueue 把链接或表单里的补全队列参数拆成服务器标识符列表。
func parseCompleteQueue(raw string) []string {
	var queue []string
	for _, item := range strings.Split(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			queue = append(queue, item)
		}
	}
	return queue
}

// completeCounts 是随补全队列一起传递的导入计数；「待补」始终按当前数据重
// 新计算，另外三个数字来自刚完成的导入或上一次页面。
type completeCounts struct {
	Imported int
	Skipped  int
	Failed   int
}

// requestCounts 从 POST 表单或 GET 查询读取导入计数；补全队列是无状态的，
// 计数只能跟着链接与表单走。
func requestCounts(r *http.Request) completeCounts {
	value := func(name string) int {
		if v := r.PostFormValue(name); v != "" {
			n, _ := strconv.Atoi(v)
			return n
		}
		n, _ := strconv.Atoi(r.URL.Query().Get(name))
		return n
	}
	counts := completeCounts{Imported: value("imported"), Skipped: value("skipped"), Failed: value("failed")}
	if counts.Imported < 0 {
		counts.Imported = 0
	}
	if counts.Skipped < 0 {
		counts.Skipped = 0
	}
	if counts.Failed < 0 {
		counts.Failed = 0
	}
	return counts
}

type serverCompleteView struct {
	Detail *ServerDetailView
	// PreferredNetworkAddress 是空主机条目的首选网络地址（本机起点）；
	// 主机非空或没有局域网候选时为空串，「连接」行照旧或退为「用户 · 端口 N」。
	PreferredNetworkAddress string
	Queue                   []string
	Position                int
	ShowPassword            bool
	ShowKeyPassphrase       bool
	SharedKeyServers        []string
	NeedsReverify           bool
	ReverifyPath            string
	Notice                  string
	Imported                int
	Skipped                 int
	Failed                  int
}

func (h *handler) renderCompleteForm(w http.ResponseWriter, r *http.Request, queue []string, position int, notice string, submitted *ServerCompleteForm, status int) {
	if position >= len(queue) {
		http.Redirect(w, r, completeResultPath(queue, requestCounts(r)), http.StatusSeeOther)
		return
	}
	detail, err := h.cfg.Servers.ServerDetail(h.requestClientInstance(r), queue[position])
	if err != nil || detail == nil {
		h.renderError(w, r, http.StatusNotFound, "读取补全目标失败", "补全目标服务器不存在，请从服务器列表重新进入补全。")
		return
	}
	if submitted != nil {
		// 校验失败后重新渲染时保留 owner 刚输入的元数据；凭据输入一律不
		// 回显。
		shown := *detail
		shown.Description = submitted.Description
		shown.Hardware = submitted.Hardware
		shown.Services = submitted.Services
		shown.Role = submitted.Role
		shown.Caveats = submitted.Caveats
		detail = &shown
	}
	detail.AttentionReasons = serverEditionListEntryAttentionReasons(
		detail.AttentionReasons, detail.ConnectionTest, h.serverHasRegisteredTopology(r),
	)
	counts := requestCounts(r)
	view := &serverCompleteView{
		Detail: detail, Queue: queue, Position: position, Notice: notice,
		PreferredNetworkAddress: h.serverPreferredNetworkAddress(r, detail),
		ShowPassword:            detail.CredentialType == "",
		ShowKeyPassphrase:       containsString(detail.AttentionReasons, models.ReasonNeedsPassphrase),
		Imported:                counts.Imported, Skipped: counts.Skipped, Failed: counts.Failed,
	}
	if view.ShowKeyPassphrase {
		if names, err := h.cfg.ServerWriter.SharedCredentialServers(detail.ID); err == nil {
			view.SharedKeyServers = names
		}
		if view.SharedKeyServers == nil {
			view.SharedKeyServers = []string{detail.Name}
		}
	}
	if h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
		view.NeedsReverify = true
		view.ReverifyPath = reverifyPath(completeResumePath(queue, position, counts))
	}
	h.renderPage(w, r, status, "servers-complete.tmpl", pageData{
		Title: "补全 " + detail.Name, ServerComplete: view, ServerCompleteQueue: strings.Join(queue, ","),
	})
}

func (h *handler) handleServerCompletePost(w http.ResponseWriter, r *http.Request) {
	queue := parseCompleteQueue(r.PostFormValue("queue"))
	position, _ := strconv.Atoi(r.PostFormValue("position"))
	counts := requestCounts(r)
	if position < 0 || position >= len(queue) {
		http.Redirect(w, r, completeResultPath(queue, counts), http.StatusSeeOther)
		return
	}
	switch r.PostFormValue("action") {
	case "end":
		http.Redirect(w, r, completeResultPath(queue, counts), http.StatusSeeOther)
		return
	case "skip":
		http.Redirect(w, r, completeResumePath(queue, position+1, counts), http.StatusSeeOther)
		return
	}
	id := queue[position]
	form := ServerCompleteForm{
		Description: r.PostFormValue("description"),
		Hardware:    r.PostFormValue("hardware"), Services: r.PostFormValue("services"),
		Role: r.PostFormValue("role"), Caveats: r.PostFormValue("special_handling"),
		SudoPassword: r.PostFormValue("sudo_password"), Password: r.PostFormValue("password"),
		KeyPassphrase: r.PostFormValue("key_passphrase"),
	}
	if (form.Password != "" || form.KeyPassphrase != "" || form.SudoPassword != "") &&
		h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
		http.Redirect(w, r, reverifyPath(completeResumePath(queue, position, counts)), http.StatusSeeOther)
		return
	}
	if _, err := h.cfg.ServerWriter.CompleteServer(id, form, ServerWriteSource{RemoteAddress: remoteIP(r)}); err != nil {
		var formErr *ServerFormError
		if errors.As(err, &formErr) {
			h.renderCompleteForm(w, r, queue, position, formErr.Message, &form, http.StatusBadRequest)
			return
		}
		h.renderError(w, r, http.StatusInternalServerError, "保存补全失败", "保存补全失败，请稍后重试。")
		return
	}
	http.Redirect(w, r, completeResumePath(queue, position+1, counts), http.StatusSeeOther)
}

// handleServerCompleteResult 是补全结果页；「待补」按当前数据重新计算。
func (h *handler) handleServerCompleteResult(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != serversResultPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "补全结果页只接受 GET 请求。")
		return
	}
	queue, _ := completeQueueFromRequest(r)
	pending := 0
	hasTopology := h.serverHasRegisteredTopology(r)
	for _, id := range queue {
		if detail, err := h.cfg.Servers.ServerDetail(h.requestClientInstance(r), id); err == nil && detail != nil {
			detail.AttentionReasons = serverEditionListEntryAttentionReasons(
				detail.AttentionReasons, detail.ConnectionTest, hasTopology,
			)
			if len(detail.AttentionReasons) > 0 {
				pending++
			}
		}
	}
	counts := requestCounts(r)
	h.renderPage(w, r, http.StatusOK, "servers-complete-result.tmpl", pageData{
		Title: "补全结果", ImportedCount: counts.Imported,
		SkippedCount: counts.Skipped, FailedCount: counts.Failed,
		PendingCount: pending,
	})
}

func completeResumePath(queue []string, position int, counts completeCounts) string {
	values := completeCountValues(counts)
	values.Set("queue", strings.Join(queue, ","))
	values.Set("position", strconv.Itoa(position))
	return serversCompletePath + "?" + values.Encode()
}

func completeResultPath(queue []string, counts completeCounts) string {
	values := completeCountValues(counts)
	values.Set("queue", strings.Join(queue, ","))
	return serversResultPath + "?" + values.Encode()
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

// completeCountValues 把导入计数编成查询参数，补全队列的每一步都带着它。
func completeCountValues(counts completeCounts) url.Values {
	return url.Values{
		"imported": {strconv.Itoa(counts.Imported)},
		"skipped":  {strconv.Itoa(counts.Skipped)},
		"failed":   {strconv.Itoa(counts.Failed)},
	}
}
