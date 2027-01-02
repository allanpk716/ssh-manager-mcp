// 本文件把机器地图「两台机器怎么连」接到既有连通探测服务上：实测时跑
// 一次探测，远端命令自身会顺序测三次取中位数；历史读取只看本机探测结
// 果文件里的最新观察。
package webuitopology

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/probe"
	"ssh-manager-mcp/internal/probeobserve"
	"ssh-manager-mcp/internal/proberesults"
	"ssh-manager-mcp/internal/sshbroker"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

// RouteMeasureDeps 描述实测入口的依赖。Topology 与 OpenStore 由角色适配
// 层注入；ResultsFor 与 NewService 留空时使用生产实现，测试注入替身。
type RouteMeasureDeps struct {
	// Topology 提供与机器地图页面一致的只读数据，实测据此规划线路。
	Topology webui.TopologySource
	// OpenStore 为一次探测打开存储；单机与权威端打开 vault，客户端打开
	// 带旁车审计的临时快照库。
	OpenStore func(instance string) (*store.Store, func(), error)
	// ResultsFor 返回发起实例本地的探测结果文件；空值表示没有可写位置。
	ResultsFor func(instance string) *proberesults.FileProbeResults
	// NewService 构造连通探测服务；空值使用生产服务。
	NewService func(st *store.Store, instance string, results *proberesults.FileProbeResults) *probe.Service
	// AllowRemoteOrigin 表示能否选择受管服务器作为起点；客户端为假。
	AllowRemoteOrigin bool
	// Now 提供观察时间；空值使用 time.Now。
	Now func() time.Time
}

// routeMeasurer 实测两台机器怎么连。
type routeMeasurer struct {
	deps RouteMeasureDeps
}

// NewRouteMeasurer 返回机器地图使用的实测入口。
func NewRouteMeasurer(deps RouteMeasureDeps) webui.TopologyRouteMeasurer {
	if deps.ResultsFor == nil {
		deps.ResultsFor = func(instance string) *proberesults.FileProbeResults {
			results, ok, err := probeobserve.ResultsFor(instance)
			if err != nil || !ok {
				return nil
			}
			return results
		}
	}
	if deps.NewService == nil {
		deps.NewService = func(st *store.Store, instance string, results *proberesults.FileProbeResults) *probe.Service {
			return &probe.Service{Store: st, Instance: instance, Results: results}
		}
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	return &routeMeasurer{deps: deps}
}

// RouteMeasurerFromStoreOpener 返回按请求打开权威 vault 的实测入口，供
// 单机适配层使用；机器地图数据与探测使用同一个打开函数。
func RouteMeasurerFromStoreOpener(
	open func() (*store.Store, func(), error), topology webui.TopologySource,
) webui.TopologyRouteMeasurer {
	return NewRouteMeasurer(RouteMeasureDeps{
		Topology: topology,
		OpenStore: func(string) (*store.Store, func(), error) {
			return open()
		},
		AllowRemoteOrigin: true,
	})
}

// RouteMeasurerFromStore 返回绑定长期存储句柄的实测入口，供权威端
// serve 进程使用。
func RouteMeasurerFromStore(st *store.Store) webui.TopologyRouteMeasurer {
	return NewRouteMeasurer(RouteMeasureDeps{
		Topology: FromStore(st),
		OpenStore: func(string) (*store.Store, func(), error) {
			return st, func() {}, nil
		},
		AllowRemoteOrigin: true,
	})
}

// MeasureRoute 实测或读取两台机器怎么连。measure 为真时每条线路跑三次
// 取中位数并把中位数写回本机探测结果文件；为假时只读历史，没有历史返
// 回 nil。
func (m *routeMeasurer) MeasureRoute(
	instance, from, to string, measure bool,
) (*webui.TopologyRouteResult, error) {
	if from == "" {
		from = webui.TopologyProbeOriginSelf
	}
	if !m.deps.AllowRemoteOrigin && from != webui.TopologyProbeOriginSelf {
		return nil, &webui.TopologyInvalidInputError{Message: "电脑只能以本机为起点实测两台机器怎么连。"}
	}
	data, err := m.deps.Topology.Topology(instance, from)
	if err != nil {
		return nil, err
	}
	origin, notice := probeOriginView(data, from)
	if !origin.Known {
		return nil, &webui.TopologyInvalidInputError{Message: notice}
	}
	target := topologyDeviceByName(data, to)
	if target == nil {
		return nil, &webui.TopologyInvalidInputError{Message: "机器地图里没有这台机器：" + to}
	}
	if target.ID == origin.DeviceID {
		return nil, &webui.TopologyInvalidInputError{Message: "起点和终点不能是同一台机器。"}
	}
	port := routeTargetPort(target)
	memberships := membershipsFromData(data)
	plan := sshbroker.PlanDirectAddresses(
		memberships[target.ID], memberships[origin.DeviceID], networkLinksFromData(data),
	)
	loginAddresses := map[string]string{}
	if login, include := routeLoginAddressCandidate(origin, target, plan); include {
		plan.Candidates = append(plan.Candidates, login)
		loginAddresses[target.ID] = login.Address
	}

	var observations []proberesults.Observation
	originError := ""
	measuredAt := time.Time{}
	if measure {
		observations, originError, err = m.runMeasure(
			instance, from, target, port, origin.DeviceID, loginAddresses,
		)
		if err != nil {
			return nil, err
		}
		measuredAt = m.deps.Now()
		if results := m.deps.ResultsFor(instance); results != nil {
			for index := range observations {
				median := observations[index]
				median.ObservedAt = measuredAt
				median.Source = proberesults.SourceProbe
				_ = results.Record(median)
			}
		}
	} else if results := m.deps.ResultsFor(instance); results != nil {
		observations, err = results.ListReadOnly(origin.DeviceID, target.ID)
		if err != nil {
			return nil, err
		}
		for _, observation := range observations {
			if observation.ObservedAt.After(measuredAt) {
				measuredAt = observation.ObservedAt
			}
		}
	}
	if len(observations) == 0 && !measure {
		return nil, nil
	}
	return routeResultView(origin, target, plan, observations, measuredAt, measure, originError), nil
}

// routeLoginAddressCandidate 决定「两台机器怎么连」是否多列一条服务器条
// 目的登录地址线路：只在本机起点、终点有服务器条目且条目已有主机密钥锚
// 时列出；与已列出的线路地址、端口都相同时不重复列。终点有多个服务器条
// 目时按选择端口的同一个条目取登录地址。
func routeLoginAddressCandidate(
	origin probeOriginViewResult, target *webui.TopologyDevice, plan sshbroker.DialAddressPlan,
) (sshbroker.DialAddress, bool) {
	if origin.From != webui.TopologyProbeOriginSelf || target == nil || len(target.Servers) == 0 {
		return sshbroker.DialAddress{}, false
	}
	server := target.Servers[0]
	host := strings.TrimSpace(server.Host)
	if !server.Pinned || host == "" {
		return sshbroker.DialAddress{}, false
	}
	if server.Port == routeTargetPort(target) {
		normalized := store.NormalizeSSHHost(host)
		for _, candidate := range plan.Candidates {
			if store.NormalizeSSHHost(candidate.Address) == normalized {
				return sshbroker.DialAddress{}, false
			}
		}
	}
	return sshbroker.DialAddress{Address: host, Source: sshbroker.DialAddressFallback}, true
}

// runMeasure 跑一次连通探测。远端探测命令自身已经会先判断连通、再顺序
// 测三次取中位数，这里不再在外层重复跑。返回的第二个值是起点服务器连
// 接失败的原因；它不是错误，页面照常显示结论与原因。
func (m *routeMeasurer) runMeasure(
	instance, from string, target *webui.TopologyDevice, port int,
	originDeviceID string, loginAddresses map[string]string,
) ([]proberesults.Observation, string, error) {
	st, closeStore, err := m.deps.OpenStore(instance)
	if err != nil {
		return nil, "", fmt.Errorf("打开机器地图数据失败：%w", err)
	}
	defer closeStore()
	results := m.deps.ResultsFor(instance)
	if results == nil {
		return nil, "", errors.New("当前角色没有可保存实测结果的位置，无法完成实测。")
	}
	service := m.deps.NewService(st, instance, results)
	targetLabel := target.Name + ":" + strconv.Itoa(port)
	report, probeErr := service.Probe(context.Background(), probe.Request{
		From: from, Targets: []string{targetLabel}, LoginAddresses: loginAddresses,
	})
	if probeErr != nil {
		return nil, "", &webui.TopologyInvalidInputError{Message: probeErr.Error()}
	}
	observed, listErr := results.List(originDeviceID, target.ID)
	if listErr != nil {
		return nil, "", listErr
	}
	summary, originServerID := probe.AuditSummary(from, report, nil)
	_ = st.WriteAudit(store.AuditRow{
		TS: m.deps.Now(), ServerID: originServerID, Action: "probe-connectivity",
		Status: "ok", Source: store.AuditSourceWebUI,
		Command: store.MarshalAuditSummary(summary),
	})
	originError := ""
	if report != nil {
		originError = report.OriginError
	}
	return observed, originError, nil
}

// routeResultView 把排序后的候选线路与观察合成页面结果。
func routeResultView(
	origin probeOriginViewResult, target *webui.TopologyDevice,
	plan sshbroker.DialAddressPlan, observations []proberesults.Observation,
	at time.Time, measured bool, originError string,
) *webui.TopologyRouteResult {
	result := &webui.TopologyRouteResult{
		FromLabel:    origin.DeviceName,
		ToLabel:      target.Name,
		JustMeasured: measured,
	}
	ordered := sshbroker.OrderDialPlanByMeasuredResults(
		plan, webuiDialObservations(observations, origin.DeviceID, target.ID), at,
	)
	registeredLineCount := 0
	for _, candidate := range plan.Candidates {
		if candidate.Source != sshbroker.DialAddressFallback {
			registeredLineCount++
		}
	}
	type lineKey struct {
		network string
		address string
	}
	byLine := make(map[lineKey]proberesults.Observation, len(observations))
	for _, observation := range observations {
		byLine[lineKey{network: observation.Network, address: store.NormalizeSSHHost(observation.Address)}] = observation
	}
	maxDuration := time.Duration(0)
	for _, observation := range observations {
		if observation.OK && observation.Duration > maxDuration {
			maxDuration = observation.Duration
		}
	}
	firstOK := -1
	for _, candidate := range ordered.Candidates {
		observation, ok := byLine[lineKey{
			network: sshbroker.DialObservationNetwork(candidate),
			address: store.NormalizeSSHHost(candidate.Address),
		}]
		line := webui.TopologyRouteLine{
			TypeLabel:      routeLineTypeLabel(candidate.Source),
			NetworkName:    candidate.NetworkName,
			IsLoginAddress: candidate.Source == sshbroker.DialAddressFallback,
			Address:        candidate.Address,
		}
		if ok {
			line.OK = observation.OK
			if observation.OK {
				if observation.Duration >= 0 {
					line.DurationText = formatRouteDuration(observation.Duration)
					line.BarClass = routeBarClass(observation.Duration, maxDuration)
				} else {
					line.DurationText = "耗时未知"
				}
			} else {
				line.Reason = models.ProbeErrorCategoryLabel(observation.Category)
				if line.Reason == "" {
					line.Reason = "这次没有测到结果"
				}
			}
		} else {
			line.Reason = "还没测过"
		}
		if line.OK && firstOK < 0 {
			firstOK = len(result.Lines)
		}
		result.Lines = append(result.Lines, line)
	}
	if firstOK >= 0 {
		result.Lines[firstOK].Recommended = true
	}
	result.Verdict, result.VerdictKind, result.Reason = routeVerdict(
		origin, target, result.Lines, originError, routeTargetPort(target) == 22 &&
			len(target.Servers) == 0 && len(target.SharedStorages) == 0,
		registeredLineCount,
	)
	if measured {
		result.Footnote = "刚刚测的。"
	} else {
		result.MeasuredAtText = at.Local().Format("2006-01-02 15:04")
		result.Footnote = result.MeasuredAtText + " 测的。"
	}
	return result
}

// routeVerdict 生成结论一句话与原因说明。登记里一条线路都没有时，本机
// 起点且登录地址能连就按登录地址报结论；否则统一给出兜底结论与办法。
func routeVerdict(
	origin probeOriginViewResult, target *webui.TopologyDevice,
	lines []webui.TopologyRouteLine, originError string,
	defaultPortTarget bool, registeredLineCount int,
) (string, string, string) {
	recommended := -1
	for index := range lines {
		if lines[index].OK {
			recommended = index
			break
		}
	}
	if registeredLineCount == 0 {
		if recommended >= 0 && lines[recommended].IsLoginAddress {
			return "能直接连。用服务器的登录地址最快，" + lines[recommended].DurationText + "。",
				"direct", "机器地图里还没登记这条线路，不影响使用。"
		}
		verdict, reason := webui.TopologyNoLineConclusion(origin.DeviceName, target.Name)
		return verdict, "none", reason
	}
	if originError != "" {
		return "不能直接连。", "none", "无法连接起点服务器：" + originError
	}
	if recommended < 0 {
		reason := "登记了线路但都测不通，原因见每条线路。"
		if defaultPortTarget {
			reason += "这台机器没有服务器条目，按 SSH 默认端口 22 测；连不上可能只是它没开 SSH。"
		}
		return "不能直接连。", "none", reason
	}
	line := lines[recommended]
	if line.IsLoginAddress {
		return "能直接连。用服务器的登录地址最快，" + line.DurationText + "。", "direct", ""
	}
	if line.TypeLabel != "虚拟局域网" {
		verdict := "能直接连。走" + line.TypeLabel + "「" + line.NetworkName + "」最快，" + line.DurationText + "。"
		return verdict, "direct", ""
	}
	for _, other := range lines {
		if other.OK && other.TypeLabel != "虚拟局域网" {
			return "能直接连。走虚拟局域网「" + line.NetworkName + "」最快，" + line.DurationText + "。", "direct", ""
		}
	}
	return "能连，但只有虚拟局域网这一条线路。", "virtual-only", ""
}

// routeTargetPort 决定终点测试端口：有服务器条目用它的端口，只提供共
// 享用 445，其余用 22。
func routeTargetPort(target *webui.TopologyDevice) int {
	if len(target.Servers) > 0 {
		return target.Servers[0].Port
	}
	if len(target.SharedStorages) > 0 {
		return 445
	}
	return 22
}

func routeLineTypeLabel(source sshbroker.DialAddressSource) string {
	switch source {
	case sshbroker.DialAddressPhysical:
		return "局域网"
	case sshbroker.DialAddressLinked:
		return "互通的局域网"
	case sshbroker.DialAddressVirtual:
		return "虚拟局域网"
	case sshbroker.DialAddressFallback:
		return "登录地址"
	case sshbroker.DialAddressRegistered:
		return "其他地址"
	default:
		return string(source)
	}
}

// formatRouteDuration 把建连耗时写成页面文字，和命令行、AI 工具使用同一
// 套格式。
func formatRouteDuration(duration time.Duration) string {
	if duration < 0 {
		return "耗时未知"
	}
	return models.FormatDurationMillisecondsLabel(duration)
}

// routeBarClass 把耗时换算成横条宽度档位样式类。
func routeBarClass(duration, maxDuration time.Duration) string {
	if duration <= 0 || maxDuration <= 0 {
		return ""
	}
	percent := int(float64(duration) / float64(maxDuration) * 100)
	percent = ((percent + 2) / 5) * 5
	if percent < 5 {
		percent = 5
	}
	if percent > 100 {
		percent = 100
	}
	return "w" + strconv.Itoa(percent)
}

// probeOriginViewResult 是起点的设备信息；独立结构避免与删除的叠加功
// 能耦合。
type probeOriginViewResult struct {
	From       string
	Known      bool
	DeviceID   string
	DeviceName string
	ServerID   string
	ServerName string
}

// probeOriginView 从机器地图数据解析实测起点；解析失败返回可读提示。
func probeOriginView(data *webui.TopologyData, from string) (probeOriginViewResult, string) {
	if from == webui.TopologyProbeOriginSelf {
		origin := probeOriginViewResult{From: from}
		if data.LocalDevice.Known {
			origin.Known = true
			origin.DeviceID = data.LocalDevice.DeviceID
			origin.DeviceName = data.LocalDevice.DeviceName
			return origin, ""
		}
		return origin, unknownProbeOriginNotice(data.LocalDevice.Reason)
	}
	for _, device := range data.Devices {
		for _, server := range device.Servers {
			if server.ID == from {
				return probeOriginViewResult{
					From: from, Known: true, DeviceID: device.ID, DeviceName: device.Name,
					ServerID: server.ID, ServerName: server.Name,
				}, ""
			}
		}
	}
	return probeOriginViewResult{From: from}, fmt.Sprintf(
		"找不到起点服务器 %s，或它还未关联机器；请核对后再选择。", from)
}

func unknownProbeOriginNotice(reason string) string {
	switch reason {
	case "local-device-not-set":
		return "本机机器尚未登记，无法实测；请先登记本机机器。"
	case "local-device-deleted":
		return "本机机器已从机器地图删除，无法实测；请重新登记本机机器。"
	case "device-missing-from-snapshot":
		return "本机机器不在当前快照里，无法实测；请先同步电脑缓存。"
	case "client-device-not-recorded":
		return "本机机器还没有随快照记录，无法实测；请先同步电脑缓存。"
	default:
		return "本机机器无法识别，无法实测。"
	}
}

func topologyDeviceByName(data *webui.TopologyData, name string) *webui.TopologyDevice {
	for index := range data.Devices {
		if data.Devices[index].Name == name {
			return &data.Devices[index]
		}
	}
	return nil
}

// membershipsFromData 把只读数据里的网络成员换回拨号规划需要的模型。
func membershipsFromData(data *webui.TopologyData) map[string][]*models.NetworkMembership {
	networks := make(map[string]webui.TopologyNetwork, len(data.Networks))
	for _, network := range data.Networks {
		networks[network.ID] = network
	}
	out := make(map[string][]*models.NetworkMembership)
	for index := range data.Memberships {
		membership := data.Memberships[index]
		network, ok := networks[membership.NetworkID]
		if !ok {
			continue
		}
		out[membership.DeviceID] = append(out[membership.DeviceID], &models.NetworkMembership{
			DeviceID: membership.DeviceID, NetworkID: membership.NetworkID,
			NetworkType: models.NetworkType(network.Type), Address: membership.Address,
			NetworkName: network.Name, RegistrationOrder: membership.RegistrationOrder,
		})
	}
	return out
}

func networkLinksFromData(data *webui.TopologyData) []*models.NetworkLink {
	out := make([]*models.NetworkLink, 0, len(data.Links))
	for _, link := range data.Links {
		out = append(out, &models.NetworkLink{
			FromNetworkID: link.FromNetworkID, ToNetworkID: link.ToNetworkID, Note: link.Note,
		})
	}
	return out
}
