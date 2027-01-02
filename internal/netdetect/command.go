package netdetect

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf16"

	"ssh-manager-mcp/internal/models"
)

// OutputMarker 是固定识别命令输出协议的行首标记，与连通探测命令的标记
// 同样思路：远端命令只输出固定标记与系统工具原文，不拼接任何外部输入。
const OutputMarker = "SSHMGR-NET"

// 输出协议的各段名称。每一段都由 begin 行、系统工具输出与 end 行组成，
// 解析时按段读取，不认识的行一律忽略。
const (
	sectionIPAddr   = "ip-addr"
	sectionIPRoute  = "ip-route"
	sectionIPNeigh  = "ip-neigh"
	sectionIfconfig = "ifconfig"
	sectionRoute    = "route"
	sectionArp      = "arp"
	sectionWinAddr  = "win-addr"
	sectionWinRoute = "win-route"
	sectionWinNeigh = "win-neighbor"
)

// BuildDetectCommand 按服务器条目标注的 shell 类型生成一次读出全部网络
// 信息的固定只读命令。命令内容完全固定，不拼接任何调用方输入；返回的
// 命令字符串可以直接交给 SSH 会话执行。
func BuildDetectCommand(shell models.ShellType) (string, error) {
	switch models.NormalizeShellType(string(shell)) {
	case models.ShellPOSIX:
		return posixDetectScript(), nil
	case models.ShellPowerShell, models.ShellWindowsCmd:
		return windowsDetectCommand()
	default:
		return "", fmt.Errorf("未知 shell 类型 %q", string(shell))
	}
}

// BuildLocalDetectCommand 生成本机执行用的固定命令与启动参数。本机不走
// SSH，但执行与远端同样的固定脚本：Linux 与 macOS 用系统 shell；Windows
// 用 PowerShell 的编码命令包装，避免命令行换行与引号转义问题。
func BuildLocalDetectCommand(goos string) (program string, args []string, err error) {
	switch goos {
	case "linux", "darwin":
		return "/bin/sh", []string{"-c", posixDetectScript()}, nil
	case "windows":
		command, err := windowsDetectCommand()
		if err != nil {
			return "", nil, err
		}
		fields := strings.SplitN(command, " ", 4)
		if len(fields) != 4 {
			return "", nil, fmt.Errorf("Windows 识别命令格式错误")
		}
		return fields[0], fields[1:4], nil
	default:
		return "", nil, fmt.Errorf("不支持在本机操作系统 %q 上执行网络识别命令", goos)
	}
}

// posixDetectScript 生成 Linux 与 macOS 共用的固定只读脚本。脚本开头补
// PATH，让群晖这类非登录 shell 也能找到 /sbin 里的网络工具；随后逐段输
// 出标记与系统工具原文。所有命令都只是读取网络信息，不做任何修改。
func posixDetectScript() string {
	return strings.Join([]string{
		`PATH="/sbin:/usr/sbin:/bin:/usr/bin:/usr/local/sbin:/usr/local/bin:$PATH"`,
		`export PATH`,
		fmt.Sprintf(`echo '%s %s begin'`, OutputMarker, sectionIPAddr),
		`if command -v ip >/dev/null 2>&1; then ip -o -4 address show 2>/dev/null; fi`,
		fmt.Sprintf(`echo '%s %s end'`, OutputMarker, sectionIPAddr),
		fmt.Sprintf(`echo '%s %s begin'`, OutputMarker, sectionIPRoute),
		`if command -v ip >/dev/null 2>&1; then ip -4 route show 2>/dev/null; fi`,
		fmt.Sprintf(`echo '%s %s end'`, OutputMarker, sectionIPRoute),
		fmt.Sprintf(`echo '%s %s begin'`, OutputMarker, sectionIfconfig),
		`ifconfig -a 2>/dev/null`,
		fmt.Sprintf(`echo '%s %s end'`, OutputMarker, sectionIfconfig),
		fmt.Sprintf(`echo '%s %s begin'`, OutputMarker, sectionRoute),
		`netstat -rn -f inet 2>/dev/null || netstat -rn 2>/dev/null || route -n 2>/dev/null`,
		fmt.Sprintf(`echo '%s %s end'`, OutputMarker, sectionRoute),
		`sshmgr_gw=""`,
		`if command -v ip >/dev/null 2>&1; then sshmgr_gw=$(ip -4 route show default 2>/dev/null | awk '{for (i=1; i<=NF; i++) if ($i=="via") {print $(i+1); exit}}'); fi`,
		`if [ -z "$sshmgr_gw" ]; then sshmgr_gw=$(netstat -rn -f inet 2>/dev/null | awk '$1=="default" {print $2; exit}'); fi`,
		`if [ -z "$sshmgr_gw" ]; then sshmgr_gw=$(route -n 2>/dev/null | awk '$1=="0.0.0.0" {print $2; exit}'); fi`,
		`if [ -n "$sshmgr_gw" ] && command -v ping >/dev/null 2>&1; then ping -c1 -W1 "$sshmgr_gw" >/dev/null 2>&1 || true; fi`,
		fmt.Sprintf(`echo '%s %s begin'`, OutputMarker, sectionIPNeigh),
		`if command -v ip >/dev/null 2>&1; then ip -4 neigh show 2>/dev/null; fi`,
		fmt.Sprintf(`echo '%s %s end'`, OutputMarker, sectionIPNeigh),
		fmt.Sprintf(`echo '%s %s begin'`, OutputMarker, sectionArp),
		`arp -an 2>/dev/null || arp -a 2>/dev/null`,
		fmt.Sprintf(`echo '%s %s end'`, OutputMarker, sectionArp),
		`exit 0`,
	}, "\n")
}

// windowsDetectScript 生成 Windows 的固定只读 PowerShell 脚本。脚本先
// 把控制台输出编码改成 UTF-8，避免中文系统接口名输出乱码；随后输出带
// 前缀的结构化行，字段顺序固定，接口序号与接口说明一并输出供分类使用。
func windowsDetectScript() string {
	return strings.Join([]string{
		`[Console]::OutputEncoding=[System.Text.Encoding]::UTF8`,
		fmt.Sprintf(`Write-Output '%s %s begin'`, OutputMarker, sectionWinAddr),
		`Get-NetIPAddress -AddressFamily IPv4 | ForEach-Object {`,
		`  Write-Output ('ADDR|' + [string]$_.InterfaceIndex + '|' + $_.InterfaceAlias + '|' + $_.IPAddress + '|' + [string]$_.PrefixLength + '|' + $_.InterfaceDescription)`,
		`}`,
		fmt.Sprintf(`Write-Output '%s %s end'`, OutputMarker, sectionWinAddr),
		fmt.Sprintf(`Write-Output '%s %s begin'`, OutputMarker, sectionWinRoute),
		`Get-NetRoute -AddressFamily IPv4 -DestinationPrefix '0.0.0.0/0' -ErrorAction SilentlyContinue | ForEach-Object {`,
		`  Write-Output ('GW|' + $_.InterfaceAlias + '|' + $_.NextHop)`,
		`}`,
		fmt.Sprintf(`Write-Output '%s %s end'`, OutputMarker, sectionWinRoute),
		`$sshmgrGateway = Get-NetRoute -AddressFamily IPv4 -DestinationPrefix '0.0.0.0/0' -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty NextHop`,
		`if ($sshmgrGateway -and (Get-Command ping -ErrorAction SilentlyContinue)) { & ping -n 1 -w 1000 $sshmgrGateway 2>$null | Out-Null }`,
		fmt.Sprintf(`Write-Output '%s %s begin'`, OutputMarker, sectionWinNeigh),
		`Get-NetNeighbor -AddressFamily IPv4 -ErrorAction SilentlyContinue | Where-Object { $_.LinkLayerAddress } | ForEach-Object {`,
		`  Write-Output ('MAC|' + $_.IPAddress + '|' + $_.LinkLayerAddress)`,
		`}`,
		fmt.Sprintf(`Write-Output '%s %s end'`, OutputMarker, sectionWinNeigh),
	}, "\n")
}

// windowsDetectCommand 把 PowerShell 脚本编码成 -EncodedCommand 参数。
// 默认 shell 是 cmd 或 PowerShell 时，两种环境都能执行这条包装命令。
func windowsDetectCommand() (string, error) {
	script := windowsDetectScript()
	units := utf16.Encode([]rune(script))
	blob := make([]byte, len(units)*2)
	for index, unit := range units {
		binary.LittleEndian.PutUint16(blob[index*2:], unit)
	}
	encoded := base64.StdEncoding.EncodeToString(blob)
	return "powershell -NoProfile -NonInteractive -EncodedCommand " + encoded, nil
}
