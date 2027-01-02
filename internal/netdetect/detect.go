package netdetect

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"ssh-manager-mcp/internal/dialdevice"
	"ssh-manager-mcp/internal/dialplan"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/sshbroker"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/vault"
)

// 固定执行限制来自设计决定：最多 5 台机器并发识别，每台机器总时限 20
// 秒，单台输出上限 256 KiB（网络工具输出远小于这个值，防御异常机器刷屏）。
const (
	DefaultDetectConcurrency = 5
	DefaultDetectTimeout     = 20 * time.Second
	MaxDetectOutputBytes     = int64(256 * 1024)

	// LocalDeviceSuggestionID 是本机还没有关联设备时，本次识别里临时代表
	// 这台电脑的设备标识符，也是「把本机加进机器地图」建议的标识符。
	LocalDeviceSuggestionID = "create-local-device"
)

// RemoteRunFunc 是在一台受管服务器上执行固定识别命令的可替换注入点。
// 返回值是命令的标准输出；生产实现按服务器条目解析凭据、经统一拨号入
// 口连接并执行。
type RemoteRunFunc func(
	ctx context.Context,
	server *models.Server,
	shell models.ShellType,
	command string,
) (string, error)

// RemoteRunOutput 是一次远端识别执行的结果：固定识别命令的输出，以及
// 这次登录实际使用的地址。LoginAddress 必须来自拨号结果，不能按登记
// 内容猜测；测试注入旧形态的 RemoteRun 时它为空。
type RemoteRunOutput struct {
	Output       string
	LoginAddress string
}

// RemoteRunWithResultFunc 是能同时返回登录地址的远端识别执行注入点。
// 生产实现从统一拨号入口的结构化结果里取出成功地址。
type RemoteRunWithResultFunc func(
	ctx context.Context,
	server *models.Server,
	shell models.ShellType,
	command string,
) (RemoteRunOutput, error)

// LocalRunFunc 是在本机执行固定识别命令的可替换注入点。本机不走 SSH，
// 生产实现按本机操作系统选择同样的固定命令并直接运行。
type LocalRunFunc func(ctx context.Context) (string, error)

// LocalDeviceFunc 解析运行 sshmgr 的这台机器对应的拓扑设备；默认实现使
// 用 dialdevice.Current。返回 nil 表示本机没有登记设备，识别时跳过本机。
type LocalDeviceFunc func() (*models.Device, error)

// Detector 是网络地址识别执行器。Store 必须提供；RemoteRun、LocalRun 与
// LocalDevice 为空时使用生产实现，测试可以注入固定输出。
type Detector struct {
	Store    *store.Store
	Instance string

	RemoteRun RemoteRunFunc
	// RemoteRunWithResult 优先于 RemoteRun；为空时由 RemoteRun 包装，
	// 两者都为空时使用生产实现。
	RemoteRunWithResult RemoteRunWithResultFunc
	LocalRun            LocalRunFunc
	LocalDevice         LocalDeviceFunc
	// LocalLabel 是这台电脑在界面上的称呼；空值按「这台电脑」处理。
	LocalLabel string
	// Hostname 取运行 sshmgr 的计算机名；空值时使用 os.Hostname。
	Hostname func() string

	Concurrency    int
	Timeout        time.Duration
	MaxOutputBytes int64
	Progress       func(ProgressEvent)
}

// detectJob 是一台设备的一次识别任务。同一台设备的多个服务器条目按名字
// 排序，依次尝试，一个条目连不上再试下一个。
type detectJob struct {
	device  *models.Device
	servers []*models.Server
	local   bool
	// localUnregistered 表示本机还没有关联设备，这次识别临时代表这台
	// 电脑本身。
	localUnregistered bool
}

// Run 识别每台机器的网络地址。serverIDs 为空时识别全部有服务器条目的设
// 备；指定时按服务器条目标识符或名字过滤，并仍按设备去重。本机登记的设
// 备不走 SSH，直接在本地执行同样的固定命令。一台机器失败不影响其他机
// 器；全部结束后统一返回结果。
func (d *Detector) Run(ctx context.Context, serverIDs []string) ([]DetectResult, error) {
	if d == nil || d.Store == nil {
		return nil, fmt.Errorf("网络识别执行器没有绑定存储")
	}
	jobs, err := d.jobs(serverIDs)
	if err != nil {
		return nil, err
	}
	virtualRanges, err := registeredVirtualRanges(d.Store)
	if err != nil {
		return nil, err
	}
	var localResults []DetectResult
	remoteJobs := make([]detectJob, 0, len(jobs))
	for _, job := range jobs {
		if !job.localUnregistered {
			remoteJobs = append(remoteJobs, job)
			continue
		}
		// 本机还没有关联设备时先识别本机；网卡全是忽略类型或识别失败
		// 时不把临时结果带进建议，也不显示成连不上的机器。
		result := d.runJob(ctx, job, virtualRanges)
		if result.Status == DetectIdentified {
			localResults = append(localResults, result)
		}
	}
	jobs = remoteJobs
	totalJobs := len(localResults) + len(jobs)
	if totalJobs == 0 {
		return []DetectResult{}, nil
	}
	d.progress(ProgressEvent{
		Stage: StageDetect, Total: totalJobs, Completed: 0,
		Message: fmt.Sprintf("开始识别：共 %d 台机器", totalJobs),
	})

	concurrency := d.Concurrency
	if concurrency <= 0 {
		concurrency = DefaultDetectConcurrency
	}
	if concurrency > len(jobs) {
		concurrency = len(jobs)
	}
	results := make([]DetectResult, totalJobs)
	copy(results, localResults)
	var (
		mutex     sync.Mutex
		completed = len(localResults)
		wg        sync.WaitGroup
	)
	queue := make(chan int)
	for worker := 0; worker < concurrency; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range queue {
				result := d.runJob(ctx, jobs[index], virtualRanges)
				mutex.Lock()
				results[len(localResults)+index] = result
				completed++
				event := ProgressEvent{
					Stage: StageDetect, Total: totalJobs, Completed: completed,
					DeviceName: result.DeviceName,
					Message:    fmt.Sprintf("已识别 %d/%d 台机器：%s", completed, totalJobs, result.DeviceName),
				}
				if result.Status != DetectIdentified {
					reason, _ := ClassifyDetectReason(result.Reason)
					event.Message = fmt.Sprintf("已处理 %d/%d 台机器：%s（%s）", completed, totalJobs, result.DeviceName, reason)
				}
				d.progressLocked(event)
				mutex.Unlock()
			}
		}()
	}
	// 投递任务不监听取消：取消发生时，每台机器的子上下文带着取消原因快速
	// 失败，队列仍会被消费完，避免留下等待通道的常驻协程。
	go func() {
		defer close(queue)
		for index := range jobs {
			queue <- index
		}
	}()
	wg.Wait()
	d.progress(ProgressEvent{
		Stage: StageDetect, Total: totalJobs, Completed: totalJobs,
		Message: fmt.Sprintf("识别完成：共 %d 台机器", totalJobs),
	})
	return results, nil
}

// jobs 把服务器条目按设备归并，并把本机设备改为本地执行任务。
func (d *Detector) jobs(serverIDs []string) ([]detectJob, error) {
	servers, err := d.Store.ListServers()
	if err != nil {
		return nil, fmt.Errorf("读取服务器条目失败：%w", err)
	}
	filtered := filterServers(servers, serverIDs)
	devices, err := d.Store.ListDevices(store.DeviceFilter{})
	if err != nil {
		return nil, fmt.Errorf("读取设备列表失败：%w", err)
	}
	byID := make(map[string]*models.Device, len(devices))
	for _, device := range devices {
		byID[device.ID] = device
	}
	entriesByDevice := make(map[string][]*models.Server)
	for _, server := range filtered {
		if server.DeviceID == "" {
			continue
		}
		if _, ok := byID[server.DeviceID]; !ok {
			continue
		}
		entriesByDevice[server.DeviceID] = append(entriesByDevice[server.DeviceID], server)
	}
	localDevice, err := d.localDevice()
	if err != nil {
		return nil, fmt.Errorf("解析本机设备失败：%w", err)
	}
	var jobs []detectJob
	for _, device := range devices {
		serversForDevice := entriesByDevice[device.ID]
		isLocal := localDevice != nil && localDevice.ID == device.ID
		if len(serversForDevice) == 0 && !isLocal {
			continue
		}
		sort.Slice(serversForDevice, func(i, j int) bool { return serversForDevice[i].Name < serversForDevice[j].Name })
		jobs = append(jobs, detectJob{device: device, servers: serversForDevice, local: isLocal})
	}
	if localDevice == nil {
		// 本机还没有关联设备时也识别本机网卡，交给建议阶段判断是否要
		// 把它加进机器地图。
		jobs = append(jobs, detectJob{
			device: &models.Device{ID: LocalDeviceSuggestionID, Name: d.computerName()},
			local:  true, localUnregistered: true,
		})
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].device.Name < jobs[j].device.Name })
	return jobs, nil
}

// filterServers 按服务器条目标识符或名字过滤；空过滤条件返回全部条目。
func filterServers(servers []*models.Server, serverIDs []string) []*models.Server {
	if len(serverIDs) == 0 {
		return servers
	}
	wanted := make(map[string]bool, len(serverIDs))
	for _, id := range serverIDs {
		wanted[strings.TrimSpace(id)] = true
	}
	var out []*models.Server
	for _, server := range servers {
		if wanted[server.ID] || wanted[server.Name] {
			out = append(out, server)
		}
	}
	return out
}

// runJob 识别一台设备。本机任务直接执行固定命令；远端任务依次尝试这台
// 设备的服务器条目，直到一个条目成功读出网络信息。
func (d *Detector) runJob(ctx context.Context, job detectJob, virtualRanges []netip.Prefix) DetectResult {
	result := DetectResult{
		DeviceID: job.device.ID, DeviceName: job.device.Name, Local: job.local,
		LocalUnregistered: job.localUnregistered,
	}
	if job.local {
		result.LocalLabel = d.localLabel()
		output, err := d.localRun()(ctx)
		if err != nil {
			result.Status = DetectUnreachable
			result.Reason = fmt.Sprintf("在本机执行识别命令失败：%v", err)
			return result
		}
		d.fillFromOutput(&result, models.ShellPOSIX, output, virtualRanges)
		return result
	}
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = DefaultDetectTimeout
	}
	machineCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var failures []loginFailure
	for _, server := range job.servers {
		if machineCtx.Err() != nil {
			break
		}
		shell := models.NormalizeShellType(string(server.ShellType))
		command, err := BuildDetectCommand(shell)
		if err != nil {
			failures = append(failures, loginFailure{serverName: server.Name, message: cleanLoginFailure(err)})
			continue
		}
		output, err := d.remoteRunWithResult()(machineCtx, server, shell, command)
		if err != nil {
			failures = append(failures, loginFailure{serverName: server.Name, message: cleanLoginFailure(err)})
			continue
		}
		result.ServerID = server.ID
		result.ServerName = server.Name
		result.LoginAddress = strings.TrimSpace(output.LoginAddress)
		d.fillFromOutput(&result, shell, output.Output, virtualRanges)
		return result
	}
	result.Status = DetectUnreachable
	if machineCtx.Err() != nil && errors.Is(machineCtx.Err(), context.DeadlineExceeded) {
		summary := formatLoginFailures(failures)
		if len(failures) == 0 {
			summary = "超时"
		}
		result.Reason = fmt.Sprintf("这台机器超过 %s 还没识别完成：%s", timeout, summary)
		return result
	}
	if ctx.Err() != nil {
		result.Reason = "识别被取消：" + ctx.Err().Error()
		return result
	}
	result.Reason = formatLoginFailures(failures)
	return result
}

// loginFailure 是一台机器上一个登录条目失败的原因。
type loginFailure struct {
	serverName string
	message    string
}

// cleanLoginFailure 去掉外层已经表达过的「连接失败：」前缀，只保留一层
// 原因。
func cleanLoginFailure(err error) string {
	if err == nil {
		return ""
	}
	message := strings.TrimSpace(err.Error())
	for strings.HasPrefix(message, "连接失败：") {
		message = strings.TrimSpace(strings.TrimPrefix(message, "连接失败："))
	}
	return strings.TrimSpace(message)
}

// formatLoginFailures 生成登录失败原因：只有一个登录条目时直接写原因，
// 有多个条目时才逐个列出条目名与原因。
func formatLoginFailures(failures []loginFailure) string {
	if len(failures) == 0 {
		return "没有可用的登录信息"
	}
	if len(failures) == 1 {
		return failures[0].message
	}
	parts := make([]string, 0, len(failures))
	for _, failure := range failures {
		parts = append(parts, failure.serverName+"："+failure.message)
	}
	return strings.Join(parts, "；")
}

// fillFromOutput 解析一次固定识别命令输出并填入识别结果。读出至少一个
// physical 或 virtual 地址算已识别；命令成功但没有可用地址算读不出网络
// 信息。
func (d *Detector) fillFromOutput(result *DetectResult, shell models.ShellType, output string, virtualRanges []netip.Prefix) {
	obs := ParseDetectOutput(shell, output)
	result.Addresses = ClassifyAddresses(obs, virtualRanges)
	result.DefaultGateway = obs.DefaultGateway
	result.DefaultGatewayInterface = obs.DefaultGatewayInterface
	result.GatewayMACs = obs.GatewayMACs
	if result.DefaultGateway != "" {
		result.DefaultGatewayMAC = obs.GatewayMACs[result.DefaultGateway]
	}
	result.Notes = append(result.Notes, obs.Notes...)
	usable := false
	for _, address := range result.Addresses {
		if address.Kind != AddressIgnored {
			usable = true
			break
		}
	}
	if usable {
		result.Status = DetectIdentified
		result.Reason = ""
		return
	}
	result.Status = DetectUnreadable
	result.Reason = "登录成功，但没有读出任何可用的网卡地址"
	if len(result.Notes) > 0 {
		result.Reason += "：" + strings.Join(result.Notes, "；")
	}
}

// progress 与 progressLocked 分别供无锁与已持锁路径发送进度回调；进度回
// 调在锁内串行调用，避免并发识别时输出交错。
func (d *Detector) progress(event ProgressEvent) {
	if d.Progress == nil {
		return
	}
	if event.At.IsZero() {
		event.At = time.Now()
	}
	d.Progress(event)
}

func (d *Detector) progressLocked(event ProgressEvent) {
	if d.Progress == nil {
		return
	}
	if event.At.IsZero() {
		event.At = time.Now()
	}
	d.Progress(event)
}

// remoteRun 返回注入或生产的远端执行函数。
func (d *Detector) remoteRun() RemoteRunFunc {
	if d.RemoteRun != nil {
		return d.RemoteRun
	}
	return func(
		ctx context.Context, server *models.Server, shell models.ShellType, command string,
	) (string, error) {
		output, err := d.defaultRemoteRun(ctx, server, shell, command)
		return output.Output, err
	}
}

// remoteRunWithResult 返回能带回登录地址的远端执行函数。
func (d *Detector) remoteRunWithResult() RemoteRunWithResultFunc {
	if d.RemoteRunWithResult != nil {
		return d.RemoteRunWithResult
	}
	if d.RemoteRun != nil {
		legacy := d.RemoteRun
		return func(
			ctx context.Context, server *models.Server, shell models.ShellType, command string,
		) (RemoteRunOutput, error) {
			output, err := legacy(ctx, server, shell, command)
			return RemoteRunOutput{Output: output}, err
		}
	}
	return d.defaultRemoteRun
}

// localRun 返回注入或生产的本机执行函数。
func (d *Detector) localRun() LocalRunFunc {
	if d.LocalRun != nil {
		return d.LocalRun
	}
	return d.defaultLocalRun
}

// localDevice 返回注入或生产的本机设备解析函数。
func (d *Detector) localDevice() (*models.Device, error) {
	if d.LocalDevice != nil {
		return d.LocalDevice()
	}
	resolved, err := dialdevice.Current(d.Store, d.Instance)
	if err != nil {
		return nil, err
	}
	return resolved.Device, nil
}

// localLabel 返回这台电脑在界面上的称呼。
func (d *Detector) localLabel() string {
	if label := strings.TrimSpace(d.LocalLabel); label != "" {
		return label
	}
	return "这台电脑"
}

// computerName 取运行 sshmgr 的计算机名，去掉 .local 等域名后缀。
func (d *Detector) computerName() string {
	raw := ""
	if d.Hostname != nil {
		raw = d.Hostname()
	} else {
		raw, _ = os.Hostname()
	}
	return cleanComputerName(raw)
}

// cleanComputerName 把系统给出的主机名整理成给使用者看的计算机名：去掉
// 第一个点及其后的域名后缀（例如 .local）；空值退回「电脑」。
func cleanComputerName(raw string) string {
	name := strings.TrimSpace(raw)
	name = strings.TrimSuffix(name, ".")
	if index := strings.Index(name, "."); index >= 0 {
		name = name[:index]
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return "电脑"
	}
	return name
}

// defaultRemoteRun 是生产环境的远端执行实现：解析服务器条目凭据、经统
// 一拨号入口连接、执行固定命令并取标准输出。没有已保存登录信息时直接
// 返回错误，不发起连接。登录地址取自统一拨号入口返回的成功地址。
func (d *Detector) defaultRemoteRun(
	ctx context.Context,
	server *models.Server,
	shell models.ShellType,
	command string,
) (RemoteRunOutput, error) {
	auth, err := vault.AuthForServer(d.Store, server)
	if err != nil {
		return RemoteRunOutput{}, fmt.Errorf("没有可用的登录信息：%w", err)
	}
	dialSource := dialplan.NewStoreSource(d.Store, d.Instance)
	client, dialResult, err := sshbroker.ConnectServerEntryWithResult(ctx, sshbroker.ServerDialRequest{
		Server: server, Auth: auth, HostKeys: d.Store,
		SuccessCache: dialSource, Topology: dialSource,
	})
	if err != nil {
		return RemoteRunOutput{}, fmt.Errorf("连接失败：%w", err)
	}
	defer client.Close()
	loginAddress := strings.TrimSpace(dialResult.SuccessAddress)
	deadline, hasDeadline := ctx.Deadline()
	if !hasDeadline {
		deadline = time.Now().Add(DefaultDetectTimeout)
	}
	maxBytes := d.MaxOutputBytes
	if maxBytes <= 0 {
		maxBytes = MaxDetectOutputBytes
	}
	execResult, err := client.Exec(ctx, command, time.Until(deadline), maxBytes)
	if execResult.TimedOut {
		return RemoteRunOutput{Output: execResult.Stdout, LoginAddress: loginAddress}, fmt.Errorf("识别命令执行超时")
	}
	if err != nil {
		return RemoteRunOutput{Output: execResult.Stdout, LoginAddress: loginAddress}, fmt.Errorf("执行识别命令失败：%w", err)
	}
	if execResult.Truncated {
		return RemoteRunOutput{Output: execResult.Stdout, LoginAddress: loginAddress}, fmt.Errorf("识别命令输出超过上限 %d 字节", maxBytes)
	}
	return RemoteRunOutput{Output: execResult.Stdout, LoginAddress: loginAddress}, nil
}

// defaultLocalRun 是生产环境的本机执行实现，按本机操作系统执行同样的固
// 定命令。
func (d *Detector) defaultLocalRun(ctx context.Context) (string, error) {
	program, args, err := BuildLocalDetectCommand(runtime.GOOS)
	if err != nil {
		return "", err
	}
	command := exec.CommandContext(ctx, program, args...)
	output, err := command.Output()
	if err != nil {
		if ctx.Err() != nil {
			return string(output), fmt.Errorf("本机识别被取消：%w", ctx.Err())
		}
		return string(output), fmt.Errorf("运行本机识别命令失败：%w", err)
	}
	return string(output), nil
}

// registeredVirtualRanges 读取已登记虚拟局域网的网段，供 utun 分类规则
// 使用；网段为空或非法时跳过。
func registeredVirtualRanges(st *store.Store) ([]netip.Prefix, error) {
	networks, err := st.ListNetworks(store.NetworkFilter{Type: models.NetworkVirtual})
	if err != nil {
		return nil, fmt.Errorf("读取虚拟局域网失败：%w", err)
	}
	var out []netip.Prefix
	for _, network := range networks {
		if network.NetworkRange == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(network.NetworkRange)
		if err != nil {
			continue
		}
		out = append(out, prefix.Masked())
	}
	return out, nil
}
