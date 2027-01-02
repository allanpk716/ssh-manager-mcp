package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/sharemanage"
	"ssh-manager-mcp/internal/sharemount"
	"ssh-manager-mcp/internal/store"
)

func newDevicesCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "devices", Short: "Manage topology devices"}
	cmd.AddCommand(devicesAddCmd(), devicesEditCmd(), devicesShowCmd(), devicesListCmd(), devicesRmCmd(), devicesMoveServerCmd(), newDevicesMemberCmd(), newDevicesLocalCmd(), devicesProbeCmd(), devicesLinkClientCmd())
	return cmd
}

func devicesLinkClientCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "link-client MACHINE CLIENT",
		Args:  cobra.ExactArgs(2),
		Short: "Associate a client instance with a machine",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := requireTopologyVault()
			if err != nil {
				return err
			}
			defer s.Close()
			client := args[1]
			device, err := s.EditDevice(args[0], store.DeviceChanges{Client: &client})
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "已把客户端实例 %s 关联到机器 %s\n", client, device.Name)
			return nil
		},
	}
}

func devicesListCmd() *cobra.Command {
	var site, network, instance string
	var unassigned bool
	c := &cobra.Command{
		Use:   "list [--site 地点路径] [--network 网络] [--unassigned] [--instance <name>]",
		Args:  cobra.NoArgs,
		Short: "List topology devices, optionally filtered",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, closeStore, err := openTopologyViewStore(instance)
			if err != nil {
				return err
			}
			defer closeStore()
			if err := refuseWhenClientCacheAuthorityTooOld(s); err != nil {
				return err
			}
			devices, err := s.ListDevices(store.DeviceFilter{
				Site: site, Network: network, Unassigned: unassigned,
			})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(devices) == 0 {
				fmt.Fprintln(out, "没有匹配的设备")
				return nil
			}
			tree, err := cliSiteTree(s)
			if err != nil {
				return err
			}
			if site == "" && network == "" && !unassigned {
				categorized := make([]*models.Device, 0, len(devices))
				withoutMembership := make([]*models.Device, 0, len(devices))
				for _, device := range devices {
					if len(device.Memberships) == 0 {
						withoutMembership = append(withoutMembership, device)
					} else {
						categorized = append(categorized, device)
					}
				}
				fmt.Fprintln(out, "已归类设备：")
				printDeviceSection(out, s, categorized, tree)
				fmt.Fprintln(out, "未归类设备：")
				printDeviceSection(out, s, withoutMembership, tree)
				return nil
			}
			printDeviceSection(out, s, devices, tree)
			return nil
		},
	}
	c.Flags().StringVar(&site, "site", "", "只显示直接登记在该地点及其下级的设备")
	c.Flags().StringVar(&network, "network", "", "只显示在这个网络里的设备")
	c.Flags().BoolVar(&unassigned, "unassigned", false, "只显示没有任何网络成员的设备")
	c.Flags().StringVar(&instance, "instance", "", topologyInstanceFlagHelp)
	return c
}

func printDeviceSection(out io.Writer, s *store.Store, devices []*models.Device, tree *models.SiteTree) {
	if len(devices) == 0 {
		fmt.Fprintln(out, "  无")
		return
	}
	for _, device := range devices {
		// 读不到服务器条目时按没有条目显示，不影响其余内容。
		entries, _ := s.ListServersForDevice(device.Name)
		printDevice(out, device, entries, device.Memberships, tree)
	}
}

func devicesRmCmd() *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:   "rm NAME [--yes]",
		Args:  cobra.ExactArgs(1),
		Short: "Remove a device and its related rows after confirmation",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := requireTopologyVault()
			if err != nil {
				return err
			}
			defer s.Close()
			preview, err := s.DeviceDeletePreview(args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			printDeviceDeletePreview(out, preview)
			if !yes {
				if !topologyStdinIsInteractive() {
					return errors.New("非交互终端不能确认删除设备；请加 --yes 后重跑")
				}
				fmt.Fprint(out, "输入 y 确认删除：")
				line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
				if err != nil && line == "" {
					return fmt.Errorf("读取删除确认失败: %w", err)
				}
				if strings.ToLower(strings.TrimSpace(line)) != "y" {
					fmt.Fprintln(out, "\n已取消，未删除设备。")
					return nil
				}
			}
			result, err := sharemanage.New(s).DeleteDeviceCascading(
				cmd.Context(), sharemanage.DeviceDeleteCascadingRequest{
					Device: args[0], Confirmed: preview,
				},
			)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "已删除设备 %s\n", result.DeviceName)
			printDeviceDeleteRemoteResults(out, result)
			return nil
		},
	}
	c.Flags().BoolVar(&yes, "yes", false, "跳过删除确认；非交互终端必须显式给出")
	return c
}

// printDeviceDeletePreview 只负责输出 vault 层组装好的删除影响，分组顺序
// 固定，便于 owner 在确认前核对全部级联结果。
func printDeviceDeletePreview(w io.Writer, preview *store.DeviceDeletePreview) {
	fmt.Fprintf(w, "将删除设备 %s。\n", preview.Device.Name)
	fmt.Fprintln(w, "服务器条目：")
	if len(preview.Servers) == 0 {
		fmt.Fprintln(w, "  无")
	}
	for _, server := range preview.Servers {
		anchor := "未锚定"
		if server.Pinned {
			anchor = "已锚定"
		}
		fmt.Fprintf(w, "  %s（用户 %s，端口 %d，%s）\n", server.Name, server.User, server.Port, anchor)
	}
	fmt.Fprintln(w, "共享存储：")
	if len(preview.SharedStorages) == 0 {
		fmt.Fprintln(w, "  无")
	}
	for _, share := range preview.SharedStorages {
		fmt.Fprintf(w, "  %s\n", share.Name)
		fmt.Fprintln(w, "    Linux 与 macOS 服务器（将删除配置并卸载）：")
		deletedServerIDs := deviceDeletePreviewServerIDs(preview)
		if printDeviceDeleteMountableServers(
			w, share.MountableServers, false, share.Name, deletedServerIDs,
		) == 0 {
			fmt.Fprintln(w, "      无")
		}
		fmt.Fprintln(w, "    Windows 服务器（将随快照同步停止注入）：")
		if printDeviceDeleteMountableServers(
			w, share.MountableServers, true, share.Name, deletedServerIDs,
		) == 0 {
			fmt.Fprintln(w, "      无")
		}
	}
	fmt.Fprintln(w, "会从以下机密项的可写入服务器列表移出：")
	if len(preview.SecretServerAllows) == 0 {
		fmt.Fprintln(w, "  无")
	}
	for _, allow := range preview.SecretServerAllows {
		fmt.Fprintf(w, "  %s：%s\n", allow.SecretName, strings.Join(allow.ServerNames, "、"))
	}
	fmt.Fprintln(w, "会随之删除的下发记录：")
	if len(preview.DeliveryRecords) == 0 {
		fmt.Fprintln(w, "  无")
	}
	for _, record := range preview.DeliveryRecords {
		fmt.Fprintf(w, "  %s：%s（机密项 %s）\n",
			record.ServerName, record.Path, joinOrNone(record.SecretNames))
	}
	fmt.Fprintln(w, "网络成员：")
	if len(preview.Memberships) == 0 {
		fmt.Fprintln(w, "  无")
	}
	for _, membership := range preview.Memberships {
		fmt.Fprintf(w, "  %s：%s\n", membership.NetworkName, membership.Address)
	}
	fmt.Fprintln(w, "布局坐标：")
	if len(preview.LayoutCoordinates) == 0 {
		fmt.Fprintln(w, "  无")
	}
	for _, coordinate := range preview.LayoutCoordinates {
		fmt.Fprintf(w, "  %s：(%g, %g)\n", coordinate.ViewKey, coordinate.X, coordinate.Y)
	}
	fmt.Fprintf(w, "软件清单：软件条目 %d 条、声明 %d 条、采集执行者登记 %d 条、监听端口 %d 个\n",
		preview.SoftwareItemCount, preview.SoftwareDeclarationCount,
		preview.SoftwareCollectorCount, preview.SoftwareListeningPortCount)
	client := preview.Device.ClientName
	if client == "" {
		client = "无"
	}
	fmt.Fprintf(w, "会被解除关联的客户端实例：%s\n", client)
}

func printDeviceDeleteMountableServers(
	w io.Writer, servers []models.SharedStorageServer, windows bool,
	shareName string, deletedServerIDs map[string]bool,
) int {
	count := 0
	for _, server := range servers {
		if models.NormalizeShellType(string(server.ShellType)).IsWindows() != windows {
			continue
		}
		count++
		deviceName := server.DeviceName
		if deviceName == "" {
			deviceName = "未关联设备"
		}
		fmt.Fprintf(w, "      %s（所属设备 %s，系统类型 %s）\n",
			server.Name, deviceName, sharedStorageOperatingSystemText(server.ShellType))
		if deletedServerIDs[server.ID] && !windows {
			fmt.Fprintf(w,
				"        随设备一起删除，本次不会清理；如需清理，先运行 shares unmount %s %s\n",
				shareName, server.Name)
		}
	}
	return count
}

func deviceDeletePreviewServerIDs(preview *store.DeviceDeletePreview) map[string]bool {
	ids := make(map[string]bool, len(preview.Servers))
	for _, server := range preview.Servers {
		ids[server.ID] = true
	}
	return ids
}

func printDeviceDeleteRemoteResults(
	w io.Writer, result *sharemanage.DeviceDeleteCascadingResult,
) {
	if len(result.Results) == 0 {
		return
	}
	fmt.Fprintln(w, "共享存储远端清理：")
	for _, item := range result.Results {
		var conclusion string
		switch item.Result {
		case "success":
			conclusion = "已清理，配置已删除并已卸载"
		case "busy":
			conclusion = "被占用而保留挂载；请用 shares unmount --force"
		case "ssh-error":
			conclusion = "连不上；请用 shares residue 检查残留"
		case "not-cleaned":
			conclusion = "未清理；" + item.Error
		default:
			conclusion = "清理失败（" + item.Result + "）"
			if item.Error != "" {
				conclusion += "：" + item.Error
			}
		}
		target := item.ShareName + " / " + item.ServerName
		if item.System != "" {
			target += "（" + remoteOperatingSystemDisplay(item.System) + "）"
		}
		fmt.Fprintf(w, "  %s：%s；版本号：%d\n", target, conclusion, item.Version)
		for _, process := range item.BusyProcesses {
			fmt.Fprintf(w, "    占用进程：%s %s %s\n",
				process.ProcessID, process.User, process.Command)
		}
	}
	for _, notice := range result.Notices {
		fmt.Fprintf(w, "提示：%s\n", notice)
	}
}

func remoteOperatingSystemDisplay(system string) string {
	switch system {
	case sharemount.CheckSystemLinux:
		return "Linux"
	case sharemount.CheckSystemDarwin:
		return "macOS"
	case sharemount.CheckSystemWindows:
		return "Windows"
	default:
		return system
	}
}

func sharedStorageOperatingSystemText(shellType models.ShellType) string {
	if shellType.IsWindows() {
		return "Windows"
	}
	return "Linux 或 macOS"
}

func devicesMoveServerCmd() *cobra.Command {
	var device string
	c := &cobra.Command{
		Use:   "move-server SERVER --to DEVICE",
		Args:  cobra.ExactArgs(1),
		Short: "Associate or move a server entry to a device",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := requireTopologyVault()
			if err != nil {
				return err
			}
			defer s.Close()
			move, err := s.MoveServerToDevice(args[0], device)
			if err != nil {
				return err
			}
			if move.FromDevice == nil {
				fmt.Fprintf(cmd.OutOrStdout(), "已把服务器条目 %s 关联到设备 %s\n", move.Server.Name, move.ToDevice.Name)
			}
			if move.FromDevice != nil {
				fmt.Fprintf(cmd.OutOrStdout(), "已把服务器条目 %s 从设备 %s 移到设备 %s\n",
					move.Server.Name, move.FromDevice.Name, move.ToDevice.Name)
			}
			printServerAnchorCopyResult(cmd.OutOrStdout(), move.AnchorCopy)
			return nil
		},
	}
	c.Flags().StringVar(&device, "to", "", "目标设备名字")
	_ = c.MarkFlagRequired("to")
	return c
}

// printServerAnchorCopyResult 输出锚复制结论；兄弟锚冲突时不复制但明确
// 提示 owner 手工确认。
func printServerAnchorCopyResult(w io.Writer, result *store.ServerAnchorCopy) {
	if result == nil {
		return
	}
	if result.Copied {
		fmt.Fprintf(w, "已从服务器条目 %s 复制主机密钥锚\n", result.FromServerName)
		return
	}
	if result.AnchorConflict {
		fmt.Fprintln(w, "同一设备、同一端口的其他服务器条目主机密钥锚不一致，未复制；请手工确认后锚定")
	}
}

// printNetworkMembershipWarning 输出“保存成功但仍需修正”的拓扑警告；警告
// 不改变命令的退出码。
func printNetworkMembershipWarning(w io.Writer, warning string) {
	if warning != "" {
		fmt.Fprintln(w, warning)
	}
}

func newDevicesMemberCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "member", Short: "Manage a device's network memberships"}
	cmd.AddCommand(devicesMemberAddCmd(), devicesMemberEditCmd(), devicesMemberRmCmd())
	return cmd
}

func devicesMemberAddCmd() *cobra.Command {
	var network, address string
	c := &cobra.Command{
		Use:   "add DEVICE --network NAME --address ADDR",
		Args:  cobra.ExactArgs(1),
		Short: "Add a device to a network",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := requireTopologyVault()
			if err != nil {
				return err
			}
			defer s.Close()
			write, err := s.AddNetworkMembershipWithWarning(args[0], network, address)
			if err != nil {
				return err
			}
			membership := write.Membership
			fmt.Fprintf(cmd.OutOrStdout(), "已把设备 %s 加入网络 %s：%s\n",
				membership.DeviceName, membership.NetworkName, membership.Address)
			printNetworkMembershipWarning(cmd.ErrOrStderr(), write.Warning)
			return nil
		},
	}
	c.Flags().StringVar(&network, "network", "", "网络名字")
	c.Flags().StringVar(&address, "address", "", "设备在这个网络里的 IP 或域名")
	_ = c.MarkFlagRequired("network")
	_ = c.MarkFlagRequired("address")
	return c
}

func devicesMemberEditCmd() *cobra.Command {
	var network, address string
	c := &cobra.Command{
		Use:   "edit DEVICE --network NAME --address ADDR",
		Args:  cobra.ExactArgs(1),
		Short: "Edit a device's address in one network",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := requireTopologyVault()
			if err != nil {
				return err
			}
			defer s.Close()
			write, err := s.EditNetworkMembershipWithWarning(args[0], network, address)
			if err != nil {
				return err
			}
			membership := write.Membership
			fmt.Fprintf(cmd.OutOrStdout(), "已修改设备 %s 在网络 %s 的地址：%s\n",
				membership.DeviceName, membership.NetworkName, membership.Address)
			printNetworkMembershipWarning(cmd.ErrOrStderr(), write.Warning)
			return nil
		},
	}
	c.Flags().StringVar(&network, "network", "", "网络名字")
	c.Flags().StringVar(&address, "address", "", "新的 IP 或域名")
	_ = c.MarkFlagRequired("network")
	_ = c.MarkFlagRequired("address")
	return c
}

func devicesMemberRmCmd() *cobra.Command {
	var network string
	c := &cobra.Command{
		Use:   "rm DEVICE --network NAME",
		Args:  cobra.ExactArgs(1),
		Short: "Remove a device from one network",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := requireTopologyVault()
			if err != nil {
				return err
			}
			defer s.Close()
			membership, err := s.RemoveNetworkMembership(args[0], network)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "已把设备 %s 移出网络 %s\n",
				membership.DeviceName, membership.NetworkName)
			return nil
		},
	}
	c.Flags().StringVar(&network, "network", "", "网络名字")
	_ = c.MarkFlagRequired("network")
	return c
}

func devicesAddCmd() *cobra.Command {
	var note, client, site string
	c := &cobra.Command{
		Use:   "add NAME [--site 地点路径] [--note 文本] [--client 设备码]",
		Args:  cobra.ExactArgs(1),
		Short: "Register a topology device",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := requireTopologyVault()
			if err != nil {
				return err
			}
			defer s.Close()
			device, err := s.AddDeviceAtSite(args[0], note, client, site)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "已登记设备 %s\n", device.Name)
			return nil
		},
	}
	c.Flags().StringVar(&site, "site", "", "机器地点；传完整路径（如 公司 / 一厂区 / 3 号楼），可空")
	c.Flags().StringVar(&note, "note", "", "备注")
	c.Flags().StringVar(&client, "client", "", "关联的客户端实例设备码名字（不是设备码本体）")
	return c
}

func devicesEditCmd() *cobra.Command {
	var name, note, client, site string
	var noClient bool
	c := &cobra.Command{
		Use:   "edit NAME [--name 新名字] [--site 地点路径] [--note 新备注] [--client 设备码 | --no-client]",
		Args:  cobra.ExactArgs(1),
		Short: "Edit a topology device with partial-update semantics",
		RunE: func(cmd *cobra.Command, args []string) error {
			changedClient := cmd.Flags().Changed("client")
			if changedClient && noClient {
				return errors.New("--client 与 --no-client 不能同时使用")
			}
			s, err := requireTopologyVault()
			if err != nil {
				return err
			}
			defer s.Close()
			changes := store.DeviceChanges{}
			if cmd.Flags().Changed("name") {
				changes.Name = &name
			}
			if cmd.Flags().Changed("note") {
				changes.Note = &note
			}
			if cmd.Flags().Changed("site") {
				changes.Site = &site
			}
			if changedClient {
				changes.Client = &client
			} else if noClient {
				empty := ""
				changes.Client = &empty
			}
			device, err := s.EditDevice(args[0], changes)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "已修改设备 %s；新名字 %s\n", args[0], device.Name)
			return nil
		},
	}
	c.Flags().StringVar(&name, "name", "", "新名字")
	c.Flags().StringVar(&site, "site", "", "新的机器地点；传完整路径，空字符串表示清空")
	c.Flags().StringVar(&note, "note", "", "新备注；传空字符串清空")
	c.Flags().StringVar(&client, "client", "", "新的客户端实例设备码名字（不是设备码本体）")
	c.Flags().BoolVar(&noClient, "no-client", false, "解除客户端实例关联")
	return c
}

func devicesShowCmd() *cobra.Command {
	var instance string
	c := &cobra.Command{
		Use:   "show NAME [--instance <name>]",
		Args:  cobra.ExactArgs(1),
		Short: "Show a topology device",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, closeStore, err := openTopologyViewStore(instance)
			if err != nil {
				return err
			}
			defer closeStore()
			if err := refuseWhenClientCacheAuthorityTooOld(s); err != nil {
				return err
			}
			device, err := s.GetDevice(args[0])
			if err != nil {
				return err
			}
			memberships, err := s.ListNetworkMemberships(args[0])
			if err != nil {
				return err
			}
			entries, err := s.ListServersForDevice(args[0])
			if err != nil {
				return err
			}
			tree, err := cliSiteTree(s)
			if err != nil {
				return err
			}
			printDevice(cmd.OutOrStdout(), device, entries, memberships, tree)
			return nil
		},
	}
	c.Flags().StringVar(&instance, "instance", "", topologyInstanceFlagHelp)
	return c
}

// printDevice 输出设备详情；机器地点与网络成员的地点都显示完整路径。
func printDevice(w io.Writer, device *models.Device, entries []*models.DeviceServer, memberships []*models.NetworkMembership, tree *models.SiteTree) {
	fmt.Fprintf(w, "设备 %s\n", device.Name)
	if device.Note != "" {
		fmt.Fprintf(w, "  备注：%s\n", device.Note)
	}
	location := tree.PathString(device.SiteID)
	if location == "" {
		location = "未登记"
	}
	fmt.Fprintf(w, "  地点：%s\n", location)
	client := device.ClientName
	if client == "" {
		client = "无"
	}
	fmt.Fprintf(w, "  客户端实例：%s\n", client)
	if len(entries) == 0 {
		fmt.Fprintln(w, "  服务器条目：无")
	} else {
		for _, entry := range entries {
			pinned := "未锚定"
			if entry.Pinned {
				pinned = "已锚定"
			}
			fmt.Fprintf(w, "  服务器条目：%s（用户 %s，端口 %d，%s）\n", entry.Name, entry.User, entry.Port, pinned)
		}
	}
	if len(memberships) == 0 {
		fmt.Fprintln(w, "  网络成员：无")
		return
	}
	for _, membership := range memberships {
		network := membership.NetworkName + "（" + networkTypeLabel(membership.NetworkType)
		if membership.SiteID != "" {
			network += "，地点 " + tree.PathString(membership.SiteID)
		}
		network += "）"
		fmt.Fprintf(w, "  网络成员：%s：%s\n", network, membership.Address)
	}
}
