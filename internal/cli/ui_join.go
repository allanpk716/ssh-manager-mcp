package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"

	"ssh-manager-mcp/internal/clientops"
	"ssh-manager-mcp/internal/instname"
	"ssh-manager-mcp/internal/joinaddress"
	"ssh-manager-mcp/internal/webui"
)

// clientUIJoiner adapts the pairing state machine to the Web UI. It owns one
// background request; starting a new one is refused until the old one ends.
type clientUIJoiner struct {
	context context.Context
	cancel  context.CancelFunc

	mutex   sync.Mutex
	state   webui.JoinStatus
	session *clientops.PairSession
	running bool
}

func newClientUIJoiner(parent context.Context) *clientUIJoiner {
	ctx, cancel := context.WithCancel(parent)
	return &clientUIJoiner{context: ctx, cancel: cancel}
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

// SearchCenters runs the same local-network search as the command line.
func (j *clientUIJoiner) SearchCenters(*http.Request) ([]webui.JoinCenter, error) {
	targets, err := clientops.NonLoopbackIPv4Broadcasts()
	if err != nil {
		return nil, err
	}
	found, err := clientops.Discover(targets, 0)
	if err != nil {
		return nil, err
	}
	centers := make([]webui.JoinCenter, 0, len(found))
	for _, item := range found {
		address := fmt.Sprintf("https://%s:%d", item.Addr, item.TCPPort)
		centers = append(centers, webui.JoinCenter{
			Name:    clientops.StripC0C1(item.Name),
			Address: joinaddress.Format(address, item.SPKI),
		})
	}
	return centers, nil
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
			CenterAddress: address.URL, NeedsReplace: true,
		}
		return j.state, nil
	}
	j.cancel()
	context, cancel := context.WithCancel(j.context)
	j.cancel = cancel
	j.state = webui.JoinStatus{
		Phase: webui.JoinPhaseStarting, ComputerName: input.ComputerName,
		CenterAddress: address.URL,
	}
	j.running = true
	go j.run(context, input, address)
	return j.state, nil
}

func (j *clientUIJoiner) run(context context.Context, input webui.JoinStart, address joinaddress.Address) {
	options := clientops.PairOpts{
		URL: address.URL, Pin: address.Fingerprint, Instance: input.ComputerName,
		Force: input.ReplaceOld, Stdout: io.Discard, Stderr: io.Discard,
	}
	session, err := clientops.NewPairSession(options)
	if err == nil {
		err = session.Enroll(context)
	}
	if err != nil {
		j.fail(err)
		return
	}
	j.mutex.Lock()
	j.session = session
	j.state = webui.JoinStatus{
		Phase: webui.JoinPhaseWaiting, ComputerName: input.ComputerName,
		CenterAddress: address.URL, SAS: session.SAS(),
		ExpiresAt: session.ApprovalDeadline(),
	}
	j.mutex.Unlock()
	if err := session.WaitApproval(context, nil); err != nil {
		j.fail(err)
		return
	}
	j.mutex.Lock()
	j.state = webui.JoinStatus{
		Phase: webui.JoinPhaseApproved, ComputerName: input.ComputerName,
		CenterAddress: address.URL, SAS: session.SAS(),
	}
	j.mutex.Unlock()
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
	j.state.Phase = webui.JoinPhaseConfirming
	status := j.state
	j.mutex.Unlock()

	if err := session.Finish(j.context); err != nil {
		j.fail(err)
		return j.JoinStatus(), err
	}
	if _, err := session.WriteAndPull(j.context); err != nil {
		j.fail(err)
		return j.JoinStatus(), err
	}
	j.mutex.Lock()
	j.state = webui.JoinStatus{
		Phase: webui.JoinPhaseComplete, ComputerName: status.ComputerName,
		CenterAddress: status.CenterAddress, Finished: true,
	}
	j.running = false
	j.session = nil
	j.cancel()
	j.mutex.Unlock()
	return j.state, nil
}

// CancelJoin stops the in-flight request. The old local authorization is not
// removed.
func (j *clientUIJoiner) CancelJoin() error {
	j.mutex.Lock()
	defer j.mutex.Unlock()
	if !j.running {
		j.cancel()
		return nil
	}
	j.cancel()
	j.state = webui.JoinStatus{
		Phase: webui.JoinPhaseFailed, ComputerName: j.state.ComputerName,
		CenterAddress: j.state.CenterAddress,
		Failure:       &webui.JoinFailure{Kind: webui.JoinFailureCanceled, TechnicalDetail: "user canceled"},
	}
	j.running = false
	j.session = nil
	return nil
}

func (j *clientUIJoiner) fail(err error) {
	failure := webui.JoinFailureForError(err)
	j.mutex.Lock()
	defer j.mutex.Unlock()
	if j.context.Err() != nil && j.state.Phase == webui.JoinPhaseFailed {
		return
	}
	j.state = webui.JoinStatus{
		Phase: webui.JoinPhaseFailed, ComputerName: j.state.ComputerName,
		CenterAddress: j.state.CenterAddress, Failure: &failure,
	}
	j.running = false
	j.session = nil
	j.cancel()
}

// clientUIPairTokenSource is the CLI adapter for reading the pairing file.
type clientUIPairTokenSource struct{}

func (clientUIPairTokenSource) PairProjectToken(instance string) (string, error) {
	return clientops.ReadPairProjectToken(instance)
}
