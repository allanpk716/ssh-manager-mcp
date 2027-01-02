// Package webuiaccess 把访问管理模块适配成 Web UI 的窄接口，页面处理器
// 因此不接触数据库结构。
package webuiaccess

import (
	"errors"

	"ssh-manager-mcp/internal/access"
	"ssh-manager-mcp/internal/webui"
)

type managerStore struct {
	manager *access.Manager
}

type openerStore struct {
	open func() (*access.Manager, func(), error)
}

// FromManager 把一个已挂在解锁存储上的访问管理模块适配给 Web UI。
func FromManager(manager *access.Manager) webui.AccessStore {
	return managerStore{manager: manager}
}

// FromOpener 每次页面请求重新打开存储并挂上访问管理模块，调用结束后关闭。
// 单机回环 Web UI 没有常驻进程持有存储句柄，用这个入口避免长期占用。
func FromOpener(open func() (*access.Manager, func(), error)) webui.AccessStore {
	return openerStore{open: open}
}

func (s openerStore) withManager(operation func(*access.Manager) error) error {
	manager, closeStore, err := s.open()
	if err != nil {
		return err
	}
	defer closeStore()
	return operation(manager)
}

func (s openerStore) ListProfiles() ([]webui.AccessProfileSummary, error) {
	var profiles []webui.AccessProfileSummary
	err := s.withManager(func(manager *access.Manager) error {
		rows, err := managerStore{manager: manager}.ListProfiles()
		if err != nil {
			return err
		}
		profiles = rows
		return nil
	})
	return profiles, err
}

func (s openerStore) AddProfile(name string, source webui.AccessWriteSource) (string, error) {
	var profileID string
	err := s.withManager(func(manager *access.Manager) error {
		id, err := managerStore{manager: manager}.AddProfile(name, source)
		profileID = id
		return err
	})
	return profileID, err
}

func (s openerStore) AddProfileWithServers(name string, serverIDs []string, source webui.AccessWriteSource) (string, error) {
	var profileID string
	err := s.withManager(func(manager *access.Manager) error {
		id, err := managerStore{manager: manager}.AddProfileWithServers(name, serverIDs, source)
		profileID = id
		return err
	})
	return profileID, err
}

func (s openerStore) DeleteProfile(id string, source webui.AccessWriteSource) (*webui.AccessProfileInUse, error) {
	var inUse *webui.AccessProfileInUse
	err := s.withManager(func(manager *access.Manager) error {
		blocked, err := managerStore{manager: manager}.DeleteProfile(id, source)
		inUse = blocked
		return err
	})
	return inUse, err
}

func (s openerStore) SetServerGrants(profileID string, expected, desired []string, source webui.AccessWriteSource) (webui.AccessGrantChange, *webui.AccessGrantConflict, error) {
	var change webui.AccessGrantChange
	var conflict *webui.AccessGrantConflict
	err := s.withManager(func(manager *access.Manager) error {
		result, blocked, err := managerStore{manager: manager}.SetServerGrants(profileID, expected, desired, source)
		change, conflict = result, blocked
		return err
	})
	return change, conflict, err
}

func (s openerStore) PreviewServerProfileAuthorization(serverID string, desired []string) (webui.ServerProfileAuthorizationPreview, error) {
	var preview webui.ServerProfileAuthorizationPreview
	err := s.withManager(func(manager *access.Manager) error {
		result, previewErr := managerStore{manager: manager}.PreviewServerProfileAuthorization(serverID, desired)
		preview = result
		return previewErr
	})
	return preview, err
}

func (s openerStore) ApplyServerProfileAuthorization(serverID string, desired []string, summary string, source webui.AccessWriteSource) (webui.ServerProfileAuthorizationApplyResult, *webui.ServerProfileAuthorizationConflict, error) {
	var result webui.ServerProfileAuthorizationApplyResult
	var conflict *webui.ServerProfileAuthorizationConflict
	err := s.withManager(func(manager *access.Manager) error {
		applied, blocked, applyErr := managerStore{manager: manager}.ApplyServerProfileAuthorization(serverID, desired, summary, source)
		result, conflict = applied, blocked
		return applyErr
	})
	return result, conflict, err
}

func (s openerStore) ListProjects(includeRevoked bool) ([]webui.AccessProjectSummary, error) {
	var projects []webui.AccessProjectSummary
	err := s.withManager(func(manager *access.Manager) error {
		rows, err := managerStore{manager: manager}.ListProjects(includeRevoked)
		if err != nil {
			return err
		}
		projects = rows
		return nil
	})
	return projects, err
}

func (s openerStore) AddProject(name, profileID string, source webui.AccessWriteSource) (webui.AccessProjectToken, error) {
	var token webui.AccessProjectToken
	err := s.withManager(func(manager *access.Manager) error {
		result, err := managerStore{manager: manager}.AddProject(name, profileID, source)
		token = result
		return err
	})
	return token, err
}

func (s openerStore) RotateProject(id string, source webui.AccessWriteSource) (webui.AccessProjectToken, error) {
	var token webui.AccessProjectToken
	err := s.withManager(func(manager *access.Manager) error {
		result, err := managerStore{manager: manager}.RotateProject(id, source)
		token = result
		return err
	})
	return token, err
}

func (s openerStore) DisableProject(id string, source webui.AccessWriteSource) error {
	return s.withManager(func(manager *access.Manager) error {
		return managerStore{manager: manager}.DisableProject(id, source)
	})
}

func (s openerStore) EnableProject(id string, source webui.AccessWriteSource) error {
	return s.withManager(func(manager *access.Manager) error {
		return managerStore{manager: manager}.EnableProject(id, source)
	})
}

func (s openerStore) RevokeProject(id string, source webui.AccessWriteSource) error {
	return s.withManager(func(manager *access.Manager) error {
		return managerStore{manager: manager}.RevokeProject(id, source)
	})
}

func (s openerStore) DeleteProject(id string, source webui.AccessWriteSource) error {
	return s.withManager(func(manager *access.Manager) error {
		return managerStore{manager: manager}.DeleteProject(id, source)
	})
}

func (s openerStore) AddDeviceCode(name, profile, serveURL string, source webui.AccessWriteSource) (webui.AccessDeviceCodeResult, error) {
	var result webui.AccessDeviceCodeResult
	err := s.withManager(func(manager *access.Manager) error {
		got, err := managerStore{manager: manager}.AddDeviceCode(name, profile, serveURL, source)
		result = got
		return err
	})
	return result, err
}

func (s openerStore) ListClients() ([]webui.ClientSummary, error) {
	var rows []webui.ClientSummary
	err := s.withManager(func(manager *access.Manager) error {
		got, err := managerStore{manager: manager}.ListClients()
		if err != nil {
			return err
		}
		rows = got
		return nil
	})
	return rows, err
}

func (s openerStore) ClientDetail(id string) (*webui.ClientDetail, error) {
	var detail *webui.ClientDetail
	err := s.withManager(func(manager *access.Manager) error {
		got, err := managerStore{manager: manager}.ClientDetail(id)
		detail = got
		return err
	})
	return detail, err
}

func (s openerStore) PreviewClientProfileChange(id, profileID string) (*webui.ClientProfilePreview, error) {
	var preview *webui.ClientProfilePreview
	err := s.withManager(func(manager *access.Manager) error {
		got, err := managerStore{manager: manager}.PreviewClientProfileChange(id, profileID)
		preview = got
		return err
	})
	return preview, err
}

func (s openerStore) ChangeClientProfile(id, expectedProfileID, desiredProfileID string, source webui.AccessWriteSource) error {
	return s.withManager(func(manager *access.Manager) error {
		return managerStore{manager: manager}.ChangeClientProfile(id, expectedProfileID, desiredProfileID, source)
	})
}

func (s openerStore) ListClientMachineChoices(id string) ([]webui.ClientMachineChoice, error) {
	var rows []webui.ClientMachineChoice
	err := s.withManager(func(manager *access.Manager) error {
		got, err := managerStore{manager: manager}.ListClientMachineChoices(id)
		rows = got
		return err
	})
	return rows, err
}

func (s openerStore) LinkClientMachine(id, machineID string, source webui.AccessWriteSource) error {
	return s.withManager(func(manager *access.Manager) error {
		return managerStore{manager: manager}.LinkClientMachine(id, machineID, source)
	})
}

func (s openerStore) CreateAndLinkClientMachine(id, machineName, sitePath string, source webui.AccessWriteSource) error {
	return s.withManager(func(manager *access.Manager) error {
		return managerStore{manager: manager}.CreateAndLinkClientMachine(id, machineName, sitePath, source)
	})
}

func (s openerStore) RemoveClient(id string, source webui.AccessWriteSource) error {
	return s.withManager(func(manager *access.Manager) error {
		return managerStore{manager: manager}.RemoveClient(id, source)
	})
}

func (s openerStore) ListPairingRequests() ([]webui.AccessPairingSummary, error) {
	var rows []webui.AccessPairingSummary
	err := s.withManager(func(manager *access.Manager) error {
		got, err := managerStore{manager: manager}.ListPairingRequests()
		if err != nil {
			return err
		}
		rows = got
		return nil
	})
	return rows, err
}

func (s openerStore) ApprovePairing(id, profile string, compared bool, allowForeignTarget bool, source webui.AccessWriteSource) error {
	return s.withManager(func(manager *access.Manager) error {
		return managerStore{manager: manager}.ApprovePairing(id, profile, compared, allowForeignTarget, source)
	})
}

func (s openerStore) ApprovePairingWithServers(id string, servers []string, profile string, compared bool, allowForeignTarget bool, source webui.AccessWriteSource) error {
	return s.withManager(func(manager *access.Manager) error {
		return managerStore{manager: manager}.ApprovePairingWithServers(id, servers, profile, compared, allowForeignTarget, source)
	})
}

func (s openerStore) RejectPairing(id string, source webui.AccessWriteSource) error {
	return s.withManager(func(manager *access.Manager) error {
		return managerStore{manager: manager}.RejectPairing(id, source)
	})
}

func (s managerStore) ListProfiles() ([]webui.AccessProfileSummary, error) {
	profiles, err := s.manager.ListProfiles()
	if err != nil {
		return nil, err
	}
	out := make([]webui.AccessProfileSummary, 0, len(profiles))
	for _, profile := range profiles {
		out = append(out, webui.AccessProfileSummary{
			ID:          profile.ID,
			Name:        profile.Name,
			Servers:     serverRefs(profile.Servers),
			Projects:    references(profile.Projects),
			DeviceCodes: deviceReferences(profile.DeviceCodes),
		})
	}
	return out, nil
}

func (s managerStore) AddProfile(name string, source webui.AccessWriteSource) (string, error) {
	return s.manager.AddProfile(name, access.WebUISource(source.RemoteAddress))
}

func (s managerStore) AddProfileWithServers(name string, serverIDs []string, source webui.AccessWriteSource) (string, error) {
	return s.manager.AddProfileWithServers(name, serverIDs, access.WebUISource(source.RemoteAddress))
}

func (s managerStore) DeleteProfile(id string, source webui.AccessWriteSource) (*webui.AccessProfileInUse, error) {
	err := s.manager.DeleteProfile(id, access.WebUISource(source.RemoteAddress))
	var blocked *access.ProfileInUseError
	if errors.As(err, &blocked) {
		return &webui.AccessProfileInUse{
			ProfileName: blocked.ProfileName,
			Projects:    append([]string(nil), blocked.Projects...),
			DeviceCodes: append([]string(nil), blocked.DeviceCodes...),
		}, nil
	}
	return nil, err
}

func (s managerStore) SetServerGrants(profileID string, expected, desired []string, source webui.AccessWriteSource) (webui.AccessGrantChange, *webui.AccessGrantConflict, error) {
	result, err := s.manager.SetServerGrants(
		profileID, expected, desired, access.WebUISource(source.RemoteAddress),
	)
	var conflict *access.GrantSetConflictError
	if errors.As(err, &conflict) {
		return webui.AccessGrantChange{}, &webui.AccessGrantConflict{
			ProfileName: conflict.ProfileName,
			Current:     serverRefs(conflict.Current),
		}, nil
	}
	if err != nil {
		return webui.AccessGrantChange{}, nil, err
	}
	return webui.AccessGrantChange{Added: serverRefs(result.Added), Removed: serverRefs(result.Removed)}, nil, nil
}

func (s managerStore) PreviewServerProfileAuthorization(serverID string, desired []string) (webui.ServerProfileAuthorizationPreview, error) {
	result, err := s.manager.PreviewServerProfileAuthorization(serverID, desired)
	if err != nil {
		return webui.ServerProfileAuthorizationPreview{}, err
	}
	return serverProfilePreview(result), nil
}

func (s managerStore) ApplyServerProfileAuthorization(serverID string, desired []string, summary string, source webui.AccessWriteSource) (webui.ServerProfileAuthorizationApplyResult, *webui.ServerProfileAuthorizationConflict, error) {
	result, conflict, err := s.manager.ApplyServerProfileAuthorization(
		serverID, desired, summary, access.WebUISource(source.RemoteAddress),
	)
	if err != nil {
		return webui.ServerProfileAuthorizationApplyResult{}, nil, err
	}
	if conflict != nil {
		return webui.ServerProfileAuthorizationApplyResult{}, &webui.ServerProfileAuthorizationConflict{
			Latest: serverProfilePreview(conflict.Latest),
		}, nil
	}
	return webui.ServerProfileAuthorizationApplyResult{
		Preview: serverProfilePreview(result.Preview), Applied: result.Applied,
	}, nil, nil
}

func (s managerStore) ListProjects(includeRevoked bool) ([]webui.AccessProjectSummary, error) {
	projects, err := s.manager.ListProjects(includeRevoked)
	if err != nil {
		return nil, err
	}
	out := make([]webui.AccessProjectSummary, 0, len(projects))
	for _, project := range projects {
		out = append(out, webui.AccessProjectSummary{
			ID:          project.ID,
			Name:        project.Name,
			TokenPrefix: project.TokenPrefix,
			Status:      string(project.Status),
			ProfileID:   project.ProfileID,
			ProfileName: project.ProfileName,
			CreatedAt:   project.CreatedAt,
		})
	}
	return out, nil
}

func (s managerStore) AddProject(name, profileID string, source webui.AccessWriteSource) (webui.AccessProjectToken, error) {
	result, err := s.manager.AddProject(name, profileID, access.WebUISource(source.RemoteAddress))
	if err != nil {
		return webui.AccessProjectToken{}, err
	}
	return projectToken(result), nil
}

func (s managerStore) RotateProject(id string, source webui.AccessWriteSource) (webui.AccessProjectToken, error) {
	result, err := s.manager.RotateProject(id, access.WebUISource(source.RemoteAddress))
	if err != nil {
		return webui.AccessProjectToken{}, err
	}
	return projectToken(result), nil
}

func (s managerStore) DisableProject(id string, source webui.AccessWriteSource) error {
	return s.manager.DisableProject(id, access.WebUISource(source.RemoteAddress))
}

func (s managerStore) EnableProject(id string, source webui.AccessWriteSource) error {
	return s.manager.EnableProject(id, access.WebUISource(source.RemoteAddress))
}

func (s managerStore) RevokeProject(id string, source webui.AccessWriteSource) error {
	return s.manager.RevokeProject(id, access.WebUISource(source.RemoteAddress))
}

func (s managerStore) DeleteProject(id string, source webui.AccessWriteSource) error {
	return s.manager.DeleteProject(id, access.WebUISource(source.RemoteAddress))
}

// projectToken 把访问管理模块的一次性签发或轮换结果转成 Web UI 展示结
// 构；片段保持模块生成的原文，保证与命令行输出完全一致。
func projectToken(result access.ProjectTokenResult) webui.AccessProjectToken {
	return webui.AccessProjectToken{
		ID: result.ID, Name: result.Name, Token: result.Token, Snippet: result.Snippet,
	}
}

func (s managerStore) AddDeviceCode(name, profile, serveURL string, source webui.AccessWriteSource) (webui.AccessDeviceCodeResult, error) {
	result, err := s.manager.AddDeviceCode(name, profile, serveURL, access.WebUISource(source.RemoteAddress))
	if err != nil {
		return webui.AccessDeviceCodeResult{}, err
	}
	return webui.AccessDeviceCodeResult{
		Name:        result.Name,
		Code:        result.Code,
		Fingerprint: result.Fingerprint,
		PullCommand: result.PullCommand,
	}, nil
}

func (s managerStore) ListClients() ([]webui.ClientSummary, error) {
	rows, err := s.manager.ListClients()
	if err != nil {
		return nil, err
	}
	out := make([]webui.ClientSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, webui.ClientSummary{
			ID: row.ID, Name: row.Name, ProfileID: row.ProfileID, ProfileName: row.ProfileName,
			ServerCount: row.ServerCount,
			LastPullAt:  row.LastPullAt, ClientVersion: row.ClientVersion,
			RecommendedVersion: row.RecommendedVersion, MachineName: row.MachineName,
			UpdateStatus: row.UpdateStatus,
			Paired:       row.Paired, Revoked: row.Revoked,
		})
	}
	return out, nil
}

func (s managerStore) ClientDetail(id string) (*webui.ClientDetail, error) {
	detail, err := s.manager.ClientDetail(id)
	if err != nil || detail == nil {
		return nil, err
	}
	out := &webui.ClientDetail{
		ClientSummary: webui.ClientSummary{
			ID: detail.ID, Name: detail.Name, ProfileID: detail.ProfileID,
			ProfileName: detail.ProfileName,
			ServerCount: detail.ServerCount, LastPullAt: detail.LastPullAt,
			ClientVersion: detail.ClientVersion, MachineName: detail.MachineName,
			UpdateStatus: detail.UpdateStatus,
			Paired:       detail.Paired, Revoked: detail.Revoked,
		},
		ProfileID: detail.ProfileID, RecommendedVersion: detail.RecommendedVersion,
		TokenPrefix: detail.TokenPrefix,
	}
	out.Servers = serverRefs(detail.Servers)
	if detail.Machine != nil {
		out.Machine = &webui.ClientMachine{ID: detail.Machine.ID, Name: detail.Machine.Name, SitePath: detail.Machine.SitePath}
	}
	if detail.Software != nil {
		out.Software = &webui.ClientSoftwareSummary{
			LastCollectedAt: detail.Software.LastCollectedAt, ItemCount: detail.Software.ItemCount,
			UnidentifiedProcessCount: detail.Software.UnidentifiedProcessCount,
			TopItems:                 append([]string(nil), detail.Software.TopItems...),
		}
	}
	out.Secrets = clientResources(detail.Secrets)
	out.Shares = clientResources(detail.Shares)
	return out, nil
}

func (s managerStore) PreviewClientProfileChange(id, profileID string) (*webui.ClientProfilePreview, error) {
	preview, err := s.manager.PreviewClientProfileChange(id, profileID)
	if err != nil || preview == nil {
		return nil, err
	}
	return &webui.ClientProfilePreview{
		ClientName: preview.ClientName, CurrentProfileID: preview.CurrentProfileID,
		CurrentProfileName: preview.CurrentProfileName, DesiredProfileID: preview.DesiredProfileID,
		DesiredProfileName: preview.DesiredProfileName,
		AddedServers:       serverRefs(preview.AddedServers), LostServers: serverRefs(preview.LostServers),
		AddedSecrets: clientResources(preview.AddedSecrets), LostSecrets: clientResources(preview.LostSecrets),
		AddedShares: clientResources(preview.AddedShares), LostShares: clientResources(preview.LostShares),
	}, nil
}

func (s managerStore) ChangeClientProfile(id, expectedProfileID, desiredProfileID string, source webui.AccessWriteSource) error {
	return s.manager.ChangeClientProfile(id, expectedProfileID, desiredProfileID, access.WebUISource(source.RemoteAddress))
}

func (s managerStore) ListClientMachineChoices(id string) ([]webui.ClientMachineChoice, error) {
	rows, err := s.manager.ListClientMachineChoices(id)
	if err != nil {
		return nil, err
	}
	out := make([]webui.ClientMachineChoice, 0, len(rows))
	for _, row := range rows {
		out = append(out, webui.ClientMachineChoice{ID: row.ID, Name: row.Name, SitePath: row.SitePath, Available: row.Available})
	}
	return out, nil
}

func (s managerStore) LinkClientMachine(id, machineID string, source webui.AccessWriteSource) error {
	return s.manager.LinkClientMachine(id, machineID, access.WebUISource(source.RemoteAddress))
}

func (s managerStore) CreateAndLinkClientMachine(id, machineName, sitePath string, source webui.AccessWriteSource) error {
	return s.manager.CreateAndLinkClientMachine(id, machineName, sitePath, access.WebUISource(source.RemoteAddress))
}

func (s managerStore) RemoveClient(id string, source webui.AccessWriteSource) error {
	return s.manager.RemoveClient(id, access.WebUISource(source.RemoteAddress))
}

func clientResources(rows []access.ClientResource) []webui.ClientResource {
	out := make([]webui.ClientResource, 0, len(rows))
	for _, row := range rows {
		out = append(out, webui.ClientResource{
			ID: row.ID, Name: row.Name, Note: row.Note, ViaServers: append([]string(nil), row.ViaServers...),
		})
	}
	return out
}

func (s managerStore) ListPairingRequests() ([]webui.AccessPairingSummary, error) {
	rows, err := s.manager.ListPairingRequests()
	if err != nil {
		return nil, err
	}
	out := make([]webui.AccessPairingSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, webui.AccessPairingSummary{
			ID: row.ID, Name: row.Name, TargetURL: row.TargetURL, ShortCode: row.ShortCode,
			SourceAddress: row.SourceAddress, ProfileHint: row.ProfileHint, ProfileName: row.ProfileName,
			ReplaceInactive: row.ReplaceInactive, State: row.State, ForeignTarget: row.ForeignTarget,
			RemainingSeconds: row.RemainingSeconds, HasShortCode: row.HasShortCode,
		})
	}
	return out, nil
}

func (s managerStore) ApprovePairing(id, profile string, compared bool, allowForeignTarget bool, source webui.AccessWriteSource) error {
	return s.manager.ApprovePairing(id, profile, compared, allowForeignTarget, access.WebUISource(source.RemoteAddress))
}

func (s managerStore) ApprovePairingWithServers(id string, servers []string, profile string, compared bool, allowForeignTarget bool, source webui.AccessWriteSource) error {
	_, err := s.manager.ApprovePairingWithServers(id, servers, profile, compared, allowForeignTarget, access.WebUISource(source.RemoteAddress))
	return err
}

func (s managerStore) RejectPairing(id string, source webui.AccessWriteSource) error {
	return s.manager.RejectPairing(id, access.WebUISource(source.RemoteAddress))
}

func serverRefs(refs []access.ServerRef) []webui.AccessServerRef {
	out := make([]webui.AccessServerRef, 0, len(refs))
	for _, ref := range refs {
		out = append(out, webui.AccessServerRef{ID: ref.ID, Name: ref.Name})
	}
	return out
}

func serverProfilePreview(result access.ServerProfileAuthorizationPreview) webui.ServerProfileAuthorizationPreview {
	return webui.ServerProfileAuthorizationPreview{
		ServerID:   result.Server.ID,
		ServerName: result.Server.Name,
		Current:    profileRefs(result.Current),
		Desired:    profileRefs(result.Desired),
		Added:      profileRefs(result.Added),
		Removed:    profileRefs(result.Removed),
		Summary:    result.Summary,
	}
}

func profileRefs(refs []access.ProfileRef) []webui.AccessProfileRef {
	out := make([]webui.AccessProfileRef, 0, len(refs))
	for _, ref := range refs {
		out = append(out, webui.AccessProfileRef{ID: ref.ID, Name: ref.Name})
	}
	return out
}

func references(refs []access.ProjectRef) []webui.AccessReference {
	out := make([]webui.AccessReference, 0, len(refs))
	for _, ref := range refs {
		out = append(out, webui.AccessReference{Name: ref.Name, Status: string(ref.Status)})
	}
	return out
}

func deviceReferences(refs []access.DeviceCodeRef) []webui.AccessReference {
	out := make([]webui.AccessReference, 0, len(refs))
	for _, ref := range refs {
		out = append(out, webui.AccessReference{Name: ref.Name, Status: string(ref.Status)})
	}
	return out
}
