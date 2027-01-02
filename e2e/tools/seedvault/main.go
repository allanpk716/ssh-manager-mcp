// seedvault 是 Playwright 浏览器测试的造库工具：在指定目录里生成一个可
// 直接打开的单机 vault（两台服务器、一个 profile、一条初始授权），并写好
// 单机角色状态。测试进程用它准备临时加密库，再启动 `sshmgr ui`。
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/paths"
	"ssh-manager-mcp/internal/probeobserve"
	"ssh-manager-mcp/internal/proberesults"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/softwareinventory"
	"ssh-manager-mcp/internal/store"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "用法：seedvault <临时库目录>")
		os.Exit(2)
	}
	if err := seed(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// checkIsolatedEnvironment 是种子工具的自证防线：本工具以独立进程运行，
// 测试进程里「必须显式设置配置根」的保护在这里不生效；隔离环境缺失或指
// 向运行目录之外时立即失败，避免静默读写开发者真实用户目录。
func checkIsolatedEnvironment(dir string) error {
	root := strings.TrimSpace(os.Getenv("SSHMGR_CONFIG_ROOT"))
	if root == "" {
		return errors.New("SSHMGR_CONFIG_ROOT 未设置：种子工具拒绝在未隔离环境运行（浏览器测试必须把全部状态路径指向测试临时目录）")
	}
	resolved, err := paths.UserConfigDir()
	if err != nil {
		return fmt.Errorf("解析配置根失败：%w", err)
	}
	if rel, err := filepath.Rel(dir, resolved); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("配置根 %s 不在运行目录 %s 之内：种子工具拒绝运行", resolved, dir)
	}
	return nil
}

func seed(dir string) error {
	if err := checkIsolatedEnvironment(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	vaultDir := filepath.Join(dir, "ssh-manager")
	if err := os.MkdirAll(vaultDir, 0o700); err != nil {
		return err
	}
	backupDir := filepath.Join(dir, "backups")
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(backupDir, ".ssh-manager-backup-marker"), nil, 0o600); err != nil {
		return err
	}
	passPath := filepath.Join(dir, "backup.pass")
	if err := os.WriteFile(passPath, []byte("browser-test-backup-pass"), 0o600); err != nil {
		return err
	}
	key, err := store.GenerateMasterKey()
	if err != nil {
		return err
	}
	keyPath := filepath.Join(dir, "master.key.plain")
	if err := os.WriteFile(keyPath, key, 0o600); err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(dir, "store.db"), key)
	if err != nil {
		return err
	}
	defer st.Close()
	if strings.TrimSpace(os.Getenv("SSHMGR_E2E_FRESH_ORGANIZE")) == "1" {
		if err := seedFreshOrganize(st); err != nil {
			return err
		}
		return roles.Save(roles.State{Role: roles.RoleStandalone, SetupComplete: true})
	}
	credentialID, err := st.SetCredential(&models.Credential{
		Type: models.CredPassword, Secret: []byte("browser-test-password"),
	})
	if err != nil {
		return err
	}
	device, err := st.AddDevice("工作站", "浏览器测试设备", "")
	if err != nil {
		return err
	}
	webID, err := st.AddServer(&models.Server{
		Name: "web-1", Host: "192.0.2.10", Port: 22, User: "owner", Role: "运维网站",
		DeviceID:   device.ID,
		AuthMethod: models.AuthPassword, CredentialID: credentialID,
	})
	if err != nil {
		return err
	}
	dbID, err := st.AddServer(&models.Server{
		Name: "db-1", Host: "192.0.2.11", Port: 22, User: "owner",
		AuthMethod: models.AuthPassword, CredentialID: credentialID,
	})
	if err != nil {
		return err
	}
	oldID, err := st.AddServerWithCredentials(&models.Server{
		Name: "old-1", Host: "192.0.2.12", Port: 22, User: "owner", Role: "待删除",
	}, &models.Credential{
		Type: models.CredPassword, Secret: []byte("browser-test-old-password"),
	}, nil)
	if err != nil {
		return err
	}
	profileID, err := st.AddProfile("运维")
	if err != nil {
		return err
	}
	if err := st.GrantServers(profileID, []string{webID, oldID}); err != nil {
		return err
	}
	if _, _, err := st.AddCacheToken("laptop-client", profileID); err != nil {
		return err
	}
	if err := st.AddSecretWithEnvironmentName("MATRIX_TOKEN", "浏览器测试机密项", []byte("browser-test-secret-value"), "MATRIX_TOKEN_FILE", store.CLISource()); err != nil {
		return err
	}
	if err := st.AllowSecrets([]string{"MATRIX_TOKEN"}, []string{"db-1"}, store.CLISource()); err != nil {
		return err
	}
	if strings.TrimSpace(os.Getenv("SSHMGR_E2E_CLIENTS")) == "1" {
		databaseProfileID, err := st.AddProfile("数据库")
		if err != nil {
			return err
		}
		if err := st.GrantServers(databaseProfileID, []string{dbID}); err != nil {
			return err
		}
		if err := st.AddSecret("WEB_TOKEN", "网站浏览器测试机密项", []byte("browser-test-web-secret"), store.CLISource()); err != nil {
			return err
		}
		if err := st.AllowSecrets([]string{"WEB_TOKEN"}, []string{"web-1"}, store.CLISource()); err != nil {
			return err
		}
	}
	if strings.TrimSpace(os.Getenv("SSHMGR_E2E_SHARES")) == "1" {
		if _, err := st.AddServerWithCredentialsToDevice(&models.Server{
			Name: "share-db", Host: "192.0.2.13", Port: 22, User: "owner", ShellType: models.ShellPOSIX,
		}, &models.Credential{Type: models.CredPassword, Secret: []byte("browser-test-share-db-password")}, nil, "工作站"); err != nil {
			return err
		}
		if err := st.AddSecret("SHARE_MOUNT_PASSWORD", "共享存储挂载密码", []byte("share-mount-password-value"), store.CLISource()); err != nil {
			return err
		}
		if err := st.AllowSecrets([]string{"SHARE_MOUNT_PASSWORD"}, []string{"web-1"}, store.CLISource()); err != nil {
			return err
		}
		if _, err := st.AddSharedStorage(store.SharedStorageInput{
			Name: "datasets", Note: "浏览器测试用的数据集共享", Device: "工作站", User: "browser-mount-user",
			PasswordSecret: "SHARE_MOUNT_PASSWORD", Drive: "X",
			Directories: []models.SharedStorageDirectory{{Purpose: "临时数据", Path: "tmp"}},
		}, store.CLISource()); err != nil {
			return err
		}
	}
	if strings.TrimSpace(os.Getenv("SSHMGR_E2E_SOFTWARE_INVENTORY")) == "1" {
		if err := seedSoftwareInventoryViews(st, credentialID, webID); err != nil {
			return err
		}
		if strings.TrimSpace(os.Getenv("SSHMGR_E2E_SOFTWARE_INVENTORY_CLIENT_COLLECTOR")) == "1" {
			if err := assignAllSoftwareInventoryCollectorsToClient(st, profileID); err != nil {
				return err
			}
		}
	} else if err := st.ReplaceSoftwareObservedItems("工作站", store.SoftwareObservedWrite{
		Items: []models.SoftwareObservedItem{
			{Category: models.SoftwareCategoryOperatingSystem, Name: "Ubuntu", Version: "24.04.1 LTS"},
			{Category: models.SoftwareCategorySystemPackage, Name: "base-files", Version: "13.5ubuntu3"},
			{Category: models.SoftwareCategorySystemPackage, Name: "zlib1g", Version: "1:1.3.dfsg-3.1ubuntu1"},
			{
				Category: models.SoftwareCategoryServiceProgram, Name: "nginx", Version: "1.24.0-2ubuntu7",
				ListeningPorts: []models.SoftwareListeningPort{{
					Address: "0.0.0.0", Port: 80, Protocol: "tcp",
					Exposure: models.SoftwareExposureAllAddresses,
				}},
			},
			{
				StableKey: "unidentified-8443", Category: models.SoftwareCategoryUnidentified,
				Name: "unknown-gateway", ProcessName: "gateway", ExecutablePath: "/opt/gateway/gateway",
				ListeningPorts: []models.SoftwareListeningPort{{
					Address: "0.0.0.0", Port: 8443, Protocol: "tcp",
					Exposure: models.SoftwareExposureAllAddresses,
				}},
			},
		},
		ServerID: webID, CommandSetVersion: softwareinventory.POSIXCommandSetVersion, SystemType: "ubuntu",
	}, store.CLISource()); err != nil {
		return err
	}
	if _, err := softwareinventory.New(st).SubmitDeclarationDrafts([]models.SoftwareDeclarationDraft{{
		SoftwareDeclaration: models.SoftwareDeclaration{
			Device: "工作站", Category: models.SoftwareCategoryServiceProgram,
			Name: "业务网关", Version: "2.1.0",
		},
	}}, softwareinventory.AllDevicesVisible(), softwareinventory.AgentSource()); err != nil {
		return err
	}
	for i := 0; i < 120; i++ {
		if err := st.WriteAudit(store.AuditRow{
			TS: time.Now().Add(-time.Duration(i) * time.Minute), Action: "e2e.audit",
			Command: fmt.Sprintf("浏览器测试审计记录 %d", i+1), Status: "ok",
			Source: store.AuditSourceCLI,
		}); err != nil {
			return err
		}
	}
	if err := st.WriteAudit(store.AuditRow{
		TS: time.Now(), Action: "exec-confirm-required", Command: "systemctl restart nginx",
		Status: "NO-REBOOT", Source: store.AuditSourceAgent,
	}); err != nil {
		return err
	}
	role := roles.RoleStandalone
	if os.Getenv("SSHMGR_E2E_ROLE") == "server" {
		role = roles.RoleServer
		if err := writeBrowserTestCertificate(dir); err != nil {
			return err
		}
		if _, err := st.SetWebAdminPasswordWithAudit(
			[]byte(os.Getenv("SSHMGR_E2E_ADMIN_PASSWORD")),
			store.AuditRow{Action: "admin.password_set", Status: "ok", Source: store.AuditSourceCLI},
		); err != nil {
			return err
		}
		if port := strings.TrimSpace(os.Getenv("SSHMGR_E2E_WEB_PORT")); port != "" {
			if err := st.SetSetting("serve.ui_port", port); err != nil {
				return err
			}
			if err := st.SetSetting("serve.ui_listen", "127.0.0.1"); err != nil {
				return err
			}
		}
	}
	// seedTopology 里的探测结果位置按部署角色解析。必须先写角色状态，再
	// 写探测结果；否则新机器上会因角色未初始化而静默跳过。
	if err := roles.Save(roles.State{Role: role, SetupComplete: true}); err != nil {
		return err
	}
	if err := seedTopology(st); err != nil {
		return err
	}
	if err := seedConnectionTestTarget(st); err != nil {
		return err
	}
	return seedBatchConnectionTargets(st)
}

// seedFreshOrganize 为「全新数据点一次自动整理」浏览器用例准备 4 台可登
// 录服务器：没有地点、没有网络，也没有本机设备设定。
func seedFreshOrganize(st *store.Store) error {
	ports := strings.Split(strings.TrimSpace(os.Getenv("SSHMGR_E2E_FRESH_PORTS")), ",")
	keys := strings.Split(strings.TrimSpace(os.Getenv("SSHMGR_E2E_FRESH_KEYS")), ",")
	if len(ports) != 4 || len(keys) != 4 {
		return fmt.Errorf("全新自动整理种子需要 4 个端口和 4 个私钥路径，实际端口 %d 个、私钥 %d 个", len(ports), len(keys))
	}
	for index := 0; index < 4; index++ {
		port, err := strconv.Atoi(strings.TrimSpace(ports[index]))
		if err != nil {
			return fmt.Errorf("全新自动整理种子端口不是数字：%w", err)
		}
		key, err := os.ReadFile(strings.TrimSpace(keys[index]))
		if err != nil {
			return fmt.Errorf("读取全新自动整理种子私钥失败：%w", err)
		}
		deviceName := fmt.Sprintf("机器 %d", index+1)
		if _, err := st.AddDevice(deviceName, "全新数据自动整理测试", ""); err != nil {
			return err
		}
		if _, err := st.AddServerWithCredentialsToDevice(&models.Server{
			Name: fmt.Sprintf("server-%d", index+1), Host: "127.0.0.1", Port: port,
			User: "owner", ShellType: models.ShellPOSIX,
		}, &models.Credential{Type: models.CredPrivateKey, Secret: key}, nil, deviceName); err != nil {
			return err
		}
	}
	return nil
}

// seedSoftwareInventoryViews 给设备优先界面测试种入多地点、物理与虚拟网
// 络、多版本软件和四种采集状态。默认种子仍保持精简，避免影响其它浏览器
// 用例的设备数量断言。
func seedSoftwareInventoryViews(st *store.Store, credentialID, workstationServerID string) error {
	// build-1 故意不在 laptop-client 绑定的 profile 授权里，供设备详情
	// 高级区测试采集执行者登记的校验错误提示。
	if _, err := st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "build-1", Host: "192.0.2.14", Port: 22, User: "owner",
		AuthMethod: models.AuthPassword, CredentialID: credentialID,
	}, nil, nil, "工作站"); err != nil {
		return err
	}
	for _, site := range []struct{ name, parent string }{
		{name: "公司"},
		{name: "总部机房", parent: "公司"},
		{name: "分部机房"},
	} {
		if _, err := st.AddSiteWithParent(site.name, "", site.parent); err != nil {
			return err
		}
	}
	for _, network := range []models.Network{
		{Name: "总部物理局域网", Type: models.NetworkPhysical, SiteName: "公司"},
		{Name: "跨地点虚拟局域网", Type: models.NetworkVirtual},
		{Name: "分部物理局域网", Type: models.NetworkPhysical, SiteName: "分部机房"},
	} {
		if _, err := st.AddNetwork(network); err != nil {
			return err
		}
	}
	if _, err := st.EditDevice("工作站", store.DeviceChanges{Site: &[]string{"总部机房"}[0]}); err != nil {
		return err
	}
	if _, err := st.AddNetworkMembership("工作站", "总部物理局域网", "192.0.2.10"); err != nil {
		return err
	}
	serverIDs := map[string]string{"工作站": workstationServerID}
	for _, device := range []struct{ name, site, network, host string }{
		{name: "虚拟网设备", site: "公司", network: "跨地点虚拟局域网", host: "192.0.2.21"},
		{name: "分部过期设备", site: "分部机房", network: "分部物理局域网", host: "192.0.2.22"},
		{name: "分部失败设备", site: "分部机房", network: "分部物理局域网", host: "192.0.2.23"},
	} {
		if _, err := st.AddDeviceAtSite(device.name, "软件清单浏览器测试设备", "", device.site); err != nil {
			return err
		}
		if _, err := st.AddNetworkMembership(device.name, device.network, device.host); err != nil {
			return err
		}
		added, err := st.AddServerWithCredentialsToDevice(&models.Server{
			Name: device.name + "-ssh", Host: device.host, Port: 22, User: "owner",
			AuthMethod: models.AuthPassword, CredentialID: credentialID,
		}, nil, nil, device.name)
		if err != nil {
			return err
		}
		serverIDs[device.name] = added.ServerID
	}
	if _, err := st.AddDeviceAtSite("不受管存储", "没有服务器条目的设备", "", "分部机房"); err != nil {
		return err
	}

	now := time.Now()
	seed := func(device string, collectedAt time.Time, items []models.SoftwareObservedItem) error {
		st.NowFn = func() time.Time { return collectedAt }
		return st.ReplaceSoftwareObservedItems(device, store.SoftwareObservedWrite{
			Items: items, ServerID: serverIDs[device],
			CommandSetVersion: softwareinventory.POSIXCommandSetVersion, SystemType: "ubuntu",
		}, store.CLISource())
	}
	baseItems := []models.SoftwareObservedItem{
		{Category: models.SoftwareCategoryOperatingSystem, Name: "Ubuntu", Version: "24.04.1 LTS"},
		{Category: models.SoftwareCategoryDriverFirmware, Name: "Linux 内核", Version: "6.8.0-49-generic"},
	}
	if err := seed("工作站", now.Add(-10*time.Hour), append(append([]models.SoftwareObservedItem{}, baseItems...),
		models.SoftwareObservedItem{
			Category: models.SoftwareCategoryServiceProgram, Name: "nginx", Version: "1.24.0-2ubuntu7",
			ListeningPorts: []models.SoftwareListeningPort{{
				Address: "0.0.0.0", Port: 80, Protocol: "tcp", Exposure: models.SoftwareExposureAllAddresses,
			}},
		},
		models.SoftwareObservedItem{Category: models.SoftwareCategoryContainerImage, Name: "postgres", Version: "16.4"},
		models.SoftwareObservedItem{Category: models.SoftwareCategoryDriverFirmware, Name: "NVIDIA 显卡驱动", Version: "550.120"},
		models.SoftwareObservedItem{
			Category: models.SoftwareCategoryUnidentified, Name: "unknown-gateway", ProcessName: "gateway",
			ExecutablePath: "/opt/gateway/gateway", ListeningPorts: []models.SoftwareListeningPort{{
				Address: "0.0.0.0", Port: 8443, Protocol: "tcp", Exposure: models.SoftwareExposureAllAddresses,
			}},
		},
		models.SoftwareObservedItem{Category: models.SoftwareCategorySystemPackage, Name: "openssl", Version: "3.0.2-0ubuntu1.18"},
		models.SoftwareObservedItem{Category: models.SoftwareCategorySystemPackage, Name: "openssl-library", Version: "3.0.2-0ubuntu1.18"},
		models.SoftwareObservedItem{Category: models.SoftwareCategorySystemPackage, Name: "libc6", Version: "2.39-0ubuntu8.3"},
		models.SoftwareObservedItem{Category: models.SoftwareCategorySystemPackage, Name: "xz-utils", Version: "5.4.1-0ubuntu2"},
	)); err != nil {
		return err
	}
	if err := seed("虚拟网设备", now.Add(-10*time.Hour), append(append([]models.SoftwareObservedItem{}, baseItems...),
		models.SoftwareObservedItem{Category: models.SoftwareCategoryServiceProgram, Name: "OpenSSL", Version: "3.0.2"},
		models.SoftwareObservedItem{Category: models.SoftwareCategorySystemPackage, Name: "openssl-library", Version: "3.0.2"},
	)); err != nil {
		return err
	}
	if err := seed("分部过期设备", now.Add(-9*24*time.Hour), append(append([]models.SoftwareObservedItem{}, baseItems...),
		models.SoftwareObservedItem{Category: models.SoftwareCategorySystemPackage, Name: "openssl", Version: "3.0.2-0ubuntu1.18"},
	)); err != nil {
		return err
	}
	if err := seed("分部失败设备", now.Add(-9*24*time.Hour), baseItems); err != nil {
		return err
	}
	st.NowFn = func() time.Time { return now.Add(-time.Hour) }
	err := st.RecordSoftwareCollectionFailure(
		"分部失败设备", "连接超时，端口不通", serverIDs["分部失败设备"], false, store.CLISource(),
	)
	st.NowFn = nil
	return err
}

// assignAllSoftwareInventoryCollectorsToClient 把浏览器测试库里全部受管设备
// 的采集执行者登记给 laptop-client。全局立即采集因此只登记客户端分派，
// 不会拨号到种子数据里的不可达地址。
func assignAllSoftwareInventoryCollectorsToClient(st *store.Store, profileID string) error {
	statuses, err := st.SoftwareCollectionStatuses("")
	if err != nil {
		return err
	}
	serverIDs := make([]string, 0)
	for _, status := range statuses {
		if !status.Managed {
			continue
		}
		servers, err := st.FullServersForDevice(status.DeviceName)
		if err != nil {
			return err
		}
		for _, server := range servers {
			serverIDs = append(serverIDs, server.ID)
		}
	}
	if len(serverIDs) > 0 {
		if err := st.GrantServers(profileID, serverIDs); err != nil {
			return err
		}
	}
	for _, status := range statuses {
		if !status.Managed {
			continue
		}
		if err := st.SetSoftwareCollectionCollector(
			status.DeviceName, "laptop-client", "", store.CLISource(),
		); err != nil {
			return err
		}
	}
	return nil
}

// writeBrowserTestCertificate 给权威端浏览器测试生成一张 P-256 椭圆曲线
// 自签名证书。正式 serve 的自动证书使用 Ed25519 签名算法供客户端钉死指
// 纹；这份测试证书只让 Chromium 能完成临时权威端页面的传输层安全握手。
func writeBrowserTestCertificate(dir string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "sshmgr browser test"},
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
	}
	certificate, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		return err
	}
	certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate})
	if err := os.WriteFile(filepath.Join(dir, "browser-test-cert.pem"), certificatePEM, 0o600); err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return os.WriteFile(filepath.Join(dir, "browser-test-key.pem"), keyPEM, 0o600)
}

// seedTopology 为网络拓扑浏览器测试补充拓扑数据。只在设置
// SSHMGR_E2E_TOPOLOGY 时启用，避免改变其它用例看到的列表与详情。
func seedTopology(st *store.Store) error {
	if strings.TrimSpace(os.Getenv("SSHMGR_E2E_TOPOLOGY")) != "1" {
		return nil
	}
	if _, err := st.AddSite("家A", "物理场所"); err != nil {
		return err
	}
	if _, err := st.AddSite("机房", ""); err != nil {
		return err
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "家A局域网", Type: models.NetworkPhysical, SiteName: "家A", Note: "家里的网络",
		NetworkRange: "192.168.1.0/24", BandwidthMbps: 1000, Metered: true,
	}); err != nil {
		return err
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "机房局域网", Type: models.NetworkPhysical, SiteName: "机房",
	}); err != nil {
		return err
	}
	if _, err := st.AddNetwork(models.Network{Name: "虚拟网", Type: models.NetworkVirtual, Note: "跨站点"}); err != nil {
		return err
	}
	if _, err := st.AddNetwork(models.Network{Name: "虚拟网B", Type: models.NetworkVirtual}); err != nil {
		return err
	}
	if strings.TrimSpace(os.Getenv("SSHMGR_E2E_ADDRESS_RANGE_HINT")) == "1" {
		if _, err := st.AddNetwork(models.Network{
			Name: "家A-办公网", Type: models.NetworkPhysical, SiteName: "家A",
			NetworkRange: "192.168.100.0/24",
		}); err != nil {
			return err
		}
		if _, err := st.AddNetwork(models.Network{
			Name: "机房同网段", Type: models.NetworkPhysical, SiteName: "机房",
			NetworkRange: "192.168.100.0/24",
		}); err != nil {
			return err
		}
		hintDevice, err := st.AddDeviceAtSite("网段提示机器", "网段提示浏览器测试设备", "", "家A")
		if err != nil {
			return err
		}
		if _, err := st.AddServer(&models.Server{
			Name: "subnet-hint", Host: "192.168.100.41", Port: 22, User: "owner",
			DeviceID: hintDevice.ID,
		}); err != nil {
			return err
		}
	}
	if strings.TrimSpace(os.Getenv("SSHMGR_E2E_SERVER_FILTERS")) == "1" {
		if err := seedServerFilterTopology(st); err != nil {
			return err
		}
	}
	if strings.TrimSpace(os.Getenv("SSHMGR_E2E_SERVER_BATCH_LOCATION")) == "1" {
		if err := seedServerBatchLocationTopology(st); err != nil {
			return err
		}
	}
	if strings.TrimSpace(os.Getenv("SSHMGR_E2E_TOPOLOGY_EMPTY_GROUPS")) == "1" {
		if _, err := st.AddNetwork(models.Network{
			Name: "家A备用局域网", Type: models.NetworkPhysical, SiteName: "家A",
		}); err != nil {
			return err
		}
		if _, err := st.AddNetwork(models.Network{
			Name: "家A隔离局域网", Type: models.NetworkPhysical, SiteName: "家A",
		}); err != nil {
			return err
		}
		if _, err := st.AddNetwork(models.Network{Name: "空虚拟网A", Type: models.NetworkVirtual}); err != nil {
			return err
		}
		if _, err := st.AddNetwork(models.Network{Name: "空虚拟网B", Type: models.NetworkVirtual}); err != nil {
			return err
		}
		if _, err := st.AddSite("空办公室", ""); err != nil {
			return err
		}
		if _, err := st.AddSite("空仓库", ""); err != nil {
			return err
		}
	}
	if _, err := st.MoveServerToDevice("db-1", "工作站"); err != nil {
		return err
	}
	// db-1 是 web-1 在同一台机器上的另一个账号：给它预置显示说明与最近一
	// 次连接测试结果，供服务器详情的同机账号卡片浏览器测试断言。
	if db, err := st.GetServerByName("db-1"); err == nil && db != nil {
		db.Description = "每晚备份任务使用"
		if err := st.UpdateServer(db); err != nil {
			return err
		}
		if err := st.SaveServerConnectionTestResult(db.ID, models.ServerConnectionTestResult{
			CompletedAt: time.Now().Add(-2 * time.Hour), Succeeded: true,
			SuccessAddress: "192.0.2.11", SuccessNetworkName: "家A局域网",
			Duration: 45 * time.Millisecond,
		}); err != nil {
			return err
		}
	}
	if _, err := st.AddNetworkMembership("工作站", "家A局域网", "192.168.1.20"); err != nil {
		return err
	}
	if _, err := st.AddNetworkMembership("工作站", "虚拟网", "100.64.0.20"); err != nil {
		return err
	}
	if _, err := st.AddNetworkMembership("工作站", "虚拟网B", "100.65.0.20"); err != nil {
		return err
	}
	if _, err := st.AddDevice("NAS", "照片与备份", ""); err != nil {
		return err
	}
	if _, err := st.AddNetworkMembership("NAS", "家A局域网", "192.168.1.30"); err != nil {
		return err
	}
	if _, err := st.AddNetworkMembership("NAS", "虚拟网", "100.64.0.30"); err != nil {
		return err
	}
	if _, err := st.AddDevice("机房机器", "", ""); err != nil {
		return err
	}
	if _, err := st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "gpu-1", Host: "203.0.113.5", Port: 22, User: "deploy",
	}, &models.Credential{Type: models.CredPassword, Secret: []byte("browser-test-password")}, nil, "机房机器"); err != nil {
		return err
	}
	if _, err := st.AddNetworkMembership("机房机器", "机房局域网", "10.0.0.5"); err != nil {
		return err
	}
	if _, err := st.AddDevice("笔记本", "", "laptop-client"); err != nil {
		return err
	}
	if _, err := st.AddNetworkMembership("笔记本", "虚拟网", "100.64.0.9"); err != nil {
		return err
	}
	if _, err := st.AddDevice("探测机", "浏览器测试探测目标", ""); err != nil {
		return err
	}
	if _, err := st.AddNetworkMembership("探测机", "家A局域网", "127.0.0.1"); err != nil {
		return err
	}
	if _, err := st.AddNetworkMembership("探测机", "虚拟网", "127.0.0.2"); err != nil {
		return err
	}
	if port := strings.TrimSpace(os.Getenv("SSHMGR_E2E_PROBE_PORT")); port != "" {
		probePort, err := strconv.Atoi(port)
		if err != nil {
			return fmt.Errorf("SSHMGR_E2E_PROBE_PORT 不是端口号：%w", err)
		}
		if _, err := st.AddServerWithCredentialsToDevice(&models.Server{
			Name: "probe-target", Host: "127.0.0.1", Port: probePort, User: "owner",
		}, &models.Credential{Type: models.CredPassword, Secret: []byte("browser-test-password")}, nil, "探测机"); err != nil {
			return err
		}
	}
	if err := seedOrganizeMachine(st); err != nil {
		return err
	}
	if err := st.AddSecretWithEnvironmentName("NAS_PASSWORD", "NAS 登录密码", []byte("nas-login-secret"), "", store.CLISource()); err != nil {
		return err
	}
	if _, err := st.AddSharedStorage(store.SharedStorageInput{
		Name: "家NAS共享", Note: "家里 NAS 的照片备份", Device: "NAS", User: "backup", PasswordSecret: "NAS_PASSWORD", Drive: "N",
		Directories: []models.SharedStorageDirectory{{Purpose: "照片", Path: "photos"}},
	}, store.CLISource()); err != nil {
		return err
	}
	workstation, err := st.GetDevice("工作站")
	if err != nil {
		return err
	}
	if err := roles.SetLocalDeviceID(workstation.ID); err != nil {
		return err
	}
	return seedProbeResults(st, workstation.ID)
}

// seedOrganizeMachine 在环境变量给出测试 SSH 服务端口与私钥路径时，登记
// 一台可用私钥登录的「整理机」，供机器地图自动整理的浏览器测试识别网络
// 地址。
func seedOrganizeMachine(st *store.Store) error {
	port := strings.TrimSpace(os.Getenv("SSHMGR_E2E_ORGANIZE_PORT"))
	keyPath := strings.TrimSpace(os.Getenv("SSHMGR_E2E_ORGANIZE_KEY_PATH"))
	if port == "" || keyPath == "" {
		return nil
	}
	organizePort, err := strconv.Atoi(port)
	if err != nil {
		return fmt.Errorf("SSHMGR_E2E_ORGANIZE_PORT 不是端口号：%w", err)
	}
	key, err := os.ReadFile(keyPath)
	if err != nil {
		return fmt.Errorf("读取整理机私钥失败：%w", err)
	}
	if _, err := st.AddDeviceAtSite("整理机", "自动整理浏览器测试机器", "", "家A"); err != nil {
		return err
	}
	_, err = st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "organize-target", Host: "127.0.0.1", Port: organizePort, User: "owner",
		ShellType: models.ShellPOSIX,
	}, &models.Credential{Type: models.CredPrivateKey, Secret: key}, nil, "整理机")
	if err != nil {
		return err
	}
	if strings.TrimSpace(os.Getenv("SSHMGR_E2E_ORGANIZE_CONFLICT")) == "1" {
		if _, err := st.AddNetwork(models.Network{
			Name: "整理测试局域网", Type: models.NetworkPhysical, SiteName: "机房",
			NetworkRange: "192.168.77.0/24",
		}); err != nil {
			return err
		}
		if _, err := st.AddDeviceAtSite("占位机", "自动整理地址冲突测试", "", "机房"); err != nil {
			return err
		}
		if _, err := st.AddNetworkMembership("占位机", "整理测试局域网", "192.168.77.5"); err != nil {
			return err
		}
	}
	if strings.TrimSpace(os.Getenv("SSHMGR_E2E_ORGANIZE_LINK")) == "1" {
		if _, err := st.AddNetwork(models.Network{
			Name: "家A测试局域网", Type: models.NetworkPhysical, SiteName: "家A",
			NetworkRange: "192.168.77.0/24",
		}); err != nil {
			return err
		}
		if _, err := st.AddNetworkMembership("整理机", "家A测试局域网", "192.168.77.5"); err != nil {
			return err
		}
	}
	return nil
}

// seedServerFilterTopology 为服务器列表筛选浏览器用例准备多级地点、未登记
// 地点与两类网络的成员数据；只在显式设置开关时改变种子库。
func seedServerFilterTopology(st *store.Store) error {
	company, err := st.AddSite("公司", "服务器筛选测试总部")
	if err != nil {
		return err
	}
	factory, err := st.AddSiteWithParent("一厂区", "", company.Name)
	if err != nil {
		return err
	}
	if _, err := st.AddSiteWithParent("3 号楼", "", factory.Name); err != nil {
		return err
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "公司办公局域网", Type: models.NetworkPhysical, SiteName: company.Name,
		NetworkRange: "10.20.0.0/16",
	}); err != nil {
		return err
	}
	if _, err := st.AddNetwork(models.Network{Name: "跨地点虚拟局域网", Type: models.NetworkVirtual}); err != nil {
		return err
	}
	devices := []struct {
		name       string
		site       string
		serverName string
		host       string
		network    string
	}{
		{name: "公司总部机器", site: company.Name, serverName: "company-root", host: "10.20.0.10", network: "公司办公局域网"},
		{name: "一厂区机器", site: factory.Name, serverName: "factory-web", host: "10.20.1.10", network: "公司办公局域网"},
		{name: "三号楼机器", site: "公司 / 一厂区 / 3 号楼", serverName: "building-db", host: "10.20.2.10", network: "跨地点虚拟局域网"},
		{name: "未登记地点机器", site: "", serverName: "missing-site", host: "10.20.3.10", network: "公司办公局域网"},
	}
	for _, item := range devices {
		if _, err := st.AddDeviceAtSite(item.name, "服务器筛选浏览器测试设备", "", item.site); err != nil {
			return err
		}
		if _, err := st.AddServerWithCredentialsToDevice(&models.Server{
			Name: item.serverName, Host: item.host, Port: 22, User: "owner", ShellType: models.ShellPOSIX,
		}, &models.Credential{Type: models.CredPassword, Secret: []byte("browser-test-password")}, nil, item.name); err != nil {
			return err
		}
		if _, err := st.AddNetworkMembership(item.name, item.network, item.host); err != nil {
			return err
		}
	}
	if _, err := st.AddDeviceAtSite("家里备用机器", "服务器筛选浏览器测试设备", "", "家A"); err != nil {
		return err
	}
	if _, err := st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "home-machine", Host: "192.168.1.21", Port: 22, User: "owner", ShellType: models.ShellPOSIX,
	}, &models.Credential{Type: models.CredPassword, Secret: []byte("browser-test-password")}, nil, "家里备用机器"); err != nil {
		return err
	}
	_, err = st.AddServerWithCredentials(&models.Server{
		Name: "no-device", Host: "203.0.113.20", Port: 22, User: "owner", ShellType: models.ShellPOSIX,
	}, &models.Credential{Type: models.CredPassword, Secret: []byte("browser-test-password")}, nil)
	return err
}

// seedServerBatchLocationTopology 为服务器列表批量设置地点浏览器用例准备
// 数据：一台机器上的三个服务器条目、未登记地点的机器与未关联机器的服
// 务器条目；只在显式设置开关时改变种子库。
func seedServerBatchLocationTopology(st *store.Store) error {
	park, err := st.AddSite("园区A", "批量设置地点浏览器测试")
	if err != nil {
		return err
	}
	if _, err := st.AddSiteWithParent("一号机房", "", park.Name); err != nil {
		return err
	}
	if _, err := st.AddDeviceAtSite("批量机器甲", "批量设置地点浏览器测试设备", "", park.Name); err != nil {
		return err
	}
	if _, err := st.AddDeviceAtSite("批量机器乙", "批量设置地点浏览器测试设备", "", ""); err != nil {
		return err
	}
	devices := []struct {
		device string
		name   string
		host   string
	}{
		{device: "批量机器甲", name: "batch-a-web", host: "10.30.0.11"},
		{device: "批量机器甲", name: "batch-a-db", host: "10.30.0.12"},
		{device: "批量机器甲", name: "batch-a-extra", host: "10.30.0.13"},
		{device: "批量机器乙", name: "batch-b-tool", host: "10.30.0.21"},
	}
	for _, item := range devices {
		if _, err := st.AddServerWithCredentialsToDevice(&models.Server{
			Name: item.name, Host: item.host, Port: 22, User: "owner", ShellType: models.ShellPOSIX,
		}, &models.Credential{Type: models.CredPassword, Secret: []byte("browser-test-password")}, nil, item.device); err != nil {
			return err
		}
	}
	// 用不生成所属设备的直接插入形态造「未关联机器」条目；其余条目都会
	// 自动登记设备，覆盖不了这条分支。
	credentialID, err := st.SetCredential(&models.Credential{
		Type: models.CredPassword, Secret: []byte("browser-test-password"),
	})
	if err != nil {
		return err
	}
	_, err = st.AddServer(&models.Server{
		Name: "batch-no-device", Host: "10.30.0.99", Port: 22, User: "owner", ShellType: models.ShellPOSIX,
		AuthMethod: models.AuthPassword, CredentialID: credentialID,
	})
	return err
}

// seedConnectionTestTarget 为服务器详情的连接测试浏览器用例准备专用条
// 目。它在两个物理局域网里各登记一个本机回环地址，让端口不通与超时用例
// 都能覆盖多候选地址；实际端口由测试进程通过环境变量提供。
func seedConnectionTestTarget(st *store.Store) error {
	if strings.TrimSpace(os.Getenv("SSHMGR_E2E_TOPOLOGY")) != "1" {
		return nil
	}
	portText := strings.TrimSpace(os.Getenv("SSHMGR_E2E_CONNECTION_TEST_PORT"))
	if portText == "" {
		return nil
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return fmt.Errorf("SSHMGR_E2E_CONNECTION_TEST_PORT 不是端口号：%w", err)
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "连接测试局域网", Type: models.NetworkPhysical, SiteName: "机房",
	}); err != nil {
		return err
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "连接测试备用局域网", Type: models.NetworkPhysical, SiteName: "机房",
	}); err != nil {
		return err
	}
	if _, err := st.AddNetworkMembership("工作站", "连接测试局域网", "127.0.0.3"); err != nil {
		return err
	}
	if _, err := st.AddNetworkMembership("工作站", "连接测试备用局域网", "127.0.0.4"); err != nil {
		return err
	}
	target, err := st.AddDevice("连接测试目标", "服务器详情浏览器测试目标", "")
	if err != nil {
		return err
	}
	for _, membership := range []struct {
		network string
		address string
	}{{"连接测试局域网", "127.0.0.1"}, {"连接测试备用局域网", "127.0.0.2"}} {
		if _, err := st.AddNetworkMembership(target.Name, membership.network, membership.address); err != nil {
			return err
		}
	}
	if _, err := st.AddNetwork(models.Network{
		Name: "共享连通局域网", Type: models.NetworkPhysical, SiteName: "机房",
	}); err != nil {
		return err
	}
	if _, err := st.AddNetworkMembership(target.Name, "共享连通局域网", "127.0.0.6"); err != nil {
		return err
	}
	if _, err := st.AddDevice("共享连通网络硬盘", "共享存储连通检查目标", ""); err != nil {
		return err
	}
	if _, err := st.AddNetworkMembership("共享连通网络硬盘", "共享连通局域网", "127.0.0.5"); err != nil {
		return err
	}
	_, err = st.AddServerWithCredentialsToDevice(&models.Server{
		Name: "connection-target", Host: "127.0.0.1", Port: port, User: "owner",
		ShellType: models.ShellPOSIX,
	}, &models.Credential{Type: models.CredPassword, Secret: []byte("browser-test-password")}, nil, target.Name)
	return err
}

// seedBatchConnectionTargets 为批量连接测试浏览器用例准备三台服务器条
// 目。实际端口由测试进程通过环境变量提供；第一台指向可完成真实登录的
// SSH 测试服务，后两台指向必然失败的端口，让一次批量测试得到各自不同
// 的结果。
func seedBatchConnectionTargets(st *store.Store) error {
	portsText := strings.TrimSpace(os.Getenv("SSHMGR_E2E_BATCH_CONNECTION_PORTS"))
	if portsText == "" {
		return nil
	}
	parts := strings.Split(portsText, ",")
	ports := make([]int, 0, len(parts))
	for _, part := range parts {
		port, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil {
			return fmt.Errorf("SSHMGR_E2E_BATCH_CONNECTION_PORTS 不是端口号列表：%w", err)
		}
		ports = append(ports, port)
	}
	if len(ports) != 3 {
		return fmt.Errorf("SSHMGR_E2E_BATCH_CONNECTION_PORTS 需要 3 个端口号（1 台可连、2 台不可连），实际 %d 个", len(ports))
	}
	if _, err := st.AddDevice("批量连接测试机", "批量连接测试浏览器目标", ""); err != nil {
		return err
	}
	for index, port := range ports {
		name := fmt.Sprintf("batch-connection-%d", index+1)
		if _, err := st.AddServerWithCredentialsToDevice(&models.Server{
			Name: name, Host: "127.0.0.1", Port: port, User: "owner", ShellType: models.ShellPOSIX,
		}, &models.Credential{Type: models.CredPassword, Secret: []byte("browser-test-password")}, nil, "批量连接测试机"); err != nil {
			return err
		}
	}
	return nil
}

// seedProbeResults 为浏览器测试写一份本机起点的本地探测结果：NAS 家A局域
// 网成功、虚拟局域网超时；其余设备留空，用于呈现未探测与无共同网络。
func seedProbeResults(st *store.Store, originDeviceID string) error {
	if strings.TrimSpace(os.Getenv("SSHMGR_E2E_TOPOLOGY")) != "1" {
		return nil
	}
	nas, err := st.GetDevice("NAS")
	if err != nil {
		return err
	}
	path, ok, err := probeobserve.PathFor("")
	if err != nil || !ok {
		return err
	}
	results := proberesults.NewFileProbeResults(path)
	observedAt := time.Now().Add(-10 * time.Second)
	for _, observation := range []proberesults.Observation{
		{
			OriginDeviceID: originDeviceID, TargetDeviceID: nas.ID, Network: "家A局域网",
			Address: "192.168.1.30", Port: 22, OK: true, Duration: 3 * time.Millisecond,
			ObservedAt: observedAt, Source: proberesults.SourceProbe,
		},
		{
			OriginDeviceID: originDeviceID, TargetDeviceID: nas.ID, Network: "虚拟网",
			Address: "100.64.0.30", Port: 22, Category: models.ProbeErrorTimeout,
			Duration: 1500 * time.Millisecond, ObservedAt: observedAt, Source: proberesults.SourceProbe,
		},
	} {
		if err := results.Record(observation); err != nil {
			return err
		}
	}
	return nil
}
