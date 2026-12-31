package webui

import (
	"bytes"
	"errors"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// InitializationRole 是初始化向导里的本机角色取值。Web UI 包不导入角色解析
// 包，避免 vault 适配层与页面层形成导入环；命令行适配器负责与 role.json 的
// 取值互相转换。
type InitializationRole string

const (
	// InitializationRoleStandalone 表示单机：一台机器自持 vault。
	InitializationRoleStandalone InitializationRole = "standalone"
	// InitializationRoleServer 表示权威端：多机部署里常驻权威 vault 的机器。
	InitializationRoleServer InitializationRole = "server"
	// InitializationRoleClient 表示客户端：只持本地只读快照的机器。
	InitializationRoleClient InitializationRole = "client"
)

// InitializationStep 是向导构造时读到的入口步骤。
type InitializationStep int

const (
	// InitializationStepChooseRole 从「选择本机角色」开始。
	InitializationStepChooseRole InitializationStep = iota
	// InitializationStepCreateVault 从「创建 vault」续做。
	InitializationStepCreateVault
	// InitializationStepSetAdminPassword 从「设置管理员口令」续做。
	InitializationStepSetAdminPassword
	// InitializationStepInstallServe 从「安装 serve」续做。
	InitializationStepInstallServe
)

// InitializationSnapshot 是向导需要的本机状态快照。
type InitializationSnapshot struct {
	Role InitializationRole
	Step InitializationStep
	// VaultReady 表示本机 vault 已存在且可以打开。单机完成页切换到正式页
	// 面前重新读取它，防止跳过建 vault 步骤直接进入正式页面。
	VaultReady bool
}

// InitializationResult 是初始化操作返回给页面的结果。
type InitializationResult struct {
	// MasterKeyPath 是随机主密钥文件的位置。
	MasterKeyPath string
}

// ClientInitializationGuideLines 返回客户端入网指引。页面与 `sshmgr ui`
// 的终端输出共用同一组文字，保证两边给 owner 的下一步完全一致。
func ClientInitializationGuideLines() []string {
	return []string{
		"sshmgr pair --instance <名字>",
		"--url <权威端地址>：不使用自动发现，直接指定权威端地址。",
		"--pin <证书公钥指纹>：校验权威端证书，防止连接被冒充。",
		"--write-mcp <文件路径>：把配对生成的 MCP 配置文件另存到指定路径。",
		"配对发起后，到权威端 Web UI 的配对页批准；本页不执行配对，也不会写入任何文件。",
	}
}

// InitializationWriteSource 描述初始化向导写操作的来源地址。
type InitializationWriteSource struct {
	RemoteAddress string
}

// ServeWebUIProbe 是 serve 独立 Web UI 的运行探测结果。
type ServeWebUIProbe struct {
	Port              int
	Addresses         []string
	NeedsManualListen bool
	Running           bool
}

// InitializationCompletion 是权威端向导完成时交给命令行适配器的地址结果。
type InitializationCompletion struct {
	Port      int
	Addresses []string
}

// ShutdownReason 说明触发优雅关闭的页面。命令行适配器按它决定退出前要打印
// 的终端内容，不再反推本机状态。
type ShutdownReason int

const (
	// ShutdownReasonClientGuide 表示客户端入网指引页已完整返回。
	ShutdownReasonClientGuide ShutdownReason = iota
	// ShutdownReasonServerFinish 表示权威端初始化完成页已完整返回。
	ShutdownReasonServerFinish
	// ShutdownReasonStandaloneUpgrade 表示单机升级为权威端的成功页已完整返回。
	ShutdownReasonStandaloneUpgrade
)

// InitializationServeAddressView 是完成页里的一条正式 Web UI 地址。
type InitializationServeAddressView struct {
	URL       string
	LocalOnly bool
}

// InitializationStepView 是步骤条中的一步。
type InitializationStepView struct {
	Label   string
	Current bool
	Done    bool
}

// initializationServerStep 是权威端向导页面里的当前步骤；页面标题与步骤条
// 状态由它推导，不比较标题文字。
type initializationServerStep int

const (
	initializationServerStepCreateVault initializationServerStep = iota
	initializationServerStepSetAdminPassword
	initializationServerStepInstallServe
	initializationServerStepComplete
)

// title 返回该步骤的页面标题。
func (step initializationServerStep) title() string {
	switch step {
	case initializationServerStepCreateVault:
		return "建 vault"
	case initializationServerStepSetAdminPassword:
		return "设置管理员口令"
	case initializationServerStepInstallServe:
		return "安装 serve"
	default:
		return "初始化完成"
	}
}

// views 返回三步步骤条；完成步骤把三步全部标记为已完成。
func (step initializationServerStep) views() []InitializationStepView {
	labels := []string{"建 vault", "设置管理员口令", "安装 serve"}
	views := make([]InitializationStepView, 0, len(labels))
	currentIndex := int(step)
	for index, label := range labels {
		views = append(views, InitializationStepView{
			Label:   label,
			Current: index == currentIndex,
			Done:    step == initializationServerStepComplete || index < currentIndex,
		})
	}
	return views
}

// InitializationErrorView 把错误说明与建议命令拆开：命令由模板用 code 元素
// 渲染，错误文字不携带 HTML，避免反引号原样显示在浏览器里。
type InitializationErrorView struct {
	// Lead 是命令前的说明文字，自带结尾标点。
	Lead string
	// Command 是建议命令；空串表示这条错误没有建议命令。
	Command string
	// Tail 是命令后的说明文字，可为空串。
	Tail string
}

// initializationErrorWithAdvice 返回带 `sshmgr doctor` 的错误展示数据。
func initializationErrorWithAdvice(err error) *InitializationErrorView {
	return &InitializationErrorView{
		Lead:    err.Error() + "。可运行",
		Command: "sshmgr doctor",
		Tail:    " 检查本机 vault 与密钥文件；确认要重试时回到上一页。",
	}
}

// initializationPlainError 返回不带建议命令的错误展示数据；说明文字自带
// 结尾标点。
func initializationPlainError(message string) *InitializationErrorView {
	return &InitializationErrorView{Lead: message}
}

// Initializer 是初始化向导改动本机状态的唯一入口。生产实现由命令行适配
// machineinit 包；测试使用内存替身。
type Initializer interface {
	// ReadSnapshot 读取向导入口需要的状态。
	ReadSnapshot() (InitializationSnapshot, error)
	// SelectRoleWithoutVault 只写入所选角色，不创建 vault。
	SelectRoleWithoutVault(role InitializationRole) error
	// Initialize 创建 vault 并把所选角色标记为完成初始化。
	Initialize(role InitializationRole) (InitializationResult, error)
	// ValidateAdminPassword 使用与命令行一致的管理员口令规则做提交前校验。
	ValidateAdminPassword(password, confirmation []byte) error
	// SetAdminPassword 设置权威端 Web UI 管理员口令。
	SetAdminPassword(password, confirmation []byte, source InitializationWriteSource) (int64, error)
	// ProbeServeWebUI 重新探测 serve 的独立 Web UI 是否已在运行。
	ProbeServeWebUI() (ServeWebUIProbe, error)
}

// initializationWizard 先只服务向导路由；单机初始化完成后，把同一个进程内
// 会话交给单机正式页面处理器，浏览器不需要重新获取启动令牌。
type initializationWizard struct {
	wizard            *handler
	formal            *handler
	clientFormal      *handler
	initializer       Initializer
	completed         atomic.Bool
	joinedClient      atomic.Bool
	shutdownScheduled atomic.Bool
	entryRole         InitializationRole
	entryStep         InitializationStep
}

// initializationClientShutdownDelay 给浏览器留出接收完整指引页的时间；页面
// 先带 Content-Length 写出并刷新，随后才触发优雅关闭。
const initializationClientShutdownDelay = 500 * time.Millisecond

// initializationServerShutdownDelay 给浏览器留出接收权威端完成页的时间；
// 页面先带 Content-Length 写出并刷新，随后才触发优雅关闭。
const initializationServerShutdownDelay = 500 * time.Millisecond

// NewInitializationWizard 构造回环初始化向导。cfg 必须描述单机角色：向导页面
// 的回环安全设施与「单机初始化完成后在同一进程内切换到的正式页面」都从它
// 构造；权威端向导完成后进程退出、不切换正式页面，但同样使用这份配置里的
// 回环安全参数。在切换到正式页面前，路由表里只有向导页面。
func NewInitializationWizard(cfg Config, initializer Initializer) (http.Handler, Startup, error) {
	if cfg.Role != RoleStandalone {
		return nil, Startup{}, errors.New("初始化向导的配置必须是单机角色：单机初始化完成后要在同一进程内切换到单机正式页面")
	}
	if initializer == nil {
		return nil, Startup{}, errors.New("初始化向导必须提供初始化接口")
	}
	if cfg.Joiner != nil && cfg.InitializationClientConfig == nil {
		return nil, Startup{}, errors.New("初始化向导提供加入接口时，必须同时提供客户端正式页面配置")
	}
	snapshot, err := initializer.ReadSnapshot()
	if err != nil {
		return nil, Startup{}, err
	}
	if snapshot.Step == InitializationStepCreateVault &&
		snapshot.Role != InitializationRoleStandalone && snapshot.Role != InitializationRoleServer {
		return nil, Startup{}, errors.New("只有单机或权威端初始化支持从「创建 vault」续做")
	}
	if (snapshot.Step == InitializationStepSetAdminPassword || snapshot.Step == InitializationStepInstallServe) &&
		snapshot.Role != InitializationRoleServer {
		return nil, Startup{}, errors.New("只有权威端初始化包含设置管理员口令与安装 serve 步骤")
	}

	formalHandler, _, err := New(cfg)
	if err != nil {
		return nil, Startup{}, err
	}
	var clientFormal *handler
	if clientConfig := cfg.InitializationClientConfig; clientConfig != nil {
		clientValue := *clientConfig
		if clientValue.Port == 0 {
			clientValue.Port = cfg.Port
		}
		clientHandler, _, clientErr := New(clientValue)
		if clientErr != nil {
			return nil, Startup{}, clientErr
		}
		clientFormal = clientHandler.(*handler)
	}
	destination := &initializationWizard{}
	wizardConfig := cfg
	var wizardHandler http.Handler
	if clientFormal != nil {
		wizardConfig.JoinComplete = func(request *http.Request, computerName string) {
			source := wizardHandler.(*handler)
			session := source.currentSession(request)
			if session == nil {
				return
			}
			clientFormal.adoptLoopbackSession(session)
			clientFormal.setSessionClientInstance(request, computerName)
			destination.completed.Store(true)
			destination.joinedClient.Store(true)
		}
	}
	wizardHandler, startup, err := newLoopbackHandler(wizardConfig, func(h *handler) {
		h.mux.HandleFunc(startPath, h.handleStart)
		h.mux.HandleFunc("/ui/assets/", h.handleAsset)
		h.mux.HandleFunc(listPath, h.requireSession(destination.handleRoot))
		h.mux.HandleFunc("/ui/init/role", h.requireSession(destination.handleRoleChoice))
		h.mux.HandleFunc("/ui/init/standalone", h.requireSession(destination.handleStandaloneConfirmation))
		h.mux.HandleFunc("/ui/init/standalone/create", h.requireSession(destination.handleStandaloneCreate))
		h.mux.HandleFunc("/ui/init/standalone/finish", h.requireSession(destination.handleStandaloneFinish))
		h.mux.HandleFunc("/ui/init/server", h.requireSession(destination.handleServerEntry))
		h.mux.HandleFunc("/ui/init/server/vault", h.requireSession(destination.handleServerVault))
		h.mux.HandleFunc("/ui/init/server/vault/create", h.requireSession(destination.handleServerVaultCreate))
		h.mux.HandleFunc("/ui/init/server/password", h.requireSession(destination.handleServerPassword))
		h.mux.HandleFunc("/ui/init/server/password/set", h.requireSession(destination.handleServerPasswordSet))
		h.mux.HandleFunc("/ui/init/server/install", h.requireSession(destination.handleServerInstall))
		h.mux.HandleFunc("/ui/init/server/probe", h.requireSession(destination.handleServerProbe))
		h.mux.HandleFunc("/ui/init/server/finish", h.requireSession(destination.handleServerFinish))
		h.mux.HandleFunc("/ui/init/client", h.requireSession(destination.handleClientPairingGuide))
		if wizardConfig.Joiner != nil {
			h.registerJoinRoutes()
		}
	})
	if err != nil {
		return nil, Startup{}, err
	}
	wizard := wizardHandler.(*handler)
	wizard.caps = capabilities{
		RoleLabel: "初始化向导", HidePrimaryNavigation: true,
	}
	destination.wizard = wizard
	destination.formal = formalHandler.(*handler)
	destination.clientFormal = clientFormal
	destination.initializer = initializer
	destination.entryRole = snapshot.Role
	destination.entryStep = snapshot.Step
	return destination, startup, nil
}

func (w *initializationWizard) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	if w.completed.Load() {
		if w.clientFormal != nil && w.joinedClient.Load() {
			w.clientFormal.ServeHTTP(response, request)
			return
		}
		w.formal.ServeHTTP(response, request)
		return
	}
	w.wizard.ServeHTTP(response, request)
}

func (w *initializationWizard) render(response http.ResponseWriter, request *http.Request, status int, page string, data pageData) {
	w.wizard.renderPage(response, request, status, page, data)
}

func (w *initializationWizard) handleRoot(response http.ResponseWriter, request *http.Request) {
	if request.URL.Path != listPath {
		w.wizard.renderError(response, request, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if w.entryRole == InitializationRoleServer && w.entryStep != InitializationStepChooseRole {
		http.Redirect(response, request, w.serverEntryPath(), http.StatusSeeOther)
		return
	}
	if w.entryStep == InitializationStepCreateVault {
		http.Redirect(response, request, "/ui/init/standalone", http.StatusSeeOther)
		return
	}
	w.render(response, request, http.StatusOK, "initialization-role-choice.tmpl", pageData{Title: "选择本机角色"})
}

func (w *initializationWizard) handleRoleChoice(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		w.wizard.renderError(response, request, http.StatusMethodNotAllowed, "方法不允许", "选择角色只接受提交表单。")
		return
	}
	data := pageData{Title: "选择本机角色"}
	role := InitializationRole(request.PostFormValue("role"))
	switch role {
	case InitializationRoleStandalone, InitializationRoleServer:
		if err := w.initializer.SelectRoleWithoutVault(role); err != nil {
			data.InitializationError = initializationErrorWithAdvice(err)
			w.render(response, request, http.StatusBadRequest, "initialization-role-choice.tmpl", data)
			return
		}
		if role == InitializationRoleStandalone {
			result, err := w.initializer.Initialize(InitializationRoleStandalone)
			if err != nil {
				data.InitializationError = initializationErrorWithAdvice(err)
				w.render(response, request, http.StatusInternalServerError, "initialization-role-choice.tmpl", data)
				return
			}
			w.render(response, request, http.StatusOK, "initialization-standalone-complete.tmpl", pageData{
				Title: "准备好了", InitializationMasterKeyPath: result.MasterKeyPath,
			})
			return
		}
		http.Redirect(response, request, "/ui/init/server/vault", http.StatusSeeOther)
	case InitializationRoleClient:
		http.Redirect(response, request, joinPath, http.StatusSeeOther)
	default:
		data.InitializationError = initializationPlainError("请选择单机、权威端或客户端中的一个角色。")
		w.render(response, request, http.StatusBadRequest, "initialization-role-choice.tmpl", data)
	}
}

func (w *initializationWizard) handleStandaloneConfirmation(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		w.wizard.renderError(response, request, http.StatusMethodNotAllowed, "方法不允许", "确认页只接受 GET 请求。")
		return
	}
	w.render(response, request, http.StatusOK, "initialization-standalone.tmpl", pageData{Title: "初始化单机"})
}

func (w *initializationWizard) handleStandaloneCreate(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		w.wizard.renderError(response, request, http.StatusMethodNotAllowed, "方法不允许", "创建 vault 只接受提交表单。")
		return
	}
	result, err := w.initializer.Initialize(InitializationRoleStandalone)
	if err != nil {
		w.render(response, request, http.StatusInternalServerError, "initialization-standalone.tmpl", pageData{
			Title: "初始化单机", InitializationError: initializationErrorWithAdvice(err),
		})
		return
	}
	w.render(response, request, http.StatusOK, "initialization-standalone-complete.tmpl", pageData{
		Title: "vault 已创建", InitializationMasterKeyPath: result.MasterKeyPath,
	})
}

func (w *initializationWizard) handleStandaloneFinish(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		w.wizard.renderError(response, request, http.StatusMethodNotAllowed, "方法不允许", "进入正式页面只接受提交表单。")
		return
	}
	session := w.wizard.currentSession(request)
	if session == nil {
		w.wizard.renderSessionRequired(response, request)
		return
	}
	snapshot, err := w.initializer.ReadSnapshot()
	if err != nil {
		w.wizard.renderError(response, request, http.StatusInternalServerError, "进入正式页面失败", "读取本机初始化状态失败，请稍后重试。")
		return
	}
	if snapshot.Role != InitializationRoleStandalone || !snapshot.VaultReady {
		http.Redirect(response, request, "/ui/init/standalone", http.StatusSeeOther)
		return
	}
	w.formal.adoptLoopbackSession(session)
	w.completed.Store(true)
	nextPath := listPath
	switch request.PostFormValue("next") {
	case "/ui/servers/new":
		nextPath = "/ui/servers/new"
	}
	http.Redirect(response, request, nextPath, http.StatusSeeOther)
}

func (w *initializationWizard) handleServerEntry(response http.ResponseWriter, request *http.Request) {
	http.Redirect(response, request, "/ui/init/server/vault", http.StatusSeeOther)
}

func (w *initializationWizard) serverEntryPath() string {
	switch w.entryStep {
	case InitializationStepSetAdminPassword:
		return "/ui/init/server/password"
	case InitializationStepInstallServe:
		return "/ui/init/server/install"
	default:
		return "/ui/init/server/vault"
	}
}

func (w *initializationWizard) handleServerVault(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		w.wizard.renderError(response, request, http.StatusMethodNotAllowed, "方法不允许", "建 vault 步骤只接受 GET 请求。")
		return
	}
	w.render(response, request, http.StatusOK, "initialization-server-vault.tmpl", w.serverPageData(initializationServerStepCreateVault))
}

func (w *initializationWizard) handleServerVaultCreate(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		w.wizard.renderError(response, request, http.StatusMethodNotAllowed, "方法不允许", "创建 vault 只接受提交表单。")
		return
	}
	running, err := w.serveRunning()
	if err != nil {
		data := w.serverPageData(initializationServerStepCreateVault)
		data.InitializationError = initializationErrorWithAdvice(err)
		w.render(response, request, http.StatusInternalServerError, "initialization-server-vault.tmpl", data)
		return
	}
	if running {
		w.renderServeAlreadyRunning(response, request, "initialization-server-vault.tmpl", initializationServerStepCreateVault)
		return
	}
	if _, err := w.initializer.Initialize(InitializationRoleServer); err != nil {
		data := w.serverPageData(initializationServerStepCreateVault)
		data.InitializationError = initializationErrorWithAdvice(err)
		w.render(response, request, http.StatusInternalServerError, "initialization-server-vault.tmpl", data)
		return
	}
	http.Redirect(response, request, "/ui/init/server/password", http.StatusSeeOther)
}

func (w *initializationWizard) handleServerPassword(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		w.wizard.renderError(response, request, http.StatusMethodNotAllowed, "方法不允许", "设置管理员口令页只接受 GET 请求。")
		return
	}
	w.render(response, request, http.StatusOK, "initialization-server-password.tmpl", w.serverPageData(initializationServerStepSetAdminPassword))
}

func (w *initializationWizard) handleServerPasswordSet(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		w.wizard.renderError(response, request, http.StatusMethodNotAllowed, "方法不允许", "设置管理员口令只接受提交表单。")
		return
	}
	password := []byte(request.PostFormValue("password"))
	confirmation := []byte(request.PostFormValue("password_confirm"))
	data := w.serverPageData(initializationServerStepSetAdminPassword)
	running, err := w.serveRunning()
	if err != nil {
		data.InitializationError = initializationErrorWithAdvice(err)
		w.render(response, request, http.StatusInternalServerError, "initialization-server-password.tmpl", data)
		return
	}
	if running {
		w.renderServeAlreadyRunning(response, request, "initialization-server-password.tmpl", initializationServerStepSetAdminPassword)
		return
	}
	if err := w.initializer.ValidateAdminPassword(password, confirmation); err != nil {
		data.InitializationError = initializationPlainError(err.Error() + "。")
		w.render(response, request, http.StatusBadRequest, "initialization-server-password.tmpl", data)
		return
	}
	if _, err := w.initializer.SetAdminPassword(password, confirmation, InitializationWriteSource{
		RemoteAddress: remoteIP(request),
	}); err != nil {
		data.InitializationError = initializationErrorWithAdvice(err)
		w.render(response, request, http.StatusInternalServerError, "initialization-server-password.tmpl", data)
		return
	}
	http.Redirect(response, request, "/ui/init/server/install", http.StatusSeeOther)
}

func (w *initializationWizard) serveRunning() (bool, error) {
	probe, err := w.initializer.ProbeServeWebUI()
	if err != nil {
		return false, err
	}
	return probe.Running, nil
}

func (w *initializationWizard) renderServeAlreadyRunning(response http.ResponseWriter, request *http.Request, page string, step initializationServerStep) {
	data := w.serverPageData(step)
	data.InitializationError = &InitializationErrorView{
		Lead:    "serve 已在运行，请到正式 Web UI 操作，或用",
		Command: "sshmgr serve admin set",
		Tail:    "。",
	}
	w.render(response, request, http.StatusConflict, page, data)
}

func (w *initializationWizard) handleServerInstall(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		w.wizard.renderError(response, request, http.StatusMethodNotAllowed, "方法不允许", "安装 serve 步骤只接受 GET 请求。")
		return
	}
	w.render(response, request, http.StatusOK, "initialization-server-install.tmpl", w.serverPageData(initializationServerStepInstallServe))
}

func (w *initializationWizard) serverPageData(step initializationServerStep) pageData {
	data := pageData{
		Title:               step.title(),
		InitializationSteps: step.views(),
	}
	if step == initializationServerStepInstallServe {
		notice, command := initializationInstallCommand(
			w.wizard.cfg.InitializationOperatingSystem,
			w.wizard.cfg.InitializationExecutablePath,
		)
		data.InitializationInstallNotice = notice
		data.InitializationInstallCommand = command
	}
	return data
}

func initializationInstallCommand(operatingSystem, executablePath string) (string, string) {
	if operatingSystem == "" {
		operatingSystem = runtime.GOOS
	}
	if executablePath == "" {
		if resolved, err := os.Executable(); err == nil {
			executablePath = resolved
		} else {
			executablePath = "sshmgr"
		}
	}
	if operatingSystem == "windows" {
		quotedPath := strings.ReplaceAll(executablePath, `"`, `\"`)
		return "在管理员 PowerShell 中运行", `& "` + quotedPath + `" serve install --addr 0.0.0.0:7878`
	}
	quotedPath := "'" + strings.ReplaceAll(executablePath, "'", `'\''`) + "'"
	return "需要管理员权限", "sudo " + quotedPath + " serve install --addr 0.0.0.0:7878"
}

func (w *initializationWizard) handleServerProbe(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		w.wizard.renderError(response, request, http.StatusMethodNotAllowed, "方法不允许", "serve 探测只接受 GET 请求。")
		return
	}
	probe, err := w.initializer.ProbeServeWebUI()
	if err != nil {
		response.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if !probe.Running {
		response.WriteHeader(http.StatusNoContent)
		return
	}
	if request.Header.Get("HX-Request") == "true" {
		response.Header().Set("HX-Redirect", "/ui/init/server/finish")
		response.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(response, request, "/ui/init/server/finish", http.StatusSeeOther)
}

func (w *initializationWizard) handleServerFinish(response http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		w.wizard.renderError(response, request, http.StatusMethodNotAllowed, "方法不允许", "完成页只接受 GET 请求。")
		return
	}
	probe, err := w.initializer.ProbeServeWebUI()
	if err != nil {
		w.wizard.renderError(response, request, http.StatusServiceUnavailable, "探测 serve 失败", "探测 serve 的独立 Web UI 失败，请稍后重试。")
		return
	}
	if !probe.Running {
		http.Redirect(response, request, "/ui/init/server/install", http.StatusSeeOther)
		return
	}
	addresses := orderedServeAddresses(probe.Addresses)
	data := w.serverPageData(initializationServerStepComplete)
	for _, address := range addresses {
		data.InitializationServeAddresses = append(data.InitializationServeAddresses, InitializationServeAddressView{
			URL:       "https://" + net.JoinHostPort(address, strconv.Itoa(probe.Port)) + "/ui/",
			LocalOnly: net.ParseIP(address).IsLoopback(),
		})
	}
	data.InitializationNeedsManualListen = probe.NeedsManualListen
	if !w.writeCompleteServerFinishPage(response, request, data) {
		return
	}
	if request.Method != http.MethodGet {
		return
	}
	if w.wizard.cfg.InitializationComplete == nil && w.wizard.cfg.RequestShutdown == nil {
		return
	}
	w.scheduleShutdown(func() {
		w.sleep(initializationServerShutdownDelay)
		if complete := w.wizard.cfg.InitializationComplete; complete != nil {
			complete(InitializationCompletion{Port: probe.Port, Addresses: addresses})
		}
		if shutdown := w.wizard.cfg.RequestShutdown; shutdown != nil {
			shutdown(ShutdownReasonServerFinish)
		}
	})
}

// scheduleShutdown 只排程一次优雅关闭：完成页或指引页重复刷新时，第一个
// 排程仍然有效，后续调用不再启动新的协程。
func (w *initializationWizard) scheduleShutdown(action func()) {
	if w.shutdownScheduled.CompareAndSwap(false, true) {
		go action()
	}
}

// sleep 经配置注入的睡眠函数等待，未注入时使用标准库；测试注入替身避免真实
// 等待退出延迟。
func (w *initializationWizard) sleep(duration time.Duration) {
	if w.wizard.cfg.Sleep != nil {
		w.wizard.cfg.Sleep(duration)
		return
	}
	time.Sleep(duration)
}

func (w *initializationWizard) writeCompleteServerFinishPage(response http.ResponseWriter, request *http.Request, data pageData) bool {
	data.Title = "权威端初始化完成"
	data.Assets = w.wizard.assets
	data.Caps = w.wizard.caps
	if session := w.wizard.currentSession(request); session != nil {
		data.CSRFToken = session.csrf
		data.Authenticated = true
	}
	return w.wizard.writeCompletePage(response, request, "initialization-server-finish.tmpl", data, "完成页渲染失败")
}

// writeCompletePage 先把整页渲染进缓冲区，再带 Content-Length 写出并刷新，
// 保证浏览器收到完整页面后才触发进程退出；渲染失败时输出错误页并返回假。
func (h *handler) writeCompletePage(response http.ResponseWriter, request *http.Request, page string, data pageData, failureTitle string) bool {
	parsed := h.pages[page]
	if parsed.full == nil {
		h.renderError(response, request, http.StatusInternalServerError, failureTitle, "页面模板加载失败。")
		return false
	}
	var body bytes.Buffer
	if err := parsed.full.ExecuteTemplate(&body, "layout", data); err != nil {
		h.renderError(response, request, http.StatusInternalServerError, failureTitle, "页面渲染失败。")
		return false
	}
	response.Header().Set("Content-Type", "text/html; charset=utf-8")
	response.Header().Set("Content-Length", strconv.Itoa(body.Len()))
	response.WriteHeader(http.StatusOK)
	if _, err := response.Write(body.Bytes()); err != nil {
		return false
	}
	if flusher, ok := response.(http.Flusher); ok {
		flusher.Flush()
	}
	return true
}

func orderedServeAddresses(values []string) []string {
	out := make([]string, 0, len(values))
	var loopback []string
	for _, value := range values {
		if ip := net.ParseIP(value); ip != nil && ip.IsLoopback() {
			loopback = append(loopback, value)
			continue
		}
		out = append(out, value)
	}
	return append(out, loopback...)
}

func (w *initializationWizard) handleClientPairingGuide(response http.ResponseWriter, request *http.Request) {
	// 保留旧网址。它现在直接进入网页加入流程，不再让进程退出。
	http.Redirect(response, request, joinPath, http.StatusSeeOther)
}
