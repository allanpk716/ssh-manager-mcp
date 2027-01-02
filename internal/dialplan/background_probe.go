package dialplan

import (
	"context"
	"net"
	"strconv"
	"sync"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/probeobserve"
	"ssh-manager-mcp/internal/proberesults"
	"ssh-manager-mcp/internal/sshbroker"
	"ssh-manager-mcp/internal/store"
)

const backgroundDialProbeTotalTimeout = 5 * time.Second

var backgroundDialProbeMu sync.Mutex
var backgroundDialProbeLast = make(map[string]time.Time)

// backgroundDialProbeDial 是后台 TCP 建连测速的可替换注入点。它只建立
// 传输控制协议连接，不发送登录信息。
var backgroundDialProbeDial = func(
	ctx context.Context, address string, port int,
) (time.Duration, error) {
	started := time.Now()
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(address, strconv.Itoa(port)))
	if err != nil {
		return time.Since(started), err
	}
	defer conn.Close()
	return time.Since(started), nil
}

// ProbeAfterSuccessfulDial implements sshbroker.DialBackgroundProbeSource.
// 真实 SSH 连接成功后，如果这个服务器条目有多个候选，且不是每个带网络
// 名或登录地址的候选都有 24 小时内的测速结果，就在后台逐个候选做一次
// TCP 建连计时。方法立即返回，测试可以替换内部拨号函数或让候选不足而
// 不触发。
func (s *StoreSource) ProbeAfterSuccessfulDial(server *models.Server, candidates []sshbroker.DialAddress) {
	if s == nil || s.store == nil || server == nil || len(candidates) < 2 {
		return
	}
	now := time.Now()
	backgroundDialProbeMu.Lock()
	if last, exists := backgroundDialProbeLast[server.ID]; exists && now.Sub(last) < sshbroker.FailedDialObservationLifetime {
		backgroundDialProbeMu.Unlock()
		return
	}
	backgroundDialProbeLast[server.ID] = now
	backgroundDialProbeMu.Unlock()

	go func() {
		defer func() {
			if recover() != nil {
				// 后台测速绝不能影响已经成功的 SSH 连接；这里吞掉意外
				// panic，避免整个进程退出。
			}
		}()
		observations, present, err := s.ServerDialObservations(server)
		if err == nil && present && backgroundProbeObservationsComplete(observations, candidates, time.Now()) {
			return
		}
		s.backgroundProbe(server, candidates)
	}()
}

// backgroundProbeObservationsComplete 判断每个会被后台测速的候选（含服务
// 器条目的登录地址）是否都有 24 小时内的测速结果；缺任何一个都重新测全
// 部，避免部分旧数据让整组比较失真。
func backgroundProbeObservationsComplete(
	observations []sshbroker.DialObservation, candidates []sshbroker.DialAddress, now time.Time,
) bool {
	type observationKey struct {
		network string
		address string
	}
	fresh := make(map[observationKey]bool, len(observations))
	for _, observation := range observations {
		if observation.LastProbeObservedAt.IsZero() {
			continue
		}
		if observation.LastProbeObservedAt.After(now) ||
			now.Sub(observation.LastProbeObservedAt) > sshbroker.MeasuredDialObservationLifetime {
			continue
		}
		if observation.LastProbeDuration < 0 {
			continue
		}
		fresh[observationKey{
			network: observation.Network,
			address: store.NormalizeSSHHost(observation.Address),
		}] = true
	}
	for _, candidate := range candidates {
		network := sshbroker.DialObservationNetwork(candidate)
		if network == "" {
			continue
		}
		if !fresh[observationKey{
			network: network,
			address: store.NormalizeSSHHost(candidate.Address),
		}] {
			return false
		}
	}
	return true
}

func (s *StoreSource) backgroundProbe(server *models.Server, candidates []sshbroker.DialAddress) {
	current, err := s.currentDevice()
	if err != nil || !current.Known || current.Device == nil {
		return
	}
	path, ok, err := probeobservePathForInstance(s.instance)
	if err != nil || !ok {
		return
	}
	results := proberesults.NewFileProbeResults(path)
	ctx, cancel := context.WithTimeout(context.Background(), backgroundDialProbeTotalTimeout)
	defer cancel()
	observed := make([]proberesults.Observation, 0, len(candidates))
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			break
		}
		network := sshbroker.DialObservationNetwork(candidate)
		if network == "" {
			continue
		}
		started := time.Now()
		duration, dialErr := backgroundDialProbeDial(ctx, candidate.Address, server.Port)
		category := sshbroker.ClassifyProbeDialError(dialErr)
		observed = append(observed, proberesults.Observation{
			OriginDeviceID: current.Device.ID, TargetDeviceID: server.DeviceID,
			Network: network, Address: candidate.Address, Port: server.Port,
			OK: dialErr == nil, Category: category,
			Duration: duration, ObservedAt: started, Source: proberesults.SourceProbe,
		})
	}
	_ = results.RecordBatch(observed)
}

func probeobservePathForInstance(instance string) (string, bool, error) {
	return probeobserve.PathFor(instance)
}
