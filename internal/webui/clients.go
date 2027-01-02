package webui

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ssh-manager-mcp/internal/updater"
)

const (
	clientsPath            = "/ui/clients/"
	clientPairingPath      = "/ui/clients/pairing"
	clientJoinPath         = "/ui/clients/join"
	clientJoinRequestsPath = clientJoinPath + "/requests"
)

// JoinAddressView 是「让一台电脑加入」页的加入地址数据。地址与证书公
// 钥指纹由中心机构造方注入，页面层不读取证书文件。
type JoinAddressView struct {
	Host         string
	URL          string
	Fingerprint  string
	OtherHosts   []string
	OtherURLs    []string
	Port         int
	LoopbackOnly bool
	Unavailable  string
}

type ClientServerChoice struct {
	ID      string
	Name    string
	Checked bool
}

type ClientServerEditView struct {
	Client            *ClientDetail
	Servers           []ClientServerChoice
	SharedClientNames []string
	NeedsReverify     bool
	ReverifyPath      string
	Notice            string
}

// LastPullText 返回设备码最近拉取时间的展示文字；从未同步过时明确显示
// 「从未同步」。电脑页与采集轮次进度页共用这一口径。
func LastPullText(lastPullAt time.Time) string {
	if lastPullAt.IsZero() {
		return "从未同步"
	}
	return lastPullAt.Local().Format("2006-01-02 15:04:05")
}

// LastPullText 返回最后同步时间；从未同步过时明确显示「从未同步」。
func (s ClientSummary) LastPullText() string {
	return LastPullText(s.LastPullAt)
}

// SourceText 区分经配对入网与 owner 手动签发的电脑。
func (s ClientSummary) SourceText() string {
	if s.Paired {
		return "经配对接入"
	}
	return "手动签发"
}

// MachineText 返回所在机器；未关联时用统一文案提示。
func (s ClientSummary) MachineText() string {
	if s.MachineName == "" {
		return "机器未关联"
	}
	return "机器 " + s.MachineName
}

// VersionDisplay 把电脑版本与推荐版本合成一行，避免详情页状态区出现两
// 条含义相近的行。
func (d ClientDetail) VersionDisplay() string {
	if d.ClientVersion == "" {
		if d.RecommendedVersion == "" {
			return "未提供"
		}
		return "未提供（可更新）"
	}
	if d.RecommendedVersion == "" {
		return d.ClientVersion
	}
	client, clientErr := updater.ParseVersion(d.ClientVersion)
	recommended, recommendedErr := updater.ParseVersion(d.RecommendedVersion)
	if clientErr != nil || recommendedErr != nil {
		return d.ClientVersion + "（推荐版本 " + d.RecommendedVersion + "）"
	}
	if updater.CompareVersions(client, recommended) < 0 {
		return d.ClientVersion + "（可更新）"
	}
	return d.ClientVersion + "（最新）"
}

// AutoUpdateStatusText returns a readable automatic-update failure. Stale
// failures disappear once the reported client version has reached the
// recommended version.
func (s ClientSummary) AutoUpdateStatusText() string {
	if s.UpdateStatus == "" || !clientUpgradeAvailable(s) {
		return ""
	}
	text := updater.ClientAutoUpdateStatusText(s.UpdateStatus)
	if text == "" {
		return ""
	}
	return "自动升级失败：" + text
}

// RelativeUpdateText 返回电脑上次更新时间的人话写法；从未更新时说明这台
// 电脑还没有回来取过资料。
func (s ClientSummary) RelativeUpdateText() string {
	if s.LastPullAt.IsZero() {
		return "还没更新过"
	}
	duration := time.Since(s.LastPullAt)
	switch {
	case duration < 0:
		return "还没更新过"
	case duration < time.Minute:
		return "刚刚更新"
	case duration < time.Hour:
		return strconv.Itoa(int(duration.Minutes())) + " 分钟前"
	case duration < 24*time.Hour:
		hours := int(duration.Hours())
		if hours == 1 {
			return "1 小时前"
		}
		return strconv.Itoa(hours) + " 小时前"
	default:
		days := int(duration.Hours() / 24)
		if days == 1 {
			return "昨天"
		}
		return strconv.Itoa(days) + " 天前"
	}
}

func (p ClientProfilePreview) AddedServerNames() string { return clientServerNameList(p.AddedServers) }
func (p ClientProfilePreview) LostServerNames() string  { return clientServerNameList(p.LostServers) }
func (p ClientProfilePreview) AddedSecretNames() string {
	return clientResourceNameList(p.AddedSecrets)
}
func (p ClientProfilePreview) LostSecretNames() string { return clientResourceNameList(p.LostSecrets) }
func (p ClientProfilePreview) AddedShareNames() string { return clientResourceNameList(p.AddedShares) }
func (p ClientProfilePreview) LostShareNames() string  { return clientResourceNameList(p.LostShares) }

func clientServerNameList(rows []AccessServerRef) string {
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.Name)
	}
	return strings.Join(names, "、")
}

func clientResourceNameList(rows []ClientResource) string {
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.Name)
	}
	return strings.Join(names, "、")
}

func (h *handler) registerClientRoutes() {
	h.mux.HandleFunc(clientsPath, h.requireSession(h.handleClients))
	h.mux.HandleFunc(clientJoinPath, h.requireSession(h.handleClientJoin))
	h.mux.HandleFunc(clientJoinRequestsPath, h.requireSession(h.handleClientJoinRequests))
}

func (h *handler) handleClients(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != clientsPath {
		identifier, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, clientsPath), "/")
		switch action {
		case "":
			h.handleClientDetail(w, r, identifier)
		case "profile":
			h.handleClientProfile(w, r, identifier)
		case "servers":
			h.handleClientServers(w, r, identifier)
		case "machine":
			h.handleClientMachine(w, r, identifier)
		case "remove":
			h.handleClientRemove(w, r, identifier)
		default:
			h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		}
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "电脑列表只接受 GET 与 HEAD 请求。")
		return
	}
	clients, err := h.cfg.Access.ListClients()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取电脑列表失败", "读取电脑列表失败，请稍后重试。")
		return
	}
	pairings, err := h.cfg.Access.ListPairingRequests()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取配对请求失败", "读取配对请求失败，请稍后重试。")
		return
	}
	clients = activeClients(clients)
	now := h.cfg.now()
	for i := range clients {
		clients[i].Stale = clientStale(clients[i], now)
		clients[i].UpgradeAvailable = clientUpgradeAvailable(clients[i])
	}
	pending := 0
	for _, pairing := range pairings {
		if pairing.State == "pending" {
			pending++
		}
	}
	h.renderPage(w, r, http.StatusOK, "clients.tmpl", pageData{
		Title: "电脑", Clients: clients, ClientPendingPairingCount: pending,
	})
}

func (h *handler) handleClientJoin(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != clientJoinPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "让一台电脑加入页只接受 GET 与 HEAD 请求。")
		return
	}
	data, err := h.pairingPageData()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取待批准请求失败", "读取待批准请求失败，请稍后重试。")
		return
	}
	data.AccessPairings = preparePendingPairings(data.AccessPairings)
	servers, err := h.pairingServerRows()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取服务器失败", "读取服务器列表失败，请稍后重试。")
		return
	}
	data.PairingServers = servers
	data.ClientJoinAddress = h.joinAddressView(r)
	data.Title = "让一台电脑加入"
	h.renderPage(w, r, http.StatusOK, "clients-join.tmpl", data)
}

func (h *handler) handleClientJoinRequests(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != clientJoinRequestsPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if !isFragmentRequest(r) {
		http.Redirect(w, r, clientJoinPath, http.StatusSeeOther)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "待批准请求片段只接受 GET 与 HEAD 请求。")
		return
	}
	data, err := h.pairingPageData()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取待批准请求失败", "读取待批准请求失败，请稍后重试。")
		return
	}
	data.AccessPairings = preparePendingPairings(data.AccessPairings)
	servers, err := h.pairingServerRows()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取服务器失败", "读取服务器列表失败，请稍后重试。")
		return
	}
	data.PairingServers = servers
	data.Title = "待批准请求"
	h.renderPage(w, r, http.StatusOK, "clients-join-requests.tmpl", data)
}

func (h *handler) handleClientDetail(w http.ResponseWriter, r *http.Request, identifier string) {
	if identifier == "" || strings.Contains(identifier, "/") {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "电脑详情只接受 GET 与 HEAD 请求。")
		return
	}
	detail, err := h.cfg.Access.ClientDetail(identifier)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取电脑详情失败", "读取电脑详情失败，请稍后重试。")
		return
	}
	if detail == nil {
		h.renderError(w, r, http.StatusNotFound, "电脑不存在", "这个电脑不存在或已移除。")
		return
	}
	view, err := h.buildClientServerEditView(r, detail)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取电脑详情失败", "读取服务器或电脑列表失败，请稍后重试。")
		return
	}
	if notice := r.URL.Query().Get("notice"); notice == "servers" {
		view.Notice = "已保存。"
	} else if notice == "profile" {
		view.Notice = "已换到「" + detail.ProfileName + "」。那台电脑上的 AI 下次查询时就按新分组工作。"
	}
	h.renderPage(w, r, http.StatusOK, "client-detail.tmpl", pageData{
		Title: detail.Name + " · 电脑", Client: detail, ClientServers: view,
	})
}

func (h *handler) buildClientServerEditView(r *http.Request, detail *ClientDetail) (*ClientServerEditView, error) {
	servers, err := h.cfg.Servers.Servers("")
	if err != nil {
		return nil, err
	}
	current := make(map[string]bool, len(detail.Servers))
	for _, server := range detail.Servers {
		current[server.ID] = true
	}
	view := &ClientServerEditView{Client: detail}
	for _, server := range servers {
		view.Servers = append(view.Servers, ClientServerChoice{
			ID: server.ID, Name: server.Name, Checked: current[server.ID],
		})
	}
	clients, err := h.cfg.Access.ListClients()
	if err != nil {
		return nil, err
	}
	for _, client := range clients {
		if client.Revoked || client.ProfileID != detail.ProfileID || client.ID == detail.ID {
			continue
		}
		view.SharedClientNames = append(view.SharedClientNames, client.Name)
	}
	if h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
		view.NeedsReverify = true
		view.ReverifyPath = reverifyPath("/ui/clients/" + detail.ID)
	}
	return view, nil
}

func (h *handler) handleClientServers(w http.ResponseWriter, r *http.Request, identifier string) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "保存可用服务器只接受 POST 请求。")
		return
	}
	if h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
		http.Redirect(w, r, reverifyPath("/ui/clients/"+identifier), http.StatusSeeOther)
		return
	}
	detail, err := h.cfg.Access.ClientDetail(identifier)
	if err != nil || detail == nil {
		h.renderError(w, r, http.StatusInternalServerError, "保存可用服务器失败", "读取电脑详情失败，请稍后重试。")
		return
	}
	serverRows, err := h.cfg.Servers.Servers("")
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "保存可用服务器失败", "读取服务器列表失败，请稍后重试。")
		return
	}
	valid := make(map[string]bool, len(serverRows))
	for _, server := range serverRows {
		valid[server.ID] = true
	}
	desired := make([]string, 0, len(serverRows))
	for _, value := range r.PostForm["server"] {
		if !valid[value] {
			h.renderError(w, r, http.StatusBadRequest, "保存可用服务器失败", "提交的服务器不存在，请刷新页面后重试。")
			return
		}
		desired = append(desired, value)
	}
	source := AccessWriteSource{RemoteAddress: remoteIP(r)}
	if r.PostFormValue("only_this_client") != "" {
		profiles, err := h.cfg.Access.ListProfiles()
		if err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "保存可用服务器失败", "读取权限分组失败，请稍后重试。")
			return
		}
		names := make(map[string]bool, len(profiles))
		for _, profile := range profiles {
			names[profile.Name] = true
		}
		profileName := uniqueNameWithPrefix("", detail.Name, names)
		profileID, err := h.cfg.Access.AddProfile(profileName, source)
		if err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "保存可用服务器失败", "新建独立权限分组失败，请稍后重试。")
			return
		}
		if _, _, err := h.cfg.Access.SetServerGrants(profileID, nil, desired, source); err != nil {
			_, _ = h.cfg.Access.DeleteProfile(profileID, source)
			h.renderError(w, r, http.StatusInternalServerError, "保存可用服务器失败", "写入服务器授权失败，请稍后重试。")
			return
		}
		if err := h.cfg.Access.ChangeClientProfile(identifier, detail.ProfileID, profileID, source); err != nil {
			_, _ = h.cfg.Access.DeleteProfile(profileID, source)
			h.renderError(w, r, http.StatusInternalServerError, "保存可用服务器失败", "把电脑换到独立分组失败，请稍后重试。")
			return
		}
		http.Redirect(w, r, "/ui/clients/"+identifier+"?notice=servers", http.StatusSeeOther)
		return
	}
	expected := make([]string, 0, len(detail.Servers))
	for _, server := range detail.Servers {
		expected = append(expected, server.ID)
	}
	if _, _, err := h.cfg.Access.SetServerGrants(detail.ProfileID, expected, desired, source); err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "保存可用服务器失败", "保存失败，请刷新页面后再试。")
		return
	}
	http.Redirect(w, r, "/ui/clients/"+identifier+"?notice=servers", http.StatusSeeOther)
}

func (h *handler) handleClientProfile(w http.ResponseWriter, r *http.Request, identifier string) {
	if identifier == "" || strings.Contains(identifier, "/") {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method == http.MethodPost {
		h.handleClientProfileConfirm(w, r, identifier)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "更换权限分组页只接受 GET、HEAD 与 POST 请求。")
		return
	}
	detail, err := h.cfg.Access.ClientDetail(identifier)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取电脑详情失败", "读取电脑详情失败，请稍后重试。")
		return
	}
	if detail == nil {
		h.renderError(w, r, http.StatusNotFound, "电脑不存在", "这个电脑不存在或已移除。")
		return
	}
	profiles, err := h.cfg.Access.ListProfiles()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取权限分组列表失败", "读取权限分组列表失败，请稍后重试。")
		return
	}
	data := pageData{Title: "更换权限分组", AccessProfiles: profiles, Client: detail}
	if desired := r.URL.Query().Get("profile"); desired != "" && desired != detail.ProfileID {
		preview, err := h.cfg.Access.PreviewClientProfileChange(identifier, desired)
		if err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "生成更换预览失败", "生成更换预览失败，请稍后重试。")
			return
		}
		data.ClientProfilePreview = preview
	}
	h.renderPage(w, r, http.StatusOK, "client-profile.tmpl", data)
}

func (h *handler) handleClientProfileConfirm(w http.ResponseWriter, r *http.Request, identifier string) {
	desired := r.PostFormValue("profile")
	expected := r.PostFormValue("expected_profile")
	if desired == "" || expected == "" {
		h.renderError(w, r, http.StatusBadRequest, "更换权限分组失败", "请先选择一个新的权限分组。")
		return
	}
	if h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
		resume := url.Values{"profile": {desired}, "expected_profile": {expected}}
		http.Redirect(w, r, reverifyPath("/ui/clients/"+identifier+"/profile?"+resume.Encode()), http.StatusSeeOther)
		return
	}
	if err := h.cfg.Access.ChangeClientProfile(
		identifier, expected, desired, AccessWriteSource{RemoteAddress: remoteIP(r)},
	); err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "更换权限分组失败", "更换权限分组失败，请重新打开预览后再试。")
		return
	}
	http.Redirect(w, r, "/ui/clients/"+identifier+"?notice=profile", http.StatusSeeOther)
}

func (h *handler) handleClientMachine(w http.ResponseWriter, r *http.Request, identifier string) {
	if identifier == "" || strings.Contains(identifier, "/") {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method == http.MethodPost {
		h.handleClientMachineConfirm(w, r, identifier)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "选择机器页只接受 GET、HEAD 与 POST 请求。")
		return
	}
	detail, err := h.cfg.Access.ClientDetail(identifier)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取电脑详情失败", "读取电脑详情失败，请稍后重试。")
		return
	}
	if detail == nil {
		h.renderError(w, r, http.StatusNotFound, "电脑不存在", "这个电脑不存在或已移除。")
		return
	}
	choices, err := h.cfg.Access.ListClientMachineChoices(identifier)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取机器列表失败", "读取机器列表失败，请稍后重试。")
		return
	}
	h.renderPage(w, r, http.StatusOK, "client-machine.tmpl", pageData{
		Title: "选择机器", Client: detail, ClientMachineChoices: choices,
	})
}

func (h *handler) handleClientMachineConfirm(w http.ResponseWriter, r *http.Request, identifier string) {
	if h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
		http.Redirect(w, r, reverifyPath("/ui/clients/"+identifier+"/machine"), http.StatusSeeOther)
		return
	}
	source := AccessWriteSource{RemoteAddress: remoteIP(r)}
	machineID := r.PostFormValue("machine_id")
	newMachine := strings.TrimSpace(r.PostFormValue("new_machine"))
	switch {
	case machineID != "":
		if err := h.cfg.Access.LinkClientMachine(identifier, machineID, source); err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "关联机器失败", "关联机器失败，请确认这台机器还没有关联其他电脑。")
			return
		}
	case newMachine != "":
		if err := h.cfg.Access.CreateAndLinkClientMachine(identifier, newMachine, r.PostFormValue("new_site"), source); err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "新建并关联机器失败", "新建并关联机器失败，请检查机器名与地点。")
			return
		}
	default:
		h.renderError(w, r, http.StatusBadRequest, "关联机器失败", "请选择一台机器，或填写要新建的机器名。")
		return
	}
	http.Redirect(w, r, "/ui/clients/"+identifier+"?notice=machine", http.StatusSeeOther)
}

func (h *handler) handleClientRemove(w http.ResponseWriter, r *http.Request, identifier string) {
	if identifier == "" || strings.Contains(identifier, "/") {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method == http.MethodPost {
		if r.PostFormValue("confirm") != "1" {
			h.renderError(w, r, http.StatusBadRequest, "移除电脑失败", "请先勾选确认移除。")
			return
		}
		if h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
			http.Redirect(w, r, reverifyPath("/ui/clients/"+identifier+"/remove"), http.StatusSeeOther)
			return
		}
		if err := h.cfg.Access.RemoveClient(identifier, AccessWriteSource{RemoteAddress: remoteIP(r)}); err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "移除电脑失败", "移除电脑失败，请稍后重试。")
			return
		}
		http.Redirect(w, r, clientsPath+"?notice=removed", http.StatusSeeOther)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "移除电脑页只接受 GET、HEAD 与 POST 请求。")
		return
	}
	detail, err := h.cfg.Access.ClientDetail(identifier)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取电脑详情失败", "读取电脑详情失败，请稍后重试。")
		return
	}
	if detail == nil {
		h.renderError(w, r, http.StatusNotFound, "电脑不存在", "这个电脑不存在或已移除。")
		return
	}
	h.renderPage(w, r, http.StatusOK, "client-remove.tmpl", pageData{Title: "移除电脑", Client: detail})
}

// activeClients 只把仍在使用的电脑作为管理对象；已移除实例的历史
// 记录留在审计里，不再混入列表。
func activeClients(rows []ClientSummary) []ClientSummary {
	out := make([]ClientSummary, 0, len(rows))
	for _, row := range rows {
		if !row.Revoked {
			out = append(out, row)
		}
	}
	return out
}

// clientStale 判断电脑是否超过一天没有同步。
func clientStale(client ClientSummary, now time.Time) bool {
	return client.LastPullAt.IsZero() || client.LastPullAt.Before(now.Add(-24*time.Hour))
}

func clientUpgradeAvailable(client ClientSummary) bool {
	if client.RecommendedVersion == "" {
		return false
	}
	if client.ClientVersion == "" {
		return true
	}
	current, currentErr := updater.ParseVersion(client.ClientVersion)
	recommended, recommendedErr := updater.ParseVersion(client.RecommendedVersion)
	return currentErr == nil && recommendedErr == nil && updater.CompareVersions(current, recommended) < 0
}
