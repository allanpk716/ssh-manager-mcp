package netdetect

import (
	"context"
	"crypto/rand"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

// newNetDetectTestStore 建一个只放在临时目录里的测试存储。
func newNetDetectTestStore(t *testing.T) *store.Store {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("生成测试主密钥失败：%v", err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "netdetect.db"), key)
	if err != nil {
		t.Fatalf("打开测试存储失败：%v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// addDetectServer 建设备与一台服务器条目，返回设备与条目。
func addDetectServer(t *testing.T, st *store.Store, deviceName, serverName string, shell models.ShellType) (*models.Device, *models.Server) {
	t.Helper()
	device, err := st.GetDevice(deviceName)
	if err != nil {
		device, err = st.AddDevice(deviceName, "", "")
		if err != nil {
			t.Fatalf("登记设备 %s 失败：%v", deviceName, err)
		}
	}
	server := &models.Server{
		Name: serverName, Host: "192.0.2.10", Port: 22, User: "root",
		DeviceID: device.ID, ShellType: shell,
	}
	id, err := st.AddServer(server)
	if err != nil {
		t.Fatalf("登记服务器条目 %s 失败：%v", serverName, err)
	}
	server.ID = id
	return device, server
}

// vmhostLinuxOutput 是 PVE 宿主的真实命令输出样例。
func vmhostLinuxOutput() string {
	return wrapSections(
		[2]string{sectionIPAddr, strings.Join([]string{
			"2: vmbr0    inet 172.26.200.47/24 brd 172.26.200.255 scope global vmbr0\\ ...",
			"7: vmbr1    inet 10.80.80.1/24 brd 10.80.80.255 scope global vmbr1\\ ...",
			"11: wt0    inet 100.90.212.206/16 brd 100.90.255.255 scope global wt0\\ ...",
		}, "\n")},
		[2]string{sectionIPRoute, "default via 172.26.200.1 dev vmbr0 proto static "},
		[2]string{sectionIPNeigh, "172.26.200.1 dev vmbr0 lladdr 02:00:5e:3b:49:76 REACHABLE "},
	)
}

func TestDetectorRunFallsBackToNextServerEntry(t *testing.T) {
	st := newNetDetectTestStore(t)
	device, _ := addDetectServer(t, st, "vmhost", "vmhost-a", models.ShellPOSIX)
	_, second := addDetectServer(t, st, "vmhost", "vmhost-b", models.ShellPOSIX)
	detector := &Detector{
		Store: st,
		RemoteRun: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			if server.Name == "vmhost-a" {
				return "", fmt.Errorf("连接失败：握手超时")
			}
			return vmhostLinuxOutput(), nil
		},
		LocalRun:    noLocalDetectOutput,
		LocalDevice: func() (*models.Device, error) { return nil, nil },
	}
	results, err := detector.Run(context.Background(), nil)
	if err != nil {
		t.Fatalf("Run 出错：%v", err)
	}
	if len(results) != 1 {
		t.Fatalf("结果数量 = %d，想要 1（按设备去重）", len(results))
	}
	result := results[0]
	if result.DeviceID != device.ID || result.DeviceName != "vmhost" {
		t.Fatalf("结果设备 = %s/%s", result.DeviceID, result.DeviceName)
	}
	if result.Status != DetectIdentified {
		t.Fatalf("状态 = %q，原因 = %q", result.Status, result.Reason)
	}
	if result.ServerID != second.ID || result.ServerName != "vmhost-b" {
		t.Fatalf("实际使用的服务器条目 = %s/%s，想要 vmhost-b", result.ServerID, result.ServerName)
	}
	if result.DefaultGateway != "172.26.200.1" || result.DefaultGatewayInterface != "vmbr0" {
		t.Errorf("默认路由 = %q/%q", result.DefaultGateway, result.DefaultGatewayInterface)
	}
	if result.DefaultGatewayMAC != "02:00:5e:3b:49:76" {
		t.Errorf("网关硬件地址 = %q", result.DefaultGatewayMAC)
	}
}

func TestDetectorRunReportsUnreachableWithPlainReason(t *testing.T) {
	st := newNetDetectTestStore(t)
	addDetectServer(t, st, "desk-mac", "desk-mac-a", models.ShellPOSIX)
	addDetectServer(t, st, "desk-mac", "desk-mac-b", models.ShellPOSIX)
	detector := &Detector{
		Store: st,
		RemoteRun: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			if server.Name == "desk-mac-a" {
				return "", fmt.Errorf("连接失败：网络不可达")
			}
			return "", fmt.Errorf("连接失败：认证被拒绝")
		},
		LocalRun:    noLocalDetectOutput,
		LocalDevice: func() (*models.Device, error) { return nil, nil },
	}
	results, err := detector.Run(context.Background(), nil)
	if err != nil {
		t.Fatalf("Run 出错：%v", err)
	}
	if len(results) != 1 || results[0].Status != DetectUnreachable {
		t.Fatalf("结果 = %+v", results)
	}
	reason := results[0].Reason
	for _, want := range []string{"desk-mac-a", "desk-mac-b", "网络不可达", "认证被拒绝"} {
		if !strings.Contains(reason, want) {
			t.Errorf("连不上原因 %q 缺少 %q", reason, want)
		}
	}
	for _, forbidden := range []string{"全部服务器条目都连不上", "服务器条目 ", "连接失败："} {
		if strings.Contains(reason, forbidden) {
			t.Errorf("连不上原因 %q 不应包含重复前缀 %q", reason, forbidden)
		}
	}
}

func TestDetectorRunReportsSingleLoginFailureWithoutRepeatedPrefix(t *testing.T) {
	st := newNetDetectTestStore(t)
	addDetectServer(t, st, "desk-mac", "desk-mac-a", models.ShellPOSIX)
	detector := &Detector{
		Store: st,
		RemoteRun: func(context.Context, *models.Server, models.ShellType, string) (string, error) {
			return "", fmt.Errorf("连接失败：超时")
		},
		LocalRun:    noLocalDetectOutput,
		LocalDevice: func() (*models.Device, error) { return nil, nil },
	}
	results, err := detector.Run(context.Background(), nil)
	if err != nil {
		t.Fatalf("Run 出错：%v", err)
	}
	if len(results) != 1 || results[0].Status != DetectUnreachable {
		t.Fatalf("结果 = %+v", results)
	}
	if results[0].Reason != "超时" {
		t.Fatalf("只有一个登录条目时原因 = %q，想要 %q", results[0].Reason, "超时")
	}
}

func TestDetectorRunMarksUnreadableWhenOutputHasNoAddresses(t *testing.T) {
	st := newNetDetectTestStore(t)
	addDetectServer(t, st, "broken", "broken-a", models.ShellPOSIX)
	detector := &Detector{
		Store: st,
		RemoteRun: func(context.Context, *models.Server, models.ShellType, string) (string, error) {
			return "hello world", nil
		},
		LocalRun:    noLocalDetectOutput,
		LocalDevice: func() (*models.Device, error) { return nil, nil },
	}
	results, _ := detector.Run(context.Background(), nil)
	if len(results) != 1 || results[0].Status != DetectUnreadable {
		t.Fatalf("结果 = %+v", results)
	}
	if !strings.Contains(results[0].Reason, "没有读出任何可用的网卡地址") {
		t.Errorf("读不出原因 = %q", results[0].Reason)
	}
}

func TestDetectorRunLocalDeviceSkipsSSH(t *testing.T) {
	st := newNetDetectTestStore(t)
	device, _ := addDetectServer(t, st, "desk-mac", "desk-mac-a", models.ShellPOSIX)
	macOutput := wrapSections(
		[2]string{sectionIfconfig, strings.Join([]string{
			"en0: flags=8863<UP,BROADCAST,SMART,RUNNING,SIMPLEX,MULTICAST> mtu 1500",
			"\tinet 192.168.60.137 netmask 0xffffff00 broadcast 192.168.60.255",
			"utun8: flags=8051<UP,POINTOPOINT,RUNNING,MULTICAST> mtu 1380",
			"\tinet 100.90.176.28 --> 100.90.176.28 netmask 0xff000000",
		}, "\n")},
		[2]string{sectionRoute, "default            192.168.60.1       UGSc              en0"},
		[2]string{sectionArp, "? (192.168.60.1) at 2:0:5e:5:0:39 on en0 ifscope [ethernet]"},
	)
	var remoteCalled bool
	detector := &Detector{
		Store: st,
		RemoteRun: func(context.Context, *models.Server, models.ShellType, string) (string, error) {
			remoteCalled = true
			return "", fmt.Errorf("不应登录本机")
		},
		LocalRun:    func(context.Context) (string, error) { return macOutput, nil },
		LocalDevice: func() (*models.Device, error) { return device, nil },
	}
	results, _ := detector.Run(context.Background(), nil)
	if remoteCalled {
		t.Fatal("本机设备不应走 SSH")
	}
	if len(results) != 1 || !results[0].Local || results[0].Status != DetectIdentified {
		t.Fatalf("本机结果 = %+v", results)
	}
	if results[0].DefaultGatewayMAC != "02:00:5e:05:00:39" {
		t.Errorf("本机网关硬件地址 = %q", results[0].DefaultGatewayMAC)
	}
}

func TestDetectorRunRespectsPerMachineTimeout(t *testing.T) {
	st := newNetDetectTestStore(t)
	addDetectServer(t, st, "slow", "slow-a", models.ShellPOSIX)
	addDetectServer(t, st, "slow", "slow-b", models.ShellPOSIX)
	detector := &Detector{
		Store:   st,
		Timeout: 40 * time.Millisecond,
		RemoteRun: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			select {
			case <-time.After(200 * time.Millisecond):
				return vmhostLinuxOutput(), nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		},
		LocalRun:    noLocalDetectOutput,
		LocalDevice: func() (*models.Device, error) { return nil, nil },
	}
	results, _ := detector.Run(context.Background(), nil)
	if len(results) != 1 || results[0].Status != DetectUnreachable {
		t.Fatalf("结果 = %+v", results)
	}
	if !strings.Contains(results[0].Reason, "还没识别完成") {
		t.Errorf("超时原因 = %q", results[0].Reason)
	}
}

func TestDetectorRunLimitsConcurrencyAndSendsProgress(t *testing.T) {
	st := newNetDetectTestStore(t)
	for index := 0; index < 12; index++ {
		addDetectServer(t, st, fmt.Sprintf("machine-%02d", index), fmt.Sprintf("entry-%02d", index), models.ShellPOSIX)
	}
	var (
		mutex   sync.Mutex
		current int
		maximum int
	)
	var events []ProgressEvent
	var progressMutex sync.Mutex
	detector := &Detector{
		Store: st,
		RemoteRun: func(ctx context.Context, server *models.Server, shell models.ShellType, command string) (string, error) {
			mutex.Lock()
			current++
			if current > maximum {
				maximum = current
			}
			mutex.Unlock()
			time.Sleep(30 * time.Millisecond)
			mutex.Lock()
			current--
			mutex.Unlock()
			return vmhostLinuxOutput(), nil
		},
		LocalRun:    noLocalDetectOutput,
		LocalDevice: func() (*models.Device, error) { return nil, nil },
		Progress: func(event ProgressEvent) {
			progressMutex.Lock()
			events = append(events, event)
			progressMutex.Unlock()
		},
	}
	results, err := detector.Run(context.Background(), nil)
	if err != nil {
		t.Fatalf("Run 出错：%v", err)
	}
	if len(results) != 12 {
		t.Fatalf("结果数量 = %d，想要 12", len(results))
	}
	if maximum > DefaultDetectConcurrency {
		t.Errorf("并发峰值 = %d，超过上限 %d", maximum, DefaultDetectConcurrency)
	}
	if maximum < 2 {
		t.Errorf("并发峰值 = %d，应至少有两台机器同时识别", maximum)
	}
	if len(events) == 0 {
		t.Fatal("没有收到进度回调")
	}
	first := events[0]
	if first.Total != 12 || first.Completed != 0 || !strings.Contains(first.Message, "开始识别") {
		t.Errorf("第一条进度 = %+v", first)
	}
	last := events[len(events)-1]
	if last.Completed != 12 || !strings.Contains(last.Message, "识别完成") {
		t.Errorf("最后一条进度 = %+v", last)
	}
}

func TestDetectorRunFiltersByServerIDs(t *testing.T) {
	st := newNetDetectTestStore(t)
	addDetectServer(t, st, "alpha", "alpha-a", models.ShellPOSIX)
	_, beta := addDetectServer(t, st, "beta", "beta-a", models.ShellPOSIX)
	detector := &Detector{
		Store: st,
		RemoteRun: func(context.Context, *models.Server, models.ShellType, string) (string, error) {
			return vmhostLinuxOutput(), nil
		},
		LocalRun:    noLocalDetectOutput,
		LocalDevice: func() (*models.Device, error) { return nil, nil },
	}
	results, err := detector.Run(context.Background(), []string{beta.ID})
	if err != nil {
		t.Fatalf("Run 出错：%v", err)
	}
	if len(results) != 1 || results[0].DeviceName != "beta" {
		t.Fatalf("过滤结果 = %+v", results)
	}
}

func TestDetectorDefaultRemoteRunRequiresCredential(t *testing.T) {
	st := newNetDetectTestStore(t)
	_, server := addDetectServer(t, st, "nocred", "nocred-a", models.ShellPOSIX)
	detector := &Detector{Store: st}
	_, err := detector.defaultRemoteRun(context.Background(), server, models.ShellPOSIX, "true")
	if err == nil {
		t.Fatal("没有已保存登录信息时应返回错误")
	}
	if !strings.Contains(err.Error(), "没有可用的登录信息") {
		t.Errorf("错误 = %q，应说明没有已保存登录信息", err)
	}
}
