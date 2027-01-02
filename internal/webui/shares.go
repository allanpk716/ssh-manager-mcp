package webui

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"ssh-manager-mcp/internal/models"
)

const (
	sharesPath    = "/ui/shares/"
	sharesNewPath = "/ui/shares/new"

	// sharesResiduePath 与 sharesResidueCleanupPath 是共享存储列表页的
	// 全部共享残留检查入口，不依赖任何一处共享登记。
	sharesResiduePath        = "/ui/shares/residue"
	sharesResidueCleanupPath = "/ui/shares/residue-cleanup"

	// sharesSMBPrerequisites 与命令行 shares add 的新增前提提示保持同一
	// 份文案口径。
	sharesSMBPrerequisites = "前提：首版只支持 SMB；网络硬盘需关闭『禁止同一 IP 多个连接』类限制。"
)

// ShareRow 是共享存储列表的一行展示数据，只含可见元数据；挂载密码的值
// 永远不出现在这里。
type ShareRow struct {
	ID               string
	Name             string
	DeviceName       string
	Drive            string
	Version          int64
	MountableServers []ShareServerView
	MountableCount   int
	PasswordSecret   string
	// PasswordSecretID 是挂载密码对应的密码与密钥的标识符，只用于把共享名与授权差
	// 异关联；密码与密钥的值永远不出现在展示行里。
	PasswordSecretID string
	MountUser        string
	Directories      []ShareDirectoryView
	Note             string
	ChangeNote       string
}

// ShareDirectoryView 是一条目录约定的展示行。
type ShareDirectoryView struct {
	Purpose string
	Path    string
}

// SharePasswordChoice 是共享存储新建页「改用已保存的密码」里的一个选项。
// 只有密码与密钥名字，不包含任何密码内容。
type SharePasswordChoice struct {
	ID   string
	Name string
}

// ShareServerView 是可挂载服务器清单里的一台服务器条目。
type ShareServerView struct {
	ID         string
	Name       string
	DeviceName string
	ShellType  string
	MountPoint string
	// CheckStatus 来自最近一次现场检查；空值表示还没检查过。
	CheckStatus string
	MountPrompt string
	// Route 是这台服务器到提供方设备按登记数据算出的最佳线路代号；
	// none 表示没有已知线路。
	Route string
	// RouteLabel 是线路的中文短语。
	RouteLabel string
	// ReachConclusion 来自最近一次连通检查；空值表示还没检查过。
	ReachConclusion string
	// ReachCheckedAt 是最近一次连通检查的时间。
	ReachCheckedAt string
	// ReachCanRegisterLink 表示最近一次检查发现能连、但登记里没有线
	// 路，详情页显示「登记互通并挂上」。
	ReachCanRegisterLink bool
}

// ShareAuthorizationChoice 是可挂载范围勾选清单中的一台服务器条目。
// Checked 直接来自挂载密码对应的密码与密钥的可写入服务器列表。
type ShareAuthorizationChoice struct {
	ID                           string
	Name                         string
	DeviceName                   string
	ShellType                    string
	Checked                      bool
	SharesDeviceWithOtherEntries bool
}

// ShareAuthorizationView 是共享存储详情页的可挂载范围编辑区。
type ShareAuthorizationView struct {
	SecretID string
	Servers  []ShareAuthorizationChoice
}

// ShareSource 是 Web UI 读取共享存储可见数据的唯一入口。单机与权威端由
// 存储层适配；客户端由本机加密快照的无值视图适配。
type ShareSource interface {
	ListShares(instance, device, server string) ([]ShareRow, error)
	ShareDetail(instance, identifier string) (*ShareRow, error)
}

// ShareMissingNoteSource 是共享存储读取来源的可选扩展，只给可写角色实现。
// 它直接复用存储层「备注为空」的查询，授权子页与主页待办共用。
type ShareMissingNoteSource interface {
	ListSharedStoragesWithoutNote() ([]ShareRow, error)
}

// ShareNotFoundError 表示路径里的共享存储不存在。
type ShareNotFoundError struct {
	Identifier string
}

func (e *ShareNotFoundError) Error() string {
	return "共享存储 " + e.Identifier + " 不存在"
}

// ShareWriteSource 描述一次共享存储写请求的来源地址；适配层把它写进审计行。
type ShareWriteSource struct {
	RemoteAddress string
}

// ShareAddForm 是新增共享存储表单的提交值，字段与 `sshmgr shares add` 的
// 参数一一对应；Directories 是逐条「用途=子路径」的原始输入。
type ShareAddForm struct {
	Name           string
	Device         string
	User           string
	PasswordSecret string
	Drive          string
	Directories    []string
	Note           string
}

// ShareSetupForm 是一页新建共享存储的提交值。Password 与 PasswordSecret
// 二选一：前者保存成新的密码与密钥，后者复用已有保存的密码。
type ShareSetupForm struct {
	Name           string
	Address        string
	Device         string
	User           string
	Password       []byte
	PasswordSecret string
	Drive          string
	Directories    []string
	Note           string
	ServerIDs      []string
}

// ShareEditForm 是一次共享存储部分更新；空指针表示该字段保持不变，与
// `sshmgr shares edit` 的旗标语义一致。
type ShareEditForm struct {
	Name           *string
	Device         *string
	User           *string
	PasswordSecret *string
	Drive          *string
	Directories    *[]models.SharedStorageDirectory
	Note           *string
	ChangeNote     *string
}

// ShareFormError 表示共享存储表单的提交内容校验失败。Message 是可直接展示
// 的存储层校验文案；适配层负责把内部错误与本类型区分开。
type ShareFormError struct {
	Message string
}

func (e *ShareFormError) Error() string { return e.Message }

// shareFormMessage 提取可直接展示的共享存储校验文案。只有适配层标记过的
// 表单错误保留原文；其余内部错误返回 false，调用方必须改用通用文案。
func shareFormMessage(err error) (string, bool) {
	var formErr *ShareFormError
	if errors.As(err, &formErr) {
		return formErr.Message, true
	}
	return "", false
}

// ShareWriter 是共享存储页写操作来源。单机与权威端必须提供；客户端不提
// 供，写路由不存在。
type ShareWriter interface {
	AddShare(form ShareAddForm, source ShareWriteSource) (*ShareRow, error)
	// AddShareSetup 保存一页新建；reach 是调用方在保存前实测的连通结
	// 论，存储层据此登记网络与互通，不在事务里联网。
	AddShareSetup(form ShareSetupForm, reach []ShareReachServerResult, source ShareWriteSource) (*ShareRow, error)
	EditShare(identifier string, form ShareEditForm, source ShareWriteSource) (*ShareRow, error)
	DeleteShare(identifier string, source ShareWriteSource) error
}

// registerShareRoutes 注册共享存储页路由。客户端没有写来源，只注册只读
// 页面，写路由不存在。
func (h *handler) registerShareRoutes() {
	if h.cfg.Shares == nil {
		return
	}
	if h.caps.CanManageShares {
		h.mux.HandleFunc(sharesNewPath, h.requireSession(h.handleShareNew))
	}
	if h.caps.CanManageShares && h.cfg.SharesReachCheck != nil {
		h.mux.HandleFunc(sharesNewReachPath, h.requireSession(h.handleShareNewReach))
	}
	if h.caps.CanCheckShareResidue {
		h.mux.HandleFunc(sharesResiduePath, h.requireSession(h.handleShareResidueRoot))
	}
	if h.caps.CanCheckShareResidue && h.caps.CanUnmountShares {
		h.mux.HandleFunc(sharesResidueCleanupPath, h.requireSession(h.handleShareResidueRootCleanup))
	}
	h.mux.HandleFunc(sharesPath, h.requireSession(h.handleShareDetailRoutes))
}

// sharesNewReachPath 是共享存储一页新建的「检查能不能连上」按钮端点。
const sharesNewReachPath = sharesNewPath + "/reach"

// handleShareNewReach 只做连通检查，不保存。页面脚本（htmx）带除密码外
// 的表单字段异步请求，得到结果片段；没有脚本时整表提交（密码框会一起
// 提交，但这里绝不读取或保存密码），回到表单并清空密码、说明原因。
func (h *handler) handleShareNewReach(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "检查能不能连上只接受 POST 请求。")
		return
	}
	form := shareAddFormFromRequest(r)
	form.Address, form.Name = splitShareAddressInput(form.Address, form.Name)
	form, err := h.decorateShareForm(r, form, r.PostForm["server"])
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取共享存储表单失败",
			"读取服务器、设备或已保存密码失败，请稍后重试。")
		return
	}
	serverIDs := formServerIDs(form.Servers, r.PostForm["server"])
	checkCtx, cancel := context.WithTimeout(r.Context(), shareReachCheckTotalTimeout)
	results, err := h.cfg.SharesReachCheck.CheckShareReach(checkCtx, ShareReachForm{
		Address: form.Address, Device: form.Device, ServerIDs: serverIDs,
	})
	cancel()
	if err != nil {
		h.logError(r, "检查共享存储连通", err)
		results = nil
	}
	form.Reach = shareReachView(results)
	if err != nil {
		form.Reach.Results = nil
		form.Error = "检查能不能连上失败，请稍后重试。"
	}
	if isFragmentRequest(r) {
		h.renderPage(w, r, http.StatusOK, "share-reach.tmpl", pageData{
			Title: "检查能不能连上", ShareForm: form,
		})
		return
	}
	// 没有页面脚本时按整表提交进来：直接渲染表单与结果。密码框本来
	// 就不回填，这里明确说明检查不会保存密码，保存时需要重新输入。
	form.ReachNotice = "检查只用来确认能不能连上，不会保存任何内容；密码框已清空，保存时请重新输入密码。"
	h.renderPage(w, r, http.StatusOK, "share-form.tmpl", pageData{
		Title: "登记共享存储", ShareForm: form,
	})
}

func (h *handler) handleShareDetailRoutes(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == sharesPath {
		h.handleSharesRoot(w, r)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, sharesPath), "/")
	identifier := parts[0]
	if identifier == "" || len(parts) > 3 {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if len(parts) == 3 && parts[1] == "task" && h.shareRemoteTasksAvailable() {
		h.handleShareRemoteTask(w, r, identifier, parts[2])
		return
	}
	if len(parts) == 3 {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if identifier == "" || strings.Contains(identifier, "/") {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	suffix := ""
	if len(parts) == 2 {
		suffix = parts[1]
	}
	if !h.shareRouteAvailable(suffix) {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	switch suffix {
	case "":
		h.handleShareDetail(w, r, identifier)
	case "check":
		h.handleShareCheckStart(w, r, identifier)
	case "mount":
		h.handleShareMountStart(w, r, identifier)
	case "link-mount":
		h.handleShareLinkMountStart(w, r, identifier)
	case "edit":
		h.handleShareEdit(w, r, identifier)
	case "delete":
		h.handleShareDelete(w, r, identifier)
	case "unmount":
		h.handleShareUnmount(w, r, identifier)
	case "unmount-batch":
		h.handleShareUnmountBatch(w, r, identifier)
	case "revoke":
		h.handleShareRevoke(w, r, identifier)
	case "reselect":
		h.handleShareReselect(w, r, identifier)
	case "residue":
		h.handleShareResidue(w, r, identifier)
	case "residue-cleanup":
		h.handleShareResidueCleanup(w, r, identifier)
	case "desktop":
		h.handleShareDesktopGuide(w, r, identifier)
	default:
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
	}
}

// shareRouteAvailable 统一判断一个共享存储子路由是否可用：除详情页与桌
// 面引导外，写路由和远端操作路由都要求本机角色不是客户端且对应执行对象
// 已装配（能力开关已同时包含这两点）。
func (h *handler) shareRouteAvailable(suffix string) bool {
	switch suffix {
	case "":
		return true
	case "check", "mount":
		return h.shareRemoteTasksAvailable()
	case "link-mount":
		return h.shareRemoteTasksAvailable()
	case "edit", "delete":
		return h.caps.CanManageShares
	case "unmount", "unmount-batch":
		return h.caps.CanUnmountShares
	case "revoke":
		return h.caps.CanRevokeShares
	case "reselect":
		return h.caps.CanReselectShares
	case "residue":
		return h.caps.CanCheckShareResidue
	case "residue-cleanup":
		return h.caps.CanCheckShareResidue && h.caps.CanUnmountShares
	case "desktop":
		return h.caps.CanUseShareDesktopGuide
	default:
		return false
	}
}

func (h *handler) shareRemoteTasksAvailable() bool {
	return h.caps.CanManageShares && h.cfg.SharesRemoteTasks != nil
}

func (h *handler) handleShareCheckStart(w http.ResponseWriter, r *http.Request, identifier string) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "现场探测只接受 POST 请求。")
		return
	}
	detail, err := h.cfg.Shares.ShareDetail(h.requestClientInstance(r), identifier)
	if err != nil {
		h.renderShareReadError(w, r, err)
		return
	}
	taskID, err := h.cfg.SharesRemoteTasks.StartShareRemoteTask(ShareRemoteTaskRequest{
		Operation: ShareRemoteOperationCheck, ShareID: detail.ID,
		Source: ShareWriteSource{RemoteAddress: remoteIP(r)},
	})
	if err != nil {
		h.logError(r, "启动共享存储现场探测任务", err)
		h.renderError(w, r, http.StatusInternalServerError, "启动现场探测失败",
			"启动现场探测失败，请稍后重试。")
		return
	}
	http.Redirect(w, r, sharesPath+detail.ID+"/task/"+taskID, http.StatusSeeOther)
}

func (h *handler) handleShareMountStart(w http.ResponseWriter, r *http.Request, identifier string) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "挂载操作只接受 POST 请求。")
		return
	}
	detail, err := h.cfg.Shares.ShareDetail(h.requestClientInstance(r), identifier)
	if err != nil {
		h.renderShareReadError(w, r, err)
		return
	}
	serverID := strings.TrimSpace(r.PostFormValue("server_id"))
	target := shareServerByID(detail.MountableServers, serverID)
	if target == nil {
		h.renderError(w, r, http.StatusNotFound, "服务器不在可挂载范围",
			"服务器条目不在这处共享存储的可挂载范围内。")
		return
	}
	if models.NormalizeShellType(target.ShellType).IsWindows() {
		data, err := h.shareDetailData(r, detail)
		if err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "读取共享存储详情失败",
				"读取共享存储详情失败，请稍后重试。")
			return
		}
		data.ShareDetailError = "Windows 服务器不能持久挂载共享存储；盘符由每条命令执行前的会话内注入提供，不需要单独挂载。"
		h.renderPage(w, r, http.StatusBadRequest, "share-detail.tmpl", data)
		return
	}
	taskID, err := h.cfg.SharesRemoteTasks.StartShareRemoteTask(ShareRemoteTaskRequest{
		Operation: ShareRemoteOperationMount, ShareID: detail.ID, ServerID: serverID,
		Source: ShareWriteSource{RemoteAddress: remoteIP(r)},
	})
	if err != nil {
		h.logError(r, "启动共享存储挂载任务", err)
		h.renderError(w, r, http.StatusInternalServerError, "启动挂载失败",
			"启动挂载失败，请稍后重试。")
		return
	}
	http.Redirect(w, r, sharesPath+detail.ID+"/task/"+taskID, http.StatusSeeOther)
}

func (h *handler) handleShareRemoteTask(
	w http.ResponseWriter, r *http.Request, identifier, taskID string,
) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "任务页只接受 GET 请求。")
		return
	}
	detail, err := h.cfg.Shares.ShareDetail(h.requestClientInstance(r), identifier)
	if err != nil {
		h.renderShareReadError(w, r, err)
		return
	}
	view := &ShareRemoteTaskView{Share: detail}
	status, ok := h.cfg.SharesRemoteTasks.ShareRemoteTaskStatus(taskID)
	if !ok || status == nil || status.ShareID != detail.ID {
		view.Lost = true
		view.RestartCheck = true
	} else {
		view.Task = status
		view.PollPath = sharesPath + detail.ID + "/task/" + status.ID
		if status.Operation == ShareRemoteOperationMount && status.ServerID != "" {
			view.RestartMount = true
			view.RestartServerID = status.ServerID
		} else {
			view.RestartCheck = true
		}
	}
	h.renderPage(w, r, http.StatusOK, "share-task.tmpl", pageData{
		Title: "共享存储任务 · " + detail.Name, ShareRemoteTask: view,
	})
}

// handleShareLinkMountStart 是详情页「登记互通并挂上」的入口：按最近一
// 次实测能连的地址登记互通，再挂载。它仍然只使用登记网络或互通登记里
// 的地址，不会因为实测能连就绕过登记。
func (h *handler) handleShareLinkMountStart(w http.ResponseWriter, r *http.Request, identifier string) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "登记互通并挂上只接受 POST 请求。")
		return
	}
	detail, err := h.cfg.Shares.ShareDetail(h.requestClientInstance(r), identifier)
	if err != nil {
		h.renderShareReadError(w, r, err)
		return
	}
	serverID := strings.TrimSpace(r.PostFormValue("server_id"))
	target := shareServerByID(detail.MountableServers, serverID)
	if target == nil {
		h.renderError(w, r, http.StatusNotFound, "服务器不在可挂载范围",
			"服务器条目不在这处共享存储的可挂载范围内。")
		return
	}
	if models.NormalizeShellType(target.ShellType).IsWindows() {
		data, err := h.shareDetailData(r, detail)
		if err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "读取共享存储详情失败",
				"读取共享存储详情失败，请稍后重试。")
			return
		}
		data.ShareDetailError = "Windows 服务器不能持久挂载共享存储；盘符由每条命令执行前的会话内注入提供，不需要单独挂载。"
		h.renderPage(w, r, http.StatusBadRequest, "share-detail.tmpl", data)
		return
	}
	taskID, err := h.cfg.SharesRemoteTasks.StartShareRemoteTask(ShareRemoteTaskRequest{
		Operation: ShareRemoteOperationLinkMount, ShareID: detail.ID, ServerID: serverID,
		Source: ShareWriteSource{RemoteAddress: remoteIP(r)},
	})
	if err != nil {
		h.logError(r, "启动共享存储登记互通并挂载任务", err)
		h.renderError(w, r, http.StatusInternalServerError, "启动登记互通并挂载失败",
			"启动登记互通并挂载失败，请稍后重试。")
		return
	}
	http.Redirect(w, r, sharesPath+detail.ID+"/task/"+taskID, http.StatusSeeOther)
}

func shareServerByID(servers []ShareServerView, id string) *ShareServerView {
	for index := range servers {
		if servers[index].ID == id {
			return &servers[index]
		}
	}
	return nil
}

func (h *handler) handleSharesRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != sharesPath && r.URL.Path != authorizationSharesPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "共享存储列表只接受 GET 请求。")
		return
	}
	device := strings.TrimSpace(r.URL.Query().Get("device"))
	server := strings.TrimSpace(r.URL.Query().Get("server"))
	rows, err := h.cfg.Shares.ListShares(h.requestClientInstance(r), device, server)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取共享存储列表失败", "读取共享存储列表失败，请稍后重试。")
		return
	}
	deviceOptions, err := h.shareDeviceOptions(r)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取共享存储筛选条件失败", "读取共享存储筛选条件失败，请稍后重试。")
		return
	}
	serverOptions, err := h.cfg.Servers.Servers(h.requestClientInstance(r))
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取服务器列表失败", "读取服务器列表失败，请稍后重试。")
		return
	}
	sort.SliceStable(serverOptions, func(i, j int) bool { return serverOptions[i].Name < serverOptions[j].Name })
	cards := make([]authorizationShareCard, 0, len(rows))
	missingOnly := r.URL.Query().Get("missing_note") == "1"
	for _, row := range rows {
		if missingOnly && strings.TrimSpace(row.Note) != "" {
			continue
		}
		cards = append(cards, authorizationShareCard{
			Share:       row,
			ClientCount: h.authorizationClientsForServers(shareServerRefs(row.MountableServers)),
		})
	}
	h.renderPage(w, r, http.StatusOK, "shares.tmpl", pageData{
		Title: "共享存储", Shares: rows,
		ShareFilterDevice: device, ShareFilterServer: server,
		ShareDeviceOptions: deviceOptions, ShareServerOptions: serverOptions,
		Authorization: &authorizationPage{
			Subpage: "shares", Shares: cards, DeviceFilter: device, ServerFilter: server,
			DeviceOptions: deviceOptions, ServerOptions: serverOptions,
			MissingShareCount: h.missingShareNoteCount(),
		},
	})
}

// shareDeviceOptions 汇总全部共享存储的网络硬盘名，作为筛选下拉的去重
// 选项；不依赖拓扑来源，客户端快照同样可用。
func (h *handler) shareDeviceOptions(r *http.Request) ([]string, error) {
	rows, err := h.cfg.Shares.ListShares(h.requestClientInstance(r), "", "")
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(rows))
	options := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.DeviceName == "" || seen[row.DeviceName] {
			continue
		}
		seen[row.DeviceName] = true
		options = append(options, row.DeviceName)
	}
	sort.Strings(options)
	return options, nil
}

func (h *handler) handleShareDetail(w http.ResponseWriter, r *http.Request, identifier string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if !h.caps.CanManageShares {
			h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
			return
		}
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "共享存储详情只接受 GET 请求。")
		return
	}
	detail, err := h.cfg.Shares.ShareDetail(h.requestClientInstance(r), identifier)
	if err != nil {
		h.renderShareReadError(w, r, err)
		return
	}
	data, err := h.shareDetailData(r, detail)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取可挂载范围失败",
			"读取可挂载范围失败，请稍后重试。")
		return
	}
	h.renderPage(w, r, http.StatusOK, "share-detail.tmpl", data)
}

// shareDetailData 组装详情页数据；可写角色还组装可挂载范围勾选清单。
func (h *handler) shareDetailData(r *http.Request, detail *ShareRow) (pageData, error) {
	data := pageData{
		Title: "共享存储 " + detail.Name, ShareDetail: detail,
		ShareDetailSaved:               r.URL.Query().Get("saved") == "1",
		ShareDetailNotice:              shareSavedNotice(r, detail),
		ShareRemoteOperationsAvailable: h.shareRemoteTasksAvailable(),
	}
	h.decorateShareServerStatuses(detail)
	if h.caps.CanManageShares && h.cfg.Secrets != nil && h.cfg.SecretsWriter != nil {
		scope, err := h.shareAuthorizationView(detail)
		if err != nil {
			return data, err
		}
		data.ShareAuthorization = scope
	}
	if h.caps.CanUnmountShares {
		data.ShareUnmountEntries = shareUnmountEntries(detail)
	}
	if h.caps.CanRevokeShares {
		data.ShareRevokeEntries = shareRevokeEntries(detail)
		data.ShareOutOfScopeRevokeEntries = h.shareOutOfScopeRevokeEntries(r, detail)
	}
	if h.caps.CanReselectShares {
		data.ShareReselectEntries = shareReselectEntries(detail)
	}
	data.Authorization = h.authorizationShareDetail(detail)
	return data, nil
}

// decorateShareServerStatuses 把最近一次现场检查结论和对 AI 的一句话补到
// 每台服务器上。检查结果只在当前 Web UI 进程内存里，进程重启后显示「未检
// 查」。
func (h *handler) decorateShareServerStatuses(detail *ShareRow) {
	var latest []ShareCheckResult
	if h.cfg.ShareLatestChecks != nil {
		latest, _ = h.cfg.ShareLatestChecks.LatestShareCheck(detail.ID)
	}
	var latestReach []ShareReachServerResult
	if h.cfg.ShareLatestReach != nil {
		latestReach, _ = h.cfg.ShareLatestReach.LatestShareReach(detail.ID)
	}
	reachByID := make(map[string]ShareReachServerResult, len(latestReach))
	for _, result := range latestReach {
		reachByID[result.ServerID] = result
	}
	for index := range detail.MountableServers {
		server := &detail.MountableServers[index]
		server.CheckStatus = shareLatestCheckStatus(latest, server.ID)
		if reach, ok := reachByID[server.ID]; ok {
			server.ReachConclusion = ShareReachServerText(reach)
			server.ReachCheckedAt = formatReachCheckedAt(reach.CheckedAt)
			server.ReachCanRegisterLink = reach.Outcome == ShareReachOutcomeReachable &&
				server.Route == RouteNoneCode
		}
		if models.NormalizeShellType(server.ShellType).IsWindows() {
			server.MountPrompt = "在 " + server.Name + " 上直接使用 " + server.MountPoint + " 盘访问 " + detail.Name + " 共享存储。"
			continue
		}
		server.MountPrompt = "帮我把 " + detail.Name + " 共享存储挂到 " + server.Name +
			"，位置是 " + server.MountPoint + "。"
	}
}

// RouteNoneCode is the no-known-route code shared with the view layer.
const RouteNoneCode = "none"

// authorizationShareDetail 把共享存储详情组装成授权子页数据；挂载任务、
// 撤销与残留入口仍由原有分区渲染。
func (h *handler) authorizationShareDetail(detail *ShareRow) *authorizationPage {
	servers := shareServerRefs(detail.MountableServers)
	canAdjust := h.caps.CanManageShares && h.cfg.SecretsWriter != nil && h.cfg.Secrets != nil
	selectionPath := ""
	if canAdjust {
		selectionPath = authorizationSharesPath + "/" + detail.ID + authorizationServersSuffix
	}
	return &authorizationPage{
		Subpage: "shares",
		Detail: &authorizationDetail{
			Kind: authorizationResourceKindSharedStore, KindLabel: "共享存储", ID: detail.ID,
			Name: detail.Name, Note: detail.Note, Servers: servers,
			Clients: h.authorizationClientAccess(servers), SelectionPath: selectionPath, CanAdjust: canAdjust,
			Fields: []authorizationField{
				{Label: "网络硬盘地址", Value: detail.DeviceName},
				{Label: "登录用户名", Value: detail.MountUser},
				{Label: "密码保存在", Value: detail.PasswordSecret, Href: authorizationSecretsPath + "/" + detail.PasswordSecretID},
				{Label: "Windows 上的盘符", Value: detail.Drive + ":"},
			},
		},
	}
}

// shareAuthorizationView 读取全部服务器条目与挂载密码对应的密码与密钥的当前授权，
// 组装成按服务器条目展示的勾选清单；差异计算仍由密码与密钥授权模块负责。
func (h *handler) shareAuthorizationView(share *ShareRow) (*ShareAuthorizationView, error) {
	secrets, err := h.cfg.Secrets.ListSecrets("", "", "")
	if err != nil {
		return nil, err
	}
	secret, ok := FindSecretRow(secrets, share.PasswordSecret)
	if !ok {
		return nil, &SecretNotFoundError{Identifier: share.PasswordSecret}
	}
	servers, err := h.cfg.Servers.Servers("")
	if err != nil {
		return nil, err
	}
	sort.SliceStable(servers, func(i, j int) bool { return servers[i].Name < servers[j].Name })
	allowed := secretAllowedServerSet(secret)
	scope := &ShareAuthorizationView{SecretID: secret.ID}
	for _, server := range servers {
		detail, err := h.cfg.Servers.ServerDetail("", server.ID)
		if err != nil {
			return nil, err
		}
		choice := ShareAuthorizationChoice{
			ID: server.ID, Name: server.Name, DeviceName: detail.DeviceName,
			ShellType: detail.Shell, Checked: allowed[server.Name],
		}
		scope.Servers = append(scope.Servers, choice)
	}
	markShareSameDeviceGroups(scope.Servers)
	return scope, nil
}

// markShareSameDeviceGroups 标出同设备还有其他服务器条目的行；页面脚本
// 再按当前勾选状态决定是否显示提示。文件权限由整个设备共享，不能按登
// 录用户隔离。
func markShareSameDeviceGroups(servers []ShareAuthorizationChoice) {
	for index := range servers {
		if servers[index].DeviceName == "" {
			continue
		}
		for otherIndex := range servers {
			if otherIndex != index && servers[otherIndex].DeviceName == servers[index].DeviceName {
				servers[index].SharesDeviceWithOtherEntries = true
				break
			}
		}
	}
}

// shareSavedNotice 保留给旧调用路径；保存提示由模板统一渲染，避免同一句
// 话显示两遍。
func shareSavedNotice(r *http.Request, detail *ShareRow) string {
	return ""
}

func (h *handler) renderShareReadError(w http.ResponseWriter, r *http.Request, err error) {
	var missing *ShareNotFoundError
	if errors.As(err, &missing) {
		h.renderError(w, r, http.StatusNotFound, "共享存储不存在", err.Error())
		return
	}
	h.renderError(w, r, http.StatusInternalServerError, "读取共享存储详情失败", "读取共享存储详情失败，请稍后重试。")
}

// shareFormView 是新增共享存储表单的展示数据；Directories 保持「用途=子
// 路径」逐行文本，与命令行 --dir 参数一一对应。
type shareFormView struct {
	Name            string
	Address         string
	Device          string
	User            string
	Password        string
	PasswordSecret  string
	Drive           string
	Directories     string
	Note            string
	DeviceOptions   []string
	PasswordSecrets []SharePasswordChoice
	Servers         []AssistantServerChoice
	Error           string
	NeedsReverify   bool
	ReverifyPath    string
	// Reach 是最近一次连通检查结果；保存被拦截时也放在这里。
	Reach *ShareReachView
	// ReachNotice 是整表提交检查后的固定说明：密码不会保存，需要重填。
	ReachNotice string
}

func (h *handler) handleShareNew(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != sharesNewPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		form := shareNewFormFromQuery(r)
		form, err := h.decorateShareForm(r, form, r.URL.Query()["server"])
		if err != nil {
			h.renderError(w, r, http.StatusInternalServerError, "读取共享存储表单失败",
				"读取服务器、设备或已保存密码失败，请稍后重试。")
			return
		}
		if r.URL.Query().Get("resume") == "1" && h.cfg.Role == RoleServer {
			form.NeedsReverify = !h.recentlyVerified(h.currentSession(r))
			form.ReverifyPath = reverifyPath(shareNewResumePath(form))
		}
		h.renderPage(w, r, http.StatusOK, "share-form.tmpl", pageData{
			Title: "登记共享存储", ShareForm: form,
		})
	case http.MethodPost:
		h.handleShareNewPost(w, r)
	default:
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "新增共享存储页只接受 GET 与 POST 请求。")
	}
}

func (h *handler) handleShareNewPost(w http.ResponseWriter, r *http.Request) {
	form := shareAddFormFromRequest(r)
	form.Address, form.Name = splitShareAddressInput(form.Address, form.Name)
	form, err := h.decorateShareForm(r, form, r.PostForm["server"])
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取共享存储表单失败",
			"读取服务器、设备或已保存密码失败，请稍后重试。")
		return
	}
	if h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
		http.Redirect(w, r, reverifyPath(shareNewResumePath(form)), http.StatusSeeOther)
		return
	}
	var added *ShareRow
	var reach []ShareReachServerResult
	if r.PostFormValue("setup") == "1" {
		serverIDs := formServerIDs(form.Servers, r.PostForm["server"])
		reachableOnly := r.PostFormValue("reachable_only") == "1"
		forceSave := r.PostFormValue("force_save") == "1"
		if h.cfg.SharesReachCheck != nil {
			checkCtx, cancel := context.WithTimeout(r.Context(), shareReachCheckTotalTimeout)
			reach, err = h.cfg.SharesReachCheck.CheckShareReach(checkCtx, ShareReachForm{
				Address: form.Address, Device: form.Device, ServerIDs: serverIDs,
			})
			cancel()
			if err != nil {
				h.logError(r, "保存前检查共享存储连通", err)
				form.Error = "保存前检查能不能连上失败，请稍后重试；也可以先保存再在详情页检查。"
				h.renderPage(w, r, http.StatusInternalServerError, "share-form.tmpl", pageData{
					Title: "新增共享存储", ShareForm: form,
				})
				return
			}
			view := shareReachView(reach)
			if view.Blocked && !forceSave && !reachableOnly {
				form.Reach = view
				form.Error = "有服务器连不上网络硬盘，确认后再保存。"
				form.ReachNotice = "保存被拦下。密码不会回显；选择「仍然保存」或「只给能连上的服务器用」前，请重新输入密码。"
				h.renderPage(w, r, http.StatusBadRequest, "share-form.tmpl", pageData{
					Title: "新增共享存储", ShareForm: form,
				})
				return
			}
			if reachableOnly {
				// 只保留实测能连上的服务器与没法检查的服务器（后者不
				// 拦保存，仍按原目标集合保留）。
				reachable := reachableServerIDs(serverIDs, reach)
				unchecked := uncheckedServerIDs(serverIDs, reach)
				serverIDs = dedupeServerIDs(append(append([]string{}, reachable...), unchecked...))
				if len(serverIDs) == 0 {
					form.Error = "没有实测能连上网络硬盘的服务器，不能按「只给能连上的服务器用」保存。"
					form.Reach = view
					h.renderPage(w, r, http.StatusBadRequest, "share-form.tmpl", pageData{
						Title: "新增共享存储", ShareForm: form,
					})
					return
				}
			}
		}
		added, err = h.cfg.SharesWriter.AddShareSetup(ShareSetupForm{
			Name: form.Name, Address: form.Address, Device: form.Device,
			User: form.User, Password: []byte(form.Password),
			PasswordSecret: form.PasswordSecret, Drive: form.Drive,
			Directories: shareDirectoryLines(form.Directories), Note: form.Note,
			ServerIDs: serverIDs,
		}, reach, ShareWriteSource{RemoteAddress: remoteIP(r)})
	} else {
		added, err = h.cfg.SharesWriter.AddShare(ShareAddForm{
			Name: form.Name, Device: form.Device, User: form.User,
			PasswordSecret: form.PasswordSecret, Drive: form.Drive,
			Directories: shareDirectoryLines(form.Directories), Note: form.Note,
		}, ShareWriteSource{RemoteAddress: remoteIP(r)})
	}
	if err != nil {
		if message, ok := shareFormMessage(err); ok {
			form.Error = message
			h.renderPage(w, r, http.StatusBadRequest, "share-form.tmpl", pageData{
				Title: "新增共享存储", ShareForm: form,
			})
			return
		}
		h.renderError(w, r, http.StatusInternalServerError, "新增共享存储失败", "新增共享存储失败，请稍后重试。")
		return
	}
	h.recordShareReach(added.ID, reach)
	http.Redirect(w, r, sharesPath+added.ID+"?saved=1", http.StatusSeeOther)
}

// shareReachCheckTotalTimeout 是保存前连通检查的总等待上限。
const shareReachCheckTotalTimeout = 20 * time.Second

// shareReachView converts raw check results into the page view, marking the
// blocked state and server lists.
func shareReachView(results []ShareReachServerResult) *ShareReachView {
	view := &ShareReachView{
		Results: results, CheckedAt: time.Now().Format("2006-01-02 15:04"),
		Advice: ShareReachAdvice(results),
	}
	for _, result := range results {
		switch result.Outcome {
		case ShareReachOutcomeUnreachable:
			view.Blocked = true
			view.UnreachableServers = append(view.UnreachableServers, result.ServerName)
		case ShareReachOutcomeUnchecked:
			view.UncheckedServers = append(view.UncheckedServers, result.ServerName)
		}
	}
	return view
}

// recordShareReach 把刚做过的连通检查记进进程内存，供之后的详情页使用。
func (h *handler) recordShareReach(shareID string, results []ShareReachServerResult) {
	if shareID == "" || len(results) == 0 {
		return
	}
	if recorder, ok := h.cfg.ShareLatestReach.(ShareReachRecorder); ok {
		recorder.RecordShareReach(shareID, results)
		return
	}
	if recorder, ok := h.cfg.SharesRemoteTasks.(ShareReachRecorder); ok {
		recorder.RecordShareReach(shareID, results)
	}
}

// formatReachCheckedAt 把检查时间写成页面上的「年-月-日 时:分」。
func formatReachCheckedAt(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return value
	}
	return parsed.Local().Format("2006-01-02 15:04")
}

// reachableServerIDs filters submitted server IDs down to measured-reachable
// ones.
func reachableServerIDs(submitted []string, results []ShareReachServerResult) []string {
	reachable := make(map[string]bool, len(results))
	for _, result := range results {
		if result.Outcome == ShareReachOutcomeReachable {
			reachable[result.ServerID] = true
		}
	}
	out := make([]string, 0, len(submitted))
	for _, id := range submitted {
		if reachable[id] {
			out = append(out, id)
		}
	}
	return out
}

// uncheckedServerIDs returns submitted servers whose check could not run.
func uncheckedServerIDs(submitted []string, results []ShareReachServerResult) []string {
	unchecked := make(map[string]bool, len(results))
	for _, result := range results {
		if result.Outcome == ShareReachOutcomeUnchecked {
			unchecked[result.ServerID] = true
		}
	}
	out := make([]string, 0, len(submitted))
	for _, id := range submitted {
		if unchecked[id] {
			out = append(out, id)
		}
	}
	return out
}

func dedupeServerIDs(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func shareNewFormFromQuery(r *http.Request) shareFormView {
	return shareFormView{
		Name:           strings.TrimSpace(r.URL.Query().Get("name")),
		Address:        strings.TrimSpace(r.URL.Query().Get("address")),
		Device:         strings.TrimSpace(r.URL.Query().Get("device")),
		User:           strings.TrimSpace(r.URL.Query().Get("user")),
		PasswordSecret: strings.TrimSpace(r.URL.Query().Get("password_secret")),
		Drive:          strings.TrimSpace(r.URL.Query().Get("drive")),
		Directories:    r.URL.Query().Get("directories"),
		Note:           r.URL.Query().Get("note"),
	}
}

func shareAddFormFromRequest(r *http.Request) shareFormView {
	_ = r.ParseForm()
	return shareFormView{
		Name: strings.TrimSpace(r.PostFormValue("name")), Device: strings.TrimSpace(r.PostFormValue("device")),
		Address:        strings.TrimSpace(r.PostFormValue("address")),
		User:           strings.TrimSpace(r.PostFormValue("user")),
		Password:       r.PostFormValue("password"),
		PasswordSecret: strings.TrimSpace(r.PostFormValue("password_secret")),
		Drive:          strings.TrimSpace(r.PostFormValue("drive")),
		Directories:    r.PostFormValue("directories"),
		Note:           r.PostFormValue("note"),
	}
}

// decorateShareForm 给共享存储表单补上服务器、设备、已保存密码与默认盘
// 符。默认盘符从 Z 往前取第一个还没被共享存储使用的字母。
func (h *handler) decorateShareForm(r *http.Request, form shareFormView, selected []string) (shareFormView, error) {
	rows, err := h.cfg.Shares.ListShares(h.requestClientInstance(r), "", "")
	if err != nil {
		return form, err
	}
	usedDrives := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.Drive != "" {
			usedDrives[row.Drive] = true
		}
	}
	if form.Drive == "" {
		for drive := 'Z'; drive >= 'D'; drive-- {
			if !usedDrives[string(drive)] {
				form.Drive = string(drive)
				break
			}
		}
	}
	if h.cfg.Topology != nil {
		topology, err := h.cfg.Topology.Topology(h.requestClientInstance(r), "")
		if err != nil {
			return form, err
		}
		for _, device := range topology.Devices {
			form.DeviceOptions = append(form.DeviceOptions, device.Name)
		}
	} else if options, err := h.shareDeviceOptions(r); err == nil {
		form.DeviceOptions = options
	}
	sort.Strings(form.DeviceOptions)
	if h.cfg.Secrets != nil {
		secrets, err := h.cfg.Secrets.ListSecrets("", "", "")
		if err != nil {
			return form, err
		}
		for _, secret := range secrets {
			form.PasswordSecrets = append(form.PasswordSecrets, SharePasswordChoice{ID: secret.ID, Name: secret.Name})
		}
	}
	selectedSet := make(map[string]bool, len(selected))
	for _, id := range selected {
		selectedSet[id] = true
	}
	servers, err := h.cfg.Servers.Servers("")
	if err != nil {
		return form, err
	}
	sort.SliceStable(servers, func(i, j int) bool { return servers[i].Name < servers[j].Name })
	for _, server := range servers {
		form.Servers = append(form.Servers, AssistantServerChoice{
			ID: server.ID, Name: server.Name, Checked: selectedSet[server.ID],
		})
	}
	return form, nil
}

func formServerIDs(servers []AssistantServerChoice, submitted []string) []string {
	valid := make(map[string]bool, len(servers))
	for _, server := range servers {
		valid[server.ID] = true
	}
	out := make([]string, 0, len(submitted))
	seen := make(map[string]bool, len(submitted))
	for _, id := range submitted {
		if !valid[id] || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// splitShareAddressInput 支持操作者把 Windows 网络路径或 smb:// 地址直接
// 粘贴到「网络硬盘的地址」里；页面脚本会即时拆分，无脚本环境由这里兜底。
func splitShareAddressInput(address, name string) (string, string) {
	address = strings.TrimSpace(address)
	name = strings.TrimSpace(name)
	if address == "" {
		return address, name
	}
	trimmed := strings.TrimPrefix(address, `\\`)
	if len(address) >= len("smb://") && strings.EqualFold(address[:len("smb://")], "smb://") {
		trimmed = address[len("smb://"):]
	}
	parts := strings.FieldsFunc(trimmed, func(r rune) bool { return r == '\\' || r == '/' })
	if len(parts) == 0 {
		return address, name
	}
	host := strings.TrimSpace(parts[0])
	if host == "" {
		return address, name
	}
	if name == "" && len(parts) > 1 {
		name = strings.TrimSpace(parts[1])
	}
	return host, name
}

func shareNewResumePath(form shareFormView) string {
	values := url.Values{
		"name": {form.Name}, "address": {form.Address}, "device": {form.Device},
		"user": {form.User}, "password_secret": {form.PasswordSecret}, "drive": {form.Drive},
		"directories": {form.Directories}, "note": {form.Note}, "resume": {"1"},
	}
	for _, server := range form.Servers {
		if server.Checked {
			values.Add("server", server.ID)
		}
	}
	return sharesNewPath + "?" + values.Encode()
}

// shareDirectoryLines 把目录约定输入拆成逐条「用途=子路径」的行；空行忽
// 略，其余内容原样交给存储层解析与校验。
func shareDirectoryLines(raw string) []string {
	parts := strings.Split(raw, "\n")
	out := make([]string, 0, len(parts))
	for _, line := range parts {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

// shareEditView 是编辑共享存储表单的展示数据；Form 保留 owner 提交或当前
// 的值，ChangeNote 与命令行 --change-note 一一对应。
type shareEditView struct {
	Detail     *ShareRow
	Form       shareFormView
	ChangeNote string
	Error      string
}

func (h *handler) handleShareEdit(w http.ResponseWriter, r *http.Request, identifier string) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		detail, err := h.cfg.Shares.ShareDetail(h.requestClientInstance(r), identifier)
		if err != nil {
			h.renderShareReadError(w, r, err)
			return
		}
		view := shareEditViewFromDetail(detail)
		h.renderPage(w, r, http.StatusOK, "share-edit.tmpl", pageData{
			Title: "编辑 " + detail.Name, ShareEdit: &view,
		})
	case http.MethodPost:
		h.handleShareEditPost(w, r, identifier)
	default:
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "编辑共享存储页只接受 GET 与 POST 请求。")
	}
}

func shareEditViewFromDetail(detail *ShareRow) shareEditView {
	return shareEditView{Detail: detail, Form: shareFormView{
		Name: detail.Name, Device: detail.DeviceName, User: detail.MountUser,
		PasswordSecret: detail.PasswordSecret, Drive: detail.Drive,
		Directories: shareDirectoryText(detail.Directories), Note: detail.Note,
	}, ChangeNote: detail.ChangeNote}
}

func shareDirectoryText(directories []ShareDirectoryView) string {
	lines := make([]string, 0, len(directories))
	for _, directory := range directories {
		lines = append(lines, directory.Purpose+"="+directory.Path)
	}
	return strings.Join(lines, "\n")
}

func (h *handler) handleShareEditPost(w http.ResponseWriter, r *http.Request, identifier string) {
	detail, err := h.cfg.Shares.ShareDetail(h.requestClientInstance(r), identifier)
	if err != nil {
		h.renderShareReadError(w, r, err)
		return
	}
	view := shareEditViewFromDetail(detail)
	view.Form = shareAddFormFromRequest(r)
	view.ChangeNote = r.PostFormValue("change_note")
	changes, changed := shareEditChanges(view.Form, view.ChangeNote, detail)
	if !changed {
		data, dataErr := h.shareDetailData(r, detail)
		if dataErr != nil {
			h.renderError(w, r, http.StatusInternalServerError, "读取共享存储详情失败",
				"读取共享存储详情失败，请稍后重试。")
			return
		}
		data.ShareDetailNotice = "没有变化，未写入数据或审计。"
		h.renderPage(w, r, http.StatusOK, "share-detail.tmpl", data)
		return
	}
	edited, err := h.cfg.SharesWriter.EditShare(identifier, changes, ShareWriteSource{RemoteAddress: remoteIP(r)})
	if err != nil {
		if message, ok := shareFormMessage(err); ok {
			view.Error = message
			h.renderPage(w, r, http.StatusBadRequest, "share-edit.tmpl", pageData{
				Title: "编辑 " + detail.Name, ShareEdit: &view,
			})
			return
		}
		h.renderError(w, r, http.StatusInternalServerError, "保存共享存储失败", "保存共享存储失败，请稍后重试。")
		return
	}
	http.Redirect(w, r, sharesPath+edited.ID+"?saved=1", http.StatusSeeOther)
}

// shareEditChanges 按命令行部分更新语义生成变更：只有与当前值不同的字
// 段进入变更；目录约定逐行解析后整体比较。
func shareEditChanges(form shareFormView, changeNote string, current *ShareRow) (ShareEditForm, bool) {
	changes := ShareEditForm{}
	changed := false
	if form.Name != current.Name {
		changes.Name = &form.Name
		changed = true
	}
	if form.Device != current.DeviceName {
		changes.Device = &form.Device
		changed = true
	}
	if form.User != current.MountUser {
		changes.User = &form.User
		changed = true
	}
	if form.PasswordSecret != current.PasswordSecret {
		changes.PasswordSecret = &form.PasswordSecret
		changed = true
	}
	if drive := strings.ToUpper(form.Drive); drive != current.Drive {
		changes.Drive = &drive
		changed = true
	}
	if directories := shareDirectoryLines(form.Directories); !sameDirectoryLines(directories, current.Directories) {
		parsed := make([]models.SharedStorageDirectory, 0, len(directories))
		for _, line := range directories {
			purpose, path, _ := strings.Cut(line, "=")
			parsed = append(parsed, models.SharedStorageDirectory{Purpose: purpose, Path: path})
		}
		changes.Directories = &parsed
		changed = true
	}
	if form.Note != current.Note {
		changes.Note = &form.Note
		changed = true
	}
	if changeNote != current.ChangeNote {
		changes.ChangeNote = &changeNote
		changed = true
	}
	return changes, changed
}

func sameDirectoryLines(lines []string, directories []ShareDirectoryView) bool {
	if len(lines) != len(directories) {
		return false
	}
	for index, line := range lines {
		purpose, path, _ := strings.Cut(line, "=")
		if purpose != directories[index].Purpose || path != directories[index].Path {
			return false
		}
	}
	return true
}

// handleShareDelete 渲染删除预览或处理确认提交。权威端要求最近 5 分钟内
// 重新输入过管理员口令；单机回环模式没有管理员口令，直接放行。
func (h *handler) handleShareDelete(w http.ResponseWriter, r *http.Request, identifier string) {
	target := sharesPath + identifier
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		detail, err := h.cfg.Shares.ShareDetail(h.requestClientInstance(r), identifier)
		if err != nil {
			h.renderShareReadError(w, r, err)
			return
		}
		h.renderPage(w, r, http.StatusOK, "share-delete.tmpl", pageData{
			Title: "删除 " + detail.Name, ShareDeletePreview: detail,
		})
	case http.MethodPost:
		if h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
			http.Redirect(w, r, reverifyPath(target+"/delete"), http.StatusSeeOther)
			return
		}
		if err := h.cfg.SharesWriter.DeleteShare(
			identifier, ShareWriteSource{RemoteAddress: remoteIP(r)},
		); err != nil {
			var missing *ShareNotFoundError
			if errors.As(err, &missing) {
				h.renderShareReadError(w, r, err)
				return
			}
			if message, ok := shareFormMessage(err); ok {
				h.renderError(w, r, http.StatusBadRequest, "删除共享存储失败", message)
				return
			}
			h.renderError(w, r, http.StatusInternalServerError, "删除共享存储失败", "删除共享存储失败，请稍后重试。")
			return
		}
		http.Redirect(w, r, sharesPath, http.StatusSeeOther)
	default:
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "删除共享存储页只接受 GET 与 POST 请求。")
	}
}
