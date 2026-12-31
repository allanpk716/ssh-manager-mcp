package machineinit

import (
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ssh-manager-mcp/internal/localaddr"
	"ssh-manager-mcp/internal/mcpserver"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/vault"
)

// ServeWebUIState 是 serve 独立 Web UI 的探测结果。Known 为 false 表示本
// 机没有可打开的 vault，监听地址无法推导；Running 仍表示默认端口是否有
// 服务响应。
type ServeWebUIState struct {
	Known             bool
	Port              int
	Addresses         []string
	NeedsManualListen bool
	Running           bool
}

const serveWebUIProbeTimeout = 800 * time.Millisecond

// ProbeServeWebUI 探测 serve 的独立 Web UI：vault 已存在时读取
// `serve.ui_port`；vault 尚未存在或打不开时按默认端口探测。两种情况都先对
// 本机回环地址发 HTTPS 请求；回环地址确认运行后，再并行探测本机局域网
// IPv4 地址。
func ProbeServeWebUI() (ServeWebUIState, error) {
	if !roles.VaultExists() {
		return defaultPortServeWebUIState(), nil
	}
	st, err := vault.OpenStore(store.FileKeyProvider{})
	if err != nil {
		// 普通用户在已安装中心机的机器上读不了系统目录，但这不应妨碍
		// 探测默认端口上的管理页面。这里返回未知地址集合，只带运行结果。
		return defaultPortServeWebUIState(), nil
	}
	defer st.Close()
	return probeServeWebUI(st)
}

// defaultPortServeWebUIState 返回默认端口、回环探测结果与能确认打开的局域
// 网地址。
func defaultPortServeWebUIState() ServeWebUIState {
	state := ServeWebUIState{Port: mcpserver.DefaultWebUIPort}
	running, fingerprint := loopbackHTTPSIdentity(state.Port)
	state.Running = running
	state.Addresses = confirmedServeWebUIAddresses(state.Port, fingerprint)
	return state
}

type serveWebUIAddressProbeResult struct {
	index    int
	address  string
	accepted bool
}

// confirmedServeWebUIAddresses 先确认回环地址上是 sshmgr 管理页面，再并行
// 探测本机各局域网 IPv4 地址。只有页面标识与 TLS 证书公钥指纹都一致的地址
// 才进入列表；等待时间不超过一次探测的超时时间。
func confirmedServeWebUIAddresses(port int, loopbackFingerprint string) []string {
	return confirmedServeWebUIAddressesWithProbe(
		port,
		loopbackFingerprint,
		localaddr.LocalNetworkIPv4AddressCandidates(),
		httpsAddressIdentity,
		serveWebUIProbeTimeout,
	)
}

func confirmedServeWebUIAddressesWithProbe(
	port int,
	loopbackFingerprint string,
	candidates []string,
	probe func(address string, port int) (bool, string),
	timeout time.Duration,
) []string {
	if loopbackFingerprint == "" {
		return []string{"127.0.0.1"}
	}
	if len(candidates) == 0 {
		return []string{"127.0.0.1"}
	}
	results := make(chan serveWebUIAddressProbeResult, len(candidates))
	for index, address := range candidates {
		go func(index int, address string) {
			accepted, fingerprint := probe(address, port)
			results <- serveWebUIAddressProbeResult{
				index: index, address: address,
				accepted: accepted && fingerprint == loopbackFingerprint,
			}
		}(index, address)
	}

	foundByIndex := make(map[int]string, len(candidates))
	remaining := len(candidates)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
collect:
	for remaining > 0 {
		select {
		case result := <-results:
			remaining--
			if result.accepted {
				foundByIndex[result.index] = result.address
			}
		case <-timer.C:
			break collect
		}
	}
	addresses := make([]string, 0, len(foundByIndex)+1)
	for index := range candidates {
		if address, ok := foundByIndex[index]; ok {
			addresses = append(addresses, address)
		}
	}
	addresses = append(addresses, "127.0.0.1")
	return addresses
}

// loopbackHTTPSResponds 对 127.0.0.1 上的端口发一次 HTTPS 请求。响应内容必
// 须带有 sshmgr 管理页面的标识，才算在运行；连接失败、超时或其他网页都不
// 算。InsecureSkipVerify 是刻意的：serve 使用自签证书，探测只判断页面是否
// 属于 sshmgr，不校验证书信任链，也不传输任何凭据。
func loopbackHTTPSResponds(port int) bool {
	accepted, _ := loopbackHTTPSIdentity(port)
	return accepted
}

func loopbackHTTPSIdentity(port int) (bool, string) {
	return httpsAddressIdentity("127.0.0.1", port)
}

func httpsAddressIdentity(address string, port int) (bool, string) {
	client := &http.Client{
		Timeout: serveWebUIProbeTimeout,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // 见上方说明
		},
	}
	resp, err := client.Get("https://" + net.JoinHostPort(address, strconv.Itoa(port)) + "/ui/")
	if err != nil {
		return false, ""
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return false, ""
	}
	page := string(body)
	accepted := strings.Contains(page, "sshmgr 管理界面") || strings.Contains(page, "管理员登录")
	if !accepted || resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
		return accepted, ""
	}
	return accepted, mcpserver.SPKIFingerprint(resp.TLS.PeerCertificates[0])
}
