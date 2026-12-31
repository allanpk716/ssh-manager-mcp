package cli

import (
	"bufio"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/kardianos/service"

	"ssh-manager-mcp/internal/buildinfo"
	"ssh-manager-mcp/internal/localaddr"
	"ssh-manager-mcp/internal/mcpserver"
	"ssh-manager-mcp/internal/paths"
	"ssh-manager-mcp/internal/updater"
)

// sudoUserVaultDir 返回 sudo 之前那个用户的单机数据目录。没有 SUDO_USER
// 或用户无法解析时返回空字符串，表示没有可搬入的数据。
func sudoUserVaultDir() (string, error) {
	username := os.Getenv("SUDO_USER")
	if runtime.GOOS == "windows" || username == "" {
		return "", nil
	}
	account, err := user.Lookup(username)
	if err != nil {
		return "", fmt.Errorf("解析原用户 %s 的主目录失败：%w", username, err)
	}
	if account.HomeDir == "" {
		return "", fmt.Errorf("原用户 %s 没有主目录，不能确定单机数据位置", username)
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(account.HomeDir, "Library", "Application Support", "ssh-manager", "vault"), nil
	}
	return filepath.Join(account.HomeDir, ".config", "ssh-manager", "vault"), nil
}

// sudoUserAIConfigNeedsReset 检查原用户常用的 AI 工具配置里是否已经写入
// sshmgr。搬入数据后，这些配置仍指向旧的单机数据，需要如实提示。
func sudoUserAIConfigNeedsReset() (bool, error) {
	username := os.Getenv("SUDO_USER")
	if runtime.GOOS == "windows" || username == "" {
		return false, nil
	}
	account, err := user.Lookup(username)
	if err != nil || account.HomeDir == "" {
		return false, nil
	}
	configFiles := []string{
		filepath.Join(account.HomeDir, ".claude.json"),
		filepath.Join(account.HomeDir, ".codex", "config.toml"),
		filepath.Join(account.HomeDir, ".cursor", "mcp.json"),
	}
	for _, path := range configFiles {
		content, readErr := os.ReadFile(path)
		if readErr == nil && strings.Contains(string(content), "sshmgr") {
			return true, nil
		}
	}
	return false, nil
}

// defaultServeSetupLocalAddressCandidates 返回适合给同一网络其他电脑访问
// 的 IPv4 地址。默认路由的地址排在第一；虚拟网卡、容器网卡与回环地址都
// 不进入列表。
func defaultServeSetupLocalAddressCandidates() []string {
	return localaddr.LocalNetworkIPv4AddressCandidates()
}

// defaultServeSetupServiceStatus 只读取系统服务状态，不启动、不停止。
func defaultServeSetupServiceStatus() (serveSetupServiceState, error) {
	serviceObject, err := service.New(&program{}, &service.Config{
		Name:   serveServiceName,
		Option: platformServiceOptions(),
	})
	if err != nil {
		if errors.Is(err, service.ErrNoServiceSystemDetected) {
			return serveSetupServiceState{}, nil
		}
		return serveSetupServiceState{}, err
	}
	status, err := serviceObject.Status()
	if err != nil {
		if errors.Is(err, service.ErrNotInstalled) {
			return serveSetupServiceState{}, nil
		}
		return serveSetupServiceState{}, err
	}
	return serveSetupServiceState{
		Installed: true,
		Running:   status == service.StatusRunning,
	}, nil
}

const serveSetupFirewallRulePrefix = "SSH Manager 中心机"

// defaultServeSetupConfigureWindowsFirewall 先删除同名规则，再添加专用与
// 家庭网络配置的放行规则。公用网络不自动放行，返回给用户一句提示。
func defaultServeSetupConfigureWindowsFirewall(servePort, webUIPort int) (string, error) {
	currentProfile, _ := runWindowsNetsh("advfirewall", "monitor", "show", "currentprofile")
	type firewallRule struct {
		name     string
		protocol string
		port     int
	}
	deleteNames := []string{
		serveSetupFirewallRulePrefix + " TCP",
		serveSetupFirewallRulePrefix + " UDP",
		serveSetupFirewallRulePrefix + " 管理页面 TCP",
	}
	for _, name := range deleteNames {
		_, _ = runWindowsNetsh("advfirewall", "firewall", "delete", "rule", "name="+name)
	}
	rules := make([]firewallRule, 0, 3)
	if servePort > 0 {
		rules = append(rules,
			firewallRule{serveSetupFirewallRulePrefix + " TCP", "TCP", servePort},
			firewallRule{serveSetupFirewallRulePrefix + " UDP", "UDP", servePort},
		)
	}
	if webUIPort > 0 {
		rules = append(rules, firewallRule{serveSetupFirewallRulePrefix + " 管理页面 TCP", "TCP", webUIPort})
	}
	if len(rules) == 0 {
		return "", nil
	}
	for _, rule := range rules {
		_, err := runWindowsNetsh(
			"advfirewall", "firewall", "add", "rule",
			"name="+rule.name, "dir=in", "action=allow",
			"protocol="+rule.protocol, fmt.Sprintf("localport=%d", rule.port),
			"profile=private,domain",
		)
		if err != nil {
			return "", fmt.Errorf("添加规则 %s 失败：%w", rule.name, err)
		}
	}
	if windowsFirewallProfileIsPublic(currentProfile) {
		return "注意：Windows 把现在的网络标成了「公用」，其他电脑会连不上这台中心机。请打开 Windows 的「设置 → 网络和 Internet」，点当前的连接，把网络类型改成「专用」。改完马上生效，不用重新安装。", nil
	}
	return "", nil
}

func runWindowsNetsh(arguments ...string) (string, error) {
	output, err := exec.Command("netsh", arguments...).CombinedOutput()
	return string(output), err
}

func windowsFirewallProfileIsPublic(output string) bool {
	value := strings.ToLower(output)
	return strings.Contains(value, "public") || strings.Contains(output, "公用")
}

// defaultServeSetupLinuxFirewallAdvice 检查 ufw 与 firewalld 的运行状态。
// 这里不自动修改；检测到启用时返回需要管理员自己执行的命令。
func defaultServeSetupLinuxFirewallAdvice(servePort, webUIPort int) ([]string, error) {
	if output, err := exec.Command("ufw", "status").Output(); err == nil &&
		strings.Contains(strings.ToLower(string(output)), "status: active") {
		lines := make([]string, 0, 3)
		if servePort > 0 {
			lines = append(lines,
				fmt.Sprintf("sudo ufw allow %d/tcp", servePort),
				fmt.Sprintf("sudo ufw allow %d/udp", servePort),
			)
		}
		if webUIPort > 0 {
			lines = append(lines, fmt.Sprintf("sudo ufw allow %d/tcp", webUIPort))
		}
		return lines, nil
	}
	if output, err := exec.Command("firewall-cmd", "--state").Output(); err == nil &&
		strings.EqualFold(strings.TrimSpace(string(output)), "running") {
		lines := make([]string, 0, 4)
		if servePort > 0 {
			lines = append(lines,
				fmt.Sprintf("sudo firewall-cmd --permanent --add-port=%d/tcp", servePort),
				fmt.Sprintf("sudo firewall-cmd --permanent --add-port=%d/udp", servePort),
			)
		}
		if webUIPort > 0 {
			lines = append(lines, fmt.Sprintf("sudo firewall-cmd --permanent --add-port=%d/tcp", webUIPort))
		}
		if len(lines) > 0 {
			lines = append(lines, "sudo firewall-cmd --reload")
		}
		return lines, nil
	}
	return nil, nil
}

// defaultServeSetupServiceLogLines 读取系统服务日志的最后五行。Linux 使用
// journalctl 读取已登记服务的日志；其他系统读取服务日志文件。
func defaultServeSetupServiceLogLines() ([]string, error) {
	if runtime.GOOS == "linux" {
		output, err := exec.Command(
			"journalctl", "-u", buildinfo.ServeServiceName, "-n", "5", "--no-pager",
		).Output()
		if err != nil {
			return nil, fmt.Errorf("读取系统服务日志失败：%w", err)
		}
		return lastNonEmptyLines(string(output), 5), nil
	}
	path, err := paths.ServeLogPath()
	if err != nil {
		return nil, fmt.Errorf("读取系统服务日志位置失败：%w", err)
	}
	return lastLinesInFile(path, 5)
}

const serveSetupLogTailLimit = 64 * 1024

func lastLinesInFile(path string, count int) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("读取系统服务日志失败：%w", err)
	}
	defer file.Close()
	information, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("读取系统服务日志信息失败：%w", err)
	}
	tailSize := serveSetupLogTailLimit
	if information.Size() < int64(tailSize) {
		tailSize = int(information.Size())
	}
	if _, err := file.Seek(-int64(tailSize), io.SeekEnd); err != nil {
		return nil, fmt.Errorf("读取系统服务日志失败：%w", err)
	}
	reader := bufio.NewReader(io.LimitReader(file, int64(tailSize)))
	content, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("读取系统服务日志失败：%w", err)
	}
	text := string(content)
	if tailSize == serveSetupLogTailLimit && len(text) > 0 {
		if index := strings.IndexByte(text, '\n'); index >= 0 {
			text = text[index+1:]
		}
	}
	return lastNonEmptyLines(text, count), nil
}

func lastNonEmptyLines(text string, count int) []string {
	all := strings.Split(strings.TrimRight(text, "\r\n"), "\n")
	lines := make([]string, 0, count)
	for _, line := range all {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimRight(line, "\r"))
		}
	}
	if len(lines) > count {
		lines = lines[len(lines)-count:]
	}
	return lines
}

// defaultServeSetupCertificateFingerprint 优先读取已注册服务声明的自定义证
// 书；没有自定义证书时读取默认证书。
func defaultServeSetupCertificateFingerprint() (string, error) {
	if probe := serveServiceProbe(buildinfo.ServeServiceName); probe.State == updater.ProbeInstalled {
		certPath, keyPath, err := registeredServeTLSFiles(buildinfo.ServeServiceName)
		if err != nil {
			return "", fmt.Errorf("读取系统服务登记的证书路径失败：%w", err)
		}
		if certPath != "" {
			return mcpserver.ServeCertificateFingerprint(certPath, keyPath)
		}
	}
	_, _, fingerprint, err := mcpserver.ReadServeCertFingerprint()
	return fingerprint, err
}

// defaultServeSetupProbeWebUI 请求指定地址的管理页面，并核对 TLS 证书公钥
// 指纹。探测不发送任何凭据。
func defaultServeSetupProbeWebUI(address string, port int, fingerprint string) bool {
	client := &http.Client{
		Timeout: 800 * time.Millisecond,
		Transport: &http.Transport{
			TLSClientConfig: tlsConfigForSetupProbe(),
		},
	}
	target := "https://" + net.JoinHostPort(address, strconv.Itoa(port)) + "/ui/"
	response, err := client.Get(target)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 399 {
		return response.StatusCode == http.StatusUnauthorized
	}
	if fingerprint == "" || len(response.TLS.PeerCertificates) == 0 {
		return true
	}
	return mcpserver.SPKIFingerprint(response.TLS.PeerCertificates[0]) == fingerprint
}

func tlsConfigForSetupProbe() *tls.Config {
	return &tls.Config{InsecureSkipVerify: true}
}
