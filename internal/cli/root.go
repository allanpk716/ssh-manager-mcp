package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"ssh-manager-mcp/internal/buildinfo"
	"ssh-manager-mcp/internal/sshbroker"
	"ssh-manager-mcp/internal/updater"

	"github.com/spf13/cobra"
)

// rootCommand 在 Cobra 完成错误输出后执行根命令收尾动作。包装类型必须
// 覆盖 Execute 系列 方法；直接把收尾放在 PersistentPostRunE 无法覆盖
// RunE 返回错误的情况。
type rootCommand struct {
	*cobra.Command
}

func NewRootCmd() *rootCommand {
	root := &cobra.Command{
		Use:   "sshmgr",
		Short: "Encrypted SSH credential vault and broker (MCP)",
		Long: `第一次使用 sshmgr？请运行 ` + "`sshmgr ui`" + `，浏览器向导会带你完成初始化。
已经初始化过？运行 ` + "`sshmgr ui`" + ` 打开管理界面，或查看下面的命令列表。`,
		RunE: runRootEntrypoint,
	}
	root.AddCommand(versionCmd, newServersCmd(), newProfilesCmd(), newProjectsCmd(), newSecretsCmd(), newSitesCmd(), newNetworksCmd(), newDevicesCmd(), newSharesCmd(), newInventoryCmd(), newCacheTokensCmd(), newCacheCmd(), newPairCmd(), newGCCmd(), newAuditCmd(), newUnlockCmd(), newLockCmd(), newSSHCmd(), newMCPCmd(), newServeCmd(), newTunnelsCmd(), newExportCmd(), newImportCmd(), newBackupCmd(), newMigratePathCmd(), newTUICmd(), newUICmd(), newClearCmd(), newDoctorCmd(), newUpdateCmd(), newPolicyCmd(), newSettingsCmd(), newRoleCmd(), newInitCmd())
	// Runtime failures come from Run/RunE. Marking usage as silenced there
	// keeps flag and argument mistakes (which fail earlier) showing Usage while a
	// real runtime error no longer buries its message under a wall of help text.
	silenceUsageAfterCommandStarts(root)
	return &rootCommand{Command: root}
}

func (r *rootCommand) Execute() error {
	_, err := r.ExecuteC()
	return err
}

func (r *rootCommand) ExecuteContext(ctx context.Context) error {
	_, err := r.ExecuteContextC(ctx)
	return err
}

func (r *rootCommand) ExecuteContextC(ctx context.Context) (*cobra.Command, error) {
	if _, err := sshbroker.ResolveAddressTimeout(); err != nil {
		return nil, err
	}
	cmd, err := r.Command.ExecuteContextC(ctx)
	r.finish(cmd, err)
	return cmd, err
}

func (r *rootCommand) ExecuteC() (*cobra.Command, error) {
	if _, err := sshbroker.ResolveAddressTimeout(); err != nil {
		return nil, err
	}
	cmd, err := r.Command.ExecuteC()
	r.finish(cmd, err)
	return cmd, err
}

func (r *rootCommand) finish(cmd *cobra.Command, err error) {
	// Cobra 已经打印过的错误不再重复打印；只有命令自己关闭了 cobra 的错误
	// 输出（例如 ssh/tui）时才由这里补一行。版本提示仍排在错误之后。
	if err != nil && !errors.Is(err, flag.ErrHelp) && !cobraPrintedError(cmd, r.Command) {
		fmt.Fprintln(r.Command.ErrOrStderr(), err)
	}
	// 帮助与失败命令只负责展示帮助或错误；这时读取客户端版本没有诊断价值，
	// 也不应让参数错误触碰客户端缓存。
	if err != nil || commandShowsHelp(cmd) {
		return
	}
	writeClientVersionHint(cmd)
}

// cobraPrintedError reports whether cobra's Execute already wrote the error to
// standard error. Cobra prints unless the executed command or the root command
// silenced errors.
func cobraPrintedError(cmd, root *cobra.Command) bool {
	if cmd == nil {
		cmd = root
	}
	return !cmd.SilenceErrors && !root.SilenceErrors
}

// silenceUsageAfterCommandStarts wraps every command's Run/RunE so a failure
// produced by the command itself no longer prints Usage. Flag parsing and
// argument validation happen before Run, so their errors keep showing Usage.
func silenceUsageAfterCommandStarts(cmd *cobra.Command) {
	if cmd.Run != nil {
		run := cmd.Run
		cmd.Run = func(c *cobra.Command, args []string) {
			c.SilenceUsage = true
			run(c, args)
		}
	}
	if cmd.RunE != nil {
		runE := cmd.RunE
		cmd.RunE = func(c *cobra.Command, args []string) error {
			c.SilenceUsage = true
			return runE(c, args)
		}
	}
	for _, sub := range cmd.Commands() {
		silenceUsageAfterCommandStarts(sub)
	}
}

func commandShowsHelp(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	if help := cmd.Flags().Lookup("help"); help != nil && help.Value.String() == "true" {
		return true
	}
	return cmd.Name() == "help"
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print build version",
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Fprintln(cmd.OutOrStdout(), buildinfo.Version)
	},
}

// writeClientVersionHint 是根命令收尾时的客户端版本提示。它只做本地只读
// 诊断，不销毁过期缓存；update 与 doctor 已经展示两边版本，不再重复提示。
func writeClientVersionHint(cmd *cobra.Command) {
	if cmd == nil {
		return
	}
	if name := cmd.Name(); name == "update" || name == "doctor" {
		return
	}
	instance := ""
	if flag := cmd.Flags().Lookup("instance"); flag != nil {
		instance = flag.Value.String()
	}
	state, err := readClientVersionState(instance, io.Discard)
	if err != nil || !state.IsClient || state.Snapshot == nil {
		return
	}
	snap := state.Snapshot
	if hint := updater.VersionMismatchHint(
		buildinfo.Version, snap.RecommendedVersion, state.AuthorityTooOld(),
	); hint != "" {
		fmt.Fprintf(cmd.ErrOrStderr(), "%s\n", hint)
	}
}
