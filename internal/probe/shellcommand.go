package probe

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"ssh-manager-mcp/internal/models"
)

// OutputMarker 是服务器上固定探测命令输出协议的行首标记。
const OutputMarker = "SSHMGR-PROBE"

// windowsCmdCommandMaxLength 是 cmd 环境下允许生成的完整命令行上限。
// cmd 的命令行上限是 8191 个字符，这里留出余量并在超过 8000 个字符时
// 直接报错，避免把会被截断的命令发到远端。
const windowsCmdCommandMaxLength = 8000

// ShellCommandItem 是固定探测命令里的一个地址任务。
type ShellCommandItem struct {
	Address string
	Port    int
	Timeout time.Duration
}

// ShellProbeResult 是服务器为一条地址任务返回的结论。
type ShellProbeResult struct {
	OK       bool
	Category models.ProbeErrorCategory
	// Duration 是建连耗时；负值表示服务器取不到毫秒时钟、耗时未知。
	Duration time.Duration
}

// BuildShellProbeCommand 按服务器条目标注的 shell 类型生成一次跑完全部
// 地址任务的固定命令。命令里只出现校验过的地址、端口与超时，不拼接任
// 何调用方自由文本。
func BuildShellProbeCommand(shell models.ShellType, items []ShellCommandItem) (string, error) {
	if len(items) == 0 {
		return "", fmt.Errorf("探测地址列表为空")
	}
	normalizedShell := models.NormalizeShellType(string(shell))
	invocations := make([]string, 0, len(items))
	finalizations := make([]string, 0, len(items))
	powerShellEntries := make([]string, 0, len(items))
	for index, item := range items {
		if err := validateProbeAddress(item.Address); err != nil {
			return "", err
		}
		if item.Port < 1 || item.Port > 65535 {
			return "", fmt.Errorf("端口 %d 超出范围（1-65535）", item.Port)
		}
		if item.Timeout <= 0 {
			return "", fmt.Errorf("地址 %s 的探测超时必须为正数", item.Address)
		}
		switch normalizedShell {
		case models.ShellPOSIX:
			invocations = append(invocations, probeInvocationForShell(normalizedShell, index, item))
			finalizations = append(finalizations, posixFinalizeInvocation(index, item))
		case models.ShellPowerShell, models.ShellWindowsCmd:
			// 地址表用分号分隔，每项内部用空格分隔地址、端口与超时毫秒；
			// 不再为每个地址拼一段带注释的调用，避免 cmd 命令行超长。
			powerShellEntries = append(powerShellEntries, fmt.Sprintf(
				"%s %d %d", item.Address, item.Port, item.Timeout.Milliseconds()))
		}
	}
	switch normalizedShell {
	case models.ShellPOSIX:
		return posixProbeCommand(invocations, finalizations), nil
	case models.ShellPowerShell:
		return powerShellProbeCommand(strings.Join(powerShellEntries, ";")), nil
	case models.ShellWindowsCmd:
		script := powerShellProbeCommand(strings.Join(powerShellEntries, ";"))
		// cmd 的命令行在换行处会截断，-Command 包装多行脚本不可靠；改用
		// -EncodedCommand 传送按 UTF-16LE 编码的 Base64，彻底避开换行与
		// 引号转义。
		encoded := base64.StdEncoding.EncodeToString(utf16LE(script))
		command := "powershell -NoProfile -NonInteractive -EncodedCommand " + encoded
		if len(command) > windowsCmdCommandMaxLength {
			return "", fmt.Errorf(
				"生成的 Windows 探测命令有 %d 个字符，超过 cmd 的 %d 字符上限；请减少探测地址或缩短主机名",
				len(command), windowsCmdCommandMaxLength)
		}
		return command, nil
	default:
		return "", fmt.Errorf("未知 shell 类型 %q", shell)
	}
}

// posixProbeCommand 生成两段式探测命令。第一段让每个地址在后台子进程里
// 并行判断通不通，统一 wait 并收集结论；第二段按输入顺序对第一段连通的
// 地址逐个再测 3 次建连，取中位数作为最终耗时；第二段失败时保留第一段
// 的连通结论与耗时。每个地址最终只输出一行带序号的结果。
//
// 第二段的建连计时放在 bash 进程内部，用 time 关键字只包住一次
// /dev/tcp 连接，因此 timeout 与 bash 的启动开销不算在耗时里。没有 bash
// 或 timeout 时退回 nc，此时读取时钟与启动 nc 的子进程开销会算进耗时，
// 这是兜底路径的误差来源。
func posixProbeCommand(invocations, finalizations []string) string {
	lines := make([]string, 0, len(invocations)+len(finalizations)+6)
	lines = append(lines, posixProbeFunctions())
	lines = append(lines, "sshmgr_probe_phase1=\"$(")
	for _, invocation := range invocations {
		lines = append(lines, "  "+invocation+" &")
	}
	lines = append(lines, "  wait", ")\"")
	for _, finalization := range finalizations {
		lines = append(lines, finalization)
	}
	return strings.Join(lines, "\n")
}

// powerShellProbeCommand 生成紧凑的两段式探测脚本，兼容 Windows PowerShell
// 5.1。第一段先用异步连接同时发起所有地址，再轮询记录完成情况；第二段对
// 连通的地址逐个顺序复测 3 次建连并取中位数。输出仍按输入序号逐行写出。
//
// 脚本需要经 -EncodedCommand 放进 cmd 命令行，因此不发送注释与缩进，函数
// 与变量名也尽量短，所有解释只写在这里的 Go 注释里：
//   - e：沿异常链找 SocketException，把错误归类成协议里的分类代号。
//   - m：三个整数取中位数。
//   - c：建连与计时的共用函数。新建 TcpClient 与 Stopwatch，发起
//     ConnectAsync 并把状态装进短属性对象，第一段和第二段都调用它。
//   - f：把已完成的任务状态翻成成功、取消或失败分类，并停止计时。
//   - w：第二段单次复测，等待 ConnectAsync 在逐地址超时内完成，再用 f
//     收尾；超时按 timeout 记。
//
// 地址表放在一个字符串里，用分号分隔每个地址，每项内部用空格分隔地址、
// 端口与超时毫秒。第一段的 ConnectAsync 与 Wait 有首次 JIT 开销，第二段
// 三次复测取中位数已经能抵消。
func powerShellProbeCommand(table string) string {
	return strings.Replace(
		powerShellProbeScriptTemplate, "__SSHMGR_PROBE_ITEMS__", table, 1)
}

// utf16LE 把脚本按 PowerShell -EncodedCommand 要求的 UTF-16LE 小端字节
// 编码。
func utf16LE(script string) []byte {
	units := utf16.Encode([]rune(script))
	blob := make([]byte, len(units)*2)
	for index, unit := range units {
		binary.LittleEndian.PutUint16(blob[index*2:], unit)
	}
	return blob
}

func probeInvocationForShell(shell models.ShellType, index int, item ShellCommandItem) string {
	switch models.NormalizeShellType(string(shell)) {
	case models.ShellPOSIX:
		// 不用 %g：超时超过 1000 秒时它会输出科学计数法，shell 工具无法
		// 解析。
		seconds := strconv.FormatFloat(item.Timeout.Seconds(), 'f', -1, 64)
		return fmt.Sprintf("sshmgr_probe_one %d %s %d %s", index, item.Address, item.Port, seconds)
	default:
		return ""
	}
}

// posixFinalizeInvocation 生成第一段并行探测结束后的顺序复测调用。
func posixFinalizeInvocation(index int, item ShellCommandItem) string {
	seconds := strconv.FormatFloat(item.Timeout.Seconds(), 'f', -1, 64)
	return fmt.Sprintf("sshmgr_probe_finalize %d %s %d %s", index, item.Address, item.Port, seconds)
}

// validateProbeAddress 只接受合法 IP 或主机名，保证任何 shell 都不会看到
// 地址位置里的命令语法。
func validateProbeAddress(address string) error {
	if strings.TrimSpace(address) == "" {
		return fmt.Errorf("探测地址为空")
	}
	if address != strings.TrimSpace(address) {
		return fmt.Errorf("探测地址 %q 前后含空白", address)
	}
	if net.ParseIP(address) != nil {
		return nil
	}
	for _, label := range strings.Split(address, ".") {
		if label == "" || len(label) > 63 {
			return fmt.Errorf("探测地址 %q 不是合法的 IP 或主机名", address)
		}
		// 拒绝以连字符开头或结尾的标签：传给 nc 等命令行工具时，开头的连
		// 字符会被当成选项前缀。
		if strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return fmt.Errorf("探测地址 %q 不是合法的 IP 或主机名", address)
		}
		for _, symbol := range label {
			if symbol == '-' {
				continue
			}
			if symbol >= 'a' && symbol <= 'z' || symbol >= 'A' && symbol <= 'Z' || symbol >= '0' && symbol <= '9' || symbol == '_' {
				continue
			}
			return fmt.Errorf("探测地址 %q 不是合法的 IP 或主机名", address)
		}
	}
	return nil
}

// ParseShellProbeOutput 解析固定探测命令的标准输出：每个序号一行
// `SSHMGR-PROBE <序号> ok|fail <耗时毫秒> <错误分类>`；不认识的行一律忽
// 略；没有对应行的序号记为「服务器未返回结果」。
func ParseShellProbeOutput(output string, count int) []ShellProbeResult {
	results := make([]ShellProbeResult, count)
	for index := range results {
		results[index] = ShellProbeResult{OK: false, Category: models.ProbeErrorNoResult}
	}
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(strings.TrimRight(line, "\r"))
		if len(fields) < 4 || fields[0] != OutputMarker {
			continue
		}
		// 成功行的错误分类为空时行尾会少一个字段。
		categoryCode := ""
		if len(fields) >= 5 {
			categoryCode = fields[4]
		}
		index, err := strconv.Atoi(fields[1])
		if err != nil || index < 0 || index >= count {
			continue
		}
		duration := time.Duration(-1)
		if fields[3] != "?" {
			milliseconds, parseErr := strconv.ParseInt(fields[3], 10, 64)
			if parseErr == nil && milliseconds >= 0 && milliseconds <= math.MaxInt64/int64(time.Millisecond) {
				duration = time.Duration(milliseconds) * time.Millisecond
			}
		}
		category := models.NormalizeProbeErrorCategory(categoryCode)
		if fields[2] == "ok" {
			results[index] = ShellProbeResult{OK: true, Category: models.ProbeErrorNone, Duration: duration}
			continue
		}
		if fields[2] != "fail" {
			continue
		}
		results[index] = ShellProbeResult{OK: false, Category: category, Duration: duration}
	}
	return results
}

func posixProbeFunctions() string {
	return `sshmgr_probe_now_ms() {
  value="$(date +%s%3N 2>/dev/null)"
  case "$value" in
    ''|*[!0-9]*)
      if command -v perl >/dev/null 2>&1; then
        perl -MTime::HiRes=time -e 'printf "%.0f\n", time * 1000' 2>/dev/null
      elif command -v python3 >/dev/null 2>&1; then
        python3 -c 'import time; print(int(time.time() * 1000))' 2>/dev/null
      fi
      ;;
    *) printf '%s\n' "$value" ;;
  esac
}
sshmgr_probe_classify() {
  message="$1"; code="$2"
  case "$code" in 124|137) echo timeout; return;; esac
  case "$message" in
    *"refused"*) echo connection-refused;;
    *"timed out"*|*"timeout"*) echo timeout;;
    *"No route"*|*"unreachable"*) echo no-route;;
    *"Name or service"*|*"not known"*|*"Temporary failure"*) echo dns-failure;;
    *) echo other;;
  esac
}
sshmgr_probe_one() {
  index="$1"; host="$2"; port="$3"; timeout_seconds="$4"
  timeout_whole=$(printf '%d' "$(printf '%s\n' "$timeout_seconds" | awk '{printf "%d", ($1+0.5)}')")
  start="$(sshmgr_probe_now_ms)"
  outcome=fail; category=other; detail=""
  if command -v bash >/dev/null 2>&1 && command -v timeout >/dev/null 2>&1; then
    detail="$(timeout "$timeout_seconds" bash -c 'exec 3<>/dev/tcp/$1/$2' probe "$host" "$port" 2>&1)"
    code="$?"
    if [ "$code" -eq 0 ]; then outcome=ok; category=""; else category="$(sshmgr_probe_classify "$detail" "$code")"; fi
  elif command -v nc >/dev/null 2>&1; then
    detail="$(nc -z -v -w "$timeout_whole" "$host" "$port" 2>&1)"
    code="$?"
    if [ "$code" -eq 0 ]; then outcome=ok; category=""; else category="$(sshmgr_probe_classify "$detail" "$code")"; fi
  else
    category=missing-tool
  fi
  end="$(sshmgr_probe_now_ms)"
  milliseconds="?"
  case "$start$end" in ''|*[!0-9]*) milliseconds='?';; *) milliseconds=$((end-start));; esac
  echo "SSHMGR-PROBE $index $outcome $milliseconds $category"
}
sshmgr_probe_attempt() {
  host="$1"; port="$2"; timeout_seconds="$3"
  if command -v bash >/dev/null 2>&1 && command -v timeout >/dev/null 2>&1; then
    raw="$(timeout "$timeout_seconds" bash -c '
      TIMEFORMAT="%R"
      detail="$( { time : 3<>/dev/tcp/"$1"/"$2"; } 2>&1 )"
      code="$?"
      time_line=""
      while IFS= read -r line; do
        time_line="$line"
      done <<EOF
$detail
EOF
      case "$time_line" in
        [0-9]*.[0-9]*) ;;
        *) time_line="0.000" ;;
      esac
      whole="${time_line%%.*}"
      frac="${time_line#*.}000"
      frac="${frac:0:3}"
      milliseconds=$((10#$whole * 1000 + 10#$frac))
      printf "SSHMGR-TIME %s\n" "$milliseconds"
      if [ "$code" -ne 0 ] && [ -n "$detail" ]; then
        printf "%s\n" "$detail" >&2
      fi
      exit "$code"
    ' probe "$host" "$port" 2>&1)"
    code="$?"
    if [ "$code" -eq 0 ]; then
      milliseconds="${raw##*SSHMGR-TIME }"
      case "$milliseconds" in
        ''|*[!0-9]*) echo "fail other";;
        *) echo "ok $milliseconds";;
      esac
    else
      echo "fail $(sshmgr_probe_classify "$raw" "$code")"
    fi
    return
  fi
  if command -v nc >/dev/null 2>&1; then
    timeout_whole=$(printf '%d' "$(printf '%s\n' "$timeout_seconds" | awk '{printf "%d", ($1+0.5)}')")
    start="$(sshmgr_probe_now_ms)"
    detail="$(nc -z -v -w "$timeout_whole" "$host" "$port" 2>&1)"
    code="$?"
    end="$(sshmgr_probe_now_ms)"
    if [ "$code" -eq 0 ]; then
      milliseconds="?"
      case "$start$end" in ''|*[!0-9]*) ;; *) milliseconds=$((end - start));; esac
      echo "ok $milliseconds"
    else
      echo "fail $(sshmgr_probe_classify "$detail" "$code")"
    fi
    return
  fi
  echo "fail missing-tool"
}
sshmgr_probe_median() {
  a="$1"; b="$2"; c="$3"
  if [ "$a" -gt "$b" ]; then t="$a"; a="$b"; b="$t"; fi
  if [ "$b" -gt "$c" ]; then t="$b"; b="$c"; c="$t"; fi
  if [ "$a" -gt "$b" ]; then t="$a"; a="$b"; b="$t"; fi
  printf '%s\n' "$b"
}
sshmgr_probe_lookup() {
  printf '%s\n' "$sshmgr_probe_phase1" | while IFS= read -r lookup_line; do
    case "$lookup_line" in
      "SSHMGR-PROBE $1 "*) printf '%s\n' "$lookup_line"; break;;
    esac
  done
}
sshmgr_probe_finalize() {
  index="$1"; host="$2"; port="$3"; timeout_seconds="$4"
  line="$(sshmgr_probe_lookup "$index")"
  outcome=fail; milliseconds="?"; category=other
  if [ -n "$line" ]; then
    set -- $line
    outcome="$3"
    milliseconds="${4:-?}"
    category="${5:-}"
    if [ "$outcome" = "ok" ]; then category=""; fi
  fi
  if [ "$outcome" = "ok" ]; then
    samples=0; first=""; second=""; third=""
    attempt=1
    while [ "$attempt" -le 3 ]; do
      measured="$(sshmgr_probe_attempt "$host" "$port" "$timeout_seconds")"
      case "$measured" in
        ok\ *)
          value="${measured#ok }"
          case "$value" in
            ''|*[!0-9]*) ;;
            *)
              samples=$((samples + 1))
              if [ "$samples" -eq 1 ]; then first="$value"; fi
              if [ "$samples" -eq 2 ]; then second="$value"; fi
              if [ "$samples" -eq 3 ]; then third="$value"; fi
              ;;
          esac
          ;;
      esac
      attempt=$((attempt + 1))
    done
    if [ "$samples" -eq 3 ]; then
      milliseconds="$(sshmgr_probe_median "$first" "$second" "$third")"
      outcome=ok
      category=""
    fi
  fi
  echo "SSHMGR-PROBE $index $outcome $milliseconds $category"
}`
}

// powerShellProbeScriptTemplate 是紧凑脚本模板，地址表在
// __SSHMGR_PROBE_ITEMS__ 位置替换。模板里不能写注释与缩进，原因见
// powerShellProbeCommand。
const powerShellProbeScriptTemplate = `function e($x){$c='other';while($x){if($x -is [System.Net.Sockets.SocketException]){$m=@{ConnectionRefused='connection-refused';TimedOut='timeout';HostUnreachable='no-route';NetworkUnreachable='no-route';HostNotFound='dns-failure';TryAgain='dns-failure'};$v=$m[$x.SocketErrorCode.ToString()];if($v){$c=$v};break};$x=$x.InnerException};$c}
function m($a,$b,$c){if($a -gt $b){$t=$a;$a=$b;$b=$t};if($b -gt $c){$t=$b;$b=$c;$c=$t};if($a -gt $b){$t=$a;$a=$b;$b=$t};$b}
function c($h,$p,$t){$o=[pscustomobject]@{H=$h;P=$p;T=$t;I=0;C=(New-Object System.Net.Sockets.TcpClient);W=[System.Diagnostics.Stopwatch]::StartNew();K=$null;O=$false;M=0;E='other';D=$false};try{$o.K=$o.C.ConnectAsync($h,$p)}catch{$o.W.Stop();$o.E=(e $_.Exception);$o.M=[int]$o.W.ElapsedMilliseconds;$o.D=$true};$o}
function f($o){$o.W.Stop();if($o.K.IsFaulted){$o.E=(e $o.K.Exception)}elseif($o.K.IsCanceled){$o.E='other'}else{$o.O=$true;$o.E=''};$o.D=$true}
function w($o){try{if($o.K -ne $null){if($o.K.Wait($o.T)){f $o}else{$o.W.Stop();$o.E='timeout'}}}catch{$o.W.Stop();$o.E=(e $_.Exception)};$o.M=[int]$o.W.ElapsedMilliseconds;$o.C.Close();$o}
$a='__SSHMGR_PROBE_ITEMS__'.Split(';')
$s=@();$n=0
foreach($x in $a){
$f=$x.Split(' ')
$o=c $f[0] ([int]$f[1]) ([int]$f[2])
$o.I=$n
$n++
$s+=$o
}
$q=$true
while($q){
$q=$false
foreach($o in $s){
if($o.D){continue}
if($o.K.IsCompleted){f $o}
elseif($o.W.ElapsedMilliseconds -ge $o.T){$o.W.Stop();$o.E='timeout';$o.D=$true}
if(-not $o.D){$q=$true}
}
if($q){Start-Sleep -Milliseconds 1}
}
foreach($o in $s){$o.W.Stop();$o.M=[int]$o.W.ElapsedMilliseconds;$o.C.Close()}
foreach($o in $s){
if($o.O){
$p=@();$v=$true
for($k=0;$k -lt 3;$k++){
$r=w (c $o.H $o.P $o.T)
if($r.O){$p+=$r.M}else{$v=$false}
}
if($v){$o.M=(m $p[0] $p[1] $p[2])}
}
Write-Output ('SSHMGR-PROBE {0} {1} {2} {3}' -f $o.I,$(if($o.O){'ok'}else{'fail'}),$o.M,$o.E)
}`
