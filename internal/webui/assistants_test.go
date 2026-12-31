package webui

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

type assistantAccessStore struct {
	*stubAccessStore
	profiles              []AccessProfileSummary
	projects              []AccessProjectSummary
	nextProfileID         int
	nextProjectID         int
	addProfileNames       []string
	deleteProfileIDs      []string
	grantProfileIDs       []string
	grantDesired          [][]string
	addProjectNames       []string
	addProjectProfileIDs  []string
	addProjectErr         error
	addProjectInsertOnErr bool
	revokedProjectIDs     []string
	deletedProjectIDs     []string
}

func (s *assistantAccessStore) ListProfiles() ([]AccessProfileSummary, error) {
	return append([]AccessProfileSummary(nil), s.profiles...), nil
}

func (s *assistantAccessStore) AddProfile(name string, source AccessWriteSource) (string, error) {
	s.addProfileNames = append(s.addProfileNames, name)
	s.nextProfileID++
	profileID := fmt.Sprintf("profile-%d", s.nextProfileID)
	s.profiles = append(s.profiles, AccessProfileSummary{
		ID: profileID, Name: name,
	})
	return profileID, nil
}

func (s *assistantAccessStore) DeleteProfile(id string, source AccessWriteSource) (*AccessProfileInUse, error) {
	s.deleteProfileIDs = append(s.deleteProfileIDs, id)
	profiles := make([]AccessProfileSummary, 0, len(s.profiles))
	for _, profile := range s.profiles {
		if profile.ID != id {
			profiles = append(profiles, profile)
		}
	}
	s.profiles = profiles
	return nil, nil
}

func (s *assistantAccessStore) SetServerGrants(
	profileID string, expected, desired []string, source AccessWriteSource,
) (AccessGrantChange, *AccessGrantConflict, error) {
	s.grantProfileIDs = append(s.grantProfileIDs, profileID)
	s.grantDesired = append(s.grantDesired, append([]string(nil), desired...))
	for index := range s.profiles {
		if s.profiles[index].ID != profileID {
			continue
		}
		s.profiles[index].Servers = nil
		for _, serverID := range desired {
			s.profiles[index].Servers = append(
				s.profiles[index].Servers, AccessServerRef{ID: serverID, Name: "web"},
			)
		}
	}
	return AccessGrantChange{}, nil, nil
}

func (s *assistantAccessStore) ListProjects(includeRevoked bool) ([]AccessProjectSummary, error) {
	out := make([]AccessProjectSummary, 0, len(s.projects))
	for _, project := range s.projects {
		if !includeRevoked && project.Status == "revoked" {
			continue
		}
		out = append(out, project)
	}
	return out, nil
}

func (s *assistantAccessStore) AddProject(name, profileID string, source AccessWriteSource) (AccessProjectToken, error) {
	s.addProjectNames = append(s.addProjectNames, name)
	s.addProjectProfileIDs = append(s.addProjectProfileIDs, profileID)
	s.nextProjectID++
	projectID := fmt.Sprintf("project-%d", s.nextProjectID)
	token := AccessProjectToken{
		ID: projectID, Name: name, Token: "assistant-one-time-token",
		Snippet: `{"mcpServers":{"sshmgr":{"command":"sshmgr","args":["mcp"],"env":{"SSHMGR_TOKEN":"assistant-one-time-token"}}}}`,
	}
	if s.addProjectErr == nil {
		s.appendProject(projectID, name, profileID, "active")
		return token, nil
	}
	if s.addProjectInsertOnErr {
		s.appendProject(projectID, name, profileID, "active")
	}
	return AccessProjectToken{}, s.addProjectErr
}

func (s *assistantAccessStore) appendProject(id, name, profileID, status string) {
	s.projects = append(s.projects, AccessProjectSummary{
		ID: id, Name: name, Status: status, ProfileID: profileID,
	})
	for index := range s.profiles {
		if s.profiles[index].ID == profileID {
			s.profiles[index].Projects = append(
				s.profiles[index].Projects, AccessReference{Name: name, Status: status},
			)
		}
	}
}

func (s *assistantAccessStore) RevokeProject(id string, source AccessWriteSource) error {
	s.revokedProjectIDs = append(s.revokedProjectIDs, id)
	for index := range s.projects {
		if s.projects[index].ID == id {
			s.projects[index].Status = "revoked"
		}
	}
	return nil
}

func (s *assistantAccessStore) DeleteProject(id string, source AccessWriteSource) error {
	s.deletedProjectIDs = append(s.deletedProjectIDs, id)
	projects := make([]AccessProjectSummary, 0, len(s.projects))
	for _, project := range s.projects {
		if project.ID != id {
			projects = append(projects, project)
		}
	}
	s.projects = projects
	for index := range s.profiles {
		references := make([]AccessReference, 0, len(s.profiles[index].Projects))
		for _, reference := range s.profiles[index].Projects {
			if reference.Name != "" && !s.projectNameDeleted(reference.Name, id) {
				references = append(references, reference)
			}
		}
		s.profiles[index].Projects = references
	}
	return nil
}

func (s *assistantAccessStore) projectNameDeleted(name, id string) bool {
	for _, project := range s.projects {
		if project.ID == id && project.Name == name {
			return false
		}
	}
	// DeleteProject 已把项目从列表移除；这里需要按调用前的名字判断。
	for _, deletedID := range s.deletedProjectIDs {
		if deletedID == id {
			return true
		}
	}
	return false
}

type stubAssistantSetup struct {
	tools        []AssistantTool
	configures   []AssistantSetupRequest
	manuals      []AssistantSetupRequest
	configure    AssistantSetupResult
	configureErr error
}

func (s *stubAssistantSetup) DetectTools() ([]AssistantTool, error) {
	if s.tools == nil {
		return []AssistantTool{
			{ID: "claude-code", Name: "Claude Code", SupportsAutoConfigure: true},
			{ID: "codex", Name: "Codex", SupportsAutoConfigure: true},
			{ID: "cursor", Name: "Cursor"},
			{ID: "other", Name: "其他工具"},
		}, nil
	}
	return s.tools, nil
}

func (s *stubAssistantSetup) Configure(request AssistantSetupRequest) (AssistantSetupResult, error) {
	s.configures = append(s.configures, request)
	return s.configure, s.configureErr
}

func (s *stubAssistantSetup) ManualGuide(request AssistantSetupRequest) (AssistantManualGuide, error) {
	s.manuals = append(s.manuals, request)
	return AssistantManualGuide{
		Command: "codex mcp add sshmgr --env SSHMGR_TOKEN=assistant-one-time-token -- /opt/sshmgr mcp",
		JSON:    `{"mcpServers":{"sshmgr":{"command":"/opt/sshmgr","args":["mcp"],"env":{"SSHMGR_TOKEN":"assistant-one-time-token"}}}}`,
	}, nil
}

func newAssistantHandler(
	t *testing.T, store AccessStore, setup AssistantSetupStore, ops OpsStore,
) (http.Handler, *http.Cookie) {
	t.Helper()
	handler, startup, err := New(Config{
		Role: RoleStandalone, Servers: &stubServerSource{rows: []ServerRow{
			{ID: "srv-1", Name: "web"}, {ID: "srv-2", Name: "db"},
		}}, Access: store, Ops: ops, Port: 18080,
		AssistantSetup: setup, AssistantExecutablePath: "/opt/sshmgr",
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()
	return handler, cookie
}

func TestAssistantPageListsProjectsProfilesAndLastUse(t *testing.T) {
	lastUsed := time.Date(2026, 12, 30, 15, 30, 0, 0, time.Local)
	store := &assistantAccessStore{stubAccessStore: &stubAccessStore{}}
	store.profiles = []AccessProfileSummary{{
		ID: "profile-1", Name: "AI 助手 · agent",
		Servers: []AccessServerRef{
			{ID: "srv-1", Name: "web"}, {ID: "srv-2", Name: "db"}, {ID: "srv-3", Name: "cache"},
			{ID: "srv-4", Name: "build"},
		},
		Projects: []AccessReference{{Name: "agent"}, {Name: "other-agent"}},
	}}
	store.projects = []AccessProjectSummary{
		{ID: "project-1", Name: "agent", Status: "active", ProfileID: "profile-1"},
		{ID: "project-2", Name: "old", Status: "revoked", ProfileID: "profile-1"},
	}
	handler, cookie := newAssistantHandler(t, store, &stubAssistantSetup{}, &stubOpsStore{
		rows: []OpsAuditRow{{ProjectID: "project-1", Action: "exec", TS: lastUsed}},
	})

	response := doGetWithCookie(t, handler, cookie, "/ui/assistants/")
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("AI 助手列表状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	for _, want := range []string{
		"AI 助手", "agent", "web、db、cache 等，共 4 台", "可用", "最近使用", "2026-12-30 15:30",
		`href="/ui/assistants/project-1/servers"`, `href="/ui/assistants/project-1/rotate"`,
		`href="/ui/assistants/project-1/remove"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("AI 助手列表应包含 %q：\n%s", want, body)
		}
	}
	if strings.Contains(body, ">old<") {
		t.Fatalf("已吊销的 AI 助手不应显示：\n%s", body)
	}
}

func TestAssistantCreateUsesProfileProjectAndOneTimeResult(t *testing.T) {
	store := &assistantAccessStore{stubAccessStore: &stubAccessStore{}}
	setup := &stubAssistantSetup{
		tools:     []AssistantTool{{ID: "codex", Name: "Codex", Detected: true, SupportsAutoConfigure: true}},
		configure: AssistantSetupResult{Configured: true},
	}
	var logged strings.Builder
	handler, startup, err := New(Config{
		Role: RoleStandalone, Servers: &stubServerSource{rows: []ServerRow{
			{ID: "srv-1", Name: "web"}, {ID: "srv-2", Name: "db"},
		}}, Access: store, Port: 18080,
		AssistantSetup: setup, AssistantExecutablePath: "/opt/sshmgr",
		Log: func(format string, arguments ...any) {
			fmt.Fprintf(&logged, format, arguments...)
			logged.WriteByte('\n')
		},
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	response := postStandaloneForm(t, handler, cookie, "/ui/assistants/new", url.Values{
		"tool": {"codex"}, "server": {"srv-1", "srv-2"}, "name": {"工作助手"},
		"auto_configure": {"1"},
	})
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("创建 AI 助手状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("一次性结果页 Cache-Control=%q", response.Header.Get("Cache-Control"))
	}
	if len(store.addProfileNames) != 1 || store.addProfileNames[0] != "AI 助手 · 工作助手" {
		t.Fatalf("应创建 AI 助手专用权限分组，实际 %#v", store.addProfileNames)
	}
	if len(store.addProjectNames) != 1 || store.addProjectNames[0] != "工作助手" {
		t.Fatalf("应创建项目名称，实际 %#v", store.addProjectNames)
	}
	if len(store.grantDesired) != 1 || strings.Join(store.grantDesired[0], ",") != "srv-1,srv-2" {
		t.Fatalf("应授权所选服务器，实际 %#v", store.grantDesired)
	}
	if len(setup.configures) != 1 || setup.configures[0].Token != "assistant-one-time-token" {
		t.Fatalf("自动配置请求=%#v", setup.configures)
	}
	for _, want := range []string{
		"已连接", "重新打开 Codex", "列出我可以用的服务器", "assistant-one-time-token",
		"离开本页后不能再查看", `id="assistant-token-value"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("结果页应包含 %q：\n%s", want, body)
		}
	}
	if strings.Contains(logged.String(), "assistant-one-time-token") {
		t.Fatalf("日志不应包含一次性令牌：%s", logged.String())
	}
}

func TestAssistantNewFormLeavesNameEmptyAndUsesPlaceholder(t *testing.T) {
	store := &assistantAccessStore{stubAccessStore: &stubAccessStore{}}
	handler, cookie := newAssistantHandler(t, store, &stubAssistantSetup{}, nil)

	response := doGetWithCookie(t, handler, cookie, "/ui/assistants/new")
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("新建 AI 助手状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	if !strings.Contains(body, `name="name" value=""`) {
		t.Fatalf("名称输入框应默认留空：\n%s", body)
	}
	if !strings.Contains(body, `placeholder="不填就用工具名"`) {
		t.Fatalf("名称输入框应有默认说明：\n%s", body)
	}
}

func TestAssistantCreateUsesSelectedToolNameAndSuffixesRevokedProject(t *testing.T) {
	store := &assistantAccessStore{stubAccessStore: &stubAccessStore{}}
	store.profiles = []AccessProfileSummary{{ID: "old-profile", Name: "旧配置"}}
	store.projects = []AccessProjectSummary{{
		ID: "old-project", Name: "Codex", Status: "revoked", ProfileID: "old-profile",
	}}
	setup := &stubAssistantSetup{
		tools: []AssistantTool{{ID: "codex", Name: "Codex", Detected: true, SupportsAutoConfigure: true}},
	}
	handler, cookie := newAssistantHandler(t, store, setup, nil)

	response := postStandaloneForm(t, handler, cookie, "/ui/assistants/new", url.Values{
		"tool": {"codex"}, "server": {"srv-1"},
	})
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("创建 AI 助手状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	if len(store.addProjectNames) != 1 || store.addProjectNames[0] != "Codex 2" {
		t.Fatalf("应按所选工具名避开已吊销的同名项目，实际 %#v", store.addProjectNames)
	}
	if len(store.addProfileNames) != 1 || store.addProfileNames[0] != "AI 助手 · Codex 2" {
		t.Fatalf("应创建带序号的专用权限分组，实际 %#v", store.addProfileNames)
	}
	if len(store.projects) != 2 || store.projects[0].ID != "old-project" || store.projects[1].Name != "Codex 2" {
		t.Fatalf("原有已吊销项目应保留，实际 %#v", store.projects)
	}
}

func TestAssistantCreateFailureCleansHalfFinishedData(t *testing.T) {
	store := &assistantAccessStore{
		stubAccessStore:       &stubAccessStore{},
		addProjectErr:         fmt.Errorf("audit write failed"),
		addProjectInsertOnErr: true,
	}
	handler, cookie := newAssistantHandler(t, store, &stubAssistantSetup{}, nil)

	response := postStandaloneForm(t, handler, cookie, "/ui/assistants/new", url.Values{
		"tool": {"claude-code"}, "server": {"srv-1"}, "name": {"失败助手"},
	})
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("创建失败应返回 500，状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	if len(store.revokedProjectIDs) != 1 || len(store.deletedProjectIDs) != 1 {
		t.Fatalf("失败后应回收项目，吊销=%#v 删除=%#v", store.revokedProjectIDs, store.deletedProjectIDs)
	}
	if len(store.deleteProfileIDs) != 1 {
		t.Fatalf("失败后应回收权限分组：%#v", store.deleteProfileIDs)
	}
	if len(store.projects) != 0 || len(store.profiles) != 0 {
		t.Fatalf("失败后不应留下半成品：projects=%#v profiles=%#v", store.projects, store.profiles)
	}
}

func TestAssistantCreateFailureDoesNotDeleteExistingProjectWithSameName(t *testing.T) {
	store := &assistantAccessStore{
		stubAccessStore: &stubAccessStore{},
		addProjectErr:   fmt.Errorf("name already exists"),
	}
	store.profiles = []AccessProfileSummary{{ID: "old-profile", Name: "旧配置"}}
	store.projects = []AccessProjectSummary{{
		ID: "old-project", Name: "失败助手", Status: "revoked", ProfileID: "old-profile",
	}}
	handler, cookie := newAssistantHandler(t, store, &stubAssistantSetup{}, nil)

	response := postStandaloneForm(t, handler, cookie, "/ui/assistants/new", url.Values{
		"tool": {"claude-code"}, "server": {"srv-1"}, "name": {"失败助手"},
	})
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("创建失败应返回 500，状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	if len(store.revokedProjectIDs) != 0 || len(store.deletedProjectIDs) != 0 {
		t.Fatalf("失败回收不得碰原有同名项目，吊销=%#v 删除=%#v", store.revokedProjectIDs, store.deletedProjectIDs)
	}
	if len(store.projects) != 1 || store.projects[0].ID != "old-project" {
		t.Fatalf("原有项目应保留：%#v", store.projects)
	}
	if len(store.profiles) != 1 || store.profiles[0].ID != "old-profile" {
		t.Fatalf("原有权限分组应保留，本次新建的应删除：%#v", store.profiles)
	}
}

func TestAssistantRemoveDeletesOnlyAssistantProfile(t *testing.T) {
	store := &assistantAccessStore{stubAccessStore: &stubAccessStore{}}
	store.profiles = []AccessProfileSummary{{
		ID: "profile-1", Name: "AI 助手 · agent",
		Projects: []AccessReference{{Name: "agent"}},
	}}
	store.projects = []AccessProjectSummary{
		{ID: "project-1", Name: "agent", Status: "active", ProfileID: "profile-1"},
	}
	handler, cookie := newAssistantHandler(t, store, &stubAssistantSetup{}, nil)

	response := postStandaloneForm(t, handler, cookie, "/ui/assistants/project-1/remove", url.Values{
		"confirm": {"1"},
	})
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/ui/assistants/" {
		t.Fatalf("移除应回到列表，状态码=%d Location=%q", response.StatusCode, response.Header.Get("Location"))
	}
	if len(store.revokedProjectIDs) != 1 || len(store.deletedProjectIDs) != 1 || len(store.deleteProfileIDs) != 1 {
		t.Fatalf("移除应吊销并删除项目与专用权限分组：吊销=%#v 删除=%#v 权限分组=%#v",
			store.revokedProjectIDs, store.deletedProjectIDs, store.deleteProfileIDs)
	}
	if len(store.profiles) != 0 {
		t.Fatalf("专用权限分组应删除：%#v", store.profiles)
	}
}
