package machineinit

import (
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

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

// ProbeServeWebUI 探测 serve 的独立 Web UI：vault 已存在时读取
// `serve.ui_port` 并按现有监听规划推导地址列表；vault 尚未存在时按默认端口
// 探测。两种情况都对本机回环地址发 HTTPS 请求（跳过证书校验，只判断是否
// 在运行）。
func ProbeServeWebUI() (ServeWebUIState, error) {
	if !roles.VaultExists() {
		state := ServeWebUIState{Port: mcpserver.DefaultWebUIPort}
		state.Running = loopbackHTTPSResponds(state.Port)
		return state, nil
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

// defaultPortServeWebUIState 返回只知道默认端口与回环探测结果的简化状态。
func defaultPortServeWebUIState() ServeWebUIState {
	state := ServeWebUIState{Port: mcpserver.DefaultWebUIPort}
	state.Running = loopbackHTTPSResponds(state.Port)
	return state
}

// loopbackHTTPSResponds 对 127.0.0.1 上的端口发一次 HTTPS 请求。响应内容必
// 须带有 sshmgr 管理页面的标识，才算在运行；连接失败、超时或其他网页都不
// 算。InsecureSkipVerify 是刻意的：serve 使用自签证书，探测只判断页面是否
// 属于 sshmgr，不校验证书信任链，也不传输任何凭据。
func loopbackHTTPSResponds(port int) bool {
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // 见上方说明
		},
	}
	address := fmt.Sprintf("127.0.0.1:%d", port)
	resp, err := client.Get("https://" + address + "/ui/")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return false
	}
	page := string(body)
	return strings.Contains(page, "sshmgr 管理界面") || strings.Contains(page, "管理员登录")
}
