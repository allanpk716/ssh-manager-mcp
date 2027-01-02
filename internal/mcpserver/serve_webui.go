package mcpserver

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"ssh-manager-mcp/internal/access"
	"ssh-manager-mcp/internal/localaddr"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/ops"
	"ssh-manager-mcp/internal/secretmanage"
	"ssh-manager-mcp/internal/servermanage"
	"ssh-manager-mcp/internal/softwareinventory"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/vault"
	"ssh-manager-mcp/internal/webui"
	"ssh-manager-mcp/internal/webuiaccess"
	"ssh-manager-mcp/internal/webuiops"
	"ssh-manager-mcp/internal/webuipolicy"
	"ssh-manager-mcp/internal/webuisecrets"
	"ssh-manager-mcp/internal/webuiservers"
	"ssh-manager-mcp/internal/webuishares"
	"ssh-manager-mcp/internal/webuisoftwareinventory"
	"ssh-manager-mcp/internal/webuitopology"
)

// serveWebUIServerSource 直接读取权威端 vault 的服务器列表。
type serveWebUIServerSource struct {
	store *store.Store
}

func (s serveWebUIServerSource) Servers(string) ([]webui.ServerRow, error) {
	servers, err := s.store.ListServers()
	if err != nil {
		return nil, err
	}
	rows := make([]webui.ServerRow, 0, len(servers))
	for _, srv := range servers {
		rows = append(rows, webui.ServerRow{
			ID: srv.ID, Name: srv.Name, User: srv.User, Host: srv.Host, Port: srv.Port,
			NeedsAttention: models.ServerNeedsAttention(srv.CredentialID, srv.Role, srv.Tags),
		})
	}
	return rows, nil
}

// ServerList 返回带注意原因的服务器列表，供权威端服务器页过滤视图使用；
// 权威端直接读取本机 vault，忽略客户端实例名。
func (s serveWebUIServerSource) ServerList(_ string, attentionOnly bool) ([]webui.ServerListEntry, error) {
	return webuiservers.ListEntries(servermanage.New(s.store), attentionOnly)
}

// ServerDetail 返回一台服务器的详情；权威端忽略客户端实例名。
func (s serveWebUIServerSource) ServerDetail(_ string, identifier string) (*webui.ServerDetailView, error) {
	return webuiservers.DetailView(servermanage.New(s.store), identifier)
}

// webUIListenPlan 每次重算时读取拓扑虚拟局域网成员地址、本机网卡地址与
// serve.ui_listen 设置，交给纯推导函数得出本次监听集合。
func webUIListenPlan(st *store.Store, manualListen string) (webui.ListenPlan, error) {
	topologyAddresses, err := st.AllVirtualNetworkAddresses()
	if err != nil {
		return webui.ListenPlan{}, err
	}
	interfaceAddresses, err := localInterfaceAddresses()
	if err != nil {
		return webui.ListenPlan{}, err
	}
	return webui.DeriveListenAddresses(topologyAddresses, interfaceAddresses, manualListen)
}

func localInterfaceAddresses() ([]string, error) {
	interfaces, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(interfaces))
	for _, address := range interfaces {
		if ipNet, ok := address.(*net.IPNet); ok && ipNet.IP != nil {
			out = append(out, ipNet.IP.String())
		}
	}
	return out, nil
}

// servePortFromAddr 从主监听地址里取端口；解析失败或端口为 0 时返回 0，
// 由 Web UI 按默认端口兜底。
func servePortFromAddr(addr string) int {
	_, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || port > 65535 {
		return 0
	}
	return port
}

// serveJoinAddresses 汇总已登记的对外地址与本机网卡地址，供网页拼「加入
// 地址」。证书公钥指纹由调用方注入，页面层不读取证书文件。
func serveJoinAddresses(st *store.Store) ([]string, error) {
	value, ok, err := st.GetSetting(localaddr.PublicAddressesSettingKey)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, 8)
	if ok {
		registered, parseErr := localaddr.ParseRegisteredAddresses(value)
		if parseErr != nil {
			return nil, parseErr
		}
		for _, address := range registered {
			out = appendServeAddressOnce(out, address.Host)
		}
	}
	for _, address := range localaddr.NonLoopbackIPs() {
		out = appendServeAddressOnce(out, address.String())
	}
	if len(out) == 0 {
		out = append(out, "127.0.0.1")
	}
	return out, nil
}

func appendServeAddressOnce(addresses []string, address string) []string {
	for _, existing := range addresses {
		if strings.EqualFold(existing, address) {
			return addresses
		}
	}
	return append(addresses, address)
}

func serveListenLoopbackOnly(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	return host == "127.0.0.1" || strings.EqualFold(host, "localhost") || host == "::1"
}

// softwareCollectionDeviceLocks 是权威端进程内软件清单采集的每设备互斥，
// 每日定时采集与 Web UI 立即采集轮次共享，避免同一台设备被并发重复采集。
var softwareCollectionDeviceLocks = softwareinventory.NewDeviceCollectionLocks()

// startWebUIListenerManager 构造权威端 Web UI Handler 与监听管理者，并同步
// 执行第一次地址推导。绑定失败由管理者记录并重试，不阻断主监听。
func startWebUIListenerManager(ctx context.Context, st *store.Store, tlsCert, tlsKey, fingerprint, addr string, serveOpts ServeOpts) (*webUIListenerManager, error) {
	port, manualListen, err := ReadWebUIConfig(st)
	if err != nil {
		return nil, err
	}
	injectedListener := serveOpts.webUIListener
	if injectedListener != nil {
		if tcpAddress, ok := injectedListener.Addr().(*net.TCPAddr); ok {
			port = tcpAddress.Port
		}
	}
	loopbackPlan := webui.ListenPlan{Addresses: []string{"127.0.0.1"}, NeedsManualListen: true}
	plan, planErr := webUIListenPlan(st, manualListen)
	logStartup := func(format string, arguments ...any) {
		fmt.Fprintf(os.Stderr, "sshmgr serve: "+format+"\n", arguments...)
	}
	serveAddresses, addressesErr := serveJoinAddresses(st)
	if addressesErr != nil {
		logStartup("读取加入地址失败：%v", addressesErr)
	}
	if planErr != nil {
		logStartup("推导 Web UI 监听地址失败，先只监听 127.0.0.1：%v", planErr)
		plan = loopbackPlan
	}
	if injectedListener != nil {
		plan.Addresses = appendListenerAddressOnce(plan.Addresses, listenerPlanAddress(injectedListener))
	}
	opsManager := ops.NewWithSettingInputs(st, webUISettingInputs(serveOpts))
	updates := ops.NewUpdateService(ops.UpdateDependencies{Audit: opsManager.WriteUpdateAudit})
	openServeWebUIStore := func() (*store.Store, func(), error) {
		return st, func() {}, nil
	}
	restarts := ops.NewRestartService(ops.RestartDependencies{
		NewService: serveOpts.ServiceRestarterFactory,
		Audit:      opsManager.WriteRestartAudit,
	})
	remoteTasks := webuishares.RemoteTasksFromStoreWithContext(openServeWebUIStore, ctx)
	shareReachCheck := webuishares.ReachCheckerFromStore(openServeWebUIStore)
	// 采集轮次管理器与每日定时采集共享每设备互斥，随 serve 上下文退出。
	inventoryRounds := softwareinventory.NewRoundManager(openServeWebUIStore)
	inventoryRounds.DeviceLocks = softwareCollectionDeviceLocks
	inventoryRounds.Context = ctx
	inventoryRounds.Logf = func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "sshmgr serve: 软件清单采集轮次："+format+"\n", args...)
	}
	handler, control, err := webui.NewAuthority(webui.Config{
		Role: webui.RoleServer, Port: port,
		Servers:                serveWebUIServerSource{store: st},
		ServerWriter:           webuiservers.WriterFromManager(servermanage.New(st)),
		ServerConnectionTester: webuiservers.ConnectionTesterFromManagerWithContext(servermanage.New(st), ctx),
		Secrets:                webuisecrets.FromManager(secretmanage.New(st)),
		SecretsWriter:          webuisecrets.WriterFromManager(secretmanage.New(st)),
		CommandPolicy:          webuipolicy.FromStoreOpener(openServeWebUIStore),
		CommandPolicyWriter:    webuipolicy.WriterFromStoreOpener(openServeWebUIStore),
		Shares:                 webuishares.FromStore(openServeWebUIStore),
		SharesWriter:           webuishares.WriterFromStore(openServeWebUIStore),
		SharesRemoteTasks:      remoteTasks,
		SharesReachCheck:       shareReachCheck,
		ShareLatestReach:       remoteTasks,
		ShareLatestChecks:      remoteTasks,
		ShareUnmountRunner:     webuishares.UnmountTasksFromStoreWithContext(openServeWebUIStore, ctx),
		ShareRevokeRunner:      webuishares.RevokeTasksFromStoreWithContext(openServeWebUIStore, ctx),
		ShareReselectRunner:    webuishares.ReselectTasksFromStoreWithContext(openServeWebUIStore, ctx),
		ShareResidueRunner:     webuishares.ResidueTasksFromStoreWithContext(openServeWebUIStore, ctx, remoteTasks),
		SoftwareInventory:      webuisoftwareinventory.FromOpenerWithRoundManager(openServeWebUIStore, inventoryRounds),
		Topology:               webuitopology.FromStore(st),
		TopologyIssues:         webuitopology.IssuesFromData(),
		TopologyWriter:         webuitopology.WriterFromStore(st),
		TopologyRouteMeasure:   webuitopology.RouteMeasurerFromStore(st),
		TopologyOrganizer: webuitopology.NewOrganizer(webuitopology.OrganizerDeps{
			OpenStore:  openServeWebUIStore,
			Context:    ctx,
			LocalLabel: "这台中心机",
			Logf: func(format string, args ...any) {
				fmt.Fprintf(os.Stderr, "sshmgr serve: 机器地图自动整理："+format+"\n", args...)
			},
		}),
		Access: webuiaccess.FromManager(access.New(st, access.WithServeCertFingerprint(func() (string, error) {
			return fingerprint, nil
		}))),
		Ops:                    webuiops.FromManagerWithAuthorityUpdates(opsManager, updates, restarts),
		ServiceRestart:         webuiops.NewRestartStore(restarts),
		Auth:                   vault.NewWebUIAuthStore(st),
		CertificateFingerprint: fingerprint,
		AllowedHosts:           plan.Addresses,
		// 设备码拉取命令要指向权威端主监听（浏览器访问的是 Web UI 自己
		// 的端口），这里把主监听端口交给页面。
		ServePort:         servePortFromAddr(addr),
		ServeAddresses:    serveAddresses,
		ServeLoopbackOnly: serveListenLoopbackOnly(addr),
		ReverifyWindow:    endToEndReverifyWindow(),
		// 登录页在未设置管理密码时给出可复制的完整命令，需要当前程序
		// 的绝对路径与操作系统。
		InitializationOperatingSystem: runtime.GOOS,
		InitializationExecutablePath:  serveWebUIExecutablePath(),
	})
	if err != nil {
		return nil, err
	}
	firstPlan := true
	manager := NewWebUIListenerManager(WebUIListenerOptions{
		Port: port,
		Plan: func() (webui.ListenPlan, error) {
			_, currentManual, err := ReadWebUIConfig(st)
			if err != nil {
				return webui.ListenPlan{}, err
			}
			currentPlan, err := webUIListenPlan(st, currentManual)
			if err != nil && firstPlan {
				firstPlan = false
				return loopbackPlan, nil
			}
			firstPlan = false
			return currentPlan, err
		},
		InitialListener: injectedListener,
		Serve: func(listener net.Listener) error {
			server := &http.Server{Handler: handler}
			return server.ServeTLS(listener, tlsCert, tlsKey)
		},
		SetAllowedHosts: control.SetAllowedHosts,
		Log:             logStartup,
	})
	if _, err := manager.Sync(time.Now()); err != nil {
		_ = manager.Close()
		return nil, err
	}
	go func() {
		if err := manager.Run(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "sshmgr serve: web UI listener manager: %v\n", err)
		}
	}()
	return manager, nil
}

// serveWebUIExecutablePath 返回当前 sshmgr 的绝对路径；读不到时返回空串，
// 登录页会退回短命令。
func serveWebUIExecutablePath() string {
	executablePath, err := os.Executable()
	if err != nil {
		return ""
	}
	if absolute, absErr := filepath.Abs(executablePath); absErr == nil {
		return absolute
	}
	return executablePath
}

func appendListenerAddressOnce(addresses []string, address string) []string {
	for _, existing := range addresses {
		if existing == address {
			return addresses
		}
	}
	return append(addresses, address)
}

func webUISettingInputs(opts ServeOpts) ops.SettingInputs {
	inputs := ops.SettingInputsFromEnv()
	inputs.PairingFlag = opts.PairingFlag
	inputs.DiscoveryFlag = opts.DiscoveryFlag
	inputs.MetadataEditFlag = opts.MetadataEditFlag
	return inputs
}
