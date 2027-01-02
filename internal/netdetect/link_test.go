package netdetect

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

// seedLinkFixture 建互通检查用的登记：三个网络、两台可登录机器与一台提
// 供共享存储的设备。
func seedLinkFixture(t *testing.T) (*store.Store, RegistrationView) {
	t.Helper()
	st := newNetDetectTestStore(t)
	for _, name := range []string{"研发部", "东区机房"} {
		if _, err := st.AddSite(name, ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, network := range []struct {
		name string
		kind models.NetworkType
		site string
		cidr string
	}{
		{"NetBird", models.NetworkVirtual, "", "100.64.0.0/10"},
		{"研发部", models.NetworkPhysical, "研发部", "192.168.60.0/24"},
		{"东区机房", models.NetworkPhysical, "东区机房", "172.26.200.0/24"},
	} {
		if _, err := st.AddNetwork(models.Network{
			Name: network.name, Type: network.kind, SiteName: network.site, NetworkRange: network.cidr,
		}); err != nil {
			t.Fatal(err)
		}
	}
	addDetectServer(t, st, "desk-mac", "desk-mac-a", models.ShellPOSIX)
	addDetectServer(t, st, "minipc", "minipc-a", models.ShellPOSIX)
	addDetectServer(t, st, "vm-host", "vm-host-a", models.ShellPOSIX)
	nas, err := st.AddDevice("nas", "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, membership := range [][3]string{
		{"desk-mac", "研发部", "192.168.60.137"},
		{"minipc", "研发部", "192.168.60.206"},
		{"desk-mac", "NetBird", "100.90.176.28"},
		{"vm-host", "东区机房", "172.26.200.47"},
		{"vm-host", "NetBird", "100.90.199.10"},
		{"nas", "东区机房", "172.26.200.50"},
	} {
		if _, err := st.AddNetworkMembership(membership[0], membership[1], membership[2]); err != nil {
			t.Fatal(err)
		}
	}
	view := loadTestView(t, st)
	view.SharedStorageProviderDeviceIDs = []string{nas.ID}
	return st, view
}

// linkResults 给互通检查准备识别结果；机器不标记为本机。
func linkResults(view RegistrationView) []DetectResult {
	results := make([]DetectResult, 0, 3)
	for _, device := range view.Devices {
		if device.Name != "desk-mac" && device.Name != "minipc" && device.Name != "vm-host" {
			continue
		}
		address := "192.168.60.137"
		if device.Name == "minipc" {
			address = "192.168.60.206"
		}
		if device.Name == "vm-host" {
			address = "172.26.200.47"
		}
		results = append(results, DetectResult{
			DeviceID: device.ID, DeviceName: device.Name, Status: DetectIdentified,
			Addresses: []DetectedAddress{{Address: address, PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
		})
	}
	return results
}

func TestPlanLinkChecks(t *testing.T) {
	_, view := seedLinkFixture(t)
	results := linkResults(view)
	plans := PlanLinkChecks(view, results)
	type pair struct{ from, to string }
	got := make(map[pair]LinkCheckPlan)
	for _, plan := range plans {
		got[pair{plan.FromNetworkName, plan.ToNetworkName}] = plan
	}
	// 虚拟局域网不能作为互通目标，也不能作为互通起点；已登记的虚拟起点
	// 互通也不主动测。
	for from := range got {
		if from.from == "NetBird" {
			t.Errorf("虚拟局域网不应作为互通起点：%+v", got[pair{from.from, from.to}])
		}
		if from.to == "NetBird" {
			t.Errorf("虚拟局域网不应作为互通目标：%+v", got[pair{from.from, from.to}])
		}
	}
	// 提供共享存储的设备用 445 端口；服务器条目端口照常使用。
	plan := got[pair{"研发部", "东区机房"}]
	if len(plan.Starts) != 2 {
		t.Errorf("起点局域网有两台以上可登录机器时应测 2 台：%+v", plan.Starts)
	}
	ports := make([]string, 0, len(plan.Targets))
	for _, target := range plan.Targets {
		ports = append(ports, fmt.Sprintf("%s:%d", target.Address, target.Port))
	}
	if len(ports) != 2 || !containsString(ports, "172.26.200.47:22") || !containsString(ports, "172.26.200.50:445") {
		t.Errorf("研发部 → 东区机房 的目标 = %v", ports)
	}
	for name, plan := range got {
		if len(plan.Starts) == 0 && plan.SkipReason == "" {
			t.Errorf("计划 %v 没有起点也没有跳过原因", name)
		}
	}
}

func TestPlanLinkChecksSkipsOverlappingRanges(t *testing.T) {
	_, view := seedLinkFixture(t)
	view.Networks = append(view.Networks, &models.Network{
		ID: "big-net", Name: "大网", Type: models.NetworkPhysical, NetworkRange: "192.168.0.0/16",
	})
	results := linkResults(view)
	plans := PlanLinkChecks(view, results)
	found := false
	for _, plan := range plans {
		if plan.FromNetworkName == "大网" && plan.ToNetworkName == "研发部" {
			found = true
			if plan.SkipReason == "" || !strings.Contains(plan.SkipReason, "无法区分") {
				t.Errorf("网段重叠应写明无法区分：%q", plan.SkipReason)
			}
			if len(plan.Starts) != 0 || len(plan.Targets) != 0 {
				t.Errorf("网段重叠的计划不应包含机器：%+v", plan)
			}
		}
	}
	if !found {
		t.Fatal("没有找到大网 → 研发部 的计划")
	}
}

func TestPlanLinkChecksReportsUnreachableStarts(t *testing.T) {
	_, view := seedLinkFixture(t)
	results := linkResults(view)
	// desk-mac 与 vm-host 这次整理都登录不上：不再当互通起点，也不写
	// 成「不通」。
	for index := range results {
		results[index].Status = DetectUnreachable
		results[index].Reason = "全部服务器条目都连不上：超时"
	}
	plans := PlanLinkChecks(view, results)
	found := false
	for _, plan := range plans {
		if plan.FromNetworkName != "研发部" || plan.ToNetworkName != "东区机房" {
			continue
		}
		found = true
		if len(plan.Starts) != 0 {
			t.Fatalf("登录不上的机器不应再当起点：%+v", plan.Starts)
		}
		if plan.SkipReason != "没有能登录的机器，没检查" {
			t.Fatalf("起点全部登录不上时的提示 = %q", plan.SkipReason)
		}
		if plan.SkipSilent {
			t.Fatalf("这条提示不应静默：%+v", plan)
		}
	}
	if !found {
		t.Fatal("没有找到 研发部 → 东区机房 的计划")
	}
	// 只有一台起点登录不上时，另一台照常使用。
	results[0].Status = DetectIdentified
	plans = PlanLinkChecks(view, results)
	for _, plan := range plans {
		if plan.FromNetworkName != "研发部" || plan.ToNetworkName != "东区机房" {
			continue
		}
		if len(plan.Starts) != 1 {
			t.Fatalf("部分起点登录不上时应保留能登录的起点：%+v", plan.Starts)
		}
	}
}

// 登记在起点局域网、网卡却不在这个网段的机器，多半是经端口映射登录的，
// 不能代表这个局域网去检查互通。
func TestPlanLinkChecksSkipsStartsOutsideRegisteredLAN(t *testing.T) {
	_, view := seedLinkFixture(t)
	results := linkResults(view)
	for index := range results {
		results[index].Addresses = []DetectedAddress{{Address: "10.99.99.9", Kind: AddressPhysical}}
	}
	checked := 0
	for _, plan := range PlanLinkChecks(view, results) {
		if plan.SkipReason != "" && !plan.SkipSilent {
			continue
		}
		checked++
		for _, start := range plan.Starts {
			if !start.Local {
				t.Fatalf("网卡不在起点局域网的机器不应当起点：%+v", plan)
			}
		}
	}
	if checked == 0 {
		t.Fatal("没有检查到任何互通计划")
	}
}

func TestRunLinkChecksSuggestsBothDirectionsSeparately(t *testing.T) {
	_, view := seedLinkFixture(t)
	results := linkResults(view)
	plans := PlanLinkChecks(view, results)
	options := LinkRunOptions{
		RemoteProbe: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			if server.Name == "desk-mac-a" {
				return "SSHMGR-PROBE 0 ok 2\n", nil
			}
			return "SSHMGR-PROBE 0 ok 1\n", nil
		},
	}
	suggestions, _, err := RunLinkChecks(t.Context(), plans, view, options)
	if err != nil {
		t.Fatalf("RunLinkChecks 出错：%v", err)
	}
	var aiToSea, seaToAI *models.NetworkSuggestion
	for index := range suggestions {
		if suggestions[index].Kind != models.SuggestionAddLink {
			continue
		}
		if suggestions[index].FromNetworkName == "研发部" && suggestions[index].ToNetworkName == "东区机房" {
			aiToSea = &suggestions[index]
		}
		if suggestions[index].FromNetworkName == "东区机房" && suggestions[index].ToNetworkName == "研发部" {
			seaToAI = &suggestions[index]
		}
	}
	if aiToSea == nil || seaToAI == nil {
		t.Fatalf("两个方向都测通时各自应是一条建议：%+v", suggestions)
	}
	if aiToSea.Title != "登记「研发部」的机器能直接连到「东区机房」" {
		t.Fatalf("互通建议标题 = %q", aiToSea.Title)
	}
	if seaToAI.Title != "登记「东区机房」的机器能直接连到「研发部」" {
		t.Fatalf("反向互通建议标题 = %q", seaToAI.Title)
	}
	if !strings.Contains(aiToSea.Reason, "实测从「") || !strings.Contains(aiToSea.Reason, "2.0 毫秒") ||
		!strings.Contains(seaToAI.Reason, "实测从「") || !strings.Contains(seaToAI.Reason, "1.0 毫秒") {
		t.Fatalf("互通建议理由应写明各自实测耗时：%q / %q", aiToSea.Reason, seaToAI.Reason)
	}
}

func TestRunLinkChecksReportsAllStartsLoginFailedAsUnchecked(t *testing.T) {
	_, view := seedLinkFixture(t)
	from := networkIDFor(t, view, "研发部")
	to := networkIDFor(t, view, "东区机房")
	view.Links = []LinkPair{{FromNetworkID: from, ToNetworkID: to}}
	results := linkResults(view)
	plans := PlanLinkChecks(view, results)
	options := LinkRunOptions{
		RemoteProbe: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			return "", fmt.Errorf("连接失败：超时")
		},
	}
	suggestions, notes, err := RunLinkChecks(t.Context(), plans, view, options)
	if err != nil {
		t.Fatalf("RunLinkChecks 出错：%v", err)
	}
	if len(suggestions) != 0 {
		t.Fatalf("起点登录不上时不应给出互通建议：%+v", suggestions)
	}
	found := false
	for _, note := range notes {
		if note.FromNetworkName != "研发部" || note.ToNetworkName != "东区机房" {
			continue
		}
		if note.Message == "没有能登录的机器，没检查" {
			found = true
		}
		if strings.Contains(note.Message, "互通已登记，但这次没有测通") {
			t.Fatalf("起点登录不上不应写成不通：%q", note.Message)
		}
	}
	if !found {
		t.Fatalf("缺少「没有能登录的机器，没检查」提示：%+v", notes)
	}
}

func TestRunLinkChecksSuggestsLinkFromMeasuredProbe(t *testing.T) {
	_, view := seedLinkFixture(t)
	results := linkResults(view)
	plans := PlanLinkChecks(view, results)
	probeCalls := make([]string, 0, 2)
	var probeMutex sync.Mutex
	probeCountByServer := make(map[string]int)
	options := LinkRunOptions{
		RemoteProbe: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			probeMutex.Lock()
			probeCalls = append(probeCalls, server.Name)
			probeCountByServer[server.Name]++
			callNumber := probeCountByServer[server.Name]
			probeMutex.Unlock()
			if server.Name == "desk-mac-a" {
				// 第一轮测 nas 的 445 端口失败；第二轮测 vmhost 的
				// 22 端口成功。
				if callNumber == 1 {
					return "SSHMGR-PROBE 0 fail 1500 timeout\n", nil
				}
				return "SSHMGR-PROBE 0 ok 3\n", nil
			}
			return "SSHMGR-PROBE 0 fail 1000 timeout\n", nil
		},
	}
	suggestions, notes, err := RunLinkChecks(t.Context(), plans, view, options)
	if err != nil {
		t.Fatalf("RunLinkChecks 出错：%v", err)
	}
	got := suggestionKeys(suggestions)
	if !got["link:研发部:东区机房"] {
		t.Errorf("缺少实测成功互通建议：%v", got)
	}
	if got["link:东区机房:研发部"] {
		t.Errorf("实测失败不应给出互通建议：%v", got)
	}
	foundReason, foundMixedReason := false, false
	for _, suggestion := range suggestions {
		if suggestion.Kind == models.SuggestionAddLink && strings.Contains(suggestion.Reason, "实测从「desk-mac」连到「vm-host」，3.0 毫秒") {
			foundReason = true
		}
		if suggestion.Kind == models.SuggestionAddLink && strings.Contains(suggestion.Reason, "「desk-mac」能连，「minipc」连不上，可能只有个别机器有路线") {
			foundMixedReason = true
			if suggestion.DefaultChecked {
				t.Errorf("只有部分起点能连时不应默认勾选：%+v", suggestion)
			}
		}
	}
	if !foundReason {
		t.Errorf("互通建议原因应写明实测机器与耗时：%+v", suggestions)
	}
	if !foundMixedReason {
		t.Errorf("只有部分起点能连时应默认不勾选并写明原因：%+v", suggestions)
	}
	if len(probeCalls) == 0 {
		t.Fatal("没有执行任何远端探测")
	}
	if len(notes) > 0 {
		t.Logf("互通提示：%v", notes)
	}
}

func TestRunLinkChecksReportsRegisteredButUnreachableLink(t *testing.T) {
	_, view := seedLinkFixture(t)
	from := networkIDFor(t, view, "研发部")
	to := networkIDFor(t, view, "东区机房")
	view.Links = []LinkPair{{FromNetworkID: from, ToNetworkID: to}}
	results := linkResults(view)
	plans := PlanLinkChecks(view, results)
	options := LinkRunOptions{
		RemoteProbe: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			return "SSHMGR-PROBE 0 fail 1500 timeout\n", nil
		},
	}
	suggestions, notes, err := RunLinkChecks(t.Context(), plans, view, options)
	if err != nil {
		t.Fatalf("RunLinkChecks 出错：%v", err)
	}
	if got := suggestionKeys(suggestions); got["link:研发部:东区机房"] {
		t.Errorf("已登记的互通不应重复建议：%v", got)
	}
	found := false
	for _, note := range notes {
		if note.FromNetworkName == "研发部" && note.ToNetworkName == "东区机房" &&
			strings.Contains(note.Message, "互通已登记") && strings.Contains(note.Message, "没有测通") {
			found = true
		}
	}
	if !found {
		t.Errorf("已登记但测不通应给出提示：%+v", notes)
	}
}

func TestRunLinkChecksUsesLocalProbeForLocalStart(t *testing.T) {
	_, view := seedLinkFixture(t)
	results := make([]DetectResult, 0, len(view.Devices))
	for _, device := range view.Devices {
		if device.Name != "desk-mac" {
			continue
		}
		results = append(results, DetectResult{
			DeviceID: device.ID, DeviceName: device.Name, Status: DetectIdentified, Local: true,
			Addresses: []DetectedAddress{{Address: "192.168.60.137", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
		})
	}
	plans := PlanLinkChecks(view, results)
	var localCalls int
	options := LinkRunOptions{
		LocalProbe: func(ctx context.Context, address string, port int, timeout time.Duration) (time.Duration, error) {
			localCalls++
			return 3 * time.Millisecond, nil
		},
	}
	suggestions, _, err := RunLinkChecks(t.Context(), plans, view, options)
	if err != nil {
		t.Fatalf("RunLinkChecks 出错：%v", err)
	}
	if localCalls == 0 {
		t.Fatal("本机起点应使用本机拨号测试")
	}
	got := suggestionKeys(suggestions)
	if !got["link:研发部:东区机房"] {
		t.Errorf("本机实测成功应给出互通建议：%v", got)
	}
}

func TestRunLinkChecksStopsAfterFirstReachableTarget(t *testing.T) {
	st, view := seedLinkFixture(t)
	for name, address := range map[string]string{
		"target-c": "172.26.200.60", "target-d": "172.26.200.61",
	} {
		addDetectServer(t, st, name, name+"-a", models.ShellPOSIX)
		if _, err := st.AddNetworkMembership(name, "东区机房", address); err != nil {
			t.Fatal(err)
		}
	}
	view = loadTestView(t, st)
	for _, device := range view.Devices {
		if device.Name == "nas" {
			view.SharedStorageProviderDeviceIDs = []string{device.ID}
		}
	}
	results := linkResults(view)
	plans := PlanLinkChecks(view, results)
	var probeItems int
	var probeCalls int
	var mutex sync.Mutex
	options := LinkRunOptions{
		RemoteProbe: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			mutex.Lock()
			defer mutex.Unlock()
			probeCalls++
			probeItems += strings.Count(command, "sshmgr_probe_one ")
			return "SSHMGR-PROBE 0 ok 2\n", nil
		},
	}
	if _, _, err := RunLinkChecks(t.Context(), plans, view, options); err != nil {
		t.Fatal(err)
	}
	var plan *LinkCheckPlan
	for index := range plans {
		if plans[index].FromNetworkName == "研发部" && plans[index].ToNetworkName == "东区机房" {
			plan = &plans[index]
			break
		}
	}
	if plan == nil {
		t.Fatal("没有找到互通检查计划")
	}
	if len(plan.Targets) != MaxLinkTargets {
		t.Fatalf("目标数量 = %d，想要 %d：%+v", len(plan.Targets), MaxLinkTargets, plan.Targets)
	}
	mutex.Lock()
	defer mutex.Unlock()
	if probeItems != probeCalls {
		t.Fatalf("共 %d 次登录、%d 个探测任务；第一个目标连通后不应再测其余目标", probeCalls, probeItems)
	}
}

func TestRunLinkChecksSuspiciousVirtualRouteIsNotDefaultChecked(t *testing.T) {
	st, view := seedLinkFixture(t)
	if _, err := st.AddNetworkMembership("nas", "NetBird", "100.90.176.99"); err != nil {
		t.Fatal(err)
	}
	view = loadTestView(t, st)
	for _, device := range view.Devices {
		if device.Name == "nas" {
			view.SharedStorageProviderDeviceIDs = []string{device.ID}
		}
	}
	results := linkResults(view)
	plans := PlanLinkChecks(view, results)
	options := LinkRunOptions{
		RemoteProbe: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			if server.Name == "desk-mac-a" {
				return "SSHMGR-PROBE 0 ok 30\n", nil
			}
			if server.Name == "minipc-a" {
				return "SSHMGR-PROBE 0 ok 1\n", nil
			}
			return "SSHMGR-PROBE 0 fail 1 timeout\n", nil
		},
	}
	suggestions, _, err := RunLinkChecks(t.Context(), plans, view, options)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, suggestion := range suggestions {
		if suggestion.Kind != models.SuggestionAddLink ||
			suggestion.FromNetworkName != "研发部" ||
			suggestion.ToNetworkName != "东区机房" {
			continue
		}
		found = true
		if suggestion.DefaultChecked {
			t.Fatalf("疑似经虚拟局域网转过去的互通不应默认勾选：%+v", suggestion)
		}
		if !strings.Contains(suggestion.Reason, "可能是经虚拟局域网转过去的") {
			t.Fatalf("互通建议理由应说明可能经虚拟局域网转发：%s", suggestion.Reason)
		}
	}
	if !found {
		t.Fatalf("没有找到研发部 → 东区机房 的互通建议：%+v", suggestions)
	}
}

func TestRunLinkChecksProgressMessageCountsStartMachines(t *testing.T) {
	_, view := seedLinkFixture(t)
	results := linkResults(view)
	plans := PlanLinkChecks(view, results)
	var mutex sync.Mutex
	messages := make([]string, 0, 4)
	options := LinkRunOptions{
		Progress: func(event ProgressEvent) {
			mutex.Lock()
			defer mutex.Unlock()
			messages = append(messages, event.Message)
		},
		RemoteProbe: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			return "SSHMGR-PROBE 0 ok 1\n", nil
		},
	}
	if _, _, err := RunLinkChecks(t.Context(), plans, view, options); err != nil {
		t.Fatal(err)
	}
	mutex.Lock()
	defer mutex.Unlock()
	first, second := false, false
	for _, message := range messages {
		if strings.Contains(message, "正在检查局域网之间能不能直接连（第 1 台，共 3 台）") {
			first = true
		}
		if strings.Contains(message, "正在检查局域网之间能不能直接连（第 2 台，共 3 台）") {
			second = true
		}
	}
	if !first || !second {
		t.Fatalf("互通检查进度文案 = %v", messages)
	}
}

// TestRunLinkChecksRegisteredSingleMachineNetworkStaysDefaultChecked: 已经
// 登记的局域网即使只有一台网络硬盘，到它的互通建议也应默认勾选，理由里
// 不应出现「只有这一台」。
func TestRunLinkChecksRegisteredSingleMachineNetworkStaysDefaultChecked(t *testing.T) {
	st := newNetDetectTestStore(t)
	for _, site := range []string{"西区机房", "南门店"} {
		if _, err := st.AddSite(site, ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, network := range []struct {
		name string
		site string
		cidr string
	}{
		{"西区机房", "西区机房", "172.25.65.0/24"},
		{"南门店局域网", "南门店", "192.168.50.0/24"},
	} {
		if _, err := st.AddNetwork(models.Network{
			Name: network.name, Type: models.NetworkPhysical,
			SiteName: network.site, NetworkRange: network.cidr,
		}); err != nil {
			t.Fatal(err)
		}
	}
	nasB, _ := addDetectServer(t, st, "NAS-B", "nas-b-a", models.ShellPOSIX)
	nasA, _ := addDetectServer(t, st, "NAS-A", "nas-a-a", models.ShellPOSIX)
	if _, err := st.AddNetworkMembership("NAS-B", "西区机房", "172.25.65.10"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkMembership("NAS-A", "南门店局域网", "192.168.50.10"); err != nil {
		t.Fatal(err)
	}
	view := loadTestView(t, st)
	view.SharedStorageProviderDeviceIDs = []string{nasB.ID, nasA.ID}
	results := []DetectResult{
		{
			DeviceID: nasB.ID, DeviceName: "NAS-B", Status: DetectIdentified,
			Addresses: []DetectedAddress{{Address: "172.25.65.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
		},
		{
			DeviceID: nasA.ID, DeviceName: "NAS-A", Status: DetectIdentified,
			Addresses: []DetectedAddress{{Address: "192.168.50.10", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
		},
	}
	plans := PlanLinkChecks(view, results)
	suggestions, _, err := RunLinkChecks(t.Context(), plans, view, LinkRunOptions{
		RemoteProbe: func(context.Context, *models.Server, models.ShellType, string) (string, error) {
			return "SSHMGR-PROBE 0 ok 1\n", nil
		},
	})
	if err != nil {
		t.Fatalf("RunLinkChecks 出错：%v", err)
	}
	found := 0
	for _, suggestion := range suggestions {
		if suggestion.Kind != models.SuggestionAddLink {
			continue
		}
		found++
		if !suggestion.DefaultChecked {
			t.Errorf("只有一台已登记网络硬盘的互通建议应默认勾选：%+v", suggestion)
		}
		if strings.Contains(suggestion.Reason, "只有这一台") {
			t.Errorf("已登记局域网的理由不应出现「只有这一台」：%s", suggestion.Reason)
		}
		if !strings.Contains(suggestion.Reason, "实测从「") || !strings.Contains(suggestion.Reason, "1.0 毫秒") {
			t.Errorf("互通理由应按实测机器与耗时写出：%s", suggestion.Reason)
		}
		for _, banned := range []string{"服务器条目", "网络成员", "覆盖", "绕过限制", "虚拟组网软件", "目标网络网段"} {
			if strings.Contains(suggestion.Reason, banned) {
				t.Errorf("互通理由不应出现 %q：%s", banned, suggestion.Reason)
			}
		}
		if count := strings.Count(suggestion.Reason, "。"); count > 2 {
			t.Errorf("互通理由最多两句，实际 %d 句：%s", count, suggestion.Reason)
		}
	}
	if found != 2 {
		t.Fatalf("应给出两个方向的互通建议，实际 %d 条：%+v", found, suggestions)
	}
}

// TestRunLinkChecksNoResultStartSupplementsNextMachine: 抽查的起点机器对
// 全部目标都没有结果行时，不能写成「连不上」，也不能作为「只有个别机器
// 有路线」的证据；应换同一起点网络里的下一台候选机器补上。
func TestRunLinkChecksNoResultStartSupplementsNextMachine(t *testing.T) {
	st, view := seedLinkFixture(t)
	extra, extraServer := addDetectServer(t, st, "zz-extra", "zz-extra-a", models.ShellPOSIX)
	if _, err := st.AddNetworkMembership("zz-extra", "研发部", "192.168.60.207"); err != nil {
		t.Fatal(err)
	}
	view = loadTestView(t, st)
	for _, device := range view.Devices {
		if device.Name == "nas" {
			view.SharedStorageProviderDeviceIDs = []string{device.ID}
		}
	}
	results := linkResults(view)
	results = append(results, DetectResult{
		DeviceID: extra.ID, DeviceName: extra.Name, Status: DetectIdentified,
		Addresses: []DetectedAddress{{Address: "192.168.60.207", PrefixLength: 24, Kind: AddressPhysical, Primary: true}},
	})
	plans := PlanLinkChecks(view, results)
	var targetPlan *LinkCheckPlan
	for index := range plans {
		if plans[index].FromNetworkName == "研发部" &&
			plans[index].ToNetworkName == "东区机房" {
			targetPlan = &plans[index]
			break
		}
	}
	if targetPlan == nil {
		t.Fatal("没有找到研发部 → 东区机房的计划")
	}
	if len(targetPlan.Starts) != MaxLinkStartMachines {
		t.Fatalf("主起点数量 = %d，想要 %d：%+v", len(targetPlan.Starts), MaxLinkStartMachines, targetPlan.Starts)
	}
	if len(targetPlan.FallbackStarts) != 1 || targetPlan.FallbackStarts[0].ServerID != extraServer.ID {
		t.Fatalf("候选补测机器 = %+v，想要 zz-extra-a", targetPlan.FallbackStarts)
	}
	var mutex sync.Mutex
	probedServers := make([]string, 0)
	options := LinkRunOptions{
		RemoteProbe: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			mutex.Lock()
			probedServers = append(probedServers, server.Name)
			mutex.Unlock()
			if server.Name == "minipc-a" {
				// 这台机器没有返回任何结果行，属于没检查成。
				return "", nil
			}
			return "SSHMGR-PROBE 0 ok 2\n", nil
		},
	}
	suggestions, notes, err := RunLinkChecks(t.Context(), plans, view, options)
	if err != nil {
		t.Fatalf("RunLinkChecks 出错：%v", err)
	}
	found := false
	for _, suggestion := range suggestions {
		if suggestion.Kind != models.SuggestionAddLink ||
			suggestion.FromNetworkName != "研发部" ||
			suggestion.ToNetworkName != "东区机房" {
			continue
		}
		found = true
		if strings.Contains(suggestion.Reason, "连不上") ||
			strings.Contains(suggestion.Reason, "可能只有个别机器有路线") ||
			strings.Contains(suggestion.Reason, "只从 ") {
			t.Fatalf("没有结果行的机器不应写成连不上，补测成功后也不应只算一台：%s", suggestion.Reason)
		}
		if !suggestion.DefaultChecked {
			t.Fatalf("补测成功后应默认勾选：%+v", suggestion)
		}
	}
	if !found {
		t.Fatalf("没有找到研发部 → 东区机房的互通建议：%+v", suggestions)
	}
	mutex.Lock()
	probed := append([]string(nil), probedServers...)
	mutex.Unlock()
	if !containsString(probed, "zz-extra-a") {
		t.Fatalf("没有换下一台候选机器补测：%v", probed)
	}
	foundNote := false
	for _, note := range notes {
		if strings.Contains(note.Message, "zz-extra") {
			continue
		}
		if strings.Contains(note.Message, "minipc") && strings.Contains(note.Message, "没检查成") &&
			strings.Contains(note.Message, "服务器未返回结果") {
			foundNote = true
			if strings.Contains(note.Message, "连不上") {
				t.Fatalf("没检查成的提示不能写成连不上：%q", note.Message)
			}
		}
	}
	if !foundNote {
		t.Fatalf("缺少 minipc 没检查成的提示：%+v", notes)
	}
}

// TestRunLinkChecksUncheckedStartWithoutFallbackSaysOnlyTestedFromOne:
// 没有下一台候选机器可补时，理由如实写「只从 X 这一台测过」，默认仍勾选；
// 执行错误提示写明机器与原因，同一台机器只写一条。
func TestRunLinkChecksUncheckedStartWithoutFallbackSaysOnlyTestedFromOne(t *testing.T) {
	_, view := seedLinkFixture(t)
	results := linkResults(view)
	plans := PlanLinkChecks(view, results)
	var mutex sync.Mutex
	minipcProbes := 0
	options := LinkRunOptions{
		RemoteProbe: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			if server.Name == "minipc-a" {
				mutex.Lock()
				minipcProbes++
				mutex.Unlock()
				return "", fmt.Errorf("执行探测命令失败：超时")
			}
			return "SSHMGR-PROBE 0 ok 2\n", nil
		},
	}
	suggestions, notes, err := RunLinkChecks(t.Context(), plans, view, options)
	if err != nil {
		t.Fatalf("RunLinkChecks 出错：%v", err)
	}
	found := false
	for _, suggestion := range suggestions {
		if suggestion.Kind != models.SuggestionAddLink ||
			suggestion.FromNetworkName != "研发部" ||
			suggestion.ToNetworkName != "东区机房" {
			continue
		}
		found = true
		if !strings.Contains(suggestion.Reason, "只从「desk-mac」这一台测过") {
			t.Fatalf("没补上时理由应写只从这一台测过：%s", suggestion.Reason)
		}
		if strings.Contains(suggestion.Reason, "连不上") ||
			strings.Contains(suggestion.Reason, "可能只有个别机器有路线") {
			t.Fatalf("执行出错的机器不能写成连不上：%s", suggestion.Reason)
		}
		if !suggestion.DefaultChecked {
			t.Fatalf("确实测通且没有反证时应默认勾选：%+v", suggestion)
		}
	}
	if !found {
		t.Fatalf("没有找到研发部 → 东区机房的互通建议：%+v", suggestions)
	}
	minipcNotes := 0
	for _, note := range notes {
		if strings.Contains(note.Message, "起点机器 minipc 没检查成：执行探测命令失败：超时") {
			minipcNotes++
		}
		if strings.Contains(note.Message, "互通已登记") && strings.Contains(note.Message, "没有测通") {
			t.Fatalf("没检查成不能写成没有测通：%q", note.Message)
		}
	}
	if minipcNotes != 1 {
		t.Fatalf("minipc 的没检查成提示应有 1 条，实际 %d 条：%+v", minipcNotes, notes)
	}
	if minipcProbes == 0 {
		t.Fatal("没有探测 minipc")
	}
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}
