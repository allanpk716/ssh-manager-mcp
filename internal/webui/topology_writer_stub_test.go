package webui

// stubTopologyWriter 记录收到的写请求并返回固定成功提示，供处理器测试断
// 言接口行为；存储语义由 webuitopology 适配器测试覆盖。
type stubTopologyWriter struct {
	addCalls          [][3]string
	locationAdds      []stubLocationAdd
	locationEdits     []stubLocationEdit
	locationDeletes   []string
	networkAdds       []TopologyNetworkInput
	networkEdits      []stubNetworkEdit
	siteEdits         [][2]string
	siteBatchEdits    []stubSiteBatchEdit
	serverMoves       [][2]string
	nextMoveResult    TopologyServerMoveResult
	linkAdds          []stubNetworkLinkAdd
	sources           []TopologyWriteSource
	addMessage        string
	nextNotFoundError bool
	nextPlainError    error
	nextInvalid       *TopologyInvalidInputError
}

type stubNetworkLinkAdd struct {
	from string
	to   string
	both bool
}

type stubLocationAdd struct{ name, parent, note string }

type stubLocationEdit struct {
	ref    string
	name   *string
	parent *string
	note   *string
}

type stubNetworkEdit struct {
	name    string
	changes TopologyNetworkChanges
}

func (w *stubTopologyWriter) AddNetworkMembership(
	device, network, address string, source TopologyWriteSource,
) (string, error) {
	w.addCalls = append(w.addCalls, [3]string{device, network, address})
	w.sources = append(w.sources, source)
	if w.addMessage != "" {
		return w.addMessage, w.nextError()
	}
	return "已把设备加入网络", w.nextError()
}

func (w *stubTopologyWriter) AddLocation(name, parent, note string, source TopologyWriteSource) (string, error) {
	w.locationAdds = append(w.locationAdds, stubLocationAdd{name: name, parent: parent, note: note})
	w.sources = append(w.sources, source)
	return "已新建地点", w.nextError()
}

func (w *stubTopologyWriter) EditLocation(ref string, changes TopologyLocationChanges, source TopologyWriteSource) (string, error) {
	w.locationEdits = append(w.locationEdits, stubLocationEdit{ref: ref, name: changes.Name, parent: changes.Parent, note: changes.Note})
	w.sources = append(w.sources, source)
	return "已保存地点", w.nextError()
}

func (w *stubTopologyWriter) DeleteLocation(ref string, source TopologyWriteSource) (string, error) {
	w.locationDeletes = append(w.locationDeletes, ref)
	w.sources = append(w.sources, source)
	return "已删除地点", w.nextError()
}

func (w *stubTopologyWriter) AddManagedNetwork(input TopologyNetworkInput, source TopologyWriteSource) (string, error) {
	w.networkAdds = append(w.networkAdds, input)
	w.sources = append(w.sources, source)
	return "已保存网络", w.nextError()
}

func (w *stubTopologyWriter) EditManagedNetwork(name string, changes TopologyNetworkChanges, source TopologyWriteSource) (string, error) {
	w.networkEdits = append(w.networkEdits, stubNetworkEdit{name: name, changes: changes})
	w.sources = append(w.sources, source)
	return "已保存网络", w.nextError()
}

func (w *stubTopologyWriter) AddManagedNetworkLink(
	from, to string, both bool, source TopologyWriteSource,
) (string, error) {
	w.linkAdds = append(w.linkAdds, stubNetworkLinkAdd{from: from, to: to, both: both})
	w.sources = append(w.sources, source)
	return "已登记互通", w.nextError()
}

func (w *stubTopologyWriter) RemoveManagedNetworkLink(
	from, to string, source TopologyWriteSource,
) (string, error) {
	w.linkAdds = append(w.linkAdds, stubNetworkLinkAdd{from: from, to: to, both: false})
	w.sources = append(w.sources, source)
	return "已删除互通", w.nextError()
}

func (w *stubTopologyWriter) EditDeviceSite(device, site string, source TopologyWriteSource) (string, error) {
	w.siteEdits = append(w.siteEdits, [2]string{device, site})
	w.sources = append(w.sources, source)
	if site == "" {
		return "已清除机器地点", w.nextError()
	}
	return "已保存机器地点", w.nextError()
}

func (w *stubTopologyWriter) EditDeviceSites(devices []string, site string, source TopologyWriteSource) error {
	w.siteBatchEdits = append(w.siteBatchEdits, stubSiteBatchEdit{Devices: append([]string(nil), devices...), Site: site})
	w.sources = append(w.sources, source)
	return w.nextError()
}

func (w *stubTopologyWriter) MoveServerToDevice(serverID, device string, source TopologyWriteSource) (TopologyServerMoveResult, error) {
	w.serverMoves = append(w.serverMoves, [2]string{serverID, device})
	w.sources = append(w.sources, source)
	if w.nextMoveResult.ToDevice == "" {
		w.nextMoveResult = TopologyServerMoveResult{ServerName: serverID, ToDevice: device}
	} else if w.nextMoveResult.ServerName == "" {
		w.nextMoveResult.ServerName = serverID
	}
	return w.nextMoveResult, w.nextError()
}

func (w *stubTopologyWriter) nextError() error {
	if w.nextInvalid != nil {
		err := w.nextInvalid
		w.nextInvalid = nil
		return err
	}
	if w.nextNotFoundError {
		w.nextNotFoundError = false
		return &TopologyNameNotFoundError{Message: "设备不存在：没有这台设备"}
	}
	if w.nextPlainError != nil {
		err := w.nextPlainError
		w.nextPlainError = nil
		return err
	}
	return nil
}
