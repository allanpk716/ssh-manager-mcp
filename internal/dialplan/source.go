// Package dialplan 把当前存储快照与本机拨号设备整理成统一拨号入口使用的
// 网络拓扑视图。
package dialplan

import (
	"path/filepath"

	"ssh-manager-mcp/internal/clientcache"
	"ssh-manager-mcp/internal/dialdevice"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/probeobserve"
	"ssh-manager-mcp/internal/proberesults"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/sshbroker"
	"ssh-manager-mcp/internal/store"
)

// StoreSource 每次拨号时从存储读取网络拓扑。instance 是客户端缓存实例名；
// 空值表示单机部署与权威端读取本机设备设定，或客户端缓存按裁剪快照里唯一
// 保留的设备码关联识别本机。
type StoreSource struct {
	store    *store.Store
	instance string
}

var _ sshbroker.DialSuccessCacheSource = (*StoreSource)(nil)

// NewStoreSource 返回绑定到指定存储的拓扑来源；这个存储可以是当前热更新
// 后的客户端缓存存储。
func NewStoreSource(st *store.Store, instance string) *StoreSource {
	return &StoreSource{store: st, instance: instance}
}

// ServerDialTopology 从当前存储代解析目标设备与本机设备的网络成员。
func (s *StoreSource) ServerDialTopology(server *models.Server) (sshbroker.DialTopology, error) {
	if s == nil || s.store == nil || server == nil || server.DeviceID == "" {
		return sshbroker.DialTopology{}, nil
	}
	target, err := deviceByID(s.store, server.DeviceID)
	if err != nil || target == nil {
		return sshbroker.DialTopology{}, err
	}
	targetMemberships, err := s.store.ListNetworkMembershipsByRegistration(target.Name)
	if err != nil {
		return sshbroker.DialTopology{}, err
	}
	networkLinks, err := s.store.ListNetworkLinks()
	if err != nil {
		return sshbroker.DialTopology{}, err
	}

	var current dialdevice.Result
	if s.instance != "" {
		current, err = dialdevice.Current(s.store, s.instance)
	} else {
		current, err = dialdevice.CurrentForClientCache(s.store)
	}
	if err != nil {
		return sshbroker.DialTopology{}, err
	}
	if !current.Known || current.Device == nil {
		topology := sshbroker.DialTopology{TargetMemberships: targetMemberships}
		if current.Reason == dialdevice.ReasonLocalDeviceDeleted {
			topology.DialerUnknownReason = sshbroker.FallbackOnlyLocalDeviceDeleted
		}
		return topology, nil
	}
	dialerMemberships, err := s.store.ListNetworkMembershipsByRegistration(current.Device.Name)
	if err != nil {
		return sshbroker.DialTopology{}, err
	}
	return sshbroker.DialTopology{
		TargetMemberships: targetMemberships, DialerMemberships: dialerMemberships,
		NetworkLinks: networkLinks,
		DialerKnown:  true,
	}, nil
}

// ResolveDialSuccessCache 每次拨号只解析一次角色状态与本实例的缓存位置。
// 当前部署形态没有可写缓存时返回空缓存。
func (s *StoreSource) ResolveDialSuccessCache() (sshbroker.DialSuccessCacheSource, error) {
	cache, ok, err := s.successCache()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return cache, nil
}

// ResolveDialObserver 为统一拨号入口解析真实 SSH 连接顺带记录的观察者。
// 当前部署形态没有可写探测结果文件时返回空观察者。
func (s *StoreSource) ResolveDialObserver() (sshbroker.DialAttemptObserver, error) {
	path, ok, err := probeobserve.PathFor(s.instance)
	if err != nil || !ok {
		return nil, err
	}
	return probeobserve.NewDialObserver(s.store, s.instance, path), nil
}

// ServerDialObservations 读取本实例为这个服务器条目保存的本地连通观察。
// 当前实例没有本机设备或没有可写位置时返回没有观察。
func (s *StoreSource) ServerDialObservations(server *models.Server) ([]sshbroker.DialObservation, bool, error) {
	if s == nil || s.store == nil || server == nil || server.DeviceID == "" {
		return nil, false, nil
	}
	current, err := s.currentDevice()
	if err != nil {
		return nil, false, err
	}
	if !current.Known || current.Device == nil {
		return nil, false, nil
	}
	path, ok, err := probeobserve.PathFor(s.instance)
	if err != nil || !ok {
		return nil, false, err
	}
	observations, err := proberesults.NewFileProbeResults(path).ListReadOnly(current.Device.ID, server.DeviceID)
	if err != nil {
		return nil, false, err
	}
	out := make([]sshbroker.DialObservation, 0, len(observations))
	for _, observation := range observations {
		out = append(out, sshbroker.DialObservation{
			Network: observation.Network, Address: observation.Address, OK: observation.OK,
			Duration: observation.Duration, ObservedAt: observation.ObservedAt, Source: observation.Source,
			LastProbeDuration:   observation.LastProbeDuration,
			LastProbeObservedAt: observation.LastProbeObservedAt,
		})
	}
	return out, true, nil
}

// ServerDialSuccess 读取这个实例为服务器条目记录的仍有效成功地址。
func (s *StoreSource) ServerDialSuccess(server *models.Server) ([]sshbroker.DialSuccessRecord, bool, error) {
	cache, ok, err := s.successCache()
	if err != nil || !ok {
		return nil, false, err
	}
	return cache.Successes(server)
}

// RecordServerDialSuccess 写入服务器条目的最近成功地址。
func (s *StoreSource) RecordServerDialSuccess(server *models.Server, record sshbroker.DialSuccessRecord) error {
	cache, ok, err := s.successCache()
	if err != nil || !ok {
		return err
	}
	return cache.Record(server, record)
}

// DeleteServerDialSuccess 删除服务器条目的成功地址记录。
func (s *StoreSource) DeleteServerDialSuccess(server *models.Server, address string) error {
	cache, ok, err := s.successCache()
	if err != nil || !ok {
		return err
	}
	return cache.Delete(server, address)
}

func (s *StoreSource) successCache() (*sshbroker.FileDialSuccessCache, bool, error) {
	if s.instance != "" {
		directory, err := clientcache.DirectoryFor(s.instance)
		if err != nil {
			return nil, false, err
		}
		return sshbroker.NewFileDialSuccessCache(filepath.Join(directory, "ssh-dial-successes.json")), true, nil
	}
	state, err := roles.Load()
	if err != nil {
		return nil, false, err
	}
	if state == nil {
		return nil, false, nil
	}

	var directory string
	switch state.Role {
	case roles.RoleClient:
		resolved, err := clientcache.DirectoryFor(s.instance)
		if err != nil {
			return nil, false, err
		}
		directory = resolved
	case roles.RoleStandalone, roles.RoleServer:
		statePath, err := roles.LocalDevicePath()
		if err != nil {
			return nil, false, err
		}
		directory = filepath.Dir(statePath)
	default:
		return nil, false, nil
	}
	return sshbroker.NewFileDialSuccessCache(filepath.Join(directory, "ssh-dial-successes.json")), true, nil
}

func deviceByID(st *store.Store, id string) (*models.Device, error) {
	devices, err := st.ListDevices(store.DeviceFilter{})
	if err != nil {
		return nil, err
	}
	for _, device := range devices {
		if device.ID == id {
			return device, nil
		}
	}
	return nil, nil
}

func (s *StoreSource) currentDevice() (dialdevice.Result, error) {
	if s.instance != "" {
		return dialdevice.Current(s.store, s.instance)
	}
	return dialdevice.CurrentForClientCache(s.store)
}
