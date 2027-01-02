package webuitopology

// 机器地图「两台机器怎么连」实测入口的测试：用可替换的本地拨号替身跑三
// 次取中位数，断言页面结果、探测结果文件与审计行，不看内部结构。

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/probe"
	"ssh-manager-mcp/internal/proberesults"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

// measureDial 按地址端口返回一串依次消耗的耗时，模拟多次实测的抖动。
type measureDial struct {
	mu       sync.Mutex
	outcomes map[string][]probeOutcome
	calls    map[string]int
}

type probeOutcome struct {
	err      error
	duration time.Duration
}

func (d *measureDial) dial(_ context.Context, address string, port int, _ time.Duration) (time.Duration, error) {
	key := fmt.Sprintf("%s:%d", address, port)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.calls == nil {
		d.calls = map[string]int{}
	}
	d.calls[key]++
	queue := d.outcomes[key]
	if len(queue) == 0 {
		return 0, fmt.Errorf("connection refused")
	}
	outcome := queue[0]
	d.outcomes[key] = queue[1:]
	return outcome.duration, outcome.err
}

func (d *measureDial) set(address string, port int, outcomes ...probeOutcome) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.outcomes == nil {
		d.outcomes = map[string][]probeOutcome{}
	}
	d.outcomes[fmt.Sprintf("%s:%d", address, port)] = outcomes
}

func (d *measureDial) callCount(address string, port int) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls[fmt.Sprintf("%s:%d", address, port)]
}

type measureFixture struct {
	store    *store.Store
	results  *proberesults.FileProbeResults
	measurer webui.TopologyRouteMeasurer
	dial     *measureDial
}

func newMeasureFixture(t *testing.T) *measureFixture {
	t.Helper()
	st, _, _, _ := seedVault(t)
	results := proberesults.NewFileProbeResults(filepath.Join(t.TempDir(), "probe-results.json"))
	dial := &measureDial{}
	measurer := NewRouteMeasurer(RouteMeasureDeps{
		Topology:          FromStore(st),
		OpenStore:         func(string) (*store.Store, func(), error) { return st, func() {}, nil },
		ResultsFor:        func(string) *proberesults.FileProbeResults { return results },
		AllowRemoteOrigin: true,
		NewService: func(opened *store.Store, _ string, file *proberesults.FileProbeResults) *probe.Service {
			return &probe.Service{Store: opened, Results: file, LocalDial: dial.dial}
		},
	})
	return &measureFixture{store: st, results: results, measurer: measurer, dial: dial}
}

func (f *measureFixture) deviceID(t *testing.T, name string) string {
	t.Helper()
	device, err := f.store.GetDevice(name)
	if err != nil {
		t.Fatal(err)
	}
	return device.ID
}

func TestMeasureRouteRunsProbeOnceAndUsesUnifiedDuration(t *testing.T) {
	fixture := newMeasureFixture(t)
	// NAS 只提供共享存储：按设计用 445 端口。
	fixture.dial.set("192.168.1.30", 445,
		probeOutcome{duration: 4 * time.Millisecond},
		probeOutcome{duration: 99 * time.Millisecond},
	)
	fixture.dial.set("100.64.0.30", 445,
		probeOutcome{duration: 60 * time.Millisecond},
		probeOutcome{duration: 99 * time.Millisecond},
	)

	result, err := fixture.measurer.MeasureRoute("", "self", "NAS", true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Verdict != "能直接连。走局域网「家A局域网」最快，4.0 毫秒。" {
		t.Fatalf("结论应使用这次实测的耗时：%q", result.Verdict)
	}
	if result.VerdictKind != "direct" || len(result.Lines) != 2 {
		t.Fatalf("结论与线路数量错误：%+v", result)
	}
	if !result.Lines[0].Recommended || result.Lines[0].TypeLabel != "局域网" ||
		result.Lines[0].DurationText != "4.0 毫秒" {
		t.Fatalf("推荐线路应是按实测排序的第一条：%+v", result.Lines)
	}
	if result.Lines[1].DurationText != "60 毫秒" || result.Lines[1].BarClass != "w100" {
		t.Fatalf("虚拟局域网线路应显示中位数与满宽横条：%+v", result.Lines[1])
	}
	if fixture.dial.callCount("192.168.1.30", 445) != 1 || fixture.dial.callCount("100.64.0.30", 445) != 1 {
		t.Fatalf("外层只应跑一次探测，不应再重复三轮：%+v", fixture.dial.calls)
	}
	observations, err := fixture.results.ListReadOnly(fixture.deviceID(t, "工作站"), fixture.deviceID(t, "NAS"))
	if err != nil {
		t.Fatal(err)
	}
	byNetwork := map[string]proberesults.Observation{}
	for _, observation := range observations {
		byNetwork[observation.Network] = observation
	}
	if byNetwork["家A局域网"].Duration != 4*time.Millisecond ||
		byNetwork["虚拟网"].Duration != 60*time.Millisecond {
		t.Fatalf("实测耗时应写回本机探测结果文件：%+v", byNetwork)
	}
	rows, err := fixture.store.AuditRows(5)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows {
		if row.Action == "probe-connectivity" && row.Source == store.AuditSourceWebUI {
			found = true
		}
	}
	if !found {
		t.Fatalf("实测应写一条来源为 Web UI 的审计行：%+v", rows)
	}
}

func TestMeasureRouteReadsHistoryWithoutMeasuring(t *testing.T) {
	fixture := newMeasureFixture(t)
	observedAt := time.Now().Add(-time.Minute).UTC()
	workstation := fixture.deviceID(t, "工作站")
	nas := fixture.deviceID(t, "NAS")
	if err := fixture.results.Record(proberesults.Observation{
		OriginDeviceID: workstation, TargetDeviceID: nas,
		Network: "家A局域网", Address: "192.168.1.30", Port: 445,
		OK: true, Duration: 7 * time.Millisecond, ObservedAt: observedAt,
		Source: proberesults.SourceProbe,
	}); err != nil {
		t.Fatal(err)
	}

	result, err := fixture.measurer.MeasureRoute("", "self", "NAS", false)
	if err != nil {
		t.Fatal(err)
	}
	if result == nil {
		t.Fatal("有历史实测时应返回结果")
	}
	if result.Verdict != "能直接连。走局域网「家A局域网」最快，7.0 毫秒。" {
		t.Fatalf("历史结论错误：%q", result.Verdict)
	}
	if result.MeasuredAtText == "" || result.Footnote != result.MeasuredAtText+" 测的。" {
		t.Fatalf("历史结果应带测量时间：%+v", result)
	}
	if fixture.dial.callCount("192.168.1.30", 445) != 0 {
		t.Fatal("读历史不应再次拨号")
	}

	// 没有历史时返回空结果，页面不显示结果区。
	result, err = fixture.measurer.MeasureRoute("", "self", "机房机器", false)
	if err != nil {
		t.Fatal(err)
	}
	if result != nil {
		t.Fatalf("没有历史实测时应返回空结果：%+v", result)
	}
}

func TestMeasureRouteVerdictsForVirtualOnlyAndNoLine(t *testing.T) {
	fixture := newMeasureFixture(t)
	// 物理局域网连不上，虚拟局域网能连：结论是「只有虚拟局域网」。
	fixture.dial.set("192.168.1.30", 445,
		probeOutcome{err: fmt.Errorf("timeout")},
		probeOutcome{err: fmt.Errorf("timeout")},
		probeOutcome{err: fmt.Errorf("timeout")},
	)
	fixture.dial.set("100.64.0.30", 445,
		probeOutcome{duration: 64 * time.Millisecond},
		probeOutcome{duration: 64 * time.Millisecond},
		probeOutcome{duration: 64 * time.Millisecond},
	)
	result, err := fixture.measurer.MeasureRoute("", "self", "NAS", true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Verdict != "能连，但只有虚拟局域网这一条线路。" || result.VerdictKind != "virtual-only" {
		t.Fatalf("只有虚拟局域网通时的结论错误：%+v", result)
	}
	if !result.Lines[0].OK || result.Lines[0].TypeLabel != "虚拟局域网" {
		t.Fatalf("通的虚拟局域网线路应排第一：%+v", result.Lines)
	}

	// 工作站与云主机没有共同网络：给出登记里没有线路的兜底结论与办法。
	result, err = fixture.measurer.MeasureRoute("", "self", "云主机", true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Verdict != "登记里没有能从「工作站」直接连到「云主机」的线路。" ||
		result.VerdictKind != "none" ||
		len(result.Lines) != 0 ||
		result.Reason != "如果它们其实能连，点「自动整理」重新检查；如果不在一个地方，给两边装上同一个虚拟局域网软件（例如 Tailscale 或 NetBird）。" {
		t.Fatalf("没有已知线路时的结论错误：%+v", result)
	}
}

func TestMeasureRouteUsesServerPortAndDefaultPort(t *testing.T) {
	fixture := newMeasureFixture(t)
	// 机房机器有服务器条目 db-1：按条目端口测；先把条目端口改成非默认
	// 值，验证页面确实使用条目端口而不是 22。
	server, err := fixture.store.GetServerByName("db-1")
	if err != nil || server == nil {
		t.Fatalf("读取 db-1 失败：%v", err)
	}
	server.Port = 2222
	if err := fixture.store.UpdateServer(server); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.AddNetworkMembership("工作站", "机房局域网", "10.0.0.99"); err != nil {
		t.Fatal(err)
	}
	fixture.dial.set("10.0.0.5", 2222,
		probeOutcome{duration: 1 * time.Millisecond},
	)
	result, err := fixture.measurer.MeasureRoute("", "self", "机房机器", true)
	if err != nil {
		t.Fatal(err)
	}
	if result.VerdictKind != "direct" || fixture.dial.callCount("10.0.0.5", 2222) != 1 {
		t.Fatalf("有服务器条目应按条目端口实测：%+v %+v", result, fixture.dial.calls)
	}
	if !strings.Contains(result.Verdict, "1.0 毫秒") {
		t.Fatalf("1 毫秒应使用统一的中文耗时格式：%q", result.Verdict)
	}

	// 笔记本既没有服务器条目也不提供共享存储：按 SSH 默认端口 22 测，全
	// 部不通时结论补充「可能只是没开 SSH」。
	fixture2 := newMeasureFixture(t)
	result, err = fixture2.measurer.MeasureRoute("", "self", "笔记本", true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Verdict != "不能直接连。" || result.VerdictKind != "none" {
		t.Fatalf("默认端口全部不通时结论错误：%+v", result)
	}
	if !strings.Contains(result.Reason, "连不上可能只是它没开 SSH") {
		t.Fatalf("默认端口不通应说明可能只是没开 SSH：%q", result.Reason)
	}
}

func pinServer(t *testing.T, fixture *measureFixture, name string) *models.Server {
	t.Helper()
	server, err := fixture.store.GetServerByName(name)
	if err != nil || server == nil {
		t.Fatalf("读取服务器条目 %s 失败：%v", name, err)
	}
	if err := fixture.store.SaveEntryPin(server, []byte("anchor")); err != nil {
		t.Fatal(err)
	}
	return server
}

func TestMeasureRouteIncludesLoginAddressAndVerdict(t *testing.T) {
	fixture := newMeasureFixture(t)
	pinServer(t, fixture, "db-1")
	fixture.dial.set("100.64.0.5", 22, probeOutcome{duration: 24 * time.Millisecond})
	fixture.dial.set("203.0.113.5", 22, probeOutcome{duration: 400 * time.Microsecond})

	result, err := fixture.measurer.MeasureRoute("", "self", "机房机器", true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Verdict != "能直接连。用服务器的登录地址最快，不到 1 毫秒。" ||
		result.VerdictKind != "direct" || result.Reason != "" {
		t.Fatalf("登录地址最快时的结论错误：%+v", result)
	}
	loginLine := result.Lines[0]
	if !loginLine.IsLoginAddress || loginLine.TypeLabel != "登录地址" ||
		loginLine.NetworkName != "" || !loginLine.Recommended ||
		loginLine.DurationText != "不到 1 毫秒" || !loginLine.OK {
		t.Fatalf("登录地址线路应按实测排第一：%+v", result.Lines)
	}
	if fixture.dial.callCount("203.0.113.5", 22) != 1 ||
		fixture.dial.callCount("100.64.0.5", 22) != 1 {
		t.Fatalf("登录地址应与登记线路一起实测：%+v", fixture.dial.calls)
	}
	observations, err := fixture.results.ListReadOnly(
		fixture.deviceID(t, "工作站"), fixture.deviceID(t, "机房机器"),
	)
	if err != nil {
		t.Fatal(err)
	}
	byNetwork := map[string]proberesults.Observation{}
	for _, observation := range observations {
		byNetwork[observation.Network] = observation
	}
	if byNetwork[models.LoginAddressObservationNetwork].Duration != 400*time.Microsecond ||
		byNetwork["虚拟网"].Duration != 24*time.Millisecond {
		t.Fatalf("登录地址实效应按固定标识写回：%+v", byNetwork)
	}

	// 读历史也应保留登录地址线路与结论。
	history, err := fixture.measurer.MeasureRoute("", "self", "机房机器", false)
	if err != nil {
		t.Fatal(err)
	}
	if history == nil || history.Verdict != result.Verdict ||
		len(history.Lines) == 0 || !history.Lines[0].IsLoginAddress {
		t.Fatalf("读取历史结果应显示登录地址线路：%+v", history)
	}
	if fixture.dial.callCount("203.0.113.5", 22) != 1 {
		t.Fatal("读历史不应再次拨号")
	}
}

func TestMeasureRouteLoginAddressDuplicateNotListed(t *testing.T) {
	fixture := newMeasureFixture(t)
	server := pinServer(t, fixture, "db-1")
	server.Host = "100.64.0.5"
	if err := fixture.store.UpdateServer(server); err != nil {
		t.Fatal(err)
	}
	fixture.dial.set("100.64.0.5", 22, probeOutcome{duration: 2 * time.Millisecond})

	result, err := fixture.measurer.MeasureRoute("", "self", "机房机器", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Lines) != 1 || result.Lines[0].IsLoginAddress ||
		result.Lines[0].NetworkName != "虚拟网" {
		t.Fatalf("登录地址与已列线路地址端口都相同时不应重复列：%+v", result.Lines)
	}
	if fixture.dial.callCount("100.64.0.5", 22) != 1 {
		t.Fatalf("重复地址只应测一次：%+v", fixture.dial.calls)
	}
	observations, err := fixture.results.ListReadOnly(
		fixture.deviceID(t, "工作站"), fixture.deviceID(t, "机房机器"),
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, observation := range observations {
		if observation.Network == models.LoginAddressObservationNetwork {
			t.Fatalf("重复地址不应另写登录地址观察：%+v", observations)
		}
	}
}

func TestMeasureRouteLoginAddressDomainIsMeasured(t *testing.T) {
	fixture := newMeasureFixture(t)
	server := pinServer(t, fixture, "db-1")
	server.Host = "gpu-1.example.test"
	if err := fixture.store.UpdateServer(server); err != nil {
		t.Fatal(err)
	}
	fixture.dial.set("100.64.0.5", 22, probeOutcome{duration: 24 * time.Millisecond})
	fixture.dial.set("gpu-1.example.test", 22, probeOutcome{duration: 500 * time.Microsecond})

	result, err := fixture.measurer.MeasureRoute("", "self", "机房机器", true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Verdict != "能直接连。用服务器的登录地址最快，不到 1 毫秒。" ||
		len(result.Lines) == 0 || !result.Lines[0].IsLoginAddress {
		t.Fatalf("域名登录地址应照常实测并参与推荐：%+v", result)
	}
	if fixture.dial.callCount("gpu-1.example.test", 22) != 1 {
		t.Fatalf("域名登录地址应被实测：%+v", fixture.dial.calls)
	}
}

func TestMeasureRouteLoginAddressWithoutRegisteredLines(t *testing.T) {
	fixture := newMeasureFixture(t)
	if _, err := fixture.store.AddDevice("隔离机", "", ""); err != nil {
		t.Fatal(err)
	}
	added, err := fixture.store.AddServerWithCredentialsToDevice(&models.Server{
		Name: "isolated-ssh", Host: "198.51.100.50", Port: 22, User: "u",
	}, &models.Credential{Type: models.CredPassword, Secret: []byte("pw")}, nil, "隔离机")
	if err != nil {
		t.Fatal(err)
	}
	server, err := fixture.store.GetServer(added.ServerID)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.SaveEntryPin(server, []byte("anchor")); err != nil {
		t.Fatal(err)
	}
	fixture.dial.set("198.51.100.50", 22, probeOutcome{duration: 400 * time.Microsecond})

	result, err := fixture.measurer.MeasureRoute("", "self", "隔离机", true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Verdict != "能直接连。用服务器的登录地址最快，不到 1 毫秒。" ||
		result.VerdictKind != "direct" ||
		result.Reason != "机器地图里还没登记这条线路，不影响使用。" {
		t.Fatalf("没有登记线路但登录地址能连时的结论错误：%+v", result)
	}
	if len(result.Lines) != 1 || !result.Lines[0].IsLoginAddress || !result.Lines[0].Recommended {
		t.Fatalf("应只列出登录地址线路：%+v", result.Lines)
	}

	// 登录地址也连不上时，给出登记里没有线路的兜底结论。
	fixture2 := newMeasureFixture(t)
	if _, err := fixture2.store.AddDevice("断线机", "", ""); err != nil {
		t.Fatal(err)
	}
	added2, err := fixture2.store.AddServerWithCredentialsToDevice(&models.Server{
		Name: "offline-ssh", Host: "198.51.100.60", Port: 22, User: "u",
	}, &models.Credential{Type: models.CredPassword, Secret: []byte("pw")}, nil, "断线机")
	if err != nil {
		t.Fatal(err)
	}
	server2, err := fixture2.store.GetServer(added2.ServerID)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture2.store.SaveEntryPin(server2, []byte("anchor")); err != nil {
		t.Fatal(err)
	}
	fixture2.dial.set("198.51.100.60", 22, probeOutcome{err: fmt.Errorf("connection refused")})
	result, err = fixture2.measurer.MeasureRoute("", "self", "断线机", true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Verdict != "登记里没有能从「工作站」直接连到「断线机」的线路。" ||
		result.VerdictKind != "none" ||
		result.Reason != "如果它们其实能连，点「自动整理」重新检查；如果不在一个地方，给两边装上同一个虚拟局域网软件（例如 Tailscale 或 NetBird）。" {
		t.Fatalf("登录地址也连不上时的兜底结论错误：%+v", result)
	}
}

func TestMeasureRouteLoginAddressOnlyForLocalOrigin(t *testing.T) {
	fixture := newMeasureFixture(t)
	pinServer(t, fixture, "db-1")
	workstation := fixture.deviceID(t, "工作站")
	rack := fixture.deviceID(t, "机房机器")
	if err := fixture.results.Record(proberesults.Observation{
		OriginDeviceID: workstation, TargetDeviceID: rack,
		Network: models.LoginAddressObservationNetwork, Address: "203.0.113.5", Port: 22,
		OK: true, Duration: time.Millisecond, ObservedAt: time.Now(),
		Source: proberesults.SourceProbe,
	}); err != nil {
		t.Fatal(err)
	}
	originServer, err := fixture.store.GetServerByName("web-1")
	if err != nil || originServer == nil {
		t.Fatalf("读取起点服务器失败：%v", err)
	}
	result, err := fixture.measurer.MeasureRoute("", originServer.ID, "机房机器", false)
	if err != nil {
		t.Fatal(err)
	}
	if result == nil {
		t.Fatal("有历史观察时应返回结果")
	}
	for _, line := range result.Lines {
		if line.IsLoginAddress {
			t.Fatalf("起点是别的服务器时不应列登录地址：%+v", result.Lines)
		}
	}
}

func TestRouteVerdictNoRegisteredLinesForRemoteOrigin(t *testing.T) {
	verdict, kind, reason := routeVerdict(
		probeOriginViewResult{From: "server-x", DeviceName: "机房机器"},
		&webui.TopologyDevice{Name: "云主机"},
		nil, "", false, 0,
	)
	if verdict != "登记里没有能从「机房机器」直接连到「云主机」的线路。" ||
		kind != "none" ||
		reason != "如果它们其实能连，点「自动整理」重新检查；如果不在一个地方，给两边装上同一个虚拟局域网软件（例如 Tailscale 或 NetBird）。" {
		t.Fatalf("起点不是本机且没有登记线路时的兜底结论错误：%q %q %q", verdict, kind, reason)
	}
}

func TestFormatRouteDurationUsesUnifiedChineseText(t *testing.T) {
	cases := []struct {
		duration time.Duration
		want     string
	}{
		{0, "不到 1 毫秒"},
		{500 * time.Microsecond, "不到 1 毫秒"},
		{4 * time.Millisecond, "4.0 毫秒"},
		{10 * time.Millisecond, "10 毫秒"},
		{-time.Millisecond, "耗时未知"},
	}
	for _, testCase := range cases {
		if got := formatRouteDuration(testCase.duration); got != testCase.want {
			t.Errorf("formatRouteDuration(%v) = %q，想要 %q", testCase.duration, got, testCase.want)
		}
	}
}

func TestMeasureRouteRejectsRemoteOriginForClient(t *testing.T) {
	fixture := newMeasureFixture(t)
	st := fixture.store
	servers, err := st.ListServers()
	if err != nil {
		t.Fatal(err)
	}
	var serverID string
	for _, server := range servers {
		if server.DeviceID != "" {
			serverID = server.ID
			break
		}
	}
	client := NewRouteMeasurer(RouteMeasureDeps{
		Topology:          FromStore(st),
		OpenStore:         func(string) (*store.Store, func(), error) { return st, func() {}, nil },
		ResultsFor:        func(string) *proberesults.FileProbeResults { return fixture.results },
		AllowRemoteOrigin: false,
		NewService: func(opened *store.Store, _ string, file *proberesults.FileProbeResults) *probe.Service {
			return &probe.Service{Store: opened, Results: file, LocalDial: fixture.dial.dial}
		},
	})
	_, err = client.MeasureRoute("", serverID, "NAS", true)
	var invalid *webui.TopologyInvalidInputError
	if err == nil || !errors.As(err, &invalid) {
		t.Fatalf("电脑固定本机起点应返回可读校验错误：%v", err)
	}
	if invalid.Message != "电脑只能以本机为起点实测两台机器怎么连。" {
		t.Fatalf("电脑起点限制提示错误：%q", invalid.Message)
	}
}
