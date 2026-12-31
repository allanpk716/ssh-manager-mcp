package cli

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"ssh-manager-mcp/internal/access"
	"ssh-manager-mcp/internal/buildinfo"
	"ssh-manager-mcp/internal/clientops"
	"ssh-manager-mcp/internal/machineinit"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/ops"
	"ssh-manager-mcp/internal/secretmanage"
	"ssh-manager-mcp/internal/servermanage"
	"ssh-manager-mcp/internal/softwareinventory"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/updater"
	"ssh-manager-mcp/internal/webui"
	"ssh-manager-mcp/internal/webuiaccess"
	"ssh-manager-mcp/internal/webuiops"
	"ssh-manager-mcp/internal/webuisecrets"
	"ssh-manager-mcp/internal/webuiservers"
	"ssh-manager-mcp/internal/webuisoftwareinventory"
)

// standaloneMachineInitializer 把 Web UI 的中心机探测接到初始化模块；Web UI
// 包只看到窄接口，不写角色文件，也不创建数据。
type standaloneMachineInitializer struct{}

func (standaloneMachineInitializer) ProbeServeWebUI() (webui.ServeWebUIProbe, error) {
	state, err := machineinit.ProbeServeWebUI()
	if err != nil {
		return webui.ServeWebUIProbe{}, err
	}
	return webui.ServeWebUIProbe{
		Port: state.Port, Addresses: state.Addresses, AddressesKnown: state.Known,
		NeedsManualListen: state.NeedsManualListen, Running: state.Running,
	}, nil
}

// standaloneUIServerSource 是单机角色的 Web UI 服务器列表来源：每次请求重新
// 打开本机 vault 读取服务器条目，并按共享的「需要注意」规则标记。
type standaloneUIServerSource struct{}

// Servers 读取本机 vault 中的全部服务器并转成 Web UI 展示行。
func (standaloneUIServerSource) Servers(string) ([]webui.ServerRow, error) {
	st, err := openUnlockedStore()
	if err != nil {
		return nil, err
	}
	defer st.Close()
	servers, err := st.ListServers()
	if err != nil {
		return nil, err
	}
	rows := make([]webui.ServerRow, 0, len(servers))
	for _, srv := range servers {
		rows = append(rows, webUIServerRow(srv.ID, srv.Name, srv.User, srv.Host, srv.Port, srv.CredentialID, srv.Role, srv.Tags))
	}
	return rows, nil
}

// ServerList 返回带注意原因的服务器列表；供过滤视图使用。单机角色只有
// 一个本机 vault，忽略客户端实例名。
func (standaloneUIServerSource) ServerList(_ string, attentionOnly bool) ([]webui.ServerListEntry, error) {
	st, err := openUnlockedStore()
	if err != nil {
		return nil, err
	}
	defer st.Close()
	return webuiservers.ListEntries(servermanage.New(st), attentionOnly)
}

// ServerDetail 返回一台服务器的详情；单机角色忽略客户端实例名。
func (standaloneUIServerSource) ServerDetail(_ string, identifier string) (*webui.ServerDetailView, error) {
	st, err := openUnlockedStore()
	if err != nil {
		return nil, err
	}
	defer st.Close()
	return webuiservers.DetailView(servermanage.New(st), identifier)
}

// standaloneUIServerWriter 给单机 Web UI 提供服务器写入口。每次写操作重新
// 打开本机 vault，请求结束后关闭。
func standaloneUIServerWriter() webui.ServerWriter {
	return webuiservers.WriterFromOpener(func() (*servermanage.Manager, func(), error) {
		st, err := openUnlockedStore()
		if err != nil {
			return nil, nil, err
		}
		return servermanage.New(st), func() { _ = st.Close() }, nil
	})
}

// standaloneUIAccessStore 给单机 Web UI 提供访问管理入口。每次读写重新打开
// 本机 vault，请求结束后关闭，不长期持有存储句柄。
func standaloneUIAccessStore() webui.AccessStore {
	return webuiaccess.FromOpener(func() (*access.Manager, func(), error) {
		st, err := openUnlockedStore()
		if err != nil {
			return nil, nil, err
		}
		return access.New(st), func() { _ = st.Close() }, nil
	})
}

// standaloneUISecretStore 给单机 Web UI 提供机密项读取来源。每次读取重新
// 打开本机 vault，结束后关闭。
func standaloneUISecretStore() webui.SecretSource {
	return webuisecrets.FromOpener(openSecretManager)
}

// standaloneUISecretWriter 给单机 Web UI 提供机密项写入口。每次写操作重新
// 打开本机 vault，请求结束后关闭。
func standaloneUISecretWriter() webui.SecretWriter {
	return webuisecrets.WriterFromOpener(openSecretManager)
}

// standaloneUISoftwareInventoryStore 给单机 Web UI 提供软件清单页面与立
// 即采集入口。读取与写操作每次重新打开本机 vault，结束后关闭；后台采集
// 轮次也不长期持有 vault 句柄——每台设备采集期间打开、采完即关，等待客
// 户端实例设备的结果刷新同样每次用时打开、用完即关，与每个网页请求各自
// 开关 vault 的请求侧并存：存储层内部有一把锁，把同一进程内的 vault 打
// 开与结构检查排队执行，两侧同时打开同一个库文件也不会互相冲突。轮次随
// ui 进程的上下文退出。
func standaloneUISoftwareInventoryStore(ctx context.Context) webui.SoftwareInventorySource {
	open := func() (*store.Store, func(), error) {
		st, err := openUnlockedStore()
		if err != nil {
			return nil, nil, err
		}
		return st, func() { _ = st.Close() }, nil
	}
	rounds := softwareinventory.NewRoundManager(open)
	rounds.Context = ctx
	return webuisoftwareinventory.FromOpenerWithRoundManager(open, rounds)
}

func openSecretManager() (*secretmanage.Manager, func(), error) {
	st, err := openUnlockedStore()
	if err != nil {
		return nil, nil, err
	}
	return secretmanage.New(st), func() { _ = st.Close() }, nil
}

// standaloneUIOpsStore 给单机 Web UI 提供运维入口。每次读取重新打开本机
// vault，请求结束后关闭，不长期持有存储句柄。
func standaloneUIOpsStore() webui.OpsStore {
	return webuiops.FromOpener(func() (*ops.Manager, func(), error) {
		st, err := openUnlockedStore()
		if err != nil {
			return nil, nil, err
		}
		return ops.NewWithSettingInputs(st, ops.SettingInputsFromEnv()), func() { _ = st.Close() }, nil
	})
}

// clientUIServerSource 是客户端角色的 Web UI 服务器列表来源：按每次请求传入
// 的实例读取本地加密快照。
type clientUIServerSource struct{}

// clientUISecretSource 是客户端角色的机密项读取来源：按每次请求传入的实
// 例读取本地加密快照的无值视图。
type clientUISecretSource struct{}

// Servers 读取当前实例本地快照中的服务器并转成 Web UI 展示行。
func (clientUIServerSource) Servers(instance string) ([]webui.ServerRow, error) {
	snap, err := clientops.LoadCacheSnapshotFor(instance)
	if err != nil {
		return nil, err
	}
	rows := make([]webui.ServerRow, 0, len(snap.Servers))
	for i := range snap.Servers {
		srv := &snap.Servers[i]
		rows = append(rows, webUIServerRow(srv.ID, srv.Name, srv.User, srv.Host, srv.Port, srv.CredentialID, srv.Role, snapshotServerTags(srv.TagsRaw)))
	}
	return rows, nil
}

// webUIServerRow 把服务器连接信息与标签转换成 Web UI 的展示行。
func webUIServerRow(id, name, user, host string, port int, credentialID, role string, tags []string) webui.ServerRow {
	return webui.ServerRow{
		ID:             id,
		Name:           name,
		User:           user,
		Host:           host,
		Port:           port,
		NeedsAttention: models.ServerNeedsAttention(credentialID, role, tags),
	}
}

// snapshotServerTags 解析快照服务器条目里按 JSON 数组字符串存放的标签；解析
// 失败时按无标签处理，不影响列表展示。
func snapshotServerTags(raw string) []string {
	if raw == "" {
		return nil
	}
	var tags []string
	if err := json.Unmarshal([]byte(raw), &tags); err != nil {
		return nil
	}
	return tags
}

// ServerList 按传入客户端实例的本地快照返回带注意原因的服务器列表。
func (s clientUIServerSource) ServerList(instance string, attentionOnly bool) ([]webui.ServerListEntry, error) {
	snap, err := clientops.LoadCacheSnapshotFor(instance)
	if err != nil {
		return nil, err
	}
	rows := make([]webui.ServerListEntry, 0, len(snap.Servers))
	for i := range snap.Servers {
		srv := &snap.Servers[i]
		tags := snapshotServerTags(srv.TagsRaw)
		reasons := servermanage.ReasonLabels(models.ServerAttentionReasons(srv.CredentialID, srv.Role, tags))
		if attentionOnly && len(reasons) == 0 {
			continue
		}
		rows = append(rows, webui.ServerListEntry{
			ID: srv.ID, Name: srv.Name, User: srv.User, Host: srv.Host, Port: srv.Port,
			AttentionReasons: reasons,
		})
	}
	return rows, nil
}

// ServerDetail 按传入客户端实例的本地快照返回一台服务器的详情；凭据状态
// 也以快照内容为准，不显示任何凭据内容。
func (s clientUIServerSource) ServerDetail(instance, identifier string) (*webui.ServerDetailView, error) {
	snap, err := clientops.LoadCacheSnapshotFor(instance)
	if err != nil {
		return nil, err
	}
	credentialType := map[string]string{}
	hasPassphrase := map[string]bool{}
	for _, cred := range snap.Credentials {
		credentialType[cred.ID] = cred.Type
		hasPassphrase[cred.ID] = len(cred.Passphrase) > 0
	}
	deviceNames := map[string]string{}
	for _, device := range snap.Devices {
		deviceNames[device.ID] = device.Name
	}
	for i := range snap.Servers {
		srv := &snap.Servers[i]
		if srv.ID != identifier && srv.Name != identifier {
			continue
		}
		tags := snapshotServerTags(srv.TagsRaw)
		reverse := clientSnapshotReverseDetail(snap, srv)
		view := &webui.ServerDetailView{
			ID: srv.ID, Name: srv.Name, User: srv.User, Host: srv.Host, Port: srv.Port,
			Shell:          string(models.NormalizeShellType(srv.ShellType)),
			CredentialType: credentialType[srv.CredentialID], HasKeyPassphrase: hasPassphrase[srv.CredentialID],
			HasSudoPassword: srv.SudoCredentialID != "", Description: srv.Description,
			Hardware: srv.Hardware, Services: srv.Services,
			Role: srv.Role, Caveats: srv.Caveats, Tags: tags, ExposeHost: srv.ExposeHost,
			DeviceName: deviceNames[srv.DeviceID], HasDevice: deviceNames[srv.DeviceID] != "",
			AttentionReasons: servermanage.ReasonLabels(models.ServerAttentionReasons(srv.CredentialID, srv.Role, tags)),
			Revision:         srv.Revision,
		}
		view.ShowHostKeyAnchor = true
		for _, anchor := range snap.EntryHostKeys {
			if anchor.ServerID != srv.ID {
				continue
			}
			anchorPin := store.Pin{
				Blob:         anchor.KeyBlob,
				Format:       anchor.PinFormat,
				KeyAlgorithm: anchor.KeyAlgorithm,
			}
			view.HostKeyAnchor = &webui.ServerDetailHostKeyAnchor{
				Fingerprint:   store.PinFingerprint(anchor.KeyBlob, anchor.PinFormat),
				KeyAlgorithm:  anchorPin.DisplayKeyAlgorithm(),
				SourceLabel:   webui.HostKeyAnchorSourceLabel(anchor.PinSource),
				Device:        anchor.PinDevice,
				HandshakeAddr: anchor.HandshakeAddr,
				PinnedAt:      time.Unix(anchor.CreatedAt, 0),
			}
			break
		}
		for _, secret := range reverse.Secrets {
			view.Secrets = append(view.Secrets, webui.ServerDetailSecret{
				ID: secret.ID, Name: secret.Name, Note: secret.Note,
				EnvironmentName: secret.EnvironmentName,
			})
		}
		for _, share := range reverse.SharedStorages {
			view.SharedStorages = append(view.SharedStorages, webuiservers.SharedStorageView(share))
		}
		for _, share := range reverse.SiblingSharedStorages {
			view.SiblingSharedStorages = append(view.SiblingSharedStorages, webui.ServerDetailSiblingSharedStorage{
				ServerDetailSharedStorage: webuiservers.SharedStorageView(share.DetailSharedStorage),
				SourceServerID:            share.SourceServerID,
				SourceServerName:          share.SourceServerName,
			})
		}
		return view, nil
	}
	return nil, nil
}

// ListSecrets 读取当前实例快照中的机密项可见字段；客户端没有写入口。
func (clientUISecretSource) ListSecrets(instance, query, server string) ([]webui.SecretRow, error) {
	return webuisecrets.SnapshotSource(clientops.LoadCacheSnapshotFor).ListSecrets(instance, query, server)
}

// uiVersionHintSource 给 Web UI 提供客户端版本提示文字，复用命令行结尾提示
// 的判定与文案；空串表示不显示（非客户端、无快照、版本一致或不可解析）。
func uiVersionHintSource(instance string) string {
	state, err := readClientVersionState(instance, io.Discard)
	if err != nil || !state.IsClient || state.Snapshot == nil {
		return ""
	}
	return updater.VersionMismatchHint(
		buildinfo.Version, state.Snapshot.RecommendedVersion, state.AuthorityTooOld(),
	)
}
