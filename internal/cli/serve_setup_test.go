package cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/machineinit"
	"ssh-manager-mcp/internal/mcpserver"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/store"
)

func prepareServeSetupEnv(t *testing.T) (string, []byte) {
	t.Helper()
	root := t.TempDir()
	masterKey, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(root, "store.db")
	withEnv(t, map[string]string{
		"SSHMGR_VAULT_ROOT":    root,
		"SSHMGR_CONFIG_ROOT":   filepath.Join(root, "config"),
		"SSHMGR_STORE":         dbPath,
		"SSHMGR_FILEKEY_PATH":  filepath.Join(root, "master.key.plain"),
		"SSHMGR_MASTERKEY_HEX": "",
		"SSHMGR_SERVE_CERT":    filepath.Join(root, "serve-cert.pem"),
		"SSHMGR_SERVE_KEY":     filepath.Join(root, "serve-key.pem"),
		"SSHMGR_SERVE_MARKER":  filepath.Join(root, "serve-cert.init"),
	})
	st, err := store.Open(dbPath, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "master.key.plain"), masterKey, 0o600); err != nil {
		t.Fatal(err)
	}
	return dbPath, masterKey
}

func injectServeSetupDependencies(t *testing.T, change func(*serveSetupDeps)) {
	t.Helper()
	previous := serveSetupDependencies
	deps := defaultServeSetupDependencies()
	deps.AdminAllowed = func() (bool, error) { return true, nil }
	deps.UserVaultDir = func() (string, error) { return "", nil }
	deps.UserAIConfigNeedsReset = func() (bool, error) { return false, nil }
	deps.LocalAddressCandidates = func() []string { return []string{"192.0.2.10"} }
	deps.CertificateFingerprint = func() (string, error) { return "sha256:" + strings.Repeat("a", 64), nil }
	deps.ProbeWebUI = func(string, int, string) bool { return true }
	deps.Sleep = func(time.Duration) {}
	deps.InputIsTerminal = func(io.Reader) bool { return false }
	deps.OperatingSystem = func() string { return "linux" }
	deps.ServiceStatus = func() (serveSetupServiceState, error) {
		return serveSetupServiceState{}, nil
	}
	deps.InstallService = func(string) error { return nil }
	if change != nil {
		change(&deps)
	}
	serveSetupDependencies = deps
	t.Cleanup(func() { serveSetupDependencies = previous })
}

func TestServeSetupFullInstall(t *testing.T) {
	dbPath, masterKey := prepareServeSetupEnv(t)
	installed := ""
	firewallServePort, firewallWebUIPort := 0, 0
	probedAddresses := make([]string, 0, 2)
	injectServeSetupDependencies(t, func(deps *serveSetupDeps) {
		deps.ServiceStatus = func() (serveSetupServiceState, error) {
			return serveSetupServiceState{}, nil
		}
		deps.InstallService = func(addr string) error {
			installed = addr
			return nil
		}
		deps.LinuxFirewallAdvice = func(servePort, webUIPort int) ([]string, error) {
			firewallServePort, firewallWebUIPort = servePort, webUIPort
			return []string{"sudo ufw allow 7878/tcp"}, nil
		}
		deps.ProbeWebUI = func(address string, port int, fingerprint string) bool {
			probedAddresses = append(probedAddresses, address)
			return fingerprint == "sha256:"+strings.Repeat("a", 64)
		}
	})

	output := &bytes.Buffer{}
	err := runServeSetup(output, strings.NewReader("admin-password\n"), serveSetupOptions{
		Yes: true, PasswordStdin: true, Addr: "0.0.0.0:7878",
	})
	if err != nil {
		t.Fatalf("全新安装应成功：%v\n输出：\n%s", err, output)
	}
	got := output.String()
	for _, want := range []string{
		"1/6 已确认管理员权限。", "2/6 没有发现需要搬入的单机数据。",
		"3/6 已把这台电脑设为中心机，原有数据保持不变。", "4/6 已保存管理密码。",
		"5/6 已保存管理页面地址：192.0.2.10。", "6/6 已注册系统服务，并已启动。",
		"中心机已经装好", "https://192.0.2.10:7879/ui/", "证书公钥指纹",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("输出应包含 %q：\n%s", want, got)
		}
	}
	if installed != "0.0.0.0:7878" {
		t.Fatalf("应按参数安装服务，实际 %q", installed)
	}
	if firewallServePort != 7878 || firewallWebUIPort != 7879 {
		t.Fatalf("Linux 应放行中心机与开放的管理页面端口，实际中心机=%d 管理页面=%d", firewallServePort, firewallWebUIPort)
	}
	if len(probedAddresses) != 2 || probedAddresses[0] != "127.0.0.1" || probedAddresses[1] != "192.0.2.10" {
		t.Fatalf("应探测本机与局域网地址，实际 %v", probedAddresses)
	}
	if !strings.Contains(got, "开机会自动启动。\n\n管理页面") ||
		!strings.Contains(got, "两步做。\n\n请备份主密钥文件") {
		t.Fatalf("结束总结的各段之间应空一行：\n%s", got)
	}

	state, err := roles.Load()
	if err != nil {
		t.Fatal(err)
	}
	if state == nil || state.Role != roles.RoleServer || !state.SetupComplete {
		t.Fatalf("应写入中心机角色，实际 %+v", state)
	}
	st, err := store.Open(dbPath, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	passwordSet, err := st.WebAdminPasswordIsSet()
	if err != nil {
		t.Fatal(err)
	}
	if !passwordSet {
		t.Fatal("应保存管理密码")
	}
	_, manualListen, err := mcpserver.ReadWebUIConfig(st)
	if err != nil {
		t.Fatal(err)
	}
	if manualListen != "192.0.2.10" {
		t.Fatalf("管理页面地址应为 192.0.2.10，实际 %q", manualListen)
	}
}

func TestServeSetupRepeatedRunSkipsCompletedSteps(t *testing.T) {
	dbPath, masterKey := prepareServeSetupEnv(t)
	if _, err := machineinit.Initialize(roles.RoleServer); err != nil {
		t.Fatal(err)
	}
	if _, err := machineinit.SetAdminPassword([]byte("admin-password"), serveAdminAuditRow("admin.password_set", nil)); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dbPath, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting("serve.ui_listen", "192.0.2.10"); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	installed := false
	injectServeSetupDependencies(t, func(deps *serveSetupDeps) {
		deps.ServiceStatus = func() (serveSetupServiceState, error) {
			return serveSetupServiceState{Installed: true, Running: true}, nil
		}
		deps.InstallService = func(string) error {
			installed = true
			return nil
		}
		deps.LinuxFirewallAdvice = func(int, int) ([]string, error) { return nil, nil }
	})

	output := &bytes.Buffer{}
	err = runServeSetup(output, strings.NewReader(""), serveSetupOptions{
		Yes: true, Addr: "0.0.0.0:7878",
	})
	if err != nil {
		t.Fatalf("重复运行应成功：%v\n输出：\n%s", err, output)
	}
	got := output.String()
	for _, want := range []string{
		"3/6 加密存储已经存在，跳过。", "4/6 管理密码已经设置，跳过。",
		"5/6 管理页面地址已经设置，当前是：192.0.2.10。", "6/6 系统服务已在运行，跳过重新安装。",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("重复运行输出应包含 %q：\n%s", want, got)
		}
	}
	if installed {
		t.Fatal("服务已安装且运行时不应重新安装")
	}
}

func TestServeSetupPasswordMismatchRetriesThreeTimes(t *testing.T) {
	prepareServeSetupEnv(t)
	values := [][]byte{
		[]byte("first"), []byte("second"),
		[]byte("first"), []byte("second"),
		[]byte("first"), []byte("second"),
	}
	calls := 0
	injectServeSetupDependencies(t, func(deps *serveSetupDeps) {
		deps.InputIsTerminal = func(io.Reader) bool { return true }
		deps.ReadPassword = func(output io.Writer, prompt string) ([]byte, error) {
			value := values[calls]
			calls++
			return value, nil
		}
	})

	output := &bytes.Buffer{}
	err := runServeSetup(output, strings.NewReader("\n"), serveSetupOptions{Addr: "0.0.0.0:7878"})
	if err == nil || !strings.Contains(err.Error(), "连续三次") {
		t.Fatalf("三次输入不一致应失败，实际错误：%v\n输出：\n%s", err, output)
	}
	if calls != len(values) {
		t.Fatalf("应读取三组密码，实际读取 %d 次", calls)
	}
	if !strings.Contains(output.String(), "管理密码不能为空，或者两次输入不一致") {
		t.Fatalf("每次失败后应说明原因，输出：\n%s", output)
	}
}

func TestServeSetupWithoutAdminPermissionFailsAndPrintsCommandOnce(t *testing.T) {
	prepareServeSetupEnv(t)
	initializeCalled := false
	injectServeSetupDependencies(t, func(deps *serveSetupDeps) {
		deps.AdminAllowed = func() (bool, error) { return false, nil }
		deps.ExecutablePath = func() (string, error) { return "/usr/local/bin/sshmgr", nil }
		deps.Initialize = func(roles.Role) (machineinit.Result, error) {
			initializeCalled = true
			return machineinit.Result{}, nil
		}
	})

	root := NewRootCmd()
	output := &bytes.Buffer{}
	errorOutput := &bytes.Buffer{}
	root.SetOut(output)
	root.SetErr(errorOutput)
	root.SetIn(strings.NewReader(""))
	root.SetArgs([]string{"serve", "setup", "--yes", "--addr", "0.0.0.0:7878"})
	err := root.Execute()
	if ExitCodeFor(err) != 1 {
		t.Fatalf("无权限时退出码应为 1，实际 %d（错误：%v）", ExitCodeFor(err), err)
	}
	got := output.String()
	if !strings.Contains(got, "sudo \"/usr/local/bin/sshmgr\" serve setup") {
		t.Fatalf("应打印完整的 sudo 命令：%s", got)
	}
	if strings.Count(got+errorOutput.String(), "sudo \"/usr/local/bin/sshmgr\" serve setup") != 1 {
		t.Fatalf("无权限提示命令只应打印一遍，输出：\n%s\n错误输出：\n%s", got, errorOutput)
	}
	if strings.Count(errorOutput.String(), "安装没有继续") != 1 {
		t.Fatalf("错误信息只应打印一遍，错误输出：\n%s", errorOutput)
	}
	if initializeCalled {
		t.Fatal("无权限时不应做任何写入")
	}
}

func createServeSetupSourceVault(t *testing.T, dir string) {
	t.Helper()
	masterKey, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "store.db")
	st, err := store.Open(dbPath, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddServer(&models.Server{Name: "web", User: "root", Host: "192.0.2.10", Port: 22}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "master.key.plain"), masterKey, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestServeSetupSudoMigratesUserVault(t *testing.T) {
	dbPath, masterKey := prepareServeSetupEnv(t)
	if err := os.Remove(dbPath); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(filepath.Dir(dbPath), "master.key.plain"))
	userVault := filepath.Join(t.TempDir(), "vault")
	if err := os.MkdirAll(userVault, 0o700); err != nil {
		t.Fatal(err)
	}
	createServeSetupSourceVault(t, userVault)
	injectServeSetupDependencies(t, func(deps *serveSetupDeps) {
		deps.UserVaultDir = func() (string, error) { return userVault, nil }
		deps.UserAIConfigNeedsReset = func() (bool, error) { return true, nil }
		deps.ServiceStatus = func() (serveSetupServiceState, error) {
			return serveSetupServiceState{Installed: true, Running: true}, nil
		}
		deps.LinuxFirewallAdvice = func(int, int) ([]string, error) { return nil, nil }
	})

	output := &bytes.Buffer{}
	err := runServeSetup(output, strings.NewReader("admin-password\n"), serveSetupOptions{
		MigrateFromUser: "yes", PasswordStdin: true, UIAddress: "local", Addr: "0.0.0.0:7878",
	})
	if err != nil {
		t.Fatalf("sudo 迁移应成功：%v\n输出：\n%s", err, output)
	}
	got := output.String()
	for _, want := range []string{"2/6 已把 1 台服务器搬入中心机。", "AI 工具配置会找不到旧的单机数据"} {
		if !strings.Contains(got, want) {
			t.Fatalf("迁移输出应包含 %q：\n%s", want, got)
		}
	}
	for _, path := range []string{filepath.Join(userVault, "store.db"), filepath.Join(userVault, "master.key.plain")} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("校验通过后应删除旧文件 %s，错误：%v", path, err)
		}
	}
	st, err := store.Open(dbPath, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	servers, err := st.ListServers()
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 1 || servers[0].Name != "web" {
		t.Fatalf("迁移后目标数据应有一台服务器，实际 %+v", servers)
	}
}

func TestServeSetupNonTerminalMissingAnswersNamesRequiredFlags(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(t *testing.T) string
		options serveSetupOptions
		want    string
	}{
		{
			name: "缺少是否搬入单机数据的答案",
			prepare: func(t *testing.T) string {
				userVault := filepath.Join(t.TempDir(), "vault")
				if err := os.MkdirAll(userVault, 0o700); err != nil {
					t.Fatal(err)
				}
				createServeSetupSourceVault(t, userVault)
				injectServeSetupDependencies(t, func(deps *serveSetupDeps) {
					deps.UserVaultDir = func() (string, error) { return userVault, nil }
				})
				if err := os.Remove(os.Getenv("SSHMGR_STORE")); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(os.Getenv("SSHMGR_FILEKEY_PATH")); err != nil {
					t.Fatal(err)
				}
				return userVault
			},
			options: serveSetupOptions{Addr: "0.0.0.0:7878"},
			want:    "--migrate-from-user",
		},
		{
			name: "缺少管理页面开放范围答案",
			prepare: func(t *testing.T) string {
				prepareServeSetupEnv(t)
				return ""
			},
			options: serveSetupOptions{PasswordStdin: true, Addr: "0.0.0.0:7878"},
			want:    "--ui-address",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			prepareServeSetupEnv(t)
			injectServeSetupDependencies(t, nil)
			test.prepare(t)
			output := &bytes.Buffer{}
			err := runServeSetup(output, strings.NewReader("admin-password\n"), test.options)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("非终端缺少回答应提示 %s，实际错误：%v\n输出：\n%s", test.want, err, output)
			}
		})
	}
}

func TestServeSetupLocalOnly(t *testing.T) {
	dbPath, masterKey := prepareServeSetupEnv(t)
	firewallServePort, firewallWebUIPort := -1, -1
	probedAddresses := make([]string, 0, 1)
	injectServeSetupDependencies(t, func(deps *serveSetupDeps) {
		deps.ServiceStatus = func() (serveSetupServiceState, error) {
			return serveSetupServiceState{}, nil
		}
		deps.ProbeWebUI = func(address string, port int, fingerprint string) bool {
			probedAddresses = append(probedAddresses, address)
			return true
		}
		deps.LinuxFirewallAdvice = func(servePort, webUIPort int) ([]string, error) {
			firewallServePort, firewallWebUIPort = servePort, webUIPort
			return []string{"sudo ufw allow 7878/tcp", "sudo ufw allow 7878/udp"}, nil
		}
	})

	output := &bytes.Buffer{}
	err := runServeSetup(output, strings.NewReader("admin-password\n"), serveSetupOptions{
		PasswordStdin: true, UIAddress: "local", Addr: "0.0.0.0:7878",
	})
	if err != nil {
		t.Fatalf("只开放本机应成功：%v\n输出：\n%s", err, output)
	}
	got := output.String()
	if !strings.Contains(got, "目前只允许这台电脑打开管理页面") {
		t.Fatalf("只开放本机时应明确说明范围：%s", got)
	}
	if firewallServePort != 7878 || firewallWebUIPort != 0 {
		t.Fatalf("管理页面只开放本机时仍应放行中心机 TCP/UDP，且不放行管理页面端口，实际中心机=%d 管理页面=%d", firewallServePort, firewallWebUIPort)
	}
	if len(probedAddresses) != 1 || probedAddresses[0] != "127.0.0.1" {
		t.Fatalf("只应探测本机地址，实际 %v", probedAddresses)
	}
	st, err := store.Open(dbPath, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_, manualListen, err := mcpserver.ReadWebUIConfig(st)
	if err != nil {
		t.Fatal(err)
	}
	if manualListen != "127.0.0.1" {
		t.Fatalf("local 应写入 127.0.0.1，实际 %q", manualListen)
	}
}

func TestServeSetupLoopbackAddrSkipsFirewall(t *testing.T) {
	prepareServeSetupEnv(t)
	firewallCalled := false
	installed := ""
	injectServeSetupDependencies(t, func(deps *serveSetupDeps) {
		deps.LinuxFirewallAdvice = func(int, int) ([]string, error) {
			firewallCalled = true
			return nil, nil
		}
		deps.InstallService = func(addr string) error {
			installed = addr
			return nil
		}
	})

	output := &bytes.Buffer{}
	err := runServeSetup(output, strings.NewReader("admin-password\n"), serveSetupOptions{
		PasswordStdin: true, UIAddress: "local", Addr: "127.0.0.1:7878",
	})
	if err != nil {
		t.Fatalf("回环监听应成功：%v\n输出：\n%s", err, output)
	}
	if firewallCalled {
		t.Fatal("系统服务和管理页面都只监听回环地址时，不应处理防火墙")
	}
	if installed != "127.0.0.1:7878" {
		t.Fatalf("应按参数安装服务，实际 %q", installed)
	}
}

func TestServeSetupMacOSDoesNotAskAboutFirewall(t *testing.T) {
	prepareServeSetupEnv(t)
	linuxFirewallCalled := false
	injectServeSetupDependencies(t, func(deps *serveSetupDeps) {
		deps.OperatingSystem = func() string { return "darwin" }
		deps.InputIsTerminal = func(io.Reader) bool { return true }
		deps.LinuxFirewallAdvice = func(int, int) ([]string, error) {
			linuxFirewallCalled = true
			return nil, nil
		}
	})

	output := &bytes.Buffer{}
	err := runServeSetup(output, strings.NewReader("admin-password\n"), serveSetupOptions{
		PasswordStdin: true, UIAddress: "local", Addr: "0.0.0.0:7878",
	})
	if err != nil {
		t.Fatalf("macOS 不应因防火墙提问中断：%v\n输出：\n%s", err, output)
	}
	if linuxFirewallCalled || strings.Contains(output.String(), "Windows 防火墙") {
		t.Fatalf("macOS 不应提问或检查防火墙，输出：\n%s", output)
	}
}

func TestServeSetupWindowsFirewallPromptUsesActualPortsAndRunsBeforeInstall(t *testing.T) {
	dbPath, masterKey := prepareServeSetupEnv(t)
	st, err := store.Open(dbPath, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting("serve.ui_port", "9799"); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	sequence := make([]string, 0, 2)
	firewallServePort, firewallWebUIPort := 0, 0
	injectServeSetupDependencies(t, func(deps *serveSetupDeps) {
		deps.OperatingSystem = func() string { return "windows" }
		deps.InputIsTerminal = func(io.Reader) bool { return true }
		deps.ExecutablePath = func() (string, error) { return `C:\Program Files\sshmgr.exe`, nil }
		deps.ConfigureWindowsFirewall = func(servePort, webUIPort int) (string, error) {
			sequence = append(sequence, "firewall")
			firewallServePort, firewallWebUIPort = servePort, webUIPort
			return "", nil
		}
		deps.InstallService = func(string) error {
			sequence = append(sequence, "install")
			return nil
		}
	})

	output := &bytes.Buffer{}
	err = runServeSetup(output, strings.NewReader("admin-password\ny\n"), serveSetupOptions{
		PasswordStdin: true, MigrateFromUser: "no", UIAddress: "192.0.2.10", Addr: "0.0.0.0:9788",
	})
	if err != nil {
		t.Fatalf("Windows 终端安装应成功：%v\n输出：\n%s", err, output)
	}
	got := output.String()
	wantPrompt := "允许 Windows 防火墙放行 TCP 9788、UDP 9788 和管理页面端口 9799 吗？"
	if !strings.Contains(got, wantPrompt) {
		t.Fatalf("Windows 防火墙提问应使用实际端口，想包含 %q：\n%s", wantPrompt, got)
	}
	if promptIndex, stepIndex := strings.Index(got, wantPrompt), strings.Index(got, "6/6"); promptIndex < 0 || stepIndex < 0 || promptIndex > stepIndex {
		t.Fatalf("防火墙提问应在第 6 步完成行之前，提问位置=%d 步骤位置=%d\n%s", promptIndex, stepIndex, got)
	}
	if len(sequence) != 2 || sequence[0] != "firewall" || sequence[1] != "install" {
		t.Fatalf("应先设置防火墙再安装服务，实际 %v", sequence)
	}
	if firewallServePort != 9788 || firewallWebUIPort != 9799 {
		t.Fatalf("Windows 应放行中心机与管理页面端口，实际中心机=%d 管理页面=%d", firewallServePort, firewallWebUIPort)
	}
}

func TestServeSetupWindowsYesDefaultsToAllowFirewall(t *testing.T) {
	prepareServeSetupEnv(t)
	firewallCalled := false
	installed := false
	injectServeSetupDependencies(t, func(deps *serveSetupDeps) {
		deps.OperatingSystem = func() string { return "windows" }
		deps.ConfigureWindowsFirewall = func(int, int) (string, error) {
			firewallCalled = true
			return "", nil
		}
		deps.InstallService = func(string) error {
			installed = true
			return nil
		}
	})

	output := &bytes.Buffer{}
	err := runServeSetup(output, strings.NewReader("admin-password\n"), serveSetupOptions{
		Yes: true, PasswordStdin: true, UIAddress: "local", Addr: "0.0.0.0:7878",
	})
	if err != nil {
		t.Fatalf("Windows --yes 应默认放行防火墙并成功：%v\n输出：\n%s", err, output)
	}
	if !firewallCalled || !installed {
		t.Fatalf("--yes 应默认设置防火墙并安装服务，防火墙=%t 安装=%t", firewallCalled, installed)
	}
}

func TestServeSetupWindowsNonTerminalWithoutFirewallAnswerFailsBeforeInstall(t *testing.T) {
	prepareServeSetupEnv(t)
	firewallCalled, installed := false, false
	injectServeSetupDependencies(t, func(deps *serveSetupDeps) {
		deps.OperatingSystem = func() string { return "windows" }
		deps.ConfigureWindowsFirewall = func(int, int) (string, error) {
			firewallCalled = true
			return "", nil
		}
		deps.InstallService = func(string) error {
			installed = true
			return nil
		}
	})

	output := &bytes.Buffer{}
	err := runServeSetup(output, strings.NewReader("admin-password\n"), serveSetupOptions{
		PasswordStdin: true, UIAddress: "local", Addr: "0.0.0.0:7878",
	})
	if ExitCodeFor(err) != 1 || !strings.Contains(err.Error(), "--allow-firewall yes|no") {
		t.Fatalf("非终端缺少防火墙答案应提示 --allow-firewall 并失败，实际错误：%v\n输出：\n%s", err, output)
	}
	if firewallCalled || installed {
		t.Fatalf("缺少答案时不应设置防火墙或安装服务，防火墙=%t 安装=%t", firewallCalled, installed)
	}
}

func TestServeSetupWindowsExplicitNoSkipsFirewall(t *testing.T) {
	prepareServeSetupEnv(t)
	firewallCalled, installed := false, false
	injectServeSetupDependencies(t, func(deps *serveSetupDeps) {
		deps.OperatingSystem = func() string { return "windows" }
		deps.ConfigureWindowsFirewall = func(int, int) (string, error) {
			firewallCalled = true
			return "", nil
		}
		deps.InstallService = func(string) error {
			installed = true
			return nil
		}
	})

	output := &bytes.Buffer{}
	err := runServeSetup(output, strings.NewReader("admin-password\n"), serveSetupOptions{
		PasswordStdin: true, AllowFirewall: "no", UIAddress: "local", Addr: "0.0.0.0:7878",
	})
	if err != nil {
		t.Fatalf("--allow-firewall no 应跳过防火墙并成功：%v\n输出：\n%s", err, output)
	}
	if firewallCalled || !installed {
		t.Fatalf("明确拒绝时不应设置防火墙，但应安装服务，防火墙=%t 安装=%t", firewallCalled, installed)
	}
}

func TestServeSetupProbeFailureShowsStatusCommandAndServiceLog(t *testing.T) {
	prepareServeSetupEnv(t)
	clock := time.Now()
	injectServeSetupDependencies(t, func(deps *serveSetupDeps) {
		deps.ExecutablePath = func() (string, error) { return "/usr/local/bin/sshmgr", nil }
		deps.LinuxFirewallAdvice = func(int, int) ([]string, error) { return nil, nil }
		deps.ProbeWebUI = func(string, int, string) bool { return false }
		deps.Now = func() time.Time {
			clock = clock.Add(31 * time.Second)
			return clock
		}
		deps.ServiceLogLines = func() ([]string, error) {
			return []string{"服务日志第一行", "服务日志第二行"}, nil
		}
	})

	output := &bytes.Buffer{}
	err := runServeSetup(output, strings.NewReader("admin-password\n"), serveSetupOptions{
		PasswordStdin: true, UIAddress: "local", Addr: "0.0.0.0:7878",
	})
	if ExitCodeFor(err) != 1 {
		t.Fatalf("管理页面探测失败应以退出码 1 结束，实际 %d（错误：%v）", ExitCodeFor(err), err)
	}
	got := output.String()
	for _, want := range []string{
		"sudo \"/usr/local/bin/sshmgr\" serve status",
		"系统服务日志最后 5 行", "服务日志第一行", "服务日志第二行",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("探测失败输出应包含 %q：\n%s", want, got)
		}
	}
}

func TestServeSetupHelpUsesChinese(t *testing.T) {
	root := NewRootCmd()
	output := &bytes.Buffer{}
	root.SetOut(output)
	root.SetArgs([]string{"serve", "setup", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatalf("查看帮助失败：%v", err)
	}
	got := output.String()
	for _, want := range []string{"一条命令安装中心机", "--password-stdin", "--ui-address", "--migrate-from-user", "--allow-firewall"} {
		if !strings.Contains(got, want) {
			t.Fatalf("帮助应包含 %q：\n%s", want, got)
		}
	}
}

func TestServeSetupCommandFollowsOperatingSystem(t *testing.T) {
	tests := []struct {
		name            string
		operatingSystem string
		executablePath  string
		arguments       []string
		want            string
	}{
		{
			name:            "Linux 安装命令",
			operatingSystem: "linux",
			executablePath:  "/usr/local/bin/sshmgr",
			arguments:       []string{"serve", "setup"},
			want:            `sudo "/usr/local/bin/sshmgr" serve setup`,
		},
		{
			name:            "Linux 状态命令",
			operatingSystem: "linux",
			executablePath:  "/usr/local/bin/sshmgr",
			arguments:       []string{"serve", "status"},
			want:            `sudo "/usr/local/bin/sshmgr" serve status`,
		},
		{
			name:            "Windows 安装命令保留单反斜杠",
			operatingSystem: "windows",
			executablePath:  `C:\Program Files\sshmgr\sshmgr.exe`,
			arguments:       []string{"serve", "setup"},
			want:            `& "C:\Program Files\sshmgr\sshmgr.exe" serve setup`,
		},
		{
			name:            "Windows 状态命令保留单反斜杠",
			operatingSystem: "windows",
			executablePath:  `C:\sshmgr\sshmgr.exe`,
			arguments:       []string{"serve", "status"},
			want:            `& "C:\sshmgr\sshmgr.exe" serve status`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := serveSetupCommandForOS(test.operatingSystem, test.executablePath, test.arguments...); got != test.want {
				t.Fatalf("serveSetupCommandForOS(%q, %q, %v) = %q，应为 %q",
					test.operatingSystem, test.executablePath, test.arguments, got, test.want)
			}
		})
	}
}
