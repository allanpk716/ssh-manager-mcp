package store

import (
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"ssh-manager-mcp/internal/models"
)

const (
	defaultShareSetupSiteName   = "默认地点"
	defaultShareSetupNetwork    = "默认局域网"
	defaultShareSetupNoteSuffix = "共享存储一页新建时自动登记"
)

// SharedStorageSetupInput 是共享存储一页新建的完整输入。Password 为空且
// PasswordSecret 为空表示调用方没有提供密码；PasswordSecret 非空时复用已有
// 机密项，不再新建。
type SharedStorageSetupInput struct {
	Name           string
	Address        string
	Device         string
	User           string
	Password       []byte
	PasswordSecret string
	Drive          string
	Directories    []models.SharedStorageDirectory
	Note           string
	ServerIDs      []string
	// ReachChecks 是调用方在保存前完成的网络连通实测结论。存储层只消
	// 费结论，绝不在事务里发起网络访问；空值表示没有做检查。
	ReachChecks []SharedStorageSetupReachCheck
}

// SharedStorageSetupReachCheck 是一台所选服务器到网络硬盘的实测结论。
// SuccessAddress 是实测能连的那条地址；Reachable 与 Unchecked 互斥。
type SharedStorageSetupReachCheck struct {
	ServerID string
	// Checked 表示调用方真的执行了检查；false 表示没有做检查。
	Checked        bool
	Reachable      bool
	Unchecked      bool
	SuccessAddress string
}

// AddSharedStorageWithSetup 在一个数据库事务里完成共享存储一页新建：复用
// 或登记设备、保存密码、授权服务器、必要时登记默认地点与默认局域网，最
// 后登记共享存储。任何一步失败都整体回滚；审计摘要只写名字与说明，绝不
// 写密码原文。
func (s *Store) AddSharedStorageWithSetup(
	input SharedStorageSetupInput, source WriteSource,
) (*models.SharedStorage, error) {
	if s.readOnly {
		return nil, ErrReadOnly
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Address = strings.TrimSpace(input.Address)
	input.Device = strings.TrimSpace(input.Device)
	input.PasswordSecret = strings.TrimSpace(input.PasswordSecret)
	if input.Address == "" {
		return nil, &SharedStorageValidationError{Err: errors.New("网络硬盘地址不能为空")}
	}
	if len(input.Password) == 0 && input.PasswordSecret == "" {
		return nil, &SharedStorageValidationError{
			Err: errors.New("请填写共享密码，或在更多选项里选择已保存的密码"),
		}
	}
	if len(input.ServerIDs) == 0 {
		return nil, &SharedStorageValidationError{Err: errors.New("请至少选择一台要使用它的服务器")}
	}
	if err := validateSharedStorageSetupReachChecks(input.ReachChecks); err != nil {
		return nil, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	device, err := s.shareSetupDeviceTx(tx, input, source)
	if err != nil {
		return nil, err
	}
	secret, err := s.shareSetupSecretTx(tx, input, source)
	if err != nil {
		return nil, err
	}
	if err := s.allowSecretForServerIDsTx(tx, secret.ID, secret.Name, input.ServerIDs, source); err != nil {
		return nil, err
	}
	if err := s.ensureSharedStorageSetupNetworksTx(tx, device, input, source); err != nil {
		return nil, err
	}
	share, err := s.addSharedStorageTx(tx, SharedStorageInput{
		Name: input.Name, Device: device.Name, User: input.User,
		PasswordSecret: secret.Name, Drive: input.Drive,
		Directories: input.Directories, Note: input.Note,
	}, source)
	if err != nil {
		return nil, err
	}
	if err := s.commitSecretChange(tx); err != nil {
		return nil, err
	}
	return share, nil
}

func validateSharedStorageSetupReachChecks(checks []SharedStorageSetupReachCheck) error {
	for _, check := range checks {
		if !check.Checked && (check.Reachable || check.Unchecked) {
			return &SharedStorageValidationError{
				Err: fmt.Errorf("服务器 %s 的连通检查结论不完整：没有执行检查却带有结论", check.ServerID),
			}
		}
		if check.Reachable && check.Unchecked {
			return &SharedStorageValidationError{
				Err: fmt.Errorf("服务器 %s 的连通检查结论矛盾：同时能连和没法检查", check.ServerID),
			}
		}
		if check.Reachable && strings.TrimSpace(check.SuccessAddress) == "" {
			return &SharedStorageValidationError{
				Err: fmt.Errorf("服务器 %s 实测能连时必须提供成功地址", check.ServerID),
			}
		}
	}
	return nil
}

// shareSetupDeviceTx 按表单选择或地址复用设备；没有匹配时新建一台设备。
func (s *Store) shareSetupDeviceTx(
	tx *sql.Tx, input SharedStorageSetupInput, source WriteSource,
) (*models.Device, error) {
	if input.Device != "" {
		device, err := deviceByNameTx(tx, input.Device)
		if err != nil {
			if errors.Is(err, ErrDeviceNotFound) {
				return nil, &SharedStorageValidationError{
					Err: fmt.Errorf("选定的设备 %q 不存在", input.Device),
				}
			}
			return nil, err
		}
		return device, nil
	}
	deviceID, err := deviceIDForAddressTx(tx, input.Address)
	if err != nil {
		return nil, err
	}
	if deviceID != "" {
		return deviceByIDTx(tx, deviceID)
	}
	name, err := uniqueDeviceNameForShareSetupTx(tx, input.Address)
	if err != nil {
		return nil, err
	}
	return s.addDeviceTx(tx, name, defaultShareSetupNoteSuffix, "", "", source)
}

// deviceIDForAddressTx 查找某个地址已属于哪台设备。地址唯一性按网络分
// 边界，这里取登记最早的一条，避免同一地址在多个网络里造成随机选择。
func deviceIDForAddressTx(tx *sql.Tx, address string) (string, error) {
	var deviceID string
	err := tx.QueryRow(
		`SELECT member.device_id FROM network_memberships member
		 WHERE member.address_lower=?
		 ORDER BY member.created_at,member.registration_order,member.rowid LIMIT 1`,
		strings.ToLower(address),
	).Scan(&deviceID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return deviceID, err
}

// DeviceForAddress 返回某个登记地址当前所属的设备；地址没有登记过时返
// 回空。地址唯一性按网络分边界，这里取登记最早的一条，与保存流程的设备
// 复用规则一致。
func (s *Store) DeviceForAddress(address string) (*models.Device, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	deviceID, err := deviceIDForAddressTx(tx, strings.TrimSpace(address))
	if err != nil || deviceID == "" {
		return nil, err
	}
	device, err := deviceByIDTx(tx, deviceID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return device, nil
}

// AddShareMeasuredLink 登记一条由实测得出的互通：从服务器设备所在的第一
// 个物理局域网，到网络硬盘设备登记 successAddress 的物理局域网。两端网
// 段重叠时拒绝自动登记；链接已存在时返回 ErrNetworkLinkExists。这是
// owner 在详情页点「登记互通并挂上」时的登记入口。
func (s *Store) AddShareMeasuredLink(
	serverDevice, providerDevice, successAddress, note string, source WriteSource,
) (*models.NetworkLink, error) {
	if s.readOnly {
		return nil, ErrReadOnly
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	server, err := deviceByNameTx(tx, strings.TrimSpace(serverDevice))
	if err != nil {
		return nil, err
	}
	provider, err := deviceByNameTx(tx, strings.TrimSpace(providerDevice))
	if err != nil {
		return nil, err
	}
	serverLAN, err := firstPhysicalNetworkForDeviceTx(tx, server.ID)
	if err != nil {
		return nil, err
	}
	if serverLAN == nil {
		return nil, &SharedStorageValidationError{
			Err: fmt.Errorf("服务器设备 %s 没有登记物理局域网，不能登记互通", serverDevice),
		}
	}
	target, err := providerPhysicalNetworkForAddressTx(tx, provider.ID, strings.TrimSpace(successAddress))
	if err != nil {
		return nil, err
	}
	if target == nil {
		return nil, &SharedStorageValidationError{
			Err: fmt.Errorf("网络硬盘设备 %s 的地址 %s 不在任何物理局域网里，不能登记互通", providerDevice, successAddress),
		}
	}
	if networkRangesOverlap(serverLAN.NetworkRange, target.NetworkRange) {
		return nil, &SharedStorageValidationError{
			Err: fmt.Errorf(
				"服务器所在局域网 %s 与网络硬盘所在局域网 %s 的网段重叠（%s 与 %s），程序不能自动登记互通；请先在机器地图里手动确认",
				serverLAN.Name, target.Name, serverLAN.NetworkRange, target.NetworkRange,
			),
		}
	}
	link, err := addNetworkLinkTx(tx, serverLAN.Name, target.Name, note, source)
	if err != nil {
		return nil, shareSetupNetworkError(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return link, nil
}

func uniqueDeviceNameForShareSetupTx(tx *sql.Tx, address string) (string, error) {
	base := strings.TrimSpace(address)
	if base == "" {
		return "", &TopologyValidationError{Message: "网络硬盘地址不能为空"}
	}
	for suffix := 0; ; suffix++ {
		name := base
		if suffix > 0 {
			name = fmt.Sprintf("%s %d", base, suffix+1)
		}
		if err := ensureDeviceNameAvailableTx(tx, name, ""); err != nil {
			if errors.Is(err, ErrDeviceNameExists) {
				continue
			}
			return "", err
		}
		return name, nil
	}
}

// shareSetupSecretTx 保存新密码或解析已有机密项。返回结构只含标识符与名
// 字，密码原文不进入返回值与审计。
func (s *Store) shareSetupSecretTx(
	tx *sql.Tx, input SharedStorageSetupInput, source WriteSource,
) (struct{ ID, Name string }, error) {
	if input.PasswordSecret != "" {
		return sharedStorageSecretTx(tx, input.PasswordSecret)
	}
	name, err := shareSetupSecretNameTx(tx, input.Name)
	if err != nil {
		return struct{ ID, Name string }{}, err
	}
	note := strings.TrimSpace(input.Note)
	if note == "" {
		note = "共享存储挂载密码"
	}
	id, err := s.addSecretTx(tx, name, "共享存储 "+input.Name+" 的挂载密码："+note, input.Password, "", source)
	if err != nil {
		return struct{ ID, Name string }{}, err
	}
	return struct{ ID, Name string }{ID: id, Name: name}, nil
}

func shareSetupSecretNameTx(tx *sql.Tx, shareName string) (string, error) {
	base := shareSetupSecretNameBase(shareName)
	for suffix := 0; ; suffix++ {
		name := base
		if suffix > 0 {
			name = fmt.Sprintf("%s_%d", base, suffix+1)
			if len(name) > secretNameMaxLength {
				name = fmt.Sprintf("%s_%d", base[:secretNameMaxLength-3], suffix+1)
			}
		}
		var one int
		err := tx.QueryRow(`SELECT 1 FROM secrets WHERE name_lower=?`, strings.ToLower(name)).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			if err := ValidateSecretName(name); err != nil {
				return "", err
			}
			return name, nil
		}
		if err != nil {
			return "", err
		}
	}
}

func shareSetupSecretNameBase(shareName string) string {
	var builder strings.Builder
	builder.WriteString("SHARE_")
	for _, r := range strings.ToUpper(shareName) {
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			builder.WriteRune(r)
		default:
			builder.WriteByte('_')
		}
	}
	builder.WriteString("_PASSWORD")
	name := builder.String()
	if len(name) > secretNameMaxLength {
		name = name[:secretNameMaxLength]
	}
	return strings.Trim(name, "_")
}

// allowSecretForServerIDsTx 把机密项授权给给定服务器条目。它复用原有授权
// 变更的校验与审计，但提交权留给外层事务。
func (s *Store) allowSecretForServerIDsTx(
	tx *sql.Tx, secretID, secretName string, serverIDs []string, source WriteSource,
) error {
	changes := make([]SecretAllowChange, 0, len(serverIDs))
	for _, serverID := range serverIDs {
		changes = append(changes, SecretAllowChange{
			SecretID: secretID, ServerID: serverID, Allow: true,
		})
	}
	_, _, err := s.applySecretAllowChangesTx(tx, changes, nil, source)
	return err
}

// ensureSharedStorageSetupNetworksTx 按保存时的实测结论整理网络硬盘与每
// 台所选服务器的网络登记。规则（ADR 0026）：
//   - 网络硬盘地址落在恰好一个已登记网络的网段内时，登记到那个网络，即
//     使所选服务器不在里面。
//   - 某台服务器与网络硬盘没有共同网络也没有互通登记，但保存时实测能
//     连：登记从该服务器所在物理局域网到网络硬盘所在物理局域网的单方向
//     互通。两个物理局域网网段重叠时不自动登记，改为提示 owner 手动确
//     认。
//   - 地址对不上任何已登记网段、而服务器有物理局域网时：同网段前三段相
//     同就加入服务器的局域网；否则给网络硬盘新建「<名字>所在局域网」，
//     实测能连时再登记互通。
//   - 只有当服务器没有登记任何物理局域网时才使用默认局域网，且默认局域
//     网只收实测能连上网络硬盘的服务器与网络硬盘自己；没法检查时按同前
//     三段地址判断；前三段不同并且没有实测结果的，不登记到同一个局域
//     网。
//
// 检查结论由调用方传入；本函数绝不发起网络访问。
func (s *Store) ensureSharedStorageSetupNetworksTx(
	tx *sql.Tx, device *models.Device, input SharedStorageSetupInput, source WriteSource,
) error {
	deviceNetworks, err := networkIDsForDeviceTx(tx, device.ID)
	if err != nil {
		return err
	}
	checks := sharedStorageSetupReachChecksByID(input.ReachChecks)
	nasNetwork, err := uniqueNetworkForAddressTx(tx, input.Address)
	if err != nil {
		return err
	}
	if nasNetwork != nil {
		if err := s.joinShareSetupNetworkTx(tx, device, &deviceNetworks, nasNetwork, input.Address, source); err != nil {
			return err
		}
	}
	var ownNetwork *models.Network
	var defaultNetwork *models.Network
	for _, serverID := range input.ServerIDs {
		server, err := serverByIDTx(tx, strings.TrimSpace(serverID))
		if err != nil {
			return &SharedStorageValidationError{
				Err: errors.New("选择的服务器条目不存在，请刷新页面后重试"),
			}
		}
		if server.DeviceID == "" {
			return &SharedStorageValidationError{
				Err: fmt.Errorf("服务器 %s 还没有登记设备，不能判断它与网络硬盘是否在同一网络", server.Name),
			}
		}
		serverNetworks, err := networkIDsForDeviceTx(tx, server.DeviceID)
		if err != nil {
			return err
		}
		if hasCommonNetwork(deviceNetworks, serverNetworks) {
			continue
		}
		linked, err := hasNetworkLinkTx(tx, serverNetworks, deviceNetworks)
		if err != nil {
			return err
		}
		if linked {
			continue
		}
		check := checks[server.ID]

		if check.Reachable {
			if err := s.registerShareSetupReachableRouteTx(
				tx, device, &deviceNetworks, nasNetwork, &ownNetwork, &defaultNetwork,
				server, serverNetworks, check, input, source,
			); err != nil {
				return err
			}
			continue
		}

		// 连不上或没法检查：不登记互通，网络归属仍按网段与前三段规则
		// 整理。地址已按网段唯一归属登记过时不再重复加入。
		if nasNetwork != nil {
			continue
		}
		candidate, err := shareSetupPhysicalNetworkForAddressTx(tx, server.DeviceID, input.Address)
		if err != nil {
			return err
		}
		if candidate != nil {
			target := &models.Network{ID: candidate.ID, Name: candidate.Name, Type: models.NetworkPhysical}
			if err := s.joinShareSetupNetworkTx(tx, device, &deviceNetworks, target, input.Address, source); err != nil {
				return err
			}
			continue
		}
		serverLAN, err := firstPhysicalNetworkForDeviceTx(tx, server.DeviceID)
		if err != nil {
			return err
		}
		if serverLAN != nil {
			if ownNetwork == nil {
				ownNetwork, err = s.ensureShareSetupOwnNetworkTx(tx, input.Name, source)
				if err != nil {
					return err
				}
			}
			if err := s.joinShareSetupNetworkTx(tx, device, &deviceNetworks, ownNetwork, input.Address, source); err != nil {
				return err
			}
			continue
		}
		// 服务器没有任何物理局域网：实测能连、或没法检查且前三段相
		// 同，才把双方加入默认局域网；实测连不上的不登记，前三段不
		// 同并且没有实测结果的也不登记。
		if check.Checked && !check.Reachable && !check.Unchecked {
			// 实测连不上：默认局域网只收实测能连上网络硬盘的服务器。
			continue
		}
		if !serverSharesFirstThreeOctetsTx(tx, server.DeviceID, server.Host, input.Address) {
			continue
		}
		var fallbackErr error
		defaultNetwork, fallbackErr = s.ensureShareSetupDefaultNetworkTx(
			tx, defaultNetwork, device, &deviceNetworks, server, input.Address, source,
		)
		if fallbackErr != nil {
			return fallbackErr
		}
	}
	return nil
}

// registerShareSetupReachableRouteTx 处理一台实测能连、却与网络硬盘没有
// 共同网络也没有互通登记的服务器：优先把互通登记到实测成功地址所在的物
// 理局域网；其次按表单地址的网段归属；再次按同网段前三段加入服务器的局
// 域网；最后给网络硬盘新建所在局域网。两个物理局域网网段重叠时拒绝自动
// 登记互通。
func (s *Store) registerShareSetupReachableRouteTx(
	tx *sql.Tx, device *models.Device, deviceNetworks *[]string,
	nasNetwork *models.Network, ownNetwork, defaultNetwork **models.Network,
	server *models.Server, serverNetworks []string,
	check SharedStorageSetupReachCheck, input SharedStorageSetupInput, source WriteSource,
) error {
	target, err := providerPhysicalNetworkForAddressTx(tx, device.ID, check.SuccessAddress)
	if err != nil {
		return err
	}
	if target == nil && nasNetwork != nil && nasNetwork.Type == models.NetworkPhysical {
		target = nasNetwork
	}
	if target == nil {
		candidate, candidateErr := shareSetupPhysicalNetworkForAddressTx(tx, server.DeviceID, input.Address)
		if candidateErr != nil {
			return candidateErr
		}
		if candidate != nil {
			joined := &models.Network{ID: candidate.ID, Name: candidate.Name, Type: models.NetworkPhysical}
			return s.joinShareSetupNetworkTx(tx, device, deviceNetworks, joined, input.Address, source)
		}
	}
	serverLAN, err := firstPhysicalNetworkForDeviceTx(tx, server.DeviceID)
	if err != nil {
		return err
	}
	if serverLAN == nil {
		// 服务器没有任何物理局域网：把双方加入默认局域网（默认局域网只
		// 收实测能连的服务器与网络硬盘自己）。
		var fallbackErr error
		*defaultNetwork, fallbackErr = s.ensureShareSetupDefaultNetworkTx(
			tx, *defaultNetwork, device, deviceNetworks, server, input.Address, source,
		)
		return fallbackErr
	}
	if target == nil {
		if *ownNetwork == nil {
			*ownNetwork, err = s.ensureShareSetupOwnNetworkTx(tx, input.Name, source)
			if err != nil {
				return err
			}
		}
		target = *ownNetwork
		if err := s.joinShareSetupNetworkTx(tx, device, deviceNetworks, target, input.Address, source); err != nil {
			return err
		}
	}
	if target.Type != models.NetworkPhysical {
		// 互通目标必须是物理局域网；虚拟局域网互通无法登记，保持没有
		// 已知线路，由 owner 决定是否把服务器加入虚拟局域网。
		return nil
	}
	if networkRangesOverlap(serverLAN.NetworkRange, target.NetworkRange) {
		return &SharedStorageValidationError{
			Err: fmt.Errorf(
				"服务器 %s 所在局域网 %s 与网络硬盘所在局域网 %s 的网段重叠（%s 与 %s），程序不能自动登记互通。请先在机器地图里手动确认并登记互通，或修正其中一个网段后再保存",
				server.Name, serverLAN.Name, target.Name,
				serverLAN.NetworkRange, target.NetworkRange,
			),
		}
	}
	if _, err := addNetworkLinkTx(
		tx, serverLAN.Name, target.Name,
		fmt.Sprintf("共享存储 %s 保存时由 %s 实测", input.Name, server.Name),
		source,
	); err != nil {
		return shareSetupNetworkError(err)
	}
	return nil
}

// joinShareSetupNetworkTx 把网络硬盘设备加入一个网络（若尚未加入），并
// 同步更新调用方持有的网络编号列表。
func (s *Store) joinShareSetupNetworkTx(
	tx *sql.Tx, device *models.Device, deviceNetworks *[]string,
	network *models.Network, address string, source WriteSource,
) error {
	if network == nil || networkIDSet(*deviceNetworks)[network.ID] {
		return nil
	}
	if _, err := s.addNetworkMembershipTx(tx, device.Name, network.Name, address, source); err != nil {
		return shareSetupNetworkError(err)
	}
	*deviceNetworks = append(*deviceNetworks, network.ID)
	return nil
}

// ensureShareSetupOwnNetworkTx 新建「<网络硬盘名>所在局域网」；已存在同
// 名网络时复用。
func (s *Store) ensureShareSetupOwnNetworkTx(
	tx *sql.Tx, shareName string, source WriteSource,
) (*models.Network, error) {
	name := fmt.Sprintf("%s所在局域网", strings.TrimSpace(shareName))
	if name == "所在局域网" {
		name = "网络硬盘所在局域网"
	}
	existing, err := networkByNameTx(tx, name)
	if err == nil && existing != nil {
		if existing.Type != models.NetworkPhysical {
			return nil, &SharedStorageValidationError{
				Err: fmt.Errorf("已存在同名网络 %s，但它是虚拟局域网；请换一个共享名或先修正网络登记", name),
			}
		}
		return existing, nil
	}
	if err != nil && !errors.Is(err, ErrNetworkNotFound) {
		return nil, err
	}
	if err := ensureNetworkNameAvailableTx(tx, name, ""); err != nil {
		return nil, err
	}
	site, err := ensureDefaultShareSetupSiteTx(tx, source)
	if err != nil {
		return nil, err
	}
	ts := time.Unix(now(), 0)
	network := &models.Network{
		ID: newID(), Name: name, Type: models.NetworkPhysical,
		SiteID: site.ID, SiteName: site.Name,
		Note: "共享存储保存时自动登记", CreatedAt: ts, UpdatedAt: ts,
	}
	if _, err := tx.Exec(`
		INSERT INTO networks(id,name,name_lower,type,site_id,note,cidr,bandwidth_mbps,metered,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		network.ID, network.Name, strings.ToLower(network.Name), string(network.Type),
		nullableString(network.SiteID), network.Note, network.NetworkRange,
		network.BandwidthMbps, boolInt(network.Metered),
		network.CreatedAt.Unix(), network.UpdatedAt.Unix(),
	); err != nil {
		return nil, err
	}
	auditSummary, err := networkAuditSummaryTx(tx, network)
	if err != nil {
		return nil, err
	}
	if err := writeTopologyAuditSourceTx(tx, s.nowTime(), "network.add", auditSummary, source); err != nil {
		return nil, err
	}
	return network, nil
}

// ensureShareSetupDefaultNetworkTx 把实测能连（或没法检查且前三段相同）
// 的服务器与网络硬盘自己加入默认局域网。defaultNetwork 为空时先创建或
// 找到默认局域网。
func (s *Store) ensureShareSetupDefaultNetworkTx(
	tx *sql.Tx, defaultNetwork *models.Network, device *models.Device, deviceNetworks *[]string,
	server *models.Server, shareAddress string, source WriteSource,
) (*models.Network, error) {
	if defaultNetwork == nil {
		var err error
		defaultNetwork, err = s.ensureDefaultShareSetupNetworkTx(tx, source)
		if err != nil {
			return nil, err
		}
	}
	if err := s.joinShareSetupNetworkTx(tx, device, deviceNetworks, defaultNetwork, shareAddress, source); err != nil {
		return nil, err
	}
	if err := s.joinServerToShareSetupDefaultNetworkTx(tx, defaultNetwork, server, source); err != nil {
		return nil, err
	}
	return defaultNetwork, nil
}

// joinServerToShareSetupDefaultNetworkTx 把服务器所属设备加入默认局域网
// （若尚未加入）。地址优先用服务器条目登记的主机地址。
func (s *Store) joinServerToShareSetupDefaultNetworkTx(
	tx *sql.Tx, defaultNetwork *models.Network, server *models.Server, source WriteSource,
) error {
	var count int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM network_memberships WHERE device_id=? AND network_id=?`,
		server.DeviceID, defaultNetwork.ID,
	).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	serverDevice, err := deviceByIDTx(tx, server.DeviceID)
	if err != nil {
		return err
	}
	address := strings.TrimSpace(server.Host)
	if address == "" {
		address, err = firstNetworkMembershipAddressTx(tx, server.DeviceID)
		if err != nil {
			return err
		}
	}
	if address == "" {
		return &SharedStorageValidationError{
			Err: fmt.Errorf("服务器 %s 没有可用地址，不能加入默认局域网", server.Name),
		}
	}
	if _, err := s.addNetworkMembershipTx(tx, serverDevice.Name, defaultNetwork.Name, address, source); err != nil {
		return shareSetupNetworkError(err)
	}
	return nil
}

// serverSharesFirstThreeOctetsTx 判断服务器登记地址与网络硬盘地址是否同
// 为 IPv4 且前三段相同。服务器条目主地址优先，其次第一个网络成员地址。
func serverSharesFirstThreeOctetsTx(tx *sql.Tx, serverDeviceID, serverHost, shareAddress string) bool {
	address := strings.TrimSpace(serverHost)
	if address == "" {
		address, _ = firstNetworkMembershipAddressTx(tx, serverDeviceID)
	}
	return sameFirstThreeOctets(address, shareAddress)
}

// sameFirstThreeOctets 判断两个 IPv4 地址前三段是否相同；任一不是 IPv4
// 时返回假。
func sameFirstThreeOctets(left, right string) bool {
	leftIP, leftErr := netip.ParseAddr(strings.TrimSpace(left))
	rightIP, rightErr := netip.ParseAddr(strings.TrimSpace(right))
	if leftErr != nil || rightErr != nil || !leftIP.Is4() || !rightIP.Is4() {
		return false
	}
	left4, right4 := leftIP.As4(), rightIP.As4()
	return left4[0] == right4[0] && left4[1] == right4[1] && left4[2] == right4[2]
}

// sharedStorageSetupReachChecksByID 把实测结论整理成按服务器编号索引的
// 表。
func sharedStorageSetupReachChecksByID(checks []SharedStorageSetupReachCheck) map[string]SharedStorageSetupReachCheck {
	out := make(map[string]SharedStorageSetupReachCheck, len(checks))
	for _, check := range checks {
		check.ServerID = strings.TrimSpace(check.ServerID)
		if check.ServerID != "" {
			out[check.ServerID] = check
		}
	}
	return out
}

// uniqueNetworkForAddressTx 在全部已登记网络里查找地址按网段唯一归属的
// 网络。恰好一个网络包含该地址时返回它；零个或多个时返回空。
func uniqueNetworkForAddressTx(tx *sql.Tx, address string) (*models.Network, error) {
	ip, err := netip.ParseAddr(strings.TrimSpace(address))
	if err != nil {
		return nil, nil
	}
	rows, err := tx.Query(`
		SELECT net.id,net.name,net.type,COALESCE(net.site_id,''),COALESCE(site.name,''),net.note,net.cidr,net.bandwidth_mbps,net.metered,net.created_at,net.updated_at
		FROM networks net LEFT JOIN sites site ON site.id=net.site_id
		WHERE COALESCE(net.cidr,'') != '' ORDER BY net.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var match *models.Network
	matches := 0
	for rows.Next() {
		var network models.Network
		var networkType string
		var metered int
		var createdAt, updatedAt int64
		if err := rows.Scan(
			&network.ID, &network.Name, &networkType, &network.SiteID, &network.SiteName,
			&network.Note, &network.NetworkRange, &network.BandwidthMbps, &metered,
			&createdAt, &updatedAt,
		); err != nil {
			return nil, err
		}
		network.Type = models.NetworkType(networkType)
		network.Metered = metered != 0
		network.CreatedAt, network.UpdatedAt = time.Unix(createdAt, 0), time.Unix(updatedAt, 0)
		if validateNetworkRange(network.NetworkRange) != nil {
			continue
		}
		prefix, prefixErr := netip.ParsePrefix(strings.TrimSpace(network.NetworkRange))
		if prefixErr != nil || !prefix.Contains(ip) {
			continue
		}
		matches++
		match = &network
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if matches == 1 {
		return match, nil
	}
	return nil, nil
}

// providerPhysicalNetworkForAddressTx 查找网络硬盘设备某条登记地址所在的
// 物理局域网；地址不属于设备或所在网络不是物理局域网时返回空。
func providerPhysicalNetworkForAddressTx(tx *sql.Tx, deviceID, address string) (*models.Network, error) {
	if strings.TrimSpace(address) == "" {
		return nil, nil
	}
	var network models.Network
	var networkType string
	var metered int
	var createdAt, updatedAt int64
	err := tx.QueryRow(`
		SELECT net.id,net.name,net.type,COALESCE(net.site_id,''),COALESCE(site.name,''),net.note,net.cidr,net.bandwidth_mbps,net.metered,net.created_at,net.updated_at
		FROM network_memberships member
		JOIN networks net ON net.id=member.network_id
		LEFT JOIN sites site ON site.id=net.site_id
		WHERE member.device_id=? AND member.address_lower=? AND net.type=?`,
		deviceID, strings.ToLower(strings.TrimSpace(address)), string(models.NetworkPhysical),
	).Scan(
		&network.ID, &network.Name, &networkType, &network.SiteID, &network.SiteName,
		&network.Note, &network.NetworkRange, &network.BandwidthMbps, &metered,
		&createdAt, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	network.Type = models.NetworkType(networkType)
	network.Metered = metered != 0
	network.CreatedAt, network.UpdatedAt = time.Unix(createdAt, 0), time.Unix(updatedAt, 0)
	return &network, nil
}

// hasNetworkLinkTx 判断服务器的任一网络是否登记了到网络硬盘任一网络的
// 互通。
func hasNetworkLinkTx(tx *sql.Tx, serverNetworks, deviceNetworks []string) (bool, error) {
	if len(serverNetworks) == 0 || len(deviceNetworks) == 0 {
		return false, nil
	}
	rows, err := tx.Query(`SELECT from_network_id,to_network_id FROM network_links`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	deviceSet := networkIDSet(deviceNetworks)
	for rows.Next() {
		var from, to string
		if err := rows.Scan(&from, &to); err != nil {
			return false, err
		}
		if networkIDSet(serverNetworks)[from] && deviceSet[to] {
			return true, nil
		}
	}
	return false, rows.Err()
}

// firstPhysicalNetworkForDeviceTx 按登记顺序返回设备加入的第一个物理局域
// 网；没有时返回空。
func firstPhysicalNetworkForDeviceTx(tx *sql.Tx, deviceID string) (*models.Network, error) {
	var network models.Network
	var networkType string
	var metered int
	var createdAt, updatedAt int64
	err := tx.QueryRow(`
		SELECT net.id,net.name,net.type,COALESCE(net.site_id,''),COALESCE(site.name,''),net.note,net.cidr,net.bandwidth_mbps,net.metered,net.created_at,net.updated_at
		FROM network_memberships member
		JOIN networks net ON net.id=member.network_id
		LEFT JOIN sites site ON site.id=net.site_id
		WHERE member.device_id=? AND net.type=?
		ORDER BY member.registration_order,member.created_at,member.rowid LIMIT 1`,
		deviceID, string(models.NetworkPhysical),
	).Scan(
		&network.ID, &network.Name, &networkType, &network.SiteID, &network.SiteName,
		&network.Note, &network.NetworkRange, &network.BandwidthMbps, &metered,
		&createdAt, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	network.Type = models.NetworkType(networkType)
	network.Metered = metered != 0
	network.CreatedAt, network.UpdatedAt = time.Unix(createdAt, 0), time.Unix(updatedAt, 0)
	return &network, nil
}

// networkRangesOverlap 判断两个物理局域网的网段是否重叠。任一网段为空或
// 解析不了时不判为重叠（无法确认）；地址族不同也不重叠。
func networkRangesOverlap(left, right string) bool {
	left = strings.TrimSpace(left)
	right = strings.TrimSpace(right)
	if left == "" || right == "" {
		return false
	}
	leftPrefix, leftErr := netip.ParsePrefix(left)
	rightPrefix, rightErr := netip.ParsePrefix(right)
	if leftErr != nil || rightErr != nil {
		return false
	}
	if leftPrefix.Addr().Is4() != rightPrefix.Addr().Is4() {
		return false
	}
	return leftPrefix.Contains(rightPrefix.Addr()) || rightPrefix.Contains(leftPrefix.Addr())
}

// shareSetupNetworkCandidate 是能容纳网络硬盘地址的一处物理局域网。
type shareSetupNetworkCandidate struct {
	ID   string
	Name string
}

// shareSetupPhysicalNetworkForAddressTx 按登记顺序在一台服务器已加入的物理
// 局域网里找第一个能容纳硬盘地址的网络。硬盘地址不是 IP 地址时返回空，
// 让调用方继续走原来的默认局域网逻辑。
func shareSetupPhysicalNetworkForAddressTx(
	tx *sql.Tx, serverDeviceID, deviceAddress string,
) (*shareSetupNetworkCandidate, error) {
	deviceIP, err := netip.ParseAddr(strings.TrimSpace(deviceAddress))
	if err != nil {
		return nil, nil
	}
	rows, err := tx.Query(`
		SELECT net.id,net.name,net.cidr,member.address
		FROM network_memberships member
		JOIN networks net ON net.id=member.network_id
		WHERE member.device_id=? AND net.type=?
		ORDER BY member.registration_order,member.created_at,member.rowid`,
		serverDeviceID, string(models.NetworkPhysical))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name, networkRange, serverAddress string
		if err := rows.Scan(&id, &name, &networkRange, &serverAddress); err != nil {
			return nil, err
		}
		if shareSetupNetworkAcceptsAddress(networkRange, serverAddress, deviceIP) {
			return &shareSetupNetworkCandidate{ID: id, Name: name}, nil
		}
	}
	return nil, rows.Err()
}

// shareSetupNetworkAcceptsAddress 判断一个物理局域网能否容纳硬盘地址。填了
// 网段时看地址是否在网段内，网段解析不了按不匹配处理；没填网段时，服务器
// 在这个网络里登记的地址与硬盘地址同为 IPv4 且前三段相同才算匹配。
func shareSetupNetworkAcceptsAddress(networkRange, serverAddress string, deviceIP netip.Addr) bool {
	networkRange = strings.TrimSpace(networkRange)
	if networkRange != "" {
		if err := validateNetworkRange(networkRange); err != nil {
			return false
		}
		prefix, err := netip.ParsePrefix(networkRange)
		if err != nil {
			return false
		}
		return prefix.Contains(deviceIP)
	}
	serverIP, err := netip.ParseAddr(strings.TrimSpace(serverAddress))
	if err != nil || !serverIP.Is4() || !deviceIP.Is4() {
		return false
	}
	server4, device4 := serverIP.As4(), deviceIP.As4()
	return server4[0] == device4[0] && server4[1] == device4[1] && server4[2] == device4[2]
}

func networkIDsForDeviceTx(tx *sql.Tx, deviceID string) ([]string, error) {
	rows, err := tx.Query(`SELECT network_id FROM network_memberships WHERE device_id=?`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func networkIDSet(ids []string) map[string]bool {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

func hasCommonNetwork(left, right []string) bool {
	rightSet := networkIDSet(right)
	for _, id := range left {
		if rightSet[id] {
			return true
		}
	}
	return false
}

func firstNetworkMembershipAddressTx(tx *sql.Tx, deviceID string) (string, error) {
	var address string
	err := tx.QueryRow(
		`SELECT address FROM network_memberships
		 WHERE device_id=? ORDER BY registration_order,created_at,rowid LIMIT 1`,
		deviceID,
	).Scan(&address)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return address, err
}

func (s *Store) ensureDefaultShareSetupNetworkTx(tx *sql.Tx, source WriteSource) (*models.Network, error) {
	site, err := ensureDefaultShareSetupSiteTx(tx, source)
	if err != nil {
		return nil, err
	}
	var network models.Network
	var networkType string
	var metered int
	var createdAt, updatedAt int64
	err = tx.QueryRow(
		`SELECT net.id,net.name,net.type,COALESCE(net.site_id,''),COALESCE(site.name,''),net.note,net.cidr,net.bandwidth_mbps,net.metered,net.created_at,net.updated_at
		 FROM networks net LEFT JOIN sites site ON site.id=net.site_id
		 WHERE net.name_lower=? ORDER BY net.id LIMIT 1`,
		strings.ToLower(defaultShareSetupNetwork),
	).Scan(
		&network.ID, &network.Name, &networkType, &network.SiteID, &network.SiteName,
		&network.Note, &network.NetworkRange, &network.BandwidthMbps, &metered,
		&createdAt, &updatedAt,
	)
	network.Type = models.NetworkType(networkType)
	network.Metered = metered != 0
	network.CreatedAt, network.UpdatedAt = time.Unix(createdAt, 0), time.Unix(updatedAt, 0)
	if err == nil {
		if network.Type != models.NetworkPhysical {
			return nil, &SharedStorageValidationError{
				Err: fmt.Errorf("已存在同名网络 %s，但它是虚拟局域网；请先修正网络登记", defaultShareSetupNetwork),
			}
		}
		return &network, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	ts := time.Unix(now(), 0)
	network = models.Network{
		ID: newID(), Name: defaultShareSetupNetwork, Type: models.NetworkPhysical,
		SiteID: site.ID, SiteName: site.Name, Note: defaultShareSetupNoteSuffix,
		CreatedAt: ts, UpdatedAt: ts,
	}
	if _, err := tx.Exec(`
		INSERT INTO networks(id,name,name_lower,type,site_id,note,cidr,bandwidth_mbps,metered,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		network.ID, network.Name, strings.ToLower(network.Name), string(network.Type), nullableString(network.SiteID),
		network.Note, network.NetworkRange, network.BandwidthMbps, boolInt(network.Metered),
		network.CreatedAt.Unix(), network.UpdatedAt.Unix(),
	); err != nil {
		return nil, err
	}
	auditSummary, err := networkAuditSummaryTx(tx, &network)
	if err != nil {
		return nil, err
	}
	if err := writeTopologyAuditSourceTx(tx, s.nowTime(), "network.add", auditSummary, source); err != nil {
		return nil, err
	}
	return &network, nil
}

func ensureDefaultShareSetupSiteTx(tx *sql.Tx, source WriteSource) (*models.Site, error) {
	var site models.Site
	var createdAt, updatedAt int64
	err := tx.QueryRow(
		`SELECT id,COALESCE(parent_id,''),name,note,created_at,updated_at
		 FROM sites WHERE name_lower=? AND parent_id IS NULL ORDER BY id LIMIT 1`,
		strings.ToLower(defaultShareSetupSiteName),
	).Scan(&site.ID, &site.ParentID, &site.Name, &site.Note, &createdAt, &updatedAt)
	site.CreatedAt, site.UpdatedAt = time.Unix(createdAt, 0), time.Unix(updatedAt, 0)
	if err == nil {
		return &site, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	ts := time.Unix(now(), 0)
	site = models.Site{
		ID: newID(), Name: defaultShareSetupSiteName, Note: defaultShareSetupNoteSuffix,
		CreatedAt: ts, UpdatedAt: ts,
	}
	if _, err := tx.Exec(
		`INSERT INTO sites(id,name,name_lower,parent_id,note,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`,
		site.ID, site.Name, strings.ToLower(site.Name), nullableString(site.ParentID), site.Note,
		site.CreatedAt.Unix(), site.UpdatedAt.Unix(),
	); err != nil {
		return nil, err
	}
	if err := writeTopologyAuditSourceTx(tx, time.Unix(now(), 0), "site.add", map[string]any{
		"name": site.Name, "parent": "", "note": site.Note,
	}, source); err != nil {
		return nil, err
	}
	return &site, nil
}

func shareSetupNetworkError(err error) error {
	var validation *TopologyValidationError
	if errors.As(err, &validation) {
		return &SharedStorageValidationError{Err: errors.New(validation.Message)}
	}
	return err
}
