package sharereach

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
)

func testServer(id, name string) *models.Server {
	return &models.Server{ID: id, Name: name, ShellType: models.ShellPOSIX}
}

func membership(device, network, address string, networkType models.NetworkType, order int64) *models.NetworkMembership {
	return &models.NetworkMembership{
		DeviceID: device, NetworkID: network, NetworkName: network,
		NetworkType: networkType, Address: address, RegistrationOrder: order,
	}
}

// TestCheckEachOutcome verifies the three server outcomes:
// reachable, unreachable and unchecked (login failure and missing tool).
func TestCheckEachOutcome(t *testing.T) {
	target := ServerTarget{
		Server:    testServer("srv", "web-1"),
		Addresses: []AddressCandidate{{Address: "192.0.2.30", NetworkName: "家A局域网", Route: RouteSameLAN}},
	}
	cases := []struct {
		name     string
		stdout   string
		execErr  error
		outcome  Outcome
		conclues string
	}{
		{
			name:     "登录不上",
			execErr:  errors.New("dial failed"),
			outcome:  OutcomeUnchecked,
			conclues: "没法检查",
		},
		{
			name:     "缺少检查工具",
			stdout:   "SSHMGR-PROBE 0 fail 1 missing-tool\nSSHMGR-PROBE 1 fail 1 missing-tool\nSSHMGR-PROBE 2 fail 1 missing-tool\n",
			outcome:  OutcomeUnchecked,
			conclues: "没有检查工具",
		},
		{
			name:     "连不上",
			stdout:   "SSHMGR-PROBE 0 fail 1 no-route\nSSHMGR-PROBE 1 fail 1 no-route\nSSHMGR-PROBE 2 fail 1 no-route\n",
			outcome:  OutcomeUnreachable,
			conclues: "连不上",
		},
		{
			name:     "没有返回结果",
			stdout:   "",
			outcome:  OutcomeUnchecked,
			conclues: "服务器没有返回检查结果",
		},
		{
			name:     "能连",
			stdout:   "SSHMGR-PROBE 0 ok 1\nSSHMGR-PROBE 1 ok 2\nSSHMGR-PROBE 2 ok 1\n",
			outcome:  OutcomeReachable,
			conclues: "能直接连 · 局域网",
		},
		{
			name:     "能连但不到 1 毫秒",
			stdout:   "SSHMGR-PROBE 0 ok 0\nSSHMGR-PROBE 1 ok 0\nSSHMGR-PROBE 2 ok 0\n",
			outcome:  OutcomeReachable,
			conclues: "能直接连 · 局域网 · 不到 1 毫秒",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			called := false
			service := &Service{
				Execute: func(_ context.Context, server *models.Server, command string) (string, error) {
					called = true
					if !strings.Contains(server.Name, "web-1") {
						t.Fatalf("executor got wrong server: %+v", server)
					}
					if !strings.Contains(command, "192.0.2.30") || strings.Contains(command, "password") {
						t.Fatalf("probe command must contain address but no secrets: %s", command)
					}
					return testCase.stdout, testCase.execErr
				},
			}
			results := service.Check(context.Background(), []ServerTarget{target})
			if len(results) != 1 {
				t.Fatalf("want one result, got %+v", results)
			}
			result := results[0]
			if !called {
				t.Fatal("executor was not called")
			}
			if result.Outcome != testCase.outcome {
				t.Fatalf("outcome = %s, want %s (conclusion %q)", result.Outcome, testCase.outcome, result.Conclusion)
			}
			if !strings.Contains(result.Conclusion, testCase.conclues) {
				t.Fatalf("conclusion %q must mention %q", result.Conclusion, testCase.conclues)
			}
		})
	}
}

// TestCheckPreservesFailedDurationAndBudget: failure timing is shown when the
// server reports it, while many addresses keep the in-command budget inside
// one server's total timeout.
func TestCheckPreservesFailedDurationAndBudget(t *testing.T) {
	target := ServerTarget{
		Server: testServer("srv", "web-1"),
		Addresses: []AddressCandidate{
			{Address: "192.0.2.30", Route: RouteSameLAN},
			{Address: "192.0.2.31", Route: RouteSameLAN},
		},
	}
	service := &Service{
		Execute: func(context.Context, *models.Server, string) (string, error) {
			return "SSHMGR-PROBE 0 fail 1500 timeout\n" +
				"SSHMGR-PROBE 1 fail 1500 timeout\n" +
				"SSHMGR-PROBE 2 fail 1500 timeout\n" +
				"SSHMGR-PROBE 3 fail 1500 timeout\n" +
				"SSHMGR-PROBE 4 fail 1500 timeout\n" +
				"SSHMGR-PROBE 5 fail 1500 timeout\n", nil
		},
	}
	result := service.Check(context.Background(), []ServerTarget{target})[0]
	if result.Outcome != OutcomeUnreachable {
		t.Fatalf("outcome = %s, want unreachable", result.Outcome)
	}
	for _, line := range result.Lines {
		if line.Duration != 1500*time.Millisecond {
			t.Fatalf("failed line duration = %s, want 1500ms: %+v", line.Duration, line)
		}
	}
	if got := perAttemptTimeout(DefaultServerTimeout, 5, DefaultAttempts); got > time.Second {
		t.Fatalf("five addresses exceed the server budget: %s", got)
	}
}

// TestCheckMedianDurationAndRecommendation ensures three attempts are
// aggregated to the median duration and the recommended line follows the
// unified ordering rule: a close race keeps the physical LAN first.
func TestCheckMedianDurationAndRecommendation(t *testing.T) {
	// 地址 0（局域网）三次：1、2、100 毫秒，中位数 2；地址 1（虚拟局域
	// 网）三次全部 1 毫秒。差距在「最快 2 倍且多 10 毫秒」以内，两线都
	// 在第 0 档，局域网保持第一并成为推荐线路。
	target := ServerTarget{
		Server: testServer("srv", "web-1"),
		Addresses: []AddressCandidate{
			{Address: "192.0.2.30", NetworkName: "家A局域网", Route: RouteSameLAN},
			{Address: "100.64.0.30", NetworkName: "虚拟网", Route: RouteVirtualLAN},
		},
	}
	var stdout strings.Builder
	stdout.WriteString("SSHMGR-PROBE 0 ok 1\nSSHMGR-PROBE 1 ok 2\nSSHMGR-PROBE 2 ok 100\n")
	stdout.WriteString("SSHMGR-PROBE 3 ok 1\nSSHMGR-PROBE 4 ok 1\nSSHMGR-PROBE 5 ok 1\n")
	service := &Service{
		Execute: func(context.Context, *models.Server, string) (string, error) {
			return stdout.String(), nil
		},
	}
	results := service.Check(context.Background(), []ServerTarget{target})
	result := results[0]
	if result.Outcome != OutcomeReachable {
		t.Fatalf("outcome = %s, conclusion %q", result.Outcome, result.Conclusion)
	}
	if len(result.Lines) != 2 {
		t.Fatalf("lines = %+v", result.Lines)
	}
	first := result.Lines[0]
	if !first.Recommended || first.Candidate.Address != "192.0.2.30" {
		t.Fatalf("recommended line = %+v", first)
	}
	second := result.Lines[1]
	if second.Recommended || second.Candidate.Address != "100.64.0.30" {
		t.Fatalf("second line = %+v", second)
	}
	if first.Duration != 2*time.Millisecond {
		t.Fatalf("median duration = %s, want 2ms", first.Duration)
	}
	if strings.Contains(result.Conclusion, "会比较慢") {
		t.Fatalf("fast close race must not mention slowness: %q", result.Conclusion)
	}
}

// TestCheckFallsBackToVirtualWhenLanFails: the physical LAN line fails and
// the much slower virtual LAN still connects; it becomes the recommended
// line and the conclusion says it will be slow.
func TestCheckFallsBackToVirtualWhenLanFails(t *testing.T) {
	target := ServerTarget{
		Server: testServer("srv", "web-1"),
		Addresses: []AddressCandidate{
			{Address: "192.0.2.30", NetworkName: "家A局域网", Route: RouteSameLAN},
			{Address: "100.64.0.30", NetworkName: "虚拟网", Route: RouteVirtualLAN},
		},
	}
	var stdout strings.Builder
	stdout.WriteString("SSHMGR-PROBE 0 fail 1 timeout\nSSHMGR-PROBE 1 fail 1 timeout\nSSHMGR-PROBE 2 fail 1 timeout\n")
	stdout.WriteString("SSHMGR-PROBE 3 ok 64\nSSHMGR-PROBE 4 ok 64\nSSHMGR-PROBE 5 ok 64\n")
	service := &Service{
		Execute: func(context.Context, *models.Server, string) (string, error) {
			return stdout.String(), nil
		},
	}
	result := service.Check(context.Background(), []ServerTarget{target})[0]
	if result.Outcome != OutcomeReachable {
		t.Fatalf("outcome = %s, conclusion %q", result.Outcome, result.Conclusion)
	}
	if len(result.Lines) != 2 || !result.Lines[0].Recommended ||
		result.Lines[0].Candidate.Address != "100.64.0.30" {
		t.Fatalf("lines = %+v", result.Lines)
	}
	if result.Lines[1].Reachable {
		t.Fatalf("failed line must stay unreachable: %+v", result.Lines[1])
	}
	if !strings.Contains(result.Conclusion, "会比较慢") {
		t.Fatalf("virtual lan over 20ms must mention slowness: %q", result.Conclusion)
	}
}

// TestCheckVirtualLanFastConclusion: virtual LAN under 20 ms must not be
// called slow.
func TestCheckVirtualLanFastConclusion(t *testing.T) {
	target := ServerTarget{
		Server:    testServer("srv", "web-1"),
		Addresses: []AddressCandidate{{Address: "100.64.0.30", NetworkName: "虚拟网", Route: RouteVirtualLAN}},
	}
	service := &Service{
		Execute: func(context.Context, *models.Server, string) (string, error) {
			return "SSHMGR-PROBE 0 ok 5\nSSHMGR-PROBE 1 ok 5\nSSHMGR-PROBE 2 ok 5\n", nil
		},
	}
	result := service.Check(context.Background(), []ServerTarget{target})[0]
	if result.Outcome != OutcomeReachable {
		t.Fatalf("outcome = %s, conclusion %q", result.Outcome, result.Conclusion)
	}
	if strings.Contains(result.Conclusion, "会比较慢") {
		t.Fatalf("fast virtual lan must not be called slow: %q", result.Conclusion)
	}
	if !strings.Contains(result.Conclusion, "虚拟局域网") {
		t.Fatalf("conclusion must mention virtual lan: %q", result.Conclusion)
	}
}

// TestCheckConcurrencyLimits: 5 servers run concurrently, the 6th waits.
func TestCheckConcurrencyLimits(t *testing.T) {
	targets := make([]ServerTarget, 7)
	for index := range targets {
		targets[index] = ServerTarget{
			Server:    testServer(fmt.Sprintf("srv-%d", index), fmt.Sprintf("web-%d", index)),
			Addresses: []AddressCandidate{FormAddressCandidate("192.0.2.30")},
		}
	}
	running := 0
	peak := 0
	var mu sync.Mutex
	started := make(chan struct{}, len(targets))
	release := make(chan struct{})
	service := &Service{
		Execute: func(context.Context, *models.Server, string) (string, error) {
			mu.Lock()
			running++
			if running > peak {
				peak = running
			}
			mu.Unlock()
			started <- struct{}{}
			<-release
			mu.Lock()
			running--
			mu.Unlock()
			return "SSHMGR-PROBE 0 ok 1\nSSHMGR-PROBE 1 ok 1\nSSHMGR-PROBE 2 ok 1\n", nil
		},
	}
	done := make(chan []ServerResult, 1)
	go func() { done <- service.Check(context.Background(), targets) }()
	for index := 0; index < 5; index++ {
		<-started
	}
	select {
	case <-started:
		t.Fatal("sixth server started before a slot was freed")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	results := <-done
	if len(results) != len(targets) {
		t.Fatalf("results = %d", len(results))
	}
	if peak != 5 {
		t.Fatalf("peak concurrency = %d, want 5", peak)
	}
}

// TestCheckPerServerTimeout: one server taking too long is cut off at the
// per-server limit and reported as unchecked.
func TestCheckPerServerTimeout(t *testing.T) {
	target := ServerTarget{
		Server:    testServer("srv", "web-1"),
		Addresses: []AddressCandidate{FormAddressCandidate("192.0.2.30")},
	}
	service := &Service{
		ServerTimeout: 50 * time.Millisecond,
		Execute: func(ctx context.Context, _ *models.Server, _ string) (string, error) {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(5 * time.Second):
				return "", nil
			}
		},
	}
	start := time.Now()
	result := service.Check(context.Background(), []ServerTarget{target})[0]
	if result.Outcome != OutcomeUnchecked {
		t.Fatalf("outcome = %s, want unchecked", result.Outcome)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("check took %s, per-server timeout not enforced", elapsed)
	}
}

// TestCandidatesForServerClassifiesRoutes covers route classification from
// registration data.
func TestCandidatesForServerClassifiesRoutes(t *testing.T) {
	provider := []*models.NetworkMembership{
		membership("nas", "net-home", "192.0.2.30", models.NetworkPhysical, 2),
		membership("nas", "net-company", "192.0.2.31", models.NetworkPhysical, 1),
		membership("nas", "net-virtual", "100.64.0.30", models.NetworkVirtual, 3),
	}
	server := []*models.NetworkMembership{
		membership("web", "net-home", "192.0.2.2", models.NetworkPhysical, 1),
		membership("web", "net-virtual", "100.64.0.2", models.NetworkVirtual, 2),
	}
	links := []*models.NetworkLink{{FromNetworkID: "net-virtual", ToNetworkID: "net-company"}}

	got := CandidatesForServer(provider, server, links)
	byAddress := make(map[string]RouteType, len(got))
	for _, candidate := range got {
		byAddress[candidate.Address] = candidate.Route
	}
	if byAddress["192.0.2.30"] != RouteSameLAN {
		t.Fatalf("same physical network address route = %s", byAddress["192.0.2.30"])
	}
	if byAddress["192.0.2.31"] != RouteLinkedLAN {
		t.Fatalf("linked network address route = %s", byAddress["192.0.2.31"])
	}
	if byAddress["100.64.0.30"] != RouteVirtualLAN {
		t.Fatalf("virtual network address route = %s", byAddress["100.64.0.30"])
	}

	// 没有共同网络与互通登记时，全部地址标为还没登记互通。
	isolated := []*models.NetworkMembership{
		membership("web", "net-other", "10.0.0.2", models.NetworkPhysical, 1),
	}
	got = CandidatesForServer(provider, isolated, links)
	for _, candidate := range got {
		if candidate.Route != RouteNone {
			t.Fatalf("isolated server candidate route = %s", candidate.Route)
		}
	}
}

// TestCandidatesForServerDedupesAddressWithBestRoute: the same address
// registered in two networks keeps the higher-priority route.
func TestCandidatesForServerDedupesAddressWithBestRoute(t *testing.T) {
	provider := []*models.NetworkMembership{
		membership("nas", "net-company", "192.0.2.30", models.NetworkPhysical, 1),
		membership("nas", "net-home", "192.0.2.30", models.NetworkPhysical, 2),
	}
	server := []*models.NetworkMembership{
		membership("web", "net-home", "192.0.2.2", models.NetworkPhysical, 1),
	}
	got := CandidatesForServer(provider, server, nil)
	if len(got) != 1 || got[0].Route != RouteSameLAN || got[0].NetworkName != "net-home" {
		t.Fatalf("deduped candidates = %+v", got)
	}
}
