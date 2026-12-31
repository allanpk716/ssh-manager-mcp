package webui

import (
	"net/http"
	"net/url"
	"sort"
	"strings"
)

const (
	commandPolicyPath       = "/ui/command-policy/"
	commandPolicyTestPath   = "/ui/command-policy/test"
	commandPolicyAddPath    = "/ui/command-policy/rules/add"
	commandPolicyDeletePath = "/ui/command-policy/rules/delete"
	commandPolicyTogglePath = "/ui/command-policy/default-rules/toggle"

	commandPolicyDispositionConfirm = "confirm"
	commandPolicyDispositionBlock   = "block"

	commandPolicySystemPOSIX      = "posix"
	commandPolicySystemPowerShell = "powershell"
	commandPolicySystemCmd        = "cmd"
)

// CommandPolicyRule 是危险命令保护页的一条规则。处置使用页面稳定代号：
// confirm 表示先问，block 表示直接拦下。
type CommandPolicyRule struct {
	ID           string
	Custom       bool
	Disposition  string
	Explanation  string
	Alternative  string
	Disabled     bool
	Shells       []string
	Commands     []string
	Args         []string
	PathCategory string
	Regex        string
}

// CommandPolicyDecision 是一次试算的判定结果。
type CommandPolicyDecision struct {
	Disposition string
	RuleID      string
	Explanation string
}

// CommandPolicyRuleInput 是网页新增自定义规则的输入。适用系统为空表示全
// 部系统。
type CommandPolicyRuleInput struct {
	Command     string
	Args        []string
	Disposition string
	Explanation string
	Shells      []string
}

// CommandPolicyWriteSource 描述一次危险命令规则写请求的来源地址。
type CommandPolicyWriteSource struct {
	RemoteAddress string
}

// CommandPolicySource 是危险命令保护页的读取来源。电脑实现按传入实例读
// 本地快照；单机与中心机实现忽略实例。
type CommandPolicySource interface {
	CommandPolicyRules(instance string) ([]CommandPolicyRule, error)
	JudgeCommand(instance, system, command string) (CommandPolicyDecision, error)
}

// CommandPolicyWriter 是危险命令保护页的写操作来源。
type CommandPolicyWriter interface {
	AddCommandPolicyRule(input CommandPolicyRuleInput, source CommandPolicyWriteSource) (string, error)
	DeleteCommandPolicyRule(id string, source CommandPolicyWriteSource) error
	SetDefaultCommandPolicyRuleEnabled(id string, enabled bool, source CommandPolicyWriteSource) error
}

// CommandPolicyRuleView 是模板渲染的一条规则。
type CommandPolicyRuleView struct {
	ID           string
	Custom       bool
	Disposition  string
	Explanation  string
	Alternative  string
	Disabled     bool
	Shells       []string
	Commands     []string
	Args         []string
	PathCategory string
	Regex        string
	Name         string
	Why          string
	Example      string
	SystemText   string
	Advanced     bool
	CanWrite     bool
	CSRFToken    string
}

// CommandPolicyTestView 是试算结果。
type CommandPolicyTestView struct {
	Command     string
	System      string
	SystemText  string
	Disposition string
	ResultText  string
	RuleID      string
	RuleName    string
	Reason      string
}

// CommandPolicyFormView 是新增自定义规则表单的回填数据。
type CommandPolicyFormView struct {
	Command     string
	Args        string
	Disposition string
	Explanation string
	Shells      []string
	Error       string
}

// DispositionSelected 返回下拉框选中状态。
func (v CommandPolicyFormView) DispositionSelected(disposition string) bool {
	if v.Disposition == "" {
		return disposition == commandPolicyDispositionConfirm
	}
	return v.Disposition == disposition
}

// SystemSelected 返回系统复选框选中状态；没有选择时默认全部系统。
func (v CommandPolicyFormView) SystemSelected(system string) bool {
	if len(v.Shells) == 0 {
		return false
	}
	for _, value := range v.Shells {
		if value == system {
			return true
		}
	}
	return false
}

// CommandPolicyPageView 是危险命令保护页的全部数据。
type CommandPolicyPageView struct {
	BlockRules          []CommandPolicyRuleView
	ConfirmRules        []CommandPolicyRuleView
	BlockRulesGeneral   []CommandPolicyRuleView
	BlockRulesWindows   []CommandPolicyRuleView
	ConfirmRulesGeneral []CommandPolicyRuleView
	ConfirmRulesWindows []CommandPolicyRuleView
	WindowsRuleCount    int
	DisabledRuleCount   int
	CustomRules         []CommandPolicyRuleView
	Test                *CommandPolicyTestView
	TestCommand         string
	TestSystem          string
	TestError           string
	Form                CommandPolicyFormView
	Notice              string
}

// ArgsText 返回参数条件的页面展示文字。历史数据可能把多个参数保存在一
// 个字符串里并用逗号分隔，这里统一换成空格，避免读者误以为要输入逗号。
func (v CommandPolicyRuleView) ArgsText() string {
	return strings.Join(commandPolicyDisplayParts(v.Args), " ")
}

// registerCommandPolicyRoutes 注册危险命令保护页。电脑只注册读取与试算
// 路由；写路由不存在。
func (h *handler) registerCommandPolicyRoutes() {
	if h.cfg.CommandPolicy == nil {
		return
	}
	if h.cfg.CommandPolicyWriter == nil {
		h.mux.HandleFunc(commandPolicyPath, h.requireSession(h.handleCommandPolicyReadRoutes))
		return
	}
	h.mux.HandleFunc(commandPolicyPath, h.requireSession(h.handleCommandPolicyPage))
}

// handleCommandPolicyReadRoutes 只允许打开页面；试算也走 POST，因此电脑
// 路由需要单独注册。
func (h *handler) handleCommandPolicyReadRoutes(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == commandPolicyTestPath && r.Method == http.MethodPost {
		h.handleCommandPolicyTest(w, r)
		return
	}
	if r.URL.Path != commandPolicyPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	h.handleCommandPolicyPage(w, r)
}

// handleCommandPolicyPage 渲染页面并分发写操作。
func (h *handler) handleCommandPolicyPage(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case commandPolicyPath:
		h.renderCommandPolicyPage(w, r, http.StatusOK)
	case commandPolicyTestPath:
		if r.Method == http.MethodPost {
			h.handleCommandPolicyTest(w, r)
			return
		}
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "试算命令只接受 POST 请求。")
	case commandPolicyAddPath:
		if r.Method == http.MethodPost {
			h.handleCommandPolicyAdd(w, r)
			return
		}
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "新增规则只接受 POST 请求。")
	case commandPolicyDeletePath:
		if r.Method == http.MethodPost {
			h.handleCommandPolicyDelete(w, r)
			return
		}
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "删除规则只接受 POST 请求。")
	case commandPolicyTogglePath:
		if r.Method == http.MethodPost {
			h.handleCommandPolicyToggle(w, r)
			return
		}
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "关闭或重新开启规则只接受 POST 请求。")
	default:
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
	}
}

// renderCommandPolicyPage 读取规则并渲染页面。
func (h *handler) renderCommandPolicyPage(w http.ResponseWriter, r *http.Request, status int) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "危险命令保护页只接受 GET 请求。")
		return
	}
	view, err := h.commandPolicyPage(r)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取危险命令规则失败", "读取危险命令规则失败，请稍后重试。")
		return
	}
	h.renderPage(w, r, status, "command-policy.tmpl", pageData{
		Title: "危险命令保护", CommandPolicy: view,
	})
}

// commandPolicyPage 组装页面数据。
func (h *handler) commandPolicyPage(r *http.Request) (*CommandPolicyPageView, error) {
	rules, err := h.cfg.CommandPolicy.CommandPolicyRules(h.requestClientInstance(r))
	if err != nil {
		return nil, err
	}
	view := &CommandPolicyPageView{
		BlockRules:   make([]CommandPolicyRuleView, 0, len(rules)),
		ConfirmRules: make([]CommandPolicyRuleView, 0, len(rules)),
		CustomRules:  make([]CommandPolicyRuleView, 0, len(rules)),
		TestSystem:   commandPolicySystemPOSIX,
		Form: CommandPolicyFormView{
			Disposition: commandPolicyDispositionConfirm,
		},
	}
	for _, rule := range rules {
		row := commandPolicyRuleView(rule)
		switch {
		case rule.Custom:
			view.CustomRules = append(view.CustomRules, row)
		case rule.Disposition == commandPolicyDispositionBlock:
			view.BlockRules = append(view.BlockRules, row)
		case rule.Disposition == commandPolicyDispositionConfirm:
			view.ConfirmRules = append(view.ConfirmRules, row)
		}
	}
	canWrite := h.caps.CanWrite
	csrfToken := h.commandPolicyCSRFToken(r)
	for i := range view.BlockRules {
		view.BlockRules[i].CanWrite = canWrite
		view.BlockRules[i].CSRFToken = csrfToken
	}
	for i := range view.ConfirmRules {
		view.ConfirmRules[i].CanWrite = canWrite
		view.ConfirmRules[i].CSRFToken = csrfToken
	}
	for i := range view.CustomRules {
		view.CustomRules[i].CanWrite = canWrite
		view.CustomRules[i].CSRFToken = csrfToken
	}
	view.BlockRulesGeneral = commandPolicyRulesForSystems(view.BlockRules, false)
	view.BlockRulesWindows = commandPolicyRulesForSystems(view.BlockRules, true)
	view.ConfirmRulesGeneral = commandPolicyRulesForSystems(view.ConfirmRules, false)
	view.ConfirmRulesWindows = commandPolicyRulesForSystems(view.ConfirmRules, true)
	view.WindowsRuleCount = len(view.BlockRulesWindows) + len(view.ConfirmRulesWindows)
	view.DisabledRuleCount = commandPolicyDisabledRuleCount(view.BlockRules) + commandPolicyDisabledRuleCount(view.ConfirmRules)
	query := r.URL.Query()
	if id := query.Get("added"); id != "" {
		ruleName := id
		for _, rule := range view.CustomRules {
			if rule.ID == id {
				ruleName = rule.Name
				break
			}
		}
		view.Notice = "已添加规则：" + ruleName + "。可以在上面试一条命令，确认它会先问你或被拦下。"
	}
	if id := query.Get("rule"); id != "" {
		if query.Get("state") == "off" {
			view.Notice = "已关闭内置规则 " + id + "。"
		} else {
			view.Notice = "已重新开启内置规则 " + id + "。"
		}
	}
	if query.Get("reverify") == "1" {
		view.Form.Error = "修改规则前需要重新验证管理密码。"
	}
	return view, nil
}

// commandPolicyRulesForSystems 按适用系统拆分内置规则。Windows 专用规则
// 在页面上收进单独的折叠组，通用规则保持原顺序。
func commandPolicyRulesForSystems(rules []CommandPolicyRuleView, windows bool) []CommandPolicyRuleView {
	out := make([]CommandPolicyRuleView, 0, len(rules))
	for _, rule := range rules {
		if strings.Contains(rule.SystemText, "Windows") == windows {
			out = append(out, rule)
		}
	}
	return out
}

func commandPolicyDisabledRuleCount(rules []CommandPolicyRuleView) int {
	count := 0
	for _, rule := range rules {
		if rule.Disabled {
			count++
		}
	}
	return count
}

// commandPolicyCSRFToken 返回当前会话的防跨站请求伪造令牌。
func (h *handler) commandPolicyCSRFToken(r *http.Request) string {
	if sess := h.currentSession(r); sess != nil {
		return sess.csrf
	}
	if sess := h.currentAuthoritySession(r); sess != nil {
		return sess.csrf
	}
	return ""
}

// handleCommandPolicyTest 处理试算表单。这里只做判断，绝不执行命令。
func (h *handler) handleCommandPolicyTest(w http.ResponseWriter, r *http.Request) {
	command := strings.TrimSpace(r.PostFormValue("command"))
	system := r.PostFormValue("system")
	if command == "" {
		h.renderCommandPolicyTestError(w, r, "请先输入一条命令。", command, system)
		return
	}
	if !commandPolicyKnownSystem(system) {
		h.renderCommandPolicyTestError(w, r, "请选择命令适用的系统。", command, system)
		return
	}
	decision, err := h.cfg.CommandPolicy.JudgeCommand(h.requestClientInstance(r), system, command)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "试算命令失败", "试算命令失败，请稍后重试。")
		return
	}
	rules, err := h.cfg.CommandPolicy.CommandPolicyRules(h.requestClientInstance(r))
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取危险命令规则失败", "读取危险命令规则失败，请稍后重试。")
		return
	}
	view, err := h.commandPolicyPage(r)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取危险命令规则失败", "读取危险命令规则失败，请稍后重试。")
		return
	}
	view.Test = commandPolicyTestView(command, system, decision, rules)
	view.TestCommand = command
	view.TestSystem = system
	h.renderPage(w, r, http.StatusOK, "command-policy.tmpl", pageData{
		Title: "危险命令保护", CommandPolicy: view,
	})
}

// renderCommandPolicyTestError 重新渲染试算表单并给出错误。
func (h *handler) renderCommandPolicyTestError(w http.ResponseWriter, r *http.Request, message, command, system string) {
	view, err := h.commandPolicyPage(r)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取危险命令规则失败", "读取危险命令规则失败，请稍后重试。")
		return
	}
	view.TestCommand = command
	if commandPolicyKnownSystem(system) {
		view.TestSystem = system
	}
	view.TestError = message
	h.renderPage(w, r, http.StatusBadRequest, "command-policy.tmpl", pageData{
		Title: "危险命令保护", CommandPolicy: view,
	})
}

// handleCommandPolicyAdd 处理新增自定义规则。
func (h *handler) handleCommandPolicyAdd(w http.ResponseWriter, r *http.Request) {
	form := commandPolicyForm(r)
	if message := commandPolicyFormError(form); message != "" {
		h.renderCommandPolicyFormError(w, r, http.StatusBadRequest, form, message)
		return
	}
	if !h.requireRecentReverify(w, r, commandPolicyPath+"?reverify=1") {
		return
	}
	id, err := h.cfg.CommandPolicyWriter.AddCommandPolicyRule(
		commandPolicyRuleInput(form),
		CommandPolicyWriteSource{RemoteAddress: remoteIP(r)},
	)
	if err != nil {
		h.renderCommandPolicyFormError(w, r, http.StatusBadRequest, form, "保存规则失败："+err.Error())
		return
	}
	http.Redirect(w, r, commandPolicyPath+"?added="+url.QueryEscape(id), http.StatusSeeOther)
}

// handleCommandPolicyDelete 处理删除自定义规则。
func (h *handler) handleCommandPolicyDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PostFormValue("id"))
	if id == "" || r.PostFormValue("confirm") != "1" {
		h.renderCommandPolicyFormError(w, r, http.StatusBadRequest, commandPolicyForm(r), "删除前请勾选确认。")
		return
	}
	if !h.requireRecentReverify(w, r, commandPolicyPath+"?reverify=1") {
		return
	}
	if err := h.cfg.CommandPolicyWriter.DeleteCommandPolicyRule(id, CommandPolicyWriteSource{RemoteAddress: remoteIP(r)}); err != nil {
		h.renderCommandPolicyFormError(w, r, http.StatusBadRequest, commandPolicyForm(r), "删除规则失败："+err.Error())
		return
	}
	http.Redirect(w, r, commandPolicyPath, http.StatusSeeOther)
}

// handleCommandPolicyToggle 处理关闭或重新开启内置规则。
func (h *handler) handleCommandPolicyToggle(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PostFormValue("id"))
	enabled := r.PostFormValue("enabled") == "1"
	if id == "" || (!enabled && r.PostFormValue("confirm") != "1") {
		h.renderCommandPolicyFormError(w, r, http.StatusBadRequest, commandPolicyForm(r), "关闭前请勾选确认。")
		return
	}
	if !h.requireRecentReverify(w, r, commandPolicyPath+"?reverify=1") {
		return
	}
	if err := h.cfg.CommandPolicyWriter.SetDefaultCommandPolicyRuleEnabled(
		id, enabled, CommandPolicyWriteSource{RemoteAddress: remoteIP(r)},
	); err != nil {
		h.renderCommandPolicyFormError(w, r, http.StatusBadRequest, commandPolicyForm(r), "修改内置规则失败："+err.Error())
		return
	}
	state := "on"
	if !enabled {
		state = "off"
	}
	http.Redirect(w, r, commandPolicyPath+"?rule="+url.QueryEscape(id)+"&state="+state, http.StatusSeeOther)
}

// renderCommandPolicyFormError 重新渲染页面并保留新增表单内容。
func (h *handler) renderCommandPolicyFormError(w http.ResponseWriter, r *http.Request, status int, form CommandPolicyFormView, message string) {
	view, err := h.commandPolicyPage(r)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取危险命令规则失败", "读取危险命令规则失败，请稍后重试。")
		return
	}
	form.Error = message
	view.Form = form
	h.renderPage(w, r, status, "command-policy.tmpl", pageData{
		Title: "危险命令保护", CommandPolicy: view,
	})
}

// commandPolicyForm 从请求读取新增规则表单。
func commandPolicyForm(r *http.Request) CommandPolicyFormView {
	return CommandPolicyFormView{
		Command:     strings.TrimSpace(r.PostFormValue("command")),
		Args:        strings.TrimSpace(r.PostFormValue("args")),
		Disposition: r.PostFormValue("disposition"),
		Explanation: strings.TrimSpace(r.PostFormValue("reason")),
		Shells:      commandPolicySystems(r.PostForm["system"]),
	}
}

// commandPolicyRuleInput 把表单转换成写来源输入。
func commandPolicyRuleInput(form CommandPolicyFormView) CommandPolicyRuleInput {
	disposition := form.Disposition
	if disposition != commandPolicyDispositionBlock {
		disposition = commandPolicyDispositionConfirm
	}
	return CommandPolicyRuleInput{
		Command: form.Command, Args: strings.Fields(form.Args),
		Disposition: disposition, Explanation: form.Explanation, Shells: form.Shells,
	}
}

// commandPolicyFormError 返回可直接展示的表单校验错误；空串表示通过。
func commandPolicyFormError(form CommandPolicyFormView) string {
	if form.Command == "" {
		return "请填写命令名。"
	}
	if form.Explanation == "" {
		return "请填写原因。AI 被拦下时会看到这句话。"
	}
	if form.Disposition != commandPolicyDispositionConfirm && form.Disposition != commandPolicyDispositionBlock {
		return "请选择处理方式。"
	}
	return ""
}

// commandPolicySystems 只保留已知系统。
func commandPolicySystems(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if commandPolicyKnownSystem(value) {
			out = append(out, value)
		}
	}
	return out
}

// commandPolicyKnownSystem 报告系统代号是否已知。
func commandPolicyKnownSystem(system string) bool {
	switch system {
	case commandPolicySystemPOSIX, commandPolicySystemPowerShell, commandPolicySystemCmd:
		return true
	default:
		return false
	}
}

// commandPolicyRuleView 为一条规则补齐页面文案。
func commandPolicyRuleView(rule CommandPolicyRule) CommandPolicyRuleView {
	view := CommandPolicyRuleView{
		ID: rule.ID, Custom: rule.Custom, Disposition: rule.Disposition,
		Explanation: rule.Explanation, Alternative: rule.Alternative,
		Disabled: rule.Disabled, Shells: rule.Shells, Commands: rule.Commands,
		Args: rule.Args, PathCategory: rule.PathCategory, Regex: rule.Regex,
		SystemText: commandPolicySystemText(rule.Shells),
		Advanced:   rule.PathCategory != "" || rule.Regex != "",
	}
	if rule.Custom {
		view.Name = commandPolicyCustomRuleTitle(rule)
		view.Why = rule.Explanation
		view.Example = strings.Join(append(append([]string{}, rule.Commands...), rule.Args...), " ")
		return view
	}
	copyData := commandPolicyBuiltInRuleCopy[rule.ID]
	view.Name = copyData.Name
	view.Why = copyData.Why
	view.Example = copyData.Example
	if view.Name == "" {
		view.Name = rule.ID
	}
	if view.Why == "" {
		view.Why = rule.Explanation
	}
	if copyData.Systems != "" {
		view.SystemText = copyData.Systems
	}
	return view
}

// commandPolicyCustomRuleTitle 用页面输入的命令名和参数条件拼出规则标题。
// 这样不用打开详情就能知道这条规则管哪条命令。
func commandPolicyCustomRuleTitle(rule CommandPolicyRule) string {
	parts := append(commandPolicyDisplayParts(rule.Commands), commandPolicyDisplayParts(rule.Args)...)
	title := strings.Join(parts, " ")
	if strings.TrimSpace(title) == "" {
		return "自定义规则"
	}
	return title
}

// commandPolicyDisplayParts 把历史数据里用逗号连在一起的参数拆开，页面始终
// 按空格展示；存储格式和判定逻辑不变。
func commandPolicyDisplayParts(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, strings.Fields(strings.ReplaceAll(value, ",", " "))...)
	}
	return out
}

// commandPolicyTestView 把判定结果转换成中文展示。
func commandPolicyTestView(command, system string, decision CommandPolicyDecision, rules []CommandPolicyRule) *CommandPolicyTestView {
	view := &CommandPolicyTestView{
		Command: command, System: system, SystemText: commandPolicySystemText([]string{system}),
		Disposition: decision.Disposition, RuleID: decision.RuleID,
	}
	switch decision.Disposition {
	case commandPolicyDispositionBlock:
		view.ResultText = "会被拦下"
	case commandPolicyDispositionConfirm:
		view.ResultText = "会先问你"
	default:
		view.ResultText = "会直接执行"
	}
	for _, rule := range rules {
		if rule.ID == decision.RuleID {
			if rule.Custom {
				view.RuleName = rule.ID
			} else {
				view.RuleName = commandPolicyBuiltInRuleCopy[rule.ID].Name
			}
			break
		}
	}
	if view.RuleName == "" {
		view.RuleName = decision.RuleID
	}
	if decision.Disposition == "" {
		view.Reason = "这条命令没有命中危险命令规则。"
		return view
	}
	if copyData := commandPolicyBuiltInRuleCopy[decision.RuleID]; copyData.Why != "" {
		view.Reason = copyData.Why
	} else {
		view.Reason = decision.Explanation
	}
	return view
}

// commandPolicySystemText 返回适用系统文字；空列表表示全部系统。
func commandPolicySystemText(systems []string) string {
	if len(systems) == 0 {
		return "全部系统"
	}
	labels := make([]string, 0, len(systems))
	for _, system := range systems {
		switch system {
		case commandPolicySystemPOSIX:
			labels = append(labels, "Linux / macOS")
		case commandPolicySystemPowerShell:
			labels = append(labels, "Windows PowerShell")
		case commandPolicySystemCmd:
			labels = append(labels, "Windows cmd")
		default:
			labels = append(labels, system)
		}
	}
	sort.Strings(labels)
	return strings.Join(labels, "、")
}
