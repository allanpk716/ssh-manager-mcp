package webui

import (
	"net"
	"net/http"
	"strconv"
	"time"
)

const (
	opsUpgradeServerPath        = "/ui/ops/upgrade-server"
	opsUpgradeServerConfirmPath = "/ui/ops/upgrade-server/confirm"
	opsUpgradeServerProbePath   = "/ui/ops/upgrade-server/probe"
	opsUpgradeServerFinishPath  = "/ui/ops/upgrade-server/finish"
	// opsUpgradeShutdownDelay 给浏览器留出接收完整成功页的时间；页面先带
	// Content-Length 写出并刷新，随后才触发优雅关闭。
	opsUpgradeShutdownDelay = 500 * time.Millisecond
)

// MachineInitializer 是单机页面探测中心机服务的注入接口。真实适配器调用
// 初始化模块的探测入口；页面不再写角色文件，也不再创建数据。
type MachineInitializer interface {
	ProbeServeWebUI() (ServeWebUIProbe, error)
}

func (h *handler) handleOpsUpgradeServer(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != opsUpgradeServerPath || h.cfg.Role != RoleStandalone || h.cfg.MachineInit == nil {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "共用服务器页只接受 GET 请求。")
		return
	}
	notice, command := initializationSetupCommand(
		h.cfg.InitializationOperatingSystem,
		h.cfg.InitializationExecutablePath,
	)
	h.renderPage(w, r, http.StatusOK, "ops-upgrade-server.tmpl", pageData{
		Title:                        "让多台电脑共用这份服务器",
		InitializationInstallNotice:  notice,
		InitializationInstallCommand: command,
	})
}

// handleOpsUpgradeServerConfirm 保留旧网址。安装动作已移到命令行，这里只跳
// 转到新单页，不再接收表单，也不会写任何数据。
func (h *handler) handleOpsUpgradeServerConfirm(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != opsUpgradeServerConfirmPath || h.cfg.Role != RoleStandalone || h.cfg.MachineInit == nil {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	http.Redirect(w, r, opsUpgradeServerPath, http.StatusSeeOther)
}

func (h *handler) handleOpsUpgradeServerProbe(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != opsUpgradeServerProbePath || h.cfg.Role != RoleStandalone || h.cfg.MachineInit == nil {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "安装检查只接受 GET 请求。")
		return
	}
	probe, err := h.cfg.MachineInit.ProbeServeWebUI()
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if !probe.Running {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", opsUpgradeServerFinishPath)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, opsUpgradeServerFinishPath, http.StatusSeeOther)
}

func (h *handler) handleOpsUpgradeServerFinish(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != opsUpgradeServerFinishPath || h.cfg.Role != RoleStandalone || h.cfg.MachineInit == nil {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "完成页只接受 GET 请求。")
		return
	}
	probe, err := h.cfg.MachineInit.ProbeServeWebUI()
	if err != nil {
		h.renderError(w, r, http.StatusServiceUnavailable, "安装检查失败", "检查中心机是否已启动失败，请稍后重试。")
		return
	}
	if !probe.Running {
		http.Redirect(w, r, opsUpgradeServerPath, http.StatusSeeOther)
		return
	}
	data := pageData{Title: "已经可以多台电脑共用"}
	addresses := orderedServeAddresses(probe.Addresses)
	if len(addresses) == 0 {
		addresses = []string{"127.0.0.1"}
	}
	for _, address := range addresses {
		data.InitializationServeAddresses = append(data.InitializationServeAddresses, InitializationServeAddressView{
			URL:       "https://" + net.JoinHostPort(address, strconv.Itoa(probe.Port)) + "/ui/",
			LocalOnly: probe.AddressesKnown && net.ParseIP(address).IsLoopback(),
		})
	}
	data.InitializationNeedsManualListen = probe.NeedsManualListen
	if !h.writeCompleteUpgradeServerSuccessPage(w, r, data) {
		return
	}
	if r.Method != http.MethodGet || h.cfg.RequestShutdown == nil {
		return
	}
	h.opsUpgradeShutdownOnce.Do(func() {
		go func() {
			h.sleepForOpsUpgrade(opsUpgradeShutdownDelay)
			h.cfg.RequestShutdown(ShutdownReasonStandaloneUpgrade)
		}()
	})
}

func (h *handler) sleepForOpsUpgrade(duration time.Duration) {
	if h.cfg.Sleep != nil {
		h.cfg.Sleep(duration)
		return
	}
	time.Sleep(duration)
}

func (h *handler) writeCompleteUpgradeServerSuccessPage(w http.ResponseWriter, r *http.Request, data pageData) bool {
	data.Title = "已经可以多台电脑共用"
	data.Assets = h.assets
	data.Caps = h.caps
	data.VersionHint = h.cfg.versionHint()
	if session := h.currentSession(r); session != nil {
		data.CSRFToken = session.csrf
		data.Authenticated = true
	}
	return h.writeCompletePage(w, r, "ops-upgrade-server.tmpl", data, "共用服务器页面渲染失败")
}
