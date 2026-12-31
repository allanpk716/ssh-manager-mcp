package webui

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// LastCheckedText 把上次成功采集时间换成相对时间；超过 7 天时提醒结果可能
// 已经变化，避免用户把旧数字当成当前事实。
func (s SoftwareInventoryStatus) LastCheckedText() string {
	if s.LastSuccessAt == nil || s.LastSuccessAt.IsZero() || s.NeverCollected {
		return "还没查过"
	}
	elapsed := time.Since(*s.LastSuccessAt)
	if elapsed < time.Minute {
		return "刚查过"
	}
	if elapsed < time.Hour {
		return fmt.Sprintf("%d 分钟前查的", int(elapsed.Minutes()))
	}
	if elapsed < 24*time.Hour {
		return fmt.Sprintf("%d 小时前查的", int(elapsed.Hours()))
	}
	days := int(elapsed.Hours() / 24)
	text := fmt.Sprintf("%d 天前查的", days)
	if days > 7 {
		text += "，可能已经变了"
	}
	return text
}

// PendingSecurityUpdatesText 给待装安全更新补上未知或不适用的原因。
func (s SoftwareInventoryStatus) PendingSecurityUpdatesText() string {
	if s.NeverCollected {
		return "还没查过，暂时不知道"
	}
	switch s.PendingSecurityUpdatesLabel {
	case "":
		return "这类系统不查待装安全更新"
	case "未知":
		return "还没查到（这次采集没有给出待装更新数量）"
	default:
		return s.PendingSecurityUpdatesLabel
	}
}

// FailureHelp 把上次采集失败的原因换成中文原因和下一步。领域层保留原
// 因原文；这里只做展示层翻译，不改变存储内容。
func (s SoftwareInventoryStatus) FailureHelp() string {
	reason := strings.TrimSpace(s.LastFailureReason)
	if reason == "" {
		return ""
	}
	lower := strings.ToLower(reason)
	switch {
	case strings.Contains(reason, "没有服务器条目"):
		return "没查成：这台机器还没有登记可登录的服务器。先在「服务器」页添加它。"
	case strings.Contains(reason, "sudo 凭据"):
		return "没查成：要提权才能看清全部软件，但选中的服务器还没有 sudo 密码。到下方「高级采集设置」补齐后再查。"
	case strings.Contains(lower, "timeout") || strings.Contains(lower, "timed out") ||
		strings.Contains(lower, "i/o timeout"):
		return "没查成：连接超时。确认服务器开机、网络可用后再点「现在查」。"
	case strings.Contains(lower, "authentication") || strings.Contains(lower, "permission denied") ||
		strings.Contains(reason, "登录失败"):
		return "没查成：登录没通过。检查用户名、密码或密钥后重试。"
	case strings.Contains(reason, "主机密钥") || strings.Contains(lower, "host key"):
		return "没查成：服务器的主机密钥和记录不一致。先确认地址没有填错，再按页面提示重新信任。"
	case strings.Contains(lower, "connection refused"):
		return "没查成：端口没有接受连接。确认地址和端口后重试。"
	case strings.Contains(lower, "no route") || strings.Contains(lower, "network unreachable"):
		return "没查成：网络不通。检查网线、网络或虚拟专用网络后重试。"
	case strings.Contains(reason, "无法解析") || strings.Contains(reason, "输出"):
		return "没查成：采集结果读不出来。先更新 sshmgr，再点「现在查」。"
	default:
		return "没查成：" + reason + "。可以先重试；连续失败时，先测试这台服务器的连接。"
	}
}

// prepareSoftwareInventoryDevice 从领域层的分组派生详情页四段内容，并按
// 查询参数过滤「全部软件」。这样来源接口保持一组分组，页面顺序可以独立
// 调整。
func prepareSoftwareInventoryDevice(device *SoftwareInventoryDevice, filter string) {
	if device == nil {
		return
	}
	device.AllSoftwareFilter = strings.TrimSpace(filter)
	device.CommonGroups = make([]SoftwareInventoryGroup, 0, len(device.Groups))
	device.PortItems = make([]SoftwareInventoryItem, 0)
	device.AllGroups = device.Groups
	for _, group := range device.Groups {
		for _, item := range group.Items {
			if item.ItemCategoryCode == "unidentified_process" && item.ProcessName == "" {
				device.UnknownProcessPortCount += len(item.ListeningPorts)
				continue
			}
			if len(item.ListeningPorts) > 0 {
				device.PortItems = append(device.PortItems, item)
			}
		}
		if softwareInventoryGroupIsListening(group) {
			continue
		}
		if !group.SystemPackages {
			device.CommonGroups = append(device.CommonGroups, group)
		}
	}
	device.FilteredAllGroups = filterSoftwareInventoryGroups(device.AllGroups, device.AllSoftwareFilter)
	device.HistoryGroups = softwareInventoryChangeGroups(device.History)
}

func softwareInventoryGroupIsListening(group SoftwareInventoryGroup) bool {
	return group.CategoryCode == "listening_program" || group.CategoryLabel == "监听程序"
}

func filterSoftwareInventoryGroups(
	groups []SoftwareInventoryGroup, filter string,
) []SoftwareInventoryGroup {
	filter = strings.TrimSpace(strings.ToLower(filter))
	if filter == "" {
		return groups
	}
	out := make([]SoftwareInventoryGroup, 0, len(groups))
	for _, group := range groups {
		items := make([]SoftwareInventoryItem, 0, len(group.Items))
		for _, item := range group.Items {
			name := strings.ToLower(item.Name + " " + item.Version + " " + item.CategoryLabel)
			if strings.Contains(name, filter) {
				items = append(items, item)
			}
		}
		if len(items) == 0 {
			continue
		}
		filtered := group
		filtered.Items = items
		if filtered.SystemPackages {
			filtered.SystemPackageCount = len(items)
		}
		out = append(out, filtered)
	}
	return out
}

// softwareInventoryChangeGroups 按发生时间合并变化。历史表没有单独的轮次
// 标识；一次采集的全部行在同一事务里写入，时间相同。
func softwareInventoryChangeGroups(
	changes []SoftwareInventoryChange,
) []SoftwareInventoryChangeGroup {
	out := make([]SoftwareInventoryChangeGroup, 0)
	for _, change := range changes {
		if change.CategoryLabel == "未识别进程" {
			change.CategoryLabel = "程序"
		}
		if len(out) > 0 && out[len(out)-1].OccurredAt.Equal(change.OccurredAt) {
			out[len(out)-1].Changes = append(out[len(out)-1].Changes, change)
			continue
		}
		out = append(out, SoftwareInventoryChangeGroup{
			OccurredAt: change.OccurredAt, Changes: []SoftwareInventoryChange{change},
		})
	}
	for i := range out {
		out[i].Summary = softwareInventoryChangeSummary(out[i].Changes)
	}
	return out
}

func softwareInventoryChangeSummary(changes []SoftwareInventoryChange) string {
	added, removed, version, exposure, other := 0, 0, 0, 0, 0
	for _, change := range changes {
		switch change.KindLabel {
		case "新增":
			added++
		case "移除":
			removed++
		case "版本变化":
			version++
		case "暴露级别变化":
			exposure++
		default:
			other++
		}
	}
	parts := make([]string, 0, 4)
	if added > 0 {
		parts = append(parts, "新增 "+strconv.Itoa(added)+" 个软件")
	}
	if removed > 0 {
		parts = append(parts, "移除 "+strconv.Itoa(removed)+" 个软件")
	}
	if version > 0 {
		parts = append(parts, "版本变化 "+strconv.Itoa(version)+" 个")
	}
	if exposure > 0 {
		parts = append(parts, "端口访问范围变化 "+strconv.Itoa(exposure)+" 处")
	}
	if other > 0 {
		parts = append(parts, "其他变化 "+strconv.Itoa(other)+" 条")
	}
	if len(parts) == 0 {
		return "没有变化"
	}
	return strings.Join(parts, "，")
}
