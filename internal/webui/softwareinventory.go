package webui

import (
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// SoftwareInventoryPort 是页面上展示的一个监听端口。
type SoftwareInventoryPort struct {
	Address       string
	Port          int
	Protocol      string
	ExposureLabel string
}

// AccessLabel 把采集到的暴露级别换成普通人能直接看懂的说法。
func (p SoftwareInventoryPort) AccessLabel() string {
	switch p.ExposureLabel {
	case "监听所有地址":
		return "谁都能连"
	case "仅本机":
		return "只有本机能连"
	case "监听特定地址":
		return "只有指定地址能连"
	default:
		return p.ExposureLabel
	}
}

// SoftwareInventoryItem 是软件清单页的一条软件条目。版本与标识原样保留；
// 实测条目带采集时间，声明条目带确认时间。
type SoftwareInventoryItem struct {
	// CategoryCode 是页面分组与搜索折叠共用的展示类别稳定代号。
	CategoryCode  string
	CategoryLabel string
	// ItemCategoryCode 是原始软件类别的稳定代号（如 container、
	// container_image、unidentified_process）。模板按它区分条目形态，
	// 不用中文文案反推类别。
	ItemCategoryCode string
	// SearchCategoryLabel 是全局搜索默认视图的类别文案；操作系统条目与
	// 内核条目在同一页合成「操作系统与内核」。
	SearchCategoryLabel string
	Name                string
	Version             string
	PackageURL          string
	CPE                 string
	Source              string
	CollectedAt         *time.Time
	ConfirmedAt         *time.Time
	ListeningPorts      []SoftwareInventoryPort
	BelongsTo           string
	Note                string
	Architecture        string
	// ContainerName 是容器条目里的容器名；容器镜像条目与旧版采集结
	// 果没有这个值，模板按空值隐藏。
	ContainerName string
	// ImagePullabilityLabel 是镜像能否从公开仓库拉取的中文显示名；
	// 采集结果没有判定时代号为空，这里也保持空字符串。
	ImagePullabilityLabel string
	ContainerTag          string
	ContainerDigest       string
	ContainerRunning      bool
	// ProcessName、ExecutablePath 与 ProcessID 是未识别进程条目的进
	// 程可得信息；采集时看不到的字段为空。
	ProcessName    string
	ExecutablePath string
	ProcessID      int
	// MissingVersion 表示这条条目拿不到版本号，页面要显示缺版本标记。
	MissingVersion bool
}

// SoftwareInventoryGroup 是设备清单页的一个类别分组。系统包默认只带数
// 量；条目仍由服务器渲染，浏览器展开后即可看到全部。
type SoftwareInventoryGroup struct {
	CategoryCode       string
	CategoryLabel      string
	Items              []SoftwareInventoryItem
	SystemPackageCount int
	SystemPackages     bool
}

// SoftwareInventoryStatus 是一台设备的采集状态。
type SoftwareInventoryStatus struct {
	Managed bool
	// Collector 是客户端实例执行者的设备码编号；空串表示权威端执行
	// 采集。高级区用它区分当前选择。
	Collector            string
	CollectorName        string
	CollectorLabel       string
	PreferredServerEntry string
	ServerEntry          string
	LastSuccessAt        *time.Time
	LastFailureAt        *time.Time
	LastFailureReason    string
	Incomplete           bool
	NeverCollected       bool
	Stale                bool
	PendingImmediate     bool
	// UnusedImageCount 是设备上不再被任何容器使用的镜像数量；第 2 版
	// 采集结果没有这个值，数量为零时不显示。
	UnusedImageCount int
	// PendingSecurityUpdatesLabel 是待装安全更新数量的显示文本，带缓存
	// 时间；没有包管理器或缓存不可读时为「未知」；不采集待装安全更新的系统
	// （Windows、macOS）为空，页面不显示这一行。
	PendingSecurityUpdatesLabel string
}

// SoftwareInventoryChange 是一条变化历史。
type SoftwareInventoryChange struct {
	OccurredAt    time.Time
	KindLabel     string
	CategoryLabel string
	Name          string
	OldValue      string
	NewValue      string
}

// SoftwareInventoryChangeGroup 是同一次采集写入的一组变化。采集时同一
// 事务里的行使用同一个时间，页面按这个时间合并展示。
type SoftwareInventoryChangeGroup struct {
	OccurredAt time.Time
	Summary    string
	Changes    []SoftwareInventoryChange
}

// SoftwareInventoryDevice 是一台设备的完整页面数据。
type SoftwareInventoryDevice struct {
	Name   string
	Status SoftwareInventoryStatus
	// Summary 与首页设备卡片使用同一套摘要与状态口径。
	Summary SoftwareInventoryDeviceSummary
	Groups  []SoftwareInventoryGroup
	// CommonGroups 是详情页的常用软件；PortItems 是对外开放端口；AllGroups
	// 是底部全部软件；这三项由 prepareSoftwareInventoryDevice 从 Groups 派生。
	CommonGroups            []SoftwareInventoryGroup
	PortItems               []SoftwareInventoryItem
	AllGroups               []SoftwareInventoryGroup
	FilteredAllGroups       []SoftwareInventoryGroup
	AllSoftwareFilter       string
	UnknownProcessPortCount int
	HistoryGroups           []SoftwareInventoryChangeGroup
	// Advanced 是底部默认折叠的高级采集设置数据；不受管设备为空。
	Advanced SoftwareInventoryDeviceAdvanced
	History  []SoftwareInventoryChange
}

// SoftwareInventoryDeviceServerEntry 是设备详情高级区里一台可用来采集的
// 服务器条目。
type SoftwareInventoryDeviceServerEntry struct {
	Name        string
	SudoEnabled bool
}

// SoftwareInventoryDeviceAdvanced 是设备详情底部高级采集设置的展示数
// 据：可切换的采集执行者与这台设备的采集用服务器条目。
type SoftwareInventoryDeviceAdvanced struct {
	ClientInstances []SoftwareInventoryClientInstance
	ServerEntries   []SoftwareInventoryDeviceServerEntry
}

// SoftwareInventoryDeviceSummary 是软件清单首页的一台设备。
type SoftwareInventoryDeviceSummary struct {
	Name                     string
	SystemName               string
	SystemVersion            string
	KernelName               string
	KernelVersion            string
	ImportantSoftwareCount   int
	AllSoftwareCount         int
	UnidentifiedProcessCount int
	Status                   SoftwareInventoryStatus
	StatusLabels             []string
}

// SoftwareInventoryFilter 是设备清单、全局搜索与导出共享的读取条件。空
// 值表示不限制；地点使用完整路径，网络使用名称。Device 只用于单台设备
// 导出；设备清单与全局搜索不解析它。
type SoftwareInventoryFilter struct {
	Device       string
	Name         string
	ExactVersion string
	Site         string
	Network      string
}

// SoftwareInventorySearchDevice 是全局搜索结果里的一台设备。Rows 保持全
// 部匹配条目，模板把系统包放入默认折叠区域。
type SoftwareInventorySearchDevice struct {
	DeviceName         string
	Rows               []SoftwareInventorySearchRow
	SystemPackageCount int
}

// SoftwareInventoryOption 是首页筛选的一个可选项。Value 使用领域查询接
// 受的地点完整路径或网络名称。
type SoftwareInventoryOption struct {
	Value    string
	Label    string
	Selected bool
}

// SoftwareInventoryPageView 是设备优先首页的全部页面数据。设备列表与搜索
// 结果共享同一组条件，保证两组结果的地点与网络口径一致。
type SoftwareInventoryPageView struct {
	Filter              SoftwareInventoryFilter
	DailyCollectionTime string
	ScheduleNotice      string
	ScheduleError       string
	// Round 是进行中或最近一轮采集的入口数据；读取失败时静默省略，不影
	// 响首页其余内容。
	Round               *SoftwareInventoryRoundView
	SiteOptions         []SoftwareInventoryOption
	NetworkOptions      []SoftwareInventoryOption
	Devices             []SoftwareInventoryDeviceSummary
	SearchDevices       []SoftwareInventorySearchDevice
	HasSearch           bool
	SearchMatchCount    int
	NeverCollectedCount int
	SearchEmptyText     string
	AutoCollectionText  string
}

// SoftwareInventorySearchRow 是跨设备搜索结果中的一行。
type SoftwareInventorySearchRow struct {
	DeviceName string
	Item       SoftwareInventoryItem
}

// SoftwareInventoryWriteSource 描述软件清单写请求来源，适配层写审计时使用。
type SoftwareInventoryWriteSource struct {
	RemoteAddress string
}

// SoftwareInventoryDeviceNotFoundError 表示请求的设备不存在或不可见。
type SoftwareInventoryDeviceNotFoundError struct {
	DeviceName string
}

func (e *SoftwareInventoryDeviceNotFoundError) Error() string {
	return "设备 " + e.DeviceName + " 不存在或不可见"
}

// SoftwareInventoryRoundView 是采集轮次进度页与首页入口的展示数据。
type SoftwareInventoryRoundView struct {
	StartedAt time.Time
	// Running 表示本机执行的设备仍在采集中。
	Running bool
	// Refreshing 表示进度页需要定时刷新：仍在采集或仍有等待客户端实例
	// 结果的设备；模板据此输出自动刷新属性。
	Refreshing bool
	// SummaryText 是顶部汇总，例如「已完成 12/17 台，成功 11 台，等待
	// 客户端实例 1 台，失败 1 台」。
	SummaryText string
	// StatusText 是整轮状态：「采集进行中」/「本机采集已完成，等待客户
	// 端实例回传结果」/「采集已完成」。
	StatusText string
	// ScopeText 是采集范围说明；只有单台轮次非空，例如「本轮只采集设
	// 备 工作站」。
	ScopeText string
	Devices   []SoftwareInventoryRoundDeviceView
}

// SoftwareInventoryRoundDeviceView 是采集轮次里一台设备的展示数据，
// StatusText 是中文整句（排队中 / 采集中 / 成功，共 N 条 / 已登记等待客
// 户端实例执行 / 失败，原因）。
type SoftwareInventoryRoundDeviceView struct {
	DeviceName string
	StatusText string
}

// SoftwareInventoryFormError 表示软件清单表单提交内容校验失败，Message 可
// 直接展示给 owner。
type SoftwareInventoryFormError struct {
	Message string
}

func (e *SoftwareInventoryFormError) Error() string { return e.Message }

func softwareInventoryFormMessage(err error) (string, bool) {
	var formErr *SoftwareInventoryFormError
	if errors.As(err, &formErr) {
		message := formErr.Message
		replacements := []struct{ old, new string }{
			{"不能把它登记为这台设备的采集执行者", "不能让这台电脑负责这台设备的自动查"},
			{"客户端实例", "电脑"},
			{"profile", "权限分组"},
			{"采集执行者", "负责自动查的电脑"},
			{"服务器条目", "服务器登录信息"},
			{"活动设备码", "已加入的电脑"},
		}
		for _, replacement := range replacements {
			message = strings.ReplaceAll(message, replacement.old, replacement.new)
		}
		return message, true
	}
	return "", false
}

// SoftwareInventorySource 是软件清单页读取与立即采集的唯一入口。单机与
// 权威端由软件清单领域模块适配；客户端不提供。
type SoftwareInventorySource interface {
	SoftwareInventoryDevices(filter SoftwareInventoryFilter) ([]SoftwareInventoryDeviceSummary, error)
	SoftwareInventoryDevice(deviceName string) (*SoftwareInventoryDevice, error)
	SearchSoftwareInventory(filter SoftwareInventoryFilter) ([]SoftwareInventorySearchDevice, error)
	ExportSoftwareInventoryCSV(filter SoftwareInventoryFilter) ([]byte, error)
	SoftwareInventoryTodos() (SoftwareInventoryTodos, error)
	SetSoftwareInventoryCollector(
		form SoftwareInventoryCollectorForm,
		source SoftwareInventoryWriteSource,
	) error
	SetSoftwareInventorySudo(
		server string, enabled bool, source SoftwareInventoryWriteSource,
	) error
	SoftwareInventoryDailyTime() (string, error)
	SetSoftwareInventoryDailyTime(value string, source SoftwareInventoryWriteSource) error
	// StartSoftwareInventoryCollectionRound 发起（或在轮次进行中时复用）
	// 一轮立即采集：deviceName 空 = 全部可见受管设备，非空 = 只含这台设
	// 备（设备不存在或不可见返回 SoftwareInventoryDeviceNotFoundError）；
	// 轮次在权威端后台执行，不随本次请求结束。
	StartSoftwareInventoryCollectionRound(deviceName string, source SoftwareInventoryWriteSource) error
	// SoftwareInventoryRound 返回进行中或最近一轮的展示数据；nil 表示没
	// 有轮次。
	SoftwareInventoryRound() (*SoftwareInventoryRoundView, error)
}

// registerSoftwareInventoryRoutes 注册软件清单页路由。客户端不注册任何
// 软件清单地址。
func (h *handler) registerSoftwareInventoryRoutes() {
	if h.cfg.Role == RoleClient || h.cfg.SoftwareInventory == nil {
		return
	}
	h.mux.HandleFunc("/ui/software-inventory/", h.requireSession(h.handleSoftwareInventory))
}

// handleSoftwareInventory 按路径分发软件清单页面与立即采集表单。
func (h *handler) handleSoftwareInventory(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/ui/software-inventory/":
		h.handleSoftwareInventoryRoot(w, r)
	case "/ui/software-inventory/devices":
		h.handleSoftwareInventoryDevice(w, r)
	case "/ui/software-inventory/devices/collector":
		h.handleSoftwareInventoryDeviceCollector(w, r)
	case "/ui/software-inventory/devices/sudo":
		h.handleSoftwareInventoryDeviceSudo(w, r)
	case "/ui/software-inventory/search":
		h.handleSoftwareInventorySearch(w, r)
	case "/ui/software-inventory/export":
		h.handleSoftwareInventoryExport(w, r)
	case "/ui/software-inventory/collect":
		h.handleSoftwareInventoryCollect(w, r)
	case "/ui/software-inventory/round":
		h.handleSoftwareInventoryRound(w, r)
	case "/ui/software-inventory/schedule":
		h.handleSoftwareInventorySchedule(w, r)
	case "/ui/software-inventory/collect-all":
		h.handleSoftwareInventoryCollectAll(w, r)
	default:
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
	}
}

// handleSoftwareInventoryExport 导出平铺 CSV 总表。网址带 device 时只导出
// 这台设备；否则带上首页当前的软件名、精确版本、地点与网络条件。下载
// 链接不改变当前页面，筛选状态由首页网址继续保留。
func (h *handler) handleSoftwareInventoryExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "软件清单导出只接受 GET 请求。")
		return
	}
	filter := softwareInventoryFilterFromQuery(r)
	filename := "software-inventory.csv"
	if deviceName := strings.TrimSpace(r.URL.Query().Get("device")); deviceName != "" {
		filter = SoftwareInventoryFilter{Device: deviceName}
		filename = "software-inventory-device.csv"
	}
	blob, err := h.cfg.SoftwareInventory.ExportSoftwareInventoryCSV(filter)
	if err != nil {
		var missing *SoftwareInventoryDeviceNotFoundError
		if errors.As(err, &missing) {
			h.renderError(w, r, http.StatusNotFound, "设备不存在", missing.Error())
			return
		}
		h.renderError(w, r, http.StatusInternalServerError, "导出软件清单失败", "导出软件清单失败，请稍后重试。")
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(blob)
}

// handleSoftwareInventorySchedule 保存全局每天采集时间。调度服务与客户端
// 分派都在下一次读取设置时使用新时间，不需要重启权威端。
func (h *handler) handleSoftwareInventorySchedule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "保存自动检查时间只接受 POST 请求。")
		return
	}
	value := strings.TrimSpace(r.PostFormValue("daily_time"))
	if err := h.cfg.SoftwareInventory.SetSoftwareInventoryDailyTime(
		value, SoftwareInventoryWriteSource{RemoteAddress: remoteIP(r)},
	); err != nil {
		var formErr *SoftwareInventoryFormError
		if errors.As(err, &formErr) {
			http.Redirect(w, r, "/ui/software-inventory/?schedule=error", http.StatusSeeOther)
			return
		}
		h.renderError(w, r, http.StatusInternalServerError, "保存自动检查时间失败", "保存自动检查时间失败，请稍后重试。")
		return
	}
	http.Redirect(w, r, "/ui/software-inventory/?schedule=saved", http.StatusSeeOther)
}

// handleSoftwareInventoryCollectAll 处理「立即全部采集」：发起一轮后台
// 采集轮次（有轮次进行中时复用它）并立即重定向到进度页，采集不随本次请
// 求结束而中断。
func (h *handler) handleSoftwareInventoryCollectAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "全部查一遍只接受 POST 请求。")
		return
	}
	if err := h.cfg.SoftwareInventory.StartSoftwareInventoryCollectionRound(
		"", SoftwareInventoryWriteSource{RemoteAddress: remoteIP(r)},
	); err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "全部查一遍失败", "全部查一遍失败，请稍后重试。")
		return
	}
	http.Redirect(w, r, "/ui/software-inventory/round", http.StatusSeeOther)
}

// handleSoftwareInventoryRound 渲染采集轮次进度页：逐台显示排队 / 采集中
// / 成功（条目数）/ 已登记等待客户端实例执行 / 失败（原因），顶部是整轮
// 状态与汇总；进行中输出每 2 秒自动刷新属性，结束且无等待设备后自然停
// 止。没有轮次时同一页面显示提示。
func (h *handler) handleSoftwareInventoryRound(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "采集进度页只接受 GET 请求。")
		return
	}
	view, err := h.cfg.SoftwareInventory.SoftwareInventoryRound()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取采集进度失败", "读取采集进度失败，请稍后重试。")
		return
	}
	h.renderPage(w, r, http.StatusOK, "softwareinventory-round.tmpl", pageData{
		Title: "检查进度", SoftwareInventoryRound: view,
	})
}

// handleSoftwareInventoryCollect 处理设备页的单台「立即采集」：发起只含
// 这一台设备的后台采集轮次（有轮次进行中时复用它）并立即重定向到进度
// 页，采集不随本次请求结束而中断。
func (h *handler) handleSoftwareInventoryCollect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "现在查只接受 POST 请求。")
		return
	}
	deviceName := strings.TrimSpace(r.URL.Query().Get("device"))
	if deviceName == "" {
		h.renderError(w, r, http.StatusBadRequest, "缺少设备名", "现在查请求缺少设备名。")
		return
	}
	if err := h.cfg.SoftwareInventory.StartSoftwareInventoryCollectionRound(
		deviceName, SoftwareInventoryWriteSource{RemoteAddress: remoteIP(r)},
	); err != nil {
		var missing *SoftwareInventoryDeviceNotFoundError
		if errors.As(err, &missing) {
			h.renderError(w, r, http.StatusNotFound, "设备不存在", missing.Error())
			return
		}
		h.renderError(w, r, http.StatusInternalServerError, "现在查失败", "现在查失败，请稍后重试。")
		return
	}
	http.Redirect(w, r, "/ui/software-inventory/round", http.StatusSeeOther)
}

// handleSoftwareInventorySearch 把旧搜索地址跳转回设备优先首页，并保留
// 全部查询条件。
func (h *handler) handleSoftwareInventorySearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "软件清单搜索页只接受 GET 请求。")
		return
	}
	http.Redirect(w, r, "/ui/software-inventory/?"+r.URL.Query().Encode(), http.StatusSeeOther)
}

// handleSoftwareInventoryRoot 渲染设备列表。
func (h *handler) handleSoftwareInventoryRoot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "软件清单页只接受 GET 请求。")
		return
	}
	filter := softwareInventoryFilterFromQuery(r)
	view, err := h.softwareInventoryPageView(r, filter)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取软件清单失败", "读取软件清单失败，请稍后重试。")
		return
	}
	h.renderPage(w, r, http.StatusOK, "softwareinventory.tmpl", pageData{
		Title: "软件清单", SoftwareInventory: view,
	})
}

func softwareInventoryFilterFromQuery(r *http.Request) SoftwareInventoryFilter {
	return SoftwareInventoryFilter{
		Name:         strings.TrimSpace(r.URL.Query().Get("query")),
		ExactVersion: strings.TrimSpace(r.URL.Query().Get("exact_version")),
		Site:         strings.TrimSpace(r.URL.Query().Get("site")),
		Network:      strings.TrimSpace(r.URL.Query().Get("network")),
	}
}

func (h *handler) softwareInventoryPageView(
	r *http.Request, filter SoftwareInventoryFilter,
) (*SoftwareInventoryPageView, error) {
	view := &SoftwareInventoryPageView{Filter: filter}
	if h.cfg.Role == RoleServer {
		view.AutoCollectionText = "中心机服务运行时，每天到这个时间自动查；管理页面不用打开。服务停止时不会查，重新启动后会补上错过的检查。"
	} else {
		view.AutoCollectionText = "单机版现在不会自动查，管理页面开着也不会。需要时点「全部查一遍」。想在后台每天自动查，请把这台电脑设置为中心机并保持服务运行。"
	}
	dailyTime, err := h.cfg.SoftwareInventory.SoftwareInventoryDailyTime()
	if err != nil {
		return nil, err
	}
	view.DailyCollectionTime = dailyTime
	switch r.URL.Query().Get("schedule") {
	case "saved":
		view.ScheduleNotice = "自动检查时间已保存。"
	case "error":
		view.ScheduleError = "保存自动检查时间失败，请核对 24 小时制的「小时:分钟」写法。"
	}
	if round, err := h.cfg.SoftwareInventory.SoftwareInventoryRound(); err == nil {
		view.Round = round
	}
	devices, err := h.cfg.SoftwareInventory.SoftwareInventoryDevices(filter)
	if err != nil {
		return nil, err
	}
	view.Devices = sortSoftwareInventoryDevices(devices)
	if filter.Name != "" || filter.ExactVersion != "" {
		view.HasSearch = true
		rows, err := h.cfg.SoftwareInventory.SearchSoftwareInventory(filter)
		if err != nil {
			return nil, err
		}
		view.SearchDevices = rows
		for _, device := range rows {
			view.SearchMatchCount += len(device.Rows)
		}
	}
	for _, device := range view.Devices {
		if device.Status.Managed && device.Status.NeverCollected {
			view.NeverCollectedCount++
		}
	}
	if view.HasSearch && view.SearchMatchCount == 0 {
		switch {
		case len(view.Devices) == 0:
			view.SearchEmptyText = "这个地点或网络里还没有能查软件清单的服务器。"
		case view.NeverCollectedCount == len(view.Devices):
			view.SearchEmptyText = "还没有服务器查过软件清单。先点「全部查一遍」，再回来搜索。"
		case view.NeverCollectedCount > 0:
			view.SearchEmptyText = "已查过的服务器里没有装它；还有 " +
				strconv.Itoa(view.NeverCollectedCount) + " 台服务器还没查过。"
		default:
			view.SearchEmptyText = "没有服务器装了它。"
		}
	}
	if h.cfg.Topology == nil {
		return view, nil
	}
	topology, err := h.cfg.Topology.Topology(h.requestClientInstance(r), "")
	if err != nil {
		return nil, err
	}
	for _, site := range topology.Sites {
		if site.LocationPath == "" {
			continue
		}
		view.SiteOptions = append(view.SiteOptions, SoftwareInventoryOption{
			Value: site.LocationPath, Label: site.LocationPath, Selected: site.LocationPath == filter.Site,
		})
	}
	for _, network := range topology.Networks {
		if network.Name == "" {
			continue
		}
		view.NetworkOptions = append(view.NetworkOptions, SoftwareInventoryOption{
			Value:    network.Name,
			Label:    network.Name + "（" + networkTypeLabel(network.Type) + "）",
			Selected: network.Name == filter.Network,
		})
	}
	return view, nil
}

// sortSoftwareInventoryDevices 把能登录的设备排在前面。网络硬盘这类不能
// 自动登录的设备留在列表末尾，但不改变同组设备原来的顺序。
func sortSoftwareInventoryDevices(devices []SoftwareInventoryDeviceSummary) []SoftwareInventoryDeviceSummary {
	sorted := append([]SoftwareInventoryDeviceSummary(nil), devices...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].Status.Managed && !sorted[j].Status.Managed
	})
	return sorted
}

// handleSoftwareInventoryDevice 渲染一台设备的软件清单摘要、类别分组、
// 采集状态与高级采集设置。
func (h *handler) handleSoftwareInventoryDevice(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "设备软件清单页只接受 GET 请求。")
		return
	}
	deviceName := strings.TrimSpace(r.URL.Query().Get("device"))
	if deviceName == "" {
		http.Redirect(w, r, "/ui/software-inventory/", http.StatusSeeOther)
		return
	}
	h.renderSoftwareInventoryDevice(w, r, http.StatusOK, deviceName, nil, "", false)
}

// renderSoftwareInventoryDevice 读取设备页面数据并渲染。form 非空时表示
// 高级设置提交失败后回显；否则用当前登记状态填充默认选择。
func (h *handler) renderSoftwareInventoryDevice(
	w http.ResponseWriter, r *http.Request, status int,
	deviceName string, form *SoftwareInventoryCollectorForm,
	sudoServer string, sudoEnabled bool,
) {
	device, err := h.cfg.SoftwareInventory.SoftwareInventoryDevice(deviceName)
	if err != nil {
		var missing *SoftwareInventoryDeviceNotFoundError
		if errors.As(err, &missing) {
			h.renderError(w, r, http.StatusNotFound, "设备不存在", missing.Error())
			return
		}
		h.renderError(w, r, http.StatusInternalServerError, "读取设备软件清单失败", "读取设备软件清单失败，请稍后重试。")
		return
	}
	if form == nil {
		form = &SoftwareInventoryCollectorForm{
			Device: device.Name, Collector: device.Status.CollectorName,
			ServerEntry: device.Status.PreferredServerEntry,
		}
	}
	prepareSoftwareInventoryDevice(device, r.URL.Query().Get("all_software"))
	form.InvalidCollector = form.Collector != "" &&
		!softwareInventoryClientKnown(device.Advanced.ClientInstances, form.Collector)
	data := pageData{Title: device.Name + " · 软件清单", SoftwareInventoryDevice: device}
	query := r.URL.Query()
	switch query.Get("notice") {
	case "collector-set":
		data.SoftwareInventoryNotice = "采集设置已保存。"
	case "sudo-enabled":
		data.SoftwareInventoryNotice = "sudo 设置已保存，现在能查到更多软件。"
	case "sudo-disabled":
		data.SoftwareInventoryNotice = "sudo 设置已关闭。"
	}
	if query.Get("resume") == "1" {
		data.SoftwareInventoryResumeNotice = "已保留表单状态，请再次提交。"
		sudoServer = query.Get("server_entry")
		sudoEnabled = query.Get("sudo_enabled") == "1"
	}
	data.SoftwareInventoryCollectorForm = form
	data.SoftwareInventoryAdvancedOpen = form.Error != "" || form.SudoError != ""
	data.SoftwareInventorySudoServer = sudoServer
	data.SoftwareInventorySudoEnabled = sudoEnabled
	h.renderPage(w, r, status, "softwareinventory-device.tmpl", data)
}

// softwareInventoryClientKnown 判断提交的客户端实例是否仍在有效列表里。
func softwareInventoryClientKnown(
	instances []SoftwareInventoryClientInstance, name string,
) bool {
	for _, instance := range instances {
		if instance.Name == name {
			return true
		}
	}
	return false
}
