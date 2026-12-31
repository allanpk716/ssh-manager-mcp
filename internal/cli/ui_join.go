package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"ssh-manager-mcp/internal/clientops"
	"ssh-manager-mcp/internal/instname"
	"ssh-manager-mcp/internal/joinaddress"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

// clientUIJoiner adapts the pairing state machine to the Web UI. It owns one
// background request; starting a new one is refused until the old one ends.
// The parent context is only canceled when the process exits; every join
// request gets its own context so one request cannot cancel a later request.
type clientUIJoiner struct {
	parent context.Context

	mutex   sync.Mutex
	state   webui.JoinStatus
	session *clientops.PairSession
	running bool
	request uint64
	cancels map[uint64]context.CancelFunc
}

func newClientUIJoiner(parent context.Context) *clientUIJoiner {
	return &clientUIJoiner{parent: parent, cancels: make(map[uint64]context.CancelFunc)}
}

// DefaultComputerName turns the operating system host name into a legal
// computer name. If every character is illegal, it uses my-computer.
func (j *clientUIJoiner) DefaultComputerName() string {
	raw, err := os.Hostname()
	if err != nil {
		return "my-computer"
	}
	name := normalizeComputerName(raw)
	if err := instname.Valid(name); err != nil {
		return "my-computer"
	}
	return name
}

func normalizeComputerName(raw string) string {
	var builder strings.Builder
	lastWasSeparator := false
	for _, character := range strings.TrimSpace(strings.ToLower(raw)) {
		legal := (character >= 'a' && character <= 'z') ||
			(character >= '0' && character <= '9') ||
			character == '.' || character == '_' || character == '-'
		if !legal {
			if !lastWasSeparator {
				builder.WriteByte('-')
				lastWasSeparator = true
			}
			continue
		}
		builder.WriteRune(character)
		lastWasSeparator = character == '-'
	}
	name := strings.Trim(builder.String(), "-.")
	if name == "" {
		return "my-computer"
	}
	if len(name) > 64 {
		name = name[:64]
	}
	name = strings.Trim(name, "-.")
	return name
}

// clientUIDiscoverCenters runs the local-network search used by the web join
// page. It is a test seam: end-to-end tests must not broadcast on the host's
// real networks.
var clientUIDiscoverCenters = func() ([]clientops.Discovered, error) {
	if os.Getenv("SSHMGR_E2E_JOIN_DISCOVERY") == "off" {
		return nil, nil
	}
	targets, err := clientops.NonLoopbackIPv4Broadcasts()
	if err != nil {
		return nil, err
	}
	return clientops.Discover(targets, 0)
}

// SearchCenters runs the same local-network search as the command line.
func (j *clientUIJoiner) SearchCenters(*http.Request) ([]webui.JoinCenter, error) {
	found, err := clientUIDiscoverCenters()
	if err != nil {
		return nil, err
	}
	centers := make([]webui.JoinCenter, 0, len(found))
	for _, item := range found {
		address := fmt.Sprintf("https://%s:%d", item.Addr, item.TCPPort)
		centers = append(centers, webui.JoinCenter{
			Name:           clientops.StripC0C1(item.Name),
			Address:        joinaddress.Format(address, item.SPKI),
			DisplayAddress: hostAndPort(address),
		})
	}
	return centers, nil
}

func hostAndPort(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return rawURL
	}
	return parsed.Host
}

// StartJoin validates the complete join address and starts the background
// request. A used local computer name first returns a replace confirmation.
func (j *clientUIJoiner) StartJoin(input webui.JoinStart) (webui.JoinStatus, error) {
	address, err := joinaddress.Parse(input.Address)
	if err != nil {
		return webui.JoinStatus{}, err
	}
	j.mutex.Lock()
	defer j.mutex.Unlock()
	if j.running {
		return j.state, fmt.Errorf("已有一次加入申请正在进行，请等它结束或先取消")
	}
	enrolled, err := clientops.IsEnrolled(input.ComputerName)
	if err != nil {
		return webui.JoinStatus{}, err
	}
	if enrolled && !input.ReplaceOld {
		j.state = webui.JoinStatus{
			Phase: webui.JoinPhaseNeedsReplace, ComputerName: input.ComputerName,
			CenterAddress: address.URL, JoinAddress: joinaddress.Format(address.URL, address.Fingerprint),
			AddressFromManual: input.AddressFromManual, NeedsReplace: true,
		}
		return j.state, nil
	}
	requestID := j.nextRequestLocked()
	requestContext, cancel := context.WithCancel(j.parent)
	j.cancels[requestID] = cancel
	j.state = webui.JoinStatus{
		Phase: webui.JoinPhaseStarting, ComputerName: input.ComputerName,
		CenterAddress: address.URL,
	}
	j.running = true
	go j.run(requestID, requestContext, cancel, input, address)
	return j.state, nil
}

func (j *clientUIJoiner) run(
	requestID uint64, requestContext context.Context, cancel context.CancelFunc,
	input webui.JoinStart, address joinaddress.Address,
) {
	options := clientops.PairOpts{
		URL: address.URL, Pin: address.Fingerprint, Instance: input.ComputerName,
		Force: input.ReplaceOld, Stdout: io.Discard, Stderr: io.Discard,
	}
	session, err := clientops.NewPairSession(options)
	if err == nil {
		err = session.Enroll(requestContext)
	}
	if err != nil {
		j.fail(requestID, err)
		cancel()
		return
	}
	if !j.setCurrentSession(requestID, session, input.ComputerName, address.URL) {
		cancel()
		return
	}
	if err := session.WaitApproval(requestContext, nil); err != nil {
		j.fail(requestID, err)
		cancel()
		return
	}
	if !j.setCurrentPhaseApproved(requestID, input.ComputerName, address.URL, session.SAS()) {
		cancel()
		return
	}
}

func (j *clientUIJoiner) setCurrentSession(
	requestID uint64, session *clientops.PairSession, computerName, centerAddress string,
) bool {
	j.mutex.Lock()
	defer j.mutex.Unlock()
	if j.request != requestID {
		return false
	}
	j.session = session
	j.state = webui.JoinStatus{
		Phase: webui.JoinPhaseWaiting, ComputerName: computerName,
		CenterAddress: centerAddress, SAS: session.SAS(),
		ExpiresAt: session.ApprovalDeadline(),
	}
	return true
}

func (j *clientUIJoiner) setCurrentPhaseApproved(requestID uint64, computerName, centerAddress, sas string) bool {
	j.mutex.Lock()
	defer j.mutex.Unlock()
	if j.request != requestID {
		return false
	}
	// The pairing protocol does not return the finish deadline, so the page
	// estimates it from the moment this computer saw the approval. The
	// duration mirrors the center machine's approved-pairing window.
	confirmDeadline := time.Now().Add(store.PairApprovedWindow())
	j.state = webui.JoinStatus{
		Phase: webui.JoinPhaseApproved, ComputerName: computerName,
		CenterAddress: centerAddress, SAS: sas,
		ExpiresAt: confirmDeadline, DeadlineEstimated: true,
	}
	return true
}

// JoinStatus returns a copy of the safe status.
func (j *clientUIJoiner) JoinStatus() webui.JoinStatus {
	j.mutex.Lock()
	defer j.mutex.Unlock()
	return j.state
}

// ConfirmJoin runs the mandatory digit confirmation, then writes credentials
// and pulls the first local copy.
func (j *clientUIJoiner) ConfirmJoin() (webui.JoinStatus, error) {
	j.mutex.Lock()
	if !j.running || j.state.Phase != webui.JoinPhaseApproved || j.session == nil {
		status := j.state
		j.mutex.Unlock()
		return status, fmt.Errorf("这次申请还不能确认数字")
	}
	session := j.session
	requestID := j.request
	j.state.Phase = webui.JoinPhaseConfirming
	status := j.state
	requestContext, cancel := context.WithCancel(j.parent)
	if previous, ok := j.cancels[requestID]; ok {
		previous()
	}
	j.cancels[requestID] = cancel
	j.mutex.Unlock()

	if err := session.Finish(requestContext); err != nil {
		j.fail(requestID, err)
		cancel()
		return j.JoinStatus(), err
	}
	if _, err := session.WriteAndPull(requestContext); err != nil {
		j.fail(requestID, err)
		cancel()
		return j.JoinStatus(), err
	}
	cancel()

	j.mutex.Lock()
	if j.request != requestID {
		j.mutex.Unlock()
		return j.JoinStatus(), errors.New("这次申请已经结束")
	}
	j.state = webui.JoinStatus{
		Phase: webui.JoinPhaseComplete, ComputerName: status.ComputerName,
		CenterAddress: status.CenterAddress, Finished: true,
	}
	j.running = false
	j.session = nil
	j.endRequestLocked(requestID)
	finished := j.state
	j.mutex.Unlock()
	return finished, nil
}

// CancelJoin stops the in-flight request. The old local authorization is not
// removed.
func (j *clientUIJoiner) CancelJoin() error {
	j.mutex.Lock()
	defer j.mutex.Unlock()
	if !j.running {
		j.resetStateLocked()
		return nil
	}
	if j.state.Phase == webui.JoinPhaseConfirming {
		return errors.New("正在完成加入，请稍等")
	}
	requestID := j.request
	j.state = webui.JoinStatus{
		Phase: webui.JoinPhaseFailed, ComputerName: j.state.ComputerName,
		CenterAddress: j.state.CenterAddress,
		Failure:       &webui.JoinFailure{Kind: webui.JoinFailureCanceled, TechnicalDetail: "user canceled"},
	}
	j.running = false
	j.session = nil
	j.nextRequestLocked()
	j.endRequestLocked(requestID)
	return nil
}

func (j *clientUIJoiner) fail(requestID uint64, err error) {
	failure := webui.JoinFailureForError(err)
	j.mutex.Lock()
	defer j.mutex.Unlock()
	if j.request != requestID || j.state.Phase == webui.JoinPhaseFailed {
		return
	}
	j.state = webui.JoinStatus{
		Phase: webui.JoinPhaseFailed, ComputerName: j.state.ComputerName,
		CenterAddress: j.state.CenterAddress, Failure: &failure,
	}
	j.running = false
	j.session = nil
	j.endRequestLocked(requestID)
}

func (j *clientUIJoiner) nextRequestLocked() uint64 {
	j.request++
	return j.request
}

func (j *clientUIJoiner) endRequestLocked(requestID uint64) {
	if cancel, ok := j.cancels[requestID]; ok {
		cancel()
		delete(j.cancels, requestID)
	}
}

func (j *clientUIJoiner) resetStateLocked() {
	if j.request != 0 {
		j.endRequestLocked(j.request)
	}
	j.state = webui.JoinStatus{}
	j.session = nil
}

// clientUIPairTokenSource is the CLI adapter for reading the pairing file.
type clientUIPairTokenSource struct{}

func (clientUIPairTokenSource) PairProjectToken(instance string) (string, error) {
	return clientops.ReadPairProjectToken(instance)
}

// clientUIAssistantState records whether the joined computer has configured an
// AI tool. The marker file contains no token.
type clientUIAssistantState struct{}

func (clientUIAssistantState) AssistantConfigured(instance string) (bool, error) {
	return clientops.AssistantConfigured(instance)
}

func (clientUIAssistantState) MarkAssistantConfigured(instance string) error {
	return clientops.MarkAssistantConfigured(instance)
}
