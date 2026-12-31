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

// ensureSharedStorageSetupNetworksTx 确保网络硬盘设备与每台所选服务器的
// 设备有共同网络。已有共同网络则不动；没有时先在这台服务器已加入的物理
// 局域网里找能容纳硬盘地址的一个，只把网络硬盘设备加入那个网络；都找不
// 到时才把双方加入默认局域网。
func (s *Store) ensureSharedStorageSetupNetworksTx(
	tx *sql.Tx, device *models.Device, input SharedStorageSetupInput, source WriteSource,
) error {
	deviceNetworks, err := networkIDsForDeviceTx(tx, device.ID)
	if err != nil {
		return err
	}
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
		candidate, err := shareSetupPhysicalNetworkForAddressTx(tx, server.DeviceID, input.Address)
		if err != nil {
			return err
		}
		if candidate != nil {
			if !networkIDSet(deviceNetworks)[candidate.ID] {
				if _, err := s.addNetworkMembershipTx(tx, device.Name, candidate.Name, input.Address, source); err != nil {
					return shareSetupNetworkError(err)
				}
				deviceNetworks = append(deviceNetworks, candidate.ID)
			}
			continue
		}
		if defaultNetwork == nil {
			defaultNetwork, err = s.ensureDefaultShareSetupNetworkTx(tx, source)
			if err != nil {
				return err
			}
			deviceNetworks, err = networkIDsForDeviceTx(tx, device.ID)
			if err != nil {
				return err
			}
		}
		if !networkIDSet(deviceNetworks)[defaultNetwork.ID] {
			if _, err := s.addNetworkMembershipTx(tx, device.Name, defaultNetwork.Name, input.Address, source); err != nil {
				return shareSetupNetworkError(err)
			}
			deviceNetworks = append(deviceNetworks, defaultNetwork.ID)
		}
		serverDevice, err := deviceByIDTx(tx, server.DeviceID)
		if err != nil {
			return err
		}
		if !networkIDSet(serverNetworks)[defaultNetwork.ID] {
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
		}
	}
	return nil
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
