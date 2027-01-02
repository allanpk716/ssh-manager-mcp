package webuishares

import (
	"context"
	"sort"
	"strings"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/sharemanage"
	"ssh-manager-mcp/internal/sharereach"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

// ReachCheckerFromStore returns a share reach checker bound to a store
// opener. Every check opens the store once, then runs the shared
// sharemanage reach service on each selected server through the unified dial
// path. No share account or password is ever sent.
func ReachCheckerFromStore(
	open func() (*store.Store, func(), error),
) webui.ShareReachChecker {
	return reachChecker{open: open}
}

type reachChecker struct {
	open func() (*store.Store, func(), error)
}

// CheckShareReach measures TCP 445 reachability from each selected server to
// the provider device's registered addresses, or the form address when the
// device is not registered yet.
func (c reachChecker) CheckShareReach(
	ctx context.Context, form webui.ShareReachForm,
) ([]webui.ShareReachServerResult, error) {
	var results []webui.ShareReachServerResult
	err := withStore(c.open, func(st *store.Store) error {
		checked, checkErr := sharemanage.New(st).CheckReach(ctx, sharemanage.ReachCheckInput{
			Address: form.Address, Device: form.Device, Servers: form.ServerIDs,
		})
		if checkErr != nil {
			return checkErr
		}
		results = shareReachViews(checked, shareReachVirtualNetworks(st, checked))
		return nil
	})
	return results, err
}

// shareReachViews converts domain results into webui view rows.
func shareReachViews(
	results []sharereach.ServerResult, virtualNetworks map[string]string,
) []webui.ShareReachServerResult {
	out := make([]webui.ShareReachServerResult, 0, len(results))
	for _, result := range results {
		view := webui.ShareReachServerResult{
			ServerID: result.ServerID, ServerName: result.ServerName,
			Outcome: string(result.Outcome), Reason: result.Reason,
			Conclusion: result.Conclusion, CheckedAt: result.CheckedAt.Format(time.RFC3339),
			VirtualNetworkName: virtualNetworks[result.ServerID],
		}
		if result.Outcome == sharereach.OutcomeReachable {
			for _, line := range result.Lines {
				if line.Recommended && line.Reachable {
					view.SuccessAddress = line.Candidate.Address
					break
				}
			}
		}
		for _, line := range result.Lines {
			medianMilli := int64(-1)
			if line.Reachable && line.Duration >= 0 {
				medianMilli = line.Duration.Milliseconds()
			}
			lineView := webui.ShareReachLine{
				NetworkName: line.Candidate.NetworkName,
				Route:       string(line.Candidate.Route),
				RouteLabel:  line.Candidate.Route.RouteLabel(),
				Reachable:   line.Reachable,
				MedianMilli: medianMilli,
				Recommended: line.Recommended,
				Reason:      models.ProbeErrorCategoryLabel(line.ErrorCategory),
			}
			lineView.Label = webui.ShareReachLineText(lineView)
			view.Lines = append(view.Lines, lineView)
		}
		out = append(out, view)
	}
	return out
}

// shareReachVirtualNetworks 找每台服务器已经登记的虚拟局域网名，供连不
// 上时的处理办法写出具体软件名。
func shareReachVirtualNetworks(
	st *store.Store, results []sharereach.ServerResult,
) map[string]string {
	out := make(map[string]string, len(results))
	for _, result := range results {
		server, err := st.ResolveServer(result.ServerID)
		if err != nil || server == nil || server.DeviceID == "" {
			continue
		}
		device, err := st.GetDeviceByID(server.DeviceID)
		if err != nil || device == nil {
			continue
		}
		memberships, err := st.ListNetworkMemberships(device.Name)
		if err != nil {
			continue
		}
		names := make([]string, 0)
		for _, membership := range memberships {
			if membership.NetworkType != models.NetworkVirtual {
				continue
			}
			if name := strings.TrimSpace(membership.NetworkName); name != "" {
				names = append(names, name)
			}
		}
		if len(names) == 0 {
			continue
		}
		sort.Strings(names)
		out[result.ServerID] = names[0]
	}
	return out
}

// ShareReachChecks converts webui reach results into the store input the
// setup transaction consumes.
func ShareReachChecks(results []webui.ShareReachServerResult) []store.SharedStorageSetupReachCheck {
	out := make([]store.SharedStorageSetupReachCheck, 0, len(results))
	for _, result := range results {
		check := store.SharedStorageSetupReachCheck{
			ServerID:       result.ServerID,
			Checked:        result.Outcome != "",
			Reachable:      result.Outcome == webui.ShareReachOutcomeReachable,
			Unchecked:      result.Outcome == webui.ShareReachOutcomeUnchecked,
			SuccessAddress: result.SuccessAddress,
		}
		out = append(out, check)
	}
	return out
}

// decorateStoreShareRoutes fills the registered best route for each
// mountable server view. Registration only; no network access.
func decorateStoreShareRoutes(st *store.Store, row *webui.ShareRow) error {
	providerMemberships, err := st.ListNetworkMembershipsByRegistration(row.DeviceName)
	if err != nil {
		return err
	}
	links, err := st.ListNetworkLinks()
	if err != nil {
		return err
	}
	membershipsByDevice := map[string][]*models.NetworkMembership{}
	membershipsFor := func(deviceName string) []*models.NetworkMembership {
		if cached, ok := membershipsByDevice[deviceName]; ok {
			return cached
		}
		memberships, _ := st.ListNetworkMembershipsByRegistration(deviceName)
		membershipsByDevice[deviceName] = memberships
		return memberships
	}
	for index := range row.MountableServers {
		server := &row.MountableServers[index]
		if server.DeviceName == "" || row.DeviceName == "" {
			server.Route, server.RouteLabel = string(sharereach.RouteNone), "没有已知线路"
			continue
		}
		route := sharereach.BestRoute(providerMemberships, membershipsFor(server.DeviceName), links)
		server.Route = string(route)
		server.RouteLabel = routeLabel(route)
	}
	return nil
}

func routeLabel(route sharereach.RouteType) string {
	switch route {
	case sharereach.RouteSameLAN:
		return "同一个物理局域网"
	case sharereach.RouteLinkedLAN:
		return "互通的局域网"
	case sharereach.RouteVirtualLAN:
		return "同一个虚拟局域网"
	default:
		return "没有已知线路"
	}
}

// decorateSnapshotShareRoutes is the client-side counterpart: it classifies
// routes from the local snapshot's network data without any store access.
func decorateSnapshotShareRoutes(snapshot *store.Snapshot, row *webui.ShareRow) {
	networkTypes := map[string]models.NetworkType{}
	for _, network := range snapshot.Networks {
		networkTypes[network.ID] = models.NetworkType(network.Type)
	}
	links := make([]*models.NetworkLink, 0, len(snapshot.NetworkLinks))
	for _, link := range snapshot.NetworkLinks {
		links = append(links, &models.NetworkLink{
			FromNetworkID: link.FromNetworkID, ToNetworkID: link.ToNetworkID,
		})
	}
	deviceIDs := map[string]string{}
	for _, device := range snapshot.Devices {
		deviceIDs[device.Name] = device.ID
	}
	membershipsByDevice := map[string][]*models.NetworkMembership{}
	for _, membership := range snapshot.NetworkMemberships {
		networkType := networkTypes[membership.NetworkID]
		membershipsByDevice[membership.DeviceID] = append(membershipsByDevice[membership.DeviceID], &models.NetworkMembership{
			DeviceID: membership.DeviceID, NetworkID: membership.NetworkID,
			NetworkType: networkType, Address: membership.Address,
			RegistrationOrder: membership.RegistrationOrder,
		})
	}
	providerMemberships := membershipsByDevice[deviceIDs[row.DeviceName]]
	for index := range row.MountableServers {
		server := &row.MountableServers[index]
		if server.DeviceName == "" || row.DeviceName == "" {
			server.Route, server.RouteLabel = string(sharereach.RouteNone), "没有已知线路"
			continue
		}
		route := sharereach.BestRoute(providerMemberships, membershipsByDevice[deviceIDs[server.DeviceName]], links)
		server.Route = string(route)
		server.RouteLabel = routeLabel(route)
	}
}
