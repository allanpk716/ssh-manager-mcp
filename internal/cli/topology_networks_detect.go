package cli

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/netdetect"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/store"
)

// networkDetectOrganize 是命令行的整理执行入口；测试可以替换它注入固定
// 报告。
var networkDetectOrganize = netdetect.Organize

// networkDetectLocalRun 是本机识别的测试注入点；生产环境为 nil，使用
// 真实的固定本机识别命令。
var networkDetectLocalRun netdetect.LocalRunFunc

// networksDetectCmd 是「自动整理」的命令行入口：识别每台机器的网络地址，
// 给出可勾选的登记建议并检查局域网之间通不通。默认只读；--apply-defaults
// 才把默认勾选的登记建议写入权威端存储。
func networksDetectCmd() *cobra.Command {
	var applyDefaults bool
	var instance string
	c := &cobra.Command{
		Use:   "detect [服务器条目...] [--apply-defaults] [--instance <name>]",
		Args:  cobra.ArbitraryArgs,
		Short: "Detect machine network addresses and suggest registration fixes",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := requireTopologyVault()
			if err != nil {
				return err
			}
			defer s.Close()
			out := cmd.OutOrStdout()
			progress := func(event netdetect.ProgressEvent) {
				printNetworkDetectProgress(out, event)
			}
			view, err := loadNetworkDetectView(s)
			if err != nil {
				return err
			}
			options := netdetect.OrganizeOptions{
				View: view, ServerIDs: args, Store: s, Instance: instance, Progress: progress,
				LocalLabel: localDeviceLabelForCLI(),
				LocalRun:   networkDetectLocalRun,
			}
			report, err := networkDetectOrganize(cmd.Context(), options)
			if err != nil {
				return err
			}
			printNetworkDetectReport(out, report)
			if !applyDefaults {
				return nil
			}
			return applyDefaultNetworkSuggestions(s, report.Suggestions, out)
		},
	}
	c.Flags().BoolVar(&applyDefaults, "apply-defaults", false, "把默认勾选的建议写入权威端存储（默认只读）")
	c.Flags().StringVar(&instance, "instance", "", topologyInstanceFlagHelp)
	return c
}

// applyDefaultNetworkSuggestions 应用默认勾选的建议并输出结果。
func applyDefaultNetworkSuggestions(s *store.Store, suggestions []models.NetworkSuggestion, out io.Writer) error {
	createIDs := make(map[string]bool, len(suggestions))
	for _, suggestion := range suggestions {
		if suggestion.Kind == models.SuggestionCreateNetwork {
			createIDs[suggestion.ID] = true
		}
	}
	selectedCreate := make(map[string]bool)
	selected := make([]models.NetworkSuggestion, 0, len(suggestions))
	for _, suggestion := range suggestions {
		if !suggestion.DefaultChecked {
			continue
		}
		if suggestion.Kind == models.SuggestionCreateNetwork {
			selectedCreate[suggestion.ID] = true
		}
		selected = append(selected, suggestion)
	}
	toApply := make([]models.NetworkSuggestion, 0, len(selected))
	skippedLinks := 0
	for _, suggestion := range selected {
		if suggestion.Kind == models.SuggestionAddLink {
			missingDependency := false
			for _, id := range []string{suggestion.FromNetworkID, suggestion.ToNetworkID} {
				if createIDs[id] && !selectedCreate[id] {
					missingDependency = true
					break
				}
			}
			if missingDependency {
				skippedLinks++
				continue
			}
		}
		toApply = append(toApply, suggestion)
	}
	if len(toApply) == 0 {
		fmt.Fprintln(out, "默认勾选的建议：0 条，没有写入登记。")
		if skippedLinks > 0 {
			fmt.Fprintf(out, "已跳过 %d 条依赖未勾选新建局域网的互通建议。\n", skippedLinks)
		}
		return nil
	}
	result, err := s.ApplyNetworkSuggestions(store.NetworkSuggestionApplyRequest{
		Suggestions: toApply,
		Source:      store.CLISource(),
	})
	if err != nil {
		failure := store.ExplainNetworkSuggestionApplyError(err)
		if failure.Internal {
			return fmt.Errorf("一条都没有登记：登记建议失败，请稍后重试\n技术细节：%v", err)
		}
		message := fmt.Sprintf("一条都没有登记：%s", failure.Reason)
		if failure.Action != "" {
			message += " 怎么办：" + failure.Action
		}
		return fmt.Errorf("%s", message)
	}
	if result.LocalDeviceID != "" {
		if err := roles.SetLocalDeviceID(result.LocalDeviceID); err != nil {
			fmt.Fprintf(out, "设备已加入，但没能记住%s是哪台设备：%v\n", localDeviceLabelForCLI(), err)
		}
	}
	fmt.Fprintf(out, "已写入 %d 条建议", result.Applied)
	if len(result.Skipped) > 0 {
		fmt.Fprintf(out, "，%d 条已经与登记一致无需再写", len(result.Skipped))
	}
	if skippedLinks > 0 {
		fmt.Fprintf(out, "，已跳过 %d 条依赖未勾选新建局域网的互通建议", skippedLinks)
	}
	if len(result.CreatedNetworks) > 0 {
		names := make([]string, 0, len(result.CreatedNetworks))
		for _, network := range result.CreatedNetworks {
			names = append(names, network.Name)
		}
		fmt.Fprintf(out, "，新建网络 %s", strings.Join(names, "、"))
	}
	fmt.Fprintln(out, "。")
	for _, assignment := range result.LoginAddressAssignments {
		fmt.Fprintln(out, assignment.Message())
	}
	return nil
}

// localDeviceLabelForCLI 返回命令行里这台电脑的称呼。
func localDeviceLabelForCLI() string {
	state, err := roles.Load()
	if err == nil && state != nil && state.Role == roles.RoleServer {
		return "这台中心机"
	}
	return "这台电脑"
}

// loadNetworkDetectView 从存储构造一次整理需要的登记视图，包括已登记
// 的互通关系。
func loadNetworkDetectView(s *store.Store) (netdetect.RegistrationView, error) {
	networks, err := s.ListNetworks(store.NetworkFilter{})
	if err != nil {
		return netdetect.RegistrationView{}, fmt.Errorf("读取网络失败：%w", err)
	}
	sites, err := s.ListSites()
	if err != nil {
		return netdetect.RegistrationView{}, fmt.Errorf("读取地点失败：%w", err)
	}
	devices, err := s.ListDevices(store.DeviceFilter{})
	if err != nil {
		return netdetect.RegistrationView{}, fmt.Errorf("读取设备失败：%w", err)
	}
	servers, err := s.ListServers()
	if err != nil {
		return netdetect.RegistrationView{}, fmt.Errorf("读取服务器条目失败：%w", err)
	}
	shares, err := s.ListSharedStorages(store.SharedStorageFilter{})
	if err != nil {
		return netdetect.RegistrationView{}, fmt.Errorf("读取共享存储失败：%w", err)
	}
	links, err := s.ListNetworkLinks()
	if err != nil {
		return netdetect.RegistrationView{}, fmt.Errorf("读取互通登记失败：%w", err)
	}
	providers := make([]string, 0)
	seen := make(map[string]bool)
	for _, share := range shares {
		if share == nil || share.DeviceID == "" || seen[share.DeviceID] {
			continue
		}
		seen[share.DeviceID] = true
		providers = append(providers, share.DeviceID)
	}
	linkPairs := make([]netdetect.LinkPair, 0, len(links))
	for _, link := range links {
		if link == nil {
			continue
		}
		linkPairs = append(linkPairs, netdetect.LinkPair{
			FromNetworkID: link.FromNetworkID, ToNetworkID: link.ToNetworkID,
		})
	}
	sort.Strings(providers)
	return netdetect.RegistrationView{
		Networks: networks, Sites: sites, Devices: devices, Servers: servers,
		Links: linkPairs, SharedStorageProviderDeviceIDs: providers,
	}, nil
}

// printNetworkDetectProgress 输出阶段与进度。
func printNetworkDetectProgress(out io.Writer, event netdetect.ProgressEvent) {
	stage := "识别"
	if event.Stage == netdetect.StageLink {
		stage = "互通检查"
	}
	fmt.Fprintf(out, "[%s] %s\n", stage, event.Message)
}

// printNetworkDetectReport 输出完整整理报告。
func printNetworkDetectReport(out io.Writer, report *netdetect.OrganizeReport) {
	printNetworkDetectResults(out, report.Results)
	printNetworkDetectIssues(out, report.Issues)
	printNetworkDetectSuggestions(out, report.Suggestions)
	printNetworkDetectOtherAddresses(out, report.OtherAddresses)
	printNetworkDetectLinkNotes(out, report.LinkNotes)
	summary := report.Summary
	fmt.Fprintf(out, "摘要：识别 %d 台机器（已识别 %d、连不上 %d、读不出网络信息 %d）；建议 %d 条（默认勾选 %d 条）；登记检查问题 %d 个；其他地址 %d 个。\n",
		summary.TotalDevices, summary.IdentifiedDevices, summary.UnreachableDevices, summary.UnreadableDevices,
		summary.Suggestions, summary.DefaultCheckedSuggestions, summary.RegistrationIssues, summary.OtherAddresses)
}

// printNetworkDetectResults 输出每台机器的识别结论。
func printNetworkDetectResults(out io.Writer, results []netdetect.DetectResult) {
	if len(results) == 0 {
		fmt.Fprintln(out, "\n没有可识别的机器。")
		return
	}
	fmt.Fprintln(out, "\n机器识别结果：")
	for _, result := range results {
		label := result.DeviceName
		if result.Local {
			if result.LocalUnregistered && result.LocalLabel != "" {
				label = result.LocalLabel + "（" + result.DeviceName + "）"
			} else {
				label += "（本机）"
			}
		}
		switch result.Status {
		case netdetect.DetectIdentified:
			fmt.Fprintf(out, "  %s：已识别", label)
			if result.ServerName != "" {
				fmt.Fprintf(out, "（服务器条目 %s）", result.ServerName)
			}
			fmt.Fprintln(out)
		case netdetect.DetectUnreachable:
			reason, _ := netdetect.ClassifyDetectReason(result.Reason)
			fmt.Fprintf(out, "  %s：连不上——%s\n", label, reason)
		case netdetect.DetectUnreadable:
			reason, _ := netdetect.ClassifyDetectReason(result.Reason)
			fmt.Fprintf(out, "  %s：读不出网络信息——%s\n", label, reason)
		}
		for _, address := range result.Addresses {
			if address.Kind == netdetect.AddressIgnored {
				continue
			}
			kind := "物理地址"
			if address.Kind == netdetect.AddressVirtual {
				kind = "虚拟地址"
			} else if address.Kind == netdetect.AddressPublic {
				kind = "公网地址"
			}
			primary := ""
			if address.Primary {
				primary = "，默认路由"
			}
			software := ""
			if address.SoftwareName != "" {
				software = "，软件 " + address.SoftwareName
			}
			fmt.Fprintf(out, "    %s：%s（网卡 %s%s%s）\n", kind, address.Address, address.InterfaceName, primary, software)
		}
	}
}

// printNetworkDetectIssues 输出登记检查问题。
func printNetworkDetectIssues(out io.Writer, issues []netdetect.RegistrationIssue) {
	if len(issues) == 0 {
		return
	}
	fmt.Fprintln(out, "\n登记检查问题（不登录也能发现）：")
	for _, issue := range issues {
		fmt.Fprintf(out, "  %s\n    怎么办：%s\n", issue.Title, issue.Action)
	}
}

// printNetworkDetectSuggestions 输出建议，默认勾选的建议用 [x] 标记。
func printNetworkDetectSuggestions(out io.Writer, suggestions []models.NetworkSuggestion) {
	if len(suggestions) == 0 {
		fmt.Fprintln(out, "\n整理建议：无。")
		return
	}
	fmt.Fprintln(out, "\n整理建议：")
	for _, suggestion := range suggestions {
		mark := "[ ]"
		if suggestion.DefaultChecked {
			mark = "[x]"
		}
		fmt.Fprintf(out, "  %s %s\n", mark, suggestion.Title)
		if suggestion.Reason != "" {
			fmt.Fprintf(out, "      原因：%s\n", suggestion.Reason)
		}
	}
}

// printNetworkDetectOtherAddresses 输出默认不勾选的其他地址。
func printNetworkDetectOtherAddresses(out io.Writer, other []netdetect.OtherAddress) {
	if len(other) == 0 {
		return
	}
	fmt.Fprintln(out, "\n其他地址（默认不勾选）：")
	for _, address := range other {
		fmt.Fprintf(out, "  %s：%s（网卡 %s）——%s\n", address.DeviceName, address.Address, address.InterfaceName, address.Note)
	}
}

// printNetworkDetectLinkNotes 输出互通检查提示。
func printNetworkDetectLinkNotes(out io.Writer, notes []netdetect.LinkNote) {
	if len(notes) == 0 {
		return
	}
	fmt.Fprintln(out, "\n互通检查提示：")
	for _, note := range notes {
		fmt.Fprintf(out, "  %s → %s：%s\n", note.FromNetworkName, note.ToNetworkName, note.Message)
	}
}
