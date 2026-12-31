package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"ssh-manager-mcp/internal/machineinit"
	"ssh-manager-mcp/internal/roles"
)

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

var errFakePermissionDeniedForUITest = &permissionDeniedForUITest{}

type permissionDeniedForUITest struct{}

func (*permissionDeniedForUITest) Error() string { return "permission denied" }
