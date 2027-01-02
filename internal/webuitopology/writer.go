package webuitopology

import (
	"errors"
	"fmt"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

// openerWriter 每次写请求重新打开 vault，写完关闭，不长期持有存储句柄。
type openerWriter struct {
	open func() (*store.Store, func(), error)
}

// AddNetworkMembership 把设备加入网络并登记地址，供地点与网络页的空页
// 引导表单使用。
func (w openerWriter) AddNetworkMembership(
	device, network, address string, source webui.TopologyWriteSource,
) (string, error) {
	return withStoreWriter(w.open, func(st *store.Store) (string, error) {
		write, err := st.AddNetworkMembershipWithSourceAndWarning(
			device, network, address, store.WebUISource(source.RemoteAddress))
		if err != nil {
			return "", err
		}
		membership := write.Membership
		message := fmt.Sprintf("已把设备 %s 加入网络 %s：%s",
			membership.DeviceName, membership.NetworkName, membership.Address)
		if write.Warning != "" {
			message += "\n" + write.Warning
		}
		return message, nil
	})
}

// WriterFromOpener 返回按请求打开权威 vault 的地点与网络写入口，供单机
// 适配层使用。
func WriterFromOpener(open func() (*store.Store, func(), error)) webui.TopologyWriter {
	return openerWriter{open: open}
}

// AddManagedNetworkLink 登记互通的局域网；both 为真时两个方向同批写入。
func (w openerWriter) AddManagedNetworkLink(
	from, to string, both bool, source webui.TopologyWriteSource,
) (string, error) {
	return withStoreWriter(w.open, func(st *store.Store) (string, error) {
		inputs := []store.NetworkLinkInput{{From: from, To: to}}
		if both {
			inputs = append(inputs, store.NetworkLinkInput{From: to, To: from})
		}
		_, err := st.AddNetworkLinks(inputs, store.WebUISource(source.RemoteAddress))
		if err != nil {
			return "", mapTopologyStoreError(err)
		}
		if both {
			return fmt.Sprintf("已登记互通：%s → %s，%s → %s。", from, to, to, from), nil
		}
		return fmt.Sprintf("已登记互通：%s → %s。", from, to), nil
	})
}

// RemoveManagedNetworkLink 删除一个方向的互通登记。
func (w openerWriter) RemoveManagedNetworkLink(
	from, to string, source webui.TopologyWriteSource,
) (string, error) {
	return withStoreWriter(w.open, func(st *store.Store) (string, error) {
		if err := st.RemoveNetworkLinks(
			[]store.NetworkLinkInput{{From: from, To: to}},
			store.WebUISource(source.RemoteAddress),
		); err != nil {
			return "", mapTopologyStoreError(err)
		}
		return fmt.Sprintf("已删除互通：%s → %s。", from, to), nil
	})
}

// mapTopologyStoreError 把存储层的地点与网络错误换成 Web UI 的分类错
// 误：不存在按 404 处理，其余输入与守卫错误按 400 处理。
func mapTopologyStoreError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrSiteNotFound), errors.Is(err, store.ErrNetworkNotFound),
		errors.Is(err, store.ErrNetworkLinkNotFound):
		return &webui.TopologyNameNotFoundError{Message: err.Error()}
	case errors.Is(err, store.ErrSiteNameExists), errors.Is(err, store.ErrNetworkNameTaken),
		errors.Is(err, store.ErrNetworkLinkExists):
		return &webui.TopologyInvalidInputError{Message: err.Error()}
	}
	var validation *store.TopologyValidationError
	if errors.As(err, &validation) {
		return &webui.TopologyInvalidInputError{Message: validation.Message}
	}
	return err
}

// sitePathText 重新读取地点树并返回指定地点的完整路径，供写操作提示使用。
func sitePathText(st *store.Store, siteID string) (string, error) {
	sites, err := st.ListSites()
	if err != nil {
		return "", err
	}
	return models.NewSiteTree(sites).PathString(siteID), nil
}

func (w openerWriter) AddLocation(
	name, parent, note string, source webui.TopologyWriteSource,
) (string, error) {
	return withStoreWriter(w.open, func(st *store.Store) (string, error) {
		site, err := st.AddSiteWithParentAndSource(name, note, parent, store.WebUISource(source.RemoteAddress))
		if err != nil {
			return "", mapTopologyStoreError(err)
		}
		path, pathErr := sitePathText(st, site.ID)
		if pathErr != nil {
			return "", pathErr
		}
		return "已新建地点 " + path, nil
	})
}

func (w openerWriter) EditLocation(
	ref string, changes webui.TopologyLocationChanges, source webui.TopologyWriteSource,
) (string, error) {
	return withStoreWriter(w.open, func(st *store.Store) (string, error) {
		site, err := st.EditSiteWithSource(ref, store.SiteChanges{
			Name: changes.Name, Note: changes.Note, Parent: changes.Parent,
		}, store.WebUISource(source.RemoteAddress))
		if err != nil {
			return "", mapTopologyStoreError(err)
		}
		path, pathErr := sitePathText(st, site.ID)
		if pathErr != nil {
			return "", pathErr
		}
		return "已保存地点 " + path, nil
	})
}

func (w openerWriter) DeleteLocation(ref string, source webui.TopologyWriteSource) (string, error) {
	return withStoreWriter(w.open, func(st *store.Store) (string, error) {
		if err := st.DeleteSiteWithSource(ref, store.WebUISource(source.RemoteAddress)); err != nil {
			return "", mapTopologyStoreError(err)
		}
		return "已删除地点 " + ref, nil
	})
}

func (w openerWriter) AddManagedNetwork(
	input webui.TopologyNetworkInput, source webui.TopologyWriteSource,
) (string, error) {
	return withStoreWriter(w.open, func(st *store.Store) (string, error) {
		networkType, err := models.ParseNetworkType(input.Type)
		if err != nil {
			return "", &webui.TopologyInvalidInputError{Message: err.Error()}
		}
		network, err := st.AddNetworkWithSource(models.Network{
			Name: input.Name, Type: networkType, SiteName: input.Site,
			NetworkRange: input.NetworkRange, BandwidthMbps: input.BandwidthMbps,
			Metered: input.Metered,
		}, store.WebUISource(source.RemoteAddress))
		if err != nil {
			return "", mapTopologyStoreError(err)
		}
		return fmt.Sprintf("已保存网络 %s（%s）", network.Name, networkTypeLabel(networkType)), nil
	})
}

func (w openerWriter) EditManagedNetwork(
	name string, changes webui.TopologyNetworkChanges, source webui.TopologyWriteSource,
) (string, error) {
	return withStoreWriter(w.open, func(st *store.Store) (string, error) {
		network, err := st.EditNetworkWithSource(name, store.NetworkChanges{
			Name: changes.Name, Site: changes.Site, NetworkRange: changes.NetworkRange,
			BandwidthMbps: changes.BandwidthMbps, Metered: changes.Metered,
		}, store.WebUISource(source.RemoteAddress))
		if err != nil {
			return "", mapTopologyStoreError(err)
		}
		return fmt.Sprintf("已保存网络 %s（%s）", network.Name, networkTypeLabel(network.Type)), nil
	})
}

func (w openerWriter) EditDeviceSite(
	device, siteRef string, source webui.TopologyWriteSource,
) (string, error) {
	return withStoreWriter(w.open, func(st *store.Store) (string, error) {
		site := siteRef
		edited, err := st.EditDeviceWithSource(device, store.DeviceChanges{Site: &site},
			store.WebUISource(source.RemoteAddress))
		if err != nil {
			return "", topologyWriteError(err)
		}
		if edited.SiteName == "" {
			return fmt.Sprintf("已清除设备 %s 的地点", edited.Name), nil
		}
		return fmt.Sprintf("已把设备 %s 的地点改为 %s", edited.Name, edited.SiteName), nil
	})
}

// EditDeviceSites 把多台机器的地点改为同一个目标；存储层在一次事务里
// 写全部设备并各写一条现有机器地点修改审计，任一台失败整批不变。
func (w openerWriter) EditDeviceSites(
	devices []string, siteRef string, source webui.TopologyWriteSource,
) error {
	_, err := withStoreWriter(w.open, func(st *store.Store) (string, error) {
		edited, err := st.EditDeviceSitesWithSource(
			devices, siteRef, store.WebUISource(source.RemoteAddress),
		)
		if err != nil {
			return "", topologyWriteError(err)
		}
		if siteRef == "" {
			return fmt.Sprintf("已清空 %d 台机器的地点", len(edited)), nil
		}
		return fmt.Sprintf("已把 %d 台机器的地点设为 %s", len(edited), siteRef), nil
	})
	return err
}

func (w openerWriter) MoveServerToDevice(
	serverIdentifier, device string, source webui.TopologyWriteSource,
) (webui.TopologyServerMoveResult, error) {
	var result webui.TopologyServerMoveResult
	_, err := withStoreWriter(w.open, func(st *store.Store) (string, error) {
		move, err := st.MoveServerToDevice(serverIdentifier, device)
		if err != nil {
			return "", topologyWriteError(err)
		}
		result = webui.TopologyServerMoveResult{
			ServerName:        move.Server.Name,
			FromDevice:        deviceNameOrEmpty(move.FromDevice),
			ToDevice:          move.ToDevice.Name,
			AnchorNotice:      anchorCopyNotice(move.AnchorCopy),
			AnchorCopyOutcome: anchorCopyOutcome(move.AnchorCopy),
		}
		return "", nil
	})
	return result, err
}

func deviceNameOrEmpty(device *models.Device) string {
	if device == nil {
		return ""
	}
	return device.Name
}

func anchorCopyNotice(anchor *store.ServerAnchorCopy) string {
	if anchor == nil {
		return ""
	}
	if anchor.AnchorConflict {
		return "同机同端口的其他账号主机密钥指纹不一致，未复制主机密钥锚。"
	}
	if anchor.Copied {
		return "已复制同机账号 " + anchor.FromServerName + " 的主机密钥锚。"
	}
	return ""
}

func anchorCopyOutcome(anchor *store.ServerAnchorCopy) string {
	if anchor == nil {
		return webui.TopologyAnchorCopyNone
	}
	if anchor.AnchorConflict {
		return webui.TopologyAnchorCopyConflict
	}
	if anchor.Copied {
		return webui.TopologyAnchorCopyCopied
	}
	return webui.TopologyAnchorCopyNone
}

func networkTypeLabel(networkType models.NetworkType) string {
	if networkType == models.NetworkVirtual {
		return "虚拟局域网"
	}
	return "物理局域网"
}

// WriterFromStore 返回绑定长期存储句柄的写入口。
func WriterFromStore(st *store.Store) webui.TopologyWriter {
	return openerWriter{open: func() (*store.Store, func(), error) {
		return st, func() {}, nil
	}}
}

// withStoreWriter 打开存储、执行写操作并统一把存储层的名称不存在错误换
// 成 Web UI 接口的分类错误；其余错误原样返回，让接口层按 400 显示。
func withStoreWriter(open func() (*store.Store, func(), error), run func(*store.Store) (string, error)) (string, error) {
	st, closeStore, err := open()
	if err != nil {
		return "", err
	}
	defer closeStore()
	message, err := run(st)
	if err != nil {
		return "", topologyWriteError(err)
	}
	return message, nil
}

func topologyWriteError(err error) error {
	var validation *store.TopologyValidationError
	switch {
	case errors.Is(err, store.ErrDeviceNotFound),
		errors.Is(err, store.ErrNetworkNotFound),
		errors.Is(err, store.ErrSiteNotFound),
		errors.Is(err, store.ErrNetworkMembershipNotFound),
		errors.Is(err, store.ErrNetworkLinkNotFound):
		return &webui.TopologyNameNotFoundError{Message: err.Error()}
	case errors.As(err, &validation):
		return &webui.TopologyInvalidInputError{Message: validation.Message}
	case errors.Is(err, store.ErrNetworkNameTaken), errors.Is(err, store.ErrSiteNameExists),
		errors.Is(err, store.ErrNetworkLinkExists):
		return &webui.TopologyInvalidInputError{Message: err.Error()}
	default:
		return err
	}
}
