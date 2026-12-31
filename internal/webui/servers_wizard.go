package webui

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type serverWizardMachineAddress struct {
	Address    string
	DeviceName string
}

type serverWizardSiteNode struct {
	ID       string
	Name     string
	Path     string
	Depth    int
	Selected bool
}

type serverWizardProfile struct {
	AccessProfileSummary
	ClientIDs []string
	Checked   bool
}

type serverClientRow struct {
	ProfileID   string
	ProfileName string
	ClientNames []string
	ClientIDs   []string
	Shared      bool
}

type serverWizardView struct {
	Notice           string
	Form             *ServerAddForm
	Networks         []TopologyNetwork
	MachineAddresses []serverWizardMachineAddress
	SiteNodes        []serverWizardSiteNode
	Profiles         []serverWizardProfile
	Detail           *ServerDetailView
	ConnectionTest   *ServerConnectionTestStatus
	TestNotice       string
	TestPollPath     string
	NextPath         string
	ServerID         string
	TaskID           string
	SameMachine      bool
	SiteAction       string
	SiteID           string
	NewSiteParent    string
	NewSiteName      string
	NewSiteNote      string
	ReturnTo         string
	NeedsReverify    bool
	ReverifyPath     string
	// SimpleForm 表示使用一页表单；单机总是用，中心机只在没有任何地点
	// 与网络时用。从网络拓扑进入时仍走完整流程。
	SimpleForm bool
	// HasNetworks 表示登记过物理或虚拟局域网；单机表单据此决定是否显示
	// 网络下拉与「再添加一个地址」。
	HasNetworks bool
	// AssistantRows 是测试成功后「允许哪些 AI 助手使用这台服务器」的行，
	// 只含有 AI 助手在用的权限分组（Profile）。
	AssistantRows []serverAssistantRow
	// ClientRows 是中心机简化流程测试成功后「哪些电脑可以用它」的行。
	ClientRows []serverClientRow
	// AddResult 携带没有 AI 助手时直接显示的完成页数据。
	AddResult *ServerAddResultView
	// FailureHeadline 与 FailureAdvice 是失败页的大白话标题与建议。
	FailureHeadline string
	FailureAdvice   string
	// EditServerID 非空表示失败后「返回修改」的编辑模式：表单提交更新
	// 已保存的服务器条目，而不是再新增一条。
	EditServerID      string
	EditRevision      int64
	EditHasCredential bool
	// EditAddressReadOnly 为真表示当前地址登记在网络成员上，不在新增表
	// 单里修改；页面显示实际地址并链接到详情页的地址编辑入口。
	EditAddressReadOnly bool
	// FixPath 是失败页「返回修改」按钮的地址；TestPath 是编辑模式取消
	// 链接回到测试页的地址。
	FixPath  string
	TestPath string
}

// ConnectionTestResult 返回共享结果片段使用的页面数据。新增向导的进行中
// 轮询由外层页面区域负责，这里不设置片段自己的轮询地址，避免同一页出现
// 两套请求。
func (v *serverWizardView) ConnectionTestResult() *ServerConnectionTestResultView {
	if v.ConnectionTest == nil {
		return nil
	}
	if v.ConnectionTest.Result != nil {
		return v.ConnectionTest.Result
	}
	result := &ServerConnectionTestResultView{State: v.ConnectionTest.State}
	if v.ConnectionTest.State == ServerConnectionTestSucceeded {
		result.Succeeded = true
		return result
	}
	result.FailureLabel = firstNonEmpty(v.ConnectionTest.Message, "其他连接失败")
	return result
}

func (h *handler) handleServerWizardStartGet(w http.ResponseWriter, r *http.Request) {
	if sess := h.currentSession(r); sess != nil {
		h.setServerAddDraft(sess, nil)
	}
	// 单机连接测试失败后的「返回修改」：按已保存条目回填表单，提交时
	// 更新同一条目，不把 owner 丢到详情页。
	if serverID := strings.TrimSpace(r.URL.Query().Get("server")); serverID != "" && h.cfg.Role != RoleClient {
		detail := h.serverWizardDetail(w, r, serverID)
		if detail == nil {
			return
		}
		var topology *TopologyData
		if h.cfg.Topology != nil {
			var err error
			if topology, err = h.cfg.Topology.Topology(h.requestClientInstance(r), ""); err != nil {
				h.renderError(w, r, http.StatusInternalServerError, "读取新增选项失败", "读取地点与网络失败，请稍后重试。")
				return
			}
		}
		currentAddress := detail.Host
		if currentAddress == "" {
			currentAddress = h.serverPreferredNetworkAddress(r, detail)
		}
		h.renderServerWizardStartForEdit(
			w, r, standaloneFixForm(detail, currentAddress), detail, "", http.StatusOK, topology,
		)
		return
	}
	form := defaultServerAddForm()
	form.AddressNetworks = []string{"other"}
	form.AddressValues = []string{""}
	var topology *TopologyData
	if h.cfg.Topology != nil {
		var err error
		if topology, err = h.cfg.Topology.Topology(h.requestClientInstance(r), ""); err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "读取新增选项失败", "读取地点与网络失败，请稍后重试。")
			return
		}
	}
	simpleForm := h.serverWizardUsesSimpleForm(r, form.ReturnTo, topology)
	if title, message := applyServerWizardContext(form, r.URL.Query(), topology); title != "" {
		h.renderError(w, r, http.StatusNotFound, title, message)
		return
	}
	if simpleForm {
		form.CredentialAction = "password"
	}
	h.renderServerWizardStart(w, r, form, "", http.StatusOK, topology)
}

// applyServerWizardContext 把拓扑页带来的预选参数写进第 1 步表单；网络或
// 设备不存在时返回 404 文案，避免静默丢弃上下文。
func applyServerWizardContext(form *ServerAddForm, query url.Values, topology *TopologyData) (string, string) {
	form.ReturnTo = normalizeAddReturnPath(query.Get("return_to"))
	if network := strings.TrimSpace(query.Get("network")); network != "" {
		found := false
		if topology != nil {
			for _, item := range topology.Networks {
				if item.Name == network {
					found = true
					break
				}
			}
		}
		if !found {
			return "网络不存在", "选择的物理局域网或虚拟局域网不存在，请回到网络拓扑后重新进入。"
		}
		form.AddressNetworks = []string{network}
		form.AddressValues = []string{""}
	}
	if device := strings.TrimSpace(query.Get("device")); device != "" {
		found := false
		if topology != nil {
			for _, item := range topology.Devices {
				if item.Name == device {
					form.DeviceChoice = "existing"
					form.ExistingDeviceName = device
					form.AddressNetworks = []string{"other"}
					form.AddressValues = []string{""}
					found = true
					break
				}
			}
		}
		if !found {
			return "设备不存在", "选择的设备不存在，请回到网络拓扑后重新进入。"
		}
	}
	return "", ""
}

func (h *handler) renderServerWizardStart(
	w http.ResponseWriter, r *http.Request, form *ServerAddForm, notice string, status int, topology *TopologyData,
) {
	h.renderServerWizardStartForEdit(w, r, form, nil, notice, status, topology)
}

// renderServerWizardStartForEdit 渲染单机或中心机的新增表单；fixDetail 非
// 空时按单机「返回修改」模式渲染，提交会更新这条已保存的服务器条目。
func (h *handler) renderServerWizardStartForEdit(
	w http.ResponseWriter, r *http.Request, form *ServerAddForm, fixDetail *ServerDetailView,
	notice string, status int, topology *TopologyData,
) {
	view := &serverWizardView{Form: form, ReturnTo: form.ReturnTo}
	if topology != nil {
		view.Networks = topology.Networks
		view.MachineAddresses = wizardMachineAddresses(topology)
	}
	if fixDetail != nil {
		view.EditServerID = fixDetail.ID
		view.EditRevision = fixDetail.Revision
		view.EditHasCredential = fixDetail.CredentialType != ""
		view.EditAddressReadOnly = fixDetail.Host == "" && len(form.AddressValues) > 0 && form.AddressValues[0] != ""
		view.TaskID = firstNonEmpty(r.URL.Query().Get("task"), r.PostFormValue("task_id"))
		view.TestPath = serverWizardTestPath + "?" + serverWizardStateQuery(fixDetail.ID, view.TaskID, false, form.ReturnTo).Encode()
	}
	if h.serverWizardUsesSimpleForm(r, form.ReturnTo, topology) {
		view.SimpleForm = true
		view.HasNetworks = len(view.Networks) > 0
	}
	if h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
		view.NeedsReverify = true
		view.ReverifyPath = reverifyPath(serverAddFormPath + "?resume=1")
	}
	view.Notice = notice
	h.renderPage(w, r, status, "servers-wizard.tmpl", pageData{Title: "新增服务器 · 连接与地址", ServerWizard: view})
}

func wizardMachineAddresses(topology *TopologyData) []serverWizardMachineAddress {
	devices := map[string]string{}
	for _, device := range topology.Devices {
		devices[device.ID] = device.Name
	}
	out := make([]serverWizardMachineAddress, 0, len(topology.Memberships))
	for _, membership := range topology.Memberships {
		if membership.Address == "" {
			continue
		}
		out = append(out, serverWizardMachineAddress{
			Address: membership.Address, DeviceName: devices[membership.DeviceID],
		})
	}
	return out
}

// serverWizardUsesSimpleForm 统一判断是否使用一页表单。中心机登记过任
// 何地点或网络时保持原来的分步流程，避免改变现有用户的操作习惯。
func (h *handler) serverWizardUsesSimpleForm(r *http.Request, returnTo string, topology *TopologyData) bool {
	if h.cfg.Role != RoleStandalone && h.cfg.Role != RoleServer {
		return false
	}
	if returnTo != "" {
		return false
	}
	if h.cfg.Role == RoleStandalone {
		return true
	}
	if h.cfg.Topology == nil {
		return true
	}
	if topology == nil {
		return false
	}
	return !topologyHasFilterOptions(topology)
}

func (h *handler) serverClientRows() ([]serverClientRow, error) {
	if h.cfg.Access == nil {
		return nil, nil
	}
	profiles, err := h.cfg.Access.ListProfiles()
	if err != nil {
		return nil, err
	}
	clients, err := h.cfg.Access.ListClients()
	if err != nil {
		return nil, err
	}
	rowsByProfile := make(map[string]int, len(profiles))
	rows := make([]serverClientRow, 0, len(profiles))
	for index, profile := range profiles {
		row := serverClientRow{ProfileID: profile.ID, ProfileName: profile.Name}
		rows = append(rows, row)
		rowsByProfile[profile.ID] = index
	}
	for _, client := range clients {
		if client.Revoked {
			continue
		}
		index, exists := rowsByProfile[client.ProfileID]
		if !exists {
			continue
		}
		row := &rows[index]
		row.ClientNames = append(row.ClientNames, client.Name)
		row.ClientIDs = append(row.ClientIDs, client.ID)
	}
	out := make([]serverClientRow, 0, len(rows))
	for _, row := range rows {
		if len(row.ClientNames) == 0 {
			continue
		}
		row.Shared = len(row.ClientNames) > 1
		out = append(out, row)
	}
	return out, nil
}

func (h *handler) handleServerWizardStartPost(w http.ResponseWriter, r *http.Request) {
	form := h.parseServerAddForm(r)
	form.AddressNetworks = trimmedValues(r.PostForm["address_network"])
	form.AddressValues = trimmedValues(r.PostForm["address"])
	var fieldErrors []string
	if r.PostFormValue("resume_credentials") == "1" {
		draft := h.takeServerAddDraft(r)
		if draft == nil {
			fieldErrors = append(fieldErrors, "暂存的登录凭据已超过五分钟，请重新填写。")
		} else {
			form = resumeServerAddCredentialFields(form, *draft)
		}
	}
	for index, network := range form.AddressNetworks {
		if network != "other" || index >= len(form.AddressValues) {
			continue
		}
		form.Host = form.AddressValues[index]
	}
	if (r.PostFormValue("same_machine") == "1" || form.DeviceChoice == "existing") && form.ExistingDeviceName != "" {
		form.DeviceChoice = "existing"
	}
	// 单机失败后的「返回修改」提交：更新已保存条目并重新测试。
	if serverID := strings.TrimSpace(r.PostFormValue("server_id")); serverID != "" && h.cfg.Role != RoleClient {
		h.handleServerWizardFixPost(w, r, serverID, form)
		return
	}
	var topology *TopologyData
	if h.cfg.Topology != nil {
		var err error
		if topology, err = h.cfg.Topology.Topology(h.requestClientInstance(r), ""); err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "读取新增选项失败", "读取地点与网络失败，请稍后重试。")
			return
		}
	}
	simpleForm := h.serverWizardUsesSimpleForm(r, form.ReturnTo, topology)
	if r.PostFormValue("add_address") == "1" {
		if serverAddFormWritesCredential(form) {
			if sess := h.currentSession(r); sess != nil {
				h.setServerAddDraft(sess, &form)
			}
			form.StagedCredential = true
		} else {
			form.StagedCredential = false
		}
		form.AddressNetworks = append(form.AddressNetworks, "other")
		form.AddressValues = append(form.AddressValues, "")
		h.renderServerWizardStart(w, r, &form, "已追加一个地址行，请继续填写。", http.StatusOK, topology)
		return
	}
	if r.PostFormValue("clear_staged_credentials") == "1" {
		if sess := h.currentSession(r); sess != nil {
			h.setServerAddDraft(sess, nil)
		}
		clearServerAddCredentialFields(&form)
		form.StagedCredential = false
		h.renderServerWizardStart(w, r, &form, "已清除暂存的登录凭据，请重新填写后再保存。", http.StatusOK, topology)
		return
	}
	if simpleForm && form.Name == "" {
		// 简单表单允许不填名称：用地址当名称，重名自动加序号。
		if base := serverAddNameBase(form); base != "" {
			form.Name = h.uniqueServerName(r, base)
		}
	}
	fieldErrors = append(fieldErrors, serverWizardStartErrorsForRole(form, !simpleForm)...)
	if len(fieldErrors) > 0 {
		h.renderServerWizardStart(w, r, &form, strings.Join(fieldErrors, " "), http.StatusBadRequest, topology)
		return
	}
	if serverAddFormWritesCredential(form) && h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
		if sess := h.currentSession(r); sess != nil {
			h.setServerAddDraft(sess, &form)
		}
		http.Redirect(w, r, reverifyPath(serverAddFormPath+"?resume=1"), http.StatusSeeOther)
		return
	}
	writeForm := form
	writeForm.AddressNetworks, writeForm.AddressValues = registeredWizardAddresses(form)
	result, err := h.cfg.ServerWriter.AddServer(writeForm, ServerWriteSource{RemoteAddress: remoteIP(r)})
	if err != nil {
		if isServerFormError(err) {
			h.renderServerWizardStart(w, r, &form, err.Error(), http.StatusBadRequest, topology)
			return
		}
		h.renderError(w, r, http.StatusInternalServerError, "新增服务器失败", "新增服务器失败，请稍后重试。")
		return
	}
	if sess := h.currentSession(r); sess != nil {
		h.setServerAddDraft(sess, nil)
	}
	taskID := ""
	if h.cfg.ServerConnectionTester != nil {
		taskID, _ = h.cfg.ServerConnectionTester.StartServerTest(
			result.Detail.ID, form.Shell == "" || form.Shell == "auto",
			ServerWriteSource{RemoteAddress: remoteIP(r)},
			ServerConnectionAnchor{
				Copied: result.AnchorCopied, FromServerName: result.AnchorCopyFromServerName,
				Conflict: result.AnchorCopyConflict,
			},
		)
	}
	query := url.Values{
		"server": {result.Detail.ID}, "task": {taskID},
		"return_to": {form.ReturnTo}, "same_machine": {strconv.FormatBool(form.DeviceChoice == "existing")},
	}
	http.Redirect(w, r, serverWizardTestPath+"?"+query.Encode(), http.StatusSeeOther)
}

func registeredWizardAddresses(form ServerAddForm) ([]string, []string) {
	if form.DeviceChoice == "existing" {
		return []string{}, []string{}
	}
	networks, addresses := make([]string, 0, len(form.AddressNetworks)), make([]string, 0, len(form.AddressValues))
	for index, network := range form.AddressNetworks {
		if network == "" || network == "other" {
			continue
		}
		address := ""
		if index < len(form.AddressValues) {
			address = form.AddressValues[index]
		}
		if address != "" {
			networks = append(networks, network)
			addresses = append(addresses, address)
		}
	}
	return networks, addresses
}

func serverWizardStartErrorsForRole(form ServerAddForm, nameRequired bool) []string {
	var errors []string
	if nameRequired && (form.Name == "" || form.User == "") {
		errors = append(errors, "名称与用户不能为空。")
	} else if form.User == "" {
		errors = append(errors, "用户名不能为空。")
	}
	if form.Port < 1 || form.Port > 65535 {
		errors = append(errors, "端口必须在 1 到 65535 之间。")
	}
	switch form.CredentialAction {
	case "none", "password", "key":
	default:
		errors = append(errors, "认证方式无效。")
	}
	if form.DeviceChoice == "existing" && form.ExistingDeviceName == "" {
		errors = append(errors, "选择同一台机器时必须指定机器。")
	}
	if addressRowError := wizardAddressRowError(form); addressRowError != "" {
		errors = append(errors, addressRowError)
	}
	if form.DeviceChoice != "existing" && wizardRegisteredAddressCount(form) == 0 && form.Host == "" {
		errors = append(errors, "至少填写一个地址。")
	}
	return errors
}

// wizardAddressRowError 拒绝只填了一半的地址行：网络与地址必须成对出现，
// 避免半行被静默丢弃或生成错误兜底地址。
func wizardAddressRowError(form ServerAddForm) string {
	for index, network := range form.AddressNetworks {
		address := ""
		if index < len(form.AddressValues) {
			address = form.AddressValues[index]
		}
		if (network == "") != (address == "") {
			return "每行网络地址必须同时选择网络并填写地址。"
		}
	}
	for _, address := range form.AddressValues {
		if strings.ContainsAny(address, " \t") {
			return "地址不能包含空白字符。"
		}
	}
	return ""
}

// serverAddNameBase 返回单机留空名称时生成名称的基底：优先兜底地址，
// 其次任一填了地址的行。
func serverAddNameBase(form ServerAddForm) string {
	if form.Host != "" {
		return form.Host
	}
	for _, address := range form.AddressValues {
		if address != "" {
			return address
		}
	}
	return ""
}

// uniqueServerName 返回不与现有服务器条目重名的名称：基底可用时直接
// 返回，重名时依次尝试「-2」「-3」……
func (h *handler) uniqueServerName(r *http.Request, base string) string {
	rows, err := h.cfg.Servers.Servers(h.requestClientInstance(r))
	if err != nil {
		return base
	}
	existing := make(map[string]bool, len(rows))
	for _, row := range rows {
		existing[row.Name] = true
	}
	if !existing[base] {
		return base
	}
	for index := 2; ; index++ {
		candidate := base + "-" + strconv.Itoa(index)
		if !existing[candidate] {
			return candidate
		}
	}
}

// standaloneFixForm 把已保存条目的连接信息回填成单机「返回修改」表单；
// 凭据值绝不回填，只回填类型供页面选择默认登录方式。
func standaloneFixForm(detail *ServerDetailView, currentAddress string) *ServerAddForm {
	form := defaultServerAddForm()
	form.Name = detail.Name
	form.User = detail.User
	form.Host = currentAddress
	form.Port = detail.Port
	form.Shell = detail.Shell
	if form.Shell == "" {
		form.Shell = "auto"
	}
	switch detail.CredentialType {
	case "password":
		form.CredentialAction = "password"
	case "private_key":
		form.CredentialAction = "key"
	default:
		form.CredentialAction = "password"
	}
	form.AddressNetworks = []string{ServerAddressNetworkOther}
	form.AddressValues = []string{currentAddress}
	return form
}

// standaloneEditForm 把单机「返回修改」提交换算成连接编辑提交；没有变化
// 的字段保持 nil，避免误清空。「auto」系统类型不能入库，等价于不改系统
// 类型并重新探测。
func standaloneEditForm(
	detail *ServerDetailView, form ServerAddForm, revision int64, addressEditable bool,
) ServerEditForm {
	edit := ServerEditForm{CredentialAction: "keep", ExpectedRevision: revision}
	if form.Name != "" && form.Name != detail.Name {
		edit.Name = &form.Name
	}
	if form.User != "" && form.User != detail.User {
		edit.User = &form.User
	}
	if addressEditable && form.Host != "" && form.Host != detail.Host {
		edit.Host = &form.Host
	}
	if form.Port >= 1 && form.Port <= 65535 && form.Port != detail.Port {
		edit.Port = &form.Port
	}
	if form.Shell != "" && form.Shell != "auto" && form.Shell != detail.Shell {
		edit.Shell = &form.Shell
	}
	switch form.CredentialAction {
	case "password":
		if form.Password != "" {
			edit.CredentialAction = "password"
			edit.Password = form.Password
		}
	case "key":
		if form.KeyContent != "" {
			edit.CredentialAction = "key"
			edit.KeyContent = form.KeyContent
			edit.KeyPassphrase = form.KeyPassphrase
		}
	case "none":
		edit.CredentialAction = "clear"
	}
	edit.SudoPassword = form.SudoPassword
	return edit
}

// handleServerWizardFixPost 处理单机「返回修改」的提交：更新已保存条目
// 的连接信息，重新发起连接测试并回到测试页。
func (h *handler) handleServerWizardFixPost(w http.ResponseWriter, r *http.Request, serverID string, form ServerAddForm) {
	detail := h.serverWizardDetail(w, r, serverID)
	if detail == nil {
		return
	}
	var topology *TopologyData
	if h.cfg.Topology != nil {
		var err error
		if topology, err = h.cfg.Topology.Topology(h.requestClientInstance(r), ""); err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "读取新增选项失败", "读取地点与网络失败，请稍后重试。")
			return
		}
	}
	revision, _ := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("revision")), 10, 64)
	if fieldErrors := serverWizardStartErrorsForRole(form, false); len(fieldErrors) > 0 {
		h.renderServerWizardStartForEdit(
			w, r, &form, detail, strings.Join(fieldErrors, " "), http.StatusBadRequest, topology,
		)
		return
	}
	edit := standaloneEditForm(detail, form, revision, detail.Host != "")
	result, conflict, err := h.cfg.ServerWriter.EditServer(detail.ID, edit, ServerWriteSource{RemoteAddress: remoteIP(r)})
	if err != nil {
		if isServerFormError(err) {
			h.renderServerWizardStartForEdit(w, r, &form, detail, err.Error(), http.StatusBadRequest, topology)
			return
		}
		h.renderError(w, r, http.StatusInternalServerError, "保存修改失败", "保存连接信息失败，请稍后重试。")
		return
	}
	if conflict != nil {
		currentAddress := conflict.Current.Host
		if currentAddress == "" {
			currentAddress = h.serverPreferredNetworkAddress(r, conflict.Current)
		}
		h.renderServerWizardStartForEdit(
			w, r, standaloneFixForm(conflict.Current, currentAddress), conflict.Current,
			"服务器条目已被其他入口修改，以下为最新值；请核对后重新提交。", http.StatusConflict, topology,
		)
		return
	}
	updated := result.Detail
	taskID := ""
	if h.cfg.ServerConnectionTester != nil {
		taskID, _ = h.cfg.ServerConnectionTester.StartServerTest(
			updated.ID, form.Shell == "" || form.Shell == "auto",
			ServerWriteSource{RemoteAddress: remoteIP(r)}, ServerConnectionAnchor{},
		)
	}
	query := url.Values{
		"server": {updated.ID}, "task": {taskID},
		"return_to": {form.ReturnTo}, "same_machine": {strconv.FormatBool(false)},
	}
	http.Redirect(w, r, serverWizardTestPath+"?"+query.Encode(), http.StatusSeeOther)
}

// resumeServerAddCredentialFields 把会话里暂存的凭据补回提交值；请求本
// 身携带的新凭据优先，模板与审计都不回显这些内容。
func resumeServerAddCredentialFields(form, draft ServerAddForm) ServerAddForm {
	if form.Password == "" {
		form.Password = draft.Password
	}
	if form.KeyContent == "" {
		form.KeyContent, form.KeySource = draft.KeyContent, draft.KeySource
	}
	if form.KeyPassphrase == "" {
		form.KeyPassphrase = draft.KeyPassphrase
	}
	if form.SudoPassword == "" {
		form.SudoPassword = draft.SudoPassword
	}
	form.StagedCredential = false
	return form
}

func wizardRegisteredAddressCount(form ServerAddForm) int {
	count := 0
	for index, network := range form.AddressNetworks {
		address := ""
		if index < len(form.AddressValues) {
			address = form.AddressValues[index]
		}
		if network != "" && network != "other" && address != "" {
			count++
		}
	}
	return count
}

func (h *handler) handleServerWizardTest(w http.ResponseWriter, r *http.Request) {
	serverID := strings.TrimSpace(r.URL.Query().Get("server"))
	taskID := strings.TrimSpace(r.URL.Query().Get("task"))
	detail := h.serverWizardDetail(w, r, serverID)
	if detail == nil {
		return
	}
	view := &serverWizardView{
		Detail: detail, ServerID: serverID, TaskID: taskID,
		SameMachine:  r.URL.Query().Get("same_machine") == "true",
		ReturnTo:     normalizeAddReturnPath(r.URL.Query().Get("return_to")),
		TestPollPath: r.URL.RequestURI(),
	}
	if taskID != "" && h.cfg.ServerConnectionTester != nil {
		if status, ok := h.cfg.ServerConnectionTester.ServerTestStatus(taskID); ok && status != nil && status.ServerID == serverID {
			view.ConnectionTest = status
		}
	}
	if h.standaloneUsesPlainConnectionSummary(r, nil) &&
		view.ConnectionTest != nil && view.ConnectionTest.Result != nil {
		view.ConnectionTest.Result.PlainSuccessSummary = true
	}
	if view.ConnectionTest == nil {
		view.TestNotice = "连接测试结果已失效。"
		view.ConnectionTest = &ServerConnectionTestStatus{State: ServerConnectionTestFailed, ServerID: serverID}
	}
	var topology *TopologyData
	if h.cfg.Topology != nil {
		var topologyErr error
		if topology, topologyErr = h.cfg.Topology.Topology(h.requestClientInstance(r), ""); topologyErr != nil {
			h.renderError(w, r, http.StatusInternalServerError, "读取新增选项失败", "读取地点与网络失败，请稍后重试。")
			return
		}
	}
	if h.serverWizardUsesSimpleForm(r, view.ReturnTo, topology) {
		view.SimpleForm = true
		view.FixPath = serverAddFormPath + "?" + url.Values{"server": {serverID}, "task": {taskID}}.Encode()
		switch view.ConnectionTest.State {
		case ServerConnectionTestSucceeded:
			if h.cfg.Role == RoleServer {
				rows, err := h.serverClientRows()
				if err != nil {
					h.renderError(w, r, http.StatusInternalServerError, "读取电脑失败", "读取电脑或权限分组失败，请稍后重试。")
					return
				}
				view.ClientRows = rows
				view.AddResult = &ServerAddResultView{
					Detail: detail, ConnectionTest: view.ConnectionTest, ServerEdition: true,
					HasClients: len(rows) > 0,
				}
			} else {
				rows, err := h.standaloneAssistantRows()
				if err != nil {
					h.logError(r, "读取单机 AI 助手", err)
					h.renderError(w, r, http.StatusInternalServerError, "读取 AI 助手失败", "读取 AI 助手失败，请稍后重试。")
					return
				}
				view.AssistantRows = assistantRowsWithAssistants(rows)
				view.AddResult = &ServerAddResultView{
					Detail: detail, ConnectionTest: view.ConnectionTest, Standalone: true,
					HasAssistants: len(view.AssistantRows) > 0,
				}
			}
		case ServerConnectionTestFailed:
			result := view.ConnectionTestResult()
			label := ""
			if result != nil {
				label = result.FailureLabel
			}
			view.FailureHeadline, view.FailureAdvice = standaloneConnectionFailureAdvice(label)
		}
	}
	next := serverWizardSitePath + "?" + serverWizardStateQuery(serverID, taskID, view.SameMachine, view.ReturnTo).Encode()
	if view.SameMachine {
		next = serverWizardProfilePath + "?" + serverWizardStateQuery(serverID, taskID, view.SameMachine, view.ReturnTo).Encode()
	}
	view.NextPath = next
	title := "连接测试进行中"
	if view.ConnectionTest.State == ServerConnectionTestSucceeded {
		title = "连接测试完成"
	} else if view.ConnectionTest.State == ServerConnectionTestFailed {
		title = "连接测试未通过"
	}
	h.renderPage(w, r, http.StatusOK, "servers-wizard-test.tmpl", pageData{Title: title, ServerWizard: view})
}

// standaloneConnectionFailureAdvice 把连接测试的失败分类换成单机新增页
// 的大白话标题与建议；未知分类给通用建议。
func standaloneConnectionFailureAdvice(label string) (string, string) {
	switch label {
	case "端口不通":
		return "连不上这台服务器", "请核对地址和端口是否写对，服务器是否开机，防火墙是否放行这个端口。"
	case "认证失败":
		return "用户名或登录方式不对", "请核对用户名，并确认密码或私钥文件是这台服务器认可的。"
	case "主机密钥不符":
		return "这台服务器的身份变了", "记录的主机密钥指纹和现在连上的不一致，可能是系统重装过。确认没问题后，到详情页的「服务器重装过？重新确认它的身份」里覆盖主机密钥指纹。"
	case "超时":
		return "连接超时", "网络不通或太慢。稍后再试一次，或换一个能连上的地址。"
	case "已连上，但保存连接结果失败":
		return "已连上，但保存结果失败", "服务器能连上，只是保存测试结果时出错。稍后再测一次即可。"
	default:
		return "连接失败", "请核对地址、端口、用户名和登录方式；也可以稍后再试一次。"
	}
}

func serverWizardStateQuery(serverID, taskID string, sameMachine bool, returnTo string) url.Values {
	query := url.Values{
		"server": {serverID}, "task": {taskID},
		"same_machine": {strconv.FormatBool(sameMachine)},
	}
	if returnTo != "" {
		query.Set("return_to", returnTo)
	}
	return query
}

func (h *handler) serverWizardDetail(w http.ResponseWriter, r *http.Request, serverID string) *ServerDetailView {
	if serverID == "" {
		h.renderError(w, r, http.StatusNotFound, "服务器不存在", "分步新增对应的服务器不存在，请重新新增。")
		return nil
	}
	detail, err := h.cfg.Servers.ServerDetail(h.requestClientInstance(r), serverID)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取服务器失败", "读取服务器详情失败，请稍后重试。")
		return nil
	}
	if detail == nil {
		h.renderError(w, r, http.StatusNotFound, "服务器不存在", "分步新增对应的服务器不存在，请重新新增。")
		return nil
	}
	return detail
}

func (h *handler) handleServerWizardSite(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "地点步骤只接受 GET 请求。")
		return
	}
	serverID := strings.TrimSpace(r.URL.Query().Get("server"))
	detail := h.serverWizardDetail(w, r, serverID)
	if detail == nil {
		return
	}
	var topology *TopologyData
	if h.cfg.Topology != nil {
		var err error
		if topology, err = h.cfg.Topology.Topology(h.requestClientInstance(r), ""); err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "读取地点失败", "读取地点失败，请稍后重试。")
			return
		}
	}
	selectedSite := strings.TrimSpace(r.URL.Query().Get("site"))
	view := &serverWizardView{
		Detail: detail, ServerID: serverID, TaskID: strings.TrimSpace(r.URL.Query().Get("task")),
		SameMachine: r.URL.Query().Get("same_machine") == "true",
		ReturnTo:    normalizeAddReturnPath(r.URL.Query().Get("return_to")),
		SiteNodes:   wizardSiteNodes(topology, selectedSite),
	}
	h.renderPage(w, r, http.StatusOK, "servers-wizard-site.tmpl", pageData{Title: "新增服务器 · 地点", ServerWizard: view})
}

func wizardSiteNodes(topology *TopologyData, selected string) []serverWizardSiteNode {
	if topology == nil {
		return nil
	}
	out := make([]serverWizardSiteNode, 0, len(topology.Sites))
	eachSiteTreeNode(topology.Sites, func(site TopologySite, depth int) {
		out = append(out, serverWizardSiteNode{
			ID: site.ID, Name: site.Name, Path: site.LocationPath, Depth: depth, Selected: site.ID == selected,
		})
	})
	return out
}

func (h *handler) handleServerWizardProfile(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		h.handleServerWizardProfilePost(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "权限分组步骤只接受 GET 与 POST 请求。")
		return
	}
	serverID := strings.TrimSpace(r.URL.Query().Get("server"))
	detail := h.serverWizardDetail(w, r, serverID)
	if detail == nil {
		return
	}
	profiles, clients, err := h.authorizationProfilesAndClients()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取权限分组失败", "读取权限分组与电脑失败，请稍后重试。")
		return
	}
	checked := map[string]bool{}
	if requested := trimmedValues(r.URL.Query()["profile"]); len(requested) > 0 {
		for _, id := range requested {
			checked[id] = true
		}
	} else {
		for _, profile := range detail.Profiles {
			checked[profile.ID] = true
		}
	}
	view := &serverWizardView{
		Detail: detail, ServerID: serverID, TaskID: strings.TrimSpace(r.URL.Query().Get("task")),
		SameMachine:   r.URL.Query().Get("same_machine") == "true",
		SiteAction:    firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("site_action")), "skip"),
		SiteID:        strings.TrimSpace(r.URL.Query().Get("site_id")),
		NewSiteParent: strings.TrimSpace(r.URL.Query().Get("new_site_parent")),
		NewSiteName:   strings.TrimSpace(r.URL.Query().Get("new_site_name")),
		NewSiteNote:   strings.TrimSpace(r.URL.Query().Get("new_site_note")),
		ReturnTo:      normalizeAddReturnPath(r.URL.Query().Get("return_to")),
	}
	clientIDsByProfile := map[string][]string{}
	for _, client := range clients {
		clientIDsByProfile[client.ProfileID] = append(clientIDsByProfile[client.ProfileID], client.ID)
	}
	for _, profile := range profiles {
		ids := clientIDsByProfile[profile.ID]
		view.Profiles = append(view.Profiles, serverWizardProfile{AccessProfileSummary: profile, ClientIDs: ids, Checked: checked[profile.ID]})
	}
	h.renderPage(w, r, http.StatusOK, "servers-wizard-profile.tmpl", pageData{Title: "新增服务器 · 权限分组", ServerWizard: view})
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func (h *handler) handleServerWizardProfilePost(w http.ResponseWriter, r *http.Request) {
	form := ServerAddFinishForm{
		ServerID:      strings.TrimSpace(r.PostFormValue("server_id")),
		SiteAction:    firstNonEmpty(strings.TrimSpace(r.PostFormValue("site_action")), "skip"),
		SiteID:        strings.TrimSpace(r.PostFormValue("site_id")),
		NewSiteParent: strings.TrimSpace(r.PostFormValue("new_site_parent")),
		NewSiteName:   strings.TrimSpace(r.PostFormValue("new_site_name")),
		NewSiteNote:   strings.TrimSpace(r.PostFormValue("new_site_note")),
		ProfileIDs:    trimmedValues(r.PostForm["profile_id"]),
		ReturnTo:      normalizeAddReturnPath(r.PostFormValue("return_to")),
	}
	resume := r.URL.RequestURI()
	if len(form.ProfileIDs) > 0 && h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
		resumeQuery := url.Values{
			"server": {form.ServerID}, "task": {r.PostFormValue("task_id")},
			"same_machine": {strconv.FormatBool(r.PostFormValue("same_machine") == "true")},
			"site_action":  {form.SiteAction}, "site_id": {form.SiteID},
			"new_site_parent": {form.NewSiteParent}, "new_site_name": {form.NewSiteName},
			"new_site_note": {form.NewSiteNote},
		}
		for _, id := range form.ProfileIDs {
			resumeQuery.Add("profile", id)
		}
		if form.ReturnTo != "" {
			resumeQuery.Set("return_to", form.ReturnTo)
		}
		resume = serverWizardProfilePath + "?" + resumeQuery.Encode()
		http.Redirect(w, r, reverifyPath(resume), http.StatusSeeOther)
		return
	}
	if err := h.cfg.ServerWriter.FinishServerAdd(form, ServerWriteSource{RemoteAddress: remoteIP(r)}); err != nil {
		if isServerFormError(err) {
			h.renderError(w, r, http.StatusBadRequest, "保存新增结果失败", err.Error())
			return
		}
		h.renderError(w, r, http.StatusInternalServerError, "保存新增结果失败", "保存地点或权限分组授权失败，请稍后重试。")
		return
	}
	query := url.Values{"server": {form.ServerID}, "task": {r.PostFormValue("task_id")}}
	if form.ReturnTo != "" {
		query.Set("return_to", form.ReturnTo)
	}
	http.Redirect(w, r, serverAddResultPath+"?"+query.Encode(), http.StatusSeeOther)
}
