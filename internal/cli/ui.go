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
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"ssh-manager-mcp/internal/assistantsetup"
	"ssh-manager-mcp/internal/clientops"
	"ssh-manager-mcp/internal/machineinit"
	"ssh-manager-mcp/internal/servermanage"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
	"ssh-manager-mcp/internal/webuiops"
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

// uiWizardInitializer 是初始化向导依赖的机器初始化器；测试注入替身，同样
// 固定默认 Web UI 端口上的 serve 探测结果，其余行为仍走真实实现。
var uiWizardInitializer webui.Initializer = machineInitializer{}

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
		shareSource             webui.ShareSource
		shareWriter             webui.ShareWriter
		shareRemoteTasks        webui.ShareRemoteTasksWithLatestChecks
		shareUnmountRunner      webui.ShareUnmountRunner
		shareRevokeRunner       webui.ShareRevokeRunner
		shareReselectRunner     webui.ShareReselectRunner
		shareResidueRunner      webui.ShareResidueRunner
		softwareInventorySource webui.SoftwareInventorySource
		topologySource          webui.TopologySource
		topologyWriter          webui.TopologyWriter
		topologyProbe           webui.TopologyProbe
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
		shareSource = webuishares.FromStore(openStoreForUI)
		shareWriter = webuishares.WriterFromStore(openStoreForUI)
		shareRemoteTasks = webuishares.RemoteTasksFromStoreWithContext(openStoreForUI, uiContext)
		shareUnmountRunner = webuishares.UnmountTasksFromStoreWithContext(openStoreForUI, uiContext)
		shareRevokeRunner = webuishares.RevokeTasksFromStoreWithContext(openStoreForUI, uiContext)
		shareReselectRunner = webuishares.ReselectTasksFromStoreWithContext(openStoreForUI, uiContext)
		shareResidueRunner = webuishares.ResidueTasksFromStoreWithContext(openStoreForUI, uiContext, shareRemoteTasks)
		softwareInventorySource = standaloneUISoftwareInventoryStore(uiContext)
		topologySource = webuitopology.FromStoreOpener(openStoreForUI)
		topologyWriter = webuitopology.WriterFromOpener(openStoreForUI)
		topologyProbe = webuitopology.ProbeFromStoreOpener(openStoreForUI, topologySource)
		opsSource = standaloneUIOpsStoreWithUpdates(uiUpdateService(webui.RoleStandalone, ""))
		machineInit = standaloneMachineInitializer{}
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
		topologyProbe = webuitopology.NewProbeRunner(webuitopology.ProbeRunnerDeps{
			Topology: topologySource,
			OpenStore: func(instance string) (*store.Store, func(), error) {
				return openClientProbeStore(instance)
			},
			AllowRemoteOrigin: false,
		})
		secretSource = clientUISecretSource{}
		shareSource = webuishares.FromClientSnapshot(clientops.LoadCacheSnapshotFor)
		opsSource = webuiops.ClientPageStoreWithUpdates(
			uiUpdateService(webui.RoleClient, resolvedInstance), uiClientPull)
		uiJoiner = newClientUIJoiner(uiContext)
	default:
		// 权威端正式页面由 serve 的独立监听提供；这里只打印状态，不另起
		// 回环监听。
		st, err := openUnlockedStore()
		if err != nil {
			return err
		}
		defer st.Close()
		fmt.Fprintln(cmd.OutOrStdout(), "权威端 Web UI 由 `serve` 进程的独立监听提供：")
		return writeAuthorityWebUIStatus(cmd.OutOrStdout(), st)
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
		Shares:                 shareSource,
		SharesWriter:           shareWriter,
		SharesRemoteTasks:      shareRemoteTasks,
		ShareLatestChecks:      shareRemoteTasks,
		ShareUnmountRunner:     shareUnmountRunner,
		ShareRevokeRunner:      shareRevokeRunner,
		ShareReselectRunner:    shareReselectRunner,
		ShareResidueRunner:     shareResidueRunner,
		SoftwareInventory:      softwareInventorySource,
		Topology:               topologySource,
		TopologyWriter:         topologyWriter,
		TopologyProbe:          topologyProbe,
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
			Role:     webui.RoleClient,
			Port:     port,
			Servers:  clientUIServerSource{},
			Secrets:  clientUISecretSource{},
			Shares:   webuishares.FromClientSnapshot(clientops.LoadCacheSnapshotFor),
			Topology: webuitopology.FromClientSnapshot(clientops.LoadCacheSnapshotFor),
			TopologyProbe: webuitopology.NewProbeRunner(webuitopology.ProbeRunnerDeps{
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
				fmt.Fprintln(cmd.OutOrStdout(), "权威端初始化完成，正式 Web UI 地址：")
				for _, address := range completion.Addresses {
					localOnly := ""
					if net.ParseIP(address).IsLoopback() {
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

func writeClientInitializationGuide(output io.Writer) {
	fmt.Fprintln(output, "客户端入网指引：")
	for _, line := range webui.ClientInitializationGuideLines() {
		fmt.Fprintf(output, "  %s\n", line)
	}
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
