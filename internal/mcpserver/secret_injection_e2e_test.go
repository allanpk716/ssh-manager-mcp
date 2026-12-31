package mcpserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/policy"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/testsshd"
)

// requirePOSIXRemoteSimulation 只在能真实执行 /bin/sh 的测试主机上继续。
// 这些用例的测试 SSH 服务器在本地执行收到的命令，用来模拟 POSIX 远端。
// Windows 上可用的 Git Bash 与 /bin/sh 在 printf 等行为上不一致；被测的
// 封装生成逻辑本身与测试主机系统无关，Ubuntu 持续集成已完整覆盖。
func requirePOSIXRemoteSimulation(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows 测试主机没有行为等价的 POSIX /bin/sh；封装生成逻辑由 Ubuntu 持续集成覆盖")
	}
}

// runRecordedPOSIXCommand 用测试主机的 /bin/sh 执行被记录的远端命令。
func runRecordedPOSIXCommand(command string, stdinBytes []byte) (string, string, int) {
	var stdout, stderr bytes.Buffer
	exitCode := runRecordedPOSIXCommandStream(command, stdinBytes, &stdout, &stderr)
	return stdout.String(), stderr.String(), exitCode
}

func runRecordedPOSIXCommandStream(command string, stdinBytes []byte, stdout, stderr io.Writer) int {
	localShell := exec.Command("/bin/sh", "-c", command)
	localShell.Stdin = bytes.NewReader(stdinBytes)
	localShell.Stdout = stdout
	localShell.Stderr = stderr
	if err := localShell.Run(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return exitErr.ExitCode()
		}
		_, _ = io.WriteString(stderr, err.Error())
		return 1
	}
	return 0
}

// TestSecretEnvironmentInjectionExecCommand covers the main end-to-end seam:
// the in-memory MCP client calls exec_command against an in-process SSH server,
// and that server runs the received command with a local POSIX shell. The test
// observes both the command text and the standard input seen by the target.
func TestSecretEnvironmentInjectionExecCommand(t *testing.T) {
	requirePOSIXRemoteSimulation(t)
	const secretValue = "injected-secret-%-backslash-\\-value\n"
	const secondSecretValue = "second-injected-value-\xff\n"
	const userCommand = `if IFS= read -r extra_stdin; then printf 'unexpected standard input'; fi; printf '%s\n' "$HF_TOKEN"; printf '%s\n' "$SECOND_TOKEN"`

	st := newStore(t)
	if err := st.AddSecretWithEnvironmentName("API_TOKEN", "Deploy token", []byte(secretValue), "HF_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AddSecretWithEnvironmentName("SECOND_TOKEN", "测试备注", []byte(secondSecretValue), "SECOND_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AddSecret("NO_ENV_TOKEN", "测试备注", []byte("not-an-environment-secret"), store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AddSecretWithEnvironmentName("OTHER_SERVER_TOKEN", "测试备注", []byte("other-server-secret"), "OTHER_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddServer(&models.Server{Name: "other-server", Host: "192.0.2.20", Port: 22, User: "u"}); err != nil {
		t.Fatal(err)
	}

	// If the injection wrapper reaches command policy, this rule blocks the call.
	// The original user command does not match it, so success proves policy saw
	// only the original command.
	if err := st.AddPolicyRule(policy.CustomRule{
		ID:          "INJECTION-LEAK",
		Shells:      []models.ShellType{models.ShellPOSIX},
		Regex:       `__sshmgr_.*`,
		Disposition: policy.DispositionBlock,
		Explanation: "test rule that catches an injection wrapper leaked into policy",
	}); err != nil {
		t.Fatal(err)
	}

	var commandMu sync.Mutex
	var remoteCommand string
	var remoteStdin []byte
	clientSession, serverID := newMaskingSSHToolClient(t, st, testsshd.Options{
		Password: "pw",
		Exec: func(command string, stdin io.Reader) (string, string, int) {
			stdinBytes, err := io.ReadAll(stdin)
			if err != nil {
				return "", "read standard input: " + err.Error(), 1
			}
			commandMu.Lock()
			remoteCommand, remoteStdin = command, stdinBytes
			commandMu.Unlock()

			return runRecordedPOSIXCommand(command, stdinBytes)
		},
	})
	if err := st.AllowSecrets([]string{"API_TOKEN", "SECOND_TOKEN", "NO_ENV_TOKEN"}, []string{"real"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AllowSecrets([]string{"OTHER_SERVER_TOKEN"}, []string{"other-server"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}

	result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "exec_command",
		Arguments: map[string]any{"server_id": serverID, "command": userCommand},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("exec_command failed: %+v", result.Content)
	}
	var output struct {
		Stdout string   `json:"stdout"`
		Masked []string `json:"masked"`
	}
	unmarshalToolJSON(t, result, &output)
	if output.Stdout != "{{sshmgr-secret:API_TOKEN}}\n{{sshmgr-secret:SECOND_TOKEN}}\n" {
		t.Fatalf("stdout = %q", output.Stdout)
	}
	if len(output.Masked) != 2 || output.Masked[0] != "API_TOKEN" || output.Masked[1] != "SECOND_TOKEN" {
		t.Fatalf("masked = %#v", output.Masked)
	}

	commandMu.Lock()
	gotCommand, gotStdin := remoteCommand, remoteStdin
	commandMu.Unlock()
	if strings.Contains(gotCommand, secretValue) {
		t.Fatalf("remote command leaked secret value: %q", gotCommand)
	}
	if strings.Contains(gotCommand, secondSecretValue) {
		t.Fatalf("remote command leaked second secret value: %q", gotCommand)
	}
	if !strings.Contains(gotCommand, userCommand) {
		t.Fatalf("remote command does not retain the original user command: %q", gotCommand)
	}
	if wantStdin := secretValue + secondSecretValue; string(gotStdin) != wantStdin {
		t.Fatalf("remote standard input = %q, want only the framed secret value", gotStdin)
	}
	auditRows, err := st.QueryAudit(store.AuditFilter{Actions: []string{"exec"}, Statuses: []string{"ok"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(auditRows) != 1 {
		t.Fatalf("successful exec audit rows = %d, want 1: %#v", len(auditRows), auditRows)
	}
	audit := auditRows[0]
	if audit.Command != userCommand {
		t.Fatalf("audit command = %q, want original command", audit.Command)
	}
	if len(audit.InjectedEnvironmentNames) != 2 || audit.InjectedEnvironmentNames[0] != "HF_TOKEN" || audit.InjectedEnvironmentNames[1] != "SECOND_TOKEN" {
		t.Fatalf("audit injected environment names = %#v", audit.InjectedEnvironmentNames)
	}
	if strings.Contains(strings.Join(audit.InjectedEnvironmentNames, "\n"), secretValue) || strings.Contains(strings.Join(audit.InjectedEnvironmentNames, "\n"), secondSecretValue) {
		t.Fatal("audit injected environment names leaked secret value")
	}
}

func TestSecretEnvironmentInjectionExecBackground(t *testing.T) {
	requirePOSIXRemoteSimulation(t)
	const secretValue = "background-injected-secret-value"
	const userCommand = `printf '%s\n' "$HF_TOKEN"`

	st := newStore(t)
	if err := st.AddSecretWithEnvironmentName("API_TOKEN", "Deploy token", []byte(secretValue), "HF_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}

	var commandMu sync.Mutex
	var remoteCommand string
	var remoteStdin []byte
	clientSession, serverID := newMaskingSSHToolClient(t, st, testsshd.Options{
		Password: "pw",
		ExecStream: func(command string, stdin io.Reader, stdout, stderr io.Writer) int {
			stdinBytes, err := io.ReadAll(stdin)
			if err != nil {
				_, _ = stderr.Write([]byte("read standard input: " + err.Error()))
				return 1
			}
			commandMu.Lock()
			remoteCommand, remoteStdin = command, stdinBytes
			commandMu.Unlock()

			return runRecordedPOSIXCommandStream(command, stdinBytes, stdout, stderr)
		},
	})
	if err := st.AllowSecrets([]string{"API_TOKEN"}, []string{"real"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}

	start := callBackgroundTool(t, clientSession, serverID, userCommand, 5)
	final := waitBackgroundTerminal(t, clientSession, start.TaskID)
	if final.Status != bgStatusDone {
		t.Fatalf("background task status = %q, want done", final.Status)
	}
	wantOutput := "{{sshmgr-secret:API_TOKEN}}\n"
	if final.Stdout != wantOutput {
		t.Fatalf("background stdout = %q, want %q", final.Stdout, wantOutput)
	}
	if len(final.Masked) != 1 || final.Masked[0] != "API_TOKEN" {
		t.Fatalf("background masked names = %#v", final.Masked)
	}

	commandMu.Lock()
	gotCommand, gotStdin := remoteCommand, remoteStdin
	commandMu.Unlock()
	if strings.Contains(gotCommand, secretValue) {
		t.Fatalf("remote background command leaked secret value: %q", gotCommand)
	}
	if !strings.Contains(gotCommand, userCommand) {
		t.Fatalf("remote background command does not retain the original command: %q", gotCommand)
	}
	if string(gotStdin) != secretValue {
		t.Fatalf("remote background standard input = %q, want only the secret value", gotStdin)
	}
	auditRows, err := st.QueryAudit(store.AuditFilter{Actions: []string{"exec-bg-start"}, Statuses: []string{"ok"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(auditRows) != 1 {
		t.Fatalf("successful background start audit rows = %d, want 1: %#v", len(auditRows), auditRows)
	}
	if len(auditRows[0].InjectedEnvironmentNames) != 1 || auditRows[0].InjectedEnvironmentNames[0] != "HF_TOKEN" {
		t.Fatalf("background audit injected environment names = %#v", auditRows[0].InjectedEnvironmentNames)
	}
	if strings.Contains(strings.Join(auditRows[0].InjectedEnvironmentNames, "\n"), secretValue) {
		t.Fatal("background audit injected environment names leaked secret value")
	}
}

func TestSecretEnvironmentInjectionBackgroundWarnings(t *testing.T) {
	st := newStore(t)
	if err := st.AddSecretWithEnvironmentName("GOOD_TOKEN", "测试备注", []byte("background-good-secret"), "GOOD_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AddSecretWithEnvironmentName("ZERO_TOKEN", "测试备注", []byte("background-zero-byte-value\x00"), "ZERO_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	clientSession, serverID := newMaskingSSHToolClient(t, st, testsshd.Options{
		Password: "pw",
		ExecStream: func(_ string, stdin io.Reader, stdout, _ io.Writer) int {
			_, _ = io.ReadAll(stdin)
			_, _ = stdout.Write([]byte("ran"))
			return 0
		},
	})
	if err := st.AllowSecrets([]string{"GOOD_TOKEN", "ZERO_TOKEN"}, []string{"real"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}

	result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "exec_background",
		Arguments: map[string]any{"server_id": serverID, "command": "printf ran", "timeout_seconds": 5},
	})
	if err != nil || result.IsError {
		t.Fatalf("exec_background failed: err=%v result=%+v", err, result.Content)
	}
	var start struct {
		TaskID            string   `json:"task_id"`
		Status            string   `json:"status"`
		InjectionWarnings []string `json:"injection_warnings"`
	}
	unmarshalToolJSON(t, result, &start)
	if start.TaskID == "" || start.Status != bgStatusRunning {
		t.Fatalf("exec_background output = %+v", start)
	}
	wantWarnings := []string{"环境变量 ZERO_TOKEN 未注入：值含空字节"}
	if len(start.InjectionWarnings) != 1 || start.InjectionWarnings[0] != wantWarnings[0] {
		t.Fatalf("start injection warnings = %#v, want %#v", start.InjectionWarnings, wantWarnings)
	}

	final := waitBackgroundTerminal(t, clientSession, start.TaskID)
	wantOutput := "ran\n环境变量 ZERO_TOKEN 未注入：值含空字节\n"
	if final.Stdout != wantOutput {
		t.Fatalf("background warning stdout = %q, want %q", final.Stdout, wantOutput)
	}
}

func TestSecretEnvironmentInjectionBackgroundSurvivesStoreRevocation(t *testing.T) {
	requirePOSIXRemoteSimulation(t)
	const secretValue = "background-revocation-secret-value"
	const userCommand = `printf '%s\n' "$HF_TOKEN"`

	storeA := newStore(t)
	if err := storeA.AddSecretWithEnvironmentName("API_TOKEN", "测试备注", []byte(secretValue), "HF_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var commandMu sync.Mutex
	var commands []string
	var standardInputs [][]byte
	addr, hostKey, cleanup := testsshd.Start(t, testsshd.Options{
		Password: "pw",
		ExecStream: func(command string, stdin io.Reader, stdout, stderr io.Writer) int {
			stdinBytes, err := io.ReadAll(stdin)
			if err != nil {
				_, _ = stderr.Write([]byte(err.Error()))
				return 1
			}
			commandMu.Lock()
			commands = append(commands, command)
			standardInputs = append(standardInputs, stdinBytes)
			callIndex := len(commands) - 1
			commandMu.Unlock()

			exitCode := runRecordedPOSIXCommandStream(command, stdinBytes, stdout, stderr)
			if callIndex == 0 {
				close(firstStarted)
				<-releaseFirst
			}
			return exitCode
		},
	})
	defer cleanup()
	serverID := seedRealServer(t, storeA, "real", addr, hostKey, "")
	profileID, err := storeA.AddProfile("agent-profile")
	if err != nil {
		t.Fatal(err)
	}
	if err := storeA.GrantServers(profileID, []string{serverID}); err != nil {
		t.Fatal(err)
	}
	if err := storeA.AllowSecrets([]string{"API_TOKEN"}, []string{"real"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}

	current := storeA
	server, tunnels, tasks, err := newServerFromSourceWithProject(t, func() *store.Store { return current }, profileID, "project-test", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tunnels.CloseAll()
	defer tasks.CloseAll()
	clientSession := connectInMemoryMCPClient(t, server)

	first := callBackgroundTool(t, clientSession, serverID, userCommand, 5)
	<-firstStarted
	if err := storeA.DisallowSecrets([]string{"API_TOKEN"}, []string{"real"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	revokedSnapshot, err := storeA.ExportSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	revokedStore := newStore(t)
	if err := revokedStore.ImportSnapshot(revokedSnapshot); err != nil {
		t.Fatal(err)
	}
	current = revokedStore
	close(releaseFirst)

	firstFinal := waitBackgroundTerminal(t, clientSession, first.TaskID)
	if firstFinal.Status != bgStatusDone || firstFinal.Stdout != "{{sshmgr-secret:API_TOKEN}}\n" {
		t.Fatalf("started task after revocation: status=%q stdout=%q", firstFinal.Status, firstFinal.Stdout)
	}

	second := callBackgroundTool(t, clientSession, serverID, userCommand, 5)
	secondFinal := waitBackgroundTerminal(t, clientSession, second.TaskID)
	if secondFinal.Status != bgStatusDone || secondFinal.Stdout != "\n" {
		t.Fatalf("new task after revocation: status=%q stdout=%q", secondFinal.Status, secondFinal.Stdout)
	}

	commandMu.Lock()
	gotCommands, gotInputs := append([]string(nil), commands...), append([][]byte(nil), standardInputs...)
	commandMu.Unlock()
	if len(gotCommands) != 2 || len(gotInputs) != 2 {
		t.Fatalf("background calls = %d commands, %d inputs, want 2: commands=%#v inputs=%#v", len(gotCommands), len(gotInputs), gotCommands, gotInputs)
	}
	if !strings.Contains(gotCommands[0], "HF_TOKEN") || strings.Contains(gotCommands[0], secretValue) || string(gotInputs[0]) != secretValue {
		t.Fatalf("started task lost its fixed injection: command=%q stdin=%q", gotCommands[0], gotInputs[0])
	}
	if gotCommands[1] != userCommand || strings.Contains(gotCommands[1], secretValue) || len(gotInputs[1]) != 0 {
		t.Fatalf("new task injected after revocation: command=%q stdin=%q", gotCommands[1], gotInputs[1])
	}
}

func TestSecretEnvironmentInjectionScopeAndRevocation(t *testing.T) {
	const secretValue = "authorized-secret-value"
	st := newStore(t)
	if err := st.AddSecretWithEnvironmentName("API_TOKEN", "测试备注", []byte(secretValue), "API_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AddSecret("NO_ENV_TOKEN", "测试备注", []byte("no-environment-secret-value"), store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AddSecretWithEnvironmentName("OTHER_SERVER_TOKEN", "测试备注", []byte("other-server-secret"), "OTHER_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddServer(&models.Server{Name: "other-server", Host: "192.0.2.20", Port: 22, User: "u"}); err != nil {
		t.Fatal(err)
	}
	var commandMu sync.Mutex
	var commands []string
	var standardInputs [][]byte
	clientSession, serverID := newMaskingSSHToolClient(t, st, testsshd.Options{
		Password: "pw",
		Exec: func(command string, stdin io.Reader) (string, string, int) {
			content, err := io.ReadAll(stdin)
			if err != nil {
				return "", err.Error(), 1
			}
			commandMu.Lock()
			commands = append(commands, command)
			standardInputs = append(standardInputs, content)
			commandMu.Unlock()
			return "ran", "", 0
		},
	})
	if err := st.AllowSecrets([]string{"API_TOKEN", "NO_ENV_TOKEN"}, []string{"real"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AllowSecrets([]string{"OTHER_SERVER_TOKEN"}, []string{"other-server"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}

	call := func() {
		result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "exec_command",
			Arguments: map[string]any{"server_id": serverID, "command": "printf ran"},
		})
		if err != nil || result.IsError {
			t.Fatalf("exec_command: err=%v result=%+v", err, result.Content)
		}
	}
	call()
	if err := st.DisallowSecrets([]string{"API_TOKEN"}, []string{"real"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	call()

	profiles, err := st.ListProfiles()
	if err != nil {
		t.Fatal(err)
	}
	profileID := ""
	for _, profile := range profiles {
		if profile.Name == "agent-profile" {
			profileID = profile.ID
		}
	}
	if profileID == "" {
		t.Fatal("could not find the seeded profile")
	}
	revokedSnapshot, err := st.ExportSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	revokedStore := newStore(t)
	if err := revokedStore.ImportSnapshot(revokedSnapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecCommandForProfile(context.Background(), revokedStore, "project-test", profileID, serverID, "printf ran", false, 5*time.Second, ExecConfirmation{}); err != nil {
		t.Fatal(err)
	}

	commandMu.Lock()
	gotCommands, gotInputs := append([]string(nil), commands...), append([][]byte(nil), standardInputs...)
	commandMu.Unlock()
	if len(gotCommands) != 3 || len(gotInputs) != 3 {
		t.Fatalf("calls = %d, want 3: commands=%#v inputs=%#v", len(gotCommands), gotCommands, gotInputs)
	}
	for i, command := range gotCommands {
		if strings.Contains(command, secretValue) || strings.Contains(command, "no-environment-secret-value") || strings.Contains(command, "other-server-secret") {
			t.Fatalf("command %d leaked a secret value: %q", i, command)
		}
	}
	if string(gotInputs[0]) != secretValue {
		t.Fatalf("first standard input = %q, want the authorized value", gotInputs[0])
	}
	if len(gotInputs[2]) != 0 {
		t.Fatalf("standard input after revocation = %q, want empty", gotInputs[2])
	}
	if strings.Contains(gotCommands[2], "API_TOKEN") {
		t.Fatalf("command after revocation still contains injection variable name: %q", gotCommands[2])
	}
}

func TestSecretEnvironmentInjectionPowerShell(t *testing.T) {
	const secretValue = "windows-secret-%-\\-\"中文\"\nsecond-line"
	// Windows PowerShell 5.1 的管道输出默认使用系统代码页，会把中文机密值
	// 改写成别的字节。用户命令自己切到 UTF-8 后，遮蔽逻辑才能按原值比对。
	const userCommand = `[Console]::OutputEncoding = [System.Text.Encoding]::UTF8; Write-Output $env:HF_TOKEN`
	st := newStore(t)
	if err := st.AddSecretWithEnvironmentName("API_TOKEN", "测试备注", []byte(secretValue), "HF_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}

	var commandMu sync.Mutex
	var remoteCommand string
	var remoteStdin []byte
	clientSession, serverID := newMaskingSSHToolClient(t, st, testsshd.Options{
		Password: "pw",
		Exec: func(command string, stdin io.Reader) (string, string, int) {
			stdinBytes, err := io.ReadAll(stdin)
			if err != nil {
				return "", "read standard input: " + err.Error(), 1
			}
			commandMu.Lock()
			remoteCommand, remoteStdin = command, stdinBytes
			commandMu.Unlock()
			return runRecordedPowerShellCommand(t, command, stdinBytes)
		},
	})
	if err := st.AllowSecrets([]string{"API_TOKEN"}, []string{"real"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	setRealServerShell(t, st, serverID, models.ShellPowerShell)

	result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "exec_command",
		Arguments: map[string]any{"server_id": serverID, "command": userCommand},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("exec_command failed: %+v", result.Content)
	}
	var output struct {
		Stdout string `json:"stdout"`
	}
	unmarshalToolJSON(t, result, &output)

	commandMu.Lock()
	gotCommand, gotStdin := remoteCommand, remoteStdin
	commandMu.Unlock()
	if strings.Contains(gotCommand, secretValue) {
		t.Fatalf("remote command leaked secret value: %q", gotCommand)
	}
	if !strings.Contains(gotCommand, userCommand) || !strings.Contains(gotCommand, "$env:HF_TOKEN") {
		t.Fatalf("remote command does not retain the PowerShell user command: %q", gotCommand)
	}
	if encodingChange, userCommandStart := strings.Index(gotCommand, "[Console]::OutputEncoding"), strings.Index(gotCommand, userCommand); encodingChange < userCommandStart {
		t.Fatalf("PowerShell injection must not change the user command output encoding: %q", gotCommand)
	}
	if string(gotStdin) != secretValue {
		t.Fatalf("remote standard input = %q, want only the framed secret value", gotStdin)
	}
	// PowerShell 在管道输出对象后补 Windows 换行；遮蔽本身已按机密值
	// 匹配。断言前只把这对换行字节归一成测试期望的换行字节。
	normalizedStdout := strings.ReplaceAll(output.Stdout, "\r\n", "\n")
	if normalizedStdout != "{{sshmgr-secret:API_TOKEN}}\n" {
		t.Fatalf("stdout = %q", output.Stdout)
	}
}

func runRecordedPowerShellCommand(t *testing.T, command string, stdinBytes []byte) (string, string, int) {
	t.Helper()
	powerShellName := "pwsh"
	if _, err := exec.LookPath(powerShellName); err != nil {
		if runtime.GOOS != "windows" {
			return "ran", "", 0
		}
		powerShellName = "powershell"
		if _, err := exec.LookPath(powerShellName); err != nil {
			return "ran", "", 0
		}
	}
	script, err := os.CreateTemp("", "remote-command-*.ps1")
	if err != nil {
		return "", err.Error(), 1
	}
	if _, err := script.Write([]byte(command)); err != nil {
		_ = script.Close()
		_ = os.Remove(script.Name())
		return "", err.Error(), 1
	}
	if err := script.Close(); err != nil {
		_ = os.Remove(script.Name())
		return "", err.Error(), 1
	}
	defer os.Remove(script.Name())
	localShell := exec.Command(powerShellName, "-NoProfile", "-NonInteractive", "-File", script.Name())
	localShell.Stdin = bytes.NewReader(stdinBytes)
	output := &bytes.Buffer{}
	errors := &bytes.Buffer{}
	localShell.Stdout = output
	localShell.Stderr = errors
	if err := localShell.Run(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return output.String(), errors.String(), exitErr.ExitCode()
		}
		return output.String(), errors.String() + err.Error(), 1
	}
	return output.String(), errors.String(), 0
}

func TestSecretEnvironmentInjectionWindowsCmd(t *testing.T) {
	const secretValue = `cmd-secret-%-中文`
	const userCommand = `chcp 65001 >NUL & echo %HF_TOKEN% "quoted" ^& echo second & exit 42`
	st := newStore(t)
	if err := st.AddSecretWithEnvironmentName("API_TOKEN", "测试备注", []byte(secretValue), "HF_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}

	var commandMu sync.Mutex
	var remoteCommand string
	var remoteStdin []byte
	clientSession, serverID := newMaskingSSHToolClient(t, st, testsshd.Options{
		Password: "pw",
		Exec: func(command string, stdin io.Reader) (string, string, int) {
			stdinBytes, err := io.ReadAll(stdin)
			if err != nil {
				return "", "read standard input: " + err.Error(), 1
			}
			commandMu.Lock()
			remoteCommand, remoteStdin = command, stdinBytes
			commandMu.Unlock()
			return runRecordedWindowsCmdCommand(t, command, stdinBytes)
		},
	})
	if err := st.AllowSecrets([]string{"API_TOKEN"}, []string{"real"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	setRealServerShell(t, st, serverID, models.ShellWindowsCmd)

	result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "exec_command",
		Arguments: map[string]any{"server_id": serverID, "command": userCommand},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("exec_command failed: %+v", result.Content)
	}
	var output struct {
		Stdout   string `json:"stdout"`
		ExitCode int    `json:"exit_code"`
	}
	unmarshalToolJSON(t, result, &output)

	commandMu.Lock()
	gotCommand, gotStdin := remoteCommand, remoteStdin
	commandMu.Unlock()
	if strings.Contains(gotCommand, secretValue) {
		t.Fatalf("remote command leaked secret value: %q", gotCommand)
	}
	if strings.Contains(gotCommand, userCommand) || strings.Contains(gotCommand, "HF_TOKEN") {
		t.Fatalf("remote command should contain only the fixed bootstrap: %q", gotCommand)
	}
	if bootstrap := encodedCommandScripts(gotCommand); len(bootstrap) != 1 ||
		!strings.HasPrefix(bootstrap[0], "$ProgressPreference='SilentlyContinue'") {
		t.Fatalf("remote command is not the fixed PowerShell bootstrap: %q", gotCommand)
	}
	injectionScript, values, ok := splitWindowsCmdInjectionFrames(gotStdin)
	if !ok {
		t.Fatalf("remote standard input has no script frame: %q", gotStdin)
	}
	if !strings.Contains(injectionScript, "$env:HF_TOKEN") ||
		!strings.Contains(injectionScript, `'/d /s /c "' + '`+userCommand+`' + '"'`) {
		t.Fatalf("cmd injection script does not set the secret and run the user command:\n%s", injectionScript)
	}
	if string(values) != secretValue {
		t.Fatalf("remote standard input values = %q, want only the secret value", values)
	}
	if runtime.GOOS == "windows" {
		if !strings.Contains(output.Stdout, `{{sshmgr-secret:API_TOKEN}} "quoted" & echo second`) ||
			strings.Contains(output.Stdout, secretValue) || output.ExitCode != 42 {
			t.Fatalf("stdout = %q", output.Stdout)
		}
	} else if output.Stdout != "ran" || output.ExitCode != 0 {
		t.Fatalf("stdout = %q exit = %d", output.Stdout, output.ExitCode)
	}
}

func runRecordedWindowsCmdCommand(t *testing.T, command string, stdinBytes []byte) (string, string, int) {
	t.Helper()
	if runtime.GOOS != "windows" {
		return "ran", "", 0
	}
	// 真实 Windows OpenSSH 对 cmd 服务器执行 `cmd.exe /c 收到的命令`。
	// 不能把命令改成临时批处理文件：批处理里的 for 变量要用 %%A，
	// 与命令行语法不同，会测试出另一个封装形态。
	localShell := exec.Command("cmd", "/d", "/c", command)
	localShell.Stdin = bytes.NewReader(stdinBytes)
	output := &bytes.Buffer{}
	errors := &bytes.Buffer{}
	localShell.Stdout = output
	localShell.Stderr = errors
	if err := localShell.Run(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return output.String(), errors.String(), exitErr.ExitCode()
		}
		return output.String(), errors.String() + err.Error(), 1
	}
	return output.String(), errors.String(), 0
}

func TestSecretEnvironmentInjectionWindowsValueWarningsDoNotStopCommand(t *testing.T) {
	tests := []struct {
		name     string
		shell    models.ShellType
		value    []byte
		wantWarn string
	}{
		{
			name:     "PowerShell 值不是合法 UTF-8",
			shell:    models.ShellPowerShell,
			value:    []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
			wantWarn: "环境变量 WINDOWS_TOKEN 未注入：Windows 上值不是合法 UTF-8\n",
		},
		{
			name:     "cmd 值不是合法 UTF-8",
			shell:    models.ShellWindowsCmd,
			value:    []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
			wantWarn: "环境变量 WINDOWS_TOKEN 未注入：Windows 上值不是合法 UTF-8\n",
		},
		{
			name:     "cmd 值含换行",
			shell:    models.ShellWindowsCmd,
			value:    []byte("first\r\nsecond\n"),
			wantWarn: "环境变量 WINDOWS_TOKEN 未注入：cmd 下值含换行\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			st := newStore(t)
			if err := st.AddSecretWithEnvironmentName("WINDOWS_SECRET", "测试备注", test.value, "WINDOWS_TOKEN", store.CLISource()); err != nil {
				t.Fatal(err)
			}
			var commandMu sync.Mutex
			var remoteCommand string
			var remoteStdin []byte
			clientSession, serverID := newMaskingSSHToolClient(t, st, testsshd.Options{
				Password: "pw",
				Exec: func(command string, stdin io.Reader) (string, string, int) {
					stdinBytes, err := io.ReadAll(stdin)
					if err != nil {
						return "", "read standard input: " + err.Error(), 1
					}
					commandMu.Lock()
					remoteCommand, remoteStdin = command, stdinBytes
					commandMu.Unlock()
					return "ran", "", 0
				},
			})
			if err := st.AllowSecrets([]string{"WINDOWS_SECRET"}, []string{"real"}, store.CLISource()); err != nil {
				t.Fatal(err)
			}
			setRealServerShell(t, st, serverID, test.shell)

			result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      "exec_command",
				Arguments: map[string]any{"server_id": serverID, "command": "echo ok"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError {
				t.Fatalf("exec_command failed: %+v", result.Content)
			}
			var output struct {
				Stdout string `json:"stdout"`
			}
			unmarshalToolJSON(t, result, &output)

			commandMu.Lock()
			gotCommand, gotStdin := remoteCommand, remoteStdin
			commandMu.Unlock()
			if want := "ran\n" + test.wantWarn; output.Stdout != want {
				t.Fatalf("stdout = %q, want %q", output.Stdout, want)
			}
			if len(gotStdin) != 0 {
				t.Fatalf("remote standard input = %q, want empty", gotStdin)
			}
			if gotCommand != "echo ok" {
				t.Fatalf("remote command = %q, want only the original user command", gotCommand)
			}
		})
	}
}

func setRealServerShell(t *testing.T, st *store.Store, serverID string, shell models.ShellType) {
	t.Helper()
	server, err := st.GetServer(serverID)
	if err != nil || server == nil {
		t.Fatalf("read server: %v %v", server, err)
	}
	server.ShellType = shell
	if err := st.UpdateServer(server); err != nil {
		t.Fatal(err)
	}
}

func TestSecretEnvironmentInjectionWarningsDoNotStopCommand(t *testing.T) {
	const zeroByteValue = "zero-byte-secret-value\x00"
	st := newStore(t)
	if err := st.AddSecretWithEnvironmentName("ZERO_TOKEN", "测试备注", []byte(zeroByteValue), "ZERO_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AddSecretWithEnvironmentName("UNKNOWN_SHELL_TOKEN", "测试备注", []byte("unknown-shell-secret-value"), "UNKNOWN_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	clientSession, serverID := newMaskingSSHToolClient(t, st, testsshd.Options{
		Password: "pw",
		Exec: func(_ string, stdin io.Reader) (string, string, int) {
			_, _ = io.ReadAll(stdin)
			return "ran", "", 0
		},
	})
	if err := st.AllowSecrets([]string{"ZERO_TOKEN", "UNKNOWN_SHELL_TOKEN"}, []string{"real"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	srv, err := st.GetServer(serverID)
	if err != nil || srv == nil {
		t.Fatalf("read server: %v %v", srv, err)
	}
	srv.ShellType = "unknown-shell"
	if err := st.UpdateServer(srv); err != nil {
		t.Fatal(err)
	}

	firstResult, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "exec_command",
		Arguments: map[string]any{"server_id": serverID, "command": "printf ran"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !firstResult.IsError {
		t.Fatalf("unknown shell should first ask for command-policy confirmation: %+v", firstResult.Content)
	}
	firstText := toolResultText(firstResult)
	confirmation := regexp.MustCompile(`confirmation code ([A-Z2-9]+):`).FindStringSubmatch(firstText)
	if len(confirmation) != 2 {
		t.Fatalf("could not read confirmation code from %q", firstText)
	}
	result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "exec_command",
		Arguments: map[string]any{
			"server_id": serverID, "command": "printf ran",
			"confirmation_code": confirmation[1], "confirmation_reason": "test consent",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("exec_command failed after confirmation: %+v", result.Content)
	}
	var unknownShellOutput struct {
		Stdout string `json:"stdout"`
	}
	unmarshalToolJSON(t, result, &unknownShellOutput)
	wantUnknownShell := "ran\n环境变量 UNKNOWN_TOKEN 未注入：服务器 shell 类型未知\n环境变量 ZERO_TOKEN 未注入：服务器 shell 类型未知\n"
	if unknownShellOutput.Stdout != wantUnknownShell {
		t.Fatalf("unknown-shell stdout = %q, want %q", unknownShellOutput.Stdout, wantUnknownShell)
	}

	srv.ShellType = models.ShellPOSIX
	if err := st.UpdateServer(srv); err != nil {
		t.Fatal(err)
	}
	result, err = clientSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "exec_command",
		Arguments: map[string]any{"server_id": serverID, "command": "printf ran"},
	})
	if err != nil || result.IsError {
		t.Fatalf("POSIX exec_command: err=%v text=%q", err, toolResultText(result))
	}
	var posixOutput struct {
		Stdout string `json:"stdout"`
	}
	unmarshalToolJSON(t, result, &posixOutput)
	wantZeroByte := "ran\n环境变量 ZERO_TOKEN 未注入：值含空字节\n"
	if posixOutput.Stdout != wantZeroByte {
		t.Fatalf("zero-byte stdout = %q, want %q", posixOutput.Stdout, wantZeroByte)
	}
}

func TestSecretEnvironmentInjectionReadFailureWarnsOnlyFailedVariable(t *testing.T) {
	requirePOSIXRemoteSimulation(t)
	dbPath := filepath.Join(t.TempDir(), "secrets.db")
	st := newStoreAt(t, dbPath)
	if err := st.AddSecretWithEnvironmentName("GOOD_SECRET", "测试备注", []byte("read-failure-good-value"), "GOOD_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AddSecretWithEnvironmentName("BAD_SECRET", "测试备注", []byte("read-failure-bad-value"), "BAD_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}

	clientSession, serverID := newMaskingSSHToolClient(t, st, testsshd.Options{
		Password: "pw",
		Exec: func(command string, stdin io.Reader) (string, string, int) {
			stdinBytes, err := io.ReadAll(stdin)
			if err != nil {
				return "", err.Error(), 1
			}
			return runRecordedPOSIXCommand(command, stdinBytes)
		},
	})
	if err := st.AllowSecrets([]string{"GOOD_SECRET", "BAD_SECRET"}, []string{"real"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	if _, err := rawDB.Exec(`UPDATE secrets SET value_blob=? WHERE name=?`, []byte("not-encrypted"), "BAD_SECRET"); err != nil {
		t.Fatal(err)
	}

	result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "exec_command",
		Arguments: map[string]any{"server_id": serverID, "command": `printf '%s' "${GOOD_TOKEN:-unset}${BAD_TOKEN:-unset}"`},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("exec_command failed: %+v", result.Content)
	}
	var output struct {
		Stdout string `json:"stdout"`
	}
	unmarshalToolJSON(t, result, &output)
	want := "{{sshmgr-secret:GOOD_SECRET}}unset\n环境变量 BAD_TOKEN 未注入：读取机密值失败\n"
	if output.Stdout != want {
		t.Fatalf("stdout = %q, want %q", output.Stdout, want)
	}
}

func TestSecretEnvironmentInjectionSkipsFileTransfer(t *testing.T) {
	const secretValue = "file-transfer-secret-value"
	st := newStore(t)
	if err := st.AddSecretWithEnvironmentName("FILE_TOKEN", "测试备注", []byte(secretValue), "FILE_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	var commandMu sync.Mutex
	var execStandardInputs [][]byte
	clientSession, serverID := newMaskingSSHToolClient(t, st, testsshd.Options{
		Password: "pw",
		Exec: func(_ string, stdin io.Reader) (string, string, int) {
			content, err := io.ReadAll(stdin)
			if err != nil {
				return "", err.Error(), 1
			}
			commandMu.Lock()
			execStandardInputs = append(execStandardInputs, content)
			commandMu.Unlock()
			return "", "", 0
		},
	})
	if err := st.AllowSecrets([]string{"FILE_TOKEN"}, []string{"real"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}

	const fileBody = "uploaded body without injection frame"
	remotePath := filepath.ToSlash(filepath.Join(t.TempDir(), "uploaded.txt"))
	result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "upload_content",
		Arguments: map[string]any{
			"server_id":   serverID,
			"content":     base64.StdEncoding.EncodeToString([]byte(fileBody)),
			"remote_path": remotePath,
			"encoding":    "base64",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("upload_content failed: %+v", result.Content)
	}

	gotFile, err := os.ReadFile(filepath.FromSlash(remotePath))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotFile) != fileBody || bytes.Contains(gotFile, []byte(secretValue)) {
		t.Fatalf("uploaded file = %q, want %q and no secret value", gotFile, fileBody)
	}
	commandMu.Lock()
	inputs := append([][]byte(nil), execStandardInputs...)
	commandMu.Unlock()
	for i, input := range inputs {
		if bytes.Contains(input, []byte(secretValue)) {
			t.Fatalf("file transfer exec standard input %d leaked secret value: %q", i, input)
		}
	}
}

func TestSecretEnvironmentInjectionWarningIsNotTruncated(t *testing.T) {
	st := newStore(t)
	if err := st.AddSecretWithEnvironmentName("ZERO_TOKEN", "测试备注", []byte("truncation-zero-byte-value\x00"), "ZERO_TOKEN", store.CLISource()); err != nil {
		t.Fatal(err)
	}
	clientSession, serverID := newMaskingSSHToolClient(t, st, testsshd.Options{
		Password: "pw",
		Exec: func(string, io.Reader) (string, string, int) {
			return strings.Repeat("x", int(MaxOutputBytes)), "", 0
		},
	})
	if err := st.AllowSecrets([]string{"ZERO_TOKEN"}, []string{"real"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}

	result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "exec_command",
		Arguments: map[string]any{"server_id": serverID, "command": "printf full"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("exec_command failed: %+v", result.Content)
	}
	var output struct {
		Stdout    string `json:"stdout"`
		Truncated bool   `json:"truncated"`
	}
	unmarshalToolJSON(t, result, &output)
	warning := "\n环境变量 ZERO_TOKEN 未注入：值含空字节\n"
	wantLength := int(MaxOutputBytes) + len(warning)
	if len(output.Stdout) != wantLength {
		t.Fatalf("stdout length = %d, want %d", len(output.Stdout), wantLength)
	}
	if !strings.HasSuffix(output.Stdout, warning) {
		t.Fatalf("stdout does not end with the untruncated warning: %q", output.Stdout[len(output.Stdout)-100:])
	}
	if output.Truncated {
		t.Fatal("warning must not turn command output into truncated output")
	}
}

func toolResultText(result *mcp.CallToolResult) string {
	var text strings.Builder
	for _, content := range result.Content {
		if textContent, ok := content.(*mcp.TextContent); ok {
			text.WriteString(textContent.Text)
		}
	}
	return text.String()
}
