// Package webuitopology 把权威 vault 与客户端本地快照里的网络拓扑整理成
// Web UI 拓扑图页面使用的只读展示数据。
package webuitopology

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"ssh-manager-mcp/internal/clientcache"
	"ssh-manager-mcp/internal/dialdevice"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/probeobserve"
	"ssh-manager-mcp/internal/proberesults"
	"ssh-manager-mcp/internal/sshbroker"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

// openerSource 每次请求重新打开 vault，读取后关闭，不长期持有存储句柄。
type openerSource struct {
	open func() (*store.Store, func(), error)
}

// FromStoreOpener 返回按请求打开权威 vault 的拓扑来源，供单机与权威端适
// 配层使用。
func FromStoreOpener(open func() (*store.Store, func(), error)) webui.TopologySource {
	return openerSource{open: open}
}

// Topology 读取本机 vault 的全部拓扑数据。instance 是客户端实例名；单机
// 与权威端来源忽略它。
func (s openerSource) Topology(instance, from string) (*webui.TopologyData, error) {
	st, closeStore, err := s.open()
	if err != nil {
		return nil, err
	}
	defer closeStore()
	return FromStore(st).Topology(instance, from)
}

// storeSource 直接读取一个已打开的 vault，供 serve 进程复用长期存储句柄。
type storeSource struct {
	store *store.Store
}

// FromStore 返回绑定指定存储的拓扑来源。
func FromStore(st *store.Store) webui.TopologySource {
	return storeSource{store: st}
}

// Topology 读取 vault 里的站点、网络、设备、网络成员、服务器条目摘要、共
// 享存储、既有布局坐标，并按运行时状态解析本机设备。
func (s storeSource) Topology(instance, from string) (*webui.TopologyData, error) {
	st := s.store
	sites, err := st.ListSites()
	if err != nil {
		return nil, err
	}
	networks, err := st.ListNetworks(store.NetworkFilter{})
	if err != nil {
		return nil, err
	}
	devices, err := st.ListDevices(store.DeviceFilter{})
	if err != nil {
		return nil, err
	}
	coordinates, err := st.ListDeviceLayoutCoordinates()
	if err != nil {
		return nil, err
	}
	containerCoordinates, err := st.ListContainerLayoutCoordinates()
	if err != nil {
		return nil, err
	}
	networkLinks, err := st.ListNetworkLinks()
	if err != nil {
		return nil, err
	}
	local, err := dialdevice.Current(st, instance)
	if err != nil {
		return nil, err
	}
	dialer := local
	if from != "" && from != webui.TopologyProbeOriginSelf {
		remote, err := remoteDialDevice(st, devices, from)
		if err != nil {
			return nil, err
		}
		dialer = remote
	}

	data := &webui.TopologyData{
		Sites:             make([]webui.TopologySite, 0, len(sites)),
		Networks:          make([]webui.TopologyNetwork, 0, len(networks)),
		Devices:           make([]webui.TopologyDevice, 0, len(devices)),
		Memberships:       make([]webui.TopologyMembership, 0),
		Links:             make([]webui.TopologyNetworkLink, 0, len(networkLinks)),
		LayoutCoordinates: make([]webui.TopologyLayoutCoordinate, 0, len(coordinates)),
		ContainerLayoutCoordinates: make(
			[]webui.TopologyContainerLayoutCoordinate, 0, len(containerCoordinates)),
		LocalDevice: localDeviceView(local),
	}
	for _, site := range sites {
		data.Sites = append(data.Sites, webui.TopologySite{
			ID: site.ID, ParentID: site.ParentID, Name: site.Name,
			LocationPath: models.NewSiteTree(sites).PathString(site.ID), Note: site.Note,
		})
	}
	sort.Slice(data.Sites, func(i, j int) bool { return data.Sites[i].Name < data.Sites[j].Name })

	networkByID := make(map[string]*models.Network, len(networks))
	siteTree := models.NewSiteTree(sites)
	for _, network := range networks {
		networkByID[network.ID] = network
		data.Networks = append(data.Networks, networkView(network, siteTree))
	}
	sort.Slice(data.Networks, func(i, j int) bool { return data.Networks[i].Name < data.Networks[j].Name })
	for _, link := range networkLinks {
		data.Links = append(data.Links, webui.TopologyNetworkLink{
			FromNetworkID: link.FromNetworkID, ToNetworkID: link.ToNetworkID, Note: link.Note,
		})
	}
	observations := localObservations(instance, local)

	for _, device := range devices {
		servers, err := st.ListServersForDevice(device.Name)
		if err != nil {
			return nil, err
		}
		shared, err := st.ListSharedStorages(store.SharedStorageFilter{Device: device.Name})
		if err != nil {
			return nil, err
		}
		serverViews := make([]webui.TopologyDeviceServer, 0, len(servers))
		for _, server := range servers {
			host, hasCredential := serverDetail(st, server.ID)
			serverViews = append(serverViews, webui.TopologyDeviceServer{
				ID: server.ID, Name: server.Name, User: server.User,
				Host: host, Port: server.Port, Pinned: server.Pinned,
				HasCredential: hasCredential,
			})
		}
		sharedViews := make([]webui.TopologySharedStorage, 0, len(shared))
		for _, item := range shared {
			sharedViews = append(sharedViews, webui.TopologySharedStorage{ID: item.ID, Name: item.Name})
		}
		candidates, notice := candidatesView(
			device.Memberships, dialer, networkLinks, observations, device.ID, serverViews, from,
		)
		data.Devices = append(data.Devices, webui.TopologyDevice{
			ID: device.ID, Name: device.Name, Note: device.Note,
			Kind: deviceKind(len(serverViews), device.ClientName), ClientName: device.ClientName,
			SiteID: device.SiteID, LocationPath: siteTree.PathString(device.SiteID),
			LocationMismatches: locationMismatchViews(device.SiteID, device.Memberships, siteTree),
			Servers:            serverViews, SharedStorages: sharedViews,
			Candidates: candidates, CandidateNotice: notice,
		})
		for _, membership := range device.Memberships {
			data.Memberships = append(data.Memberships, membershipView(membership))
		}
	}
	sort.Slice(data.Devices, func(i, j int) bool { return data.Devices[i].Name < data.Devices[j].Name })
	sort.SliceStable(data.Memberships, func(i, j int) bool {
		return data.Memberships[i].RegistrationOrder < data.Memberships[j].RegistrationOrder
	})
	for _, coordinate := range coordinates {
		data.LayoutCoordinates = append(data.LayoutCoordinates, webui.TopologyLayoutCoordinate{
			ViewKey: coordinate.ViewKey, DeviceID: coordinate.DeviceID, X: coordinate.X, Y: coordinate.Y,
		})
	}
	for _, coordinate := range containerCoordinates {
		data.ContainerLayoutCoordinates = append(data.ContainerLayoutCoordinates, webui.TopologyContainerLayoutCoordinate{
			ViewKey: coordinate.ViewKey, EntityType: coordinate.EntityType,
			EntityID: coordinate.EntityID, X: coordinate.X, Y: coordinate.Y,
		})
	}
	return data, nil
}

// snapshotSource 读取客户端本地快照，按快照里的授权裁剪结果呈现。
type snapshotSource struct {
	load func(instance string) (*store.Snapshot, error)
}

// FromClientSnapshot 返回按客户端实例读取本地快照的拓扑来源。
func FromClientSnapshot(load func(instance string) (*store.Snapshot, error)) webui.TopologySource {
	return snapshotSource{load: load}
}

// Topology 把客户端快照里的拓扑段整理成与权威端一致的展示数据。
func (s snapshotSource) Topology(instance, from string) (*webui.TopologyData, error) {
	if from != "" && from != webui.TopologyProbeOriginSelf {
		return nil, errors.New("客户端只能以本机为起点查看机器地图。")
	}
	snapshot, err := s.load(instance)
	if err != nil {
		return nil, err
	}
	data := &webui.TopologyData{
		Sites:             make([]webui.TopologySite, 0, len(snapshot.Sites)),
		Networks:          make([]webui.TopologyNetwork, 0, len(snapshot.Networks)),
		Devices:           make([]webui.TopologyDevice, 0, len(snapshot.Devices)),
		Memberships:       make([]webui.TopologyMembership, 0, len(snapshot.NetworkMemberships)),
		Links:             make([]webui.TopologyNetworkLink, 0, len(snapshot.NetworkLinks)),
		LayoutCoordinates: make([]webui.TopologyLayoutCoordinate, 0, len(snapshot.DeviceLayoutCoordinates)),
		ContainerLayoutCoordinates: make(
			[]webui.TopologyContainerLayoutCoordinate, 0, len(snapshot.ContainerLayoutCoordinates)),
	}
	sites := make([]*models.Site, 0, len(snapshot.Sites))
	for _, site := range snapshot.Sites {
		sites = append(sites, &models.Site{ID: site.ID, ParentID: site.ParentID, Name: site.Name})
	}
	siteTree := models.NewSiteTree(sites)
	for _, site := range snapshot.Sites {
		data.Sites = append(data.Sites, webui.TopologySite{
			ID: site.ID, ParentID: site.ParentID, Name: site.Name,
			LocationPath: siteTree.PathString(site.ID), Note: site.Note,
		})
	}
	sort.Slice(data.Sites, func(i, j int) bool { return data.Sites[i].Name < data.Sites[j].Name })

	networks := make(map[string]store.SnapshotNetwork, len(snapshot.Networks))
	for _, network := range snapshot.Networks {
		networks[network.ID] = network
		data.Networks = append(data.Networks, webui.TopologyNetwork{
			ID: network.ID, Name: network.Name, Type: network.Type,
			SiteID: network.SiteID, Note: network.Note, NetworkRange: network.CIDR,
			LocationPath:  siteTree.PathString(network.SiteID),
			BandwidthMbps: network.BandwidthMbps, Metered: network.Metered,
		})
	}
	for _, network := range snapshot.Networks {
		if network.Type == string(models.NetworkPhysical) {
			for _, site := range snapshot.Sites {
				if site.ID == network.SiteID {
					for i := range data.Networks {
						if data.Networks[i].ID == network.ID {
							data.Networks[i].SiteName = site.Name
						}
					}
				}
			}
		}
	}
	sort.Slice(data.Networks, func(i, j int) bool { return data.Networks[i].Name < data.Networks[j].Name })

	pinned := make(map[string]bool, len(snapshot.EntryHostKeys))
	for _, pin := range snapshot.EntryHostKeys {
		pinned[pin.ServerID] = true
	}
	membershipsByDevice := make(map[string][]*models.NetworkMembership)
	for i := range snapshot.NetworkMemberships {
		membership := snapshot.NetworkMemberships[i]
		network, ok := networks[membership.NetworkID]
		if !ok {
			continue
		}
		model := &models.NetworkMembership{
			DeviceID: membership.DeviceID, NetworkID: membership.NetworkID,
			NetworkType: models.NetworkType(network.Type), Address: membership.Address,
			SiteID:      network.SiteID,
			NetworkName: network.Name, RegistrationOrder: membership.RegistrationOrder,
		}
		membershipsByDevice[membership.DeviceID] = append(membershipsByDevice[membership.DeviceID], model)
		data.Memberships = append(data.Memberships, webui.TopologyMembership{
			DeviceID: membership.DeviceID, NetworkID: membership.NetworkID,
			Address: membership.Address, RegistrationOrder: membership.RegistrationOrder,
		})
	}

	local := localDeviceFromSnapshot(snapshot, instance, membershipsByDevice)
	networkLinks := make([]*models.NetworkLink, 0, len(snapshot.NetworkLinks))
	for _, link := range snapshot.NetworkLinks {
		networkLinks = append(networkLinks, &models.NetworkLink{
			FromNetworkID: link.FromNetworkID, ToNetworkID: link.ToNetworkID, Note: link.Note,
		})
		data.Links = append(data.Links, webui.TopologyNetworkLink{
			FromNetworkID: link.FromNetworkID, ToNetworkID: link.ToNetworkID, Note: link.Note,
		})
	}
	observations := localObservations(instance, local)
	data.LocalDevice = webui.TopologyLocalDevice{Known: false, Reason: string(local.Reason)}
	if local.Known && local.Device != nil {
		data.LocalDevice = webui.TopologyLocalDevice{Known: true, DeviceID: local.Device.ID, DeviceName: local.Device.Name}
	}
	for _, device := range snapshot.Devices {
		serverViews := make([]webui.TopologyDeviceServer, 0)
		for _, server := range snapshot.Servers {
			if server.DeviceID != device.ID {
				continue
			}
			serverViews = append(serverViews, webui.TopologyDeviceServer{
				ID: server.ID, Name: server.Name, User: server.User, Host: server.Host,
				Port: server.Port, Pinned: pinned[server.ID],
			})
		}
		sort.Slice(serverViews, func(i, j int) bool { return serverViews[i].Name < serverViews[j].Name })
		sharedViews := make([]webui.TopologySharedStorage, 0)
		for _, shared := range snapshot.SharedStorages {
			if shared.DeviceID == device.ID {
				sharedViews = append(sharedViews, webui.TopologySharedStorage{ID: shared.ID, Name: shared.Name})
			}
		}
		sort.Slice(sharedViews, func(i, j int) bool { return sharedViews[i].Name < sharedViews[j].Name })
		candidates, notice := candidatesView(
			membershipsByDevice[device.ID], local, networkLinks, observations, device.ID,
			serverViews, from,
		)
		data.Devices = append(data.Devices, webui.TopologyDevice{
			ID: device.ID, Name: device.Name, Note: device.Note,
			Kind: deviceKind(len(serverViews), device.ClientName), ClientName: device.ClientName,
			SiteID: device.SiteID, LocationPath: siteTree.PathString(device.SiteID),
			LocationMismatches: locationMismatchViews(device.SiteID, membershipsByDevice[device.ID], siteTree),
			Servers:            serverViews, SharedStorages: sharedViews,
			Candidates: candidates, CandidateNotice: notice,
		})
	}
	sort.Slice(data.Devices, func(i, j int) bool { return data.Devices[i].Name < data.Devices[j].Name })
	sort.SliceStable(data.Memberships, func(i, j int) bool {
		return data.Memberships[i].RegistrationOrder < data.Memberships[j].RegistrationOrder
	})
	for _, coordinate := range snapshot.DeviceLayoutCoordinates {
		data.LayoutCoordinates = append(data.LayoutCoordinates, webui.TopologyLayoutCoordinate{
			ViewKey: coordinate.ViewKey, DeviceID: coordinate.DeviceID, X: coordinate.X, Y: coordinate.Y,
		})
	}
	for _, coordinate := range snapshot.ContainerLayoutCoordinates {
		data.ContainerLayoutCoordinates = append(data.ContainerLayoutCoordinates, webui.TopologyContainerLayoutCoordinate{
			ViewKey: coordinate.ViewKey, EntityType: coordinate.EntityType,
			EntityID: coordinate.EntityID, X: coordinate.X, Y: coordinate.Y,
		})
	}
	return data, nil
}

func networkView(network *models.Network, tree *models.SiteTree) webui.TopologyNetwork {
	return webui.TopologyNetwork{
		ID: network.ID, Name: network.Name, Type: string(network.Type),
		SiteID: network.SiteID, SiteName: network.SiteName, Note: network.Note,
		LocationPath: tree.PathString(network.SiteID),
		NetworkRange: network.NetworkRange, BandwidthMbps: network.BandwidthMbps,
		Metered: network.Metered,
	}
}

// locationMismatchViews 返回机器地点与它物理局域网覆盖地点的不一致提
// 示。机器未登记地点、网络未覆盖地点或覆盖范围包含机器地点时不提示；
// 这是提示字段，不是写入校验。
func locationMismatchViews(
	deviceSiteID string, memberships []*models.NetworkMembership, tree *models.SiteTree,
) []webui.TopologyLocationMismatch {
	if deviceSiteID == "" {
		return nil
	}
	var mismatches []webui.TopologyLocationMismatch
	for _, membership := range memberships {
		if membership == nil || membership.NetworkType != models.NetworkPhysical || membership.SiteID == "" {
			continue
		}
		if tree.Covers(membership.SiteID, deviceSiteID) {
			continue
		}
		mismatches = append(mismatches, webui.TopologyLocationMismatch{
			NetworkID: membership.NetworkID, NetworkName: membership.NetworkName,
			DeviceLocationPath:  tree.PathString(deviceSiteID),
			NetworkLocationPath: tree.PathString(membership.SiteID),
		})
	}
	return mismatches
}

func membershipView(membership *models.NetworkMembership) webui.TopologyMembership {
	return webui.TopologyMembership{
		DeviceID: membership.DeviceID, NetworkID: membership.NetworkID,
		Address: membership.Address, RegistrationOrder: membership.RegistrationOrder,
	}
}

func deviceKind(serverCount int, clientName string) string {
	if serverCount > 0 {
		return "server"
	}
	if clientName != "" {
		return "client"
	}
	return "unmanaged"
}

func localDeviceView(local dialdevice.Result) webui.TopologyLocalDevice {
	if !local.Known || local.Device == nil {
		return webui.TopologyLocalDevice{Known: false, Reason: string(local.Reason)}
	}
	return webui.TopologyLocalDevice{
		Known: true, DeviceID: local.Device.ID, DeviceName: local.Device.Name,
	}
}

// remoteDialDevice 按服务器条目标识找到它所属的设备，用该设备的网络成员
// 关系计算候选 SSH 地址；这与经服务器执行探测时的起点解析保持一致。
func remoteDialDevice(st *store.Store, devices []*models.Device, from string) (dialdevice.Result, error) {
	servers, err := st.ListServers()
	if err != nil {
		return dialdevice.Result{}, err
	}
	deviceID := ""
	for _, server := range servers {
		if server.ID == from {
			deviceID = server.DeviceID
			break
		}
	}
	if deviceID == "" {
		return dialdevice.Result{Known: false}, nil
	}
	for _, device := range devices {
		if device.ID == deviceID {
			return dialdevice.Result{Known: true, Device: device}, nil
		}
	}
	return dialdevice.Result{Known: false}, nil
}

// localDeviceFromSnapshot 解析客户端本机设备：优先读实例 cache.meta.json 记
// 录的设备标识；旧缓存没有这个字段时，用快照里唯一带设备码关联的设备推断。
func localDeviceFromSnapshot(
	snapshot *store.Snapshot, instance string, memberships map[string][]*models.NetworkMembership,
) dialdevice.Result {
	deviceID := cacheDeviceID(instance)
	devices := make([]*models.Device, 0, len(snapshot.Devices))
	var associated []*models.Device
	for i := range snapshot.Devices {
		device := snapshot.Devices[i]
		model := &models.Device{
			ID: device.ID, Name: device.Name, Note: device.Note,
			ClientTokenID: device.ClientTokenID, ClientName: device.ClientName,
			Memberships: memberships[device.ID],
		}
		devices = append(devices, model)
		if device.ClientTokenID != "" {
			associated = append(associated, model)
		}
	}
	if deviceID != "" {
		for _, device := range devices {
			if device.ID == deviceID {
				return dialdevice.Result{Known: true, Device: device}
			}
		}
		return dialdevice.Result{Known: false, Reason: dialdevice.ReasonDeviceMissingFromSnapshot}
	}
	if len(associated) == 1 {
		return dialdevice.Result{Known: true, Device: associated[0]}
	}
	return dialdevice.Result{Known: false, Reason: dialdevice.ReasonClientDeviceNotRecorded}
}

// cacheDeviceID 读取客户端实例 cache.meta.json 里的设备标识；读取失败按没
// 有记录处理，后续再走旧缓存的推断路径。
func cacheDeviceID(instance string) string {
	directory, err := clientcache.DirectoryFor(instance)
	if err != nil {
		return ""
	}
	file, err := os.Open(filepath.Join(directory, "cache.meta.json"))
	if err != nil {
		return ""
	}
	defer file.Close()
	var meta struct {
		DeviceID string `json:"device_id"`
	}
	if json.NewDecoder(io.LimitReader(file, 1<<20)).Decode(&meta) != nil {
		return ""
	}
	return meta.DeviceID
}

// candidatesView 复用统一拨号入口的直连规划：物理局域网、互通的局域网、
// 虚拟局域网在前，服务器条目兜底主机最后。返回的提示在人无法按已知线路
// 排序时说明原因。
func candidatesView(
	targetMemberships []*models.NetworkMembership,
	dialer dialdevice.Result,
	networkLinks []*models.NetworkLink,
	observations []proberesults.Observation,
	targetDeviceID string,
	servers []webui.TopologyDeviceServer,
	from string,
) ([]webui.TopologyCandidate, string) {
	originLabel := "本机"
	if from != "" && from != webui.TopologyProbeOriginSelf {
		originLabel = "起点服务器 " + from
		if dialer.Known && dialer.Device != nil {
			originLabel = "起点设备 " + dialer.Device.Name
		}
	}
	candidates := make([]webui.TopologyCandidate, 0)
	if !dialer.Known || dialer.Device == nil {
		for _, server := range servers {
			candidates = append(candidates, fallbackCandidate(server))
		}
		if from != "" && from != webui.TopologyProbeOriginSelf {
			return candidates, "找不到起点服务器 " + from + "，或它还未关联机器地图里的机器；无法按已知直连线路排序，以下只列出服务器条目地址。"
		}
		return candidates, unknownDialerNotice(dialer.Reason, len(targetMemberships))
	}
	plan := sshbroker.PlanDirectAddresses(targetMemberships, dialer.Device.Memberships, networkLinks)
	plan = sshbroker.OrderDialPlanByMeasuredResults(
		plan, webuiDialObservations(observations, dialer.Device.ID, targetDeviceID), time.Now(),
	)
	for _, candidate := range plan.Candidates {
		candidates = append(candidates, webui.TopologyCandidate{
			Address: candidate.Address, NetworkName: candidate.NetworkName,
			Source: string(candidate.Source),
		})
	}
	seen := make(map[string]bool, len(candidates)+len(servers))
	for _, candidate := range candidates {
		seen[store.NormalizeSSHHost(candidate.Address)] = true
	}
	for _, server := range servers {
		if server.Host == "" {
			continue
		}
		fallback := fallbackCandidate(server)
		normalized := store.NormalizeSSHHost(server.Host)
		if seen[normalized] {
			continue
		}
		seen[normalized] = true
		candidates = append(candidates, fallback)
	}
	notice := ""
	switch plan.FallbackOnlyReason {
	case sshbroker.FallbackOnlyNoCommonNetwork:
		notice = originLabel + "与这台设备没有已知直连线路，只能使用服务器条目地址；可以让 owner 在机器地图里点自动整理。"
	case sshbroker.FallbackOnlyDialerUnknown:
		notice = unknownDialerNotice(dialer.Reason, len(targetMemberships))
	}
	if notice == "" && len(targetMemberships) == 0 && len(servers) > 0 {
		notice = "这台设备还没有登记网络地址，只能使用服务器条目地址。"
	}
	return candidates, notice
}

func fallbackCandidate(server webui.TopologyDeviceServer) webui.TopologyCandidate {
	return webui.TopologyCandidate{Source: "fallback", ServerName: server.Name, Address: server.Host}
}

func localObservations(instance string, local dialdevice.Result) []proberesults.Observation {
	if !local.Known || local.Device == nil {
		return nil
	}
	results, found, err := probeobserve.ResultsFor(instance)
	if err != nil || !found {
		return nil
	}
	observations, err := results.ListReadOnly(local.Device.ID, "")
	if err != nil {
		return nil
	}
	return observations
}

func webuiDialObservations(
	observations []proberesults.Observation, originDeviceID, targetDeviceID string,
) []sshbroker.DialObservation {
	out := make([]sshbroker.DialObservation, 0, len(observations))
	for _, observation := range observations {
		if observation.OriginDeviceID != originDeviceID ||
			observation.TargetDeviceID != targetDeviceID {
			continue
		}
		out = append(out, sshbroker.DialObservation{
			Network: observation.Network, Address: observation.Address, OK: observation.OK,
			Duration: observation.Duration, ObservedAt: observation.ObservedAt,
			Source:              observation.Source,
			LastProbeDuration:   observation.LastProbeDuration,
			LastProbeObservedAt: observation.LastProbeObservedAt,
		})
	}
	return out
}

// serverDetail 返回服务器条目的兜底主机地址与是否挂了登录方式。
// ListServersForDevice 的摘要不带这两个字段，这里按内部标识读取一次详
// 情；找不到时返回空串与假，页面跳过这一条。
func serverDetail(st *store.Store, id string) (string, bool) {
	server, err := st.GetServer(id)
	if err != nil || server == nil {
		return "", false
	}
	return server.Host, server.CredentialID != ""
}

func unknownDialerNotice(reason dialdevice.Reason, membershipCount int) string {
	switch reason {
	case dialdevice.ReasonLocalDeviceNotSet:
		return "本机设备尚未登记，无法按已知直连线路排序；以下只列出服务器条目地址。"
	case dialdevice.ReasonLocalDeviceDeleted:
		return "本机设备已从机器地图删除，无法按已知直连线路排序；以下只列出服务器条目地址。"
	case dialdevice.ReasonDeviceMissingFromSnapshot:
		return "本机设备不在当前快照里，无法按已知直连线路排序；以下只列出服务器条目地址。"
	case dialdevice.ReasonClientDeviceNotRecorded:
		return "本机设备还没有随快照记录，无法按已知直连线路排序；以下只列出服务器条目地址。"
	default:
		return "本机设备无法识别，无法按已知直连线路排序；以下只列出服务器条目地址。"
	}
}
