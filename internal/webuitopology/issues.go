// 本文件把机器地图只读数据交给领域层的登记检查，换回 Web UI 的问题视
// 图。电脑实例的快照数据同样适用。
package webuitopology

import (
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/netdetect"
	"ssh-manager-mcp/internal/webui"
)

type issueSource struct{}

// IssuesFromData 返回按只读数据计算登记问题的来源。
func IssuesFromData() webui.TopologyIssueSource {
	return issueSource{}
}

// TopologyRegistrationIssues 把只读数据换算成登记视图并执行登记检查。
func (issueSource) TopologyRegistrationIssues(data *webui.TopologyData) ([]webui.TopologyRegistrationIssueView, error) {
	view := registrationViewFromData(data)
	issues := netdetect.CheckRegistration(view)
	out := make([]webui.TopologyRegistrationIssueView, 0, len(issues))
	for _, issue := range issues {
		out = append(out, webui.TopologyRegistrationIssueView{
			Code:         string(issue.Code),
			Title:        issue.Title,
			Action:       issue.Action,
			DeviceID:     issue.DeviceID,
			DeviceName:   issue.DeviceName,
			NetworkID:    issue.NetworkID,
			NetworkName:  issue.NetworkName,
			Address:      issue.Address,
			SuggestionID: issue.SuggestionID,
		})
	}
	return out, nil
}

// registrationViewFromData 把只读数据换算成登记检查的输入视图。
func registrationViewFromData(data *webui.TopologyData) netdetect.RegistrationView {
	networks := make([]*models.Network, 0, len(data.Networks))
	networkByID := make(map[string]*models.Network, len(data.Networks))
	for _, network := range data.Networks {
		model := &models.Network{
			ID: network.ID, Name: network.Name, Type: models.NetworkType(network.Type),
			SiteID: network.SiteID, SiteName: network.SiteName, NetworkRange: network.NetworkRange,
		}
		networks = append(networks, model)
		networkByID[network.ID] = model
	}
	sites := make([]*models.Site, 0, len(data.Sites))
	for _, site := range data.Sites {
		sites = append(sites, &models.Site{ID: site.ID, ParentID: site.ParentID, Name: site.Name})
	}
	membershipsByDevice := make(map[string][]*models.NetworkMembership)
	for _, membership := range data.Memberships {
		network := networkByID[membership.NetworkID]
		if network == nil {
			continue
		}
		membershipsByDevice[membership.DeviceID] = append(membershipsByDevice[membership.DeviceID],
			&models.NetworkMembership{
				DeviceID: membership.DeviceID, NetworkID: membership.NetworkID,
				NetworkType: network.Type, NetworkName: network.Name, SiteID: network.SiteID,
				Address: membership.Address, RegistrationOrder: membership.RegistrationOrder,
			})
	}
	devices := make([]*models.Device, 0, len(data.Devices))
	servers := make([]*models.Server, 0)
	for _, device := range data.Devices {
		devices = append(devices, &models.Device{
			ID: device.ID, Name: device.Name, Note: device.Note,
			SiteID: device.SiteID, ClientName: device.ClientName,
			Memberships: membershipsByDevice[device.ID],
		})
		for _, server := range device.Servers {
			servers = append(servers, &models.Server{
				ID: server.ID, Name: server.Name, Host: server.Host,
				Port: server.Port, DeviceID: device.ID,
			})
		}
	}
	links := make([]netdetect.LinkPair, 0, len(data.Links))
	for _, link := range data.Links {
		links = append(links, netdetect.LinkPair{FromNetworkID: link.FromNetworkID, ToNetworkID: link.ToNetworkID})
	}
	return netdetect.RegistrationView{
		Networks: networks, Sites: sites, Devices: devices, Servers: servers, Links: links,
	}
}
