package models

// NetworkSuggestionKind 是网络登记整理建议的种类代号。代号面向程序与
// 审计使用，呈现层负责把代号翻译成中文标题。
type NetworkSuggestionKind string

const (
	// SuggestionAddAddress 表示把识别到的地址登记到已有网络，或登记到
	// 另一条新建网络建议描述的网络。
	SuggestionAddAddress NetworkSuggestionKind = "add-address"
	// SuggestionCreateNetwork 表示新建一个物理局域网或虚拟局域网。
	SuggestionCreateNetwork NetworkSuggestionKind = "create-network"
	// SuggestionMoveAddress 表示把一条已登记的网络成员移动到另一个网络。
	SuggestionMoveAddress NetworkSuggestionKind = "move-address"
	// SuggestionUpdateAddress 表示修改一条已登记网络成员的地址。
	SuggestionUpdateAddress NetworkSuggestionKind = "update-address"
	// SuggestionRemoveAddress 表示删除一条明显错误的网络成员登记。
	SuggestionRemoveAddress NetworkSuggestionKind = "remove-address"
	// SuggestionFillSite 表示给没有登记地点的机器补上地点。
	SuggestionFillSite NetworkSuggestionKind = "fill-site"
	// SuggestionAddLink 表示登记两个网络之间的互通关系。
	SuggestionAddLink NetworkSuggestionKind = "add-link"
	// SuggestionCreateLocalDevice 表示把运行 sshmgr 的这台电脑新建成
	// 机器地图里的一台设备，并把它记成本机。
	SuggestionCreateLocalDevice NetworkSuggestionKind = "create-local-device"
	// SuggestionLinkLocalDevice 表示把这台电脑关联到机器地图里已有的
	// 一台设备，不新建、不改登记内容。
	SuggestionLinkLocalDevice NetworkSuggestionKind = "link-local-device"
)

// NetworkSuggestionNetwork 描述一条新建网络建议要登记的网络字段。
// SiteID 为空表示虚拟局域网不覆盖地点；物理局域网必须给出 SiteID。
// 物理局域网在机器都还没有登记地点时，也可以用 CreateSiteName 携带一个
// 要新建的地点名，应用时先建地点再建网络。
type NetworkSuggestionNetwork struct {
	Name           string
	Type           NetworkType
	SiteID         string
	SiteName       string
	CreateSiteName string
	NetworkRange   string
	Note           string
}

// NetworkSuggestion 是「自动整理」给出的一条可勾选登记建议。Title 与
// Reason 直接写给使用者看；其余字段供应用层按 Kind 解释。NetworkID 既可
// 以是已有网络的标识符，也可以是同一次结果里某条新建网络建议的标识符
// （应用时先执行新建网络建议，再把成员挂到新建出的网络上）。
type NetworkSuggestion struct {
	ID             string
	Kind           NetworkSuggestionKind
	Title          string
	Reason         string
	DefaultChecked bool
	DeviceID       string
	DeviceName     string

	// Address 是建议写入的新地址；OldAddress 是建议修改或删除前登记的
	// 地址，应用前用 OldAddress 校验登记没有变化。
	Address    string
	OldAddress string

	// NetworkID 与 NetworkName 指向建议的目标网络；OldNetworkID 与
	// OldNetworkName 指向被修改或删除的登记所在网络。
	NetworkID      string
	NetworkName    string
	OldNetworkID   string
	OldNetworkName string

	// NewNetwork 仅在 Kind 为 create-network 时非空。
	NewNetwork *NetworkSuggestionNetwork

	// SiteID 与 SiteName 是 fill-site 建议要补上的地点。
	SiteID   string
	SiteName string

	// FromNetworkID 与 ToNetworkID 是 add-link 建议的两个网络；方向为
	// FromNetworkID 里的机器可以直接连到 ToNetworkID 里的地址。
	FromNetworkID   string
	FromNetworkName string
	ToNetworkID     string
	ToNetworkName   string

	// LoginAddressToKeep 是生成建议时实际用来登录这台设备的地址。建议会
	// 去掉或改掉这个地址时，应用层据此保留登录地址为空的服务器条目的
	// 登录地址，避免应用后登录不上。
	LoginAddressToKeep string
	// LoginServerID 是这次登录实际使用的服务器条目编号，与
	// LoginAddressToKeep 对应。
	LoginServerID string
}
