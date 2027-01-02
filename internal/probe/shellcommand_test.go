package probe

import (
	"encoding/base64"
	"encoding/binary"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"ssh-manager-mcp/internal/models"
)

func commandItems() []ShellCommandItem {
	return []ShellCommandItem{
		{Address: "192.0.2.10", Port: 445, Timeout: 1500 * time.Millisecond},
		{Address: "nas-a.local", Port: 22, Timeout: 1500 * time.Millisecond},
	}
}

// TestBuildShellProbeCommandRunsLocally: 在本机执行生成的 POSIX 与
// PowerShell 脚本，确认并行脚本语法可运行、输出协议能解析。端口故意处于
// 关闭状态，连接成功与否不影响断言。
func TestBuildShellProbeCommandRunsLocally(t *testing.T) {
	ports := make([]int, 0, 2)
	for len(ports) < 2 {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ports = append(ports, listener.Addr().(*net.TCPAddr).Port)
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
	}
	items := []ShellCommandItem{
		{Address: "127.0.0.1", Port: ports[0], Timeout: 200 * time.Millisecond},
		{Address: "127.0.0.1", Port: ports[1], Timeout: 200 * time.Millisecond},
	}

	if runtime.GOOS != "windows" {
		command, err := BuildShellProbeCommand(models.ShellPOSIX, items)
		if err != nil {
			t.Fatal(err)
		}
		scriptPath := filepath.Join(t.TempDir(), "posix-probe.sh")
		if err := os.WriteFile(scriptPath, []byte(command), 0600); err != nil {
			t.Fatal(err)
		}
		output, err := exec.Command("/bin/sh", scriptPath).Output()
		if err != nil {
			t.Fatalf("运行 POSIX 探测命令失败：%v\n%s", err, output)
		}
		results := ParseShellProbeOutput(string(output), len(items))
		for index, result := range results {
			if result.Category == models.ProbeErrorNoResult {
				t.Fatalf("POSIX 结果 %d 没有输出：output=%q results=%+v", index, output, results)
			}
		}
	}

	program := ""
	if path, err := exec.LookPath("pwsh"); err == nil {
		program = path
	} else if path, err := exec.LookPath("powershell"); err == nil {
		program = path
	}
	if program == "" {
		t.Skip("本机没有 PowerShell，跳过脚本执行检查")
	}
	command, err := BuildShellProbeCommand(models.ShellPowerShell, items)
	if err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(program, "-NoProfile", "-NonInteractive", "-Command", command).Output()
	if err != nil {
		t.Fatalf("运行 PowerShell 探测命令失败：%v\n%s", err, output)
	}
	results := ParseShellProbeOutput(string(output), len(items))
	for index, result := range results {
		if result.Category == models.ProbeErrorNoResult {
			t.Fatalf("PowerShell 结果 %d 没有输出：output=%q results=%+v", index, output, results)
		}
	}
}

// TestBuildShellProbeCommandContainsOnlyGeneratedValues: 三类 shell 的固定
// 命令只包含由 sshmgr 生成的地址、端口与超时；地址会经过合法性校验。
func TestBuildShellProbeCommandContainsOnlyGeneratedValues(t *testing.T) {
	for _, shell := range []models.ShellType{models.ShellPOSIX, models.ShellPowerShell, models.ShellWindowsCmd} {
		command, err := BuildShellProbeCommand(shell, commandItems())
		if err != nil {
			t.Fatalf("shell %s: %v", shell, err)
		}
		if shell == models.ShellWindowsCmd {
			command = decodeWindowsProbeCommand(t, command)
		}
		for _, want := range []string{"192.0.2.10", "nas-a.local", "445", "SSHMGR-PROBE"} {
			if !strings.Contains(command, want) {
				t.Fatalf("shell %s command missing %q:\n%s", shell, want, command)
			}
		}
		if strings.Contains(command, "; rm") || strings.Contains(command, "`") {
			t.Fatalf("shell %s command contains unexpected free text:\n%s", shell, command)
		}
	}
}

// TestBuildShellProbeCommandWindowsCmdUsesEncodedCommand: cmd 分支用
// -EncodedCommand 传送按 UTF-16LE 编码的 Base64 脚本；解码后应得到带换
// 行的完整原脚本，而不是被 cmd 命令行截断的形式。
func TestBuildShellProbeCommandWindowsCmdUsesEncodedCommand(t *testing.T) {
	command, err := BuildShellProbeCommand(models.ShellWindowsCmd, commandItems())
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "powershell -NoProfile -NonInteractive -EncodedCommand "
	if !strings.HasPrefix(command, prefix) {
		t.Fatalf("cmd command must use EncodedCommand:\n%s", command)
	}
	script := decodeWindowsProbeCommand(t, command)
	if !strings.Contains(script, "\n") {
		t.Fatalf("decoded script must keep newlines:\n%s", script)
	}
	for _, want := range []string{
		"function c(",
		"function w(",
		"ConnectAsync",
		".Wait(",
		"192.0.2.10 445 1500",
		"nas-a.local 22 1500",
		"Write-Output ('SSHMGR-PROBE",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("decoded script missing %q:\n%s", want, script)
		}
	}
}

// TestBuildShellProbeCommandUsesParallelExecution: POSIX 用后台子进程与
// wait，随后逐个顺序复测；PowerShell 用异步连接同时发起，随后逐个顺序
// 复测。
func TestBuildShellProbeCommandUsesParallelExecution(t *testing.T) {
	posix, err := BuildShellProbeCommand(models.ShellPOSIX, commandItems())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"sshmgr_probe_one 0 192.0.2.10 445 1.5 &",
		"sshmgr_probe_one 1 nas-a.local 22 1.5 &",
		"wait",
		"sshmgr_probe_finalize 0 192.0.2.10 445 1.5",
		"sshmgr_probe_finalize 1 nas-a.local 22 1.5",
		"sshmgr_probe_attempt",
		"sshmgr_probe_median",
		"-le 3",
	} {
		if !strings.Contains(posix, want) {
			t.Fatalf("posix command missing parallel marker %q:\n%s", want, posix)
		}
	}
	if strings.Contains(posix, "sshmgr_probe_finalize 0 192.0.2.10 445 1.5 &") {
		t.Fatalf("posix finalize must run sequentially:\n%s", posix)
	}

	powerShell, err := BuildShellProbeCommand(models.ShellPowerShell, commandItems())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"$o.K=$o.C.ConnectAsync($h,$p)",
		"192.0.2.10 445 1500",
		"nas-a.local 22 1500",
		"function c(",
		"function w(",
		"if($o.K.IsCompleted){f $o}",
		"for($k=0;$k -lt 3;$k++)",
		"$o.M=(m $p[0] $p[1] $p[2])",
	} {
		if !strings.Contains(powerShell, want) {
			t.Fatalf("powershell command missing parallel marker %q:\n%s", want, powerShell)
		}
	}
	wStart := strings.Index(powerShell, "function w(")
	tableStart := strings.Index(powerShell, "$a='")
	waitStart := strings.Index(powerShell, "$o.K.Wait(")
	if wStart < 0 || tableStart <= wStart || waitStart <= wStart || waitStart >= tableStart {
		t.Fatalf("powershell second-phase wait must only live in the measure helper:\n%s", powerShell)
	}
}

// TestBuildShellProbeCommandPOSIXSequentialRemeasure: 本机同时探测一个监听
// 端口和一个不可达地址，监听端口的最终耗时不应被不可达地址的等待拉长。
func TestBuildShellProbeCommandPOSIXSequentialRemeasure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX 命令只在非 Windows 本机执行")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			connection, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			_ = connection.Close()
		}
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	items := []ShellCommandItem{
		{Address: "127.0.0.1", Port: port, Timeout: 300 * time.Millisecond},
		{Address: "192.0.2.1", Port: 81, Timeout: 300 * time.Millisecond},
	}
	command, err := BuildShellProbeCommand(models.ShellPOSIX, items)
	if err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(t.TempDir(), "posix-probe.sh")
	if err := os.WriteFile(scriptPath, []byte(command), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command("/bin/sh", scriptPath).Output()
	if err != nil {
		t.Fatalf("运行 POSIX 探测命令失败：%v\n%s", err, output)
	}
	for _, marker := range []string{"SSHMGR-PROBE 0 ", "SSHMGR-PROBE 1 "} {
		if count := strings.Count(string(output), marker); count != 1 {
			t.Fatalf("每个地址应只输出一行 %q，实际 %d 次：output=%q", marker, count, output)
		}
	}
	results := ParseShellProbeOutput(string(output), len(items))
	if !results[0].OK {
		t.Fatalf("监听端口应探测成功：%q results=%+v", output, results)
	}
	if results[0].Duration < 0 || results[0].Duration >= 100*time.Millisecond {
		t.Fatalf("监听端口耗时 = %s，应小于 100 毫秒：%q results=%+v",
			results[0].Duration, output, results)
	}
	if results[1].Category == models.ProbeErrorNoResult {
		t.Fatalf("不可达地址也应输出一行结果：%q results=%+v", output, results)
	}
}

// TestBuildShellProbeCommandPOSIXKeepsFirstPhaseOnRemeasureFailure: 第一段
// 连通、第二段复测失败时，保留第一段的连通结论与耗时。
func TestBuildShellProbeCommandPOSIXKeepsFirstPhaseOnRemeasureFailure(t *testing.T) {
	// 命令用系统时钟计时:测试机恰好校时、时钟往回跳时会得到负的耗时,
	// 解析结果是「耗时未知」。这不是要验证的内容,遇到就重测,最多 3 次。
	for attempt := 1; ; attempt++ {
		output, result := runPOSIXRemeasureFailure(t)
		if !result.OK {
			t.Fatalf("第二段失败时应保留第一段的连通结论：%q result=%+v", output, result)
		}
		if result.Duration >= 0 {
			return
		}
		if attempt == 3 || !strings.Contains(output, " ok -") {
			t.Fatalf("第二段失败时应保留第一段的耗时：%q result=%+v", output, result)
		}
	}
}

func runPOSIXRemeasureFailure(t *testing.T) (string, ShellProbeResult) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX 命令只在非 Windows 本机执行")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr == nil {
			_ = connection.Close()
		}
		_ = listener.Close()
	}()
	t.Cleanup(func() { _ = listener.Close() })
	items := []ShellCommandItem{
		{Address: "127.0.0.1", Port: port, Timeout: 300 * time.Millisecond},
	}
	command, err := BuildShellProbeCommand(models.ShellPOSIX, items)
	if err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(t.TempDir(), "posix-probe.sh")
	if err := os.WriteFile(scriptPath, []byte(command), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command("/bin/sh", scriptPath).Output()
	if err != nil {
		t.Fatalf("运行 POSIX 探测命令失败：%v\n%s", err, output)
	}
	results := ParseShellProbeOutput(string(output), len(items))
	return string(output), results[0]
}

// TestBuildShellProbeCommandPowerShellTimingScope: 本机没有 PowerShell 时用
// 静态断言检查计时只包住单次连接，不跨其他地址的等待。
func TestBuildShellProbeCommandPowerShellTimingScope(t *testing.T) {
	script, err := BuildShellProbeCommand(models.ShellPowerShell, commandItems())
	if err != nil {
		t.Fatal(err)
	}
	connectStart := strings.Index(script, "function c(")
	finalizeStart := strings.Index(script, "function f(")
	waitStart := strings.Index(script, "function w(")
	tableStart := strings.Index(script, "$a='")
	if connectStart < 0 || finalizeStart <= connectStart || waitStart <= finalizeStart || tableStart <= waitStart {
		t.Fatalf("powershell script missing connect/finalize/wait helpers in order:\n%s", script)
	}
	connectBody := script[connectStart:finalizeStart]
	for _, want := range []string{
		"[System.Diagnostics.Stopwatch]::StartNew()",
		"$o.K=$o.C.ConnectAsync($h,$p)",
	} {
		if !strings.Contains(connectBody, want) {
			t.Fatalf("connect helper missing %q:\n%s", want, connectBody)
		}
	}
	startNew := strings.Index(connectBody, "[System.Diagnostics.Stopwatch]::StartNew()")
	connect := strings.Index(connectBody, ".ConnectAsync(")
	if !(startNew >= 0 && connect > startNew) {
		t.Fatalf("connect helper stopwatch must start before one connection:\n%s", connectBody)
	}
	for _, forbidden := range []string{"foreach", "for(", "for (", ".Wait("} {
		if strings.Contains(connectBody, forbidden) {
			t.Fatalf("connect helper must not wait or loop over other addresses, found %q:\n%s", forbidden, connectBody)
		}
	}
	finalizeBody := script[finalizeStart:waitStart]
	for _, forbidden := range []string{"foreach", "for(", "for ("} {
		if strings.Contains(finalizeBody, forbidden) {
			t.Fatalf("finalize helper must not loop over other addresses, found %q:\n%s", forbidden, finalizeBody)
		}
	}
	waitBody := script[waitStart:tableStart]
	for _, want := range []string{
		"$o.K.Wait($o.T)",
		"f $o",
		"$o.W.Stop()",
		"$o.C.Close()",
	} {
		if !strings.Contains(waitBody, want) {
			t.Fatalf("measure helper missing %q:\n%s", want, waitBody)
		}
	}
	for _, forbidden := range []string{"foreach", "for(", "for ("} {
		if strings.Contains(waitBody, forbidden) {
			t.Fatalf("measure helper must not loop over other addresses, found %q:\n%s", forbidden, waitBody)
		}
	}
	batchBody := script[tableStart:]
	for _, want := range []string{
		"if($o.K.IsCompleted){f $o}",
		"for($k=0;$k -lt 3;$k++)",
		"$r=w (c $o.H $o.P $o.T)",
		"$o.M=(m $p[0] $p[1] $p[2])",
	} {
		if !strings.Contains(batchBody, want) {
			t.Fatalf("batch body missing %q:\n%s", want, batchBody)
		}
	}
	if strings.Contains(batchBody, ".Wait(") {
		t.Fatalf("first phase must poll IsCompleted instead of waiting sequentially:\n%s", batchBody)
	}
	if count := strings.Count(script, "Write-Output ('SSHMGR-PROBE"); count != 1 {
		t.Fatalf("powershell script must output one final line per address, found %d output statements:\n%s", count, script)
	}
}

// TestBuildShellProbeCommandPowerShellIsCompactWithoutComments: 脚本不发送
// 注释与缩进，并通过三数排序实现中位数逻辑。
func TestBuildShellProbeCommandPowerShellIsCompactWithoutComments(t *testing.T) {
	script, err := BuildShellProbeCommand(models.ShellPowerShell, commandItems())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(script, "#") {
		t.Fatalf("powershell script must not contain comments:\n%s", script)
	}
	for _, line := range strings.Split(script, "\n") {
		if line != strings.TrimSpace(line) {
			t.Fatalf("powershell script must not be indented, offending line %q:\n%s", line, script)
		}
	}
	if !strings.Contains(script, "-gt") || !strings.Contains(script, "$o.M=(m $p[0] $p[1] $p[2])") {
		t.Fatalf("powershell script missing median logic:\n%s", script)
	}
}

// TestBuildShellProbeCommandWindowsCmdLengthLimit: 32 个最长 IPv4 地址与
// 端口、5000 毫秒超时时，cmd 的完整命令长度不超过 7500 字符。
func TestBuildShellProbeCommandWindowsCmdLengthLimit(t *testing.T) {
	items := make([]ShellCommandItem, 32)
	for index := range items {
		items[index] = ShellCommandItem{
			Address: "255.255.255.255", Port: 65535, Timeout: 5000 * time.Millisecond,
		}
	}
	command, err := BuildShellProbeCommand(models.ShellWindowsCmd, items)
	if err != nil {
		t.Fatal(err)
	}
	if len(command) > 7500 {
		t.Fatalf("cmd 命令长度 = %d，超过 7500 字符上限", len(command))
	}
	powerShellCommand, err := BuildShellProbeCommand(models.ShellPowerShell, items)
	if err != nil {
		t.Fatal(err)
	}
	// 原生 PowerShell 脚本走同一份紧凑文本；它再经 UTF-16LE Base64 放进
	// cmd 后仍不超过 7500 字符，对应脚本本身最多 2792 个字符。
	if len(powerShellCommand) > 2792 {
		t.Fatalf("PowerShell 命令长度 = %d，超过 2792 字符上限", len(powerShellCommand))
	}
	script := decodeWindowsProbeCommand(t, command)
	if count := strings.Count(script, "255.255.255.255 65535 5000"); count != len(items) {
		t.Fatalf("decoded script contains %d full-length addresses, want %d", count, len(items))
	}
}

// TestBuildShellProbeCommandWindowsCmdRejectsOverlongHostnames: 长主机名让
// cmd 命令超过 8000 字符时返回明确的中文错误，不返回会被截断的命令。
func TestBuildShellProbeCommandWindowsCmdRejectsOverlongHostnames(t *testing.T) {
	longLabel := strings.Repeat("a", 63)
	longHost := strings.Join([]string{longLabel, longLabel, longLabel, longLabel}, ".")
	items := make([]ShellCommandItem, 32)
	for index := range items {
		items[index] = ShellCommandItem{
			Address: longHost, Port: 445, Timeout: time.Second,
		}
	}
	command, err := BuildShellProbeCommand(models.ShellWindowsCmd, items)
	if err == nil {
		t.Fatalf("超长主机名命令应报错，实际返回长度 %d 的命令", len(command))
	}
	if command != "" {
		t.Fatalf("超长命令报错时不应返回命令文本：%q", command)
	}
	if !strings.Contains(err.Error(), "超过") || !strings.Contains(err.Error(), "8000") {
		t.Fatalf("错误信息应明确写明超过 8000 字符：%v", err)
	}
}

// decodeWindowsProbeCommand 解码 cmd 分支的 -EncodedCommand 载荷，供测试
// 断言脚本内容。
func decodeWindowsProbeCommand(t *testing.T, command string) string {
	t.Helper()
	const prefix = "powershell -NoProfile -NonInteractive -EncodedCommand "
	if !strings.HasPrefix(command, prefix) {
		t.Fatalf("cmd command must use EncodedCommand:\n%s", command)
	}
	blob, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(command, prefix))
	if err != nil {
		t.Fatalf("EncodedCommand payload is not Base64: %v", err)
	}
	if len(blob) == 0 || len(blob)%2 != 0 {
		t.Fatalf("EncodedCommand payload is not UTF-16LE bytes: %d bytes", len(blob))
	}
	units := make([]uint16, len(blob)/2)
	for index := range units {
		units[index] = binary.LittleEndian.Uint16(blob[index*2:])
	}
	return string(utf16.Decode(units))
}

// TestBuildShellProbeCommandRejectsInvalidValues: 非法地址、端口或超时在
// 生成命令前被拒绝，任何自由文本都不会进入固定命令。
func TestBuildShellProbeCommandRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name  string
		items []ShellCommandItem
	}{
		{"address with space", []ShellCommandItem{{Address: "192.0.2.10; rm -rf /", Port: 445, Timeout: time.Second}}},
		{"address with substitution", []ShellCommandItem{{Address: "$(reboot)", Port: 445, Timeout: time.Second}}},
		{"address label starting with dash", []ShellCommandItem{{Address: "-nas.local", Port: 445, Timeout: time.Second}}},
		{"address label ending with dash", []ShellCommandItem{{Address: "nas-.local", Port: 445, Timeout: time.Second}}},
		{"empty address", []ShellCommandItem{{Address: "", Port: 445, Timeout: time.Second}}},
		{"port zero", []ShellCommandItem{{Address: "192.0.2.10", Port: 0, Timeout: time.Second}}},
		{"port too large", []ShellCommandItem{{Address: "192.0.2.10", Port: 65536, Timeout: time.Second}}},
		{"zero timeout", []ShellCommandItem{{Address: "192.0.2.10", Port: 445}}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			for _, shell := range []models.ShellType{models.ShellPOSIX, models.ShellPowerShell, models.ShellWindowsCmd} {
				if _, err := BuildShellProbeCommand(shell, testCase.items); err == nil {
					t.Fatalf("shell %s accepted invalid input %+v", shell, testCase.items)
				}
			}
		})
	}
}

// TestBuildShellProbeCommandPOSIXTimeoutWithoutScientificNotation: 超时超
// 过 1000 秒时，POSIX 命令仍使用十进制写法，避免 nc 收到 1e+03 这类值。
func TestBuildShellProbeCommandPOSIXTimeoutWithoutScientificNotation(t *testing.T) {
	command, err := BuildShellProbeCommand(models.ShellPOSIX, []ShellCommandItem{
		{Address: "192.0.2.10", Port: 445, Timeout: 1001 * time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(command, "sshmgr_probe_one 0 192.0.2.10 445 1001") {
		t.Fatalf("posix command must format the timeout as 1001:\n%s", command)
	}
	if strings.Contains(command, "e+") {
		t.Fatalf("posix command must not use scientific notation:\n%s", command)
	}
}

// TestParseShellProbeOutputHandlesProtocolLines: 固定协议行按序号回填；不认
// 识的行忽略；缺少的序号记为「服务器未返回结果」；乱行不影响结果。
func TestParseShellProbeOutputHandlesProtocolLines(t *testing.T) {
	output := "banner line\n" +
		"SSHMGR-PROBE 1 fail ? missing-tool\n" +
		"SSHMGR-PROBE 0 ok 3 \n" +
		"SSHMGR-PROBE 2 fail 1500 timeout\n" +
		"SSHMGR-PROBE 9 ok 1 \n" +
		"noise\n"

	got := ParseShellProbeOutput(output, 3)
	want := []ShellProbeResult{
		{OK: true, Category: models.ProbeErrorNone, Duration: 3 * time.Millisecond},
		{OK: false, Category: models.ProbeErrorMissingTool, Duration: -1},
		{OK: false, Category: models.ProbeErrorTimeout, Duration: 1500 * time.Millisecond},
	}
	if len(got) != len(want) {
		t.Fatalf("results = %+v, want %d entries", got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("result %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestParseShellProbeOutputMissingLinesAndUnknownCategories: 缺行记为「服务
// 器未返回结果」；未知分类归入「其他」。
func TestParseShellProbeOutputMissingLinesAndUnknownCategories(t *testing.T) {
	got := ParseShellProbeOutput("SSHMGR-PROBE 0 fail 7 weird-category\n", 2)
	if got[0].OK || got[0].Category != models.ProbeErrorOther || got[0].Duration != 7*time.Millisecond {
		t.Fatalf("result 0 = %+v, want other with duration", got[0])
	}
	if got[1].OK || got[1].Category != models.ProbeErrorNoResult {
		t.Fatalf("result 1 = %+v, want the no-result category", got[1])
	}
}
