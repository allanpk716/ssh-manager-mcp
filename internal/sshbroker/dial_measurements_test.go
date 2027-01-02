package sshbroker

import (
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
)

func measurementMembership(deviceID, networkID, networkName, address string, networkType models.NetworkType, order int64) *models.NetworkMembership {
	return &models.NetworkMembership{
		DeviceID: deviceID, NetworkID: networkID, NetworkName: networkName,
		NetworkType: networkType, Address: address, RegistrationOrder: order,
	}
}

func TestPlanDirectAddressesUsesLinkedNetworksAndDirection(t *testing.T) {
	target := []*models.NetworkMembership{
		measurementMembership("target", "net-home", "家A局域网", "192.0.2.10", models.NetworkPhysical, 2),
		measurementMembership("target", "net-company", "公司局域网", "192.0.2.20", models.NetworkPhysical, 1),
		measurementMembership("target", "net-virtual", "虚拟网", "100.64.0.10", models.NetworkVirtual, 3),
	}
	dialer := []*models.NetworkMembership{
		measurementMembership("dialer", "net-home", "家A局域网", "192.0.2.2", models.NetworkPhysical, 1),
		measurementMembership("dialer", "net-virtual", "虚拟网", "100.64.0.2", models.NetworkVirtual, 2),
	}
	links := []*models.NetworkLink{{
		FromNetworkID: "net-home", ToNetworkID: "net-company",
		FromNetworkName: "家A局域网", ToNetworkName: "公司局域网",
	}}

	got := PlanDirectAddresses(target, dialer, links)
	wantSources := []DialAddressSource{DialAddressPhysical, DialAddressLinked, DialAddressVirtual}
	if len(got.Candidates) != len(wantSources) {
		t.Fatalf("linked candidates = %+v", got.Candidates)
	}
	for index, want := range wantSources {
		if got.Candidates[index].Source != want {
			t.Fatalf("candidate %d source = %s, want %s", index, got.Candidates[index].Source, want)
		}
	}

	reverse := []*models.NetworkLink{{
		FromNetworkID: "net-company", ToNetworkID: "net-home",
		FromNetworkName: "公司局域网", ToNetworkName: "家A局域网",
	}}
	reversePlan := PlanDirectAddresses(target, dialer, reverse)
	if len(reversePlan.Candidates) != 2 || reversePlan.Candidates[0].Source != DialAddressPhysical ||
		reversePlan.Candidates[1].Source != DialAddressVirtual {
		t.Fatalf("reverse link must not make the company network reachable: %+v", reversePlan.Candidates)
	}
}

func TestPlanDirectAddressesKeepsCommonSourceForEquivalentAddress(t *testing.T) {
	target := []*models.NetworkMembership{
		measurementMembership("target", "net-company", "公司局域网", "192.0.2.10", models.NetworkPhysical, 1),
		measurementMembership("target", "net-home", "家A局域网", "192.0.2.10", models.NetworkPhysical, 2),
	}
	dialer := []*models.NetworkMembership{
		measurementMembership("dialer", "net-home", "家A局域网", "192.0.2.2", models.NetworkPhysical, 1),
	}
	links := []*models.NetworkLink{{FromNetworkID: "net-home", ToNetworkID: "net-company"}}

	got := PlanDirectAddresses(target, dialer, links)
	if len(got.Candidates) != 1 || got.Candidates[0].Source != DialAddressPhysical ||
		got.Candidates[0].NetworkName != "家A局域网" {
		t.Fatalf("equivalent address must keep the higher-priority common source: %+v", got.Candidates)
	}
}

func TestFirstTrustTreatsLinkedSourceLikePhysicalSource(t *testing.T) {
	plan := DialAddressPlan{Candidates: []DialAddress{
		{Source: DialAddressPhysical},
		{Source: DialAddressLinked},
		{Source: DialAddressVirtual},
	}}
	got := keepVirtualLanCandidates(plan)
	if len(got.Candidates) != 1 || got.Candidates[0].Source != DialAddressVirtual {
		t.Fatalf("first trust must keep only virtual candidates: %+v", got.Candidates)
	}
}

func TestOrderDialPlanByMeasuredResultsBoundaries(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	plan := DialAddressPlan{Candidates: []DialAddress{
		{NetworkName: "物理网", Address: "192.0.2.1", Source: DialAddressPhysical},
		{NetworkName: "互通网", Address: "192.0.2.2", Source: DialAddressLinked},
		{NetworkName: "虚拟网", Address: "100.64.0.3", Source: DialAddressVirtual},
	}}
	observation := func(network, address string, duration time.Duration, ok bool) DialObservation {
		return DialObservation{
			Network: network, Address: address, OK: ok, Duration: duration,
			ObservedAt: now.Add(-time.Minute), Source: DialObservationSourceProbe,
		}
	}

	got := OrderDialPlanByMeasuredResults(plan, []DialObservation{
		observation("物理网", "192.0.2.1", 10*time.Millisecond, true),
		observation("互通网", "192.0.2.2", 20*time.Millisecond, true),
		observation("虚拟网", "100.64.0.3", 30*time.Millisecond, true),
	}, now)
	if got.Candidates[0].Address != "192.0.2.1" || got.Candidates[1].Address != "192.0.2.2" ||
		got.Candidates[2].Address != "100.64.0.3" {
		t.Fatalf("exactly max(2x fastest, fastest+10ms) must stay in tier 0: %+v", got.Candidates)
	}

	got = OrderDialPlanByMeasuredResults(plan, []DialObservation{
		observation("物理网", "192.0.2.1", 15*time.Millisecond, true),
		observation("互通网", "192.0.2.2", 25*time.Millisecond, true),
		observation("虚拟网", "100.64.0.3", 26*time.Millisecond, true),
	}, now)
	if got.Candidates[0].Address != "192.0.2.1" || got.Candidates[1].Address != "192.0.2.2" ||
		got.Candidates[2].Address != "100.64.0.3" {
		t.Fatalf("exactly fastest+10ms must stay in tier 0: %+v", got.Candidates)
	}
}

func TestOrderDialPlanByMeasuredResultsFailureExpiryAndDialSource(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	plan := DialAddressPlan{Candidates: []DialAddress{
		{NetworkName: "物理网", Address: "192.0.2.1", Source: DialAddressPhysical},
		{NetworkName: "互通网", Address: "192.0.2.2", Source: DialAddressLinked},
		{NetworkName: "虚拟网", Address: "100.64.0.3", Source: DialAddressVirtual},
	}}
	allFailed := []DialObservation{
		{Network: "互通网", Address: "192.0.2.2", OK: false, ObservedAt: now.Add(-time.Minute)},
		{Network: "物理网", Address: "192.0.2.1", OK: false, ObservedAt: now.Add(-time.Minute)},
		{Network: "虚拟网", Address: "100.64.0.3", OK: false, ObservedAt: now.Add(-time.Minute)},
	}
	got := OrderDialPlanByMeasuredResults(plan, allFailed, now)
	for index, want := range []string{"192.0.2.1", "192.0.2.2", "100.64.0.3"} {
		if got.Candidates[index].Address != want {
			t.Fatalf("all failed must preserve the default order: %+v", got.Candidates)
		}
	}

	expired := []DialObservation{{
		Network: "虚拟网", Address: "100.64.0.3", OK: false,
		ObservedAt: now.Add(-25 * time.Hour),
	}}
	got = OrderDialPlanByMeasuredResults(plan, expired, now)
	if got.Candidates[0].Address != "192.0.2.1" {
		t.Fatalf("expired observation must not reorder candidates: %+v", got.Candidates)
	}

	latestFailure := []DialObservation{
		{Network: "物理网", Address: "192.0.2.1", OK: true, Duration: time.Millisecond,
			ObservedAt: now.Add(-2 * time.Minute), Source: DialObservationSourceProbe},
		{Network: "物理网", Address: "192.0.2.1", OK: false,
			ObservedAt: now.Add(-time.Minute), Source: "dial"},
	}
	got = OrderDialPlanByMeasuredResults(plan, latestFailure, now)
	if got.Candidates[0].Address != "192.0.2.2" {
		t.Fatalf("latest failed observation must move the candidate last: %+v", got.Candidates)
	}

	dialOnly := []DialObservation{{
		Network: "虚拟网", Address: "100.64.0.3", OK: true, Duration: time.Hour,
		ObservedAt: now.Add(-time.Minute), Source: "dial",
	}}
	got = OrderDialPlanByMeasuredResults(plan, dialOnly, now)
	if got.Candidates[0].Address != "192.0.2.1" {
		t.Fatalf("dial duration must not outrank default source priority: %+v", got.Candidates)
	}
}

func TestOrderDialPlanByMeasuredResultsKeepsProbeTimingAfterDial(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	plan := DialAddressPlan{Candidates: []DialAddress{
		{NetworkName: "物理网", Address: "192.0.2.1", Source: DialAddressPhysical},
		{NetworkName: "虚拟网", Address: "100.64.0.3", Source: DialAddressVirtual},
	}}
	observations := []DialObservation{
		{
			// 物理网最近一次是真实连接，耗时很快；最近一次测速是 64 毫秒。
			Network: "物理网", Address: "192.0.2.1", OK: true,
			Duration: 600 * time.Microsecond, ObservedAt: now.Add(-time.Minute), Source: "dial",
			LastProbeDuration: 64 * time.Millisecond, LastProbeObservedAt: now.Add(-2 * time.Minute),
		},
		{
			Network: "虚拟网", Address: "100.64.0.3", OK: true,
			Duration: time.Millisecond, ObservedAt: now.Add(-2 * time.Minute), Source: DialObservationSourceProbe,
			LastProbeDuration: time.Millisecond, LastProbeObservedAt: now.Add(-2 * time.Minute),
		},
	}
	got := OrderDialPlanByMeasuredResults(plan, observations, now)
	if got.Candidates[0].Address != "100.64.0.3" {
		t.Fatalf("真实连接盖掉测速记录后，排序仍应使用测速耗时：%+v", got.Candidates)
	}
}

func TestOrderDialPlanIgnoresOldFailure(t *testing.T) {
	now := time.Now()
	plan := DialAddressPlan{Candidates: []DialAddress{
		{Address: "192.168.1.2", NetworkName: "office", Source: DialAddressPhysical},
		{Address: "100.64.0.2", NetworkName: "overlay", Source: DialAddressVirtual},
	}}
	for age, wantFirst := range map[time.Duration]string{
		FailedDialObservationLifetime: "100.64.0.2", FailedDialObservationLifetime + time.Second: "192.168.1.2",
	} {
		ordered := OrderDialPlanByMeasuredResults(plan, []DialObservation{
			{Network: "office", Address: "192.168.1.2", ObservedAt: now.Add(-age), Source: "dial"},
		}, now)
		if got := ordered.Candidates[0].Address; got != wantFirst {
			t.Fatalf("failure age %v: first = %s, want %s", age, got, wantFirst)
		}
	}
}

// TestOrderDialPlanByMeasuredResultsLoginAddressTiers: 服务器条目的登录地址候
// 选按同一套分档规则比较：基础位置仍在直连候选之后，只有直连候选明显更
// 慢或刚刚失败时才会排到前面；登录地址自己失败或没测过都不会提前。
func TestOrderDialPlanByMeasuredResultsLoginAddressTiers(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	basePlan := DialAddressPlan{Candidates: []DialAddress{
		{NetworkName: "物理网", Address: "192.0.2.1", Source: DialAddressPhysical},
		{NetworkName: "虚拟网", Address: "100.64.0.3", Source: DialAddressVirtual},
		{Address: "203.0.113.9", Source: DialAddressFallback},
	}}
	probe := func(network, address string, duration time.Duration, ok bool) DialObservation {
		return DialObservation{
			Network: network, Address: address, OK: ok, Duration: duration,
			ObservedAt: now.Add(-time.Minute), Source: DialObservationSourceProbe,
		}
	}
	failure := func(network, address string) DialObservation {
		return DialObservation{
			Network: network, Address: address, OK: false,
			ObservedAt: now.Add(-time.Minute), Source: "dial",
		}
	}
	loginNetwork := models.LoginAddressObservationNetwork

	cases := []struct {
		name         string
		observations []DialObservation
		want         []string
	}{
		{
			name: "登录地址明显更快时排到直连候选前面",
			observations: []DialObservation{
				probe("物理网", "192.0.2.1", 24*time.Millisecond, true),
				probe("虚拟网", "100.64.0.3", 24*time.Millisecond, true),
				probe(loginNetwork, "203.0.113.9", time.Millisecond, true),
			},
			want: []string{"203.0.113.9", "192.0.2.1", "100.64.0.3"},
		},
		{
			name: "耗时差不多时登录地址保持基础顺序",
			observations: []DialObservation{
				probe("物理网", "192.0.2.1", 4*time.Millisecond, true),
				probe("虚拟网", "100.64.0.3", 6*time.Millisecond, true),
				probe(loginNetwork, "203.0.113.9", 5*time.Millisecond, true),
			},
			want: []string{"192.0.2.1", "100.64.0.3", "203.0.113.9"},
		},
		{
			name: "登录地址刚刚失败时排在最后",
			observations: []DialObservation{
				probe("物理网", "192.0.2.1", 4*time.Millisecond, true),
				probe("虚拟网", "100.64.0.3", 6*time.Millisecond, true),
				failure(loginNetwork, "203.0.113.9"),
			},
			want: []string{"192.0.2.1", "100.64.0.3", "203.0.113.9"},
		},
		{
			name: "直连候选刚刚失败时登录地址提前",
			observations: []DialObservation{
				failure("物理网", "192.0.2.1"),
				probe("虚拟网", "100.64.0.3", 24*time.Millisecond, true),
				probe(loginNetwork, "203.0.113.9", time.Millisecond, true),
			},
			want: []string{"203.0.113.9", "100.64.0.3", "192.0.2.1"},
		},
		{
			name: "登录地址没测过时保持基础顺序",
			observations: []DialObservation{
				probe("物理网", "192.0.2.1", 4*time.Millisecond, true),
				probe("虚拟网", "100.64.0.3", 6*time.Millisecond, true),
			},
			want: []string{"192.0.2.1", "100.64.0.3", "203.0.113.9"},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := OrderDialPlanByMeasuredResults(basePlan, testCase.observations, now)
			addresses := make([]string, 0, len(got.Candidates))
			for _, candidate := range got.Candidates {
				addresses = append(addresses, candidate.Address)
			}
			if len(addresses) != len(testCase.want) {
				t.Fatalf("候选 = %v，想要 %v", addresses, testCase.want)
			}
			for index := range addresses {
				if addresses[index] != testCase.want[index] {
					t.Fatalf("候选 = %v，想要 %v", addresses, testCase.want)
				}
			}
		})
	}
}
