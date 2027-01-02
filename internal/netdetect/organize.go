package netdetect

import (
	"context"
	"fmt"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

// OrganizeOptions 是一次「自动整理」的输入。View 是当前登记视图；Store 用
// 于生产环境的登录与互通检查，各项执行函数留空时使用生产实现，测试可
// 以注入固定输出。
type OrganizeOptions struct {
	View      RegistrationView
	ServerIDs []string

	Store    *store.Store
	Instance string

	RemoteRun RemoteRunFunc
	// RemoteRunWithResult 与 RemoteRun 用途相同，但额外带回这次登录
	// 实际使用的地址；两者都设置时优先使用本字段。
	RemoteRunWithResult RemoteRunWithResultFunc
	LocalRun            LocalRunFunc
	LocalDevice         LocalDeviceFunc
	LocalLabel          string
	Hostname            func() string

	LinkRemoteProbe RemoteProbeFunc
	LinkLocalProbe  LocalProbeFunc
	LinkTimeout     time.Duration

	Concurrency int
	Timeout     time.Duration
	Progress    func(ProgressEvent)
}

// OrganizeSummary 是一次整理的摘要数字。
type OrganizeSummary struct {
	TotalDevices              int
	IdentifiedDevices         int
	UnreachableDevices        int
	UnreadableDevices         int
	Suggestions               int
	DefaultCheckedSuggestions int
	RegistrationIssues        int
	LinkNotes                 int
	OtherAddresses            int
}

// OrganizeReport 是一次「自动整理」的完整结果：每台机器的识别结果、全部
// 建议、登记检查问题、其他地址与互通检查提示。
type OrganizeReport struct {
	Results        []DetectResult
	Suggestions    []models.NetworkSuggestion
	Issues         []RegistrationIssue
	OtherAddresses []OtherAddress
	LinkNotes      []LinkNote
	Summary        OrganizeSummary
}

// RefreshSummary 在调用方追加建议或提示后重新统计摘要数字。
func (r *OrganizeReport) RefreshSummary() {
	r.Summary = summarize(r)
}

// Organize 是「一次跑完」的总入口：识别每台机器、由识别结果与现有登记
// 得出登记建议、按「假设建议已应用」的登记视图规划并执行互通检查，最后
// 返回全部结果。不写存储；应用建议由存储层的 ApplyNetworkSuggestions 完成。
func Organize(ctx context.Context, opts OrganizeOptions) (*OrganizeReport, error) {
	issues := CheckRegistration(opts.View)
	detector := &Detector{
		Store: opts.Store, Instance: opts.Instance,
		RemoteRun: opts.RemoteRun, RemoteRunWithResult: opts.RemoteRunWithResult,
		LocalRun: opts.LocalRun, LocalDevice: opts.LocalDevice,
		LocalLabel: opts.LocalLabel, Hostname: opts.Hostname,
		Concurrency: opts.Concurrency, Timeout: opts.Timeout, Progress: opts.Progress,
	}
	results, err := detector.Run(ctx, opts.ServerIDs)
	if err != nil {
		return nil, err
	}
	suggestions, otherAddresses := BuildSuggestions(results, opts.View)
	for _, suggestion := range suggestions {
		for index := range results {
			if !results[index].LocalUnregistered {
				continue
			}
			switch suggestion.Kind {
			case models.SuggestionCreateLocalDevice:
				results[index].DeviceName = suggestion.DeviceName
			case models.SuggestionLinkLocalDevice:
				results[index].DeviceID = suggestion.DeviceID
				results[index].DeviceName = suggestion.DeviceName
			}
		}
	}
	report := &OrganizeReport{
		Results: results, Suggestions: suggestions,
		Issues: issues, OtherAddresses: otherAddresses,
	}
	projected := ProjectRegistration(opts.View, suggestions)
	plans := PlanLinkChecks(projected, results)
	linkOptions := LinkRunOptions{
		Store: opts.Store, Instance: opts.Instance,
		RemoteProbe: opts.LinkRemoteProbe, LocalProbe: opts.LinkLocalProbe,
		Timeout: opts.LinkTimeout, Progress: opts.Progress,
	}
	linkSuggestions, linkNotes, linkErr := RunLinkChecks(ctx, plans, projected, linkOptions)
	report.Suggestions = append(report.Suggestions, linkSuggestions...)
	report.LinkNotes = linkNotes
	if linkErr != nil {
		report.LinkNotes = append(report.LinkNotes, LinkNote{
			Message: fmt.Sprintf("互通检查没有完成：%v", linkErr),
		})
	}
	report.Summary = summarize(report)
	return report, nil
}

// summarize 统计报告里的摘要数字。
func summarize(report *OrganizeReport) OrganizeSummary {
	summary := OrganizeSummary{
		TotalDevices: len(report.Results), Suggestions: len(report.Suggestions),
		RegistrationIssues: len(report.Issues), LinkNotes: len(report.LinkNotes),
		OtherAddresses: len(report.OtherAddresses),
	}
	for _, result := range report.Results {
		switch result.Status {
		case DetectIdentified:
			summary.IdentifiedDevices++
		case DetectUnreachable:
			summary.UnreachableDevices++
		case DetectUnreadable:
			summary.UnreadableDevices++
		}
	}
	for _, suggestion := range report.Suggestions {
		if suggestion.DefaultChecked {
			summary.DefaultCheckedSuggestions++
		}
	}
	return summary
}
