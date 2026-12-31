// Package webuipolicy 把命令策略管理层适配成 Web UI 的窄接口。页面不接
// 触数据库结构；单机与中心机读写权威库，电脑只读本地快照。
package webuipolicy

import (
	"fmt"
	"strconv"
	"strings"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/policy"
	"ssh-manager-mcp/internal/policymanage"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

type storeSource struct {
	open func() (*store.Store, func(), error)
}

type snapshotSource struct {
	load func(instance string) (*store.Snapshot, error)
}

type writerSource struct {
	open func() (*store.Store, func(), error)
}

// FromStoreOpener 返回读写权威库的页面来源；open 每次调用后返回的关闭函
// 数会在请求结束时执行。
func FromStoreOpener(open func() (*store.Store, func(), error)) webui.CommandPolicySource {
	return storeSource{open: open}
}

// WriterFromStoreOpener 返回写权威库的页面来源。
func WriterFromStoreOpener(open func() (*store.Store, func(), error)) webui.CommandPolicyWriter {
	return writerSource{open: open}
}

// FromClientSnapshot 返回电脑本地快照来源。
func FromClientSnapshot(load func(instance string) (*store.Snapshot, error)) webui.CommandPolicySource {
	return snapshotSource{load: load}
}

// CommandPolicyRules 列出权威库中的全部规则。
func (s storeSource) CommandPolicyRules(string) ([]webui.CommandPolicyRule, error) {
	var rows []webui.CommandPolicyRule
	err := withStore(s.open, func(st *store.Store) error {
		views, listErr := policymanage.ListRules(st)
		if listErr != nil {
			return listErr
		}
		rows = ruleViews(views)
		return nil
	})
	return rows, err
}

// JudgeCommand 用权威库中的生效规则试算一条命令。
func (s storeSource) JudgeCommand(_, system, command string) (webui.CommandPolicyDecision, error) {
	var decision webui.CommandPolicyDecision
	err := withStore(s.open, func(st *store.Store) error {
		rules, ruleErr := policymanage.EffectiveRuleSet(st)
		if ruleErr != nil {
			return ruleErr
		}
		decision = judge(system, command, rules)
		return nil
	})
	return decision, err
}

// CommandPolicyRules 列出电脑快照中的全部规则。
func (s snapshotSource) CommandPolicyRules(instance string) ([]webui.CommandPolicyRule, error) {
	snapshot, err := s.load(instance)
	if err != nil {
		return nil, err
	}
	return ruleViews(policymanage.ListRulesFromSnapshot(snapshot)), nil
}

// JudgeCommand 用电脑快照中的生效规则试算一条命令。
func (s snapshotSource) JudgeCommand(instance, system, command string) (webui.CommandPolicyDecision, error) {
	snapshot, err := s.load(instance)
	if err != nil {
		return webui.CommandPolicyDecision{}, err
	}
	return judge(system, command, policymanage.EffectiveRuleSetFromSnapshot(snapshot)), nil
}

// AddCommandPolicyRule 自动生成 CUSTOM- 编号并写入一条自定义规则。
func (s writerSource) AddCommandPolicyRule(input webui.CommandPolicyRuleInput, source webui.CommandPolicyWriteSource) (string, error) {
	var id string
	err := withStore(s.open, func(st *store.Store) error {
		next, listErr := nextCustomRuleID(st)
		if listErr != nil {
			return listErr
		}
		disposition, parseErr := policy.ParseDisposition(input.Disposition)
		if parseErr != nil {
			return parseErr
		}
		rule := policy.CustomRule{
			ID: next, Shells: shellTypes(input.Shells), Commands: []string{input.Command},
			Args: input.Args, Disposition: disposition, Explanation: input.Explanation,
		}
		if addErr := policymanage.AddCustomRuleWithSource(st, rule, writeSource(source)); addErr != nil {
			return addErr
		}
		id = next
		return nil
	})
	return id, err
}

// DeleteCommandPolicyRule 删除一条自定义规则。
func (s writerSource) DeleteCommandPolicyRule(id string, source webui.CommandPolicyWriteSource) error {
	return withStore(s.open, func(st *store.Store) error {
		return policymanage.DeleteCustomRuleWithSource(st, id, writeSource(source))
	})
}

// SetDefaultCommandPolicyRuleEnabled 关闭或重新开启一条内置规则。
func (s writerSource) SetDefaultCommandPolicyRuleEnabled(id string, enabled bool, source webui.CommandPolicyWriteSource) error {
	return withStore(s.open, func(st *store.Store) error {
		if enabled {
			_, err := policymanage.EnableDefaultRuleWithSource(st, id, writeSource(source))
			return err
		}
		_, err := policymanage.DisableDefaultRuleWithSource(st, id, writeSource(source))
		return err
	})
}

// withStore 打开权威库并保证请求结束后关闭。
func withStore(open func() (*store.Store, func(), error), operation func(*store.Store) error) error {
	st, closeStore, err := open()
	if err != nil {
		return err
	}
	defer closeStore()
	return operation(st)
}

// writeSource 把页面来源转换成存储层来源。
func writeSource(source webui.CommandPolicyWriteSource) store.WriteSource {
	return store.WebUISource(source.RemoteAddress)
}

// shellTypes 把页面系统代号转换成命令策略的系统类型。
func shellTypes(systems []string) []models.ShellType {
	out := make([]models.ShellType, 0, len(systems))
	for _, system := range systems {
		switch system {
		case "posix", "powershell", "cmd":
			out = append(out, models.ShellType(system))
		}
	}
	return out
}

// judge 调用命令策略判定内核。
func judge(system, command string, rules *policy.RuleSet) webui.CommandPolicyDecision {
	result := policy.Evaluate(shellType(system), command, rules)
	return webui.CommandPolicyDecision{
		Disposition: dispositionCode(result.Disposition),
		RuleID:      result.RuleID,
		Explanation: result.Explanation,
	}
}

// shellType 把页面系统代号转换成判定内核的系统类型。
func shellType(system string) models.ShellType {
	switch system {
	case "powershell":
		return models.ShellPowerShell
	case "cmd":
		return models.ShellWindowsCmd
	default:
		return models.ShellPOSIX
	}
}

// dispositionCode 返回页面使用的处置代号。
func dispositionCode(disposition policy.Disposition) string {
	switch disposition {
	case policy.DispositionBlock:
		return "block"
	case policy.DispositionConfirmRequired:
		return "confirm"
	default:
		return ""
	}
}

// ruleViews 把管理层规则转换成页面规则。
func ruleViews(views []policymanage.RuleView) []webui.CommandPolicyRule {
	out := make([]webui.CommandPolicyRule, 0, len(views))
	for _, view := range views {
		rule := webui.CommandPolicyRule{
			ID: view.ID, Custom: view.Custom, Disposition: dispositionCode(view.Disposition),
			Explanation: view.Explanation, Alternative: view.Alternative, Disabled: view.Disabled,
			Commands: view.Commands, Args: view.Args, PathCategory: view.PathCategory, Regex: view.Regex,
		}
		for _, shell := range view.Shells {
			rule.Shells = append(rule.Shells, string(shell))
		}
		out = append(out, rule)
	}
	return out
}

// nextCustomRuleID 生成不与现有 CUSTOM- 编号重复的下一个编号。
func nextCustomRuleID(st *store.Store) (string, error) {
	rules, err := st.ListPolicyRules()
	if err != nil {
		return "", err
	}
	max := 0
	for _, rule := range rules {
		if !strings.HasPrefix(rule.ID, "CUSTOM-") {
			continue
		}
		number, parseErr := strconv.Atoi(strings.TrimPrefix(rule.ID, "CUSTOM-"))
		if parseErr == nil && number > max {
			max = number
		}
	}
	return fmt.Sprintf("CUSTOM-%d", max+1), nil
}
