package webui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"ssh-manager-mcp/internal/models"
)

// 共享存储连通检查的三种结论代号。
const (
	ShareReachOutcomeReachable   = "reachable"
	ShareReachOutcomeUnreachable = "unreachable"
	ShareReachOutcomeUnchecked   = "unchecked"
)

// ShareReachForm 是一次连通检查的输入。只有地址、设备与服务器；密码与
// 密钥名字都不会出现，浏览器端的检查请求也绝不提交密码字段。
type ShareReachForm struct {
	Address   string
	Device    string
	ServerIDs []string
}

// ShareReachLine 是一台服务器的一条候选线路结论。它不携带地址，只有网
// 络名、线路类型与耗时，供页面直接展示。
type ShareReachLine struct {
	NetworkName string
	Route       string
	RouteLabel  string
	Reachable   bool
	MedianMilli int64
	Recommended bool
	Label       string
	// Reason 是这条线路连不上时的中文短语，例如「连接超时」。
	Reason string
}

// ShareReachServerResult 是一台服务器的连通检查结论。
type ShareReachServerResult struct {
	ServerID   string
	ServerName string
	Outcome    string
	Reason     string
	Conclusion string
	// SuccessAddress 是实测能连的推荐线路地址；保存时用于登记互通的
	// 目标网络。页面模板不渲染它。
	SuccessAddress string
	// CheckedAt 是这台服务器完成检查的时间（RFC3339）。
	CheckedAt string
	// VirtualNetworkName 是这台服务器已登记的虚拟局域网名（通常就是
	// 虚拟组网软件名）。连不上时页面据此给出更具体的处理办法。
	VirtualNetworkName string
	Lines              []ShareReachLine
}

// ShareReachChecker 从每台所选服务器实测到网络硬盘 445 端口的连通性。
// 单机与中心机提供；电脑不提供，页面不出现检查入口。
type ShareReachChecker interface {
	CheckShareReach(ctx context.Context, form ShareReachForm) ([]ShareReachServerResult, error)
}

// ShareLatestReachSource reads the latest completed reach check for one
// share. Results live only in the current Web UI process.
type ShareLatestReachSource interface {
	LatestShareReach(shareID string) ([]ShareReachServerResult, bool)
}

// ShareReachRecorder 把刚完成的连通检查记进当前进程内存，供之后的共享
// 存储详情页显示。进程重启后这些结果会消失。
type ShareReachRecorder interface {
	RecordShareReach(shareID string, results []ShareReachServerResult)
}

// ShareReachView 是表单页与任务页共用的检查结果展示数据。
type ShareReachView struct {
	Results []ShareReachServerResult
	// Blocked 是保存前拦截状态：至少一台服务器实测连不上。
	Blocked bool
	// UnreachableServers 是实测连不上的服务器名字，用于拦截提示。
	UnreachableServers []string
	// UncheckedServers 是没法检查的服务器名字，只提示不拦。
	UncheckedServers []string
	// CheckedAt 是本次检查完成的时间。
	CheckedAt string
	// Advice 是对连不上的服务器给出的处理办法，只在列表上方显示一次。
	Advice string
}

// ShareReachRouteText 把线路类型写成给使用者看的话。没有已知线路时不
// 显示「还没登记互通」。
func ShareReachRouteText(route, networkName string) string {
	switch route {
	case "same-lan":
		return "走局域网"
	case "linked-lan":
		return "走互通的局域网"
	case "virtual-lan":
		if name := strings.TrimSpace(networkName); name != "" {
			return "走虚拟局域网 " + name
		}
		return "走虚拟局域网"
	default:
		return ""
	}
}

// ShareReachDurationText 把毫秒数写成白话耗时；负值表示耗时未知。
func ShareReachDurationText(medianMilli int64) string {
	if medianMilli < 0 {
		return ""
	}
	return models.FormatDurationMillisecondsLabel(time.Duration(medianMilli) * time.Millisecond)
}

// ShareReachLineText 是一条线路的简洁说明，例如「走局域网，不到 1 毫秒」。
func ShareReachLineText(line ShareReachLine) string {
	route := ShareReachRouteText(line.Route, line.NetworkName)
	if !line.Reachable {
		base := "连不上"
		if reason := strings.TrimSpace(line.Reason); reason != "" {
			base += "（" + reason + "）"
		}
		if route != "" {
			return route + "，" + base
		}
		return base
	}
	parts := make([]string, 0, 2)
	if route != "" {
		parts = append(parts, route)
	}
	if duration := ShareReachDurationText(line.MedianMilli); duration != "" {
		parts = append(parts, duration)
	}
	if len(parts) == 0 {
		return "能连"
	}
	return strings.Join(parts, "，")
}

// ShareReachServerText 是一台服务器的主结论，例如「能连，走局域网，不到
// 1 毫秒」「连不上（连接超时）」。
func ShareReachServerText(result ShareReachServerResult) string {
	switch result.Outcome {
	case ShareReachOutcomeUnreachable:
		base := "连不上"
		if reason := strings.TrimSpace(result.Reason); reason != "" {
			base += "（" + reason + "）"
		}
		return base
	case ShareReachOutcomeUnchecked:
		base := "没法检查"
		if reason := strings.TrimSpace(result.Reason); reason != "" {
			base += "（" + reason + "）"
		}
		return base
	}
	for _, line := range result.Lines {
		if line.Recommended && line.Reachable {
			return "能连，" + ShareReachLineText(line)
		}
	}
	for _, line := range result.Lines {
		if line.Reachable {
			return "能连，" + ShareReachLineText(line)
		}
	}
	if strings.TrimSpace(result.Conclusion) != "" {
		return strings.TrimSpace(result.Conclusion)
	}
	return "能连"
}

// ShareReachServerLine 是一台服务器的整行结论：服务器名与结论之间用全角
// 空格隔开，方便页面直接显示成「db-1　能连，走局域网，不到 1 毫秒」。
func ShareReachServerLine(result ShareReachServerResult) string {
	return result.ServerName + "　" + ShareReachServerText(result)
}

// ShareReachAdvice 按连不上的服务器实际情况给出一次处理办法。
func ShareReachAdvice(results []ShareReachServerResult) string {
	for _, result := range results {
		if result.Outcome != ShareReachOutcomeUnreachable {
			continue
		}
		if name := shareReachServerVirtualNetwork(result); name != "" {
			return fmt.Sprintf(
				"%s 已经装了 %s。给网络硬盘也装上 %s，再把网络硬盘的虚拟局域网地址填进来就能用。",
				result.ServerName, name, name)
		}
	}
	for _, result := range results {
		if result.Outcome == ShareReachOutcomeUnreachable {
			return "给网络硬盘和这台服务器都装上同一个虚拟局域网软件（例如 Tailscale 或 NetBird），点一次『自动整理』，再填网络硬盘的虚拟局域网地址"
		}
	}
	return ""
}

// shareReachServerVirtualNetwork 取服务器已经在用的虚拟局域网名：优先用
// 检查时从登记里读到的名字，其次从线路里找虚拟局域网。
func shareReachServerVirtualNetwork(result ShareReachServerResult) string {
	if name := strings.TrimSpace(result.VirtualNetworkName); name != "" {
		return name
	}
	for _, line := range result.Lines {
		if line.Route == "virtual-lan" {
			if name := strings.TrimSpace(line.NetworkName); name != "" {
				return name
			}
		}
	}
	return ""
}
