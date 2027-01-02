package netdetect

import (
	"encoding/base64"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
)

func TestBuildDetectCommandIsFixedAndSafe(t *testing.T) {
	first, err := BuildDetectCommand(models.ShellPOSIX)
	if err != nil {
		t.Fatalf("BuildDetectCommand(posix) 出错：%v", err)
	}
	second, _ := BuildDetectCommand(models.ShellPOSIX)
	if first != second {
		t.Fatal("固定识别命令必须是确定性的：两次生成结果不同")
	}
	// 命令不接收任何调用方输入；这里检查固定脚本的形状，防止后续改动
	// 意外引入字符串拼接。
	for _, want := range []string{
		`PATH="/sbin:/usr/sbin:/bin:/usr/bin:/usr/local/sbin:/usr/local/bin:$PATH"`,
		"echo 'SSHMGR-NET ip-addr begin'",
		"ip -o -4 address show",
		"ip -4 route show",
		"ip -4 neigh show",
		"ifconfig -a",
		"netstat -rn -f inet",
		"route -n",
		"arp -an",
		"exit 0",
	} {
		if !strings.Contains(first, want) {
			t.Errorf("固定识别命令缺少固定片段 %q", want)
		}
	}
	pingAt := strings.Index(first, "ping -c1 -W1")
	neighAt := strings.Index(first, "ip -4 neigh show")
	arpAt := strings.Index(first, "arp -an")
	if pingAt < 0 || neighAt < 0 || arpAt < 0 || pingAt > neighAt || pingAt > arpAt {
		t.Fatalf("POSIX 脚本应在读取邻居表之前尝试连接默认网关：\n%s", first)
	}
	if !strings.Contains(first, "command -v ping") {
		t.Fatalf("没有 ping 时应跳过：\n%s", first)
	}
	if strings.Count(first, "\n") < 20 {
		t.Errorf("固定识别命令过短，疑似被截断：\n%s", first)
	}
}

func TestBuildDetectCommandWindowsIsEncodedFixedScript(t *testing.T) {
	for _, shell := range []models.ShellType{models.ShellPowerShell, models.ShellWindowsCmd} {
		command, err := BuildDetectCommand(shell)
		if err != nil {
			t.Fatalf("BuildDetectCommand(%s) 出错：%v", shell, err)
		}
		prefix := "powershell -NoProfile -NonInteractive -EncodedCommand "
		if !strings.HasPrefix(command, prefix) {
			t.Fatalf("Windows 命令应以固定包装开头：%q", command)
		}
		encoded := strings.TrimPrefix(command, prefix)
		blob, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatalf("EncodedCommand 不是合法 Base64：%v", err)
		}
		script := decodeUTF16LEForTest(t, blob)
		for _, want := range []string{
			"[Console]::OutputEncoding=[System.Text.Encoding]::UTF8",
			"Get-NetIPAddress -AddressFamily IPv4",
			"Get-NetRoute -AddressFamily IPv4 -DestinationPrefix '0.0.0.0/0'",
			"Get-NetNeighbor -AddressFamily IPv4",
			"ADDR|",
			"GW|",
			"MAC|",
			"ping -n 1 -w 1000",
		} {
			if !strings.Contains(script, want) {
				t.Errorf("Windows 固定脚本缺少固定片段 %q", want)
			}
		}
		if strings.Contains(script, "`") {
			t.Errorf("Windows 固定脚本不应使用反引号拼接外部输入")
		}
		if pingAt := strings.Index(script, "ping -n 1 -w 1000"); pingAt < 0 ||
			pingAt > strings.Index(script, "Get-NetNeighbor") {
			t.Errorf("Windows 固定脚本应在读取邻居表之前尝试连接默认网关")
		}
		if len(command) > 8000 {
			t.Fatalf("Windows 识别命令长度 = %d，超过 cmd 的 8000 字符上限", len(command))
		}
	}
}

func TestBuildDetectCommandRejectsUnknownShell(t *testing.T) {
	if _, err := BuildDetectCommand(models.ShellType("unknown")); err == nil {
		t.Fatal("未知 shell 类型应返回错误")
	}
}

func TestBuildLocalDetectCommand(t *testing.T) {
	program, args, err := BuildLocalDetectCommand("darwin")
	if err != nil || program != "/bin/sh" || len(args) != 2 || args[0] != "-c" {
		t.Fatalf("macOS 本机命令 = %q %v %v", program, args, err)
	}
	if args[1] != posixDetectScript() {
		t.Fatal("本机命令应执行与远端完全相同的固定脚本")
	}
	program, args, err = BuildLocalDetectCommand("linux")
	if err != nil || program != "/bin/sh" || args[0] != "-c" {
		t.Fatalf("Linux 本机命令 = %q %v %v", program, args, err)
	}
	program, args, err = BuildLocalDetectCommand("windows")
	if err != nil || program != "powershell" || len(args) != 3 || args[0] != "-NoProfile" {
		t.Fatalf("Windows 本机命令 = %q %v %v", program, args, err)
	}
	if _, _, err := BuildLocalDetectCommand("plan9"); err == nil {
		t.Fatal("不支持的操作系统应返回错误")
	}
}

// decodeUTF16LEForTest 把 PowerShell -EncodedCommand 的 UTF-16LE 字节解
// 回脚本文本。
func decodeUTF16LEForTest(t *testing.T, blob []byte) string {
	t.Helper()
	if len(blob)%2 != 0 {
		t.Fatalf("UTF-16LE 字节长度不是偶数：%d", len(blob))
	}
	var builder strings.Builder
	for i := 0; i < len(blob); i += 2 {
		builder.WriteRune(rune(uint16(blob[i]) | uint16(blob[i+1])<<8))
	}
	return builder.String()
}
