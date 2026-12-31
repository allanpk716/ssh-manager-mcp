package webuipolicy

import (
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/policy"
	"ssh-manager-mcp/internal/policymanage"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

func newPolicyStore(t *testing.T) *store.Store {
	t.Helper()
	masterKey, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir()+"/policy-webui.db", masterKey)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestStoreAdapterWritesRulesAndAuditsWebUISource(t *testing.T) {
	st := newPolicyStore(t)
	open := func() (*store.Store, func(), error) { return st, func() {}, nil }
	source := FromStoreOpener(open)
	writer := WriterFromStoreOpener(open)
	writeSource := webui.CommandPolicyWriteSource{RemoteAddress: "192.0.2.7"}

	id, err := writer.AddCommandPolicyRule(webui.CommandPolicyRuleInput{
		Command: "systemctl", Args: []string{"restart", "nginx"},
		Disposition: "confirm", Explanation: "重启服务会中断网站",
		Shells: []string{"posix"},
	}, writeSource)
	if err != nil {
		t.Fatalf("新增规则失败：%v", err)
	}
	if id != "CUSTOM-1" {
		t.Fatalf("自动编号 = %q，应为 CUSTOM-1", id)
	}
	rows, err := source.CommandPolicyRules("")
	if err != nil {
		t.Fatalf("列出规则失败：%v", err)
	}
	var custom webui.CommandPolicyRule
	for _, row := range rows {
		if row.ID == id {
			custom = row
		}
	}
	if !custom.Custom || custom.Disposition != "confirm" ||
		strings.Join(custom.Commands, ",") != "systemctl" ||
		strings.Join(custom.Args, ",") != "restart,nginx" ||
		strings.Join(custom.Shells, ",") != "posix" {
		t.Fatalf("自定义规则转换不符：%+v", custom)
	}

	decision, err := source.JudgeCommand("", "posix", "mkfs.ext4 /dev/sdb")
	if err != nil {
		t.Fatalf("试算失败：%v", err)
	}
	if decision.Disposition != "block" || decision.RuleID != "POSIX-FORMAT" {
		t.Fatalf("内置规则试算不符：%+v", decision)
	}
	customDecision, err := source.JudgeCommand("", "posix", "systemctl restart nginx")
	if err != nil {
		t.Fatalf("自定义规则试算失败：%v", err)
	}
	if customDecision.Disposition != "confirm" || customDecision.RuleID != "CUSTOM-1" {
		t.Fatalf("自定义规则试算不符：%+v", customDecision)
	}

	if err := writer.SetDefaultCommandPolicyRuleEnabled("POSIX-FORMAT", false, writeSource); err != nil {
		t.Fatalf("关闭内置规则失败：%v", err)
	}
	allowed, err := source.JudgeCommand("", "posix", "mkfs.ext4 /dev/sdb")
	if err != nil {
		t.Fatalf("关闭后试算失败：%v", err)
	}
	if allowed.Disposition != "" {
		t.Fatalf("关闭内置规则后应直接执行，实际：%+v", allowed)
	}
	if err := writer.SetDefaultCommandPolicyRuleEnabled("POSIX-FORMAT", true, writeSource); err != nil {
		t.Fatalf("重新开启内置规则失败：%v", err)
	}
	if err := writer.DeleteCommandPolicyRule(id, writeSource); err != nil {
		t.Fatalf("删除规则失败：%v", err)
	}

	for _, action := range []string{"policy-rule.add", "policy-rule.disable", "policy-rule.enable", "policy-rule.rm"} {
		rows, err := st.QueryAudit(store.AuditFilter{Actions: []string{action}})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 {
			t.Fatalf("动作 %s 审计行数量 = %d，应为 1", action, len(rows))
		}
		if rows[0].Source != store.AuditSourceWebUI || rows[0].SourceIP != "192.0.2.7" {
			t.Fatalf("动作 %s 审计来源不符：%+v", action, rows[0])
		}
	}
}

func TestSnapshotAdapterListsAndJudges(t *testing.T) {
	st := newPolicyStore(t)
	rule := policy.CustomRule{
		ID: "NO-REBOOT", Shells: []models.ShellType{models.ShellPOSIX},
		Commands: []string{"reboot"}, Disposition: policy.DispositionBlock,
		Explanation: "no unattended reboots",
	}
	if err := policymanage.AddCustomRule(st, rule); err != nil {
		t.Fatal(err)
	}
	if _, err := policymanage.DisableDefaultRule(st, "POSIX-FORK-BOMB"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := st.ExportSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	source := FromClientSnapshot(func(string) (*store.Snapshot, error) { return snapshot, nil })
	rows, err := source.CommandPolicyRules("laptop")
	if err != nil {
		t.Fatal(err)
	}
	var custom, fork webui.CommandPolicyRule
	for _, row := range rows {
		switch row.ID {
		case "NO-REBOOT":
			custom = row
		case "POSIX-FORK-BOMB":
			fork = row
		}
	}
	if !custom.Custom || custom.Disposition != "block" {
		t.Fatalf("快照自定义规则不符：%+v", custom)
	}
	if fork.Custom || !fork.Disabled {
		t.Fatalf("快照停用规则不符：%+v", fork)
	}
	decision, err := source.JudgeCommand("laptop", "posix", "reboot")
	if err != nil {
		t.Fatal(err)
	}
	if decision.Disposition != "block" || decision.RuleID != "NO-REBOOT" {
		t.Fatalf("快照试算不符：%+v", decision)
	}
	forkDecision, err := source.JudgeCommand("laptop", "posix", ":(){ :|:& };:")
	if err != nil {
		t.Fatal(err)
	}
	if forkDecision.Disposition != "" {
		t.Fatalf("快照停用规则应不命中，实际：%+v", forkDecision)
	}
}

func TestStoreAdapterKeepsCommandLineAdvancedRulesVisible(t *testing.T) {
	st := newPolicyStore(t)
	advanced := policy.CustomRule{
		ID: "CLI-ADV", Shells: []models.ShellType{models.ShellPOSIX},
		Commands: []string{"custom-tool"}, Regex: "danger",
		Disposition: policy.DispositionBlock, Explanation: "advanced rule",
	}
	if err := policymanage.AddCustomRule(st, advanced); err != nil {
		t.Fatal(err)
	}
	source := FromStoreOpener(func() (*store.Store, func(), error) { return st, func() {}, nil })
	rows, err := source.CommandPolicyRules("")
	if err != nil {
		t.Fatal(err)
	}
	var found webui.CommandPolicyRule
	for _, row := range rows {
		if row.ID == "CLI-ADV" {
			found = row
		}
	}
	if !found.Custom || found.Regex != "danger" {
		t.Fatalf("命令行高级规则应完整列出，实际：%+v", found)
	}
}

func TestNextCustomRuleIDDoesNotReuseNumbers(t *testing.T) {
	st := newPolicyStore(t)
	rule := policy.CustomRule{
		ID: "CUSTOM-9", Commands: []string{"reboot"},
		Disposition: policy.DispositionBlock, Explanation: "no reboots",
	}
	if err := policymanage.AddCustomRule(st, rule); err != nil {
		t.Fatal(err)
	}
	id, err := nextCustomRuleID(st)
	if err != nil {
		t.Fatal(err)
	}
	if id != "CUSTOM-10" {
		t.Fatalf("下一个自动编号 = %q，应为 CUSTOM-10", id)
	}
}
