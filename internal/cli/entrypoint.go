package cli

import (
	"bufio"
	"fmt"
	"io"

	"github.com/inconshreveable/mousetrap"
	"github.com/spf13/cobra"
)

func init() {
	// Cobra 自带的 Windows mousetrap 只打印英文提示然后 os.Exit(1)，任何
	// RunE 都来不及执行。这里必须先关掉它，双击启动才能走下面的 `sshmgr ui`
	// 等效入口。
	cobra.MousetrapHelpText = ""
}

// 运行入口的三个可替换依赖：双击检测、等待回车、启动管理界面。测试注入
// 替身，不依赖真实的 Windows 资源管理器和浏览器。
var (
	entryStartedByExplorer = mousetrap.StartedByExplorer
	entryWaitForEnter      = defaultEntryWaitForEnter
	entryRunUI             = func(cmd *cobra.Command) error { return runUICommand(cmd, "") }
)

// rootEntrypointAction 是无参数运行根命令时的去向。
type rootEntrypointAction int

const (
	// rootEntrypointHelp 在终端里显示帮助。
	rootEntrypointHelp rootEntrypointAction = iota
	// rootEntrypointUI 是 Windows 资源管理器双击启动时的去向。
	rootEntrypointUI
)

// rootEntrypointActionFor 是纯函数：Windows 资源管理器双击且没有参数时等同
// 运行 `sshmgr ui`；终端里无参数仍显示帮助。
func rootEntrypointActionFor(argumentCount int, startedByExplorer bool) rootEntrypointAction {
	if argumentCount == 0 && startedByExplorer {
		return rootEntrypointUI
	}
	return rootEntrypointHelp
}

// runRootEntrypoint 是根命令无参数时的入口。
func runRootEntrypoint(cmd *cobra.Command, args []string) error {
	if rootEntrypointActionFor(len(args), entryStartedByExplorer()) == rootEntrypointUI {
		return runRootFromExplorer(cmd)
	}
	return cmd.Help()
}

// runRootFromExplorer 处理双击启动：提示窗口必须保持打开，然后启动管理
// 界面；出错时等用户按回车，避免窗口一闪而过。
func runRootFromExplorer(cmd *cobra.Command) error {
	fmt.Fprintln(cmd.OutOrStdout(), "请保持这个窗口打开，关闭窗口就会停止管理界面。")
	err := entryRunUI(cmd)
	if err != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), "出错：按回车键关闭这个窗口。")
		entryWaitForEnter(cmd.InOrStdin())
	}
	return err
}

// defaultEntryWaitForEnter 读到回车或输入结束为止。
func defaultEntryWaitForEnter(input io.Reader) {
	_, _ = bufio.NewReader(input).ReadString('\n')
}
