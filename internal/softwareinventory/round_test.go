package softwareinventory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

// newRoundFixture 打开一个真实 SQLite 临时库，按给定设备名各挂一个服务
// 器条目并设为受管，时钟固定在 now。轮次管理器每次 OpenStore 都重新打开
// 并在关闭函数里真正关闭（与单机 Web UI 的短开短关同形态，关库后用库的
// 错误会在测试里暴露）；返回的存储句柄仅供测试铺垫与断言使用。采集函数
// 由各测试注入。
func newRoundFixture(t *testing.T, now time.Time, deviceNames ...string) (*RoundManager, *store.Store) {
	t.Helper()
	key, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	vaultPath := t.TempDir() + "/vault.db"
	st, err := store.Open(vaultPath, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	st.NowFn = func() time.Time { return now }
	for _, name := range deviceNames {
		addCollectDevice(t, st, name, "entry-"+name)
	}
	manager := NewRoundManager(func() (*store.Store, func(), error) {
		opened, err := store.Open(vaultPath, key)
		if err != nil {
			return nil, nil, err
		}
		return opened, func() { _ = opened.Close() }, nil
	})
	manager.Now = func() time.Time { return now }
	return manager, st
}

// waitRoundLocalDone 轮询等待一轮的本机部分执行结束。时限给得宽裕，
// 避免高负载机器（例如竞态检测下的并行测试）误报。
func waitRoundLocalDone(t *testing.T, round *CollectionRound) RoundSnapshot {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		snapshot := round.Snapshot()
		if snapshot.LocalDone {
			return snapshot
		}
		select {
		case <-deadline:
			t.Fatal("轮次的本机部分没有在时限内结束")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// TestRoundManagerCollectsEveryVisibleManagedDevice 覆盖「发起一轮全部采
// 集」：全部可见受管设备并行采集成功并带条目数；不受管设备不参与；进行
// 中再次发起返回同一轮。
func TestRoundManagerCollectsEveryVisibleManagedDevice(t *testing.T) {
	now := time.Unix(1770000000, 0)
	manager, st := newRoundFixture(t, now, "工作站", "备份机")
	mustDevice(t, st, "不受管存储", false)

	var mu sync.Mutex
	collected := map[string]int{}
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	manager.Concurrency = 2
	manager.Collect = func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
		mu.Lock()
		collected[request.DeviceName]++
		mu.Unlock()
		started <- struct{}{}
		<-release
		return &CollectionReport{DeviceName: request.DeviceName, ItemCounts: map[models.SoftwareCategory]int{
			CategoryServiceProgram: 3, CategorySystemPackage: 5,
		}}, nil
	}

	round, err := manager.Start("", WebUISource("198.51.100.9"))
	if err != nil {
		t.Fatal(err)
	}
	// 两台设备并行采集中：此时间内再次发起应返回同一轮，不新建。
	<-started
	<-started
	again, err := manager.Start("", WebUISource("198.51.100.9"))
	if err != nil {
		t.Fatal(err)
	}
	if again != round {
		t.Fatal("有轮次进行中时再次发起应返回当前轮")
	}
	running := round.Snapshot()
	if running.LocalDone {
		t.Fatal("两台设备都卡在采集里，本机部分不应已完成")
	}
	byName := map[string]RoundDeviceStatus{}
	for _, device := range running.Devices {
		byName[device.DeviceName] = device
	}
	if len(running.Devices) != 2 {
		t.Fatalf("本轮只应包含两台受管设备：%+v", running.Devices)
	}
	for _, name := range []string{"工作站", "备份机"} {
		if state := byName[name].State; state != RoundDeviceCollecting && state != RoundDeviceQueued {
			t.Fatalf("设备 %s 应在采集或排队，得到 %q", name, state)
		}
	}
	close(release)

	snapshot := waitRoundLocalDone(t, round)
	if snapshot.Succeeded != 2 || snapshot.Failed != 0 || snapshot.WaitingClient != 0 {
		t.Fatalf("整轮统计 = %+v", snapshot)
	}
	for _, device := range snapshot.Devices {
		if device.State != RoundDeviceSucceeded || device.ItemCount != 8 {
			t.Fatalf("设备 %s 应成功并带条目数 8：%+v", device.DeviceName, device)
		}
	}
	mu.Lock()
	count := len(collected)
	mu.Unlock()
	if count != 2 {
		t.Fatalf("不受管设备不应被采集，实际采集 %v", collected)
	}
	if snapshot.NeedsRefresh() {
		t.Fatal("本机完成且无等待设备后不应再刷新")
	}
}

// TestRoundManagerStartsNewRoundAfterPreviousLocalPartDone 验证「最近一轮保
// 留到下一轮开始」。
func TestRoundManagerStartsNewRoundAfterPreviousLocalPartDone(t *testing.T) {
	now := time.Unix(1770000000, 0)
	manager, _ := newRoundFixture(t, now, "工作站")
	manager.Collect = func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
		return &CollectionReport{DeviceName: request.DeviceName}, nil
	}
	first, err := manager.Start("", CLISource())
	if err != nil {
		t.Fatal(err)
	}
	waitRoundLocalDone(t, first)
	if manager.Current() != first {
		t.Fatal("最近一轮应保留")
	}
	second, err := manager.Start("", CLISource())
	if err != nil {
		t.Fatal(err)
	}
	if second == first {
		t.Fatal("旧轮本机部分已结束，再发起应新建一轮")
	}
	if manager.Current() != second {
		t.Fatal("Current 应指向新轮")
	}
}

// TestRoundManagerHonorsConcurrencyLimit 验证轮次复用每日定时采集的并发上限。
func TestRoundManagerHonorsConcurrencyLimit(t *testing.T) {
	now := time.Unix(1770000000, 0)
	devices := []string{"设备一", "设备二", "设备三", "设备四", "设备五", "设备六", "设备七", "设备八"}
	manager, _ := newRoundFixture(t, now, devices...)
	var current, peak atomic.Int64
	manager.Collect = func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
		running := current.Add(1)
		for {
			observed := peak.Load()
			if running <= observed || peak.CompareAndSwap(observed, running) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		current.Add(-1)
		return &CollectionReport{DeviceName: request.DeviceName}, nil
	}

	round, err := manager.Start("", CLISource())
	if err != nil {
		t.Fatal(err)
	}
	snapshot := waitRoundLocalDone(t, round)
	if snapshot.Succeeded != len(devices) || snapshot.Failed != 0 {
		t.Fatalf("整轮统计 = %+v", snapshot)
	}
	if peak.Load() > DefaultScheduleConcurrency {
		t.Fatalf("并发峰值 %d 超过上限 %d", peak.Load(), DefaultScheduleConcurrency)
	}
	if peak.Load() < 2 {
		t.Fatalf("并发峰值 %d 说明设备没有并行采集", peak.Load())
	}
}

// TestRoundManagerDeviceFailureDoesNotAffectOthers 验证单台失败不影响其余设备。
func TestRoundManagerDeviceFailureDoesNotAffectOthers(t *testing.T) {
	now := time.Unix(1770000000, 0)
	manager, _ := newRoundFixture(t, now, "工作站", "备份机")
	manager.Collect = func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
		if request.DeviceName == "备份机" {
			return nil, errors.New("连接超时，端口不通")
		}
		return &CollectionReport{DeviceName: request.DeviceName, ItemCounts: map[models.SoftwareCategory]int{
			CategoryServiceProgram: 2,
		}}, nil
	}

	round, err := manager.Start("", CLISource())
	if err != nil {
		t.Fatal(err)
	}
	snapshot := waitRoundLocalDone(t, round)
	if snapshot.Succeeded != 1 || snapshot.Failed != 1 {
		t.Fatalf("整轮统计 = %+v", snapshot)
	}
	for _, device := range snapshot.Devices {
		switch device.DeviceName {
		case "备份机":
			if device.State != RoundDeviceFailed || !strings.Contains(device.Err, "连接超时") {
				t.Fatalf("备份机应带失败原因：%+v", device)
			}
		case "工作站":
			if device.State != RoundDeviceSucceeded || device.ItemCount != 2 {
				t.Fatalf("工作站应成功：%+v", device)
			}
		}
	}
}

// TestRoundManagerClientDeviceWaitsThenSucceeds 覆盖客户端实例执行者：等待
// 状态带实例名与最近拉取时间；本轮开始后有新结果落库即转成功。
func TestRoundManagerClientDeviceWaitsThenSucceeds(t *testing.T) {
	now := time.Unix(1770000000, 0)
	manager, st := newRoundFixture(t, now, "工作站", "客户端采集设备")
	profileID, err := st.AddProfile("采集执行客户端")
	if err != nil {
		t.Fatal(err)
	}
	servers, err := st.FullServersForDevice("客户端采集设备")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantServers(profileID, []string{servers[0].ID}); err != nil {
		t.Fatal(err)
	}
	tokenID, _, err := st.AddCacheToken("mini6", profileID)
	if err != nil {
		t.Fatal(err)
	}
	touchBefore := time.Now()
	if err := st.TouchCacheToken(tokenID, "", ""); err != nil {
		t.Fatal(err)
	}
	touchAfter := time.Now()
	if err := st.SetSoftwareCollectionCollector("客户端采集设备", "mini6", "", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	manager.Collect = func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
		return &CollectionReport{DeviceName: request.DeviceName, ItemCounts: map[models.SoftwareCategory]int{
			CategoryServiceProgram: 4,
		}}, nil
	}

	round, err := manager.Start("", WebUISource("198.51.100.9"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := waitRoundLocalDone(t, round)
	if snapshot.Succeeded != 1 || snapshot.WaitingClient != 1 {
		t.Fatalf("本机部分结束后应剩一台等待客户端：%+v", snapshot)
	}
	var waiting RoundDeviceStatus
	for _, device := range snapshot.Devices {
		if device.DeviceName == "客户端采集设备" {
			waiting = device
		}
	}
	if waiting.State != RoundDeviceWaitingClient {
		t.Fatalf("客户端执行者设备应等待：%+v", waiting)
	}
	if waiting.CollectorName != "mini6" ||
		waiting.CollectorLastPullAt.Before(touchBefore.Truncate(time.Second)) ||
		waiting.CollectorLastPullAt.After(touchAfter) {
		t.Fatalf("等待设备应带实例名与最近拉取时间：%+v", waiting)
	}
	if !snapshot.NeedsRefresh() {
		t.Fatal("还有等待设备的轮次应继续刷新")
	}
	if status, err := st.SoftwareCollectionStatusForDevice("客户端采集设备"); err != nil || !status.PendingImmediate {
		t.Fatalf("等待设备应登记立即采集请求：%+v %v", status, err)
	}

	// 客户端实例在轮次开始之后上交新结果（last_success_at 晚于轮次开始）。
	arrivedAt := now.Add(time.Minute)
	st.NowFn = func() time.Time { return arrivedAt }
	if err := st.ReplaceSoftwareObservedItems("客户端采集设备", store.SoftwareObservedWrite{
		Items: []models.SoftwareObservedItem{
			{Category: CategoryServiceProgram, Name: "nginx", Version: "1.25.3"},
			{Category: CategoryServiceProgram, Name: "redis", Version: "7.2"},
			{Category: CategorySystemPackage, Name: "openssl", Version: "3.0.2"},
		},
		ServerID: servers[0].ID, CommandSetVersion: POSIXCommandSetVersion, SystemType: "ubuntu",
	}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	after := round.Snapshot()
	if after.WaitingClient != 0 || after.Succeeded != 2 {
		t.Fatalf("新结果落库后等待设备应转成功：%+v", after)
	}
	for _, device := range after.Devices {
		if device.DeviceName == "客户端采集设备" {
			if device.State != RoundDeviceSucceeded || device.ItemCount != 3 {
				t.Fatalf("等待转成功应带新结果条目数：%+v", device)
			}
		}
	}
	if after.NeedsRefresh() {
		t.Fatal("全部设备出结果后不应再刷新")
	}
}

// TestRoundManagerClientDeviceFailureReported 验证客户端实例上交失败时等待
// 设备转失败并带原因。
func TestRoundManagerClientDeviceFailureReported(t *testing.T) {
	now := time.Unix(1770000000, 0)
	manager, st := newRoundFixture(t, now, "客户端采集设备")
	profileID, err := st.AddProfile("采集执行客户端")
	if err != nil {
		t.Fatal(err)
	}
	servers, err := st.FullServersForDevice("客户端采集设备")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantServers(profileID, []string{servers[0].ID}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AddCacheToken("mini6", profileID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSoftwareCollectionCollector("客户端采集设备", "mini6", "", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	manager.Collect = func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
		return &CollectionReport{DeviceName: request.DeviceName}, nil
	}

	round, err := manager.Start("", CLISource())
	if err != nil {
		t.Fatal(err)
	}
	waitRoundLocalDone(t, round)
	failedAt := now.Add(2 * time.Minute)
	st.NowFn = func() time.Time { return failedAt }
	if err := st.RecordSoftwareCollectionFailure(
		"客户端采集设备", "客户端实例连接设备失败：端口不通", servers[0].ID, false, store.CLISource(),
	); err != nil {
		t.Fatal(err)
	}
	snapshot := round.Snapshot()
	if snapshot.WaitingClient != 0 || snapshot.Failed != 1 {
		t.Fatalf("客户端失败也应转为失败：%+v", snapshot)
	}
	for _, device := range snapshot.Devices {
		if !strings.Contains(device.Err, "端口不通") {
			t.Fatalf("等待转失败应带原因：%+v", device)
		}
	}
}

// TestRoundManagerRunsWithoutRequestContext 验证轮次独立于网页请求执行。
func TestRoundManagerRunsWithoutRequestContext(t *testing.T) {
	now := time.Unix(1770000000, 0)
	manager, _ := newRoundFixture(t, now, "工作站")
	block := make(chan struct{})
	proceeded := make(chan struct{})
	manager.Collect = func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
		close(proceeded)
		<-block
		return &CollectionReport{DeviceName: request.DeviceName}, nil
	}
	if _, err := manager.Start("", CLISource()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-proceeded:
	case <-time.After(time.Second):
		t.Fatal("轮次应在发起后立即后台执行")
	}
	close(block)
	if round := manager.Current(); round == nil {
		t.Fatal("发起后应能查到当前轮")
	} else {
		waitRoundLocalDone(t, round)
	}
}

// TestRoundManagerStopsWhenManagerContextEnds 验证轮次随根上下文停止。
func TestRoundManagerStopsWhenManagerContextEnds(t *testing.T) {
	now := time.Unix(1770000000, 0)
	manager, _ := newRoundFixture(t, now, "工作站", "备份机")
	rootCtx, cancel := context.WithCancel(context.Background())
	manager.Context = rootCtx
	manager.Concurrency = 1
	inside := make(chan struct{})
	manager.Collect = func(ctx context.Context, request CollectRequest) (*CollectionReport, error) {
		if request.DeviceName == "工作站" {
			close(inside)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("不应执行到第二台：%s", request.DeviceName)
	}
	round, err := manager.Start("", CLISource())
	if err != nil {
		t.Fatal(err)
	}
	<-inside
	cancel()
	snapshot := waitRoundLocalDone(t, round)
	if snapshot.LocalDone != true {
		t.Fatal("根上下文结束后轮次应结束")
	}
	for _, device := range snapshot.Devices {
		if device.State == RoundDeviceCollecting {
			t.Fatalf("轮次结束后不应有设备仍在采集中：%+v", snapshot.Devices)
		}
	}
}

// TestRoundManagerSingleDeviceRoundCollectsOnlyThatDevice 覆盖设备页单台立
// 即采集：一轮只包含这一台设备，其他设备不被采集；指定不存在的设备返回
// ErrDeviceNotVisible。
func TestRoundManagerSingleDeviceRoundCollectsOnlyThatDevice(t *testing.T) {
	now := time.Unix(1770000000, 0)
	manager, _ := newRoundFixture(t, now, "工作站", "备份机")
	var mu sync.Mutex
	collected := map[string]int{}
	manager.Collect = func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
		mu.Lock()
		collected[request.DeviceName]++
		mu.Unlock()
		return &CollectionReport{DeviceName: request.DeviceName, ItemCounts: map[models.SoftwareCategory]int{
			CategoryServiceProgram: 2,
		}}, nil
	}

	round, err := manager.Start("工作站", WebUISource("198.51.100.9"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := waitRoundLocalDone(t, round)
	if snapshot.Device != "工作站" || len(snapshot.Devices) != 1 || snapshot.Devices[0].DeviceName != "工作站" {
		t.Fatalf("单台轮次应只包含工作站：%+v", snapshot)
	}
	device := snapshot.Devices[0]
	if device.State != RoundDeviceSucceeded || device.ItemCount != 2 {
		t.Fatalf("工作站应成功并带条目数 2：%+v", device)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(collected) != 1 || collected["工作站"] != 1 {
		t.Fatalf("只应采集工作站一次，实际 %v", collected)
	}

	if _, err := manager.Start("不存在的设备", WebUISource("198.51.100.9")); !errors.Is(err, ErrDeviceNotVisible) {
		t.Fatalf("不存在的设备应返回 ErrDeviceNotVisible，得到 %v", err)
	}
}

// TestRoundManagerSingleDeviceStartReusesRunningRound 验证单台与全部采集共用
// 单轮互斥，两个方向都测：任一轮次的本机部分未结束时，再发起（无论范围）
// 都返回当前轮，不新建。
func TestRoundManagerSingleDeviceStartReusesRunningRound(t *testing.T) {
	now := time.Unix(1770000000, 0)
	manager, _ := newRoundFixture(t, now, "工作站", "备份机")
	manager.Concurrency = 2
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	manager.Collect = func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
		started <- struct{}{}
		<-release
		return &CollectionReport{DeviceName: request.DeviceName}, nil
	}

	// 全部轮次进行中：单台发起应返回同一轮。
	all, err := manager.Start("", CLISource())
	if err != nil {
		t.Fatal(err)
	}
	<-started
	<-started
	single, err := manager.Start("备份机", CLISource())
	if err != nil {
		t.Fatal(err)
	}
	if single != all {
		t.Fatal("全部轮次进行中，单台发起应返回当前轮")
	}
	close(release)
	waitRoundLocalDone(t, all)

	// 单台轮次进行中：全部发起也应返回同一轮。
	inSingle := make(chan struct{})
	releaseSingle := make(chan struct{})
	manager.Collect = func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
		close(inSingle)
		<-releaseSingle
		return &CollectionReport{DeviceName: request.DeviceName}, nil
	}
	only, err := manager.Start("工作站", CLISource())
	if err != nil {
		t.Fatal(err)
	}
	<-inSingle
	again, err := manager.Start("", CLISource())
	if err != nil {
		t.Fatal(err)
	}
	if again != only {
		t.Fatal("单台轮次进行中，全部发起应返回当前轮")
	}
	close(releaseSingle)
	waitRoundLocalDone(t, only)
}

// TestRoundManagerSingleDeviceClientRound 验证单台轮次里客户端执行者设备
// 登记请求进入等待（带实例名与最近拉取时间），结果落库后转成功。
func TestRoundManagerSingleDeviceClientRound(t *testing.T) {
	now := time.Unix(1770000000, 0)
	manager, st := newRoundFixture(t, now, "客户端采集设备", "工作站")
	profileID, err := st.AddProfile("采集执行客户端")
	if err != nil {
		t.Fatal(err)
	}
	servers, err := st.FullServersForDevice("客户端采集设备")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantServers(profileID, []string{servers[0].ID}); err != nil {
		t.Fatal(err)
	}
	tokenID, _, err := st.AddCacheToken("mini6", profileID)
	if err != nil {
		t.Fatal(err)
	}
	touchBefore := time.Now()
	if err := st.TouchCacheToken(tokenID, "", ""); err != nil {
		t.Fatal(err)
	}
	touchAfter := time.Now()
	if err := st.SetSoftwareCollectionCollector("客户端采集设备", "mini6", "", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	manager.Collect = func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
		return &CollectionReport{DeviceName: request.DeviceName}, nil
	}

	round, err := manager.Start("客户端采集设备", WebUISource("198.51.100.9"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := waitRoundLocalDone(t, round)
	if len(snapshot.Devices) != 1 || snapshot.WaitingClient != 1 {
		t.Fatalf("单台轮次应只有一台等待客户端：%+v", snapshot)
	}
	device := snapshot.Devices[0]
	if device.DeviceName != "客户端采集设备" || device.State != RoundDeviceWaitingClient ||
		device.CollectorName != "mini6" ||
		device.CollectorLastPullAt.Before(touchBefore.Truncate(time.Second)) ||
		device.CollectorLastPullAt.After(touchAfter) {
		t.Fatalf("等待设备应带实例名与最近拉取时间：%+v", device)
	}
	if !snapshot.NeedsRefresh() {
		t.Fatal("等待客户端实例的轮次应继续刷新")
	}
	if status, err := st.SoftwareCollectionStatusForDevice("客户端采集设备"); err != nil || !status.PendingImmediate {
		t.Fatalf("等待设备应登记立即采集请求：%+v %v", status, err)
	}

	// 客户端实例在轮次开始之后上交新结果：等待设备转成功并停止刷新。
	arrivedAt := now.Add(time.Minute)
	st.NowFn = func() time.Time { return arrivedAt }
	if err := st.ReplaceSoftwareObservedItems("客户端采集设备", store.SoftwareObservedWrite{
		Items: []models.SoftwareObservedItem{
			{Category: CategoryServiceProgram, Name: "nginx", Version: "1.25.3"},
			{Category: CategoryServiceProgram, Name: "redis", Version: "7.2"},
		},
		ServerID: servers[0].ID, CommandSetVersion: POSIXCommandSetVersion, SystemType: "ubuntu",
	}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	after := round.Snapshot()
	if after.WaitingClient != 0 || after.Succeeded != 1 {
		t.Fatalf("结果落库后等待设备应转成功：%+v", after)
	}
	if after.Devices[0].ItemCount != 2 {
		t.Fatalf("等待转成功应带新结果条目数：%+v", after.Devices[0])
	}
	if after.NeedsRefresh() {
		t.Fatal("结果送达后不应再刷新")
	}
}

// TestRoundSnapshotRefreshDoesNotOverwriteNewerConclusion 复现两路快照并发
// 刷新的竞态：先读到失败结论的一路若后写回，不能把另一路已写入的成功改回
// 失败。做法是让第一路刷新的存储关闭函数阻塞（此时它已完成全部读库、尚
// 未写回），期间落成功结果并让第二路刷新先写回成功，再放行第一路；写回
// 前逐台检查设备仍是等待状态，旧失败结论因此被拦下。
func TestRoundSnapshotRefreshDoesNotOverwriteNewerConclusion(t *testing.T) {
	now := time.Unix(1770000000, 0)
	manager, st := newRoundFixture(t, now, "客户端采集设备")
	profileID, err := st.AddProfile("采集执行客户端")
	if err != nil {
		t.Fatal(err)
	}
	servers, err := st.FullServersForDevice("客户端采集设备")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantServers(profileID, []string{servers[0].ID}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AddCacheToken("mini6", profileID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSoftwareCollectionCollector("客户端采集设备", "mini6", "", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	manager.Collect = func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
		return &CollectionReport{DeviceName: request.DeviceName}, nil
	}

	round, err := manager.Start("", CLISource())
	if err != nil {
		t.Fatal(err)
	}
	waitRoundLocalDone(t, round)

	// 包装管理器的打开存储函数：包装后的第一次打开（即第一路刷新）返回的
	// 关闭函数先宣告「读库已完成」，再阻塞等待放行；关闭函数在全部读库之
	// 后、写回之前被调用，所以阻塞期间第一路已读到结论、尚未写回。之后的
	// 打开不再包装。
	innerOpen := manager.OpenStore
	firstReadDone := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstOpenOnly sync.Once
	manager.OpenStore = func() (*store.Store, func(), error) {
		opened, closeOpened, openErr := innerOpen()
		if openErr != nil {
			return nil, nil, openErr
		}
		blockOnClose := false
		firstOpenOnly.Do(func() { blockOnClose = true })
		if !blockOnClose {
			return opened, closeOpened, nil
		}
		return opened, func() {
			close(firstReadDone)
			<-releaseFirst
			closeOpened()
		}, nil
	}

	// 第一路刷新启动前先落失败结论：第一路读库会读到它并决定转失败。
	st.NowFn = func() time.Time { return now.Add(time.Minute) }
	if err := st.RecordSoftwareCollectionFailure(
		"客户端采集设备", "客户端实例连接设备失败：端口不通", servers[0].ID, false, store.CLISource(),
	); err != nil {
		t.Fatal(err)
	}

	// 锁内拷贝一份当前设备状态（等待客户端实例）；刷新不修改传入的切
	// 片，两路刷新共用这份拷贝。
	round.mu.Lock()
	devices := append([]RoundDeviceStatus(nil), round.devices...)
	round.mu.Unlock()

	firstFinished := make(chan struct{})
	go func() {
		defer close(firstFinished)
		round.refreshWaitingDevices(devices)
	}()
	// 等到第一路已读到失败结论、卡在写回前。
	<-firstReadDone

	// 落更晚的成功结论，再让第二路刷新先写回：它读库见成功，把设备写回
	// 成功并带本次条目数。
	st.NowFn = func() time.Time { return now.Add(2 * time.Minute) }
	if err := st.ReplaceSoftwareObservedItems("客户端采集设备", store.SoftwareObservedWrite{
		Items: []models.SoftwareObservedItem{
			{Category: CategoryServiceProgram, Name: "nginx", Version: "1.25.3"},
			{Category: CategorySystemPackage, Name: "openssl", Version: "3.0.2"},
		},
		ServerID: servers[0].ID, CommandSetVersion: POSIXCommandSetVersion, SystemType: "ubuntu",
	}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	round.refreshWaitingDevices(devices)
	secondSnapshot := round.Snapshot()
	if secondSnapshot.Succeeded != 1 || secondSnapshot.Failed != 0 {
		t.Fatalf("第二路写回成功后整轮统计 = %+v", secondSnapshot)
	}
	for _, device := range secondSnapshot.Devices {
		if device.DeviceName == "客户端采集设备" &&
			(device.State != RoundDeviceSucceeded || device.ItemCount != 2) {
			t.Fatalf("第二路写回后设备应成功并带 2 条：%+v", device)
		}
	}

	// 放行第一路并等它结束：它读到的是旧失败结论，写回时设备已不是等待
	// 状态，守卫应拦下旧结论，不覆盖新成功。
	close(releaseFirst)
	<-firstFinished

	final := round.Snapshot()
	if final.Succeeded != 1 || final.Failed != 0 {
		t.Fatalf("旧失败结论不应覆盖新成功，整轮统计 = %+v", final)
	}
	for _, device := range final.Devices {
		if device.DeviceName == "客户端采集设备" &&
			(device.State != RoundDeviceSucceeded || device.ItemCount != 2 || device.Err != "") {
			t.Fatalf("第一路写回后设备应仍为成功且无失败原因：%+v", device)
		}
	}
}

// TestRoundClientResultInSameSecondStillCounts 验证客户端实例结果在本轮开
// 始的同一秒内落库时也算本轮结果：存储按秒存采集结果时间，轮次开始时刻
// 同样截到秒，刷新按「结果落库时刻不早于开始时刻」比较，同一秒内送达的
// 结果不会因毫秒差被漏掉。
func TestRoundClientResultInSameSecondStillCounts(t *testing.T) {
	now := time.Unix(1770000000, 0)
	manager, st := newRoundFixture(t, now, "客户端采集设备")
	profileID, err := st.AddProfile("采集执行客户端")
	if err != nil {
		t.Fatal(err)
	}
	servers, err := st.FullServersForDevice("客户端采集设备")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantServers(profileID, []string{servers[0].ID}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AddCacheToken("mini6", profileID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSoftwareCollectionCollector("客户端采集设备", "mini6", "", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	manager.Collect = func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
		return &CollectionReport{DeviceName: request.DeviceName}, nil
	}

	round, err := manager.Start("", CLISource())
	if err != nil {
		t.Fatal(err)
	}
	waitRoundLocalDone(t, round)

	// 结果在本轮开始的同一秒内、更晚的毫秒时刻落库：存储按秒存，落库时
	// 刻与开始时刻同为一秒。
	st.NowFn = func() time.Time { return now.Add(500 * time.Millisecond) }
	if err := st.ReplaceSoftwareObservedItems("客户端采集设备", store.SoftwareObservedWrite{
		Items: []models.SoftwareObservedItem{
			{Category: CategoryServiceProgram, Name: "nginx", Version: "1.25.3"},
			{Category: CategorySystemPackage, Name: "openssl", Version: "3.0.2"},
		},
		ServerID: servers[0].ID, CommandSetVersion: POSIXCommandSetVersion, SystemType: "ubuntu",
	}, store.CLISource()); err != nil {
		t.Fatal(err)
	}

	snapshot := round.Snapshot()
	if snapshot.WaitingClient != 0 || snapshot.Succeeded != 1 {
		t.Fatalf("同一秒内落库的结果也应算本轮结果，整轮统计 = %+v", snapshot)
	}
	for _, device := range snapshot.Devices {
		if device.DeviceName == "客户端采集设备" &&
			(device.State != RoundDeviceSucceeded || device.ItemCount != 2) {
			t.Fatalf("等待设备应转成功并带 2 条：%+v", device)
		}
	}
}

// TestRoundManagerIgnoresCancelledRequestContext 验证发起轮次的网页请求被
// 取消（浏览器提交后立刻断开）不影响轮次：Start 不接收请求上下文，轮次用
// 管理器的根上下文执行到结束。
func TestRoundManagerIgnoresCancelledRequestContext(t *testing.T) {
	now := time.Unix(1770000000, 0)
	manager, _ := newRoundFixture(t, now, "工作站")
	rootCtx, stopRoot := context.WithCancel(context.Background())
	defer stopRoot()
	manager.Context = rootCtx
	manager.Collect = func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
		return &CollectionReport{DeviceName: request.DeviceName, ItemCounts: map[models.SoftwareCategory]int{
			CategoryServiceProgram: 2,
		}}, nil
	}

	// 模拟网页请求在提交后立刻断开：请求上下文已取消；轮次发起不使用它。
	requestCtx, disconnect := context.WithCancel(context.Background())
	disconnect()
	if requestCtx.Err() == nil {
		t.Fatal("前置条件：请求上下文应已取消")
	}

	round, err := manager.Start("", WebUISource("198.51.100.9"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := waitRoundLocalDone(t, round)
	if snapshot.Succeeded != 1 || snapshot.Failed != 0 {
		t.Fatalf("请求上下文已取消，轮次应照样完成，整轮统计 = %+v", snapshot)
	}
}

// TestRoundManagerSharesDeviceLocksWithScheduler 验证轮次与每日定时采集共
// 享每设备互斥，不并发重复采集同一台设备。
func TestRoundManagerSharesDeviceLocksWithScheduler(t *testing.T) {
	now := time.Unix(1770000000, 0)
	manager, st := newRoundFixture(t, now, "工作站")
	collectSuccessAtTime(t, st, "工作站", now.Add(-25*time.Hour))
	locks := NewDeviceCollectionLocks()
	manager.DeviceLocks = locks

	var overlaps atomic.Int64
	var roundCollecting atomic.Bool
	inRound := make(chan struct{})
	roundDone := make(chan struct{})
	manager.Collect = func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
		overlaps.Add(1)
		roundCollecting.Store(true)
		close(inRound)
		<-roundDone
		roundCollecting.Store(false)
		return &CollectionReport{DeviceName: request.DeviceName}, nil
	}
	scheduler := &Scheduler{
		Store: st, Now: manager.Now, DeviceLocks: locks,
		Collect: func(_ context.Context, request CollectRequest) (*CollectionReport, error) {
			if roundCollecting.Load() {
				t.Error("调度器不应在轮次采集同一台设备时并发采集")
			}
			return &CollectionReport{DeviceName: request.DeviceName}, nil
		},
	}

	if _, err := manager.Start("", CLISource()); err != nil {
		t.Fatal(err)
	}
	<-inRound
	// 轮次持有「工作站」期间调度轮执行：到期设备应等待锁而不是并发采集。
	schedulerDone := make(chan struct{})
	go func() {
		defer close(schedulerDone)
		if _, err := scheduler.ExecuteRound(context.Background()); err != nil {
			t.Errorf("调度轮执行失败：%v", err)
		}
	}()
	time.Sleep(50 * time.Millisecond)
	close(roundDone)
	<-schedulerDone
	waitRoundLocalDone(t, manager.Current())
	if got := overlaps.Load(); got != 1 {
		t.Fatalf("工作站应只被采集一次，实际 %d 次", got)
	}
}
