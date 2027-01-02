package store

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"ssh-manager-mcp/internal/models"
)

// 应用网络登记建议时的稳定错误。
var (
	// ErrNetworkSuggestionRegistrationChanged 表示应用前登记与生成建议时
	// 不一致，需要重新整理。
	ErrNetworkSuggestionRegistrationChanged = errors.New("登记已经变化，请重新整理")
)

// NetworkSuggestionLoginSafetyError 表示应用这批建议会让某个服务器条目
// 失去唯一可用的登录地址，存储层因此整批拒绝。
type NetworkSuggestionLoginSafetyError struct {
	Message string
}

func (e *NetworkSuggestionLoginSafetyError) Error() string { return e.Message }

// LoginAddressAssignment 记录应用建议时把一个服务器条目原本为空的登录
// 地址记为识别时实际用过的地址。
type LoginAddressAssignment struct {
	DeviceID   string
	DeviceName string
	ServerID   string
	ServerName string
	Address    string
}

// Message 是给命令行与网页显示的一句说明。
func (a LoginAddressAssignment) Message() string {
	return fmt.Sprintf("「%s」的登录地址已记为 %s", a.DeviceName, a.Address)
}

// SuggestionApplyError 给一条应用失败的建议带上它的标识与标题，调用方
// 据此告诉使用者是哪一条没有登记。
type SuggestionApplyError struct {
	SuggestionID    string
	SuggestionTitle string
	Err             error
}

func (e *SuggestionApplyError) Error() string {
	return fmt.Sprintf("建议 %s（%s）应用失败：%v", e.SuggestionID, e.SuggestionTitle, e.Err)
}

func (e *SuggestionApplyError) Unwrap() error { return e.Err }

// NetworkSuggestionApplyFailure 是一次登记建议应用失败时给使用者看的
// 中文说明。Internal 为真表示不是已知的登记校验类错误，调用方应显示通
// 用文案并把原始错误写进日志。
type NetworkSuggestionApplyFailure struct {
	SuggestionID        string
	SuggestionTitle     string
	Reason              string
	Action              string
	NetworkName         string
	Address             string
	OccupiedByDevice    string
	RegistrationChanged bool
	Internal            bool
}

// ExplainNetworkSuggestionApplyError 把存储层应用登记建议的错误换成中文
// 可读的原因与下一步。地址被占用时额外给出冲突的网络、地址与占用设备，
// 供页面找到对应的「去掉」建议并告诉使用者勾上它。
func ExplainNetworkSuggestionApplyError(err error) NetworkSuggestionApplyFailure {
	failure := NetworkSuggestionApplyFailure{}
	if err == nil {
		return failure
	}
	var suggestionErr *SuggestionApplyError
	if errors.As(err, &suggestionErr) {
		failure.SuggestionID = suggestionErr.SuggestionID
		failure.SuggestionTitle = suggestionErr.SuggestionTitle
	}
	inner := err
	if suggestionErr != nil {
		inner = suggestionErr.Err
	}
	message := strings.TrimSpace(inner.Error())
	var loginSafety *NetworkSuggestionLoginSafetyError
	if errors.As(inner, &loginSafety) {
		failure.Reason = loginSafety.Message
		failure.Action = "请勾选会保留登录地址的建议，或先给这台服务器条目的登录地址填好地址，再重新运行自动整理。"
		return failure
	}
	if networkName, address, deviceName, ok := parseAddressOccupiedMessage(message); ok {
		failure.NetworkName = networkName
		failure.Address = address
		failure.OccupiedByDevice = deviceName
		failure.Reason = fmt.Sprintf("网络「%s」的地址 %s 已经登记给设备「%s」了。", networkName, address, deviceName)
		failure.Action = fmt.Sprintf(
			"先让设备「%s」让出这个地址，或取消这一条。", deviceName)
		return failure
	}
	switch {
	case errors.Is(inner, ErrNetworkSuggestionRegistrationChanged):
		failure.Reason = "生成建议后登记被改过，原来的地址或成员已经不一样了。"
		failure.Action = "请重新点自动整理，再按新的结果勾选。"
		failure.RegistrationChanged = true
	case errors.Is(inner, ErrReadOnly):
		failure.Reason = "当前存储是只读的，不能修改登记。"
		failure.Action = "请在可以修改的中心机或单机页面上登记。"
	case errors.Is(inner, ErrNetworkNameTaken), errors.Is(inner, ErrSiteNameExists):
		failure.Reason = message
		failure.Action = "换一个名字，或取消这一条。"
	case errors.Is(inner, ErrNetworkNotFound), errors.Is(inner, ErrSiteNotFound), errors.Is(inner, ErrDeviceNotFound):
		failure.Reason = message
		failure.Action = "如果它依赖新建局域网建议，请同时勾选那条建议；或重新运行自动整理。"
	case errors.Is(inner, ErrNetworkLinkExists):
		failure.Reason = message
		failure.Action = "这条互通已经登记了，不用再登记。"
	case errors.Is(inner, ErrNetworkLinkNotFound):
		failure.Reason = message
		failure.Action = "请重新运行自动整理。"
	}
	var validation *TopologyValidationError
	if failure.Reason == "" && errors.As(inner, &validation) {
		failure.Reason = validation.Message
		switch {
		case strings.Contains(validation.Message, "名字"):
			failure.Action = "换一个名字，或取消这一条。"
		case strings.Contains(validation.Message, "不存在"):
			failure.Action = "如果它依赖新建局域网建议，请同时勾选那条建议；或重新运行自动整理。"
		case strings.Contains(validation.Message, "网段"):
			failure.Action = "按提示改正网段，或取消这一条。"
		default:
			failure.Action = "按提示改正这一条，或取消这一条。"
		}
	}
	if failure.Reason == "" {
		failure.Internal = true
		failure.Reason = "登记建议失败，请稍后重试。"
		failure.Action = "请稍后重试；如果一直失败，请查看服务器日志。"
	}
	return failure
}

// parseAddressOccupiedMessage 从「网络 X 的地址 A 已被设备 Y 占用」里取
// 出网络名、地址与占用设备名。
func parseAddressOccupiedMessage(message string) (networkName, address, deviceName string, ok bool) {
	const prefix = "网络 "
	const middle = " 的地址 "
	const suffix = " 已被设备 "
	if !strings.HasPrefix(message, prefix) || !strings.HasSuffix(message, " 占用") {
		return "", "", "", false
	}
	body := strings.TrimSuffix(strings.TrimPrefix(message, prefix), " 占用")
	index := strings.Index(body, middle)
	if index <= 0 {
		return "", "", "", false
	}
	networkName = body[:index]
	rest := body[index+len(middle):]
	split := strings.LastIndex(rest, suffix)
	if split <= 0 {
		return "", "", "", false
	}
	address = rest[:split]
	deviceName = rest[split+len(suffix):]
	if networkName == "" || address == "" || deviceName == "" {
		return "", "", "", false
	}
	return networkName, address, deviceName, true
}

// NetworkSuggestionApplyRequest 是一次应用勾选建议的输入。Suggestions 是
// 使用者勾选的建议，按「新建网络 → 删除地址 → 改地址 → 加地址 → 补地
// 点 → 互通」的次序在一个事务里应用。
type NetworkSuggestionApplyRequest struct {
	Suggestions []models.NetworkSuggestion
	Source      WriteSource
}

// NetworkSuggestionApplyResult 是一次应用的结果。Skipped 是已经与当前登
// 记一致、无需再写的建议标识符；CreatedNetworks 是这次新建的网络。
type NetworkSuggestionApplyResult struct {
	Applied         int
	Skipped         []string
	CreatedNetworks []*models.Network
	// LocalDeviceID 是这次应用新建或关联上的本机设备标识符；调用方提交
	// 成功后用它写入本机设备设定。
	LocalDeviceID string
	// LoginAddressAssignments 是这次应用把原本为空的服务器条目登录地址
	// 记为识别时实际用过的地址的记录，供命令行与网页展示。
	LoginAddressAssignments []LoginAddressAssignment
}

// ApplyNetworkSuggestions 在一个事务里应用使用者勾选的网络登记建议。
// 任何一条失败都整体回滚；每条实际写入紧跟一条现有拓扑审计。应用前重
// 新校验登记没有变化：要修改或删除的地址仍是建议生成时的值，变了就返
// 回 ErrNetworkSuggestionRegistrationChanged。
func (s *Store) ApplyNetworkSuggestions(request NetworkSuggestionApplyRequest) (*NetworkSuggestionApplyResult, error) {
	if s.readOnly {
		return nil, ErrReadOnly
	}
	if len(request.Suggestions) == 0 {
		return nil, fmt.Errorf("没有勾选任何建议，无法应用")
	}
	if err := validateNetworkSuggestions(request.Suggestions); err != nil {
		return nil, err
	}
	ordered := append([]models.NetworkSuggestion(nil), request.Suggestions...)
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result := &NetworkSuggestionApplyResult{}
	// 先新建或关联本机设备，再把后续建议里引用临时设备标识符的地方换
	// 成真实设备标识符。
	createdLocalDevices := make(map[string]*models.Device)
	for _, suggestion := range ordered {
		if suggestion.Kind != models.SuggestionCreateLocalDevice {
			continue
		}
		device, skipped, err := s.applyCreateLocalDeviceTx(tx, suggestion, request.Source)
		if err != nil {
			return nil, suggestionError(suggestion, err)
		}
		createdLocalDevices[suggestion.ID] = device
		result.LocalDeviceID = device.ID
		if skipped {
			result.Skipped = append(result.Skipped, suggestion.ID)
			continue
		}
		result.Applied++
	}
	for _, suggestion := range ordered {
		if suggestion.Kind != models.SuggestionLinkLocalDevice {
			continue
		}
		device, err := deviceByIDTx(tx, suggestion.DeviceID)
		if err != nil {
			return nil, suggestionError(suggestion, err)
		}
		if device == nil {
			return nil, suggestionError(suggestion, fmt.Errorf("%w：%s", ErrDeviceNotFound, suggestion.DeviceID))
		}
		result.LocalDeviceID = device.ID
		result.Applied++
	}
	for index := range ordered {
		if device := createdLocalDevices[ordered[index].DeviceID]; device != nil {
			ordered[index].DeviceID = device.ID
		}
	}
	safety, err := s.snapshotSuggestionSafetyTx(tx, ordered)
	if err != nil {
		return nil, err
	}
	created := make(map[string]*models.Network)
	for _, suggestion := range ordered {
		if suggestion.Kind != models.SuggestionCreateNetwork {
			continue
		}
		network, skipped, err := s.applyCreateNetworkTx(tx, suggestion, created, request.Source)
		if err != nil {
			return nil, suggestionError(suggestion, err)
		}
		if skipped {
			// 同名同字段的网络已经存在时也放进映射：成员建议用建议标
			// 识符引用新建网络时可以直接解析到这个已有网络。
			created[suggestion.ID] = network
			result.Skipped = append(result.Skipped, suggestion.ID)
			continue
		}
		created[suggestion.ID] = network
		result.CreatedNetworks = append(result.CreatedNetworks, network)
		result.Applied++
	}
	for _, suggestion := range ordered {
		if suggestion.Kind != models.SuggestionRemoveAddress {
			continue
		}
		applied, err := s.applyRemoveAddressTx(tx, suggestion, request.Source)
		if err != nil {
			return nil, suggestionError(suggestion, err)
		}
		if applied {
			result.Applied++
		} else {
			result.Skipped = append(result.Skipped, suggestion.ID)
		}
	}
	for _, suggestion := range ordered {
		if suggestion.Kind != models.SuggestionUpdateAddress && suggestion.Kind != models.SuggestionMoveAddress {
			continue
		}
		applied, err := s.applyAddressChangeTx(tx, suggestion, created, request.Source)
		if err != nil {
			return nil, suggestionError(suggestion, err)
		}
		if applied {
			result.Applied++
		} else {
			result.Skipped = append(result.Skipped, suggestion.ID)
		}
	}
	for _, suggestion := range ordered {
		if suggestion.Kind != models.SuggestionAddAddress {
			continue
		}
		applied, err := s.applyAddAddressTx(tx, suggestion, created, request.Source)
		if err != nil {
			return nil, suggestionError(suggestion, err)
		}
		if applied {
			result.Applied++
		} else {
			result.Skipped = append(result.Skipped, suggestion.ID)
		}
	}
	for _, suggestion := range ordered {
		if suggestion.Kind != models.SuggestionFillSite {
			continue
		}
		applied, err := s.applyFillSiteTx(tx, suggestion, request.Source)
		if err != nil {
			return nil, suggestionError(suggestion, err)
		}
		if applied {
			result.Applied++
		} else {
			result.Skipped = append(result.Skipped, suggestion.ID)
		}
	}
	for _, suggestion := range ordered {
		if suggestion.Kind != models.SuggestionAddLink {
			continue
		}
		applied, err := s.applyAddLinkTx(tx, suggestion, created, request.Source)
		if err != nil {
			return nil, suggestionError(suggestion, err)
		}
		if applied {
			result.Applied++
		} else {
			result.Skipped = append(result.Skipped, suggestion.ID)
		}
	}
	if err := s.enforceSuggestionLoginSafetyTx(tx, safety, request.Source, result); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

// suggestionDeviceSnapshot 是应用建议前一台受影响设备的服务器条目与成
// 员数量，供提交前检查登录地址是否丢失。
type suggestionDeviceSnapshot struct {
	deviceID              string
	deviceName            string
	serverHosts           map[string]string
	beforeMembershipCount int
}

// suggestionSafetySnapshot 是应用建议前保存的登录地址保护信息。
type suggestionSafetySnapshot struct {
	devices map[string]*suggestionDeviceSnapshot
	keeps   map[string]string
}

// snapshotSuggestionSafetyTx 在改动成员之前读取受影响设备与建议携带的
// 登录地址。只读不写。
func (s *Store) snapshotSuggestionSafetyTx(
	tx *sql.Tx, suggestions []models.NetworkSuggestion,
) (*suggestionSafetySnapshot, error) {
	snapshot := &suggestionSafetySnapshot{
		devices: make(map[string]*suggestionDeviceSnapshot),
		keeps:   make(map[string]string),
	}
	deviceIDs := make(map[string]bool)
	for _, suggestion := range suggestions {
		if suggestion.DeviceID == "" {
			continue
		}
		switch suggestion.Kind {
		case models.SuggestionRemoveAddress, models.SuggestionUpdateAddress, models.SuggestionMoveAddress:
			deviceIDs[suggestion.DeviceID] = true
		}
		if address := strings.TrimSpace(suggestion.LoginAddressToKeep); address != "" {
			deviceIDs[suggestion.DeviceID] = true
			if _, exists := snapshot.keeps[suggestion.DeviceID]; !exists {
				snapshot.keeps[suggestion.DeviceID] = address
			}
		}
	}
	for deviceID := range deviceIDs {
		device, err := deviceByIDTx(tx, deviceID)
		if err != nil {
			if errors.Is(err, ErrDeviceNotFound) {
				continue
			}
			return nil, err
		}
		servers, err := serversForDeviceTx(tx, deviceID)
		if err != nil {
			return nil, err
		}
		memberships, err := networkMembershipsForDeviceTx(tx, deviceID)
		if err != nil {
			return nil, err
		}
		serverHosts := make(map[string]string, len(servers))
		for _, server := range servers {
			serverHosts[server.ID] = strings.TrimSpace(server.Host)
		}
		snapshot.devices[deviceID] = &suggestionDeviceSnapshot{
			deviceID: deviceID, deviceName: device.Name,
			serverHosts: serverHosts, beforeMembershipCount: len(memberships),
		}
	}
	return snapshot, nil
}

// enforceSuggestionLoginSafetyTx 在提交前兜底检查登录地址：建议带着识别
// 时用过的登录地址时，先在同一事务里把它写进登录地址为空的服务器条目；
// 如果应用后仍有条目登录地址为空且设备没有任何成员地址，或登录地址为空
// 的条目失去了识别时用过的登录地址，就返回可读错误让整批回滚。
func (s *Store) enforceSuggestionLoginSafetyTx(
	tx *sql.Tx, snapshot *suggestionSafetySnapshot, source WriteSource,
	result *NetworkSuggestionApplyResult,
) error {
	if snapshot == nil {
		return nil
	}
	deviceIDs := make([]string, 0, len(snapshot.devices))
	for deviceID := range snapshot.devices {
		deviceIDs = append(deviceIDs, deviceID)
	}
	sort.Strings(deviceIDs)
	for _, deviceID := range deviceIDs {
		device := snapshot.devices[deviceID]
		memberships, err := networkMembershipsForDeviceTx(tx, deviceID)
		if err != nil {
			return err
		}
		servers, err := serversForDeviceTx(tx, deviceID)
		if err != nil {
			return err
		}
		loginToKeep := snapshot.keeps[deviceID]
		loginPresentInMemberships := loginToKeep != "" &&
			membershipsContainAddress(memberships, loginToKeep)
		if loginToKeep != "" && !loginPresentInMemberships {
			recorded := false
			for _, server := range servers {
				if strings.TrimSpace(server.Host) != "" {
					continue
				}
				wrote, err := s.writeServerHostTx(tx, server, loginToKeep, source)
				if err != nil {
					return err
				}
				if wrote && !recorded {
					result.LoginAddressAssignments = append(result.LoginAddressAssignments,
						LoginAddressAssignment{
							DeviceID: deviceID, DeviceName: device.deviceName,
							ServerID: server.ID, ServerName: server.Name,
							Address: loginToKeep,
						})
					recorded = true
				}
			}
		}
		hasMemberships := len(memberships) > 0
		for _, server := range servers {
			host := strings.TrimSpace(server.Host)
			if host == "" && !hasMemberships && device.beforeMembershipCount > 0 {
				return &NetworkSuggestionLoginSafetyError{Message: fmt.Sprintf(
					"设备「%s」的服务器条目「%s」没有任何可用地址了：登录地址为空，设备也没有网络地址。应用后会导致登录不上，已整批取消。",
					device.deviceName, server.Name)}
			}
			if loginToKeep == "" || loginPresentInMemberships {
				continue
			}
			originalHost, existed := device.serverHosts[server.ID]
			if !existed || originalHost != "" {
				continue
			}
			kept := sameDialHost(host, loginToKeep) ||
				membershipsContainAddress(memberships, loginToKeep)
			if !kept {
				return &NetworkSuggestionLoginSafetyError{Message: fmt.Sprintf(
					"设备「%s」的服务器条目「%s」的登录地址为空，应用会去掉这次登录用的地址 %s，导致登录不上，已整批取消。",
					device.deviceName, server.Name, loginToKeep)}
			}
		}
	}
	return nil
}

// membershipsContainAddress 判断成员清单里是否有这个地址。
func membershipsContainAddress(memberships []*models.NetworkMembership, address string) bool {
	for _, membership := range memberships {
		if membership != nil && sameDialHost(membership.Address, address) {
			return true
		}
	}
	return false
}

// sameDialHost 按拨号入口的规范写法比较两个主机地址。
func sameDialHost(left, right string) bool {
	left = strings.TrimSpace(left)
	right = strings.TrimSpace(right)
	if left == "" || right == "" {
		return false
	}
	return NormalizeSSHHost(left) == NormalizeSSHHost(right)
}

// applyCreateLocalDeviceTx 在事务里新建代表运行 sshmgr 这台电脑的设备。
// 同名设备已经存在时复用它并视为已写入，避免并发或重复点击造成失败。
func (s *Store) applyCreateLocalDeviceTx(
	tx *sql.Tx, suggestion models.NetworkSuggestion, source WriteSource,
) (*models.Device, bool, error) {
	name := strings.TrimSpace(suggestion.DeviceName)
	if err := validateTopologyName("设备", name); err != nil {
		return nil, false, err
	}
	existing, err := deviceByNameTx(tx, name)
	if err == nil {
		return existing, true, nil
	}
	if !errors.Is(err, ErrDeviceNotFound) {
		return nil, false, err
	}
	device, err := s.addDeviceTx(tx, name, "自动整理识别到这台电脑", "", "", source)
	if err != nil {
		return nil, false, err
	}
	return device, false, nil
}

// validateNetworkSuggestions 检查勾选建议的基本形状：标识符不重复、种
// 类可识别、必填字段存在。
func validateNetworkSuggestions(suggestions []models.NetworkSuggestion) error {
	seen := make(map[string]bool, len(suggestions))
	for _, suggestion := range suggestions {
		if strings.TrimSpace(suggestion.ID) == "" {
			return fmt.Errorf("建议标识符不能为空")
		}
		if seen[suggestion.ID] {
			return fmt.Errorf("建议 %s 重复出现", suggestion.ID)
		}
		seen[suggestion.ID] = true
		switch suggestion.Kind {
		case models.SuggestionCreateLocalDevice:
			if strings.TrimSpace(suggestion.DeviceName) == "" {
				return fmt.Errorf("建议 %s 缺少本机设备名字", suggestion.ID)
			}
		case models.SuggestionLinkLocalDevice:
			if strings.TrimSpace(suggestion.DeviceID) == "" {
				return fmt.Errorf("建议 %s 缺少要关联的设备标识符", suggestion.ID)
			}
		case models.SuggestionCreateNetwork:
			if suggestion.NewNetwork == nil {
				return fmt.Errorf("建议 %s 缺少新建网络内容", suggestion.ID)
			}
		case models.SuggestionRemoveAddress, models.SuggestionUpdateAddress, models.SuggestionMoveAddress, models.SuggestionAddAddress:
			if strings.TrimSpace(suggestion.DeviceID) == "" {
				return fmt.Errorf("建议 %s 缺少设备标识符", suggestion.ID)
			}
		case models.SuggestionFillSite:
			if strings.TrimSpace(suggestion.DeviceID) == "" || strings.TrimSpace(suggestion.SiteID) == "" {
				return fmt.Errorf("建议 %s 缺少设备或地点", suggestion.ID)
			}
		case models.SuggestionAddLink:
			if suggestion.FromNetworkID == "" || suggestion.ToNetworkID == "" {
				return fmt.Errorf("建议 %s 缺少互通的两个网络", suggestion.ID)
			}
		default:
			return fmt.Errorf("建议 %s 的种类 %q 无法识别", suggestion.ID, string(suggestion.Kind))
		}
	}
	return nil
}

// suggestionError 把错误指向具体建议，方便使用者知道哪一条失败。
func suggestionError(suggestion models.NetworkSuggestion, err error) error {
	return &SuggestionApplyError{
		SuggestionID: suggestion.ID, SuggestionTitle: suggestion.Title, Err: err,
	}
}

// applyCreateNetworkTx 在事务里新建网络。同名且类型、覆盖地点、网段都
// 相同的已有网络视为已写入，跳过并复用。
func (s *Store) applyCreateNetworkTx(
	tx *sql.Tx, suggestion models.NetworkSuggestion, created map[string]*models.Network, source WriteSource,
) (*models.Network, bool, error) {
	input := *suggestion.NewNetwork
	input.Name = strings.TrimSpace(input.Name)
	if _, err := models.ParseNetworkType(string(input.Type)); err != nil {
		return nil, false, err
	}
	if err := validateTopologyName("网络", input.Name); err != nil {
		return nil, false, err
	}
	input.NetworkRange = strings.TrimSpace(input.NetworkRange)
	if err := validateNetworkRange(input.NetworkRange); err != nil {
		return nil, false, err
	}
	var site *models.Site
	var err error
	if createSiteName := strings.TrimSpace(input.CreateSiteName); createSiteName != "" {
		if input.Type != models.NetworkPhysical {
			return nil, false, &TopologyValidationError{Message: "虚拟局域网不覆盖地点，不能携带要新建的地点"}
		}
		site, err = s.ensureSuggestedSiteTx(tx, createSiteName, source)
	} else {
		site, err = networkSuggestionSiteTx(tx, input.Type, input.SiteID)
	}
	if err != nil {
		return nil, false, err
	}
	if existing, err := networkByNameTx(tx, input.Name); err == nil {
		if existingNetworkMatches(existing, input, site) {
			return existing, true, nil
		}
		return nil, false, fmt.Errorf("%w：%s", ErrNetworkNameTaken, input.Name)
	} else if !errors.Is(err, ErrNetworkNotFound) {
		return nil, false, err
	}
	if err := ensureNetworkNameAvailableTx(tx, input.Name, ""); err != nil {
		return nil, false, err
	}
	siteID, siteName := "", ""
	if site != nil {
		siteID, siteName = site.ID, site.Name
	}
	ts := now()
	network := &models.Network{
		ID: newID(), Name: input.Name, Type: input.Type,
		SiteID: siteID, SiteName: siteName, Note: strings.TrimSpace(suggestion.NewNetwork.Note),
		NetworkRange: input.NetworkRange,
		CreatedAt:    time.Unix(ts, 0), UpdatedAt: time.Unix(ts, 0),
	}
	if _, err := tx.Exec(`
		INSERT INTO networks(id,name,name_lower,type,site_id,note,cidr,bandwidth_mbps,metered,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		network.ID, network.Name, strings.ToLower(network.Name), string(network.Type), nullableString(network.SiteID),
		network.Note, network.NetworkRange, network.BandwidthMbps, boolInt(network.Metered),
		network.CreatedAt.Unix(), network.UpdatedAt.Unix(),
	); err != nil {
		return nil, false, err
	}
	auditSummary, err := networkAuditSummaryTx(tx, network)
	if err != nil {
		return nil, false, err
	}
	if err := writeTopologyAuditSourceTx(tx, s.nowTime(), "network.add", auditSummary, source); err != nil {
		return nil, false, err
	}
	return network, false, nil
}

// networkSuggestionSiteTx 按网络类型校验并解析建议里的覆盖地点。物理局
// 域网必须给出已存在的地点标识符；虚拟局域网不能带地点。
func networkSuggestionSiteTx(tx *sql.Tx, networkType models.NetworkType, siteID string) (*models.Site, error) {
	switch networkType {
	case models.NetworkPhysical:
		if strings.TrimSpace(siteID) == "" {
			return nil, &TopologyValidationError{Message: "物理局域网必须登记覆盖的地点"}
		}
		sites, err := loadSitesTx(tx)
		if err != nil {
			return nil, err
		}
		for _, site := range sites {
			if site.ID == siteID {
				return site, nil
			}
		}
		return nil, fmt.Errorf("%w：%s", ErrSiteNotFound, siteID)
	case models.NetworkVirtual:
		if strings.TrimSpace(siteID) != "" {
			return nil, &TopologyValidationError{Message: "虚拟局域网不覆盖地点"}
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("未知网络类型 %q", string(networkType))
	}
}

// existingNetworkMatches 判断已有网络与建议内容是否一致。
func existingNetworkMatches(existing *models.Network, input models.NetworkSuggestionNetwork, site *models.Site) bool {
	siteID := ""
	if site != nil {
		siteID = site.ID
	}
	return existing.Type == input.Type && existing.SiteID == siteID &&
		existing.NetworkRange == strings.TrimSpace(input.NetworkRange)
}

// applyRemoveAddressTx 删除一条登记成员。成员已经不存在时视为已写入；
// 成员地址与建议生成时不一致时报登记已经变化。
func (s *Store) applyRemoveAddressTx(
	tx *sql.Tx, suggestion models.NetworkSuggestion, source WriteSource,
) (bool, error) {
	_, _, membership, err := currentSuggestionMembershipTx(tx, suggestion.DeviceID, suggestion.OldNetworkID, suggestion.OldNetworkName)
	if err != nil {
		return false, err
	}
	if membership == nil {
		return false, nil
	}
	if strings.TrimSpace(membership.Address) != strings.TrimSpace(suggestion.OldAddress) {
		return false, ErrNetworkSuggestionRegistrationChanged
	}
	if _, err := tx.Exec(
		`DELETE FROM network_memberships WHERE device_id=? AND network_id=?`,
		membership.DeviceID, membership.NetworkID,
	); err != nil {
		return false, err
	}
	if err := writeTopologyAuditSourceTx(tx, s.nowTime(), "device.member-rm", membershipAuditSummary(membership), source); err != nil {
		return false, err
	}
	return true, nil
}

// applyAddressChangeTx 处理 update-address 与 move-address。先校验旧登记
// 仍是建议生成时的值，再在同一个事务里删除旧成员、写入新成员。
func (s *Store) applyAddressChangeTx(
	tx *sql.Tx, suggestion models.NetworkSuggestion, created map[string]*models.Network, source WriteSource,
) (bool, error) {
	device, oldNetwork, membership, err := currentSuggestionMembershipTx(
		tx, suggestion.DeviceID, suggestion.OldNetworkID, suggestion.OldNetworkName)
	if err != nil {
		return false, err
	}
	target, err := resolveSuggestedNetworkTx(tx, created, suggestion.NetworkID, suggestion.NetworkName)
	if err != nil {
		return false, err
	}
	if membership == nil {
		// 旧成员已经不在：目标网络里已有同样地址时视为已写入，否则登记
		// 在建议生成后发生了变化。
		if target == nil {
			return false, ErrNetworkSuggestionRegistrationChanged
		}
		targetMembership, err := networkMembershipTx(tx, device.Name, target.Name)
		if err != nil && !errors.Is(err, ErrNetworkMembershipNotFound) {
			return false, err
		}
		if targetMembership != nil && strings.TrimSpace(targetMembership.Address) == strings.TrimSpace(suggestion.Address) {
			return false, nil
		}
		return false, ErrNetworkSuggestionRegistrationChanged
	}
	if strings.TrimSpace(membership.Address) != strings.TrimSpace(suggestion.OldAddress) {
		return false, ErrNetworkSuggestionRegistrationChanged
	}
	if oldNetwork == nil {
		return false, ErrNetworkSuggestionRegistrationChanged
	}
	if suggestion.Kind == models.SuggestionUpdateAddress {
		if target.ID != oldNetwork.ID {
			return false, fmt.Errorf("改地址建议的目标网络 %s 与原网络 %s 不一致", target.Name, oldNetwork.Name)
		}
		if strings.TrimSpace(suggestion.Address) == strings.TrimSpace(membership.Address) {
			return false, nil
		}
		updated := *membership
		updated.Address = strings.TrimSpace(suggestion.Address)
		if err := ensureMembershipAddressAvailableTx(tx, &updated); err != nil {
			return false, err
		}
		updated.UpdatedAt = time.Unix(now(), 0)
		if _, err := tx.Exec(
			`UPDATE network_memberships SET address=?,address_lower=?,updated_at=? WHERE device_id=? AND network_id=?`,
			updated.Address, strings.ToLower(updated.Address), updated.UpdatedAt.Unix(),
			updated.DeviceID, updated.NetworkID,
		); err != nil {
			return false, err
		}
		if err := writeTopologyAuditSourceTx(tx, s.nowTime(), "device.member-edit", membershipAuditSummary(&updated), source); err != nil {
			return false, err
		}
		return true, nil
	}
	// move-address：先看目标网络里是否已有成员，避免同一设备在同一网络
	// 里出现两条成员。
	targetMembership, err := networkMembershipTx(tx, device.Name, target.Name)
	if err != nil && !errors.Is(err, ErrNetworkMembershipNotFound) {
		return false, err
	}
	if targetMembership != nil && target.ID != oldNetwork.ID {
		if strings.TrimSpace(targetMembership.Address) != strings.TrimSpace(suggestion.Address) {
			return false, ErrNetworkSuggestionRegistrationChanged
		}
	}
	if _, err := tx.Exec(
		`DELETE FROM network_memberships WHERE device_id=? AND network_id=?`,
		membership.DeviceID, membership.NetworkID,
	); err != nil {
		return false, err
	}
	if err := writeTopologyAuditSourceTx(tx, s.nowTime(), "device.member-rm", membershipAuditSummary(membership), source); err != nil {
		return false, err
	}
	if targetMembership != nil && target.ID != oldNetwork.ID {
		// 目标成员已存在且地址一致：只删旧成员即可，不再新增。
		return true, nil
	}
	if target.ID == oldNetwork.ID {
		return false, fmt.Errorf("移动建议的两个网络不能是同一个网络 %s", oldNetwork.Name)
	}
	if _, err := s.addNetworkMembershipTx(tx, device.Name, target.Name, suggestion.Address, source); err != nil {
		return false, err
	}
	return true, nil
}

// applyAddAddressTx 新增一条网络成员。设备已经以同样地址登记在这个网络
// 里时视为已写入；以不同地址登记时报登记已经变化。建议携带地点时
// （新建局域网建议把地点并入加地址建议），没有地点的设备同时补上地
// 点；设备已经登记了另一个地点时报登记已经变化。
func (s *Store) applyAddAddressTx(
	tx *sql.Tx, suggestion models.NetworkSuggestion, created map[string]*models.Network, source WriteSource,
) (bool, error) {
	device, err := deviceByIDTx(tx, suggestion.DeviceID)
	if err != nil {
		return false, err
	}
	if device == nil {
		return false, fmt.Errorf("%w：%s", ErrDeviceNotFound, suggestion.DeviceID)
	}
	network, err := resolveSuggestedNetworkTx(tx, created, suggestion.NetworkID, suggestion.NetworkName)
	if err != nil {
		if errors.Is(err, ErrNetworkNotFound) {
			return false, fmt.Errorf(
				"网络 %s（%s）不存在。如果这个成员建议要挂到一条新建网络建议上，请同时勾选那条新建网络建议；如果网络已被删除，请重新运行自动整理",
				suggestion.NetworkName, suggestion.NetworkID)
		}
		return false, err
	}
	membership, err := networkMembershipTx(tx, device.Name, network.Name)
	if err != nil && !errors.Is(err, ErrNetworkMembershipNotFound) {
		return false, err
	}
	applied := false
	if membership != nil {
		if strings.TrimSpace(membership.Address) == strings.TrimSpace(suggestion.Address) {
			// 地址已经一致；地点仍可以补。
			applied = false
		} else {
			return false, ErrNetworkSuggestionRegistrationChanged
		}
	} else if _, err := s.addNetworkMembershipTx(tx, device.Name, network.Name, suggestion.Address, source); err != nil {
		return false, err
	} else {
		applied = true
	}
	if suggestion.SiteID != "" || strings.TrimSpace(suggestion.SiteName) != "" {
		siteSuggestion := suggestion
		if created[suggestion.NetworkID] != nil && siteSuggestion.SiteID == "" &&
			network != nil && network.SiteID != "" {
			// 这条成员建议跟随本次新建的网络；新建地点在结果页改名后，
			// 建议里仍是原来的默认地点名，这里以网络实际覆盖的地点为准。
			siteSuggestion.SiteID = network.SiteID
			siteSuggestion.SiteName = network.SiteName
		}
		filled, err := s.fillDeviceSiteTx(tx, device, siteSuggestion, source)
		if err != nil {
			return false, err
		}
		if filled {
			applied = true
		}
	}
	return applied, nil
}

// applyAddLinkTx 在事务里登记一条互通建议。建议引用的网络是这次新建的
// 网络时先换算成真实网络标识符；这条方向的互通已经登记时视为已写入。
func (s *Store) applyAddLinkTx(
	tx *sql.Tx, suggestion models.NetworkSuggestion, created map[string]*models.Network, source WriteSource,
) (bool, error) {
	from, err := resolveSuggestedNetworkTx(tx, created, suggestion.FromNetworkID, suggestion.FromNetworkName)
	if err != nil {
		if errors.Is(err, ErrNetworkNotFound) {
			return false, fmt.Errorf(
				"互通起点网络 %s（%s）不存在。如果互通建议的一端是新建网络建议，请同时勾选那条新建网络建议；如果网络已被删除，请重新运行自动整理",
				suggestion.FromNetworkName, suggestion.FromNetworkID)
		}
		return false, err
	}
	to, err := resolveSuggestedNetworkTx(tx, created, suggestion.ToNetworkID, suggestion.ToNetworkName)
	if err != nil {
		if errors.Is(err, ErrNetworkNotFound) {
			return false, fmt.Errorf(
				"互通目标网络 %s（%s）不存在。如果互通建议的一端是新建网络建议，请同时勾选那条新建网络建议；如果网络已被删除，请重新运行自动整理",
				suggestion.ToNetworkName, suggestion.ToNetworkID)
		}
		return false, err
	}
	_, skipped, err := addNetworkLinkNetworksTx(tx, from, to, suggestion.Reason, source, true)
	if err != nil {
		return false, err
	}
	return !skipped, nil
}

// fillDeviceSiteTx 给没有地点的设备补上建议携带的地点；地点由标识符或
// 名字解析（新建局域网建议先建了地点，加地址建议按名字找到它）。返回
// 是否实际写入。
func (s *Store) fillDeviceSiteTx(
	tx *sql.Tx, device *models.Device, suggestion models.NetworkSuggestion, source WriteSource,
) (bool, error) {
	site, err := resolveSuggestedSiteTx(tx, suggestion.SiteID, suggestion.SiteName)
	if err != nil {
		return false, err
	}
	if site == nil {
		return false, nil
	}
	if device.SiteID != "" {
		if device.SiteID != site.ID {
			return false, ErrNetworkSuggestionRegistrationChanged
		}
		return false, nil
	}
	sitePath, err := sitePathTx(tx, site.ID)
	if err != nil {
		return false, err
	}
	if _, err := s.editDeviceTx(tx, device.Name, DeviceChanges{Site: &sitePath}, source); err != nil {
		return false, err
	}
	return true, nil
}

// ensureSuggestedSiteTx 解析建议要新建的地点名：恰好一个同名地点时直接
// 复用；没有时在同一个事务里新建根地点并写审计；多个同名地点时报错。
func (s *Store) ensureSuggestedSiteTx(tx *sql.Tx, name string, source WriteSource) (*models.Site, error) {
	name = strings.TrimSpace(name)
	if err := validateTopologyName("地点", name); err != nil {
		return nil, err
	}
	sites, err := loadSitesTx(tx)
	if err != nil {
		return nil, err
	}
	var matches []*models.Site
	for _, site := range sites {
		if site.Name == name {
			matches = append(matches, site)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return nil, &TopologyValidationError{
			Message: "存在多个名为「" + name + "」的地点，无法确定新建局域网覆盖哪一个，请先合并或改名",
		}
	}
	if err := ensureSiteNameAvailableTx(tx, name, "", ""); err != nil {
		return nil, err
	}
	ts := now()
	site := &models.Site{
		ID: newID(), Name: name,
		CreatedAt: time.Unix(ts, 0), UpdatedAt: time.Unix(ts, 0),
	}
	if _, err := tx.Exec(
		`INSERT INTO sites(id,name,name_lower,parent_id,note,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`,
		site.ID, site.Name, strings.ToLower(site.Name), nullableString(site.ParentID), site.Note,
		site.CreatedAt.Unix(), site.UpdatedAt.Unix(),
	); err != nil {
		return nil, err
	}
	if err := writeTopologyAuditSourceTx(tx, s.nowTime(), "site.add", map[string]any{
		"name": site.Name, "parent": "", "note": site.Note,
	}, source); err != nil {
		return nil, err
	}
	return site, nil
}

// resolveSuggestedSiteTx 按标识符解析建议里的地点，找不到时按名字解析。
func resolveSuggestedSiteTx(tx *sql.Tx, siteID, siteName string) (*models.Site, error) {
	sites, err := loadSitesTx(tx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(siteID) != "" {
		for _, site := range sites {
			if site.ID == siteID {
				return site, nil
			}
		}
		return nil, fmt.Errorf("%w：%s", ErrSiteNotFound, siteID)
	}
	name := strings.TrimSpace(siteName)
	if name == "" {
		return nil, nil
	}
	var matches []*models.Site
	for _, site := range sites {
		if site.Name == name {
			matches = append(matches, site)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return nil, &TopologyValidationError{
			Message: "存在多个名为「" + name + "」的地点，无法确定设备属于哪一个，请先合并或改名",
		}
	}
	return nil, fmt.Errorf(
		"地点 %s 不存在。如果这条建议依赖新建局域网建议，请同时勾选那条新建局域网建议", name)
}

// applyFillSiteTx 给设备补地点。设备地点已经一致时视为已写入；设备已经
// 登记了另一个地点时报登记已经变化。
func (s *Store) applyFillSiteTx(
	tx *sql.Tx, suggestion models.NetworkSuggestion, source WriteSource,
) (bool, error) {
	device, err := deviceByIDTx(tx, suggestion.DeviceID)
	if err != nil {
		return false, err
	}
	if device == nil {
		return false, fmt.Errorf("%w：%s", ErrDeviceNotFound, suggestion.DeviceID)
	}
	if device.SiteID != "" {
		if device.SiteID != suggestion.SiteID {
			return false, ErrNetworkSuggestionRegistrationChanged
		}
		return false, nil
	}
	sites, err := loadSitesTx(tx)
	if err != nil {
		return false, err
	}
	var site *models.Site
	for _, candidate := range sites {
		if candidate.ID == suggestion.SiteID {
			site = candidate
			break
		}
	}
	if site == nil {
		return false, fmt.Errorf("%w：%s", ErrSiteNotFound, suggestion.SiteID)
	}
	sitePath, err := sitePathTx(tx, site.ID)
	if err != nil {
		return false, err
	}
	if _, err := s.editDeviceTx(tx, device.Name, DeviceChanges{Site: &sitePath}, source); err != nil {
		return false, err
	}
	return true, nil
}

// currentSuggestionMembershipTx 读取一条建议涉及的设备、网络与当前成员。
// 成员不存在时返回 nil 成员；设备或网络不存在时返回错误。
func currentSuggestionMembershipTx(
	tx *sql.Tx, deviceID, networkID, networkName string,
) (*models.Device, *models.Network, *models.NetworkMembership, error) {
	device, err := deviceByIDTx(tx, deviceID)
	if err != nil {
		return nil, nil, nil, err
	}
	if device == nil {
		return nil, nil, nil, fmt.Errorf("%w：%s", ErrDeviceNotFound, deviceID)
	}
	network, err := networkByIDOrNameTx(tx, networkID, networkName)
	if err != nil {
		return nil, nil, nil, err
	}
	membership, err := networkMembershipTx(tx, device.Name, network.Name)
	if err != nil && !errors.Is(err, ErrNetworkMembershipNotFound) {
		return nil, nil, nil, err
	}
	return device, network, membership, nil
}

// resolveSuggestedNetworkTx 解析建议引用的网络：先看本次事务里新建的网
// 络，再按标识符找，最后按名字找。
func resolveSuggestedNetworkTx(
	tx *sql.Tx, created map[string]*models.Network, networkID, networkName string,
) (*models.Network, error) {
	if network := created[networkID]; network != nil {
		return network, nil
	}
	return networkByIDOrNameTx(tx, networkID, networkName)
}

// networkByIDOrNameTx 按标识符解析网络，找不到时按名字解析；都找不到时
// 返回 ErrNetworkNotFound。
func networkByIDOrNameTx(tx *sql.Tx, networkID, networkName string) (*models.Network, error) {
	if strings.TrimSpace(networkID) != "" {
		network, err := networkByIDTx(tx, networkID)
		if err == nil {
			return network, nil
		}
		if !errors.Is(err, ErrNetworkNotFound) {
			return nil, err
		}
	}
	if strings.TrimSpace(networkName) == "" {
		return nil, fmt.Errorf("%w：%s", ErrNetworkNotFound, networkID)
	}
	return networkByNameTx(tx, networkName)
}

// networkByIDTx 按内部标识符取网络。
func networkByIDTx(tx *sql.Tx, id string) (*models.Network, error) {
	row := tx.QueryRow(`
		SELECT net.id,net.name,net.type,COALESCE(net.site_id,''),COALESCE(site.name,''),net.note,net.cidr,
		       net.bandwidth_mbps,net.metered,net.created_at,net.updated_at
		FROM networks net LEFT JOIN sites site ON site.id=net.site_id
		WHERE net.id=?`, id)
	network, err := scanNetwork(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w：%s", ErrNetworkNotFound, id)
	}
	return network, err
}
