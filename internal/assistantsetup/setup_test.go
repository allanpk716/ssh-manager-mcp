package assistantsetup

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/webui"
)

func TestDetectToolsSortsDetectedToolsFirst(t *testing.T) {
	store := Store{lookupPath: func(command string) (string, error) {
		if command == "codex" {
			return "/usr/local/bin/codex", nil
		}
		return "", fmt.Errorf("not found: %s", command)
	}}

	tools, err := store.DetectTools()
	if err != nil {
		t.Fatalf("DetectTools failed: %v", err)
	}
	if len(tools) != 4 {
		t.Fatalf("tool count=%d, want 4", len(tools))
	}
	if tools[0].ID != "codex" || !tools[0].Detected {
		t.Fatalf("detected Codex should be first, got %#v", tools[0])
	}
	if tools[1].Detected {
		t.Fatalf("undetected tools should follow detected tools: %#v", tools)
	}
}

func TestManualGuideUsesSSHMGRServiceAndEnvironment(t *testing.T) {
	t.Setenv("SSHMGR_VAULT_ROOT", "/tmp/vault-root")
	t.Setenv("SSHMGR_CONFIG_ROOT", "/tmp/config-root")
	t.Setenv("SSHMGR_STORE", "/tmp/vault-root/store.db")
	t.Setenv("SSHMGR_FILEKEY_PATH", "/tmp/vault-root/master.key")
	store := New()
	request := webui.AssistantSetupRequest{
		ToolID: "claude-code", ToolName: "Claude Code",
		ExecutablePath: "/opt/sshmgr", Token: "one-time-token",
	}

	guide, err := store.ManualGuide(request)
	if err != nil {
		t.Fatalf("ManualGuide failed: %v", err)
	}
	if !strings.Contains(guide.Command, "claude mcp add sshmgr -s user") {
		t.Fatalf("Claude command should use the sshmgr service and user scope: %s", guide.Command)
	}
	// Windows 上 `--` 必须带引号，否则会被 PowerShell 吃掉。
	separator := "--"
	if runtime.GOOS == "windows" {
		separator = `"--"`
	}
	for _, want := range []string{
		`-e SSHMGR_TOKEN=one-time-token`,
		`-e SSHMGR_VAULT_ROOT=/tmp/vault-root`,
		`-e SSHMGR_CONFIG_ROOT=/tmp/config-root`,
		`-e SSHMGR_STORE=/tmp/vault-root/store.db`,
		`-e SSHMGR_FILEKEY_PATH=/tmp/vault-root/master.key`,
		separator + ` /opt/sshmgr mcp`,
	} {
		if !strings.Contains(guide.Command, want) {
			t.Fatalf("Claude command missing %q: %s", want, guide.Command)
		}
	}

	var decoded struct {
		McpServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(guide.JSON), &decoded); err != nil {
		t.Fatalf("JSON should be valid: %v\n%s", err, guide.JSON)
	}
	server := decoded.McpServers["sshmgr"]
	if server.Command != "/opt/sshmgr" || len(server.Args) != 1 || server.Args[0] != "mcp" {
		t.Fatalf("JSON server should run /opt/sshmgr mcp, got %#v", server)
	}
	for _, want := range []string{
		"SSHMGR_TOKEN", "SSHMGR_VAULT_ROOT", "SSHMGR_CONFIG_ROOT", "SSHMGR_STORE", "SSHMGR_FILEKEY_PATH",
	} {
		if _, ok := server.Env[want]; !ok {
			t.Fatalf("JSON environment missing %q: %#v", want, server.Env)
		}
	}
}

func TestManualGuideUsesAdditionalArgumentsForClient(t *testing.T) {
	store := New()
	request := webui.AssistantSetupRequest{
		ToolID: "codex", ToolName: "Codex",
		ExecutablePath: "/opt/sshmgr", Token: "client-token",
		CommandArguments: []string{"mcp", "--cache", "--instance", "laptop"},
	}
	guide, err := store.ManualGuide(request)
	if err != nil {
		t.Fatalf("ManualGuide failed: %v", err)
	}
	// Windows 上 `--` 必须带引号，否则会被 PowerShell 吃掉。
	separator := "--"
	if runtime.GOOS == "windows" {
		separator = `"--"`
	}
	if !strings.Contains(guide.Command, separator+" /opt/sshmgr mcp --cache --instance laptop") {
		t.Fatalf("command should include client arguments: %s", guide.Command)
	}
	var decoded struct {
		McpServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(guide.JSON), &decoded); err != nil {
		t.Fatalf("JSON should be valid: %v\n%s", err, guide.JSON)
	}
	want := []string{"mcp", "--cache", "--instance", "laptop"}
	got := decoded.McpServers["sshmgr"].Args
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("JSON args = %#v, want %#v", got, want)
	}
}

func TestDisplayCommandQuotesOnlyArgumentsThatNeedQuoting(t *testing.T) {
	tests := []struct {
		operatingSystem string
		arguments       []string
		want            string
	}{
		{
			operatingSystem: "windows",
			arguments:       []string{"mcp", "add", "sshmgr", "--", `C:\Program Files\sshmgr.exe`, "mcp"},
			want:            `claude mcp add sshmgr "--" "C:\Program Files\sshmgr.exe" mcp`,
		},
		{
			operatingSystem: "windows",
			arguments:       []string{"--", `C:\Program Files\sshmgr.exe`, "mcp", "--cache", "--instance", "我的电脑"},
			want:            `claude "--" "C:\Program Files\sshmgr.exe" mcp --cache --instance "我的电脑"`,
		},
		{
			operatingSystem: "windows",
			arguments:       []string{"--env", "SSHMGR_TOKEN=abc", "--", "/opt/sshmgr", "mcp"},
			want:            `claude --env SSHMGR_TOKEN=abc "--" /opt/sshmgr mcp`,
		},
		{
			operatingSystem: "darwin",
			arguments:       []string{"--", "/opt/sshmgr", "mcp"},
			want:            `claude -- /opt/sshmgr mcp`,
		},
		{
			operatingSystem: "darwin",
			arguments:       []string{"two words"},
			want:            `claude 'two words'`,
		},
	}
	for _, test := range tests {
		if got := displayCommandForOS(test.operatingSystem, "claude", test.arguments); got != test.want {
			t.Fatalf("displayCommandForOS(%q, %#v) = %q, want %q", test.operatingSystem, test.arguments, got, test.want)
		}
	}
}

func TestDisplayCommandForWindowsRejectsDoubleQuotes(t *testing.T) {
	if got := displayCommandForOS("windows", "claude", []string{`C:\path with "quote"`}); got != "" {
		t.Fatalf("Windows command containing a double quote should be empty, got %q", got)
	}
}

func TestConfigureGivesEachToolCommandItsOwnDeadline(t *testing.T) {
	request := webui.AssistantSetupRequest{
		ToolID: "claude-code", ToolName: "Claude Code",
		ExecutablePath: "/opt/sshmgr", Token: "one-time-token", ReplaceExisting: true,
	}
	var deadlines []time.Time
	store := Store{runCommand: func(
		ctx context.Context, command string, arguments, environment []string,
	) (string, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatalf("command %q should have a deadline", command)
		}
		remaining := time.Until(deadline)
		if remaining <= 0 || remaining > commandTimeout {
			t.Fatalf("command %q deadline should be within %.0f seconds, remaining=%v", command, commandTimeout.Seconds(), remaining)
		}
		deadlines = append(deadlines, deadline)
		time.Sleep(30 * time.Millisecond) // 超过 Windows 系统时钟的刻度（约 16 毫秒）
		if len(arguments) == 3 && arguments[1] == "get" {
			return "sshmgr command=/opt/sshmgr args=[mcp]", nil
		}
		return "", nil
	}}

	result, err := store.Configure(request)
	if err != nil {
		t.Fatalf("Configure failed: %v", err)
	}
	if !result.Configured {
		t.Fatalf("Configure should succeed: %#v", result)
	}
	if len(deadlines) != 3 {
		t.Fatalf("command calls=%d, want 3", len(deadlines))
	}
	for index := 1; index < len(deadlines); index++ {
		if deadlines[index].Equal(deadlines[index-1]) {
			t.Fatalf("each command should get a fresh deadline, got equal deadlines at %d: %v", index, deadlines)
		}
	}
}

func TestConfigureFailureShowsFirstOutputLineAndHidesToken(t *testing.T) {
	request := webui.AssistantSetupRequest{
		ToolID: "claude-code", ToolName: "Claude Code",
		ExecutablePath: "/opt/sshmgr", Token: "one-time-token",
	}
	store := Store{runCommand: func(
		_ context.Context, command string, arguments, environment []string,
	) (string, error) {
		if len(arguments) == 3 && arguments[1] == "get" {
			return "", fmt.Errorf("no such MCP server")
		}
		return "\x1b[31m\n\rsome secret diagnostic for one-time-token\nsecond line", fmt.Errorf("add failed")
	}}

	result, err := store.Configure(request)
	if err != nil {
		t.Fatalf("Configure failed: %v", err)
	}
	want := "Claude Code 添加配置失败。工具输出：some secret diagnostic for [已隐藏]。"
	if result.Reason != want {
		t.Fatalf("failure reason = %q, want %q", result.Reason, want)
	}
	if strings.Contains(result.Reason, "one-time-token") {
		t.Fatalf("failure reason must not contain the token: %q", result.Reason)
	}
}

func TestFirstMeaningfulOutputLineTruncatesToTwoHundredCharacters(t *testing.T) {
	output := strings.Repeat("a", 250)
	if got := firstMeaningfulOutputLine(output, ""); len([]rune(got)) != 200 {
		t.Fatalf("output detail length = %d, want 200", len([]rune(got)))
	}
}

func TestConfigureRunsToolCommandsAndNotShell(t *testing.T) {
	t.Setenv("SSHMGR_VAULT_ROOT", "/tmp/vault-root")
	request := webui.AssistantSetupRequest{
		ToolID: "codex", ToolName: "Codex",
		ExecutablePath: "/opt/sshmgr", Token: "one-time-token",
	}
	var commands []string
	store := Store{runCommand: func(
		_ context.Context, command string, arguments, environment []string,
	) (string, error) {
		commands = append(commands, command+" "+strings.Join(arguments, " "))
		if command != "codex" {
			t.Errorf("unexpected command %q", command)
		}
		if len(arguments) == 3 && arguments[0] == "mcp" && arguments[1] == "get" {
			return "", fmt.Errorf("no such MCP server")
		}
		if len(environment) != 2 || environment[0] != "SSHMGR_TOKEN=one-time-token" ||
			environment[1] != "SSHMGR_VAULT_ROOT=/tmp/vault-root" {
			t.Errorf("add command environment=%#v", environment)
		}
		return "", nil
	}}

	result, err := store.Configure(request)
	if err != nil {
		t.Fatalf("Configure failed: %v", err)
	}
	if !result.Configured {
		t.Fatalf("Configure should succeed, result=%#v", result)
	}
	if len(commands) != 2 {
		t.Fatalf("command calls=%#v", commands)
	}
	if !strings.HasPrefix(commands[1], "codex mcp add sshmgr --env SSHMGR_TOKEN=one-time-token --") {
		t.Fatalf("Codex add arguments=%q", commands[1])
	}
	if !strings.Contains(commands[1], "-- /opt/sshmgr mcp") {
		t.Fatalf("Codex add should call the absolute executable: %q", commands[1])
	}
}

func TestConfigureDoesNotReplaceForeignEntry(t *testing.T) {
	request := webui.AssistantSetupRequest{
		ToolID: "claude-code", ToolName: "Claude Code",
		ExecutablePath: "/opt/sshmgr", Token: "one-time-token",
	}
	calls := 0
	store := Store{runCommand: func(
		_ context.Context, command string, arguments, environment []string,
	) (string, error) {
		calls++
		if len(arguments) == 3 && arguments[1] == "get" {
			return "sshmgr: command=other-tool", nil
		}
		return "", nil
	}}

	result, err := store.Configure(request)
	if err != nil {
		t.Fatalf("Configure failed: %v", err)
	}
	if result.Configured || !result.ForeignEntry {
		t.Fatalf("foreign entry should not be changed, result=%#v", result)
	}
	if calls != 1 {
		t.Fatalf("only the read command should run, calls=%d", calls)
	}
	if result.RemoveCommand == "" || result.AddCommand == "" {
		t.Fatalf("result should contain remove and add commands: %#v", result)
	}
}

func TestConfigureReplacesOnlyExistingSSHMgrEntryOnRotation(t *testing.T) {
	request := webui.AssistantSetupRequest{
		ToolID: "claude-code", ToolName: "Claude Code",
		ExecutablePath: "/opt/sshmgr", Token: "new-token",
		ReplaceExisting: true,
	}
	var actions []string
	store := Store{runCommand: func(
		_ context.Context, command string, arguments, environment []string,
	) (string, error) {
		switch arguments[1] {
		case "get":
			actions = append(actions, "get")
			return "sshmgr command=/opt/sshmgr args=[mcp]", nil
		case "remove":
			actions = append(actions, "remove")
		case "add":
			actions = append(actions, "add")
		}
		return "", nil
	}}

	result, err := store.Configure(request)
	if err != nil {
		t.Fatalf("Configure failed: %v", err)
	}
	if !result.Configured {
		t.Fatalf("rotation should configure the new token: %#v", result)
	}
	if strings.Join(actions, ",") != "get,remove,add" {
		t.Fatalf("rotation actions=%v", actions)
	}
}
