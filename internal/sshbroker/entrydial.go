package sshbroker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

// DialAddressSource 标明一个候选地址来自哪一级挑选优先级。代号定义在
// models 包，供加密库与页面结果复用。
type DialAddressSource = models.DialAddressSource

const (
	// DialAddressPhysical 表示目标设备与拨号设备共同所在的物理局域网。
	DialAddressPhysical = models.DialAddressSourcePhysical
	// DialAddressLinked 表示起点所在网络登记了到目标物理局域网的互通。
	DialAddressLinked = models.DialAddressSourceLinked
	// DialAddressVirtual 表示目标设备与拨号设备共同所在的虚拟局域网。
	DialAddressVirtual = models.DialAddressSourceVirtual
	// DialAddressFallback 表示服务器条目的主地址。
	DialAddressFallback = models.DialAddressSourceFallback
	// DialAddressRegistered 表示目标设备已登记、但当前拨号设备不能确认与
	// 它在同一个网络里的地址。
	DialAddressRegistered = models.DialAddressSourceRegistered
)

// ErrFirstTrustNoCommonVirtualLan 表示服务器条目还没有主机密钥锚，首次
// 连接必须经虚拟网确认身份，但当前电脑与目标没有共同虚拟网。
var ErrFirstTrustNoCommonVirtualLan = errors.New("第一次连接这台服务器，要通过虚拟网进行，这样才能确认没有认错机器；但这台电脑不在它的虚拟网里。两个办法：在一台已接入该虚拟网的电脑上先连一次；或者先在网页里删掉这台服务器的虚拟网地址，连上一次后再加回来。")

// ErrFirstTrustVirtualLanAddressAlsoPhysical 表示服务器条目还没有主机密
// 钥锚，而共同虚拟局域网候选地址与共同物理局域网候选地址等价，规划时被
// 物理局域网优先的去重规则去掉，无法证明实际握手走的是虚拟局域网。
var ErrFirstTrustVirtualLanAddressAlsoPhysical = errors.New("首次锚定被拒绝：虚拟局域网地址同时登记在物理局域网")

// FallbackOnlyReason 解释为什么拓扑规划没有给出直连候选地址。条目已有
// 主机密钥锚时，计划里仍可能追加目标设备登记的其他网络地址。
type FallbackOnlyReason string

const (
	// FallbackOnlyDialerUnknown 表示本机设备尚未确定或已从拓扑消失。
	FallbackOnlyDialerUnknown FallbackOnlyReason = "dialer-unknown"
	// FallbackOnlyNoCommonNetwork 表示两台设备没有任何已知直连线路。
	FallbackOnlyNoCommonNetwork FallbackOnlyReason = "no-common-network"
	// FallbackOnlyLocalDeviceDeleted 表示本机设备设定指向的设备已不存在。
	FallbackOnlyLocalDeviceDeleted FallbackOnlyReason = "local-device-deleted"
)

// DialAddress 是一个去重后的候选 SSH 地址。NetworkSequence 是同一网络内
// 按登记序号排列后的序号，供错误文本使用；主地址没有这个序号。
type DialAddress struct {
	Address           string
	NetworkName       string
	NetworkSequence   int
	Source            DialAddressSource
	RegistrationOrder int64
}

// DialObservationNetwork 返回候选地址在本地探测结果里保存时使用的网络
// 标识。服务器条目的登录地址不属于任何登记网络，统一用固定标识保存；
// 其余候选用登记网络名。
func DialObservationNetwork(candidate DialAddress) string {
	if candidate.Source == DialAddressFallback {
		return models.LoginAddressObservationNetwork
	}
	return candidate.NetworkName
}

// DialAddressPlan 是候选地址规划结果。FallbackOnlyReason 非空时表示没有
// 直连候选地址；此时仍会尝试服务器条目的主地址，条目有主机密钥锚时
// 还会尝试目标设备登记的其他网络地址。
type DialAddressPlan struct {
	Candidates []DialAddress
	// HasTargetTopology 表示目标设备至少登记了一个网络成员。
	HasTargetTopology  bool
	FallbackOnlyReason FallbackOnlyReason
}

// DialAttemptError 记录一个候选地址的失败结果，供逐地址错误汇总使用。
type DialAttemptError struct {
	Candidate DialAddress
	Err       error
}

// ServerDialResult 是一次按服务器条目拨号的结构化结果。地址与网络名是
// owner 已登记或实际使用的事实；失败原因只保留白话分类，不携带底层错误。
type ServerDialResult struct {
	Attempts           []models.ServerConnectionTestAttempt
	SuccessAddress     string
	SuccessNetworkName string
	SuccessSource      models.DialAddressSource
	Duration           time.Duration
	ConnectionNotes    []string
	// Hint 是程序内写定的可操作提示；只含白话说明，不含秘密。页面展示使
	// 用这个结构化字段，不解析底层错误文本。
	Hint string
}

// ServerDialError 汇总一次按服务器条目拨号的逐地址失败结果；Unwrap 回到第
// 一个底层错误，调用方既有的错误分类继续可用。
type ServerDialError struct {
	Failures []DialAttemptError
	Hint     string
	Port     int
	// ServerName 是页面里登记的服务器名称，用于给使用者生成完整句子。
	ServerName string
}

func (e *ServerDialError) Error() string {
	name := strings.TrimSpace(e.ServerName)
	if name == "" {
		name = "这台服务器"
	}
	hint := e.Hint
	if hint == "" {
		hint = fallbackRegisterCommonNetworkHint
	}
	mismatched := 0
	for _, failure := range e.Failures {
		if errors.Is(failure.Err, ErrHostKeyMismatch) {
			mismatched++
		}
	}
	if mismatched == len(e.Failures) {
		hint = hostKeyChangedHint
	}
	// 这段文字会交给 AI；默认对 AI 隐藏服务器地址，所以只写名称，不写地址。
	if len(e.Failures) == 1 {
		failure := e.Failures[0]
		return "连不上 " + name + "：" + candidateFailureText(failure.Err, failure.Candidate.Address, e.Port) + "。" + hint
	}
	lines := make([]string, 0, len(e.Failures)+2)
	lines = append(lines, "连不上 "+name+"。逐个试了这些地址：")
	for _, failure := range e.Failures {
		lines = append(lines, candidateLabel(failure.Candidate)+"："+candidateFailureText(failure.Err, failure.Candidate.Address, e.Port)+"。")
	}
	lines = append(lines, hint)
	return strings.Join(lines, "\n")
}

func (e *ServerDialError) Unwrap() error {
	if len(e.Failures) == 0 {
		return nil
	}
	return e.Failures[0].Err
}

func candidateLabel(candidate DialAddress) string {
	if candidate.Source == DialAddressFallback {
		return "主地址"
	}
	return fmt.Sprintf("%s 第%d个地址", candidate.NetworkName, candidate.NetworkSequence)
}

func candidateFailureText(err error, host string, port int) string {
	switch {
	case errors.Is(err, ErrHostKeyMismatch):
		return "主机密钥不同，已跳过"
	case errors.Is(err, context.DeadlineExceeded):
		return "连接超时"
	case errors.Is(err, context.Canceled):
		return "连接被取消"
	}
	var redacted *addrRedactedError
	if errors.As(err, &redacted) {
		return err.Error()
	}
	return redactAddr(err, host, port).Error()
}

// normalizeDialAddress 统一 IP 与域名的等价写法，供去重使用。IPv6 归一为
// net.IP 的标准文本；域名按大小写不敏感处理。
func normalizeDialAddress(address string) string {
	return store.NormalizeSSHHost(address)
}

// PlanCommonNetworkAddresses 是不带互通登记的兼容入口。新调用方应使用
// PlanDirectAddresses，并把存储里的互通登记一并传入。
func PlanCommonNetworkAddresses(targetMemberships, dialerMemberships []*models.NetworkMembership) DialAddressPlan {
	return PlanDirectAddresses(targetMemberships, dialerMemberships, nil)
}

// PlanDirectAddresses 是共享的候选地址规划纯函数：目标设备与拨号设备在
// 同一个网络，或拨号设备所在网络登记了到目标物理局域网的互通，都会进
// 入候选。默认顺序是物理局域网、互通的局域网、虚拟局域网，同级按网络
// 成员登记序号；不追加条目主地址。按服务器条目拨号、连通探测、共享存
// 储挂载与拓扑查询共用它，保证直连判断与排序不会漂移。
func PlanDirectAddresses(
	targetMemberships, dialerMemberships []*models.NetworkMembership, networkLinks []*models.NetworkLink,
) DialAddressPlan {
	dialerNetworks := make(map[string]bool, len(dialerMemberships))
	for _, membership := range dialerMemberships {
		if membership != nil {
			dialerNetworks[membership.NetworkID] = true
		}
	}
	linkedTargets := make(map[string]bool, len(networkLinks))
	for _, link := range networkLinks {
		if link != nil && dialerNetworks[link.FromNetworkID] {
			linkedTargets[link.ToNetworkID] = true
		}
	}

	type preparedAddress struct {
		item DialAddress
		key  string
		rank int
	}
	prepared := make([]preparedAddress, 0, len(targetMemberships)+1)
	sequenceByNetwork := networkSequencesByRegistration(targetMemberships)
	hasTopology := false
	hasCommonNetwork := false
	for _, membership := range targetMemberships {
		if membership == nil {
			continue
		}
		hasTopology = true
		commonNetwork := dialerNetworks[membership.NetworkID]
		linkedNetwork := membership.NetworkType == models.NetworkPhysical && linkedTargets[membership.NetworkID]
		if !commonNetwork && !linkedNetwork {
			continue
		}
		source := DialAddressVirtual
		switch membership.NetworkType {
		case models.NetworkPhysical:
			source = DialAddressLinked
			if commonNetwork {
				source = DialAddressPhysical
			}
		case models.NetworkVirtual:
			source = DialAddressVirtual
		default:
			continue
		}
		hasCommonNetwork = true
		prepared = append(prepared, preparedAddress{
			item: DialAddress{
				Address: membership.Address, NetworkName: membership.NetworkName,
				NetworkSequence: sequenceByNetwork[membership.NetworkID],
				Source:          source, RegistrationOrder: membership.RegistrationOrder,
			},
			key: normalizeDialAddress(membership.Address), rank: dialAddressPriority(source),
		})
	}
	sort.SliceStable(prepared, func(i, j int) bool {
		if prepared[i].rank != prepared[j].rank {
			return prepared[i].rank < prepared[j].rank
		}
		if prepared[i].item.RegistrationOrder != prepared[j].item.RegistrationOrder {
			return prepared[i].item.RegistrationOrder < prepared[j].item.RegistrationOrder
		}
		if prepared[i].item.NetworkName != prepared[j].item.NetworkName {
			return prepared[i].item.NetworkName < prepared[j].item.NetworkName
		}
		return prepared[i].item.Address < prepared[j].item.Address
	})

	out := make([]DialAddress, 0, len(prepared))
	seen := make(map[string]bool, len(prepared))
	for _, item := range prepared {
		if seen[item.key] {
			continue
		}
		seen[item.key] = true
		out = append(out, item.item)
	}
	var reason FallbackOnlyReason
	if hasTopology && !hasCommonNetwork {
		reason = FallbackOnlyDialerUnknown
		for _, membership := range dialerMemberships {
			if membership != nil {
				reason = FallbackOnlyNoCommonNetwork
				break
			}
		}
	}
	return DialAddressPlan{Candidates: out, HasTargetTopology: hasTopology, FallbackOnlyReason: reason}
}

// PlanServerDialAddresses 是按服务器条目拨号使用的候选地址规划纯函数：
// 先取共享规划给出的直连候选地址，再追加服务器条目的主地址。它保持
// 旧调用方的口径，不追加目标设备的其他网络地址。
func PlanServerDialAddresses(targetMemberships, dialerMemberships []*models.NetworkMembership, fallbackHost string) DialAddressPlan {
	return planServerDialAddresses(targetMemberships, dialerMemberships, fallbackHost, false, nil)
}

// planServerDialAddresses 计算按服务器条目拨号的基础候选：直连候选地址
// 在前，服务器条目的主地址其后；includeOtherRegistered 为 true 时，再追
// 加目标设备登记但没有进入直连候选的地址。追加地址物理局域网在前、虚拟
// 局域网在后，同级按登记序号。
func planServerDialAddresses(
	targetMemberships, dialerMemberships []*models.NetworkMembership,
	fallbackHost string, includeOtherRegistered bool, networkLinks []*models.NetworkLink,
) DialAddressPlan {
	plan := PlanDirectAddresses(targetMemberships, dialerMemberships, networkLinks)
	prepared := make([]DialAddress, 0, len(plan.Candidates)+len(targetMemberships)+1)
	prepared = append(prepared, plan.Candidates...)
	if fallbackHost != "" {
		prepared = append(prepared, DialAddress{
			Address: fallbackHost, Source: DialAddressFallback,
		})
	}
	if includeOtherRegistered {
		prepared = append(prepared, otherRegisteredDialAddresses(targetMemberships)...)
	}
	// 直连候选地址、服务器条目的主地址与目标设备登记的其他网络地址
	// 按这个顺序去重；等价地址只保留优先级更高的一份。
	out := make([]DialAddress, 0, len(prepared))
	seen := make(map[string]bool, len(prepared))
	for _, candidate := range prepared {
		key := normalizeDialAddress(candidate.Address)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, candidate)
	}
	plan.Candidates = out
	return plan
}

// otherRegisteredDialAddresses 返回目标设备登记、但没有已知直连线路优先级
// 的地址。函数只负责排序；与直连候选地址或服务器条目的主地址等价
// 的地址由调用方统一去重。
func otherRegisteredDialAddresses(targetMemberships []*models.NetworkMembership) []DialAddress {
	type preparedAddress struct {
		item DialAddress
		rank int
	}
	prepared := make([]preparedAddress, 0, len(targetMemberships))
	sequences := networkSequencesByRegistration(targetMemberships)
	for _, membership := range targetMemberships {
		if membership == nil {
			continue
		}
		var rank int
		switch membership.NetworkType {
		case models.NetworkPhysical:
			rank = 0
		case models.NetworkVirtual:
			rank = 1
		default:
			continue
		}
		prepared = append(prepared, preparedAddress{
			item: DialAddress{
				Address: membership.Address, NetworkName: membership.NetworkName,
				NetworkSequence:   sequences[membership.NetworkID],
				Source:            DialAddressRegistered,
				RegistrationOrder: membership.RegistrationOrder,
			},
			rank: rank,
		})
	}
	sort.SliceStable(prepared, func(i, j int) bool {
		if prepared[i].rank != prepared[j].rank {
			return prepared[i].rank < prepared[j].rank
		}
		if prepared[i].item.RegistrationOrder != prepared[j].item.RegistrationOrder {
			return prepared[i].item.RegistrationOrder < prepared[j].item.RegistrationOrder
		}
		if prepared[i].item.NetworkName != prepared[j].item.NetworkName {
			return prepared[i].item.NetworkName < prepared[j].item.NetworkName
		}
		return prepared[i].item.Address < prepared[j].item.Address
	})
	out := make([]DialAddress, 0, len(prepared))
	for _, item := range prepared {
		out = append(out, item.item)
	}
	return out
}

// OrderServerDialPlanWithSuccess 按成功地址缓存重排已有候选计划。共同网
// 络地址的级别不变；最近成功过的目标设备登记地址会排到服务器条目的
// 主地址前面，让下一次连接先试它；没有成功记录的目标设备登记地址仍
// 排在后面。
func OrderServerDialPlanWithSuccess(
	plan DialAddressPlan, records []DialSuccessRecord, now time.Time,
) DialAddressPlan {
	if fallbackOnlyDialPlan(plan) {
		return plan
	}
	return orderPlanWithDialSuccess(plan, records, now)
}

func networkSequencesByRegistration(memberships []*models.NetworkMembership) map[string]int {
	ordered := make([]*models.NetworkMembership, 0, len(memberships))
	for _, membership := range memberships {
		if membership != nil {
			ordered = append(ordered, membership)
		}
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].RegistrationOrder != ordered[j].RegistrationOrder {
			return ordered[i].RegistrationOrder < ordered[j].RegistrationOrder
		}
		return ordered[i].NetworkID < ordered[j].NetworkID
	})
	out := make(map[string]int, len(ordered))
	for _, membership := range ordered {
		out[membership.NetworkID]++
	}
	return out
}

// DialTopology 是一次拨号可见的网络拓扑视图。
type DialTopology struct {
	TargetMemberships []*models.NetworkMembership
	DialerMemberships []*models.NetworkMembership
	// NetworkLinks 是当前存储代里的互通的局域网登记。
	NetworkLinks []*models.NetworkLink
	DialerKnown  bool
	// DialerUnknownReason 保留拓扑来源识别出的本机设备未知原因。
	DialerUnknownReason FallbackOnlyReason
}

// DialTopologySource 在每次按服务器条目拨号时读取当前拓扑。生产实现从当前
// 缓存快照代或本机 vault 读取；测试注入固定视图。
type DialTopologySource interface {
	ServerDialTopology(server *models.Server) (DialTopology, error)
}

// DialSuccessCacheSource 是拓扑来源可以附加的成功地址缓存接口。统一拨号
// 入口在规划候选时读取它，在连接成功或主机密钥不一致时写回。
type DialSuccessCacheSource interface {
	ServerDialSuccess(server *models.Server) ([]DialSuccessRecord, bool, error)
	RecordServerDialSuccess(server *models.Server, record DialSuccessRecord) error
	DeleteServerDialSuccess(server *models.Server, address string) error
}

// DialSuccessCacheResolver lets a production source resolve its concrete cache
// once per dial instead of re-reading role state for each cache operation.
type DialSuccessCacheResolver interface {
	ResolveDialSuccessCache() (DialSuccessCacheSource, error)
}

// DialAttemptOutcome 是按服务器条目拨号的共用入口（ConnectServerEntry）
// 对一个候选地址的观察结论。Category 使
// 用连通探测的共用错误分类；连接成功时为空。Detail 附人可读说明（例如
// 主机密钥不同）。
type DialAttemptOutcome struct {
	OK       bool
	Category models.ProbeErrorCategory
	Detail   string
	Duration time.Duration
}

// DialAttemptObserver 接收按服务器条目拨号的共用入口（ConnectServerEntry）
// 实际试过的每个候选地址的观察，包括服务器条目的登录地址；观察记录
// 失败不影响连接。
type DialAttemptObserver interface {
	ObserveDialAttempt(server *models.Server, candidate DialAddress, outcome DialAttemptOutcome)
}

// DialObservationSource 提供某个服务器条目相关、本实例已保存的本地观察。
// 读取失败由调用方按「没有观察」处理，不能影响拨号。
type DialObservationSource interface {
	ServerDialObservations(server *models.Server) ([]DialObservation, bool, error)
}

// DialBackgroundProbeSource 在真实 SSH 连接成功后触发后台 TCP 建连测
// 速。实现必须立即返回，不发送任何登录信息。
type DialBackgroundProbeSource interface {
	ProbeAfterSuccessfulDial(server *models.Server, candidates []DialAddress)
}

// DialObserverResolver lets a production topology source resolve its concrete
// dial observer once per dial, mirroring DialSuccessCacheResolver.
type DialObserverResolver interface {
	ResolveDialObserver() (DialAttemptObserver, error)
}

// StaticDialTopology 是固定拓扑视图，供测试和调用方显式注入。
type StaticDialTopology DialTopology

// ServerDialTopology 返回同一个固定视图。
func (s StaticDialTopology) ServerDialTopology(*models.Server) (DialTopology, error) {
	return DialTopology(s), nil
}

// ServerDialRequest 是按服务器条目拨号统一入口的输入。Topology 在入口内
// 部按次读取；SuccessCache 显式携带成功地址缓存，空值表示不使用缓存。
type ServerDialRequest struct {
	// Server 是目标服务器条目；主地址与端口始终来自这里。
	Server *models.Server
	// Auth 是登录目标服务器使用的认证方式。
	Auth ssh.AuthMethod
	// HostKeys 是主机密钥存储。统一入口按目标服务器条目在这里构建
	// 首次信任（TOFU）回调，锚跟随条目；缓存模式下调用方传入锚定
	// 转发的包装存储即可。
	HostKeys HostKeyStore
	// HostKeyWriteSource 标明首次锚定审计的来源；存储不支持来源时保持
	// 既有审计形状。
	HostKeyWriteSource store.WriteSource
	// KeepAlive 为 true 时等价于原先的 ConnectKeepAlive：连接挂周期保活
	// 循环（后台长任务与中继使用）。默认与原先的 Connect 相同，不挂循环。
	KeepAlive bool
	// AddressTimeout 显式覆盖候选地址的连接时限；零值表示读取
	// SSHMGR_SSH_ADDRESS_TIMEOUT。未显式设置时的默认值按候选类型与数量
	// 区分。
	AddressTimeout time.Duration
	// Topology 是本次拨号的网络拓扑来源；nil 表示旧部署没有拓扑登记，
	// 只尝试条目的兜底「主机:端口」。
	Topology DialTopologySource
	// SuccessCache 是本次拨号使用的成功地址缓存；nil 表示不使用。
	SuccessCache DialSuccessCacheSource
	// Observer 接收每个实际试过的拓扑候选地址的探测观察；nil 表示本次
	// 拨号不记录。生产拓扑来源可以实现 DialObserverResolver，让入口自动
	// 解析观察者。
	Observer DialAttemptObserver
}

// lowLevelDialFunc 是统一入口的低层连接函数类型：按「主机、端口」拨一个地
// 址，并可用锚记录的算法约束本次主机密钥协商。
type lowLevelDialFunc func(
	ctx context.Context, host string, port int, user string, auth ssh.AuthMethod,
	hostKeyCb ssh.HostKeyCallback, ka keepAliveSpec, hostKeyAlgorithms []string,
) (*Client, error)

// lowLevelDial 是统一入口的低层连接函数。默认值是现有的 connectWith
// （Connect 与 ConnectKeepAlive 共用的底层函数）；测试注入它，把候选地址映
// 射到进程内 SSH 服务器。
var lowLevelDial lowLevelDialFunc = connectWith

// AddressTimeoutEnv 显式覆盖候选地址的连接时限。未设置时按候选类型与
// 数量选择默认值；AddressTimeoutDefault 只覆盖多候选计划里的已知直连线路
// 地址。
const (
	AddressTimeoutEnv     = "SSHMGR_SSH_ADDRESS_TIMEOUT"
	AddressTimeoutDefault = 1500 * time.Millisecond
)

// ResolveAddressTimeout 读取环境变量给出的候选地址连接时限。非法值与非
// 正值在任何地址开始拨号前即报错；未设置时返回直连候选地址的默认值。
func ResolveAddressTimeout() (time.Duration, error) {
	timeout, _, err := resolveAddressTimeoutSetting()
	return timeout, err
}

// resolveAddressTimeoutSetting 同时返回用户是否显式设置了环境变量。默认
// 值与显式值对后续选择不同候选时限很重要。
func resolveAddressTimeoutSetting() (time.Duration, bool, error) {
	value := strings.TrimSpace(os.Getenv(AddressTimeoutEnv))
	if value == "" {
		return AddressTimeoutDefault, false, nil
	}
	timeout, err := time.ParseDuration(value)
	if err != nil || timeout <= 0 {
		return 0, false, fmt.Errorf(
			"%s: invalid duration %q (want a positive Go duration)", AddressTimeoutEnv, value,
		)
	}
	return timeout, true, nil
}

// ServerDialPlanInput 是一次不建立连接的按服务器条目拨号候选规划输入。
type ServerDialPlanInput struct {
	Server *models.Server
	// HostKeys 读取服务器条目当前的主机密钥锚与虚拟局域网候选地址。
	HostKeys HostKeyStore
	// Topology 是目标设备与拨号设备的网络成员视图。
	Topology DialTopology
	// SuccessCache 用来把仍有效的成功地址提前；空值表示不读取。
	SuccessCache DialSuccessCacheSource
	// Observations 是本实例保存的本地连通观察，用来按实测结果调整顺
	// 序；读取失败时应传空列表。
	Observations []DialObservation
	// Now 用来判断成功地址记录是否仍有效。
	Now time.Time
}

// ServerDialPlanResult 是候选计划，加上本次规划实际解析出的成功地址缓
// 存；连接成功或主机密钥不一致时，调用方写回这个缓存。
type ServerDialPlanResult struct {
	Plan         DialAddressPlan
	SuccessCache DialSuccessCacheSource
}

// PlanServerDialCandidates 计算按服务器条目拨号实际会尝试的最终候选地
// 址计划：直连候选地址与服务器条目的主地址；条目已有主机密钥锚时，
// 还会追加目标设备登记的其他网络地址；条目尚无主机密钥锚时只保留虚拟
// 局域网候选。重排次序是：先用仍有效的成功地址缓存把最近连上的地址提
// 前，最后按本地实测结果重排，保证实测结论是最终顺序。真实拨号入口与
// 只读拓扑查询共用这一条规划；本函数不建立连接、不写任何缓存，缓存读
// 取失败时与真实拨号一致，告警后继续按已排好的顺序规划。
func PlanServerDialCandidates(input ServerDialPlanInput) (ServerDialPlanResult, error) {
	pin, err := input.HostKeys.GetEntryPin(input.Server)
	if err != nil {
		return ServerDialPlanResult{}, err
	}
	dialerMemberships := input.Topology.DialerMemberships
	if !input.Topology.DialerKnown {
		dialerMemberships = nil
	}
	plan := planServerDialAddresses(
		input.Topology.TargetMemberships, dialerMemberships, input.Server.Host, pin != nil,
		input.Topology.NetworkLinks,
	)
	if !input.Topology.DialerKnown && input.Topology.DialerUnknownReason != "" {
		plan.FallbackOnlyReason = input.Topology.DialerUnknownReason
	}
	if pin == nil {
		firstTrustNeedsVirtualLan := hasVirtualLanAddress(input.Topology.TargetMemberships)
		if !firstTrustNeedsVirtualLan {
			virtualLan, err := input.HostKeys.EntryVirtualLanAddresses(input.Server)
			if err != nil {
				return ServerDialPlanResult{}, err
			}
			firstTrustNeedsVirtualLan = len(virtualLan) > 0
		}
		if firstTrustNeedsVirtualLan {
			plan = keepVirtualLanCandidates(plan)
			if len(plan.Candidates) == 0 {
				if conflict := firstTrustVirtualLanAddressAlsoPhysical(
					input.Topology.TargetMemberships, dialerMemberships,
				); conflict != nil {
					return ServerDialPlanResult{}, conflict
				}
				return ServerDialPlanResult{}, ErrFirstTrustNoCommonVirtualLan
			}
		}
	}
	var successCache DialSuccessCacheSource
	if input.SuccessCache != nil && !fallbackOnlyDialPlan(plan) {
		successCache = input.SuccessCache
		if resolver, ok := successCache.(DialSuccessCacheResolver); ok {
			resolved, err := resolver.ResolveDialSuccessCache()
			if err != nil {
				warnDialSuccessCacheFailure("解析", err)
				successCache = nil
			} else {
				successCache = resolved
			}
		}
	}
	if successCache != nil {
		records, present, err := successCache.ServerDialSuccess(input.Server)
		if err != nil {
			warnDialSuccessCacheFailure("读取", err)
		}
		if present {
			plan = OrderServerDialPlanWithSuccess(plan, records, input.Now)
		}
	}
	plan = OrderDialPlanByMeasuredResults(plan, input.Observations, input.Now)
	return ServerDialPlanResult{Plan: plan, SuccessCache: successCache}, nil
}

// ConnectServerEntryWithResult 是 sshmgr 发起 SSH 连接的统一生产入口（所
// 有按服务器条目发起的连接都走这里）：按目标服务器条目规划候选地址、逐
// 个试连，返回已建立的客户端、结构化结果与连接说明。主机密钥与条目锚不
// 一致的地址会被跳过；说明只用网络名加序号或「兜底地址」指称。连接成功
// 的地址会写入请求显式携带的成功地址缓存。
func ConnectServerEntryWithResult(
	ctx context.Context, req ServerDialRequest,
) (*Client, ServerDialResult, error) {
	totalStarted := time.Now()
	result := ServerDialResult{}
	addressTimeout := req.AddressTimeout
	addressTimeoutExplicit := addressTimeout > 0
	if addressTimeout == 0 {
		resolved, explicit, err := resolveAddressTimeoutSetting()
		if err != nil {
			return nil, result, err
		}
		addressTimeout = resolved
		addressTimeoutExplicit = explicit
	}
	var topology DialTopology
	if req.Topology != nil {
		resolved, err := req.Topology.ServerDialTopology(req.Server)
		if err != nil {
			return nil, result, err
		}
		topology = resolved
	}
	observations := resolveDialObservations(req.Topology, req.Server)
	planned, err := PlanServerDialCandidates(ServerDialPlanInput{
		Server: req.Server, HostKeys: req.HostKeys, Topology: topology,
		SuccessCache: req.SuccessCache, Observations: observations, Now: time.Now(),
	})
	if err != nil {
		result.Hint = connectionTestPlanHint(err)
		return nil, result, err
	}
	plan := planned.Plan
	successCache := planned.SuccessCache
	observer := req.Observer
	if observer == nil {
		if resolver, ok := req.Topology.(DialObserverResolver); ok && resolver != nil {
			resolved, err := resolver.ResolveDialObserver()
			if err != nil {
				warnDialObserverFailure(err)
			} else {
				observer = resolved
			}
		}
	}
	hostKeyCallback, err := HostKeyTOFUWithSource(req.HostKeys, req.Server, req.HostKeyWriteSource)
	if err != nil {
		return nil, result, err
	}
	pin, err := req.HostKeys.GetEntryPin(req.Server)
	if err != nil {
		return nil, result, err
	}
	pinnedHostKeyAlgorithms := hostKeyAlgorithmsForPin(pin)
	// 只有“指纹锚且算法未知”才需要算法族探测；环境变量显式指定时保持原
	// 有旋钮语义，一律以用户指定为准，不做额外重试。
	retryUnknownPinAlgorithm := pin != nil &&
		pin.Format == store.PinFormatFingerprint && pin.KeyAlgorithm == "" &&
		hostKeyAlgos() == nil
	keepAlive := keepAliveSpec{}
	if req.KeepAlive {
		keepAlive = backgroundKeepAlive
	}
	failures := make([]DialAttemptError, 0, len(plan.Candidates))
	attemptCandidate := func(candidate DialAddress, hostKeyAlgorithms []string) (*Client, error) {
		candidateTimeout := addressTimeoutForCandidate(
			candidate, len(plan.Candidates), addressTimeout, addressTimeoutExplicit,
		)
		var releaseHostKeyVerification func()
		dialCtx, releaseHostKeyVerification, stopAddressTimeout := newHostKeyVerificationContext(ctx, candidateTimeout)
		candidateHostKeyCallback := hostKeyCallbackReleasingVerification(hostKeyCallback, releaseHostKeyVerification)
		attemptStarted := time.Now()
		cli, err := lowLevelDial(
			dialCtx, candidate.Address, req.Server.Port, req.Server.User, req.Auth,
			candidateHostKeyCallback, keepAlive, hostKeyAlgorithms,
		)
		if contextErr := dialCtx.Err(); contextErr != nil {
			if cli != nil {
				cli.Close()
			}
			err = contextErr
			stopAddressTimeout()
			if parentErr := ctx.Err(); parentErr != nil {
				return nil, parentErr
			}
		} else {
			stopAddressTimeout()
		}
		if err != nil && len(hostKeyAlgorithms) > 0 &&
			strings.Contains(err.Error(), "no common algorithm for host key") {
			err = fmt.Errorf("%w: %v", ErrHostKeyMismatch, err)
		}
		if observer != nil {
			outcome := DialAttemptOutcome{
				OK: err == nil, Category: ClassifyProbeDialError(err), Duration: time.Since(attemptStarted),
			}
			if errors.Is(err, ErrHostKeyMismatch) {
				outcome.Detail = "主机密钥不同"
			}
			observer.ObserveDialAttempt(req.Server, candidate, outcome)
		}
		return cli, err
	}

	for _, candidate := range plan.Candidates {
		candidateStarted := time.Now()
		cli, err := attemptCandidate(candidate, pinnedHostKeyAlgorithms)
		if retryUnknownPinAlgorithm && errors.Is(err, ErrHostKeyMismatch) {
			for _, family := range hostKeyAlgorithmFamilyAttempts() {
				retryClient, retryErr := attemptCandidate(candidate, family)
				if retryErr == nil {
					cli, err = retryClient, nil
					break
				}
				// 探测某个算法族时，服务器不支持该算法会造成“没有共同算
				// 法”。这不能覆盖第一次已经确认的指纹不一致；最终结论仍
				// 是主机密钥不同。
				if !errors.Is(retryErr, ErrHostKeyMismatch) {
					break
				}
			}
		}
		if parentErr := ctx.Err(); parentErr != nil {
			if cli != nil {
				cli.Close()
			}
			return nil, result, parentErr
		}
		attempt := models.ServerConnectionTestAttempt{
			NetworkName: candidate.NetworkName, Address: candidate.Address,
			Source: models.DialAddressSource(candidate.Source), Duration: time.Since(candidateStarted),
		}
		if err == nil {
			attempt.OK = true
			result.Attempts = append(result.Attempts, attempt)
			result.SuccessAddress = candidate.Address
			result.SuccessNetworkName = candidate.NetworkName
			result.SuccessSource = models.DialAddressSource(candidate.Source)
			if successCache != nil {
				record := DialSuccessRecord{
					Address: candidate.Address, SucceededAt: time.Now(), Duration: time.Since(candidateStarted),
				}
				if err := successCache.RecordServerDialSuccess(req.Server, record); err != nil {
					warnDialSuccessCacheFailure("写入", err)
				}
			}
			result.Duration = time.Since(totalStarted)
			if prober, ok := req.Topology.(DialBackgroundProbeSource); ok && prober != nil {
				prober.ProbeAfterSuccessfulDial(req.Server, plan.Candidates)
			}
			return cli, result, nil
		}
		attempt.FailureReason = connectionTestFailureReason(err, ClassifyProbeDialError(err))
		result.Attempts = append(result.Attempts, attempt)
		if errors.Is(err, ErrHostKeyMismatch) {
			if successCache != nil {
				if cacheErr := successCache.DeleteServerDialSuccess(req.Server, candidate.Address); cacheErr != nil {
					warnDialSuccessCacheFailure("清除", cacheErr)
				}
			}
			result.ConnectionNotes = append(
				result.ConnectionNotes, candidateLabel(candidate)+"呈现了不同的主机密钥，已跳过",
			)
		}
		failures = append(failures, DialAttemptError{Candidate: candidate, Err: err})
	}
	result.Duration = time.Since(totalStarted)
	dialErr := &ServerDialError{
		Failures: failures, Port: req.Server.Port, ServerName: req.Server.Name,
	}
	if plan.FallbackOnlyReason != "" {
		dialErr.Hint = fallbackRegisterCommonNetworkHint
		if hasOtherRegisteredCandidates(plan) {
			dialErr.Hint = otherRegisteredAddressesTriedHint
		}
		if plan.FallbackOnlyReason == FallbackOnlyLocalDeviceDeleted {
			dialErr.Hint = fallbackLocalDeviceDeletedHint
			if hasOtherRegisteredCandidates(plan) {
				dialErr.Hint = otherRegisteredLocalDeviceDeletedHint
			}
		}
	}
	result.Hint = dialErr.Hint
	return nil, result, dialErr
}

// 连接测试的可操作提示是程序内写定的白话文本，不包含任何秘密；持久保存与
// 页面展示都使用结构化字段，不解析底层错误。
const (
	fallbackRegisterCommonNetworkHint     = "检查这台电脑能不能连到它、地址和端口对不对。"
	otherRegisteredAddressesTriedHint     = "检查这台电脑能不能连到这些地址、地址和端口对不对。"
	otherRegisteredLocalDeviceDeletedHint = "这台电脑的登记已失效。先重新设定这台电脑，再检查这些地址。"
	fallbackLocalDeviceDeletedHint        = "这台电脑的登记已失效。先重新设定这台电脑，再重试。"
	hostKeyChangedHint                    = "确认是自己重装过这台服务器，再到网页的服务器详情里重新确认它的身份；没有重装过就先别连。"
	firstTrustNoCommonVirtualLanHint      = "第一次连接这台服务器，要通过虚拟网进行，这样才能确认没有认错机器；但这台电脑不在它的虚拟网里。两个办法：在一台已接入该虚拟网的电脑上先连一次；或者先在网页里删掉这台服务器的虚拟网地址，连上一次后再加回来。"
	firstTrustVirtualLanAlsoPhysicalHint  = "请把虚拟局域网地址与物理局域网地址分开登记，或改用带外锚定。"
)

// connectionTestPlanHint 返回规划阶段拒绝连接时的可操作提示；其他规划错误
// 没有固定提示，返回空串。
func connectionTestPlanHint(err error) string {
	switch {
	case errors.Is(err, ErrFirstTrustNoCommonVirtualLan):
		return firstTrustNoCommonVirtualLanHint
	case errors.Is(err, ErrFirstTrustVirtualLanAddressAlsoPhysical):
		return firstTrustVirtualLanAlsoPhysicalHint
	default:
		return ""
	}
}

// ConnectServerEntry 保留既有三返回值形态，供不需要结构化结果的调用方使
// 用；内部与结构化入口共用同一条拨号路径。
func ConnectServerEntry(ctx context.Context, req ServerDialRequest) (*Client, []string, error) {
	cli, result, err := ConnectServerEntryWithResult(ctx, req)
	return cli, result.ConnectionNotes, err
}

func connectionTestFailureReason(err error, category models.ProbeErrorCategory) models.ConnectionTestFailureReason {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrHostKeyMismatch):
		return models.ConnectionTestFailureHostKeyMismatch
	case category == models.ProbeErrorTimeout:
		return models.ConnectionTestFailureTimeout
	case category == models.ProbeErrorConnectionRefused,
		category == models.ProbeErrorNoRoute, category == models.ProbeErrorDNSFailure:
		return models.ConnectionTestFailurePortUnreachable
	case isAuthenticationFailure(err):
		return models.ConnectionTestFailureAuthentication
	default:
		return models.ConnectionTestFailureOther
	}
}

func isAuthenticationFailure(err error) bool {
	// golang.org/x/crypto/ssh v0.41.0 没有提供可判断类型的“登录认证被拒
	// 绝”错误；库的认证路径把拒绝原因拼进错误文本（unable to authenticate、
	// no supported methods remain）。因此这里只能按这两段固定错误文本识别，
	// 并用真实本地 SSH 测试服务器的错误口令与错误密钥用例钉住该分类。
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "unable to authenticate") ||
		strings.Contains(message, "no supported methods remain")
}

func warnDialSuccessCacheFailure(action string, err error) {
	fmt.Fprintf(os.Stderr, "sshmgr: 成功地址缓存%s失败（继续拨号）: %v\n", action, err)
}

func warnDialObserverFailure(err error) {
	fmt.Fprintf(os.Stderr, "sshmgr: 解析探测结果记录器失败（本次拨号不记录）: %v\n", err)
}

func fallbackOnlyDialPlan(plan DialAddressPlan) bool {
	return len(plan.Candidates) == 1 && plan.Candidates[0].Source == DialAddressFallback
}

func hasOtherRegisteredCandidates(plan DialAddressPlan) bool {
	for _, candidate := range plan.Candidates {
		if candidate.Source == DialAddressRegistered {
			return true
		}
	}
	return false
}

func hasVirtualLanAddress(memberships []*models.NetworkMembership) bool {
	for _, membership := range memberships {
		if membership != nil && membership.NetworkType == models.NetworkVirtual {
			return true
		}
	}
	return false
}

func keepVirtualLanCandidates(plan DialAddressPlan) DialAddressPlan {
	candidates := make([]DialAddress, 0, len(plan.Candidates))
	for _, candidate := range plan.Candidates {
		if candidate.Source == DialAddressVirtual {
			candidates = append(candidates, candidate)
		}
	}
	plan.Candidates = candidates
	return plan
}

// firstTrustVirtualLanAddressAlsoPhysical 在“只保留虚拟局域网候选”之后没
// 有候选时，区分“没有共同虚拟局域网”和“共同虚拟局域网地址被等价的共同
// 物理局域网地址去重”。后者说明双方确有共同虚拟局域网，但无法证明这次
// 连接走的是它，因此仍拒绝首次锚定，只是错误原因必须如实说明。
func firstTrustVirtualLanAddressAlsoPhysical(
	targetMemberships, dialerMemberships []*models.NetworkMembership,
) error {
	dialerNetworks := make(map[string]bool, len(dialerMemberships))
	for _, membership := range dialerMemberships {
		if membership != nil {
			dialerNetworks[membership.NetworkID] = true
		}
	}

	physicalNetworks := make(map[string]string)
	for _, membership := range targetMemberships {
		if membership == nil || !dialerNetworks[membership.NetworkID] ||
			membership.NetworkType != models.NetworkPhysical {
			continue
		}
		key := normalizeDialAddress(membership.Address)
		if _, exists := physicalNetworks[key]; !exists {
			physicalNetworks[key] = membership.NetworkName
		}
	}
	for _, membership := range targetMemberships {
		if membership == nil || !dialerNetworks[membership.NetworkID] ||
			membership.NetworkType != models.NetworkVirtual {
			continue
		}
		key := normalizeDialAddress(membership.Address)
		physicalNetwork, exists := physicalNetworks[key]
		if !exists {
			continue
		}
		return fmt.Errorf(
			"%w。地址 %s 同时登记在物理局域网 %s 与虚拟局域网 %s，无法证明这次连接走的是虚拟局域网，所以拒绝首次锚定。请改正网络成员登记，让虚拟局域网成员使用虚拟局域网自己的地址；或用带外锚定：sshmgr servers pin-hostkey <服务器条目名> --fingerprint SHA256:...（也可改用 --from-keyscan）。",
			ErrFirstTrustVirtualLanAddressAlsoPhysical, membership.Address,
			physicalNetwork, membership.NetworkName,
		)
	}
	return nil
}

// orderPlanWithDialSuccess 只重排同一优先级级别内部的地址；例外是其他已
// 登记网络地址：其中仍有效且仍在候选里的成功地址会先于服务器条目的
// 主地址，其余保持在它之后。直连候选地址始终在两者之前。
func orderPlanWithDialSuccess(plan DialAddressPlan, records []DialSuccessRecord, now time.Time) DialAddressPlan {
	durationByAddress := make(map[string]time.Duration, len(records))
	for _, record := range records {
		if !dialSuccessRecordValid(record, now) {
			continue
		}
		durationByAddress[normalizeDialAddress(record.Address)] = record.Duration
	}
	out := make([]DialAddress, 0, len(plan.Candidates))
	for _, source := range []DialAddressSource{DialAddressPhysical, DialAddressLinked, DialAddressVirtual} {
		var cached, uncached []DialAddress
		for _, candidate := range plan.Candidates {
			if candidate.Source != source {
				continue
			}
			if _, present := durationByAddress[normalizeDialAddress(candidate.Address)]; present {
				cached = append(cached, candidate)
				continue
			}
			uncached = append(uncached, candidate)
		}
		sort.SliceStable(cached, func(i, j int) bool {
			return durationByAddress[normalizeDialAddress(cached[i].Address)] <
				durationByAddress[normalizeDialAddress(cached[j].Address)]
		})
		out = append(out, cached...)
		out = append(out, uncached...)
	}
	registered := splitCandidatesByDialSuccess(
		plan.Candidates, DialAddressRegistered, durationByAddress,
	)
	sort.SliceStable(registered.cached, func(i, j int) bool {
		return durationByAddress[normalizeDialAddress(registered.cached[i].Address)] <
			durationByAddress[normalizeDialAddress(registered.cached[j].Address)]
	})
	if len(registered.cached) > 0 {
		out = append(out, registered.cached...)
	}
	fallback := splitCandidatesByDialSuccess(
		plan.Candidates, DialAddressFallback, durationByAddress,
	)
	sort.SliceStable(fallback.cached, func(i, j int) bool {
		return durationByAddress[normalizeDialAddress(fallback.cached[i].Address)] <
			durationByAddress[normalizeDialAddress(fallback.cached[j].Address)]
	})
	out = append(out, fallback.cached...)
	out = append(out, fallback.uncached...)
	out = append(out, registered.uncached...)
	plan.Candidates = out
	return plan
}

type splitDialSuccessCandidates struct {
	cached   []DialAddress
	uncached []DialAddress
}

func splitCandidatesByDialSuccess(
	candidates []DialAddress, source DialAddressSource, durationByAddress map[string]time.Duration,
) splitDialSuccessCandidates {
	var out splitDialSuccessCandidates
	for _, candidate := range candidates {
		if candidate.Source != source {
			continue
		}
		if _, present := durationByAddress[normalizeDialAddress(candidate.Address)]; present {
			out.cached = append(out.cached, candidate)
			continue
		}
		out.uncached = append(out.uncached, candidate)
	}
	return out
}

func dialAddressSourcesInPriorityOrder() []DialAddressSource {
	return []DialAddressSource{
		DialAddressPhysical, DialAddressLinked, DialAddressVirtual, DialAddressFallback, DialAddressRegistered,
	}
}

func resolveDialObservations(topology DialTopologySource, server *models.Server) []DialObservation {
	source, ok := topology.(DialObservationSource)
	if !ok || source == nil {
		return nil
	}
	observations, present, err := source.ServerDialObservations(server)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sshmgr: 读取本地探测记录失败（继续按登记顺序拨号）: %v\n", err)
		return nil
	}
	if !present {
		return nil
	}
	return observations
}

func dialAddressPriority(source DialAddressSource) int {
	for priority, candidate := range dialAddressSourcesInPriorityOrder() {
		if candidate == source {
			return priority
		}
	}
	return len(dialAddressSourcesInPriorityOrder())
}

func dialSuccessRecordValid(record DialSuccessRecord, now time.Time) bool {
	return record.Address != "" && record.Duration >= 0 &&
		!record.SucceededAt.IsZero() &&
		!record.SucceededAt.After(now) &&
		now.Sub(record.SucceededAt) <= DialSuccessCacheLifetime
}
