package webui

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

var errPairingNeedsEmptyConfirm = errors.New("没有勾选服务器")

// AccessPairingSummary 是配对页的一行展示数据。短认证码只有存在时才非空；
// ForeignTarget 是服务端按电脑声明的目标地址重新计算出的异常标记。
type AccessPairingSummary struct {
	ID                 string
	Name               string
	TargetURL          string
	ShortCode          string
	SourceAddress      string
	ProfileHint        string
	ProfileName        string
	SuggestedProfileID string
	ReplaceInactive    bool
	State              string
	ForeignTarget      bool
	RemainingSeconds   int64
	HasShortCode       bool
	// DuplicateName 标记同一台电脑有多条未处理的申请；页面提醒按 6 位
	// 数字辨认该批准哪一条。
	DuplicateName bool
	ClientID      string
	ServerNames   []string
}

// AccessPairingForm 保存批准表单提交过的内容。批准失败重新渲染时用它保
// 留 owner 已经选择或输入的值，避免表单被清空。
type AccessPairingForm struct {
	PairingID    string
	Servers      []string
	UseProfile   bool
	ProfileID    string
	Compared     bool
	ConfirmEmpty bool
}

// ProfileSelected 判断一个 profile 选项是否应被选中。表单失败回填时优先保
// 留 owner 刚选择的那一项。
func (s AccessPairingSummary) ProfileSelected(profileID string, form AccessPairingForm) bool {
	if form.PairingID == s.ID && form.UseProfile && form.ProfileID != "" {
		return form.ProfileID == profileID
	}
	return s.SuggestedProfileID == profileID
}

// KeepCompared 只回填对应配对请求的比对勾选。
func (s AccessPairingSummary) KeepCompared(form AccessPairingForm) bool {
	return form.PairingID == s.ID && form.Compared
}

func (s AccessPairingSummary) ServerSelected(serverID string, form AccessPairingForm) bool {
	if form.PairingID != s.ID || form.UseProfile {
		return false
	}
	for _, value := range form.Servers {
		if value == serverID {
			return true
		}
	}
	return false
}

// ServerChecked 在表单回填值之外处理初始默认：只有一台服务器时默认勾
// 上它，多台时都不勾。
func (s AccessPairingSummary) ServerChecked(serverID string, form AccessPairingForm, serverCount int) bool {
	if s.ServerSelected(serverID, form) {
		return true
	}
	return serverCount == 1 && form.PairingID != s.ID
}

func (s AccessPairingSummary) UseProfileChecked(form AccessPairingForm) bool {
	return form.PairingID == s.ID && form.UseProfile
}

func (s AccessPairingSummary) HasSuggestedProfile() bool {
	return s.SuggestedProfileID != ""
}

// preparePendingPairings 只保留待批准请求。同一台电脑申请多次时最新的
// 一条排在最前（等待时限越长代表申请越新），并标记重复申请。
func preparePendingPairings(pairings []AccessPairingSummary) []AccessPairingSummary {
	pending := make([]AccessPairingSummary, 0, len(pairings))
	counts := make(map[string]int)
	for _, pairing := range pairings {
		if pairing.State == "pending" {
			pending = append(pending, pairing)
			counts[pairing.Name]++
		}
	}
	sort.SliceStable(pending, func(i, j int) bool {
		return pending[i].Name == pending[j].Name &&
			pending[i].RemainingSeconds > pending[j].RemainingSeconds
	})
	for index := range pending {
		pending[index].DuplicateName = counts[pending[index].Name] > 1
	}
	return pending
}

func (s AccessPairingSummary) ShortCodeParts() (string, string) {
	if len(s.ShortCode) < 6 {
		return s.ShortCode, ""
	}
	return s.ShortCode[:3], s.ShortCode[3:6]
}

func (s AccessPairingSummary) ShortCodeText() string {
	first, second := s.ShortCodeParts()
	if second == "" {
		return first
	}
	return first + " " + second
}

func (s AccessPairingSummary) RemainingTimeText() string {
	if s.RemainingSeconds <= 0 {
		return "已超时"
	}
	minutes := (s.RemainingSeconds + 59) / 60
	if minutes == 1 {
		return "还剩 1 分钟"
	}
	return "还剩 " + strconv.Itoa(int(minutes)) + " 分钟"
}

// PendingDeadlineText 是待批准请求的处理时限，避免把状态和剩余时间拼成
// 一条难读的表格行。
func (s AccessPairingSummary) PendingDeadlineText() string {
	if s.RemainingSeconds <= 0 {
		return "这条请求已超时。"
	}
	minutes := (s.RemainingSeconds + 59) / 60
	if minutes == 1 {
		return "请在 1 分钟内处理。"
	}
	return "请在 " + strconv.Itoa(int(minutes)) + " 分钟内处理。"
}

// ServerNameText 返回已加入电脑可用的服务器名字；没有服务器时由模板显示
// 固定提示。
func (s AccessPairingSummary) ServerNameText() string {
	return strings.Join(s.ServerNames, "、")
}

// ViewClientPath 返回已加入电脑的详情地址；找不到对应电脑时退回列表。
func (s AccessPairingSummary) ViewClientPath() string {
	if s.ClientID == "" {
		return clientsPath
	}
	return "/ui/clients/" + url.PathEscape(s.ClientID)
}

func (s AccessPairingSummary) DetailPath() string {
	return pairingDetailPath(s.ID)
}

// registerPairingRoutes 只在中心机注册配对路由：配对请求由电脑经主监听
// 写入队列表，owner 在中心机 Web UI 裁决。
func (h *handler) registerPairingRoutes() {
	h.mux.HandleFunc(clientPairingPath, h.requireSession(h.handleAccessPairing))
	h.mux.HandleFunc(clientPairingListPath, h.requireSession(h.handleAccessPairingList))
	h.mux.HandleFunc(clientPairingPrefix, h.requireSession(h.handleAccessPairingAction))
	h.mux.HandleFunc(legacyAccessPairingPath, h.requireSession(h.redirectLegacyPairing))
	h.mux.HandleFunc(legacyAccessPairingListPath, h.requireSession(h.redirectLegacyPairing))
	h.mux.HandleFunc(legacyAccessPairingPrefix, h.requireSession(h.redirectLegacyPairing))
}

// redirectLegacyPairing 把旧访问区域的配对地址搬到电脑区，查询参数保持
// 不变。旧地址只保留兼容读取，写表单一律指向新地址。
func (h *handler) redirectLegacyPairing(w http.ResponseWriter, r *http.Request) {
	target := clientPairingPath + strings.TrimPrefix(r.URL.Path, legacyAccessPairingPath)
	if target == clientPairingPath+"/" {
		target = clientPairingPath
	}
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func applyPairingDoneNotice(data *pageData, r *http.Request) {
	done := r.URL.Query().Get("done")
	if done != "approve" && done != "reject" {
		return
	}
	data.AccessPairingSuccess = true
	if done == "approve" {
		data.AccessPairingNotice = "已批准。等那台电脑完成后，这里会自动变成已加入。"
		return
	}
	data.AccessPairingNotice = "已拒绝。"
}

func (h *handler) handleAccessPairing(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != clientPairingPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "配对页只接受 GET 与 HEAD 请求。")
		return
	}
	data, err := h.pairingPageData()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取配对请求失败", "读取配对请求失败，请稍后重试。")
		return
	}
	applyPairingDoneNotice(&data, r)
	h.renderPage(w, r, http.StatusOK, "pairing.tmpl", data)
}

func (h *handler) handleAccessPairingList(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != clientPairingListPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "配对列表只接受 GET 与 HEAD 请求。")
		return
	}
	data, err := h.pairingPageData()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取配对请求失败", "读取配对请求失败，请稍后重试。")
		return
	}
	applyPairingDoneNotice(&data, r)
	h.renderPage(w, r, http.StatusOK, "pairing-list.tmpl", data)
}

func (h *handler) handleAccessPairingAction(w http.ResponseWriter, r *http.Request) {
	id, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, clientPairingPrefix), "/")
	if id == "" || strings.Contains(action, "/") {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}

	if action == "" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "配对批准页只接受 GET 与 HEAD 请求。")
			return
		}
		data, err := h.pairingDetailData(id)
		if err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "读取配对请求失败", "读取配对请求失败，请稍后重试。")
			return
		}
		if isFragmentRequest(r) {
			h.renderPage(w, r, http.StatusOK, "pairing-detail-fragment.tmpl", data)
			return
		}
		status := http.StatusOK
		if data.AccessPairing == nil {
			status = http.StatusConflict
		}
		h.renderPage(w, r, status, "pairing-detail.tmpl", data)
		return
	}
	if action != "approve" && action != "reject" {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "配对裁决只接受 POST 请求。")
		return
	}

	var actionErr error
	if action == "approve" {
		row, listErr := h.accessPairingByID(id)
		if listErr != nil {
			h.renderError(w, r, http.StatusInternalServerError, "读取配对请求失败", "读取配对请求失败，请稍后重试。")
			return
		}
		if row != nil && !row.HasShortCode {
			actionErr = errors.New("行缺少短认证码，无法人工比对，只能拒绝")
		} else {
			profile := ""
			useProfile := r.PostFormValue("use_profile") != ""
			if useProfile {
				profile = strings.TrimSpace(r.PostFormValue("profile"))
				if profile == "" {
					actionErr = errors.New("请选择一个权限分组（Profile），或取消勾选后直接选择服务器。")
				}
			}
			compared := r.PostFormValue("compared") != ""
			servers := trimmedValues(r.PostForm["server"])
			if actionErr == nil && !useProfile {
				serverRows, serverErr := h.pairingServerRows()
				if serverErr != nil {
					actionErr = serverErr
				} else {
					valid := make(map[string]bool, len(serverRows))
					for _, server := range serverRows {
						valid[server.ID] = true
					}
					for _, server := range servers {
						if !valid[server] {
							actionErr = errors.New("提交的服务器不存在，请刷新页面后重试。")
							break
						}
					}
					if actionErr == nil && len(servers) == 0 && len(serverRows) > 0 &&
						r.PostFormValue("confirm_empty") != "1" {
						actionErr = errPairingNeedsEmptyConfirm
					}
				}
			}
			if actionErr == nil {
				// Web UI 永远不带命令行显式放行；异常地址由访问层重新判定并写失败审计。
				actionErr = h.cfg.Access.ApprovePairingWithServers(
					id, servers, profile, compared, false, AccessWriteSource{RemoteAddress: remoteIP(r)},
				)
			}
		}
	} else {
		actionErr = h.cfg.Access.RejectPairing(id, AccessWriteSource{RemoteAddress: remoteIP(r)})
	}
	if actionErr != nil {
		data, detailErr := h.pairingPageData()
		if detailErr != nil {
			h.renderError(w, r, http.StatusInternalServerError, "读取配对请求失败", "配对裁决失败后读取配对请求失败，请稍后重试。")
			return
		}
		if action == "approve" {
			data.AccessPairingForm = AccessPairingForm{
				PairingID: id, Servers: trimmedValues(r.PostForm["server"]),
				UseProfile: r.PostFormValue("use_profile") != "",
				ProfileID:  strings.TrimSpace(r.PostFormValue("profile")),
				Compared:   r.PostFormValue("compared") != "",
			}
		}
		if errors.Is(actionErr, errPairingNeedsEmptyConfirm) {
			data.AccessPairingForm.ConfirmEmpty = true
			data.AccessPairingNotice = "没有勾选服务器，批准后它暂时用不了任何服务器。请再点一次「批准」确认。"
			h.renderPage(w, r, http.StatusBadRequest, "pairing.tmpl", data)
			return
		}
		data.Title = "配对"
		data.AccessPairingNotice = actionErr.Error()
		h.renderPage(w, r, http.StatusConflict, "pairing.tmpl", data)
		return
	}
	done := "reject"
	if action == "approve" {
		done = "approve"
	}
	if action == "approve" {
		http.Redirect(w, r, pairingDetailPath(id)+"?done=approve", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, clientPairingPath+"?done="+done, http.StatusSeeOther)
}

// accessPairingByID 在配对列表里按标识符查找一行。
func (h *handler) accessPairingByID(id string) (*AccessPairingSummary, error) {
	pairings, err := h.cfg.Access.ListPairingRequests()
	if err != nil {
		return nil, err
	}
	for i := range pairings {
		if pairings[i].ID == id {
			return &pairings[i], nil
		}
	}
	return nil, nil
}

func pairingDetailPath(id string) string {
	return clientPairingPath + "/" + url.PathEscape(id)
}

// pairingPageData 读取配对请求与 profile，并把 profile 提示换算成表单可选
// profile 的标识符，能对应时用于预选。
func (h *handler) pairingPageData() (pageData, error) {
	pairings, err := h.cfg.Access.ListPairingRequests()
	if err != nil {
		return pageData{}, err
	}
	profiles, err := h.cfg.Access.ListProfiles()
	if err != nil {
		return pageData{}, err
	}
	for i := range pairings {
		pairings[i].SuggestedProfileID = suggestedPairingProfile(pairings[i], profiles)
	}
	if err := h.fillPairingClientInfo(pairings); err != nil {
		return pageData{}, err
	}
	servers, err := h.pairingServerRows()
	if err != nil {
		return pageData{}, err
	}
	return pageData{
		Title: "批准电脑", AccessPairings: pairings, AccessProfiles: profiles,
		PairingServers: servers,
	}, nil
}

func suggestedPairingProfile(pairing AccessPairingSummary, profiles []AccessProfileSummary) string {
	hint := strings.TrimSpace(pairing.ProfileHint)
	for _, profile := range profiles {
		if hint == profile.ID || hint == profile.Name {
			return profile.ID
		}
	}
	if len(profiles) == 1 {
		return profiles[0].ID
	}
	return ""
}

func (h *handler) pairingServerRows() ([]ServerRow, error) {
	if h.cfg.Servers == nil {
		return nil, nil
	}
	return h.cfg.Servers.Servers("")
}

func (h *handler) joinAddressView(r *http.Request) *JoinAddressView {
	view := &JoinAddressView{Port: h.cfg.ServePort}
	if view.Port <= 0 {
		view.Port = 7878
	}
	addresses := h.cfg.ServeAddresses
	if len(addresses) == 0 {
		addresses = []string{"127.0.0.1"}
	}
	requestHost, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		requestHost = r.Host
	}
	selected := addresses[0]
	for _, address := range addresses {
		if strings.EqualFold(address, requestHost) {
			selected = address
			break
		}
	}
	view.Host = selected
	view.LoopbackOnly = h.cfg.ServeLoopbackOnly
	view.Fingerprint = strings.TrimPrefix(h.cfg.CertificateFingerprint, "sha256:")
	if view.Fingerprint == "" {
		view.Unavailable = "现在拿不到证书公钥指纹，暂时不能生成加入地址。请刷新页面；仍然不行就重启中心机。"
		return view
	}
	view.URL = joinAddressURL(selected, view.Port, view.Fingerprint)
	for _, address := range addresses {
		if strings.EqualFold(address, selected) {
			continue
		}
		view.OtherHosts = append(view.OtherHosts, address)
		view.OtherURLs = append(view.OtherURLs, joinAddressURL(address, view.Port, view.Fingerprint))
	}
	return view
}

func joinAddressURL(host string, port int, fingerprint string) string {
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "https://" + host + ":" + strconv.Itoa(port) + "#sha256:" + fingerprint
}

// pairingDetailData 读取一个配对请求的批准页数据。请求已过期或已处理时可
// 能不再出现在列表里，此时保留空指针，由模板展示返回列表的指引。
func (h *handler) pairingDetailData(id string) (pageData, error) {
	pairings, err := h.cfg.Access.ListPairingRequests()
	if err != nil {
		return pageData{}, err
	}
	profiles, err := h.cfg.Access.ListProfiles()
	if err != nil {
		return pageData{}, err
	}
	servers, err := h.pairingServerRows()
	if err != nil {
		return pageData{}, err
	}
	data := pageData{Title: "批准电脑", AccessProfiles: profiles, PairingServers: servers}
	data.PairingDetail = true
	if err := h.fillPairingClientInfo(pairings); err != nil {
		return pageData{}, err
	}
	for i := range pairings {
		if pairings[i].ID != id {
			continue
		}
		pairings[i].SuggestedProfileID = suggestedPairingProfile(pairings[i], profiles)
		data.AccessPairing = &pairings[i]
		data.AccessPairings = []AccessPairingSummary{pairings[i]}
		return data, nil
	}
	return data, nil
}

// fillPairingClientInfo 补齐已完成配对卡片需要的电脑详情。按名字查找是
// 展示层兜底；查不到时模板会把「查看这台电脑」退回电脑列表。
func (h *handler) fillPairingClientInfo(pairings []AccessPairingSummary) error {
	hasDelivered := false
	for _, pairing := range pairings {
		if pairing.State == "delivered" {
			hasDelivered = true
			break
		}
	}
	if !hasDelivered || h.cfg.Access == nil {
		return nil
	}
	clients, err := h.cfg.Access.ListClients()
	if err != nil {
		return err
	}
	clientByName := make(map[string]ClientSummary, len(clients))
	for _, client := range clients {
		if !client.Revoked {
			clientByName[client.Name] = client
		}
	}
	for i := range pairings {
		if pairings[i].State != "delivered" {
			continue
		}
		client, ok := clientByName[pairings[i].Name]
		if !ok {
			continue
		}
		pairings[i].ClientID = client.ID
		detail, err := h.cfg.Access.ClientDetail(client.ID)
		if err != nil {
			return err
		}
		if detail == nil {
			continue
		}
		names := make([]string, 0, len(detail.Servers))
		for _, server := range detail.Servers {
			names = append(names, server.Name)
		}
		pairings[i].ServerNames = names
	}
	return nil
}
