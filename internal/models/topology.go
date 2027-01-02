package models

import (
	"fmt"
	"time"
)

// Site 是网络拓扑里的物理场所。地点可以多级嵌套，ParentID 为空表示根
// 地点；同一上级下名字唯一，不同上级下可以同名。
type Site struct {
	ID        string
	ParentID  string
	Name      string
	Note      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// NetworkType 表示网络的登记类型：物理局域网必须登记它覆盖的一个地点
// （可以是任意一级），虚拟局域网不属于任何地点。类型登记后不可修改。
type NetworkType string

const (
	NetworkPhysical NetworkType = "physical"
	NetworkVirtual  NetworkType = "virtual"
)

// ParseNetworkType 解析命令行给出的网络类型，只接受物理局域网与虚拟局
// 域网的存储代号。
func ParseNetworkType(value string) (NetworkType, error) {
	switch NetworkType(value) {
	case NetworkPhysical:
		return NetworkPhysical, nil
	case NetworkVirtual:
		return NetworkVirtual, nil
	default:
		return "", fmt.Errorf("未知网络类型 %q；只接受 physical（物理局域网）或 virtual（虚拟局域网）", value)
	}
}

// NetworkLink 是一条有方向的「互通的局域网」登记：FromNetworkID 所在网
// 络里的机器，可以直接连到 ToNetworkID 所在网络里的地址。两个方向必须分
// 开登记。
type NetworkLink struct {
	FromNetworkID   string
	FromNetworkName string
	ToNetworkID     string
	ToNetworkName   string
	Note            string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Network 是网络拓扑里的一个地址唯一性边界。网段只用来提示地址归属，
// 不参与可达判断；共享存储一页保存时会用它辅助判断网络硬盘地址唯一归属
// 于哪个网络。
type Network struct {
	ID            string
	Name          string
	Type          NetworkType
	SiteID        string
	SiteName      string
	Note          string
	NetworkRange  string
	BandwidthMbps int64
	Metered       bool
	CreatedAt     time.Time
	UpdatedAt     time.Time
}
