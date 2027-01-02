package sshbroker

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/proberesults"
	"ssh-manager-mcp/internal/store"
)

func membershipAt(deviceID, networkID, networkName string, networkType models.NetworkType, address string, order int64) *models.NetworkMembership {
	return &models.NetworkMembership{
		DeviceID: deviceID, NetworkID: networkID, NetworkName: networkName,
		NetworkType: networkType, Address: address, RegistrationOrder: order,
	}
}

// TestPlanServerDialAddressesOrdersAndDeduplicates: 候选地址只取两台设备共同
// 所在的网络；物理局域网优先于虚拟局域网，主地址最后；同级按登记序号；
// 重复地址只保留最高优先级的一份。
func TestPlanServerDialAddressesOrdersAndDeduplicates(t *testing.T) {
	target := []*models.NetworkMembership{
		membershipAt("device-target", "network-virtual", "虚拟局域网", models.NetworkVirtual, "100.64.10.5", 1),
		membershipAt("device-target", "network-office", "办公室局域网", models.NetworkPhysical, "192.0.2.20", 3),
		membershipAt("device-target", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.10", 2),
		// 与办公室地址相同：物理局域网优先，应保留办公室这一份。
		membershipAt("device-target", "network-virtual-copy", "重复虚拟局域网", models.NetworkVirtual, "192.0.2.20", 4),
	}
	dialer := []*models.NetworkMembership{
		membershipAt("device-dialer", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.2", 5),
		membershipAt("device-dialer", "network-office", "办公室局域网", models.NetworkPhysical, "192.0.2.3", 6),
		membershipAt("device-dialer", "network-virtual", "虚拟局域网", models.NetworkVirtual, "100.64.10.2", 7),
		membershipAt("device-dialer", "network-virtual-copy", "重复虚拟局域网", models.NetworkVirtual, "100.64.10.3", 8),
		membershipAt("device-dialer", "network-unrelated", "无关网络", models.NetworkPhysical, "203.0.113.1", 9),
	}

	got := PlanServerDialAddresses(target, dialer, "198.51.100.10")

	type wanted struct {
		address    string
		network    string
		sequence   int
		sourceName string
	}
	want := []wanted{
		{"192.0.2.10", "家A局域网", 1, "physical"},
		{"192.0.2.20", "办公室局域网", 1, "physical"},
		{"100.64.10.5", "虚拟局域网", 1, "virtual"},
		{"198.51.100.10", "", 0, "fallback"},
	}
	if len(got.Candidates) != len(want) {
		t.Fatalf("candidates = %+v, want %d entries", got.Candidates, len(want))
	}
	for i, wantItem := range want {
		gotItem := got.Candidates[i]
		if gotItem.Address != wantItem.address || gotItem.NetworkName != wantItem.network ||
			gotItem.NetworkSequence != wantItem.sequence || string(gotItem.Source) != wantItem.sourceName {
			t.Fatalf("candidate %d = %+v, want %+v", i, gotItem, wantItem)
		}
	}
	if got.FallbackOnlyReason != "" {
		t.Fatalf("common networks must produce topology candidates, reason = %q", got.FallbackOnlyReason)
	}
}

// TestPlanServerDialAddressesFallbackOnlyReasons: 拨号设备未知或没有共同网络
// 时只保留主地址并给出原因；目标本来就没有拓扑登记时保持旧部署行为，
// 不附任何原因。
func TestPlanServerDialAddressesFallbackOnlyReasons(t *testing.T) {
	target := []*models.NetworkMembership{
		membershipAt("device-target", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.10", 1),
	}
	otherNetwork := []*models.NetworkMembership{
		membershipAt("device-dialer", "network-other", "其他局域网", models.NetworkPhysical, "203.0.113.1", 2),
	}

	cases := []struct {
		name       string
		dialer     []*models.NetworkMembership
		wantReason string
	}{
		{"dialer unknown", nil, "dialer-unknown"},
		{"no common network", otherNetwork, "no-common-network"},
		{"target has no topology", nil, ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			inputTarget := target
			if testCase.name == "target has no topology" {
				inputTarget = nil
			}
			got := PlanServerDialAddresses(inputTarget, testCase.dialer, "198.51.100.10")
			if len(got.Candidates) != 1 || got.Candidates[0].Address != "198.51.100.10" ||
				got.Candidates[0].Source != DialAddressFallback {
				t.Fatalf("candidates = %+v, want only the fallback address", got.Candidates)
			}
			if string(got.FallbackOnlyReason) != testCase.wantReason {
				t.Fatalf("reason = %q, want %q", got.FallbackOnlyReason, testCase.wantReason)
			}
		})
	}
}

// TestPlanServerDialAddressesFallbackDuplicateKeepsTopologySource: 成员地址
// 与主地址重复时只试一次，但保留物理局域网来源；这不是「没有共同网络」，
// 失败时不该附补登记拓扑提示。
func TestPlanServerDialAddressesFallbackDuplicateKeepsTopologySource(t *testing.T) {
	target := []*models.NetworkMembership{
		membershipAt("device-target", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.10", 1),
	}
	dialer := []*models.NetworkMembership{
		membershipAt("device-dialer", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.2", 2),
	}

	got := PlanServerDialAddresses(target, dialer, "192.0.2.10")
	if len(got.Candidates) != 1 || got.Candidates[0].Source != DialAddressPhysical ||
		got.Candidates[0].NetworkName != "家A局域网" || got.FallbackOnlyReason != "" {
		t.Fatalf("plan = %+v, want one physical candidate and no fallback-only reason", got)
	}
}

// TestPlanServerDialAddressesKeepsEntryHostAfterRemoveAddress: 去掉机器在
// 局域网里的错误地址后，服务器条目的登录地址仍然是候选地址，登录方式
// 不受影响。
func TestPlanServerDialAddressesKeepsEntryHostAfterRemoveAddress(t *testing.T) {
	target := []*models.NetworkMembership{
		membershipAt("device-target", "network-other", "另一个局域网", models.NetworkPhysical, "10.66.66.11", 1),
	}
	dialer := []*models.NetworkMembership{
		membershipAt("device-dialer", "network-other", "另一个局域网", models.NetworkPhysical, "10.66.66.2", 2),
	}
	got := PlanServerDialAddresses(target, dialer, "172.24.200.47")
	found := false
	for _, candidate := range got.Candidates {
		if candidate.Address == "172.24.200.47" && candidate.Source == DialAddressFallback {
			found = true
		}
	}
	if !found {
		t.Fatalf("去掉错误地址后，服务器条目登录地址仍应是候选：%+v", got.Candidates)
	}
}

// TestPlanServerDialAddressesSkipsEmptyFallback: 其他地址清空后，空字符
// 串表示「没有兜底候选」，不能变成一个空主机参与连接。
func TestPlanServerDialAddressesSkipsEmptyFallback(t *testing.T) {
	target := []*models.NetworkMembership{
		membershipAt("device-target", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.10", 1),
	}
	dialer := []*models.NetworkMembership{
		membershipAt("device-dialer", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.2", 2),
	}

	got := PlanServerDialAddresses(target, dialer, "")
	if len(got.Candidates) != 1 || got.Candidates[0].Address != "192.0.2.10" ||
		got.Candidates[0].Source != DialAddressPhysical {
		t.Fatalf("plan = %+v, want only the physical membership address", got.Candidates)
	}
}

// TestPlanServerDialCandidatesAppendsOtherRegisteredAddresses: 条目已有主机
// 密钥锚时，共同网络地址仍最优先；主地址之后追加目标设备的其他网络
// 地址，物理局域网在前、虚拟局域网在后，同级按登记序号。
func TestPlanServerDialCandidatesAppendsOtherRegisteredAddresses(t *testing.T) {
	target := []*models.NetworkMembership{
		membershipAt("device-target", "network-other-virtual", "其他虚拟局域网", models.NetworkVirtual, "100.64.20.5", 1),
		membershipAt("device-target", "network-virtual", "虚拟局域网", models.NetworkVirtual, "100.64.10.5", 2),
		membershipAt("device-target", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.10", 3),
		membershipAt("device-target", "network-other-physical", "其他物理局域网", models.NetworkPhysical, "192.0.2.20", 4),
	}
	dialer := []*models.NetworkMembership{
		membershipAt("device-dialer", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.2", 5),
		membershipAt("device-dialer", "network-virtual", "虚拟局域网", models.NetworkVirtual, "100.64.10.2", 6),
	}
	srv := entryAt("srv-a", "198.51.100.10", 2202)

	got, err := PlanServerDialCandidates(ServerDialPlanInput{
		Server: srv,
		HostKeys: &fakeHostKeyStore{pins: map[string]*store.Pin{
			srv.ID: {Blob: []byte("anchor"), Format: store.PinFormatBlob},
		}},
		Topology: DialTopology{
			TargetMemberships: target, DialerMemberships: dialer, DialerKnown: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	want := []DialAddress{
		{Address: "192.0.2.10", NetworkName: "家A局域网", NetworkSequence: 1, Source: DialAddressPhysical},
		{Address: "100.64.10.5", NetworkName: "虚拟局域网", NetworkSequence: 1, Source: DialAddressVirtual},
		{Address: "198.51.100.10", Source: DialAddressFallback},
		{Address: "192.0.2.20", NetworkName: "其他物理局域网", NetworkSequence: 1, Source: DialAddressRegistered},
		{Address: "100.64.20.5", NetworkName: "其他虚拟局域网", NetworkSequence: 1, Source: DialAddressRegistered},
	}
	if len(got.Plan.Candidates) != len(want) {
		t.Fatalf("candidates = %+v, want %+v", got.Plan.Candidates, want)
	}
	for i, wantItem := range want {
		gotItem := got.Plan.Candidates[i]
		if gotItem.Address != wantItem.Address || gotItem.NetworkName != wantItem.NetworkName ||
			gotItem.NetworkSequence != wantItem.NetworkSequence || gotItem.Source != wantItem.Source {
			t.Fatalf("candidate %d = %+v, want %+v", i, got.Plan.Candidates[i], wantItem)
		}
	}
	if got.Plan.FallbackOnlyReason != "" {
		t.Fatalf("common network must clear the fallback-only reason, got %q", got.Plan.FallbackOnlyReason)
	}
}

// TestPlanServerDialCandidatesWithoutPinDoesNotAppend: 条目没有主机密钥锚
// 时不能追加目标设备登记的其他网络地址，首次锚定规则保持原样。
func TestPlanServerDialCandidatesWithoutPinDoesNotAppend(t *testing.T) {
	target := []*models.NetworkMembership{
		membershipAt("device-target", "network-other-physical", "其他物理局域网", models.NetworkPhysical, "192.0.2.20", 1),
	}
	srv := entryAt("srv-a", "198.51.100.10", 2202)

	got, err := PlanServerDialCandidates(ServerDialPlanInput{
		Server: srv, HostKeys: &fakeHostKeyStore{},
		Topology: DialTopology{TargetMemberships: target, DialerKnown: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Plan.Candidates) != 1 || got.Plan.Candidates[0].Source != DialAddressFallback {
		t.Fatalf("candidates = %+v, want only the fallback address", got.Plan.Candidates)
	}
	if got.Plan.FallbackOnlyReason != FallbackOnlyDialerUnknown {
		t.Fatalf("reason = %q, want %q", got.Plan.FallbackOnlyReason, FallbackOnlyDialerUnknown)
	}
}

// TestPlanServerDialCandidatesDeduplicatesOtherRegisteredAddresses: 其他已登
// 记地址与主地址等价时只试一次，并保留主地址这一份。
func TestPlanServerDialCandidatesDeduplicatesOtherRegisteredAddresses(t *testing.T) {
	target := []*models.NetworkMembership{
		membershipAt("device-target", "network-other-physical", "其他物理局域网", models.NetworkPhysical, "192.0.2.20", 1),
	}
	srv := entryAt("srv-a", "192.0.2.20", 2202)

	got, err := PlanServerDialCandidates(ServerDialPlanInput{
		Server: srv,
		HostKeys: &fakeHostKeyStore{pins: map[string]*store.Pin{
			srv.ID: {Blob: []byte("anchor"), Format: store.PinFormatBlob},
		}},
		Topology: DialTopology{TargetMemberships: target},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Plan.Candidates) != 1 || got.Plan.Candidates[0].Source != DialAddressFallback {
		t.Fatalf("candidates = %+v, want one deduplicated fallback address", got.Plan.Candidates)
	}
}

type staticDialSuccessSource struct {
	records []DialSuccessRecord
	present bool
}

func (s staticDialSuccessSource) ServerDialSuccess(*models.Server) ([]DialSuccessRecord, bool, error) {
	return s.records, s.present, nil
}

func (s staticDialSuccessSource) RecordServerDialSuccess(*models.Server, DialSuccessRecord) error {
	return nil
}

func (s staticDialSuccessSource) DeleteServerDialSuccess(*models.Server, string) error {
	return nil
}

// TestPlanServerDialCandidatesSuccessCacheMovesRegisteredAddress: 最近成功的
// 目标设备登记的其他网络地址下次先于服务器条目的主地址；共同网络
// 地址仍排在它前面，没有成功记录的其他网络地址仍排在后面。
func TestPlanServerDialCandidatesSuccessCacheMovesRegisteredAddress(t *testing.T) {
	target := []*models.NetworkMembership{
		membershipAt("device-target", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.10", 1),
		membershipAt("device-target", "network-virtual", "虚拟局域网", models.NetworkVirtual, "100.64.10.5", 2),
		membershipAt("device-target", "network-other-virtual", "其他虚拟局域网", models.NetworkVirtual, "100.64.20.5", 3),
	}
	dialer := []*models.NetworkMembership{
		membershipAt("device-dialer", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.2", 4),
	}
	srv := entryAt("srv-a", "198.51.100.10", 2202)

	got, err := PlanServerDialCandidates(ServerDialPlanInput{
		Server: srv,
		HostKeys: &fakeHostKeyStore{pins: map[string]*store.Pin{
			srv.ID: {Blob: []byte("anchor"), Format: store.PinFormatBlob},
		}},
		Topology: DialTopology{
			TargetMemberships: target, DialerMemberships: dialer, DialerKnown: true,
		},
		SuccessCache: staticDialSuccessSource{
			records: []DialSuccessRecord{{
				Address: "100.64.10.5", SucceededAt: time.Now(), Duration: 20 * time.Millisecond,
			}},
			present: true,
		},
		Now: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"192.0.2.10", "100.64.10.5", "198.51.100.10", "100.64.20.5",
	}
	addresses := make([]string, 0, len(got.Plan.Candidates))
	sources := make([]DialAddressSource, 0, len(got.Plan.Candidates))
	for _, candidate := range got.Plan.Candidates {
		addresses = append(addresses, candidate.Address)
		sources = append(sources, candidate.Source)
	}
	if strings.Join(addresses, ",") != strings.Join(want, ",") {
		t.Fatalf("addresses = %v, want %v", addresses, want)
	}
	if sources[1] != DialAddressRegistered {
		t.Fatalf("cached address source = %s, want %s", sources[1], DialAddressRegistered)
	}
}

// TestPlanServerDialCandidatesMeasuredOrderSurvivesSuccessCacheAndDial: 成功
// 地址缓存先把最近连上的地址提前，最后仍按实测结果重排：局域网测得 64
// 毫秒、虚拟局域网 1 毫秒时，即使局域网地址刚连接成功，虚拟局域网仍在
// 前；真实连接写入后测速耗时保留，重新规划顺序不变。
func TestPlanServerDialCandidatesMeasuredOrderSurvivesSuccessCacheAndDial(t *testing.T) {
	target := []*models.NetworkMembership{
		membershipAt("device-target", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.10", 1),
		membershipAt("device-target", "network-virtual", "虚拟局域网", models.NetworkVirtual, "100.64.10.5", 2),
	}
	dialer := []*models.NetworkMembership{
		membershipAt("device-dialer", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.2", 3),
		membershipAt("device-dialer", "network-virtual", "虚拟局域网", models.NetworkVirtual, "100.64.10.2", 4),
	}
	srv := entryAt("srv-a", "198.51.100.10", 2202)
	now := time.Now().Add(-time.Minute)
	input := ServerDialPlanInput{
		Server: srv,
		HostKeys: &fakeHostKeyStore{pins: map[string]*store.Pin{
			srv.ID: {Blob: []byte("anchor"), Format: store.PinFormatBlob},
		}},
		Topology: DialTopology{
			TargetMemberships: target, DialerMemberships: dialer, DialerKnown: true,
		},
		SuccessCache: staticDialSuccessSource{
			records: []DialSuccessRecord{{
				Address: "192.0.2.10", SucceededAt: now, Duration: 2 * time.Millisecond,
			}},
			present: true,
		},
		Now: now,
	}
	probeTiming := []DialObservation{
		{
			Network: "家A局域网", Address: "192.0.2.10", OK: true,
			Duration: 64 * time.Millisecond, ObservedAt: now.Add(-time.Minute), Source: DialObservationSourceProbe,
			LastProbeDuration: 64 * time.Millisecond, LastProbeObservedAt: now.Add(-time.Minute),
		},
		{
			Network: "虚拟局域网", Address: "100.64.10.5", OK: true,
			Duration: time.Millisecond, ObservedAt: now.Add(-time.Minute), Source: DialObservationSourceProbe,
			LastProbeDuration: time.Millisecond, LastProbeObservedAt: now.Add(-time.Minute),
		},
	}
	input.Observations = probeTiming
	got, err := PlanServerDialCandidates(input)
	if err != nil {
		t.Fatal(err)
	}
	if candidateIndex(got.Plan.Candidates, "100.64.10.5") >=
		candidateIndex(got.Plan.Candidates, "192.0.2.10") {
		t.Fatalf("实测更快的虚拟局域网应排在 64 毫秒的局域网前面：%+v", got.Plan.Candidates)
	}

	// 真实连接写入后，测速耗时保留；重新规划顺序不变。
	resultsFile := proberesults.NewFileProbeResults(filepath.Join(t.TempDir(), "probe-results.json"))
	for _, observation := range probeTiming {
		probe := proberesults.Observation{
			OriginDeviceID: "device-dialer", TargetDeviceID: "device-target",
			Network: observation.Network, Address: observation.Address, Port: srv.Port,
			OK: true, Duration: observation.Duration, ObservedAt: observation.ObservedAt,
			Source: proberesults.SourceProbe,
		}
		if err := resultsFile.Record(probe); err != nil {
			t.Fatal(err)
		}
	}
	if err := resultsFile.Record(proberesults.Observation{
		OriginDeviceID: "device-dialer", TargetDeviceID: "device-target",
		Network: "家A局域网", Address: "192.0.2.10", Port: srv.Port,
		OK: true, Duration: 2 * time.Millisecond, ObservedAt: now, Source: proberesults.SourceDial,
	}); err != nil {
		t.Fatal(err)
	}
	afterDial, err := resultsFile.ListReadOnly("device-dialer", "device-target")
	if err != nil {
		t.Fatal(err)
	}
	observations := make([]DialObservation, 0, len(afterDial))
	for _, observation := range afterDial {
		observations = append(observations, DialObservation{
			Network: observation.Network, Address: observation.Address, OK: observation.OK,
			Duration: observation.Duration, ObservedAt: observation.ObservedAt, Source: observation.Source,
			LastProbeDuration:   observation.LastProbeDuration,
			LastProbeObservedAt: observation.LastProbeObservedAt,
		})
	}
	input.Observations = observations
	again, err := PlanServerDialCandidates(input)
	if err != nil {
		t.Fatal(err)
	}
	if candidateIndex(again.Plan.Candidates, "100.64.10.5") >=
		candidateIndex(again.Plan.Candidates, "192.0.2.10") {
		t.Fatalf("真实连接写入后顺序不应变化：%+v", again.Plan.Candidates)
	}
}

// TestPlanServerDialCandidatesMeasuredOrderIncludesLoginAddress: 登录地址候
// 选也按实测结果重排；没有观察时它仍在直连候选之后，明显更快时排到前面。
func TestPlanServerDialCandidatesMeasuredOrderIncludesLoginAddress(t *testing.T) {
	target := []*models.NetworkMembership{
		membershipAt("device-target", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.10", 1),
	}
	dialer := []*models.NetworkMembership{
		membershipAt("device-dialer", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.2", 2),
	}
	srv := entryAt("srv-a", "198.51.100.10", 2202)
	now := time.Now()
	input := ServerDialPlanInput{
		Server: srv,
		HostKeys: &fakeHostKeyStore{pins: map[string]*store.Pin{
			srv.ID: {Blob: []byte("anchor"), Format: store.PinFormatBlob},
		}},
		Topology: DialTopology{
			TargetMemberships: target, DialerMemberships: dialer, DialerKnown: true,
		},
		Now: now,
	}
	base, err := PlanServerDialCandidates(input)
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateIndex(base.Plan.Candidates, "198.51.100.10"); got != len(base.Plan.Candidates)-1 {
		t.Fatalf("没有观察时登录地址应排在直连候选之后：%+v", base.Plan.Candidates)
	}
	input.Observations = []DialObservation{
		{
			Network: "家A局域网", Address: "192.0.2.10", OK: true,
			Duration: 24 * time.Millisecond, ObservedAt: now.Add(-time.Minute), Source: DialObservationSourceProbe,
			LastProbeDuration: 24 * time.Millisecond, LastProbeObservedAt: now.Add(-time.Minute),
		},
		{
			Network: models.LoginAddressObservationNetwork, Address: "198.51.100.10", OK: true,
			Duration: time.Millisecond, ObservedAt: now.Add(-time.Minute), Source: DialObservationSourceProbe,
			LastProbeDuration: time.Millisecond, LastProbeObservedAt: now.Add(-time.Minute),
		},
	}
	ordered, err := PlanServerDialCandidates(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(ordered.Plan.Candidates) == 0 || ordered.Plan.Candidates[0].Address != "198.51.100.10" ||
		ordered.Plan.Candidates[0].Source != DialAddressFallback {
		t.Fatalf("实测更快的登录地址应排第一：%+v", ordered.Plan.Candidates)
	}
}

// TestPlanServerDialCandidatesWithoutPinIgnoresLoginAddressMeasurements:
// 条目没有主机密钥锚时仍只保留首次锚定规则允许的候选；登录地址测速结果
// 再快也不会被放进候选。
func TestPlanServerDialCandidatesWithoutPinIgnoresLoginAddressMeasurements(t *testing.T) {
	target := []*models.NetworkMembership{
		membershipAt("device-target", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.10", 1),
		membershipAt("device-target", "network-virtual", "虚拟局域网", models.NetworkVirtual, "100.64.10.5", 2),
	}
	dialer := []*models.NetworkMembership{
		membershipAt("device-dialer", "network-home", "家A局域网", models.NetworkPhysical, "192.0.2.2", 3),
		membershipAt("device-dialer", "network-virtual", "虚拟局域网", models.NetworkVirtual, "100.64.10.2", 4),
	}
	srv := entryAt("srv-a", "198.51.100.10", 2202)
	now := time.Now()
	got, err := PlanServerDialCandidates(ServerDialPlanInput{
		Server: srv, HostKeys: &fakeHostKeyStore{},
		Topology: DialTopology{
			TargetMemberships: target, DialerMemberships: dialer, DialerKnown: true,
		},
		Observations: []DialObservation{
			{
				Network: models.LoginAddressObservationNetwork, Address: "198.51.100.10", OK: true,
				Duration: time.Millisecond, ObservedAt: now.Add(-time.Minute), Source: DialObservationSourceProbe,
				LastProbeDuration: time.Millisecond, LastProbeObservedAt: now.Add(-time.Minute),
			},
			{
				Network: "虚拟局域网", Address: "100.64.10.5", OK: true,
				Duration: 100 * time.Millisecond, ObservedAt: now.Add(-time.Minute), Source: DialObservationSourceProbe,
				LastProbeDuration: 100 * time.Millisecond, LastProbeObservedAt: now.Add(-time.Minute),
			},
		},
		Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Plan.Candidates) != 1 || got.Plan.Candidates[0].Source != DialAddressVirtual ||
		got.Plan.Candidates[0].Address != "100.64.10.5" {
		t.Fatalf("没有主机密钥锚时只能保留虚拟局域网候选：%+v", got.Plan.Candidates)
	}
}

func candidateIndex(candidates []DialAddress, address string) int {
	for index, candidate := range candidates {
		if candidate.Address == address {
			return index
		}
	}
	return -1
}
