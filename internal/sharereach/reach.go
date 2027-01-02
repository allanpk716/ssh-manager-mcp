// Package sharereach 从每台所选服务器出发，实测它能不能自己连到网络硬
// 盘的 445 端口，并给出每条线路的类型、网络名、耗时与推荐结论。检查命
// 令只包含地址、端口与超时，不发送任何共享账号或密码。
package sharereach

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/probe"
	"ssh-manager-mcp/internal/sshbroker"
)

// SMBPort 是网络硬盘上服务器消息块协议使用的固定 TCP 端口。
const SMBPort = 445

// DefaultConcurrency 是同时检查的服务器数量上限。
const DefaultConcurrency = 5

// DefaultServerTimeout 是单台服务器的检查总时长上限。
const DefaultServerTimeout = 15 * time.Second

// DefaultAttempts 是每个地址重复建连的次数；取中位数抑制偶发抖动。
const DefaultAttempts = 3

// RouteType 标明一条线路按登记数据属于哪一类。
type RouteType string

const (
	// RouteSameLAN 表示服务器与网络硬盘在同一个物理局域网。
	RouteSameLAN RouteType = "same-lan"
	// RouteLinkedLAN 表示服务器所在网络登记了到网络硬盘所在物理局域网
	// 的互通。
	RouteLinkedLAN RouteType = "linked-lan"
	// RouteVirtualLAN 表示服务器与网络硬盘在同一个虚拟局域网。
	RouteVirtualLAN RouteType = "virtual-lan"
	// RouteNone 表示按登记数据没有已知线路；地址仍会实测，但挂载不能
	// 使用它，直到 owner 登记网络或互通。
	RouteNone RouteType = "none"
)

// RouteLabel 返回线路类型的中文短语。
func (r RouteType) RouteLabel() string {
	switch r {
	case RouteSameLAN:
		return "局域网"
	case RouteLinkedLAN:
		return "互通的局域网"
	case RouteVirtualLAN:
		return "虚拟局域网"
	default:
		return "还没登记互通"
	}
}

// AddressCandidate 是待实测的一条线路：地址、它登记的网络与线路类型。
type AddressCandidate struct {
	Address     string
	NetworkName string
	NetworkType models.NetworkType
	Route       RouteType
}

// ServerTarget 是一台待检查的服务器与它要测的全部候选地址。
type ServerTarget struct {
	Server    *models.Server
	Addresses []AddressCandidate
}

// Outcome 是一台服务器的检查总结。
type Outcome string

const (
	// OutcomeReachable 表示至少一条候选地址实测能连。
	OutcomeReachable Outcome = "reachable"
	// OutcomeUnreachable 表示全部候选地址实测连不上。
	OutcomeUnreachable Outcome = "unreachable"
	// OutcomeUnchecked 表示没法检查：服务器登录不上或缺少检查工具。
	OutcomeUnchecked Outcome = "unchecked"
)

// AddressResult 是一条候选地址的实测结论。Duration 为三次建连耗时的中
// 位数；连不上时表示服务器报告的耗时（可能未知）。
type AddressResult struct {
	Candidate     AddressCandidate
	Reachable     bool
	Duration      time.Duration
	ErrorCategory models.ProbeErrorCategory
	// Recommended 表示这是本次检查推荐的线路。
	Recommended bool
}

// ServerResult 是一台服务器的完整检查结论。
type ServerResult struct {
	ServerID   string
	ServerName string
	Outcome    Outcome
	// Reason 只在没法检查或连不上时填写，说明原因。
	Reason string
	// Lines 按推荐顺序排列；推荐线路排第一。
	Lines      []AddressResult
	Conclusion string
	CheckedAt  time.Time
}

// Executor 在一台服务器上执行固定检查命令并返回标准输出。实现必须与共
// 享存储挂载使用同一条统一拨号路径；命令里只有地址、端口与超时。
type Executor func(
	ctx context.Context, server *models.Server, command string,
) (string, error)

// Service 从服务器侧实测到网络硬盘 445 端口的连通性。
type Service struct {
	Execute Executor
	// Port 默认使用 445；测试可覆盖。
	Port int
	// Concurrency 默认 5。
	Concurrency int
	// ServerTimeout 是单台服务器的总时长上限，默认 15 秒。
	ServerTimeout time.Duration
	// Attempts 是每个地址的建连次数，默认 3。
	Attempts int
	// Now 缺省使用标准时间。
	Now func() time.Time
}

// Check 并发检查每台服务器。单台失败不影响其余；返回顺序与输入一致。
// 总并发 5，每台 15 秒。
func (s *Service) Check(ctx context.Context, targets []ServerTarget) []ServerResult {
	concurrency := s.Concurrency
	if concurrency <= 0 {
		concurrency = DefaultConcurrency
	}
	results := make([]ServerResult, len(targets))
	if len(targets) == 0 {
		return results
	}
	limiter := make(chan struct{}, concurrency)
	var wait sync.WaitGroup
	for index := range targets {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			limiter <- struct{}{}
			defer func() { <-limiter }()
			results[index] = s.checkServer(ctx, targets[index])
		}(index)
	}
	wait.Wait()
	return results
}

func (s *Service) checkServer(ctx context.Context, target ServerTarget) ServerResult {
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	result := ServerResult{
		ServerID: target.Server.ID, ServerName: target.Server.Name,
		CheckedAt: now,
	}
	candidates := dedupeCandidates(target.Addresses)
	if len(candidates) == 0 {
		result.Outcome = OutcomeUnchecked
		result.Reason = "没有可检查的地址"
		result.Conclusion = "没法检查：没有可检查的地址。"
		return result
	}
	timeout := s.ServerTimeout
	if timeout <= 0 {
		timeout = DefaultServerTimeout
	}
	attempts := s.Attempts
	if attempts <= 0 {
		attempts = DefaultAttempts
	}
	port := s.Port
	if port == 0 {
		port = SMBPort
	}

	serverCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	perAttempt := perAttemptTimeout(timeout, len(candidates), attempts)
	items := make([]probe.ShellCommandItem, 0, len(candidates)*attempts)
	for _, candidate := range candidates {
		for attempt := 0; attempt < attempts; attempt++ {
			items = append(items, probe.ShellCommandItem{
				Address: candidate.Address, Port: port, Timeout: perAttempt,
			})
		}
	}
	command, err := probe.BuildShellProbeCommand(
		models.NormalizeShellType(string(target.Server.ShellType)), items)
	if err != nil {
		result.Outcome = OutcomeUnchecked
		result.Reason = "地址不能用于检查命令"
		result.Conclusion = fmt.Sprintf("没法检查：%v。", err)
		return result
	}
	stdout, execErr := s.Execute(serverCtx, target.Server, command)
	if execErr != nil {
		result.Outcome = OutcomeUnchecked
		result.Reason = "服务器登录不上或命令执行失败"
		result.Conclusion = "没法检查：这台服务器现在登录不上，无法替它测试到网络硬盘的线路。先确认服务器仍然可以连接，再重新检查。"
		return result
	}
	parsed := probe.ParseShellProbeOutput(stdout, len(items))
	lines := summarizeCandidates(candidates, parsed, attempts)
	recommendLine(&lines)
	result.Lines = lines
	missingTool := false
	missingResult := false
	reachable := false
	for _, line := range lines {
		if line.Reachable {
			reachable = true
		}
		if line.ErrorCategory == models.ProbeErrorMissingTool {
			missingTool = true
		}
		if !line.Reachable && line.ErrorCategory == models.ProbeErrorNoResult {
			missingResult = true
		}
	}
	switch {
	case reachable:
		result.Outcome = OutcomeReachable
		result.Conclusion = reachableConclusion(lines)
	case missingTool, missingResult:
		result.Outcome = OutcomeUnchecked
		if missingTool {
			result.Reason = "服务器上没有检查工具"
			result.Conclusion = "没法检查：这台服务器上没有检查工具（需要 bash 与 timeout，或 nc）。请先安装后再重新检查。"
		} else {
			result.Reason = "服务器没有返回检查结果"
			result.Conclusion = "没法检查：服务器没有返回检查结果，不能据此判断网络硬盘是否连不上。请稍后重试。"
		}
	default:
		result.Outcome = OutcomeUnreachable
		result.Reason = unreachableReason(lines)
		result.Conclusion = unreachableConclusion(lines)
	}
	return result
}

// perAttemptTimeout 把单台服务器的总时长按地址数与次数均分，并夹在
// 1 秒到 5 秒之间，保证既受总时长约束又不至于短到测不出真实耗时。
func perAttemptTimeout(total time.Duration, addresses, attempts int) time.Duration {
	if addresses <= 0 || attempts <= 0 {
		return total
	}
	per := total / time.Duration(addresses*attempts)
	if per <= 0 {
		return time.Millisecond
	}
	if per > 5*time.Second {
		return 5 * time.Second
	}
	return per
}

func dedupeCandidates(in []AddressCandidate) []AddressCandidate {
	out := make([]AddressCandidate, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, candidate := range in {
		key := strings.ToLower(strings.TrimSpace(candidate.Address))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, candidate)
	}
	return out
}

// summarizeCandidates 把三次建连的结果汇总成每个地址一条结论。
func summarizeCandidates(
	candidates []AddressCandidate, parsed []probe.ShellProbeResult, attempts int,
) []AddressResult {
	lines := make([]AddressResult, 0, len(candidates))
	for index, candidate := range candidates {
		start := index * attempts
		end := start + attempts
		if start > len(parsed) {
			start = len(parsed)
		}
		if end > len(parsed) {
			end = len(parsed)
		}
		group := parsed[start:end]
		line := AddressResult{Candidate: candidate, Duration: -1}
		durations := make([]time.Duration, 0, len(group))
		categories := make([]models.ProbeErrorCategory, 0, len(group))
		for _, attempt := range group {
			if attempt.OK {
				line.Reachable = true
				durations = append(durations, attempt.Duration)
			} else {
				if attempt.Category != models.ProbeErrorNoResult && attempt.Duration >= 0 {
					durations = append(durations, attempt.Duration)
				}
				categories = append(categories, attempt.Category)
			}
		}
		if len(durations) > 0 {
			line.Duration = medianDuration(durations)
		}
		if !line.Reachable {
			line.ErrorCategory = firstMeaningfulCategory(categories)
		}
		lines = append(lines, line)
	}
	return lines
}

func medianDuration(values []time.Duration) time.Duration {
	if len(values) == 0 {
		return -1
	}
	sorted := append([]time.Duration(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	return sorted[len(sorted)/2]
}

func firstMeaningfulCategory(categories []models.ProbeErrorCategory) models.ProbeErrorCategory {
	for _, category := range categories {
		if category != models.ProbeErrorNoResult {
			return category
		}
	}
	if len(categories) > 0 {
		return categories[0]
	}
	return models.ProbeErrorNoResult
}

// recommendLine 复用统一实测排序：把能连的线路按「快慢差距明显才降档」
// 重排，推荐线路排第一；连不上的保留在后面。
func recommendLine(lines *[]AddressResult) {
	plan := sshbroker.DialAddressPlan{Candidates: make([]sshbroker.DialAddress, 0, len(*lines))}
	for _, line := range *lines {
		plan.Candidates = append(plan.Candidates, sshbroker.DialAddress{
			Address: line.Candidate.Address, NetworkName: line.Candidate.NetworkName,
			Source: dialSourceForRoute(line.Candidate.Route),
		})
	}
	observations := make([]sshbroker.DialObservation, 0, len(*lines))
	for index, line := range *lines {
		observations = append(observations, sshbroker.DialObservation{
			Network: line.Candidate.NetworkName, Address: line.Candidate.Address,
			OK: line.Reachable, Duration: line.Duration, ObservedAt: time.Now(),
			Source: sshbroker.DialObservationSourceProbe,
		})
		_ = index
	}
	ordered := sshbroker.OrderDialPlanByMeasuredResults(plan, observations, time.Now())
	byKey := make(map[string]AddressResult, len(*lines))
	for _, line := range *lines {
		byKey[strings.ToLower(line.Candidate.Address)] = line
	}
	out := make([]AddressResult, 0, len(*lines))
	for _, candidate := range ordered.Candidates {
		if line, ok := byKey[strings.ToLower(candidate.Address)]; ok {
			out = append(out, line)
			delete(byKey, strings.ToLower(candidate.Address))
		}
	}
	// OrderDialPlanByMeasuredResults 只会重排已知线路；兜底保持原序。
	for _, line := range *lines {
		if _, ok := byKey[strings.ToLower(line.Candidate.Address)]; ok {
			out = append(out, line)
		}
	}
	for index := range out {
		out[index].Recommended = false
	}
	for index := range out {
		if out[index].Reachable {
			out[index].Recommended = true
			break
		}
	}
	*lines = out
}

func dialSourceForRoute(route RouteType) models.DialAddressSource {
	switch route {
	case RouteSameLAN:
		return models.DialAddressSourcePhysical
	case RouteLinkedLAN:
		return models.DialAddressSourceLinked
	case RouteVirtualLAN:
		return models.DialAddressSourceVirtual
	default:
		return models.DialAddressSourceRegistered
	}
}

func reachableConclusion(lines []AddressResult) string {
	for _, line := range lines {
		if !line.Recommended {
			continue
		}
		duration := ""
		if line.Duration >= 0 {
			duration = " · " + models.FormatDurationMillisecondsLabel(line.Duration)
		}
		switch line.Candidate.Route {
		case RouteSameLAN:
			return "能直接连 · 局域网" + duration
		case RouteLinkedLAN:
			return "能直接连 · 互通的局域网" + duration
		case RouteVirtualLAN:
			slow := ""
			if line.Duration > 20*time.Millisecond {
				slow = "，会比较慢"
			}
			return "能连 · 虚拟局域网" + duration + slow
		default:
			return "能连 · 还没登记互通" + duration
		}
	}
	return "能连"
}

func unreachableReason(lines []AddressResult) string {
	for _, line := range lines {
		if line.ErrorCategory != models.ProbeErrorNoResult {
			return models.ProbeErrorCategoryLabel(line.ErrorCategory)
		}
	}
	return "服务器没有返回检查结果"
}

func unreachableConclusion(lines []AddressResult) string {
	return "连不上：这台服务器和网络硬盘不在一个局域网。可以给两边都装 NetBird 或 Tailscale，" +
		"再填网络硬盘的虚拟局域网地址；或者换一台同一个局域网里的服务器。"
}

// CandidatesForServer 把网络硬盘设备的全部登记地址按「这台服务器出发
// 的线路类型」整理成候选。没有共同网络或互通登记的地址也会保留，线路
// 标为还没登记互通；这类地址实测能连也只作提示，挂载仍须先登记。
func CandidatesForServer(
	providerMemberships, serverMemberships []*models.NetworkMembership,
	networkLinks []*models.NetworkLink,
) []AddressCandidate {
	serverNetworks := make(map[string]bool, len(serverMemberships))
	for _, membership := range serverMemberships {
		if membership == nil {
			continue
		}
		serverNetworks[membership.NetworkID] = true
	}
	linkedTargets := make(map[string]bool, len(networkLinks))
	for _, link := range networkLinks {
		if link == nil {
			continue
		}
		if serverNetworks[link.FromNetworkID] {
			linkedTargets[link.ToNetworkID] = true
		}
	}
	out := make([]AddressCandidate, 0, len(providerMemberships))
	for _, membership := range providerMemberships {
		if membership == nil {
			continue
		}
		route := RouteNone
		switch membership.NetworkType {
		case models.NetworkPhysical:
			switch {
			case serverNetworks[membership.NetworkID]:
				route = RouteSameLAN
			case linkedTargets[membership.NetworkID]:
				route = RouteLinkedLAN
			}
		case models.NetworkVirtual:
			if serverNetworks[membership.NetworkID] {
				route = RouteVirtualLAN
			}
		}
		out = append(out, AddressCandidate{
			Address: membership.Address, NetworkName: membership.NetworkName,
			NetworkType: membership.NetworkType, Route: route,
		})
	}
	return dedupeByAddress(out)
}

// dedupeByAddress 去掉重复地址，保留线路优先级更高的一条：局域网、互通
// 的局域网、虚拟局域网、还没登记互通。
func dedupeByAddress(candidates []AddressCandidate) []AddressCandidate {
	out := make([]AddressCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		replaced := false
		for index := range out {
			if strings.EqualFold(out[index].Address, candidate.Address) {
				if routePriority(candidate.Route) > routePriority(out[index].Route) {
					out[index] = candidate
				}
				replaced = true
				break
			}
		}
		if !replaced {
			out = append(out, candidate)
		}
	}
	return out
}

func routePriority(route RouteType) int {
	switch route {
	case RouteSameLAN:
		return 3
	case RouteLinkedLAN:
		return 2
	case RouteVirtualLAN:
		return 1
	default:
		return 0
	}
}

func seenAddress(candidates []AddressCandidate, address string) bool {
	for _, candidate := range candidates {
		if strings.EqualFold(candidate.Address, address) {
			return true
		}
	}
	return false
}

// FormAddressCandidate 是表单里新填、还没登记设备的地址；没有网络名与
// 线路类型，直接实测。
func FormAddressCandidate(address string) AddressCandidate {
	return AddressCandidate{Address: address}
}

// BestRoute 返回一台服务器到网络硬盘提供方设备按登记数据算出的最佳
// 线路。只读登记数据，不做任何网络访问。
func BestRoute(
	providerMemberships, serverMemberships []*models.NetworkMembership,
	networkLinks []*models.NetworkLink,
) RouteType {
	plan := sshbroker.PlanDirectAddresses(providerMemberships, serverMemberships, networkLinks)
	if len(plan.Candidates) == 0 {
		return RouteNone
	}
	switch plan.Candidates[0].Source {
	case models.DialAddressSourcePhysical:
		return RouteSameLAN
	case models.DialAddressSourceLinked:
		return RouteLinkedLAN
	case models.DialAddressSourceVirtual:
		return RouteVirtualLAN
	default:
		return RouteNone
	}
}
