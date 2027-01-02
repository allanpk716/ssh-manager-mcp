package sharemanage

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/sharemount"
	"ssh-manager-mcp/internal/sharereach"
	"ssh-manager-mcp/internal/store"
)

// ReachCheckInput 是一次保存前连通检查的输入。Servers 接受服务器条目名
// 或编号；Device 接受设备名，为空时按 Address 查找已登记设备。
type ReachCheckInput struct {
	Address string
	Device  string
	Servers []string
}

// CheckReach 从每台所选服务器实测到网络硬盘 445 端口的连通性。检查命令
// 只包含地址、端口与超时，绝不发送共享账号或密码；多台并发 5，每台 15
// 秒。
func (m *Manager) CheckReach(
	ctx context.Context, input ReachCheckInput,
) ([]sharereach.ServerResult, error) {
	providerMemberships, err := m.providerMembershipsForReach(input)
	if err != nil {
		return nil, err
	}
	networkLinks, err := m.store.ListNetworkLinks()
	if err != nil {
		return nil, err
	}
	service := &sharereach.Service{
		Execute: func(ctx context.Context, server *models.Server, command string) (string, error) {
			result, execErr := m.mounter.Exec(ctx, server, sharemount.RemoteExecRequest{Command: command})
			if execErr != nil {
				return "", execErr
			}
			return result.Stdout, nil
		},
	}
	targets := make([]sharereach.ServerTarget, 0, len(input.Servers))
	for _, identifier := range input.Servers {
		server, err := resolveReachServer(m.store, identifier)
		if err != nil {
			return nil, err
		}
		candidates, err := reachCandidates(m.store, server, providerMemberships, networkLinks, input.Address)
		if err != nil {
			return nil, err
		}
		targets = append(targets, sharereach.ServerTarget{Server: server, Addresses: candidates})
	}
	return service.Check(ctx, targets), nil
}

// providerMembershipsForReach returns the provider device's network
// memberships, or nil for an unregistered address.
func (m *Manager) providerMembershipsForReach(input ReachCheckInput) ([]*models.NetworkMembership, error) {
	deviceName := strings.TrimSpace(input.Device)
	if deviceName == "" {
		device, err := m.store.DeviceForAddress(strings.TrimSpace(input.Address))
		if err != nil {
			return nil, err
		}
		if device != nil {
			deviceName = device.Name
		}
	}
	if deviceName == "" {
		return nil, nil
	}
	device, err := m.store.GetDevice(deviceName)
	if err != nil {
		return nil, err
	}
	if device == nil {
		return nil, fmt.Errorf("选定的设备 %s 不存在", deviceName)
	}
	return m.store.ListNetworkMembershipsByRegistration(device.Name)
}

// resolveReachServer resolves a server by ID or by name.
func resolveReachServer(st *store.Store, identifier string) (*models.Server, error) {
	identifier = strings.TrimSpace(identifier)
	server, err := st.GetServer(identifier)
	if err != nil {
		return nil, err
	}
	if server != nil {
		return server, nil
	}
	server, err = st.GetServerByName(identifier)
	if err != nil {
		return nil, fmt.Errorf("服务器条目 %s 不存在，请刷新后重试", identifier)
	}
	return server, nil
}

// reachCandidates computes candidate addresses for one server; a new address
// is tested directly.
func reachCandidates(
	st *store.Store, server *models.Server,
	providerMemberships []*models.NetworkMembership,
	networkLinks []*models.NetworkLink, formAddress string,
) ([]sharereach.AddressCandidate, error) {
	if len(providerMemberships) == 0 {
		candidate := sharereach.FormAddressCandidate(formAddress)
		if server.DeviceID != "" {
			serverDevice, err := st.GetDeviceByID(server.DeviceID)
			if err != nil {
				return nil, err
			}
			if serverDevice != nil {
				serverMemberships, err := st.ListNetworkMembershipsByRegistration(serverDevice.Name)
				if err != nil {
					return nil, err
				}
				candidate = routeNewShareAddress(st, formAddress, serverMemberships, networkLinks)
			}
		}
		return []sharereach.AddressCandidate{candidate}, nil
	}
	if server.DeviceID == "" {
		return sharereach.CandidatesForServer(providerMemberships, nil, networkLinks), nil
	}
	serverDevice, err := st.GetDeviceByID(server.DeviceID)
	if err != nil {
		return nil, err
	}
	if serverDevice == nil {
		return sharereach.CandidatesForServer(providerMemberships, nil, networkLinks), nil
	}
	serverMemberships, err := st.ListNetworkMembershipsByRegistration(serverDevice.Name)
	if err != nil {
		return nil, err
	}
	return sharereach.CandidatesForServer(providerMemberships, serverMemberships, networkLinks), nil
}

// routeNewShareAddress 在网络硬盘还是新地址、没有设备登记时，先用地址
// 判断它落在服务器自己的哪个已登记网络里。
func routeNewShareAddress(
	st *store.Store, address string,
	serverMemberships []*models.NetworkMembership,
	networkLinks []*models.NetworkLink,
) sharereach.AddressCandidate {
	candidate := sharereach.FormAddressCandidate(address)
	addr, err := netip.ParseAddr(strings.TrimSpace(address))
	if err != nil {
		return candidate
	}
	networks, err := st.ListNetworks(store.NetworkFilter{})
	if err != nil {
		return candidate
	}
	serverNetworks := make(map[string]bool, len(serverMemberships))
	for _, membership := range serverMemberships {
		if membership != nil {
			serverNetworks[membership.NetworkID] = true
		}
	}
	linkedTargets := make(map[string]bool, len(networkLinks))
	for _, link := range networkLinks {
		if link != nil && serverNetworks[link.FromNetworkID] {
			linkedTargets[link.ToNetworkID] = true
		}
	}
	bestRoute := sharereach.RouteNone
	var best *models.Network
	for _, network := range networks {
		if network.NetworkRange == "" {
			continue
		}
		prefix, prefixErr := netip.ParsePrefix(network.NetworkRange)
		if prefixErr != nil || !prefix.Masked().Contains(addr) {
			continue
		}
		route := sharereach.RouteNone
		switch network.Type {
		case models.NetworkPhysical:
			if serverNetworks[network.ID] {
				route = sharereach.RouteSameLAN
			} else if linkedTargets[network.ID] {
				route = sharereach.RouteLinkedLAN
			}
		case models.NetworkVirtual:
			if serverNetworks[network.ID] {
				route = sharereach.RouteVirtualLAN
			}
		}
		if routeRank(route) > routeRank(bestRoute) ||
			(routeRank(route) == routeRank(bestRoute) && best != nil && network.Name < best.Name) {
			bestRoute, best = route, network
		}
	}
	if best != nil && bestRoute != sharereach.RouteNone {
		candidate.Route = bestRoute
		candidate.NetworkName = best.Name
		candidate.NetworkType = best.Type
	} else {
		candidate.Route = sharereach.RouteNone
	}
	return candidate
}

func routeRank(route sharereach.RouteType) int {
	switch route {
	case sharereach.RouteSameLAN:
		return 3
	case sharereach.RouteLinkedLAN:
		return 2
	case sharereach.RouteVirtualLAN:
		return 1
	default:
		return 0
	}
}

// ReachChecks converts reach results into the store setup input. The
// measured success address is preserved for link registration.
func ReachChecks(results []sharereach.ServerResult) []store.SharedStorageSetupReachCheck {
	out := make([]store.SharedStorageSetupReachCheck, 0, len(results))
	for _, result := range results {
		check := store.SharedStorageSetupReachCheck{
			ServerID:  result.ServerID,
			Checked:   true,
			Reachable: result.Outcome == sharereach.OutcomeReachable,
			Unchecked: result.Outcome == sharereach.OutcomeUnchecked,
		}
		if check.Reachable {
			for _, line := range result.Lines {
				if line.Recommended && line.Reachable {
					check.SuccessAddress = line.Candidate.Address
					break
				}
			}
		}
		out = append(out, check)
	}
	return out
}

// LinkAndMountRequest 是详情页「登记互通并挂上」的请求：先按最近一次实
// 测能连的地址登记互通，再用同一套幂等挂载服务挂载。
type LinkAndMountRequest struct {
	Share          string
	Server         string
	SuccessAddress string
	Source         Source
}

// LinkAndMount registers the measured network link then mounts the share.
// The link note records that the owner confirmed it from a live check.
func (m *Manager) LinkAndMount(ctx context.Context, request LinkAndMountRequest) (*MountResult, error) {
	if m == nil || m.store == nil {
		return nil, errManagerWithoutStore
	}
	server, err := m.store.ResolveServer(request.Server)
	if err != nil {
		return nil, err
	}
	if server == nil {
		return nil, fmt.Errorf("服务器条目 %q 不存在", request.Server)
	}
	share, err := m.sharedStorage(request.Share)
	if err != nil {
		return nil, err
	}
	if server.DeviceID == "" {
		return nil, errors.New("这台服务器还没关联机器地图里的设备，不能登记互通")
	}
	serverDevice, err := m.store.GetDeviceByID(server.DeviceID)
	if err != nil {
		return nil, err
	}
	if serverDevice == nil {
		return nil, errors.New("这台服务器关联的机器地图里的设备不存在，不能登记互通")
	}
	if strings.TrimSpace(request.SuccessAddress) == "" {
		return nil, errors.New("最近一次检查没有记下能连的地址；先重新检查能不能连上再登记互通")
	}
	note := fmt.Sprintf("共享存储 %s 登记互通并挂上时由 %s 实测", share.Name, server.Name)
	if _, linkErr := m.store.AddShareMeasuredLink(
		serverDevice.Name, share.DeviceName, request.SuccessAddress, note,
		request.Source.storeSource(),
	); linkErr != nil && !errors.Is(linkErr, store.ErrNetworkLinkExists) {
		return nil, linkErr
	}
	return m.Mount(ctx, MountRequest{Share: request.Share, Server: request.Server, Source: request.Source})
}
