// Package netdetect 实现网络拓扑的「自动整理」后端：登录服务器用固定只读
// 命令识别网卡地址、由识别结果与现有登记得出可勾选的登记建议、做不登
// 录服务器也能完成的登记检查，并规划与执行局域网之间的互通检查。本包
// 不包含任何界面代码；命令行与网页页面只负责调用与呈现。
package netdetect

import "time"

// AddressKind 是识别到的网卡地址分类。
type AddressKind string

const (
	// AddressPhysical 表示普通网卡地址，是物理局域网的候选成员地址。
	AddressPhysical AddressKind = "physical"
	// AddressVirtual 表示虚拟组网软件的地址，例如 NetBird、Tailscale。
	AddressVirtual AddressKind = "virtual"
	// AddressIgnored 表示不参与登记建议的地址，例如回环地址。
	AddressIgnored AddressKind = "ignored"
	// AddressPublic 表示公网单播地址，不属于任何局域网，只列为其他地址。
	AddressPublic AddressKind = "public"
)

// DetectStatus 是一台机器的识别结论。
type DetectStatus string

const (
	// DetectIdentified 表示已登录并读出网络信息。
	DetectIdentified DetectStatus = "identified"
	// DetectUnreachable 表示登录不上，Reason 带白话原因。
	DetectUnreachable DetectStatus = "unreachable"
	// DetectUnreadable 表示登录成功但读不出可用的网络信息。
	DetectUnreadable DetectStatus = "unreadable"
)

// SoftwareNameUnknown 表示认不出地址属于哪款虚拟组网软件。
const SoftwareNameUnknown = "未知"

// DetectedAddress 是识别到的一个网卡地址。Primary 表示这个地址在带默
// 认路由的网卡上，是这台机器在物理局域网里的首选地址。
type DetectedAddress struct {
	InterfaceName  string
	InterfaceIndex string
	Description    string
	Address        string
	PrefixLength   int
	Kind           AddressKind
	Primary        bool
	SoftwareName   string
}

// DetectResult 是一台设备（一台机器）的识别结果。同一台设备可能有多个
// 服务器条目；ServerName 记录实际成功使用的那一个条目。
type DetectResult struct {
	DeviceID   string
	DeviceName string
	Status     DetectStatus
	Reason     string
	ServerID   string
	ServerName string
	// LoginAddress 是这次成功登录实际使用的地址，来自拨号结果而不是
	// 根据登记内容猜测；它对应 ServerID 指向的服务器条目。本机识别与
	// 登录失败时为空。
	LoginAddress string
	Local        bool
	// LocalUnregistered 表示识别的是运行 sshmgr 的这台电脑，但它还没有
	// 关联到机器地图里的任何设备。
	LocalUnregistered bool
	// LocalLabel 是这台电脑在界面上的称呼：单机叫「这台电脑」，中心机
	// 叫「这台中心机」。
	LocalLabel string
	Addresses  []DetectedAddress

	// DefaultGateway、DefaultGatewayInterface 与 DefaultGatewayMAC 是
	// 默认路由的网关地址、所在网卡与网关的硬件地址。硬件地址已经规范
	// 化为小写、每段两位十六进制。
	DefaultGateway          string
	DefaultGatewayInterface string
	DefaultGatewayMAC       string

	// GatewayMACs 按网关地址保存硬件地址，供归并局域网时使用。
	GatewayMACs map[string]string
	Notes       []string
}

// OtherAddress 是不建议登记、只提示使用者注意的地址，例如无法对应到任
// 何已登记物理局域网的虚拟机私网地址，或网卡上的公网地址。
type OtherAddress struct {
	DeviceID      string
	DeviceName    string
	Address       string
	InterfaceName string
	Note          string
}

// ProgressEvent 是一次整理的阶段与进度。Message 是面向使用者的白话进
// 度说明。
type ProgressEvent struct {
	Stage      string
	Total      int
	Completed  int
	DeviceName string
	Message    string
	At         time.Time
}

// StageDetect 与 StageLink 是进度回调使用的阶段代号。
const (
	StageDetect = "detect"
	StageLink   = "link"
)
