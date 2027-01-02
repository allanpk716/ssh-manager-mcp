package webui

// 本文件只保留机器地图与地点网络管理共用的只读数据结构、写入接口与路
// 由常量。旧网络拓扑图的画布接口（布局保存、拖动归类、只读 JSON）已随
// 机器地图删除；机器地图页面本身的数据组装在 machine_map.go。

const (
	// topologyPath 是机器地图页面；旧地址继续使用，页面内容已换。
	topologyPath = "/ui/topology/"

	// TopologyProbeOriginSelf 表示以本机机器作为实测或候选地址起点。
	TopologyProbeOriginSelf = "self"

	// topologyMeasurePath 提交一次「两台机器怎么连」的实测。
	topologyMeasurePath = "/ui/topology/measure"

	// 自动整理：发起、进度、取消、结果与写入。
	topologyOrganizeStartPath  = "/ui/topology/organize"
	topologyOrganizeRoundPath  = "/ui/topology/organize/round"
	topologyOrganizeCancelPath = "/ui/topology/organize/cancel"
	topologyOrganizeResultPath = "/ui/topology/organize/result"
	topologyOrganizeApplyPath  = "/ui/topology/organize/apply"

	// 登记问题：一键修正、不再提示与恢复提示。
	topologyIssueFixPath     = "/ui/topology/issues/fix"
	topologyIssueDismissPath = "/ui/topology/issues/dismiss"
	topologyIssueRestorePath = "/ui/topology/issues/restore"
)

// TopologySite 是机器地图里的一个地点，只携带只读呈现需要的字段。
// LocationPath 是从根到该地点的完整路径，例如「公司 / 一厂区 / 3 号楼」。
type TopologySite struct {
	ID           string `json:"id"`
	ParentID     string `json:"parent_id,omitempty"`
	Name         string `json:"name"`
	LocationPath string `json:"location_path"`
	Note         string `json:"note"`
}

// TopologyNetwork 是机器地图里的一个网络。Type 是 physical（物理局域
// 网）或 virtual（虚拟局域网）；物理局域网的 LocationPath 是它覆盖地点
// 的完整路径。
type TopologyNetwork struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Type          string `json:"type"`
	SiteID        string `json:"site_id"`
	SiteName      string `json:"site_name"`
	LocationPath  string `json:"location_path,omitempty"`
	Note          string `json:"note"`
	NetworkRange  string `json:"network_range"`
	BandwidthMbps int64  `json:"bandwidth_mbps"`
	Metered       bool   `json:"metered"`
}

// TopologyDeviceServer 是机器详情里的服务器条目摘要：名称、用户、端口与
// 主机密钥锚状态；不携带凭据与任何机密项。HasCredential 表示条目挂了登
// 录方式，机器地图据此判断它能否作为实测起点。
type TopologyDeviceServer struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	User          string `json:"user"`
	Host          string `json:"host"`
	Port          int    `json:"port"`
	Pinned        bool   `json:"pinned"`
	HasCredential bool   `json:"has_credential"`
}

// TopologySharedStorage 是设备作为提供方时的一处共享存储摘要。共享存储
// 详情页由共享存储规格提供，未合入前只显示名称。
type TopologySharedStorage struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// TopologyNetworkLink 是一条有方向的互通的局域网登记。
type TopologyNetworkLink struct {
	FromNetworkID string `json:"from_network_id"`
	ToNetworkID   string `json:"to_network_id"`
	Note          string `json:"note,omitempty"`
}

// TopologyCandidate 是按当前起点排序后的一个候选 SSH 地址。Source 是
// physical（同一物理局域网）、linked（互通的局域网）、virtual（虚拟局
// 域网）或 fallback（服务器条目兜底主机）。
type TopologyCandidate struct {
	Address     string `json:"address"`
	NetworkName string `json:"network_name,omitempty"`
	Source      string `json:"source"`
	ServerName  string `json:"server_name,omitempty"`
}

// TopologyDevice 是机器地图上的一台机器。Kind 是 server（有关联服务器
// 条目）、client（关联电脑）或 unmanaged（不受管机器）。
type TopologyDevice struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Note         string `json:"note"`
	Kind         string `json:"kind"`
	ClientName   string `json:"client_name,omitempty"`
	SiteID       string `json:"site_id,omitempty"`
	LocationPath string `json:"location_path,omitempty"`
	// LocationMismatches 非空时说明机器直接登记的地点不在某个物理局域
	// 网覆盖的地点及其下级里；只是提示，不代表写入被拦截。
	LocationMismatches []TopologyLocationMismatch `json:"location_mismatches,omitempty"`
	Servers            []TopologyDeviceServer     `json:"servers,omitempty"`
	SharedStorages     []TopologySharedStorage    `json:"shared_storages,omitempty"`
	Candidates         []TopologyCandidate        `json:"candidates,omitempty"`
	CandidateNotice    string                     `json:"candidate_notice,omitempty"`
}

// TopologyLocationMismatch 描述一台机器的地点与一个物理局域网覆盖的地
// 点不一致；两侧都写完整路径，页面原样展示。
type TopologyLocationMismatch struct {
	NetworkID           string `json:"network_id"`
	NetworkName         string `json:"network_name"`
	DeviceLocationPath  string `json:"device_location_path"`
	NetworkLocationPath string `json:"network_location_path"`
}

// TopologyMembership 是一台机器在一个网络里的成员行；登记顺序沿用存储
// 里的全表单调递增序号。
type TopologyMembership struct {
	DeviceID          string `json:"device_id"`
	NetworkID         string `json:"network_id"`
	Address           string `json:"address"`
	RegistrationOrder int64  `json:"registration_order"`
}

// TopologyLayoutCoordinate 与 TopologyContainerLayoutCoordinate 是旧网络
// 拓扑图保留下来的布局坐标。机器地图不再使用它们；字段保留是为了快照与
// 备份往返不丢数据。
type TopologyLayoutCoordinate struct {
	ViewKey  string  `json:"view_key"`
	DeviceID string  `json:"device_id"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
}

// TopologyContainerLayoutCoordinate 是布局坐标里的一个站点区域或网络分
// 组框坐标。EntityType 是 site 或 network。
type TopologyContainerLayoutCoordinate struct {
	ViewKey    string  `json:"view_key"`
	EntityType string  `json:"entity_type"`
	EntityID   string  `json:"entity_id"`
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
}

// TopologyLocalDevice 是运行时解析的本机机器。数据本身不设「中心机所在
// 机器」标记；Known 与 Reason 只来自本机状态文件的解析结果。
type TopologyLocalDevice struct {
	Known      bool   `json:"known"`
	DeviceID   string `json:"device_id,omitempty"`
	DeviceName string `json:"device_name,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// TopologyData 是机器地图页面一次读取到的全部只读数据。
type TopologyData struct {
	Sites                      []TopologySite                      `json:"sites"`
	Networks                   []TopologyNetwork                   `json:"networks"`
	Devices                    []TopologyDevice                    `json:"devices"`
	Memberships                []TopologyMembership                `json:"memberships"`
	Links                      []TopologyNetworkLink               `json:"links,omitempty"`
	LayoutCoordinates          []TopologyLayoutCoordinate          `json:"layout_coordinates"`
	ContainerLayoutCoordinates []TopologyContainerLayoutCoordinate `json:"container_layout_coordinates"`
	LocalDevice                TopologyLocalDevice                 `json:"local_device"`
}

// 主机密钥指纹复制结果的三种结论，供详情页生成成功提示。
const (
	TopologyAnchorCopyCopied   = "copied"
	TopologyAnchorCopyNone     = "none"
	TopologyAnchorCopyConflict = "conflict"
)

// TopologyServerMoveResult 是服务器条目改挂到另一台机器后的结果摘要；
// AnchorCopyNotice 描述同机同端口兄弟条目主机密钥锚的复制事实，
// AnchorCopyOutcome 是其中的结构化结论。
type TopologyServerMoveResult struct {
	ServerName        string
	FromDevice        string
	ToDevice          string
	AnchorNotice      string
	AnchorCopyOutcome string
}

// TopologySource 是 Web UI 读取机器地图数据的唯一入口。instance 是电脑
// 缓存实例名，空串表示默认实例；单机与中心机来源忽略它。
type TopologySource interface {
	Topology(instance, from string) (*TopologyData, error)
}

// TopologyNameNotFoundError 表示写请求里的设备、网络或站点不存在；接口
// 按 404 返回，其余校验错误按 400 返回。
type TopologyNameNotFoundError struct {
	Message string
}

func (e *TopologyNameNotFoundError) Error() string { return e.Message }

// TopologyInvalidInputError 表示用户输入或请求内容不合法；接口按 400 返回
// 其中的中文提示。
type TopologyInvalidInputError struct {
	Message string
}

func (e *TopologyInvalidInputError) Error() string { return e.Message }

// TopologyWriteSource 描述一次机器地图写请求的来源地址，适配层把它写进
// 审计行。
type TopologyWriteSource struct {
	RemoteAddress string
}

// TopologyLocationChanges 表示地点的一次部分更新；指针为空的字段保持
// 不变，Parent 指向空字符串表示改为根地点。
type TopologyLocationChanges struct {
	Name   *string
	Parent *string
	Note   *string
}

// TopologyNetworkInput 是地点与网络页提交的一个新网络。Type 是 physical
// 或 virtual；Site 是物理局域网覆盖地点的完整路径。
type TopologyNetworkInput struct {
	Name          string
	Type          string
	Site          string
	NetworkRange  string
	BandwidthMbps int64
	Metered       bool
}

// TopologyNetworkChanges 表示网络的一次部分更新；类型登记后不可修改。
type TopologyNetworkChanges struct {
	Name          *string
	Site          *string
	NetworkRange  *string
	BandwidthMbps *int64
	Metered       *bool
}

// TopologyWriter 是 Web UI 修改地点、网络与互通登记的唯一入口。单机与中
// 心机由适配层实现；电脑不提供，写路由也不注册。
type TopologyWriter interface {
	// AddNetworkMembership 把一台机器加入网络并登记地址；地点与网络页
	// 的空页引导表单使用它。
	AddNetworkMembership(device, network, address string, source TopologyWriteSource) (string, error)
	// 地点与网络管理页的写入；实现必须复用存储层的地点树与网络函数，
	// 保证成环、删除守卫、审计与快照修订号行为一致。
	AddLocation(name, parent, note string, source TopologyWriteSource) (string, error)
	EditLocation(ref string, changes TopologyLocationChanges, source TopologyWriteSource) (string, error)
	DeleteLocation(ref string, source TopologyWriteSource) (string, error)
	AddManagedNetwork(input TopologyNetworkInput, source TopologyWriteSource) (string, error)
	EditManagedNetwork(name string, changes TopologyNetworkChanges, source TopologyWriteSource) (string, error)
	// AddManagedNetworkLink 登记一个方向的互通关系；both 为真时同批登记
	// 反方向，两个方向要么一起成功、要么一起失败。
	AddManagedNetworkLink(from, to string, both bool, source TopologyWriteSource) (string, error)
	// RemoveManagedNetworkLink 删除一个方向的互通关系。
	RemoveManagedNetworkLink(from, to string, source TopologyWriteSource) (string, error)
	// EditDeviceSite 修改一台机器直接登记的地点；实现必须复用存储层的设
	// 备编辑函数，保证地点引用解析、审计与快照修订号一致。
	EditDeviceSite(device, siteRef string, source TopologyWriteSource) (string, error)
	// EditDeviceSites 把多台机器的地点改为同一个目标；实现必须在一次事
	// 务里写完全部设备并各写一条现有机器地点修改审计，任一台失败整批
	// 不变。
	EditDeviceSites(devices []string, siteRef string, source TopologyWriteSource) error
	// MoveServerToDevice 把服务器条目改挂到另一台机器，与命令行
	// devices move-server 走同一个存储函数。
	MoveServerToDevice(serverIdentifier, device string, source TopologyWriteSource) (TopologyServerMoveResult, error)
}

// registerTopologyRoutes 注册机器地图页面与它的表单接口。没有拓扑来源的
// 构造（例如初始化向导）不注册任何路由，导航也不显示入口。
func (h *handler) registerTopologyRoutes() {
	if h.cfg.Topology == nil {
		return
	}
	h.mux.HandleFunc(topologyPath, h.requireSession(h.handleMachineMapPage))
	if h.cfg.TopologyRouteMeasure != nil {
		h.mux.HandleFunc(topologyMeasurePath, h.requireSession(h.handleMachineMapMeasure))
	}
	if h.cfg.TopologyOrganizer == nil {
		return
	}
	h.mux.HandleFunc(topologyOrganizeStartPath, h.requireSession(h.handleMachineMapOrganizeStart))
	h.mux.HandleFunc(topologyOrganizeRoundPath, h.requireSession(h.handleMachineMapOrganizeRound))
	h.mux.HandleFunc(topologyOrganizeCancelPath, h.requireSession(h.handleMachineMapOrganizeCancel))
	h.mux.HandleFunc(topologyOrganizeResultPath, h.requireSession(h.handleMachineMapOrganizeResult))
	h.mux.HandleFunc(topologyOrganizeApplyPath, h.requireSession(h.handleMachineMapOrganizeApply))
	h.mux.HandleFunc(topologyIssueFixPath, h.requireSession(h.handleMachineMapIssueFix))
	h.mux.HandleFunc(topologyIssueDismissPath, h.requireSession(h.handleMachineMapIssueDismiss))
	h.mux.HandleFunc(topologyIssueRestorePath, h.requireSession(h.handleMachineMapIssueRestore))
}
