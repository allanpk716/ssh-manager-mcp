package netdetect

import (
	"strings"

	"ssh-manager-mcp/internal/models"
)

// ProjectRegistration 是纯函数：把登记建议在内存里应用到当前登记视图，
// 得到「假设建议已应用」后的视图。新建网络用建议标识符作为临时网络标
// 识符，add-address 与 add-link 建议可以直接引用这个标识符。不登录服务
// 器、不写存储。输入不会被修改。
func ProjectRegistration(current RegistrationView, suggestions []models.NetworkSuggestion) RegistrationView {
	projected := RegistrationView{
		Networks:                       append([]*models.Network(nil), current.Networks...),
		Sites:                          append([]*models.Site(nil), current.Sites...),
		Devices:                        projectDevices(current.Devices),
		Servers:                        append([]*models.Server(nil), current.Servers...),
		Links:                          append([]LinkPair(nil), current.Links...),
		SharedStorageProviderDeviceIDs: append([]string(nil), current.SharedStorageProviderDeviceIDs...),
		suggestedNetworkIDs:            make(map[string]bool, len(current.suggestedNetworkIDs)),
	}
	for networkID := range current.suggestedNetworkIDs {
		projected.suggestedNetworkIDs[networkID] = true
	}
	index := newViewIndex(projected)
	ordered := append([]models.NetworkSuggestion(nil), suggestions...)
	sortSuggestions(ordered)
	for _, suggestion := range ordered {
		switch suggestion.Kind {
		case models.SuggestionCreateLocalDevice:
			if index.devicesByID[suggestion.ID] != nil {
				continue
			}
			device := &models.Device{ID: suggestion.ID, Name: suggestion.DeviceName}
			projected.Devices = append(projected.Devices, device)
			index.devicesByID[device.ID] = device
			index.memberships[device.ID] = make(map[string]*models.NetworkMembership)
		case models.SuggestionLinkLocalDevice:
			// 只记录本机关联，不改登记视图本身。
		case models.SuggestionCreateNetwork:
			if suggestion.NewNetwork == nil || index.networkForID(suggestion.ID) != nil {
				continue
			}
			siteID, siteName := suggestion.NewNetwork.SiteID, suggestion.NewNetwork.SiteName
			if createSiteName := strings.TrimSpace(suggestion.NewNetwork.CreateSiteName); createSiteName != "" {
				siteName = createSiteName
				siteID = suggestion.ID + ":site"
				if site := index.sitesByID[siteID]; site == nil {
					site = &models.Site{ID: siteID, Name: siteName}
					projected.Sites = append(projected.Sites, site)
					index.sitesByID[siteID] = site
					index.sitesByName[siteName] = site
				}
			}
			network := &models.Network{
				ID: suggestion.ID, Name: suggestion.NewNetwork.Name, Type: suggestion.NewNetwork.Type,
				SiteID: siteID, SiteName: siteName,
				NetworkRange: suggestion.NewNetwork.NetworkRange,
				Note:         strings.TrimSpace(suggestion.NewNetwork.Note),
			}
			projected.Networks = append(projected.Networks, network)
			index.networksByID[network.ID] = network
			projected.suggestedNetworkIDs[network.ID] = true
		case models.SuggestionRemoveAddress:
			projected.removeMembership(index, suggestion.DeviceID, suggestion.OldNetworkID)
		case models.SuggestionUpdateAddress:
			if membership := index.membershipFor(suggestion.DeviceID, suggestion.NetworkID); membership != nil {
				membership.Address = suggestion.Address
			}
		case models.SuggestionMoveAddress:
			projected.removeMembership(index, suggestion.DeviceID, suggestion.OldNetworkID)
			projected.addMembership(index, suggestion.DeviceID, suggestion.NetworkID, suggestion.Address)
		case models.SuggestionAddAddress:
			projected.addMembership(index, suggestion.DeviceID, suggestion.NetworkID, suggestion.Address)
			if device := index.devicesByID[suggestion.DeviceID]; device != nil && device.SiteID == "" {
				siteID, siteName := suggestion.SiteID, suggestion.SiteName
				if siteID == "" && strings.TrimSpace(siteName) != "" {
					if site := index.sitesByName[strings.TrimSpace(siteName)]; site != nil {
						siteID, siteName = site.ID, site.Name
					}
				}
				if siteID != "" {
					device.SiteID, device.SiteName = siteID, siteName
				}
			}
		case models.SuggestionFillSite:
			if device := index.devicesByID[suggestion.DeviceID]; device != nil {
				device.SiteID = suggestion.SiteID
				device.SiteName = suggestion.SiteName
			}
		case models.SuggestionAddLink:
			projected.Links = append(projected.Links, LinkPair{
				FromNetworkID: suggestion.FromNetworkID, ToNetworkID: suggestion.ToNetworkID,
			})
		}
	}
	return projected
}

// projectDevices 复制设备与网络成员，避免投影修改调用方的登记视图。
func projectDevices(devices []*models.Device) []*models.Device {
	out := make([]*models.Device, 0, len(devices))
	for _, device := range devices {
		if device == nil {
			continue
		}
		deviceCopy := *device
		deviceCopy.Memberships = make([]*models.NetworkMembership, 0, len(device.Memberships))
		for _, membership := range device.Memberships {
			if membership == nil {
				continue
			}
			membershipCopy := *membership
			deviceCopy.Memberships = append(deviceCopy.Memberships, &membershipCopy)
		}
		out = append(out, &deviceCopy)
	}
	return out
}

// removeMembership 从投影里删除一条网络成员。
func (v *RegistrationView) removeMembership(index *viewIndex, deviceID, networkID string) {
	device := index.devicesByID[deviceID]
	if device == nil {
		return
	}
	kept := device.Memberships[:0]
	for _, membership := range device.Memberships {
		if membership.NetworkID != networkID {
			kept = append(kept, membership)
		}
	}
	device.Memberships = kept
	delete(index.memberships[deviceID], networkID)
}

// addMembership 在投影里新增或覆盖一条网络成员。
func (v *RegistrationView) addMembership(index *viewIndex, deviceID, networkID, address string) {
	device := index.devicesByID[deviceID]
	network := index.networkForID(networkID)
	if device == nil || network == nil {
		return
	}
	if existing := index.membershipFor(deviceID, networkID); existing != nil {
		existing.Address = address
		return
	}
	membership := &models.NetworkMembership{
		DeviceID: deviceID, DeviceName: device.Name,
		NetworkID: networkID, NetworkName: network.Name,
		NetworkType: network.Type, SiteID: network.SiteID, SiteName: network.SiteName,
		Address: address,
	}
	device.Memberships = append(device.Memberships, membership)
	index.memberships[deviceID][networkID] = membership
}
