// Package assistantsetup 检测本机 AI 工具，并通过这些工具自己的命令完成
// MCP 配置。Web UI 只依赖窄接口，不在页面层直接执行外部程序。
package assistantsetup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ssh-manager-mcp/internal/webui"
)

const commandTimeout = 20 * time.Second

// Store 是默认实现。lookupPath 与 runCommand 是测试替身注入点；生产构造
// 使用 New，两个函数分别落到标准库的查找与进程执行。
type Store struct {
	lookupPath func(string) (string, error)
	runCommand func(context.Context, string, []string, []string) (string, error)
}

// New 构造生产实现。命令按参数数组传给标准库，不经 shell。
func New() Store {
	return Store{
		lookupPath: exec.LookPath,
		runCommand: runProcess,
	}
}

var toolCommands = map[string]string{
	"claude-code": "claude",
	"codex":       "codex",
	"cursor":      "cursor",
}

// DetectTools 返回支持的 AI 工具。已检测到的工具排在前面，其余按固定顺
// 序排列；查找不到命令不算错误。
func (s Store) DetectTools() ([]webui.AssistantTool, error) {
	definitions := []webui.AssistantTool{
		{ID: "claude-code", Name: "Claude Code", SupportsAutoConfigure: true},
		{ID: "codex", Name: "Codex", SupportsAutoConfigure: true},
		{ID: "cursor", Name: "Cursor"},
		{ID: "other", Name: "其他工具"},
	}
	lookupPath := s.lookupPath
	if lookupPath == nil {
		lookupPath = exec.LookPath
	}
	for index := range definitions {
		command := toolCommands[definitions[index].ID]
		if command == "" {
			continue
		}
		if path, err := lookupPath(command); err == nil && path != "" {
			definitions[index].Detected = true
		}
	}
	sort.SliceStable(definitions, func(i, j int) bool {
		if definitions[i].Detected != definitions[j].Detected {
			return definitions[i].Detected
		}
		return false
	})
	return definitions, nil
}

// Configure 调用所选工具自己的 MCP 命令。若同名 sshmgr 条目已存在且不是
// 本次要替换的 sshmgr 条目，则不覆盖、不删除，并把可手动处理的命令交给
// 页面。
func (s Store) Configure(request webui.AssistantSetupRequest) (webui.AssistantSetupResult, error) {
	command, supports := toolCommands[request.ToolID]
	if !supports || !toolSupportsAutoConfigure(request.ToolID) {
		return webui.AssistantSetupResult{
			Reason: "这个工具需要手动配置。",
		}, nil
	}

	output, err := s.execute(command, inspectArguments(), nil)
	if err == nil {
		if !entryPointsToSSHMGR(output, request.ExecutablePath) {
			return webui.AssistantSetupResult{
				ForeignEntry:  true,
				Reason:        "这个工具里已经有名为 sshmgr 的配置，但它不是 sshmgr 的 MCP 命令。为避免误删，未做修改。",
				RemoveCommand: s.displayCommand(command, removeArguments(request.ToolID)),
				AddCommand:    s.displayAddCommand(request),
			}, nil
		}
		if !request.ReplaceExisting {
			return webui.AssistantSetupResult{
				AlreadyExists: true,
				Reason:        "这个工具里已经有 sshmgr 配置。未覆盖、未删除；想换新令牌时，先移除再添加。",
				RemoveCommand: s.displayCommand(command, removeArguments(request.ToolID)),
				AddCommand:    s.displayAddCommand(request),
			}, nil
		}
		if removeOutput, removeErr := s.execute(command, removeArguments(request.ToolID), nil); removeErr != nil {
			return webui.AssistantSetupResult{Reason: commandFailureText(request.ToolName, "移除旧配置", removeOutput, request.Token, removeErr)}, nil
		}
	} else if !isEntryMissing(err) {
		return webui.AssistantSetupResult{Reason: commandFailureText(request.ToolName, "读取现有配置", output, request.Token, err)}, nil
	}

	if addOutput, addErr := s.execute(command, addArguments(request), environmentArguments(request.Token)); addErr != nil {
		return webui.AssistantSetupResult{Reason: commandFailureText(request.ToolName, "添加配置", addOutput, request.Token, addErr)}, nil
	}
	return webui.AssistantSetupResult{Configured: true}, nil
}

// ManualGuide 生成给 owner 手动复制的命令或 JSON。JSON 使用 encoding/json
// 生成，保证 Windows 反斜杠正确转义。
func (s Store) ManualGuide(request webui.AssistantSetupRequest) (webui.AssistantManualGuide, error) {
	guide := webui.AssistantManualGuide{
		CommandName: "配置命令",
		CommandNote: "在终端运行。它会调用所选工具自己的配置命令。",
		JSON:        mcpJSON(request.ExecutablePath, request.Token, request.CommandArguments),
		JSONNote:    "把 JSON 中 sshmgr 这一段放进工具的 MCP 服务器配置。",
	}
	switch request.ToolID {
	case "claude-code", "codex":
		guide.Command = s.displayAddCommand(request)
	case "cursor":
		guide.Command = ""
		guide.CommandName = ""
		guide.CommandNote = ""
		guide.ConfigPath = cursorConfigurationPath()
		guide.JSONNote = "把下面内容合并到 ~/.cursor/mcp.json 的同一层。"
	case "other":
		guide.Command = ""
		guide.CommandName = ""
		guide.CommandNote = ""
		guide.JSONNote = "按你的工具说明，把下面内容放进 MCP 服务器配置。"
	}
	return guide, nil
}

func toolSupportsAutoConfigure(toolID string) bool {
	return toolID == "claude-code" || toolID == "codex"
}

func inspectArguments() []string {
	return []string{"mcp", "get", "sshmgr"}
}

func removeArguments(toolID string) []string {
	if toolID == "claude-code" {
		return []string{"mcp", "remove", "sshmgr", "-s", "user"}
	}
	return []string{"mcp", "remove", "sshmgr"}
}

func addArguments(request webui.AssistantSetupRequest) []string {
	arguments := []string{"mcp", "add", "sshmgr"}
	if request.ToolID == "claude-code" {
		arguments = append(arguments, "-s", "user")
	}
	environment := environmentArguments(request.Token)
	for _, value := range environment {
		if request.ToolID == "claude-code" {
			arguments = append(arguments, "-e", value)
		} else {
			arguments = append(arguments, "--env", value)
		}
	}
	arguments = append(arguments, "--", request.ExecutablePath)
	arguments = append(arguments, sshmgrArguments(request)...)
	return arguments
}

// sshmgrArguments returns the sshmgr command arguments. An empty request
// keeps the standalone output byte-for-byte identical.
func sshmgrArguments(request webui.AssistantSetupRequest) []string {
	if len(request.CommandArguments) == 0 {
		return []string{"mcp"}
	}
	return append([]string(nil), request.CommandArguments...)
}

func environmentArguments(token string) []string {
	values := []string{"SSHMGR_TOKEN=" + token}
	for _, name := range []string{
		"SSHMGR_VAULT_ROOT", "SSHMGR_CONFIG_ROOT", "SSHMGR_STORE", "SSHMGR_FILEKEY_PATH",
	} {
		if value := os.Getenv(name); value != "" {
			values = append(values, name+"="+value)
		}
	}
	return values
}

func (s Store) execute(command string, arguments, environment []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	run := s.runCommand
	if run == nil {
		run = runProcess
	}
	return run(ctx, command, arguments, environment)
}

func runProcess(ctx context.Context, command string, arguments, environment []string) (string, error) {
	process := exec.CommandContext(ctx, command, arguments...)
	process.Env = append(os.Environ(), environment...)
	var output bytes.Buffer
	process.Stdout = &output
	process.Stderr = &output
	if err := process.Run(); err != nil {
		return output.String(), err
	}
	return output.String(), nil
}

func entryPointsToSSHMGR(output, executablePath string) bool {
	if executablePath == "" || !strings.Contains(output, "mcp") {
		return false
	}
	variants := []string{executablePath, strings.ReplaceAll(executablePath, `\`, `\\`)}
	for _, variant := range variants {
		if strings.Contains(output, variant) {
			return true
		}
	}
	return false
}

func isEntryMissing(err error) bool {
	return err != nil && !errors.Is(err, context.DeadlineExceeded)
}

func commandFailureText(toolName, action, output, token string, err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("%s %s超时（20 秒）。%s", toolName, action, outputDetail(output, token))
	}
	return fmt.Sprintf("%s %s失败。%s", toolName, action, outputDetail(output, token))
}

func outputDetail(output, token string) string {
	detail := firstMeaningfulOutputLine(output, token)
	if detail == "" {
		return ""
	}
	return "工具输出：" + detail + "。"
}

func firstMeaningfulOutputLine(output, token string) string {
	if token != "" {
		output = strings.ReplaceAll(output, token, "[已隐藏]")
	}
	output = stripANSIControl(output)
	for _, line := range strings.FieldsFunc(output, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line = strings.TrimSpace(line)
		if line != "" {
			return truncateRunes(line, 200)
		}
	}
	return ""
}

func stripANSIControl(value string) string {
	var out []rune
	for index := 0; index < len(value); {
		if value[index] == 0x1b {
			index = skipANSISequence(value, index)
			continue
		}
		character, size := utf8.DecodeRuneInString(value[index:])
		if character != '\n' && character != '\r' && unicode.IsControl(character) {
			index += size
			continue
		}
		out = append(out, character)
		index += size
	}
	return string(out)
}

func skipANSISequence(value string, index int) int {
	index++
	if index >= len(value) {
		return index
	}
	switch value[index] {
	case '[':
		index++
		for index < len(value) && !isANSIFinalByte(value[index]) {
			index++
		}
		if index < len(value) {
			index++
		}
	case ']':
		for index < len(value) && value[index] != 0x07 && value[index] != 0x1b {
			index++
		}
		if index < len(value) && value[index] == 0x07 {
			index++
		}
	default:
		index++
	}
	return index
}

func isANSIFinalByte(value byte) bool {
	return value >= 0x40 && value <= 0x7e
}

func truncateRunes(value string, limit int) string {
	characters := []rune(value)
	if len(characters) <= limit {
		return value
	}
	return string(characters[:limit])
}

func (s Store) displayAddCommand(request webui.AssistantSetupRequest) string {
	command, ok := toolCommands[request.ToolID]
	if !ok {
		return ""
	}
	return s.displayCommand(command, addArguments(request))
}

func (s Store) displayCommand(command string, arguments []string) string {
	return displayCommandForOS(runtime.GOOS, command, arguments)
}

// displayCommandForOS 按目标操作系统生成给 owner 复制的命令。测试可以直
// 接传入 Windows，不依赖运行测试的机器。
func displayCommandForOS(operatingSystem, command string, arguments []string) string {
	values := append([]string{command}, arguments...)
	switch operatingSystem {
	case "windows":
		quoted, ok := quoteWindowsArguments(values)
		if !ok {
			return ""
		}
		return strings.Join(quoted, " ")
	default:
		return strings.Join(quotePOSIXArguments(values), " ")
	}
}

func quotePOSIXArguments(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if isPlainShellArgument(value) {
			out = append(out, value)
			continue
		}
		out = append(out, "'"+strings.ReplaceAll(value, "'", `'\''`)+"'")
	}
	return out
}

// quoteWindowsArguments 返回可直接粘贴到 PowerShell 的参数。值里出现双
// 引号时放弃整条命令，页面只保留 JSON 配置，避免生成错误转义。
func quoteWindowsArguments(values []string) ([]string, bool) {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if strings.Contains(value, `"`) {
			return nil, false
		}
		if value == "--" || !isPlainShellArgument(value) {
			out = append(out, `"`+value+`"`)
			continue
		}
		out = append(out, value)
	}
	return out, true
}

func isPlainShellArgument(value string) bool {
	if value == "" {
		return false
	}
	for _, character := range value {
		switch {
		case character >= 'a' && character <= 'z',
			character >= 'A' && character <= 'Z',
			character >= '0' && character <= '9',
			character == '_', character == '.', character == '/',
			character == ':', character == '=', character == '-':
		default:
			return false
		}
	}
	return true
}

func cursorConfigurationPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".cursor", "mcp.json")
}

func mcpJSON(executablePath, token string, arguments []string) string {
	type mcpServer struct {
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env"`
	}
	type configuration struct {
		McpServers map[string]mcpServer `json:"mcpServers"`
	}
	environment := map[string]string{"SSHMGR_TOKEN": token}
	for _, name := range []string{
		"SSHMGR_VAULT_ROOT", "SSHMGR_CONFIG_ROOT", "SSHMGR_STORE", "SSHMGR_FILEKEY_PATH",
	} {
		if value := os.Getenv(name); value != "" {
			environment[name] = value
		}
	}
	if executablePath == "" {
		executablePath = "sshmgr"
	}
	if len(arguments) == 0 {
		arguments = []string{"mcp"}
	}
	value := configuration{
		McpServers: map[string]mcpServer{
			"sshmgr": {
				Command: executablePath,
				Args:    arguments,
				Env:     environment,
			},
		},
	}
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return ""
	}
	return string(encoded)
}
