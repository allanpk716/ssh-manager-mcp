package webui

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"ssh-manager-mcp/internal/joinaddress"
	"strconv"
	"strings"
	"time"
)

const (
	joinPath        = "/ui/join/"
	joinSearchPath  = "/ui/join/search"
	joinStartPath   = "/ui/join/start"
	joinWaitingPath = "/ui/join/waiting"
	joinStatusPath  = "/ui/join/status"
	joinConfirmPath = "/ui/join/confirm"
	joinCancelPath  = "/ui/join/cancel"
)

// JoinPhase is the state of the one in-flight join request.
type JoinPhase string

const (
	JoinPhaseIdle         JoinPhase = "idle"
	JoinPhaseStarting     JoinPhase = "starting"
	JoinPhaseWaiting      JoinPhase = "waiting"
	JoinPhaseApproved     JoinPhase = "approved"
	JoinPhaseConfirming   JoinPhase = "confirming"
	JoinPhaseComplete     JoinPhase = "complete"
	JoinPhaseNeedsReplace JoinPhase = "needs-replace"
	JoinPhaseFailed       JoinPhase = "failed"
)

// JoinCenter is one center machine found on the local network.
type JoinCenter struct {
	Name           string
	Address        string
	DisplayAddress string
	Selected       bool
}

// JoinStart describes one join request. Address is the complete join address
// with a certificate fingerprint.
type JoinStart struct {
	ComputerName      string
	Address           string
	AddressFromManual bool
	ReplaceOld        bool
}

// JoinFailureKind maps an underlying failure to plain-language advice.
type JoinFailureKind string

const (
	JoinFailureConnection       JoinFailureKind = "connection"
	JoinFailureNameUsed         JoinFailureKind = "name-used"
	JoinFailureManualProject    JoinFailureKind = "manual-project"
	JoinFailureEnded            JoinFailureKind = "ended"
	JoinFailureTimeout          JoinFailureKind = "timeout"
	JoinFailureFingerprint      JoinFailureKind = "fingerprint"
	JoinFailureMissingFingerpr  JoinFailureKind = "missing-fingerprint"
	JoinFailureBusy             JoinFailureKind = "busy"
	JoinFailureWriteInterrupted JoinFailureKind = "write-interrupted"
	JoinFailureCanceled         JoinFailureKind = "canceled"
	JoinFailureOther            JoinFailureKind = "other"
)

// JoinFailure carries a classified failure and its folded technical detail.
type JoinFailure struct {
	Kind            JoinFailureKind
	TechnicalDetail string
}

// JoinStatus is the safe view of an in-flight join request. It never carries a
// project token, a device code, or a pairing request identifier.
type JoinStatus struct {
	Phase        JoinPhase
	ComputerName string
	// CenterAddress is the normalized URL for display; it deliberately has
	// no certificate fingerprint.
	CenterAddress string
	// JoinAddress is the complete address including the #sha256:
	// certificate fingerprint. The replace confirmation resubmits exactly
	// this address because the fingerprint is mandatory.
	JoinAddress string
	// AddressFromManual reports that the user typed the join address by
	// hand rather than choosing a center machine from the search results.
	AddressFromManual bool
	SAS               string
	// ExpiresAt is the current phase deadline: while waiting for approval
	// it is the enroll deadline; after approval it is the finish deadline.
	ExpiresAt time.Time
	// DeadlineEstimated reports that the finish deadline was estimated
	// locally because the pairing protocol does not return it.
	DeadlineEstimated bool
	NeedsReplace      bool
	Failure           *JoinFailure
	Finished          bool
}

// Joiner is the page-level interface for joining a center machine.
type Joiner interface {
	DefaultComputerName() string
	SearchCenters(request *http.Request) ([]JoinCenter, error)
	StartJoin(request JoinStart) (JoinStatus, error)
	JoinStatus() JoinStatus
	ConfirmJoin() (JoinStatus, error)
	CancelJoin() error
}

// PairProjectTokenSource reads the project token from the local pairing file.
type PairProjectTokenSource interface {
	PairProjectToken(instance string) (string, error)
}

// JoinFindView is the first join page.
type JoinFindView struct {
	DefaultComputerName string
	ComputerName        string
	Address             string
	ManualAddress       string
	ManualAddressOpen   bool
	ReplaceOld          bool
	FocusName           bool
	Warning             string
	Error               string
	TechnicalDetail     string
}

// JoinSearchView is the htmx fragment for network search results.
type JoinSearchView struct {
	Centers         []JoinCenter
	Error           string
	TechnicalDetail string
}

// JoinStatusView is the waiting or confirmation page.
type JoinStatusView struct {
	Phase           JoinPhase
	ComputerName    string
	CenterAddress   string
	SAS             string
	SASDisplay      string
	RemainingText   string
	Warning         string
	ErrorText       string
	NextActionText  string
	NextActionHref  string
	TechnicalDetail string
}

// registerJoinRoutes registers the join flow. It is used by both the
// initialization wizard and an already-joined client that must rejoin.
func (h *handler) registerJoinRoutes() {
	h.mux.HandleFunc("/ui/join", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, joinPath, http.StatusSeeOther)
	})
	h.mux.HandleFunc(joinPath, h.requireSession(h.handleJoinPage))
	h.mux.HandleFunc(joinSearchPath, h.requireSession(h.handleJoinSearch))
	h.mux.HandleFunc(joinStartPath, h.requireSession(h.handleJoinStart))
	h.mux.HandleFunc(joinWaitingPath, h.requireSession(h.handleJoinWaiting))
	h.mux.HandleFunc(joinStatusPath, h.requireSession(h.handleJoinStatus))
	h.mux.HandleFunc(joinConfirmPath, h.requireSession(h.handleJoinConfirm))
	h.mux.HandleFunc(joinCancelPath, h.requireSession(h.handleJoinCancel))
}

func (h *handler) handleJoinPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != joinPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "加入中心机页只接受 GET 请求。")
		return
	}
	if h.cfg.Joiner == nil {
		h.renderError(w, r, http.StatusInternalServerError, "加入功能不可用", "这台电脑还没有接入加入功能。请重新运行 sshmgr ui。")
		return
	}
	status := h.cfg.Joiner.JoinStatus()
	switch status.Phase {
	case JoinPhaseStarting, JoinPhaseWaiting, JoinPhaseApproved, JoinPhaseConfirming:
		// 等批准时关掉页面再打开，要回到显示 6 位数字的页面。
		http.Redirect(w, r, joinWaitingPath, http.StatusSeeOther)
		return
	}
	if status.Phase == JoinPhaseNeedsReplace {
		address := status.JoinAddress
		if address == "" {
			address = status.CenterAddress
		}
		h.renderJoinFind(w, r, &JoinFindView{
			DefaultComputerName: h.cfg.Joiner.DefaultComputerName(),
			ComputerName:        status.ComputerName,
			Address:             address,
			ManualAddress:       joinReplaceManualAddress(status),
			ManualAddressOpen:   status.AddressFromManual,
			ReplaceOld:          true,
			Warning:             joinReplaceWarning,
		})
		return
	}
	focusName := r.URL.Query().Get("focus") == "name"
	computerName := h.cfg.Joiner.DefaultComputerName()
	if status.Phase == JoinPhaseFailed && status.Failure != nil &&
		status.Failure.Kind == JoinFailureNameUsed && status.ComputerName != "" {
		computerName = status.ComputerName
	}
	h.renderJoinFind(w, r, &JoinFindView{
		DefaultComputerName: h.cfg.Joiner.DefaultComputerName(),
		ComputerName:        computerName,
		FocusName:           focusName,
	})
}

func (h *handler) renderJoinFind(w http.ResponseWriter, r *http.Request, view *JoinFindView) {
	h.renderJoinFindWithStatus(w, r, http.StatusOK, view)
}

func (h *handler) renderJoinFindWithStatus(w http.ResponseWriter, r *http.Request, status int, view *JoinFindView) {
	h.renderPage(w, r, status, "join-find.tmpl", pageData{
		Title: "加入中心机", JoinFind: view,
	})
}

func (h *handler) handleJoinSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "搜索中心机只接受 GET 请求。")
		return
	}
	if h.cfg.Joiner == nil {
		h.renderError(w, r, http.StatusInternalServerError, "搜索失败", "加入功能不可用，请重新运行 sshmgr ui。")
		return
	}
	view := &JoinSearchView{}
	centers, err := h.cfg.Joiner.SearchCenters(r)
	if err != nil {
		view.Error = "现在找不到中心机。请确认中心机正在运行，然后点「再找一次」。"
		view.TechnicalDetail = joinTechnicalDetail(err)
	} else {
		view.Centers = centers
		selectedAddress := strings.TrimSpace(r.URL.Query().Get("address"))
		selectedFound := false
		for index := range view.Centers {
			if selectedAddress != "" && view.Centers[index].Address == selectedAddress {
				view.Centers[index].Selected = true
				selectedFound = true
			}
		}
		if !selectedFound && len(view.Centers) > 0 {
			view.Centers[0].Selected = true
		}
	}
	h.renderPage(w, r, http.StatusOK, "join-search.tmpl", pageData{
		Title: "找中心机", JoinSearch: view,
	})
}

func (h *handler) handleJoinStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "申请加入只接受提交表单。")
		return
	}
	if h.cfg.Joiner == nil {
		h.renderError(w, r, http.StatusInternalServerError, "申请加入失败", "加入功能不可用，请重新运行 sshmgr ui。")
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderError(w, r, http.StatusBadRequest, "申请加入失败", "表单无法解析，请刷新页面后重试。")
		return
	}
	manualAddress := strings.TrimSpace(r.PostFormValue("manual_address"))
	view := &JoinFindView{
		DefaultComputerName: h.cfg.Joiner.DefaultComputerName(),
		ComputerName:        strings.TrimSpace(r.PostFormValue("name")),
	}
	view.Address = strings.TrimSpace(r.PostFormValue("address"))
	view.ManualAddress = manualAddress
	view.ManualAddressOpen = view.ManualAddress != ""
	if manualAddress != "" {
		view.Address = manualAddress
	}
	if view.ComputerName == "" {
		view.ComputerName = view.DefaultComputerName
	}
	if view.Address == "" {
		view.Error = "请先选一台中心机，或者填写加入地址。"
		h.renderJoinFindWithStatus(w, r, http.StatusBadRequest, view)
		return
	}
	status, err := h.cfg.Joiner.StartJoin(JoinStart{
		ComputerName:      view.ComputerName,
		Address:           view.Address,
		AddressFromManual: manualAddress != "",
		ReplaceOld:        r.PostFormValue("replace_old") == "1",
	})
	if status.NeedsReplace {
		view.Warning = joinReplaceWarning
		view.ReplaceOld = view.ComputerName == status.ComputerName
		if status.JoinAddress != "" {
			view.Address = status.JoinAddress
		}
		view.ManualAddress = joinReplaceManualAddress(status)
		view.ManualAddressOpen = view.ManualAddress != ""
		h.renderJoinFind(w, r, view)
		return
	}
	if err != nil {
		view.Error = joinFailureText(err)
		view.TechnicalDetail = joinTechnicalDetail(err)
		h.renderJoinFind(w, r, view)
		return
	}
	http.Redirect(w, r, joinWaitingPath, http.StatusSeeOther)
}

func (h *handler) handleJoinWaiting(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != joinWaitingPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "等待批准页只接受 GET 请求。")
		return
	}
	h.renderJoinStatusPage(w, r)
}

func (h *handler) handleJoinStatus(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != joinStatusPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "读取状态只接受 GET 请求。")
		return
	}
	h.renderJoinStatusPage(w, r)
}

func (h *handler) renderJoinStatusPage(w http.ResponseWriter, r *http.Request) {
	if h.cfg.Joiner == nil {
		h.renderError(w, r, http.StatusInternalServerError, "加入状态不可用", "加入功能不可用，请重新运行 sshmgr ui。")
		return
	}
	status := h.cfg.Joiner.JoinStatus()
	if status.Phase == JoinPhaseIdle || status.Phase == JoinPhaseNeedsReplace {
		http.Redirect(w, r, joinPath, http.StatusSeeOther)
		return
	}
	view := joinStatusView(status, h.cfg.now())
	page := "join-waiting.tmpl"
	if r.URL.Path == joinStatusPath {
		page = "join-status.tmpl"
	}
	h.renderPage(w, r, http.StatusOK, page, pageData{
		Title: "等待中心机批准", JoinStatus: view,
	})
}

func (h *handler) handleJoinConfirm(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != joinConfirmPath || r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "确认数字只接受提交表单。")
		return
	}
	if h.cfg.Joiner == nil {
		h.renderError(w, r, http.StatusInternalServerError, "完成加入失败", "加入功能不可用，请重新运行 sshmgr ui。")
		return
	}
	status, err := h.cfg.Joiner.ConfirmJoin()
	if err != nil || !status.Finished {
		view := joinStatusView(h.cfg.Joiner.JoinStatus(), h.cfg.now())
		if err != nil {
			view.ErrorText = joinFailureText(err)
			view.TechnicalDetail = joinTechnicalDetail(err)
		}
		h.renderPage(w, r, http.StatusBadRequest, "join-waiting.tmpl", pageData{
			Title: "加入中心机失败", JoinStatus: view,
		})
		return
	}
	if h.cfg.JoinComplete != nil {
		h.cfg.JoinComplete(r, status.ComputerName)
	} else if h.cfg.Role == RoleClient {
		h.setSessionClientInstance(r, status.ComputerName)
	}
	http.Redirect(w, r, "/ui/assistants/new?joined=1", http.StatusSeeOther)
}

func (h *handler) handleJoinCancel(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != joinCancelPath || r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "取消加入只接受提交表单。")
		return
	}
	if h.cfg.Joiner == nil {
		h.renderError(w, r, http.StatusInternalServerError, "取消失败", "加入功能不可用，请重新运行 sshmgr ui。")
		return
	}
	if err := h.cfg.Joiner.CancelJoin(); err != nil {
		view := joinStatusView(h.cfg.Joiner.JoinStatus(), h.cfg.now())
		view.ErrorText = joinCancelFailureText(err)
		view.TechnicalDetail = joinTechnicalDetail(err)
		h.renderPage(w, r, http.StatusBadRequest, "join-waiting.tmpl", pageData{
			Title: "取消加入", JoinStatus: view,
		})
		return
	}
	http.Redirect(w, r, joinPath, http.StatusSeeOther)
}

func joinCancelFailureText(err error) string {
	if strings.Contains(err.Error(), "正在完成") {
		return "正在完成，请稍等。"
	}
	return "这次申请已经结束。"
}

func joinStatusView(status JoinStatus, now time.Time) *JoinStatusView {
	view := &JoinStatusView{
		Phase:         status.Phase,
		ComputerName:  status.ComputerName,
		CenterAddress: status.CenterAddress,
		SAS:           status.SAS,
		SASDisplay:    formatSAS(status.SAS),
	}
	if status.Phase == JoinPhaseApproved && status.DeadlineEstimated {
		// 与中心机的批准后完成时限一致（300 秒）；协议没有返回确切
		// 截止时间，只能给出整句时限提示。
		view.RemainingText = "请在 5 分钟内完成"
	} else if !status.ExpiresAt.IsZero() && status.ExpiresAt.After(now) {
		view.RemainingText = "剩余 " + joinDurationText(status.ExpiresAt.Sub(now))
	} else if status.Phase == JoinPhaseWaiting || status.Phase == JoinPhaseStarting {
		view.RemainingText = "剩余 0 秒"
	}
	if status.Failure != nil {
		view.ErrorText = joinFailureTextForKind(status.Failure.Kind)
		view.TechnicalDetail = status.Failure.TechnicalDetail
		view.NextActionText, view.NextActionHref = joinFailureAction(status.Failure.Kind)
	}
	if status.Phase == JoinPhaseFailed && view.NextActionText == "" {
		view.NextActionText, view.NextActionHref = "重新申请加入", joinPath
	}
	return view
}

const joinReplaceWarning = "继续会替换这台电脑上同名电脑的旧授权：加入成功后，旧授权立即失效，中心机只承认这次加入的授权；加入失败时旧授权不会被删除。"

// joinReplaceManualAddress returns what the manual address box shows on a
// replace confirmation: the complete join address only when the user typed it
// by hand. An address chosen from the search results stays in the search list
// instead, and the refreshed search reselects the same center machine.
func joinReplaceManualAddress(status JoinStatus) string {
	if status.AddressFromManual {
		return status.JoinAddress
	}
	return ""
}

func joinFailureAction(kind JoinFailureKind) (string, string) {
	switch kind {
	case JoinFailureNameUsed:
		return "换个名字再申请", joinPath + "?focus=name"
	case JoinFailureManualProject:
		return "换个名字再申请", joinPath + "?focus=name"
	case JoinFailureWriteInterrupted:
		return "打开主页", "/ui/"
	default:
		return "重新申请加入", joinPath
	}
}

func formatSAS(value string) string {
	value = strings.TrimSpace(value)
	if len(value) == 6 {
		return value[:3] + " " + value[3:]
	}
	return value
}

func joinDurationText(duration time.Duration) string {
	if duration < 0 {
		duration = 0
	}
	minutes := int(duration.Minutes())
	seconds := int(duration.Seconds()) % 60
	if minutes == 0 {
		return "不到 1 分钟"
	}
	if seconds == 0 {
		return "约 " + strconv.Itoa(minutes) + " 分钟"
	}
	return "约 " + strconv.Itoa(minutes) + " 分钟"
}

func joinFailureText(err error) string {
	return joinFailureTextForKind(joinFailureKind(err))
}

// JoinFailureForError lets the command-line adapter classify an underlying
// pairing error before putting it into the safe status view.
func JoinFailureForError(err error) JoinFailure {
	return JoinFailure{Kind: joinFailureKind(err), TechnicalDetail: joinTechnicalDetail(err)}
}

func joinFailureKind(err error) JoinFailureKind {
	switch {
	case errors.Is(err, joinaddress.ErrMissingFingerprint):
		return JoinFailureMissingFingerpr
	case strings.Contains(strings.ToLower(err.Error()), "pairing request ended"):
		return JoinFailureEnded
	case strings.Contains(strings.ToLower(err.Error()), "approval window"):
		return JoinFailureTimeout
	case errors.Is(err, context.Canceled):
		return JoinFailureCanceled
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "no certificate fingerprint"), strings.Contains(message, "缺少证书指纹"):
		return JoinFailureMissingFingerpr
	case strings.Contains(message, "419"), strings.Contains(message, "device name") && strings.Contains(message, "in use"):
		return JoinFailureNameUsed
	case strings.Contains(message, "同名的手工项目"):
		return JoinFailureManualProject
	case strings.Contains(message, "429"), strings.Contains(message, "rate limited"), strings.Contains(message, "queue full"):
		return JoinFailureBusy
	case strings.Contains(message, "fingerprint"), strings.Contains(message, "pin"), strings.Contains(message, "spki"), strings.Contains(message, "certificate"):
		return JoinFailureFingerprint
	case strings.Contains(message, "connection refused"), strings.Contains(message, "timeout"), strings.Contains(message, "unreachable"), strings.Contains(message, "no route"), strings.Contains(message, "connect"):
		return JoinFailureConnection
	case strings.Contains(message, "first pull failed"), strings.Contains(message, "persist cache"), strings.Contains(message, "write pair"), strings.Contains(message, "mcp.json"):
		return JoinFailureWriteInterrupted
	default:
		return JoinFailureOther
	}
}

func joinFailureTextForKind(kind JoinFailureKind) string {
	switch kind {
	case JoinFailureConnection:
		return "连不上中心机。请检查地址有没有抄错、防火墙有没有放行，然后点「重新申请加入」。"
	case JoinFailureNameUsed:
		return "这个名字已经被用了。如果就是这台电脑以前加入过：请管理员在中心机的「电脑」页移除旧的那台，再重新申请。如果是另一台电脑：换一个名字再申请。"
	case JoinFailureManualProject:
		return "中心机上有一个同名的手工项目，不能自动接管。请换一个电脑名，或请管理员先处理那个项目。"
	case JoinFailureEnded:
		return "这次申请被拒绝或已经过期。请回到上一页重新申请。"
	case JoinFailureTimeout:
		return "等待超过 10 分钟。请回到上一页重新申请。"
	case JoinFailureFingerprint:
		return "中心机的证书指纹不一致。为安全起见已停止。请重新复制完整加入地址。"
	case JoinFailureMissingFingerpr:
		return "加入地址缺少证书指纹。请复制完整的一串，末尾应像 #sha256:后跟 64 位字符。"
	case JoinFailureBusy:
		return "中心机现在太忙。请等一分钟，然后点「重新申请加入」。"
	case JoinFailureWriteInterrupted:
		return "加入的最后一步中断了。凭据可能已经保存。请重新运行 sshmgr ui，打开主页后点「立即同步」。"
	case JoinFailureCanceled:
		return "这次申请已经取消。需要加入时请重新申请。"
	default:
		return "加入没有完成。请点「重新申请加入」；如果仍然失败，请把下面的技术细节发给管理员。"
	}
}

func joinAddressHostAndPort(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Host == "" {
		return rawURL
	}
	return parsed.Host
}

func joinTechnicalDetail(err error) string {
	if err == nil {
		return ""
	}
	return strings.TrimSpace(err.Error())
}
