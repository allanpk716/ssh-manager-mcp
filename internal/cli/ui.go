package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"ssh-manager-mcp/internal/assistantsetup"
	"ssh-manager-mcp/internal/clientops"
	"ssh-manager-mcp/internal/machineinit"
	"ssh-manager-mcp/internal/mcpserver"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/servermanage"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
	"ssh-manager-mcp/internal/webuiops"
	"ssh-manager-mcp/internal/webuipolicy"
	"ssh-manager-mcp/internal/webuiservers"
	"ssh-manager-mcp/internal/webuishares"
	"ssh-manager-mcp/internal/webuitopology"
)

// uiOpenBrowser 是「用系统默认浏览器打开网址」的可替换依赖；测试注入替身，
// 不真正打开浏览器。
var uiOpenBrowser = openURLInBrowser

// uiReadSnapshot 是 ui 命令入口读取机器初始化快照的可替换依赖；测试注入
// 替身，把默认 Web UI 端口上的 serve 探测结果固定为未运行（真实探测对
// 回环固定端口发 HTTPS 请求，本机常驻 serve 时未隔离的测试会读到真实
// 状态），其余仍走真实读取。
var uiReadSnapshot = machineinit.ReadSnapshot

// uiProbeServeWebUI 是 ui 命令遇到不可读角色文件时的探测入口；测试注入
// 替身，不请求本机固定端口上的真实服务。
var uiProbeServeWebUI = machineinit.ProbeServeWebUI

// uiExecutablePath 是提示命令使用的程序路径；测试注入固定值。
var uiExecutablePath = os.Executable

// uiWizardInitializer 是初始化向导依赖的机器初始化器；测试注入替身，同样
// 固定默认 Web UI 端口上的 serve 探测结果，其余行为仍走真实实现。
var uiWizardInitializer webui.Initializer = machineInitializer{}

// uiStandaloneInitializer 是单机正式页面的中心机探测入口；测试注入替身，
// 不请求本机默认端口上的真实服务。
var uiStandaloneInitializer webui.MachineInitializer = standaloneMachineInitializer{}

// uiAssistantSetup 构造本机 AI 工具检测与自动配置实现；测试注入替身，
// 不执行真实的外部 AI 工具命令。
var uiAssistantSetup = func() webui.AssistantSetupStore { return assistantsetup.New() }

// newUICmd 构造 `sshmgr ui` 命令：单机与客户端角色在本机回环地址的随机端口
// 上按需启动 Web UI，命令退出即停止。
func newUICmd() *cobra.Command {
	var instance string
	c := &cobra.Command{
		Use:   "ui",
		Short: "Start the web management interface on the loopback address",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runUICommand(cmd, instance)
		},
	}
	c.Flags().StringVar(&instance, "instance", "", "client cache instance name (same rules as cache commands)")
	return c
}

// runUICommand 组装 ui 命令：按本机状态快照判定去向；空机器、单机续做与
// 未完成初始化的权威端进入初始化向导，单机与客户端构造正式 Web UI 并监听
// 回环随机端口，已运行 serve 的权威端只打印独立监听的状态。
func runUICommand(cmd *cobra.Command, instance string) error {
	snapshot, err := uiReadSnapshot()
	if err != nil {
		if roles.IsRoleFilePermissionError(err) {
			return handleUIUnreadableRoleFile(cmd)
		}
		return err
	}
	destination, err := machineinit.DecideUIDestination(snapshot)
	if err != nil {
		return err
	}
	if instance != "" && (destination.Kind == machineinit.UIDestinationStandaloneWebUI ||
		destination.Kind == machineinit.UIDestinationInitializationWizard ||
		destination.Kind == machineinit.UIDestinationServerWizard) {
		return NewExitCodeError(1, errors.New("`--instance` 只选择客户端缓存实例；本机自持 vault 的 Web UI 直接读取 vault，请去掉 `--instance`"))
	}

	var (
		webRole                 webui.Role
		servers                 webui.ServerSource
		serverWriter            webui.ServerWriter
		serverTester            webui.ServerConnectionTester
		accessSource            webui.AccessStore
		opsSource               webui.OpsStore
		secretSource            webui.SecretSource
		secretWriter            webui.SecretWriter
		commandPolicySource     webui.CommandPolicySource
		commandPolicyWriter     webui.CommandPolicyWriter
		shareSource             webui.ShareSource
		shareWriter             webui.ShareWriter
		shareRemoteTasks        webui.ShareRemoteTasksWithLatestChecks
		shareReachCheck         webui.ShareReachChecker
		shareUnmountRunner      webui.ShareUnmountRunner
		shareRevokeRunner       webui.ShareRevokeRunner
		shareReselectRunner     webui.ShareReselectRunner
		shareResidueRunner      webui.ShareResidueRunner
		softwareInventorySource webui.SoftwareInventorySource
		topologySource          webui.TopologySource
		topologyWriter          webui.TopologyWriter
		topologyRouteMeasure    webui.TopologyRouteMeasurer
		topologyOrganizer       webui.TopologyOrganizer
		resolvedInstance        string
		machineInit             webui.MachineInitializer
		uiJoiner                webui.Joiner
	)
	initializing := false
	uiShutdown := make(chan struct{})
	var shutdownOnce sync.Once
	uiContext, stopUIContext := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopUIContext()
	openStoreForUI := func() (*store.Store, func(), error) {
		st, err := openUnlockedStore()
		if err != nil {
			return nil, nil, err
		}
		return st, func() { _ = st.Close() }, nil
	}
	serverWizard := destination.Kind == machineinit.UIDestinationServerWizard
	requestShutdown := func(reason webui.ShutdownReason) {
		if reason == webui.ShutdownReasonClientGuide {
			writeClientInitializationGuide(cmd.OutOrStdout())
		}
		shutdownOnce.Do(func() { close(uiShutdown) })
	}
	switch {
	case destination.Kind == machineinit.UIDestinationInitializationWizard ||
		destination.Kind == machineinit.UIDestinationStandaloneWebUI || serverWizard:
		webRole = webui.RoleStandalone
		servers = standaloneUIServerSource{}
		serverWriter = standaloneUIServerWriter()
		serverTester = webuiservers.ConnectionTesterFromOpenerWithContext(func() (*servermanage.Manager, func(), error) {
			st, closeStore, err := openStoreForUI()
			if err != nil {
				return nil, nil, err
			}
			return servermanage.New(st), closeStore, nil
		}, uiContext)
		accessSource = standaloneUIAccessStore()
		secretSource = standaloneUISecretStore()
		secretWriter = standaloneUISecretWriter()
		commandPolicySource = webuipolicy.FromStoreOpener(openStoreForUI)
		commandPolicyWriter = webuipolicy.WriterFromStoreOpener(openStoreForUI)
		shareSource = webuishares.FromStore(openStoreForUI)
		shareWriter = webuishares.WriterFromStore(openStoreForUI)
		shareRemoteTasks = webuishares.RemoteTasksFromStoreWithContext(openStoreForUI, uiContext)
		shareReachCheck = webuishares.ReachCheckerFromStore(openStoreForUI)
		shareUnmountRunner = webuishares.UnmountTasksFromStoreWithContext(openStoreForUI, uiContext)
		shareRevokeRunner = webuishares.RevokeTasksFromStoreWithContext(openStoreForUI, uiContext)
		shareReselectRunner = webuishares.ReselectTasksFromStoreWithContext(openStoreForUI, uiContext)
		shareResidueRunner = webuishares.ResidueTasksFromStoreWithContext(openStoreForUI, uiContext, shareRemoteTasks)
		softwareInventorySource = standaloneUISoftwareInventoryStore(uiContext)
		topologySource = webuitopology.FromStoreOpener(openStoreForUI)
		topologyWriter = webuitopology.WriterFromOpener(openStoreForUI)
		topologyRouteMeasure = webuitopology.RouteMeasurerFromStoreOpener(openStoreForUI, topologySource)
		topologyOrganizer = webuitopology.NewOrganizer(webuitopology.OrganizerDeps{
			OpenStore:  openStoreForUI,
			Context:    uiContext,
			LocalLabel: "这台电脑",
			Logf: func(format string, args ...any) {
				fmt.Fprintf(os.Stderr, "sshmgr ui: 机器地图自动整理："+format+"\n", args...)
			},
		})
		opsSource = standaloneUIOpsStoreWithUpdates(uiUpdateService(webui.RoleStandalone, ""))
		machineInit = uiStandaloneInitializer
		initializing = destination.Kind == machineinit.UIDestinationInitializationWizard || serverWizard
	case destination.Kind == machineinit.UIDestinationClientWebUI:
		resolvedInstance, err = resolveClientCacheInstance(instance)
		if err != nil {
			if !errors.Is(err, errAmbiguousClientCacheInstance) {
				return err
			}
			resolvedInstance = ""
		}
		webRole = webui.RoleClient
		servers = clientUIServerSource{}
		topologySource = webuitopology.FromClientSnapshot(clientops.LoadCacheSnapshotFor)
		topologyRouteMeasure = webuitopology.NewRouteMeasurer(webuitopology.RouteMeasureDeps{
			Topology: topologySource,
			OpenStore: func(instance string) (*store.Store, func(), error) {
				return openClientProbeStore(instance)
			},
			AllowRemoteOrigin: false,
		})
		secretSource = clientUISecretSource{}
		commandPolicySource = webuipolicy.FromClientSnapshot(clientops.LoadCacheSnapshotFor)
		shareSource = webuishares.FromClientSnapshot(clientops.LoadCacheSnapshotFor)
		opsSource = webuiops.ClientPageStoreWithUpdates(
			uiUpdateService(webui.RoleClient, resolvedInstance), uiClientPull)
		uiJoiner = newClientUIJoiner(uiContext)
	default:
		// 中心机正式页面由系统服务提供；这里不另起回环监听。
		if !snapshot.VaultOpenable {
			address := net.JoinHostPort("127.0.0.1", strconv.Itoa(snapshot.ServeWebUI.Port))
			url := "https://" + address + "/ui/"
			fmt.Fprintf(cmd.OutOrStdout(), "这台电脑已经是中心机，管理页面正在运行：\n%s\n", url)
			if err := uiOpenBrowser(url); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "自动打开浏览器失败（%v）。请把上面的网址手动复制到浏览器打开。\n", err)
			}
			return nil
		}
		st, err := openUnlockedStore()
		if err != nil {
			return err
		}
		defer st.Close()
		return writeAuthorityWebUIPlainStatus(cmd.OutOrStdout(), st)
	}

	versionHint := func() string { return "" }
	if webRole == webui.RoleClient {
		hintInstance := resolvedInstance
		versionHint = func() string { return uiVersionHintSource(hintInstance) }
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("监听本机回环地址失败：%w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	config := webui.Config{
		Role:                   webRole,
		Servers:                servers,
		ServerWriter:           serverWriter,
		ServerConnectionTester: serverTester,
		Secrets:                secretSource,
		SecretsWriter:          secretWriter,
		CommandPolicy:          commandPolicySource,
		CommandPolicyWriter:    commandPolicyWriter,
		Shares:                 shareSource,
		SharesWriter:           shareWriter,
		SharesRemoteTasks:      shareRemoteTasks,
		SharesReachCheck:       shareReachCheck,
		ShareLatestReach:       shareRemoteTasks,
		ShareLatestChecks:      shareRemoteTasks,
		ShareUnmountRunner:     shareUnmountRunner,
		ShareRevokeRunner:      shareRevokeRunner,
		ShareReselectRunner:    shareReselectRunner,
		ShareResidueRunner:     shareResidueRunner,
		SoftwareInventory:      softwareInventorySource,
		Topology:               topologySource,
		TopologyIssues:         webuitopology.IssuesFromData(),
		TopologyWriter:         topologyWriter,
		TopologyRouteMeasure:   topologyRouteMeasure,
		TopologyOrganizer:      topologyOrganizer,
		VersionHint:            versionHint,
		Port:                   port,
		Access:                 accessSource,
		Ops:                    opsSource,
		MachineInit:            machineInit,
		RequestShutdown:        requestShutdown,
		ClientInstance:         resolvedInstance,
	}
	if webRole == webui.RoleStandalone {
		executablePath, err := os.Executable()
		if err != nil {
			return fmt.Errorf("读取 sshmgr 可执行文件绝对路径失败：%w", err)
		}
		// 不解析符号链接：AI 工具配置要保留 owner 启动命令对应的稳定路径，
		// 不应跟随临时版本目录。
		config.AssistantSetup = uiAssistantSetup()
		config.AssistantExecutablePath = executablePath
		config.InitializationOperatingSystem = runtime.GOOS
		config.InitializationExecutablePath = executablePath
	}
	if webRole == webui.RoleClient {
		executablePath, err := os.Executable()
		if err != nil {
			return fmt.Errorf("读取 sshmgr 可执行文件绝对路径失败：%w", err)
		}
		config.AssistantSetup = uiAssistantSetup()
		config.AssistantExecutablePath = executablePath
		config.Joiner = uiJoiner
		config.PairProjectTokenSource = clientUIPairTokenSource{}
		config.ClientAssistantState = clientUIAssistantState{}
	}
	if initializing {
		uiJoiner = newClientUIJoiner(uiContext)
		config.Joiner = uiJoiner
		clientConfig := &webui.Config{
			Role:           webui.RoleClient,
			Port:           port,
			Servers:        clientUIServerSource{},
			Secrets:        clientUISecretSource{},
			CommandPolicy:  webuipolicy.FromClientSnapshot(clientops.LoadCacheSnapshotFor),
			Shares:         webuishares.FromClientSnapshot(clientops.LoadCacheSnapshotFor),
			Topology:       webuitopology.FromClientSnapshot(clientops.LoadCacheSnapshotFor),
			TopologyIssues: webuitopology.IssuesFromData(),
			TopologyRouteMeasure: webuitopology.NewRouteMeasurer(webuitopology.RouteMeasureDeps{
				Topology: webuitopology.FromClientSnapshot(clientops.LoadCacheSnapshotFor),
				OpenStore: func(instance string) (*store.Store, func(), error) {
					return openClientProbeStore(instance)
				},
				AllowRemoteOrigin: false,
			}),
			Ops:                     webuiops.ClientPageStoreWithUpdates(uiUpdateService(webui.RoleClient, ""), uiClientPull),
			AssistantSetup:          uiAssistantSetup(),
			AssistantExecutablePath: config.AssistantExecutablePath,
			PairProjectTokenSource:  clientUIPairTokenSource{},
			Joiner:                  uiJoiner,
			ClientAssistantState:    clientUIAssistantState{},
			VersionHint:             func() string { return "" },
		}
		config.InitializationClientConfig = clientConfig
	}
	if initializing {
		config.InitializationOperatingSystem = runtime.GOOS
		config.InitializationExecutablePath = config.AssistantExecutablePath
		completions := make(chan webui.InitializationCompletion, 1)
		config.InitializationComplete = func(completion webui.InitializationCompletion) {
			completions <- completion
		}
		defer func() {
			select {
			case completion := <-completions:
				fmt.Fprintln(cmd.OutOrStdout())
				fmt.Fprintln(cmd.OutOrStdout(), "中心机安装完成，管理页面：")
				for _, address := range completion.Addresses {
					localOnly := ""
					if completion.AddressesKnown && net.ParseIP(address).IsLoopback() {
						localOnly = "（仅本机）"
					}
					fmt.Fprintf(cmd.OutOrStdout(), "https://%s/ui/%s\n", net.JoinHostPort(address, strconv.Itoa(completion.Port)), localOnly)
				}
			default:
			}
		}()
	}
	var handler http.Handler
	var startup webui.Startup
	if initializing {
		handler, startup, err = webui.NewInitializationWizard(config, uiWizardInitializer)
	} else {
		handler, startup, err = webui.New(config)
	}
	if err != nil {
		_ = listener.Close()
		return err
	}

	server := &http.Server{Handler: handler}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()

	startupURL := startup.URL(fmt.Sprintf("127.0.0.1:%d", port))
	fmt.Fprintf(cmd.OutOrStdout(), "Web UI 已启动：%s\n", startupURL)
	fmt.Fprintln(cmd.OutOrStdout(), "保持这个窗口打开；按 Ctrl+C 停止。")
	if err := uiOpenBrowser(startupURL); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "自动打开浏览器失败（%v）。请把上面的网址手动复制到浏览器打开。\n", err)
	}

	// Ctrl+C、终止信号或标准输入结束（例如终端关闭）都会触发优雅关闭。
	stdinDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, cmd.InOrStdin())
		close(stdinDone)
	}()

	var listenerErr error
	select {
	case <-uiContext.Done():
	case <-stdinDone:
	case <-uiShutdown:
	case err := <-serveErr:
		listenerErr = err
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	shutdownErr := server.Shutdown(shutdownCtx)
	if listenerErr != nil {
		return fmt.Errorf("Web UI 监听异常退出：%w", listenerErr)
	}
	if err := shutdownErr; err != nil {
		return fmt.Errorf("关闭 Web UI 失败：%w", err)
	}
	return nil
}

// handleUIUnreadableRoleFile 只服务 ui 命令入口：普通用户读不了系统目录里的
// role.json 时，先探测中心机管理页面，再把可用地址或下一步命令告诉用户。
// 其他读取 role.json 的命令仍按原来的错误返回。
func handleUIUnreadableRoleFile(cmd *cobra.Command) error {
	probe, err := uiProbeServeWebUI()
	if err != nil {
		return NewExitCodeError(1, fmt.Errorf("检查中心机管理页面失败：%w", err))
	}
	if !probe.Running {
		statusCommand, commandErr := uiExecutableCommand("serve", "status")
		if commandErr != nil {
			return commandErr
		}
		setupCommand, commandErr := uiExecutableCommand("serve", "setup")
		if commandErr != nil {
			return commandErr
		}
		output := cmd.OutOrStdout()
		fmt.Fprintln(output, "这台电脑上已经装过中心机，但它现在没有运行。")
		fmt.Fprintf(output, "请运行：%s 查看原因，\n", statusCommand)
		fmt.Fprintf(output, "或重新运行：%s。\n", setupCommand)
		cmd.SilenceErrors = true
		return NewExitCodeError(1, errors.New("中心机没有运行，请按上面的提示处理。"))
	}
	addresses := orderedAuthorityUIAddresses(probe.Addresses)
	if len(addresses) == 0 {
		addresses = []string{"127.0.0.1"}
	}
	output := cmd.OutOrStdout()
	fmt.Fprintln(output, "这台电脑已经是中心机，管理页面正在运行：")
	for _, address := range addresses {
		fmt.Fprintf(output, "  https://%s/ui/\n", net.JoinHostPort(address, strconv.Itoa(probe.Port)))
	}
	url := "https://" + net.JoinHostPort(addresses[0], strconv.Itoa(probe.Port)) + "/ui/"
	if err := uiOpenBrowser(url); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "自动打开浏览器失败（%v）。请把上面的网址手动复制到浏览器打开。\n", err)
	}
	return nil
}

func uiExecutableCommand(arguments ...string) (string, error) {
	executablePath, err := uiExecutablePath()
	if err != nil {
		return "", fmt.Errorf("读取 sshmgr 可执行文件绝对路径失败：%w", err)
	}
	if executablePath == "" {
		return "", errors.New("读取 sshmgr 可执行文件绝对路径失败：路径为空")
	}
	return executableCommandForOS(runtime.GOOS, executablePath, arguments...), nil
}

// executableCommandForOS 只按传入的操作系统拼出命令。调用方已经给出绝对
// 路径，这里不改写路径，避免宿主系统改变结果。
func executableCommandForOS(operatingSystem, executablePath string, arguments ...string) string {
	joinedArguments := strings.Join(arguments, " ")
	if operatingSystem == "windows" {
		return fmt.Sprintf("& %s %s", quoteUIExecutablePath(executablePath), joinedArguments)
	}
	return fmt.Sprintf("sudo %s %s", strconv.Quote(executablePath), joinedArguments)
}

func quoteUIExecutablePath(path string) string {
	return `"` + strings.ReplaceAll(path, `"`, `\"`) + `"`
}

func writeClientInitializationGuide(output io.Writer) {
	fmt.Fprintln(output, "客户端入网指引：")
	for _, line := range webui.ClientInitializationGuideLines() {
		fmt.Fprintf(output, "  %s\n", line)
	}
}

// writeAuthorityWebUIPlainStatus 用大白话打印中心机状态。`serve admin
// status` 保持原有输出；这里只服务 `sshmgr ui` 的提示。
func writeAuthorityWebUIPlainStatus(output io.Writer, st *store.Store) error {
	passwordSet, err := st.WebAdminPasswordIsSet()
	if err != nil {
		return err
	}
	port, plan, err := mcpserver.ReadWebUIListenPlan(st)
	if err != nil {
		return err
	}
	_, _, fingerprint, err := mcpserver.ReadServeCertFingerprint()
	if err != nil {
		return err
	}
	fmt.Fprintln(output, "这台电脑已经是中心机，管理页面正在运行。")
	fmt.Fprintln(output, "管理页面：")
	for _, address := range orderedAuthorityUIAddresses(plan.Addresses) {
		note := ""
		if net.ParseIP(address).IsLoopback() {
			note = "（只允许这台电脑）"
		}
		fmt.Fprintf(output, "  https://%s/ui/%s\n", net.JoinHostPort(address, strconv.Itoa(port)), note)
	}
	passwordText := "已设置"
	if !passwordSet {
		command, commandErr := uiExecutableCommand("serve", "admin", "set")
		if commandErr != nil {
			return commandErr
		}
		passwordText = fmt.Sprintf("未设置；运行 %s 可以设置", command)
	}
	fmt.Fprintf(output, "管理密码：%s\n", passwordText)
	fmt.Fprintf(output, "证书公钥指纹：%s\n", fingerprint)
	fmt.Fprintln(output, "这个窗口不用一直开着。")
	return nil
}

func orderedAuthorityUIAddresses(addresses []string) []string {
	out := make([]string, 0, len(addresses))
	var loopback []string
	for _, address := range addresses {
		if ip := net.ParseIP(address); ip != nil && ip.IsLoopback() {
			loopback = append(loopback, address)
			continue
		}
		out = append(out, address)
	}
	return append(out, loopback...)
}

// openURLInBrowser 用系统默认浏览器打开网址，按操作系统选择打开命令；无图形
// 桌面或命令缺失时返回错误，由调用方提示手动复制网址。
func openURLInBrowser(target string) error {
	var name string
	args := []string{target}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name = "rundll32"
		args = []string{"url.dll,FileProtocolHandler", target}
	default:
		name = "xdg-open"
	}
	return exec.Command(name, args...).Run()
}
