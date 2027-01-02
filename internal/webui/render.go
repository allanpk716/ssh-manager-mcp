package webui

import (
	"embed"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"ssh-manager-mcp/internal/models"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

// parsedPage 保存一个页面预先解析好的整页模板与内容区片段模板。
type parsedPage struct {
	full     *template.Template
	fragment *template.Template
}

// pageData 是所有页面模板共享的渲染数据；新增页面时在这里扩展字段，
// 不另建一套传递结构。
type pageData struct {
	Title                             string
	Assets                            assetURLs
	Caps                              capabilities
	VersionHint                       string
	CSRFToken                         string
	Authenticated                     bool
	Servers                           []ServerRow
	ServerList                        []ServerListEntry
	ServerCards                       []ServerCard
	ServerListFilter                  *ServerListFilterView
	ServerBatch                       *ServerBatchView
	ServerBatchLocation               *ServerBatchLocationView
	ServerAdd                         *serverAddView
	ServerWizard                      *serverWizardView
	ServerAddResult                   *ServerAddResultView
	OtherDeviceAddResult              *OtherDeviceAddResultView
	NextSteps                         []NextStep
	AttentionFilter                   bool
	ServerDetail                      *ServerDetailView
	ServerDetailNotice                string
	ServerDetailNoticeKind            string
	ServerDetailPage                  *serverDetailPageView
	ServerConnectionTest              *ServerConnectionTestResultView
	ServerConnectionTestUpdateHeader  bool
	ServerConnectionTestHeaderShort   bool
	ServerEdit                        *serverEditView
	ServerDeletePreview               *ServerDeletePreviewView
	ServerDeleteNotice                string
	ServerImportError                 string
	ServerImportPlan                  *ServerImportPlanView
	ServerImportRun                   *ServerImportRunView
	ServerCompleteQueue               string
	ServerComplete                    *serverCompleteView
	Secrets                           []SecretRow
	SecretFilterQuery                 string
	SecretFilterServer                string
	SecretServerOptions               []ServerRow
	SecretForm                        secretFormView
	SecretDetail                      *SecretDetailView
	SecretDetailError                 string
	SecretDetailNotice                string
	SecretDetailSaved                 bool
	SecretDetailValueChanged          bool
	SecretDetailNote                  string
	SecretDetailEnvironmentName       string
	SecretDetailMetadataResume        bool
	SecretHowToUse                    *SecretHowToUseView
	SecretStaleDeliveryRecords        []SecretDeliveryRecordRow
	SecretMatrix                      *SecretMatrixView
	SecretAuthorizationPreview        SecretAuthorizationPreview
	SecretAuthorizationShareImpact    []SecretAuthorizationChange
	SecretAuthorizationTargets        []SecretAuthorizationCell
	SecretAuthorizationReturnTo       string
	SecretAuthorizationView           string
	SecretAuthorizationServerID       string
	SecretAuthorizationShareID        string
	SecretAuthorizationNotice         string
	SecretAuthorizationShareUnmounts  []SecretAuthorizationShareUnmount
	Shares                            []ShareRow
	ShareFilterDevice                 string
	ShareFilterServer                 string
	ShareDeviceOptions                []string
	ShareServerOptions                []ServerRow
	ShareDetail                       *ShareRow
	ShareDetailSaved                  bool
	ShareAuthorization                *ShareAuthorizationView
	ShareDetailError                  string
	ShareDetailNotice                 string
	ShareRemoteTask                   *ShareRemoteTaskView
	ShareRemoteOperationsAvailable    bool
	ShareForm                         shareFormView
	ShareEdit                         *shareEditView
	ShareDeletePreview                *ShareRow
	ShareUnmountEntries               []ShareUnmountEntry
	ShareUnmount                      *ShareUnmountView
	ShareUnmountBatch                 *ShareUnmountBatchView
	ShareRevokeEntries                []ShareRevokeEntry
	ShareOutOfScopeRevokeEntries      []ShareOutOfScopeRevokeEntry
	ShareRevoke                       *ShareRevokeView
	ShareReselectEntries              []ShareReselectEntry
	ShareReselect                     *ShareReselectView
	ShareResidue                      *ShareResidueView
	ShareDesktopGuide                 *ShareDesktopGuideView
	SoftwareInventoryDevices          []SoftwareInventoryDeviceSummary
	SoftwareInventory                 *SoftwareInventoryPageView
	SoftwareInventoryRound            *SoftwareInventoryRoundView
	SoftwareInventoryDevice           *SoftwareInventoryDevice
	SoftwareInventoryQuery            string
	SoftwareInventoryTodos            SoftwareInventoryTodos
	SoftwareInventoryCollectorForm    *SoftwareInventoryCollectorForm
	SoftwareInventoryAdvancedOpen     bool
	SoftwareInventorySudoServer       string
	SoftwareInventorySudoEnabled      bool
	SoftwareInventoryResumeNotice     string
	SoftwareInventoryNotice           string
	SoftwareInventoryError            string
	ImportedCount                     int
	SkippedCount                      int
	FailedCount                       int
	PendingCount                      int
	AccessProfiles                    []AccessProfileSummary
	AccessProjects                    []AccessProjectSummary
	AccessProjectToken                *AccessProjectToken
	AccessProjectIncludeRevoked       bool
	AccessProjectNotice               string
	AccessProjectFormName             string
	Clients                           []ClientSummary
	ClientServers                     *ClientServerEditView
	ClientPendingPairingCount         int
	Client                            *ClientDetail
	ClientProfilePreview              *ClientProfilePreview
	ClientNotice                      string
	ClientMachineChoices              []ClientMachineChoice
	AccessProjectFormProfileID        string
	AssistantList                     []AssistantSummary
	AssistantNew                      *AssistantNewView
	AssistantServers                  *AssistantServersView
	AssistantRotate                   *AssistantRotateView
	AssistantRemove                   *AssistantRemoveView
	AssistantResult                   *AssistantResultView
	ClientAssistantNew                *ClientAssistantNewView
	JoinFind                          *JoinFindView
	JoinSearch                        *JoinSearchView
	JoinStatus                        *JoinStatusView
	ClientHome                        *ClientHomeView
	AccessDeleteRefusal               *AccessProfileInUse
	AccessGrant                       *AccessGrantView
	AccessGrantNotice                 string
	AccessFlash                       *AccessFlash
	AccessDeleteReverifyID            string
	ServerProfileAuthorizationPreview ServerProfileAuthorizationPreview
	ServerProfileAuthorizationNotice  string
	AccessDeviceIssue                 *AccessDeviceIssueView
	AccessDeviceIssued                *AccessDeviceCodeResult
	AccessPairings                    []AccessPairingSummary
	AccessPairing                     *AccessPairingSummary
	AccessPairingForm                 AccessPairingForm
	PairingServers                    []ServerRow
	ClientJoinAddress                 *JoinAddressView
	// PairingDetail 标记当前渲染的是单条配对请求详情，等待电脑完成时
	// 由模板挂上每 2 秒的局部刷新。
	PairingDetail                   bool
	AccessPairingNotice             string
	AccessPairingSuccess            bool
	OpsAuditRows                    []OpsAuditRow
	OpsAuditFilterOptions           *OpsAuditFilterOptions
	OpsAuditFilter                  OpsAuditFilterView
	OpsAuditHasMore                 bool
	OpsAuditOlderPath               string
	OpsAuditServerIDDetail          bool
	OpsBackupStatus                 *OpsBackupStatus
	OpsBackupFlash                  *OpsBackupFlash
	OpsBackupConfigForm             *OpsBackupConfigForm
	OpsSettings                     []OpsSetting
	OpsSettingForm                  OpsSettingForm
	OpsRole                         OpsRole
	OpsClientAuditRows              []OpsAuditRow
	OpsClientInstance               string
	OpsClientStatus                 *OpsClientStatus
	OpsClientInstances              []OpsClientInstance
	OpsClientNotice                 string
	OpsClientError                  string
	OpsUpdate                       *OpsUpdateStatus
	OpsUpdateResult                 *OpsUpdateApplyResult
	OpsUpdateError                  *OpsUpdateError
	OpsUpdateRestarting             bool
	OpsUpgradeServerError           *InitializationErrorView
	OpsUpgradeServerSuccess         bool
	ErrorTitle                      string
	ErrorMessage                    string
	AdminPasswordSet                bool
	CertificateFingerprint          string
	LoginAdminSetCommand            string
	LoginError                      string
	LockRemaining                   time.Duration
	NextPath                        string
	InitializationError             *InitializationErrorView
	InitializationMasterKeyPath     string
	InitializationSteps             []InitializationStepView
	InitializationInstallNotice     string
	InitializationInstallCommand    string
	InitializationServeAddresses    []InitializationServeAddressView
	InitializationNeedsManualListen bool
	ClientGuideLines                []string
	// MachineMapPage 控制页面外壳是否加载机器地图专用的样式与脚本。
	MachineMapPage bool
	MachineMap     *machineMapView
	// MachineMapRound 是自动整理进度页数据；MachineMapResult 是结果页
	// 数据。
	MachineMapRound  *TopologyOrganizeRoundView
	MachineMapResult *TopologyOrganizeResultView
	// NavCurrent 标记一级导航中的当前区域；空串时按请求路径推导。
	NavCurrent string
	// IsFragment 标记这次渲染是局部刷新片段；模板据此决定是否携带轮询。
	IsFragment bool
	Home       *homeView
	// Authorization 承载「授权」标签三个子页与共用服务器勾选组件的数据。
	Authorization     *authorizationPage
	More              *moreView
	CommandPolicy     *CommandPolicyPageView
	LocationsNetworks *locationsNetworksView
	LocationForm      *locationFormView
	NetworkForm       *networkFormView
}

// renderPage 按请求渲染页面：带 HX-Request 请求头（htmx 局部刷新）时只渲染
// 内容区片段，普通请求渲染带布局外壳的整页。页头共用的角色标记与版本提示在
// 这里统一注入。
func (h *handler) renderPage(w http.ResponseWriter, r *http.Request, status int, page string, data pageData) {
	data.Assets = h.assets
	data.Caps = h.caps
	data.VersionHint = h.cfg.versionHint()
	if sess := h.currentSession(r); sess != nil {
		data.CSRFToken = sess.csrf
		data.Authenticated = true
	}
	if data.NavCurrent == "" {
		data.NavCurrent = navigationArea(r.URL.Path)
		if data.NavCurrent == "authorization" {
			data.NavCurrent = "more"
		}
	}
	data.IsFragment = isFragmentRequest(r)
	h.writePage(w, r, status, page, data)
}

// writePage 选择整页或内容区片段模板并写出响应。
func (h *handler) writePage(w http.ResponseWriter, r *http.Request, status int, page string, data pageData) {
	parsed, ok := h.pages[page]
	if !ok {
		http.Error(w, "页面模板加载失败", http.StatusInternalServerError)
		return
	}
	if isFragmentRequest(r) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_ = parsed.fragment.ExecuteTemplate(w, "content", data)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := parsed.full.ExecuteTemplate(w, "layout", data); err != nil {
		// 写出头后无法再改状态码；模板执行失败时至少保留已写出的页面开头。
		h.logError(r, "渲染页面模板", err)
		return
	}
}

// pageFuncs 是页面模板共用的小工具函数，只做展示层转换。
var pageFuncs = template.FuncMap{
	// joinReasons 把注意原因代号换成中文文案后拼接；未知代号原样保留，
	// 便于发现新的原因代号没有配文案。
	"joinReasons": func(items []string) string {
		labels := make([]string, 0, len(items))
		for _, item := range items {
			labels = append(labels, attentionReasonLabel(item))
		}
		return strings.Join(labels, "、")
	},
	// reasonLabel 供列表把每个注意原因渲染成独立标签；文案与 joinReasons
	// 共用同一个代号映射，避免两处文案漂移。
	"reasonLabel": attentionReasonLabel,
	// firstLine 只取多行备注的首行；电脑详情的授权资源列表用它控制
	// 每张卡的高度，完整备注仍在各详情页展示。
	"firstLine": func(value string) string {
		if index := strings.IndexAny(value, "\r\n"); index >= 0 {
			return value[:index]
		}
		return value
	},
	// domID 把建议标识符转成可以安全放进 HTML 标识符属性的片段：只保留
	// 字母、数字、连字符与下划线，其余字符换成连字符。
	"domID": func(value string) string {
		var out strings.Builder
		for _, symbol := range value {
			if symbol == '-' || symbol == '_' || unicode.IsLetter(symbol) || unicode.IsDigit(symbol) {
				out.WriteRune(symbol)
			} else {
				out.WriteByte('-')
			}
		}
		return out.String()
	},
	"shareSystemLabel": func(system string) string {
		switch system {
		case "linux":
			return "Linux"
		case "darwin":
			return "macOS"
		case "windows":
			return "Windows"
		default:
			return "系统未知"
		}
	},
	"shareCheckStatusLabel": func(status string) string {
		switch status {
		case ShareCheckStatusMounted:
			return "已挂载"
		case ShareCheckStatusUnmounted:
			return "未挂载"
		case ShareCheckStatusSkipped:
			return "不检测"
		default:
			return "不可达"
		}
	},
	"shareMountActionLabel": func(action string) string {
		switch action {
		case "no-change":
			return "无需改动"
		case "first-mount-success":
			return "首次挂载成功"
		case "update-success":
			return "更新挂载成功"
		case "remount-success":
			return "重新挂载成功"
		default:
			return action
		}
	},
	"shareReachServerText": ShareReachServerText,
	"shareReachServerLine": ShareReachServerLine,
	"shareReachLineText":   ShareReachLineText,
	"shareReachAdvice":     ShareReachAdvice,
	"isWindowsShell": func(shell string) bool {
		return shell == string(models.ShellPowerShell) ||
			shell == string(models.ShellWindowsCmd)
	},
	"joinTags":        func(items []string) string { return strings.Join(items, ",") },
	"joinChineseList": func(items []string) string { return strings.Join(items, "、") },
	"sharedStorageNames": func(items []ServerDetailSharedStorage) string {
		names := make([]string, 0, len(items))
		for _, item := range items {
			names = append(names, item.Name)
		}
		return strings.Join(names, "、")
	},
	"formatUnixTime":         formatUnixTime,
	"sharesSMBPrerequisites": func() string { return sharesSMBPrerequisites },
	"formatTime":             func(value time.Time) string { return value.Local().Format("2006-01-02 15:04:05") },
	"formatConnectionTestCardTime": func(value time.Time) string {
		return formatConnectionTestCardTime(value, time.Now())
	},
	"formatOptionalTime": func(value *time.Time) string {
		if value == nil {
			return "-"
		}
		return value.Local().Format("2006-01-02 15:04:05")
	},
	"addOne":          func(v int) int { return v + 1 },
	"credentialLabel": CredentialTypeLabel,
	// shareUnmountResultLabel 把单台卸载任务结论分类换成页面文案。
	"shareUnmountResultLabel": shareUnmountResultLabel,
	// shareRevokeResultLabel 把撤销授权任务结论分类换成页面文案。
	"shareRevokeResultLabel": shareRevokeResultLabel,
	// shareReselectResultLabel 把重选地址任务结论分类换成页面文案。
	"shareReselectResultLabel": shareReselectResultLabel,
	// 残留检查的固定分类与发现痕迹文案固定在 Go 端，模板只负责展示。
	"shareResidueStatusLabel":   shareResidueStatusLabel,
	"shareResidueReasonLabel":   shareResidueReasonLabel,
	"shareResidueFindingLabels": shareResidueFindingLabels,
	// secretCellName 与 secretTargetValue 把授权格字段名、确认目标的编码
	// 格式固定在 Go 端一处，模板只负责展示。
	"secretCellName":     secretCellName,
	"secretTargetValue":  encodeSecretTarget,
	"serverProfileNames": serverProfileNames,
	// defaultConfigPath 是导入路径表单的默认值：运行 Web UI 进程那台机器上
	// 当前用户的 ~/.ssh/config。
	"defaultConfigPath": func() string {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		return filepath.Join(home, ".ssh", "config")
	},
	// completeQueue 把当前列表里需要注意的服务器拼成补全队列参数。
	"completeQueue": func(rows []ServerListEntry) string {
		var ids []string
		for _, row := range rows {
			if len(row.AttentionReasons) > 0 {
				ids = append(ids, row.ID)
			}
		}
		return url.Values{"queue": {strings.Join(ids, ",")}}.Encode()
	},
}

// loadPageTemplates 在构造 Handler 时解析全部页面模板；解析失败时 New 直接
// 返回错误，请求过程不再读取或解析模板文件。
func loadPageTemplates() (map[string]parsedPage, error) {
	entries, err := templateFS.ReadDir("templates")
	if err != nil {
		return nil, fmt.Errorf("读取内嵌页面模板失败：%w", err)
	}
	pages := make(map[string]parsedPage)
	var sharedPaths []string
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == "layout.tmpl" {
			continue
		}
		if strings.HasPrefix(entry.Name(), "_") {
			sharedPaths = append(sharedPaths, "templates/"+entry.Name())
		}
	}
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == "layout.tmpl" || strings.HasPrefix(entry.Name(), "_") {
			continue
		}
		pagePath := "templates/" + entry.Name()
		fragmentPaths := append([]string{pagePath}, sharedPaths...)
		fragment, err := template.New(filepath.Base(pagePath)).Funcs(pageFuncs).ParseFS(templateFS, fragmentPaths...)
		if err != nil {
			return nil, fmt.Errorf("解析页面片段模板 %s 失败：%w", entry.Name(), err)
		}
		fullPaths := append([]string{"templates/layout.tmpl", pagePath}, sharedPaths...)
		full, err := template.New("layout").Funcs(pageFuncs).ParseFS(templateFS, fullPaths...)
		if err != nil {
			return nil, fmt.Errorf("解析整页模板 %s 失败：%w", entry.Name(), err)
		}
		pages[entry.Name()] = parsedPage{full: full, fragment: fragment}
	}
	return pages, nil
}

// CredentialTypeLabel 把登录凭据类型代号换成页面文案；未知代号原样返回。
func CredentialTypeLabel(kind string) string {
	switch kind {
	case "password":
		return "密码"
	case "private_key":
		return "私钥"
	case "":
		return "未挂凭据"
	default:
		return kind
	}
}

// attentionReasonLabel 把注意原因代号换成页面文案；未知代号原样返回。
func attentionReasonLabel(code string) string {
	switch code {
	case models.ReasonNoCredential:
		return "未挂凭据"
	case models.ReasonNoRole:
		return "未设角色"
	case models.ReasonNeedsPassphrase:
		return "待补私钥口令"
	default:
		return code
	}
}

// isFragmentRequest 判断是否为 htmx 发起的局部刷新请求。
func isFragmentRequest(r *http.Request) bool {
	return r != nil && r.Header.Get("HX-Request") == "true"
}

// templateContents 返回内嵌的全部模板文件内容，供模板静态扫描测试使用。
func templateContents() (map[string]string, error) {
	entries, err := templateFS.ReadDir("templates")
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		content, err := templateFS.ReadFile("templates/" + entry.Name())
		if err != nil {
			return nil, err
		}
		out[entry.Name()] = string(content)
	}
	return out, nil
}

// templateStaticProblems 返回模板内容违反内容安全策略的静态扫描问题。
func templateStaticProblems(content string) []string {
	var problems []string
	styleAttr := regexp.MustCompile(`(?i)\sstyle\s*=`)
	eventAttr := regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
	if styleAttr.MatchString(content) {
		problems = append(problems, "含内联 style 属性")
	}
	if eventAttr.MatchString(content) {
		problems = append(problems, "含内联事件属性")
	}
	if strings.Contains(content, "hx-on") {
		problems = append(problems, "含 hx-on")
	}

	scriptTag := regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script>`)
	openTag := regexp.MustCompile(`(?is)<script\b[^>]*>`)
	matches := scriptTag.FindAllStringSubmatch(content, -1)
	if len(openTag.FindAllString(content, -1)) != len(matches) {
		problems = append(problems, "含未闭合的 script 标签")
	}
	srcAttr := regexp.MustCompile(`(?i)\bsrc\s*=`)
	jsonType := regexp.MustCompile(`(?i)\btype\s*=\s*["']?application/json["']?`)
	for _, match := range matches {
		attributes, code := match[1], match[2]
		if srcAttr.MatchString(attributes) {
			if strings.TrimSpace(code) != "" {
				problems = append(problems, "带 src 的 script 标签之间含代码")
			}
			continue
		}
		if !jsonType.MatchString(attributes) {
			problems = append(problems, "含非 JSON 类型的内联 script 代码")
		}
	}
	return problems
}

// renderError 渲染中文错误页；htmx 请求得到片段，普通请求得到整页。
func (h *handler) renderError(w http.ResponseWriter, r *http.Request, status int, title, message string) {
	data := pageData{
		Title:        title,
		Assets:       h.assets,
		ErrorTitle:   title,
		ErrorMessage: message,
	}
	h.writePage(w, r, status, "error.tmpl", data)
}
