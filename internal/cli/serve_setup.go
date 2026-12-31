package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"ssh-manager-mcp/internal/machineinit"
	"ssh-manager-mcp/internal/mcpserver"
	"ssh-manager-mcp/internal/ops"
	"ssh-manager-mcp/internal/paths"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/vault"
)

const serveSetupStepCount = 6

// serveSetupOptions 是 `serve setup` 的无人值守参数。空字符串表示没有提供。
type serveSetupOptions struct {
	Yes             bool
	PasswordStdin   bool
	UIAddress       string
	Addr            string
	MigrateFromUser string
	AllowFirewall   string
}

// serveSetupServiceState 是系统服务的只读状态。
type serveSetupServiceState struct {
	Installed bool
	Running   bool
}

// serveSetupDeps 汇总所有会触碰系统、网络或终端的依赖。测试逐字段替换，
// 不安装服务、不改防火墙，也不请求固定端口。
type serveSetupDeps struct {
	AdminAllowed             func() (bool, error)
	ExecutablePath           func() (string, error)
	UserVaultDir             func() (string, error)
	UserAIConfigNeedsReset   func() (bool, error)
	Initialize               func(roles.Role) (machineinit.Result, error)
	OpenStore                func() (*store.Store, error)
	LocalAddressCandidates   func() []string
	ServiceStatus            func() (serveSetupServiceState, error)
	InstallService           func(addr string) error
	ConfigureWindowsFirewall func(servePort, webUIPort int) (string, error)
	LinuxFirewallAdvice      func(servePort, webUIPort int) ([]string, error)
	ServiceLogLines          func() ([]string, error)
	CertificateFingerprint   func() (string, error)
	ProbeWebUI               func(address string, port int, fingerprint string) bool
	Now                      func() time.Time
	Sleep                    func(time.Duration)
	ReadPassword             func(output io.Writer, prompt string) ([]byte, error)
	InputIsTerminal          func(input io.Reader) bool
	OperatingSystem          func() string
}

// serveSetupDependencies 是生产依赖集合。测试保存旧值、替换字段并在清理时
// 还原，避免并行测试互相影响。
var serveSetupDependencies = defaultServeSetupDependencies()

func defaultServeSetupDependencies() serveSetupDeps {
	return serveSetupDeps{
		AdminAllowed:             serveSetupAdminAllowed,
		ExecutablePath:           os.Executable,
		UserVaultDir:             sudoUserVaultDir,
		UserAIConfigNeedsReset:   sudoUserAIConfigNeedsReset,
		Initialize:               machineinit.Initialize,
		OpenStore:                func() (*store.Store, error) { return vault.OpenStore(store.FileKeyProvider{}) },
		LocalAddressCandidates:   defaultServeSetupLocalAddressCandidates,
		ServiceStatus:            defaultServeSetupServiceStatus,
		InstallService:           func(addr string) error { return installServeService(addr, "", "", io.Discard) },
		ConfigureWindowsFirewall: defaultServeSetupConfigureWindowsFirewall,
		LinuxFirewallAdvice:      defaultServeSetupLinuxFirewallAdvice,
		ServiceLogLines:          defaultServeSetupServiceLogLines,
		CertificateFingerprint:   defaultServeSetupCertificateFingerprint,
		ProbeWebUI:               defaultServeSetupProbeWebUI,
		Now:                      time.Now,
		Sleep:                    time.Sleep,
		ReadPassword:             serveSetupReadPassword,
		InputIsTerminal:          readerIsTerminal,
		OperatingSystem:          func() string { return runtime.GOOS },
	}
}

func newServeSetupCmd() *cobra.Command {
	var (
		yes             bool
		passwordStdin   bool
		uiAddress       string
		addr            string
		migrateFromUser string
		allowFirewall   string
	)
	c := &cobra.Command{
		Use:   "setup",
		Short: "一条命令安装中心机",
		Long: `把这台电脑设为中心机。
一条命令安装中心机。

这条命令会完成六步：检查管理员权限、搬入这台电脑已有的单机数据、创建加密
存储、设置管理密码、决定管理页面开放范围、注册并启动系统服务。每一步都会
先检查是否已经完成，可以重复运行。

无人值守时使用：
  --yes                    所有提问都采用默认答案
  --password-stdin         从标准输入读一行管理密码
  --ui-address <IP|local>  local 表示只允许这台电脑打开管理页面
  --migrate-from-user yes|no  是否搬入原用户的单机数据
  --allow-firewall yes|no     是否让 Windows 放行中心机端口
  --addr                   系统服务监听地址，默认 0.0.0.0:7878`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runServeSetup(cmd.OutOrStdout(), cmd.InOrStdin(), serveSetupOptions{
				Yes: yes, PasswordStdin: passwordStdin, UIAddress: uiAddress,
				Addr: addr, MigrateFromUser: migrateFromUser, AllowFirewall: allowFirewall,
			})
		},
	}
	c.Flags().BoolVar(&yes, "yes", false, "所有提问都采用默认答案")
	c.Flags().BoolVar(&passwordStdin, "password-stdin", false, "从标准输入读一行管理密码")
	c.Flags().StringVar(&uiAddress, "ui-address", "", "管理页面使用的本机 IP，或 local 表示只允许本机")
	c.Flags().StringVar(&addr, "addr", "0.0.0.0:7878", "系统服务监听地址")
	c.Flags().StringVar(&migrateFromUser, "migrate-from-user", "", "是否搬入原用户的单机数据：yes 或 no")
	c.Flags().StringVar(&allowFirewall, "allow-firewall", "", "是否让 Windows 放行中心机端口：yes 或 no")
	return c
}

// runServeSetup 是安装流程。所有中文输出一行一条，步骤前带「1/6」这样的
// 进度；任何一步失败都会停下，不做后面的写入。
func runServeSetup(output io.Writer, input io.Reader, opts serveSetupOptions) error {
	if opts.Addr == "" {
		opts.Addr = "0.0.0.0:7878"
	}
	_, portText, err := net.SplitHostPort(opts.Addr)
	if err != nil {
		return NewExitCodeError(1, fmt.Errorf("--addr 必须写成「地址:端口」，当前是 %q", opts.Addr))
	}
	servePort, err := strconv.Atoi(portText)
	if err != nil || servePort <= 0 || servePort > 65535 {
		return NewExitCodeError(1, fmt.Errorf("--addr 的端口必须是 1 到 65535，当前是 %q", portText))
	}
	serveHost, _, _ := net.SplitHostPort(opts.Addr)
	if err := validateServeSetupFlagAnswer(opts.MigrateFromUser, "--migrate-from-user"); err != nil {
		return err
	}
	if err := validateServeSetupFlagAnswer(opts.AllowFirewall, "--allow-firewall"); err != nil {
		return err
	}
	if opts.UIAddress != "" && opts.UIAddress != "local" {
		if ip := net.ParseIP(opts.UIAddress); ip == nil {
			return NewExitCodeError(1, fmt.Errorf("--ui-address 必须是一个 IP 地址或 local，当前是 %q", opts.UIAddress))
		}
	}
	terminal := serveSetupDependencies.InputIsTerminal(input)
	questions := newServeSetupQuestions(output, input, terminal)

	if allowed, err := serveSetupDependencies.AdminAllowed(); err != nil {
		return NewExitCodeError(1, fmt.Errorf("检查管理员权限失败：%w", err))
	} else if !allowed {
		if err := writeServeSetupPermissionHelp(output); err != nil {
			return NewExitCodeError(1, err)
		}
		return NewExitCodeError(1, errors.New("安装没有继续。"))
	}
	writeServeSetupStep(output, 1, "已确认管理员权限。")

	migratedServers, aiConfigNeedsReset, err := runServeSetupMigration(output, questions, opts)
	if err != nil {
		return err
	}
	_ = migratedServers
	if aiConfigNeedsReset {
		fmt.Fprintln(output, "提示：原来这台电脑上的 AI 工具配置会找不到旧的单机数据。请在管理页面里重新设置 AI 助手。")
	}

	result, err := serveSetupDependencies.Initialize(roles.RoleServer)
	if err != nil {
		return NewExitCodeError(1, fmt.Errorf("创建加密存储失败：%w", err))
	}
	switch result.Kind {
	case machineinit.ResultAlreadyInitialized:
		writeServeSetupStep(output, 3, "加密存储已经存在，跳过。")
	case machineinit.ResultRoleRewritten:
		writeServeSetupStep(output, 3, "已把这台电脑设为中心机，原有数据保持不变。")
	default:
		writeServeSetupStep(output, 3, "已创建加密存储。")
	}

	if err := runServeSetupPassword(output, questions, opts); err != nil {
		return err
	}

	listen, err := runServeSetupListen(output, questions, opts)
	if err != nil {
		return err
	}

	if err := runServeSetupService(output, questions, opts, listen, servePort, serveHost); err != nil {
		return err
	}
	return writeServeSetupSuccess(output, listen, result.MasterKeyPath)
}

func validateServeSetupFlagAnswer(value, flag string) error {
	switch value {
	case "", "yes", "no":
		return nil
	default:
		return NewExitCodeError(1, fmt.Errorf("%s 只接受 yes 或 no，当前是 %q", flag, value))
	}
}

func writeServeSetupStep(output io.Writer, step int, message string) {
	fmt.Fprintf(output, "%d/%d %s\n", step, serveSetupStepCount, message)
}

func writeServeSetupPermissionHelp(output io.Writer) error {
	executablePath, err := serveSetupDependencies.ExecutablePath()
	if err != nil {
		return fmt.Errorf("读取 sshmgr 可执行文件绝对路径失败：%w", err)
	}
	if absolute, absErr := filepath.Abs(executablePath); absErr == nil {
		executablePath = absolute
	}
	operatingSystem := serveSetupDependencies.OperatingSystem()
	if operatingSystem == "windows" {
		fmt.Fprintln(output, "需要管理员权限。请右键开始菜单，选择「终端（管理员）」，然后运行：")
		fmt.Fprintf(output, "& %s serve setup\n", quoteCommandExecutablePath(executablePath, operatingSystem))
		return nil
	}
	fmt.Fprintln(output, "需要管理员权限。请复制下面这条命令，重新运行：")
	fmt.Fprintf(output, "sudo %s serve setup\n", quoteCommandExecutablePath(executablePath, operatingSystem))
	return nil
}

func serveSetupExecutableCommand(arguments ...string) (string, error) {
	executablePath, err := serveSetupDependencies.ExecutablePath()
	if err != nil {
		return "", fmt.Errorf("读取 sshmgr 可执行文件绝对路径失败：%w", err)
	}
	if absolute, absErr := filepath.Abs(executablePath); absErr == nil {
		executablePath = absolute
	}
	operatingSystem := serveSetupDependencies.OperatingSystem()
	if operatingSystem == "windows" {
		return fmt.Sprintf("& %s %s", quoteCommandExecutablePath(executablePath, operatingSystem), strings.Join(arguments, " ")), nil
	}
	return fmt.Sprintf("sudo %s %s", quoteCommandExecutablePath(executablePath, operatingSystem), strings.Join(arguments, " ")), nil
}

func quoteCommandExecutablePath(path, operatingSystem string) string {
	if operatingSystem == "windows" {
		return `"` + strings.ReplaceAll(path, `"`, `\"`) + `"`
	}
	return strconv.Quote(path)
}

func serveSetupAddressIsLoopback(host string) bool {
	if strings.EqualFold(strings.TrimSpace(host), "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// runServeSetupMigration 处理 Unix 上 sudo 带来的目录变化：root 使用系统
// 目录，原用户的单机数据仍在用户目录。返回成功搬入的服务器数量与是否需要
// 重设 AI 工具配置。
func runServeSetupMigration(output io.Writer, questions *serveSetupQuestions, opts serveSetupOptions) (int, bool, error) {
	userVaultDir, err := serveSetupDependencies.UserVaultDir()
	if err != nil {
		return 0, false, NewExitCodeError(1, fmt.Errorf("查找原用户的单机数据失败：%w", err))
	}
	if userVaultDir == "" {
		writeServeSetupStep(output, 2, "没有发现需要搬入的单机数据。")
		return 0, false, nil
	}
	systemStore, err := paths.StorePath()
	if err != nil {
		return 0, false, NewExitCodeError(1, fmt.Errorf("读取系统目录位置失败：%w", err))
	}
	systemMasterKey, err := paths.MasterKeyPath()
	if err != nil {
		return 0, false, NewExitCodeError(1, fmt.Errorf("读取系统目录位置失败：%w", err))
	}
	userStore := filepath.Join(userVaultDir, paths.StoreFilename)
	userMasterKey := filepath.Join(userVaultDir, paths.MasterKeyFilename)
	userHasData := fileReadableForSetup(userStore) || fileReadableForSetup(userMasterKey)
	systemHasData := fileReadableForSetup(systemStore) || fileReadableForSetup(systemMasterKey)
	if !userHasData {
		writeServeSetupStep(output, 2, "没有发现需要搬入的单机数据。")
		return 0, false, nil
	}
	if systemHasData {
		writeServeSetupStep(output, 2, "系统目录已有中心机数据，继续使用这一份；用户目录里的数据没有改动。")
		return 0, false, nil
	}
	if !fileReadableForSetup(userStore) || !fileReadableForSetup(userMasterKey) {
		return 0, false, NewExitCodeError(1, errors.New("用户目录里的单机数据不完整，不能自动搬入；原数据没有改动。请先运行 sshmgr doctor 检查。"))
	}
	masterKey, err := os.ReadFile(userMasterKey)
	if err != nil {
		return 0, false, NewExitCodeError(1, fmt.Errorf("读取原用户的单机数据失败：%w", err))
	}
	serverCount, err := storeServerCount(userStore, masterKey)
	if err != nil {
		return 0, false, NewExitCodeError(1, fmt.Errorf("读取原用户的单机数据失败：%w", err))
	}
	migrate := opts.MigrateFromUser == "yes"
	if opts.MigrateFromUser == "" {
		if opts.Yes || serverCount == 0 {
			migrate = true // 一台服务器都没有时没什么可选的，直接沿用，不多问一句
		} else {
			migrate, err = questions.askYesNo(
				fmt.Sprintf("发现这台电脑上已有 %d 台服务器的数据，搬到中心机继续用吗？[Y/n]", serverCount),
				"--migrate-from-user yes|no 或 --yes",
			)
			if err != nil {
				return 0, false, NewExitCodeError(1, err)
			}
		}
	}
	if !migrate {
		writeServeSetupStep(output, 2, "已保留用户目录里的单机数据，本次新建中心机数据。")
		return 0, false, nil
	}
	migrated, err := migrateVault(io.Discard, migratePathOpts{From: userVaultDir})
	if err != nil {
		return 0, false, NewExitCodeError(1, fmt.Errorf("搬入单机数据失败，原数据已保留：%w", err))
	}
	if migrated == 0 {
		writeServeSetupStep(output, 2, "已沿用这台电脑上原来的 sshmgr 数据（里面还没有服务器）。")
	} else {
		writeServeSetupStep(output, 2, fmt.Sprintf("已把 %d 台服务器搬入中心机。", migrated))
	}
	if fileReadableForSetup(userStore) || fileReadableForSetup(userMasterKey) {
		fmt.Fprintln(output, "提示：新数据已校验通过，但旧文件没能全部删除。请稍后手动删除它们，避免继续使用旧的一份。")
	}
	needsReset, resetErr := serveSetupDependencies.UserAIConfigNeedsReset()
	if resetErr != nil {
		return migrated, false, nil
	}
	return migrated, needsReset, nil
}

func fileReadableForSetup(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func runServeSetupPassword(output io.Writer, questions *serveSetupQuestions, opts serveSetupOptions) error {
	st, err := serveSetupDependencies.OpenStore()
	if err != nil {
		return NewExitCodeError(1, fmt.Errorf("读取管理密码状态失败：%w", err))
	}
	passwordSet, err := st.WebAdminPasswordIsSet()
	closeErr := st.Close()
	if err != nil {
		return NewExitCodeError(1, fmt.Errorf("读取管理密码状态失败：%w", err))
	}
	if closeErr != nil {
		return NewExitCodeError(1, fmt.Errorf("关闭加密存储失败：%w", closeErr))
	}
	if passwordSet {
		writeServeSetupStep(output, 4, "管理密码已经设置，跳过。")
		return nil
	}
	var password []byte
	if opts.PasswordStdin {
		line, readErr := questions.readLine()
		if readErr != nil {
			return NewExitCodeError(1, fmt.Errorf("读取 --password-stdin 失败：%w", readErr))
		}
		password = []byte(strings.TrimRight(line, "\r\n"))
		if len(password) == 0 {
			return NewExitCodeError(1, errors.New("--password-stdin 读到的是空密码；请提供一行非空管理密码"))
		}
	} else if !questions.terminal {
		return NewExitCodeError(1, errors.New("标准输入不是终端，不能输入管理密码。请加 --password-stdin，并在标准输入提供一行密码"))
	} else {
		fmt.Fprintln(output, "设一个管理密码（打开管理页面时要输入，输入时屏幕上不会显示）。")
		for attempt := 1; attempt <= 3; attempt++ {
			first, readErr := serveSetupDependencies.ReadPassword(output, "请输入管理密码：")
			if readErr != nil {
				return NewExitCodeError(1, fmt.Errorf("读取管理密码失败：%w", readErr))
			}
			second, readErr := serveSetupDependencies.ReadPassword(output, "请再输入一遍：")
			if readErr != nil {
				return NewExitCodeError(1, fmt.Errorf("读取第二次管理密码失败：%w", readErr))
			}
			if err := machineinit.ValidateAdminPassword(first, second); err == nil {
				password = first
				break
			}
			if attempt == 3 {
				return NewExitCodeError(1, errors.New("管理密码连续三次不正确：不能为空，两次输入必须一致"))
			}
			fmt.Fprintln(output, "管理密码不能为空，或者两次输入不一致。请重新输入。")
		}
	}
	if _, err := machineinit.SetAdminPassword(password, serveAdminAuditRow("admin.password_set", nil)); err != nil {
		return NewExitCodeError(1, fmt.Errorf("保存管理密码失败：%w", err))
	}
	writeServeSetupStep(output, 4, "已保存管理密码。")
	return nil
}

// serveSetupListen 保存管理页面开放范围，并返回探测与展示用的地址集合。
type serveSetupListen struct {
	Port      int
	Addresses []string
	Primary   string
	Open      bool
	Changed   bool
}

func runServeSetupListen(output io.Writer, questions *serveSetupQuestions, opts serveSetupOptions) (serveSetupListen, error) {
	st, err := serveSetupDependencies.OpenStore()
	if err != nil {
		return serveSetupListen{}, NewExitCodeError(1, fmt.Errorf("读取管理页面设置失败：%w", err))
	}
	defer func() { _ = st.Close() }()
	port, manualListen, err := mcpserver.ReadWebUIConfig(st)
	if err != nil {
		return serveSetupListen{}, NewExitCodeError(1, fmt.Errorf("读取管理页面设置失败：%w", err))
	}
	_, plan, err := mcpserver.ReadWebUIListenPlan(st)
	if err != nil {
		return serveSetupListen{}, NewExitCodeError(1, fmt.Errorf("推导管理页面地址失败：%w", err))
	}
	changed := false
	selectedAddress := ""
	if opts.UIAddress != "" {
		selectedAddress = opts.UIAddress
		if selectedAddress == "local" {
			selectedAddress = "127.0.0.1"
		}
		if manualListen != selectedAddress {
			if err := writeServeSetupListenSetting(st, selectedAddress); err != nil {
				return serveSetupListen{}, NewExitCodeError(1, fmt.Errorf("保存管理页面地址失败：%w", err))
			}
			changed = true
		}
	} else if manualListen != "" {
		selectedAddress = firstNonLoopbackAddress(plan.Addresses)
	} else if !plan.NeedsManualListen {
		selectedAddress = firstNonLoopbackAddress(plan.Addresses)
	} else {
		open := opts.Yes
		if !opts.Yes {
			open, err = questions.askYesNo(
				"让同一网络里的其他电脑也能打开管理页面吗？没有接显示器的机器选是。[Y/n]",
				"--ui-address <IP|local> 或 --yes",
			)
			if err != nil {
				return serveSetupListen{}, NewExitCodeError(1, err)
			}
		}
		if !open {
			selectedAddress = "127.0.0.1"
		} else {
			candidates := serveSetupDependencies.LocalAddressCandidates()
			if len(candidates) == 0 {
				return serveSetupListen{}, NewExitCodeError(1, errors.New("找不到可以给同一网络其他电脑访问的 IP 地址。请加 --ui-address local，或先接好网络再重试"))
			}
			selectedAddress, err = chooseServeSetupAddress(output, questions, candidates, opts.Yes)
			if err != nil {
				return serveSetupListen{}, NewExitCodeError(1, err)
			}
			if err := writeServeSetupListenSetting(st, selectedAddress); err != nil {
				return serveSetupListen{}, NewExitCodeError(1, fmt.Errorf("保存管理页面地址失败：%w", err))
			}
			changed = true
		}
	}
	_, plan, err = mcpserver.ReadWebUIListenPlan(st)
	if err != nil {
		return serveSetupListen{}, NewExitCodeError(1, fmt.Errorf("推导管理页面地址失败：%w", err))
	}
	if changed {
		writeServeSetupStep(output, 5, fmt.Sprintf("已保存管理页面地址：%s。", selectedAddress))
	} else if manualListen != "" {
		writeServeSetupStep(output, 5, fmt.Sprintf("管理页面地址已经设置，当前是：%s。", manualListen))
	} else {
		writeServeSetupStep(output, 5, fmt.Sprintf("管理页面地址：%s。", selectedAddress))
	}
	primary := selectedAddress
	if primary == "" || net.ParseIP(primary).IsLoopback() {
		if address := firstNonLoopbackAddress(plan.Addresses); address != "" {
			primary = address
		} else {
			primary = "127.0.0.1"
		}
	}
	return serveSetupListen{
		Port: port, Addresses: plan.Addresses, Primary: primary,
		Open:    firstNonLoopbackAddress(plan.Addresses) != "",
		Changed: changed,
	}, nil
}

func writeServeSetupListenSetting(st *store.Store, address string) error {
	manager := ops.NewWithSettingInputs(st, ops.SettingInputsFromEnv())
	return manager.SetSetting("serve.ui_listen", address, ops.CLISource())
}

func firstNonLoopbackAddress(addresses []string) string {
	for _, address := range addresses {
		if ip := net.ParseIP(address); ip != nil && !ip.IsLoopback() {
			return address
		}
	}
	return ""
}

func chooseServeSetupAddress(output io.Writer, questions *serveSetupQuestions, candidates []string, useDefault bool) (string, error) {
	if len(candidates) == 1 || useDefault {
		return candidates[0], nil
	}
	for index, address := range candidates {
		fmt.Fprintf(output, "%d. %s\n", index+1, address)
	}
	for {
		line, err := questions.readLine()
		if err != nil {
			return "", fmt.Errorf("读取地址选择失败：%w", err)
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			return candidates[0], nil
		}
		choice, err := strconv.Atoi(trimmed)
		if err == nil && choice >= 1 && choice <= len(candidates) {
			return candidates[choice-1], nil
		}
		fmt.Fprintln(output, "请输入列表里的编号，或直接按回车使用第一个。")
	}
}

func runServeSetupService(output io.Writer, questions *serveSetupQuestions, opts serveSetupOptions, listen serveSetupListen, servePort int, serveHost string) error {
	if err := configureServeSetupFirewall(output, questions, opts, listen, servePort, serveHost); err != nil {
		return err
	}
	state, err := serveSetupDependencies.ServiceStatus()
	if err != nil {
		return NewExitCodeError(1, fmt.Errorf("读取系统服务状态失败：%w", err))
	}
	if state.Installed && state.Running {
		writeServeSetupStep(output, 6, "系统服务已在运行，跳过重新安装。")
		if listen.Changed {
			fmt.Fprintln(output, "管理页面地址约 5 秒内自动生效，不需要重启中心机。")
		}
	} else {
		if err := serveSetupDependencies.InstallService(opts.Addr); err != nil {
			return NewExitCodeError(1, fmt.Errorf("安装并启动系统服务失败：%w", err))
		}
		writeServeSetupStep(output, 6, "已注册系统服务，并已启动。")
	}

	lanAddress := firstNonLoopbackAddress(listen.Addresses)
	now := serveSetupDependencies.Now
	started := now()
	for {
		// 证书由刚启动的服务自己生成，头几百毫秒可能还读不到，继续等。
		fingerprint, certErr := serveSetupDependencies.CertificateFingerprint()
		if certErr == nil && serveSetupDependencies.ProbeWebUI("127.0.0.1", listen.Port, fingerprint) &&
			(!listen.Open || lanAddress == "" || serveSetupDependencies.ProbeWebUI(lanAddress, listen.Port, fingerprint)) {
			return nil
		}
		if now().Sub(started) >= 30*time.Second {
			break
		}
		serveSetupDependencies.Sleep(500 * time.Millisecond)
	}
	fmt.Fprintln(output, "30 秒内没有确认管理页面可以打开。")
	fmt.Fprintln(output, "请运行下面这条命令查看系统服务状态：")
	statusCommand, commandErr := serveSetupExecutableCommand("serve", "status")
	if commandErr != nil {
		return NewExitCodeError(1, commandErr)
	}
	fmt.Fprintf(output, "  %s\n", statusCommand)
	if lines, logErr := serveSetupDependencies.ServiceLogLines(); logErr != nil {
		fmt.Fprintf(output, "读取系统服务日志失败：%v\n", logErr)
	} else if len(lines) > 0 {
		fmt.Fprintln(output, "系统服务日志最后 5 行：")
		for _, line := range lines {
			fmt.Fprintf(output, "  %s\n", line)
		}
	}
	return NewExitCodeError(1, errors.New("管理页面没有在 30 秒内变得可访问"))
}

func configureServeSetupFirewall(output io.Writer, questions *serveSetupQuestions, opts serveSetupOptions, listen serveSetupListen, servePort int, serveHost string) error {
	firewallServePort := 0
	if !serveSetupAddressIsLoopback(serveHost) {
		firewallServePort = servePort
	}
	firewallWebUIPort := 0
	if listen.Open {
		firewallWebUIPort = listen.Port
	}
	if firewallServePort == 0 && firewallWebUIPort == 0 {
		return nil
	}
	switch serveSetupDependencies.OperatingSystem() {
	case "windows":
		allow, err := serveSetupWindowsFirewallAllowed(questions, opts, firewallServePort, firewallWebUIPort)
		if err != nil {
			return NewExitCodeError(1, err)
		}
		if !allow {
			return nil
		}
		warning, firewallErr := serveSetupDependencies.ConfigureWindowsFirewall(firewallServePort, firewallWebUIPort)
		if firewallErr != nil {
			return NewExitCodeError(1, fmt.Errorf("设置 Windows 防火墙失败：%w", firewallErr))
		}
		if warning != "" {
			fmt.Fprintln(output, warning)
		}
	case "linux":
		lines, adviceErr := serveSetupDependencies.LinuxFirewallAdvice(firewallServePort, firewallWebUIPort)
		if adviceErr != nil {
			return NewExitCodeError(1, fmt.Errorf("检查 Linux 防火墙失败：%w", adviceErr))
		}
		if len(lines) > 0 {
			fmt.Fprintln(output, "这台电脑的防火墙可能拦截连接。请运行下面这些命令放行：")
			for _, line := range lines {
				fmt.Fprintf(output, "  %s\n", line)
			}
		}
	}
	return nil
}

func serveSetupWindowsFirewallAllowed(questions *serveSetupQuestions, opts serveSetupOptions, servePort, webUIPort int) (bool, error) {
	switch opts.AllowFirewall {
	case "yes":
		return true, nil
	case "no":
		return false, nil
	}
	if opts.Yes {
		return true, nil
	}
	portText := ""
	if servePort > 0 {
		portText = fmt.Sprintf("TCP %d、UDP %d", servePort, servePort)
	}
	if webUIPort > 0 {
		if portText != "" {
			portText += " 和"
		}
		portText += fmt.Sprintf("管理页面端口 %d", webUIPort)
	}
	return questions.askYesNo(
		fmt.Sprintf("允许 Windows 防火墙放行 %s 吗？[Y/n]", portText),
		"--allow-firewall yes|no 或 --yes",
	)
}

func writeServeSetupSuccess(output io.Writer, listen serveSetupListen, masterKeyPath string) error {
	fingerprint, err := serveSetupDependencies.CertificateFingerprint()
	if err != nil {
		return NewExitCodeError(1, fmt.Errorf("读取证书公钥指纹失败：%w", err))
	}
	address := listen.Primary
	if address == "" {
		address = "127.0.0.1"
	}
	url := "https://" + net.JoinHostPort(address, strconv.Itoa(listen.Port)) + "/ui/"
	fmt.Fprintln(output)
	fmt.Fprintln(output, "中心机已经装好，开机会自动启动。")
	fmt.Fprintln(output)
	fmt.Fprintf(output, "管理页面：  %s\n", url)
	if net.ParseIP(address).IsLoopback() {
		fmt.Fprintln(output, "            目前只允许这台电脑打开管理页面。")
	} else {
		fmt.Fprintln(output, "            在同一网络的任何一台电脑或手机的浏览器里打开。")
	}
	fmt.Fprintln(output)
	fmt.Fprintln(output, "第一次打开时，浏览器会提示「连接不是私密连接」。这是正常的：中心机用的是自己生成的证书。点「高级」，再点「继续前往」。")
	fmt.Fprintln(output, "想核对的话，证书公钥指纹是：")
	fmt.Fprintf(output, "  %s\n", fingerprint)
	fmt.Fprintln(output)
	fmt.Fprintln(output, "接下来：用刚才设的管理密码登录，照着主页的两步做。")
	fmt.Fprintln(output)
	fmt.Fprintf(output, "请备份主密钥文件：%s\n", masterKeyPath)
	fmt.Fprintln(output, "丢了它，保存的服务器信息就打不开了。")
	return nil
}

// serveSetupQuestions 封装一次安装过程的终端问答与标准输入读取。
type serveSetupQuestions struct {
	output   io.Writer
	reader   *bufio.Reader
	terminal bool
}

func newServeSetupQuestions(output io.Writer, input io.Reader, terminal bool) *serveSetupQuestions {
	return &serveSetupQuestions{output: output, reader: bufio.NewReader(input), terminal: terminal}
}

func (q *serveSetupQuestions) readLine() (string, error) {
	for {
		line, err := q.reader.ReadString('\n')
		if err == nil || (err == io.EOF && line != "") {
			return line, nil
		}
		if err == io.EOF {
			return "", errors.New("标准输入提前结束")
		}
		return "", err
	}
}

func (q *serveSetupQuestions) askYesNo(question, missingParameterAdvice string) (bool, error) {
	if !q.terminal {
		return false, fmt.Errorf("标准输入不是终端，无法回答提问。请加 %s", missingParameterAdvice)
	}
	for {
		fmt.Fprint(q.output, question+" ")
		line, err := q.readLine()
		if err != nil {
			return false, fmt.Errorf("读取回答失败：%w", err)
		}
		answer := strings.ToLower(strings.TrimSpace(line))
		switch answer {
		case "", "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
		fmt.Fprintln(q.output, "请输入 y 或 n，或直接按回车使用默认答案。")
	}
}

func readerIsTerminal(input io.Reader) bool {
	file, ok := input.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

func serveSetupReadPassword(output io.Writer, prompt string) ([]byte, error) {
	fmt.Fprint(output, prompt)
	password, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(output)
	return password, err
}
