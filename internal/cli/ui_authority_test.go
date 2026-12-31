package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"ssh-manager-mcp/internal/machineinit"
	"ssh-manager-mcp/internal/roles"
)

func prepareUIUnreadableRoleFile(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("这个用例只复现 Unix 上系统目录属于 root、普通用户不可读的情况")
	}
	if os.Geteuid() == 0 {
		t.Skip("root 可以读取 0700 的 root 目录，无法复现普通用户视角")
	}
	userConfig := t.TempDir()
	t.Setenv("SSHMGR_CONFIG_ROOT", userConfig)
	t.Setenv("SSHMGR_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	root := t.TempDir()
	vaultDir := filepath.Join(root, "ssh-manager")
	if err := os.Mkdir(vaultDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rolePath := filepath.Join(vaultDir, "role.json")
	if err := os.WriteFile(rolePath, []byte(`{"role":"server","setup_complete":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// 目录保持 0700。非 root 测试进程无法创建其他用户拥有的目录，所以用
	// 0000 的 role.json 保证同一个读取路径确实返回权限不足。
	if err := os.Chmod(rolePath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(rolePath, 0o600) })
	t.Setenv("SSHMGR_STORE", filepath.Join(vaultDir, "store.db"))
}

func TestUICommandAuthorityRunningForOrdinaryUserOpensManagementPage(t *testing.T) {
	previousSnapshot := uiReadSnapshot
	uiReadSnapshot = func() (machineinit.StateSnapshot, error) {
		return machineinit.StateSnapshot{
			Role:          &roles.State{Role: roles.RoleServer, SetupComplete: true},
			VaultExists:   true,
			VaultOpenable: false,
			VaultOpenErr:  errFakePermissionDeniedForUITest,
			ServeWebUI: machineinit.ServeWebUIState{
				Port: 7879, Running: true,
			},
		}, nil
	}
	opened := ""
	previousBrowser := uiOpenBrowser
	uiOpenBrowser = func(target string) error {
		opened = target
		return nil
	}
	t.Cleanup(func() {
		uiReadSnapshot = previousSnapshot
		uiOpenBrowser = previousBrowser
	})

	cmd := &cobra.Command{RunE: func(command *cobra.Command, args []string) error {
		return runUICommand(command, "")
	}}
	output := &bytes.Buffer{}
	errorOutput := &bytes.Buffer{}
	cmd.SetOut(output)
	cmd.SetErr(errorOutput)
	cmd.SetIn(strings.NewReader(""))
	if err := cmd.Execute(); err != nil {
		t.Fatalf("普通用户在中心机上运行 ui 不应报权限错误：%v\n输出：\n%s", err, output)
	}
	if opened != "https://127.0.0.1:7879/ui/" {
		t.Fatalf("应打开默认管理页面，实际 %q", opened)
	}
	if !strings.Contains(output.String(), "这台电脑已经是中心机") ||
		!strings.Contains(output.String(), "https://127.0.0.1:7879/ui/") {
		t.Fatalf("终端应打印管理页面地址，实际：\n%s", output)
	}
}

func TestUIExecutableCommandFollowsOperatingSystem(t *testing.T) {
	tests := []struct {
		operatingSystem string
		executablePath  string
		arguments       []string
		want            string
	}{
		{"linux", "/usr/local/bin/sshmgr", []string{"serve", "status"}, `sudo "/usr/local/bin/sshmgr" serve status`},
		{"darwin", "/usr/local/bin/sshmgr", []string{"serve", "setup"}, `sudo "/usr/local/bin/sshmgr" serve setup`},
		{"windows", `C:\Program Files\sshmgr\sshmgr.exe`, []string{"serve", "status"}, `& "C:\Program Files\sshmgr\sshmgr.exe" serve status`},
		{"windows", `C:\sshmgr\sshmgr.exe`, []string{"serve", "admin", "set"}, `& "C:\sshmgr\sshmgr.exe" serve admin set`},
	}
	for _, test := range tests {
		if got := executableCommandForOS(test.operatingSystem, test.executablePath, test.arguments...); got != test.want {
			t.Fatalf("executableCommandForOS(%q, %q, %v) = %q，应为 %q",
				test.operatingSystem, test.executablePath, test.arguments, got, test.want)
		}
	}
}

func TestUICommandUnreadableRoleFileProbesRunningAuthority(t *testing.T) {
	prepareUIUnreadableRoleFile(t)
	if _, err := machineinit.ReadSnapshot(); !roles.IsRoleFilePermissionError(err) {
		t.Fatalf("应先得到 role.json 的权限错误，实际：%v", err)
	}

	previousProbe := uiProbeServeWebUI
	uiProbeServeWebUI = func() (machineinit.ServeWebUIState, error) {
		return machineinit.ServeWebUIState{
			Port:      7879,
			Addresses: []string{"127.0.0.1", "192.0.2.10"},
			Running:   true,
		}, nil
	}
	opened := ""
	previousBrowser := uiOpenBrowser
	uiOpenBrowser = func(target string) error {
		opened = target
		return nil
	}
	t.Cleanup(func() {
		uiProbeServeWebUI = previousProbe
		uiOpenBrowser = previousBrowser
	})

	output, err := runUICommandForUnreadableRoleFileTest(t)
	if err != nil {
		t.Fatalf("中心机在运行时不应报权限错误：%v\n输出：\n%s", err, output)
	}
	if opened != "https://192.0.2.10:7879/ui/" {
		t.Fatalf("应优先打开局域网地址，实际 %q", opened)
	}
	for _, want := range []string{
		"这台电脑已经是中心机", "https://192.0.2.10:7879/ui/", "https://127.0.0.1:7879/ui/",
	} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("输出应包含 %q，实际：\n%s", want, output)
		}
	}
}

func TestUICommandUnreadableRoleFileWhenAuthorityStopped(t *testing.T) {
	prepareUIUnreadableRoleFile(t)
	previousProbe := uiProbeServeWebUI
	uiProbeServeWebUI = func() (machineinit.ServeWebUIState, error) {
		return machineinit.ServeWebUIState{Port: 7879}, nil
	}
	previousExecutablePath := uiExecutablePath
	uiExecutablePath = func() (string, error) { return "/usr/local/bin/sshmgr", nil }
	t.Cleanup(func() {
		uiProbeServeWebUI = previousProbe
		uiExecutablePath = previousExecutablePath
	})

	output, err := runUICommandForUnreadableRoleFileTest(t)
	if ExitCodeFor(err) != 1 {
		t.Fatalf("中心机没有运行时应以退出码 1 结束，实际错误：%v", err)
	}
	for _, want := range []string{
		"这台电脑上已经装过中心机，但它现在没有运行。",
		"sudo \"/usr/local/bin/sshmgr\" serve status",
		"sudo \"/usr/local/bin/sshmgr\" serve setup",
	} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("输出应包含 %q，实际：\n%s", want, output)
		}
	}
}

func runUICommandForUnreadableRoleFileTest(t *testing.T) (*bytes.Buffer, error) {
	t.Helper()
	cmd := &cobra.Command{RunE: func(command *cobra.Command, args []string) error {
		return runUICommand(command, "")
	}}
	output := &bytes.Buffer{}
	errorOutput := &bytes.Buffer{}
	cmd.SetOut(output)
	cmd.SetErr(errorOutput)
	cmd.SetIn(strings.NewReader(""))
	return output, cmd.Execute()
}

var errFakePermissionDeniedForUITest = &permissionDeniedForUITest{}

type permissionDeniedForUITest struct{}

func (*permissionDeniedForUITest) Error() string { return "permission denied" }
