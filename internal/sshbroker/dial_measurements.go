package sshbroker

import (
	"sort"
	"time"

	"ssh-manager-mcp/internal/store"
)

// MeasuredDialObservationLifetime 是候选排序可使用的观察年龄上限。
const MeasuredDialObservationLifetime = 24 * time.Hour

// FailedDialObservationLifetime 是「连不上」记录影响排序的年龄上限。电脑会
// 换地方，旧的失败不能让局域网地址长期排在后面。
const FailedDialObservationLifetime = 10 * time.Minute

// DialObservationSourceProbe 是连通探测工具写下的观察来源；只有它携带的
// 耗时适合用来比较线路快慢。
const DialObservationSourceProbe = "probe"

// DialObservation 是候选地址排序使用的本地观察。地址与网络共同定位一条
// 候选线路；来源沿用本地探测结果文件里的固定代号。
type DialObservation struct {
	Network    string
	Address    string
	OK         bool
	Duration   time.Duration
	ObservedAt time.Time
	Source     string
	// LastProbeDuration 与 LastProbeObservedAt 是这条候选最近一次测速的
	// 耗时与时间。真实 SSH 连接的观察会覆盖记录本身，但保留这两个字段，
	// 排序继续用测速耗时比较。
	LastProbeDuration   time.Duration
	LastProbeObservedAt time.Time
}

// OrderDialPlanByMeasuredResults 按本地实测结果稳定重排候选地址。默认顺
// 序仍是基础规划给出的顺序（服务器条目的登录地址仍在直连候选之后）；同
// 一档内不改变原来的先后。
//
// 连通与否看同一条候选最新的一条观察（两种来源都算）；耗时比较只看 24
// 小时内的最近一次测速字段，真实 SSH 连接的耗时不会参与快慢比较。没有
// 观察、耗时未知以及不超过「最快测速耗时的 2 倍、且比最快测速耗时多 10
// 毫秒」上限的候选在第 0 档；明显更慢的在第 1 档；最近 10 分钟内失败的在
// 第 2 档。服务器条目的登录地址按同样规则参加比较：它自己的观察保存在
// 固定的登录地址标识下，不会和登记网络混淆。
func OrderDialPlanByMeasuredResults(
	plan DialAddressPlan, observations []DialObservation, now time.Time,
) DialAddressPlan {
	type measuredCandidate struct {
		candidate DialAddress
		tier      int
	}

	type observationKey struct {
		network string
		address string
	}

	latest := make(map[observationKey]DialObservation, len(observations))
	probes := make(map[observationKey]dialProbeTiming, len(observations))
	for _, observation := range observations {
		if observation.ObservedAt.IsZero() || observation.ObservedAt.After(now) {
			continue
		}
		key := observationKey{network: observation.Network, address: store.NormalizeSSHHost(observation.Address)}
		current, exists := latest[key]
		if !exists || observation.ObservedAt.After(current.ObservedAt) {
			latest[key] = observation
		}
		timing, ok := dialObservationProbeTiming(observation)
		if !ok || timing.observedAt.After(now) ||
			now.Sub(timing.observedAt) > MeasuredDialObservationLifetime {
			continue
		}
		previous, exists := probes[key]
		if !exists || timing.observedAt.After(previous.observedAt) {
			probes[key] = timing
		}
	}

	fastest := time.Duration(-1)
	for _, timing := range probes {
		if timing.duration < 0 {
			continue
		}
		if fastest < 0 || timing.duration < fastest {
			fastest = timing.duration
		}
	}
	slowLimit := time.Duration(-1)
	if fastest >= 0 {
		twiceFastest := 2 * fastest
		fastestPlusTen := fastest + 10*time.Millisecond
		if twiceFastest > fastestPlusTen {
			slowLimit = twiceFastest
		} else {
			slowLimit = fastestPlusTen
		}
	}

	measured := make([]measuredCandidate, 0, len(plan.Candidates))
	for _, candidate := range plan.Candidates {
		item := measuredCandidate{candidate: candidate, tier: 0}
		network := DialObservationNetwork(candidate)
		observation, exists := latest[observationKey{
			network: network,
			address: store.NormalizeSSHHost(candidate.Address),
		}]
		if exists {
			if !observation.OK && now.Sub(observation.ObservedAt) <= FailedDialObservationLifetime {
				item.tier = 2
			} else if timing, measured := probes[observationKey{
				network: network,
				address: store.NormalizeSSHHost(candidate.Address),
			}]; measured && slowLimit >= 0 && timing.duration > slowLimit {
				item.tier = 1
			}
		}
		measured = append(measured, item)
	}
	sort.SliceStable(measured, func(i, j int) bool {
		return measured[i].tier < measured[j].tier
	})
	out := make([]DialAddress, 0, len(measured))
	for _, item := range measured {
		out = append(out, item.candidate)
	}
	plan.Candidates = out
	return plan
}

// dialProbeTiming 是一条候选最近一次测速的耗时与时间。
type dialProbeTiming struct {
	duration   time.Duration
	observedAt time.Time
}

// dialObservationProbeTiming 取一条观察携带的最近一次测速耗时与时间。
// 直接构造的观察（例如共享存储选址）可能只填了来源与耗时，没有单独的
// 测速字段；这种来源为 probe 的成功观察按测速结果对待。
func dialObservationProbeTiming(observation DialObservation) (dialProbeTiming, bool) {
	if !observation.LastProbeObservedAt.IsZero() {
		return dialProbeTiming{duration: observation.LastProbeDuration, observedAt: observation.LastProbeObservedAt}, true
	}
	if observation.Source == DialObservationSourceProbe && observation.OK && observation.Duration >= 0 {
		return dialProbeTiming{duration: observation.Duration, observedAt: observation.ObservedAt}, true
	}
	return dialProbeTiming{}, false
}
