package webui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

type stubAccessStore struct {
	profiles       []AccessProfileSummary
	addName        string
	addSrc         AccessWriteSource
	deleteID       string
	deleteSrc      AccessWriteSource
	deleteInUse    *AccessProfileInUse
	deleteErr      error
	grantProfileID string
	grantExpected  []string
	grantDesired   []string
	grantSrc       AccessWriteSource
	grantResult    AccessGrantChange
	grantConflict  *AccessGrantConflict
	grantErr       error

	serverProfilePreviewResult ServerProfileAuthorizationPreview
	serverProfilePreviewErr    error
	serverProfileServerID      string
	serverProfileDesired       []string
	serverProfileSummary       string
	serverProfileSrc           AccessWriteSource
	serverProfileApplyResult   ServerProfileAuthorizationApplyResult
	serverProfileApplyConflict *ServerProfileAuthorizationConflict
	serverProfileApplyErr      error

	addDeviceName         string
	addDeviceProfile      string
	addDeviceURL          string
	addDeviceSrc          AccessWriteSource
	addDeviceResult       AccessDeviceCodeResult
	addDeviceErr          error
	clients               []ClientSummary
	client                *ClientDetail
	clientDetailID        string
	clientProfilePreview  *ClientProfilePreview
	previewClientID       string
	previewProfileID      string
	changeProfileClientID string
	changeProfileExpected string
	changeProfileDesired  string
	changeProfileSrc      AccessWriteSource
	changeProfileErr      error
	machineChoices        []ClientMachineChoice
	linkMachineClientID   string
	linkMachineID         string
	linkMachineSrc        AccessWriteSource
	linkMachineErr        error
	createMachineClientID string
	createMachineName     string
	createMachineSite     string
	createMachineSrc      AccessWriteSource
	createMachineErr      error
	removeClientID        string
	removeClientSrc       AccessWriteSource
	removeClientErr       error

	pairings              []AccessPairingSummary
	approvePairingID      string
	approveProfile        string
	approveCompared       bool
	approveAllowForeign   bool
	approveSrc            AccessWriteSource
	approveErr            error
	approveServers        []string
	approveWithServerID   string
	approveWithServersErr error
	rejectPairingID       string
	rejectSrc             AccessWriteSource
	rejectErr             error
}

func (s *stubAccessStore) ListProfiles() ([]AccessProfileSummary, error) {
	if s.profiles == nil {
		return nil, nil
	}
	return s.profiles, nil
}

func (s *stubAccessStore) AddProfile(name string, source AccessWriteSource) (string, error) {
	s.addName = name
	s.addSrc = source
	return "new-profile", nil
}

func (s *stubAccessStore) AddProfileWithServers(name string, serverIDs []string, source AccessWriteSource) (string, error) {
	s.addName = name
	s.addSrc = source
	s.grantDesired = append([]string(nil), serverIDs...)
	return "new-profile", nil
}

func (s *stubAccessStore) DeleteProfile(id string, source AccessWriteSource) (*AccessProfileInUse, error) {
	s.deleteID = id
	s.deleteSrc = source
	return s.deleteInUse, s.deleteErr
}

func (s *stubAccessStore) AddDeviceCode(name, profile, serveURL string, source AccessWriteSource) (AccessDeviceCodeResult, error) {
	s.addDeviceName = name
	s.addDeviceProfile = profile
	s.addDeviceURL = serveURL
	s.addDeviceSrc = source
	return s.addDeviceResult, s.addDeviceErr
}

func (s stubAccessStore) ListClients() ([]ClientSummary, error) {
	if s.clients == nil {
		return nil, nil
	}
	return s.clients, nil
}

func (s *stubAccessStore) ClientDetail(id string) (*ClientDetail, error) {
	s.clientDetailID = id
	if s.client == nil {
		return nil, nil
	}
	return s.client, nil
}

func (s *stubAccessStore) PreviewClientProfileChange(id, profileID string) (*ClientProfilePreview, error) {
	s.previewClientID = id
	s.previewProfileID = profileID
	if s.clientProfilePreview == nil {
		return nil, nil
	}
	return s.clientProfilePreview, nil
}

func (s *stubAccessStore) ChangeClientProfile(id, expectedProfileID, desiredProfileID string, source AccessWriteSource) error {
	s.changeProfileClientID = id
	s.changeProfileExpected = expectedProfileID
	s.changeProfileDesired = desiredProfileID
	s.changeProfileSrc = source
	return s.changeProfileErr
}

func (s *stubAccessStore) ListClientMachineChoices(id string) ([]ClientMachineChoice, error) {
	if s.machineChoices == nil {
		return nil, nil
	}
	return s.machineChoices, nil
}

func (s *stubAccessStore) LinkClientMachine(id, machineID string, source AccessWriteSource) error {
	s.linkMachineClientID = id
	s.linkMachineID = machineID
	s.linkMachineSrc = source
	return s.linkMachineErr
}

func (s *stubAccessStore) CreateAndLinkClientMachine(id, machineName, sitePath string, source AccessWriteSource) error {
	s.createMachineClientID = id
	s.createMachineName = machineName
	s.createMachineSite = sitePath
	s.createMachineSrc = source
	return s.createMachineErr
}

func (s *stubAccessStore) RemoveClient(id string, source AccessWriteSource) error {
	s.removeClientID = id
	s.removeClientSrc = source
	return s.removeClientErr
}

func (s *stubAccessStore) SetServerGrants(profileID string, expected, desired []string, source AccessWriteSource) (AccessGrantChange, *AccessGrantConflict, error) {
	s.grantProfileID = profileID
	s.grantExpected = append([]string(nil), expected...)
	s.grantDesired = append([]string(nil), desired...)
	s.grantSrc = source
	return s.grantResult, s.grantConflict, s.grantErr
}

func (s *stubAccessStore) PreviewServerProfileAuthorization(serverID string, desired []string) (ServerProfileAuthorizationPreview, error) {
	return s.serverProfilePreviewResult, s.serverProfilePreviewErr
}

func (s *stubAccessStore) ApplyServerProfileAuthorization(serverID string, desired []string, summary string, source AccessWriteSource) (ServerProfileAuthorizationApplyResult, *ServerProfileAuthorizationConflict, error) {
	s.serverProfileServerID = serverID
	s.serverProfileDesired = append([]string(nil), desired...)
	s.serverProfileSummary = summary
	s.serverProfileSrc = source
	return s.serverProfileApplyResult, s.serverProfileApplyConflict, s.serverProfileApplyErr
}

func (s *stubAccessStore) ListPairingRequests() ([]AccessPairingSummary, error) {
	if s.pairings == nil {
		return nil, nil
	}
	return s.pairings, nil
}

func (s *stubAccessStore) ApprovePairing(id, profile string, compared bool, allowForeignTarget bool, source AccessWriteSource) error {
	s.approvePairingID = id
	s.approveProfile = profile
	s.approveCompared = compared
	s.approveAllowForeign = allowForeignTarget
	s.approveSrc = source
	return s.approveErr
}

func (s *stubAccessStore) ApprovePairingWithServers(id string, servers []string, profile string, compared bool, allowForeignTarget bool, source AccessWriteSource) error {
	s.approveWithServerID = id
	s.approveServers = append([]string(nil), servers...)
	s.approveProfile = profile
	s.approveCompared = compared
	s.approveAllowForeign = allowForeignTarget
	s.approveSrc = source
	if s.approveWithServersErr != nil {
		return s.approveWithServersErr
	}
	return s.approveErr
}

func (s *stubAccessStore) RejectPairing(id string, source AccessWriteSource) error {
	s.rejectPairingID = id
	s.rejectSrc = source
	return s.rejectErr
}

func TestAccessRoutesAndNoticeFollowRole(t *testing.T) {
	standalone, standaloneStartup, err := New(Config{
		Role:    RoleStandalone,
		Servers: &stubServerSource{},
		Access:  &stubAccessStore{},
		Port:    18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI Handler 失败：%v", err)
	}
	standaloneSession := exchangeStartupToken(t, standalone, standaloneStartup.URL("127.0.0.1:18080"))
	standaloneCookie := standaloneSession.Cookies()[0]
	standaloneSession.Body.Close()

	standalonePage := doGetWithCookie(t, standalone, standaloneCookie, "/ui/access/profiles")
	standaloneBody := readResponseBody(t, standalonePage)
	if standalonePage.StatusCode != http.StatusSeeOther || standalonePage.Header.Get("Location") != "/ui/authorization/profiles" {
		t.Fatalf("旧 Profile 地址应重定向到授权子页，状态码=%d 跳转=%q 页面：\n%s",
			standalonePage.StatusCode, standalonePage.Header.Get("Location"), standaloneBody)
	}
	for _, path := range []string{"/ui/access/pairing", "/ui/access/device-codes"} {
		resp := doGetWithCookie(t, standalone, standaloneCookie, path)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("单机不应有配对或设备码页面，%s 状态码=%d", path, resp.StatusCode)
		}
	}

	client, clientStartup, err := New(Config{
		Role:    RoleClient,
		Servers: &stubServerSource{},
		Port:    18080,
	})
	if err != nil {
		t.Fatalf("构造电脑 Web UI Handler 失败：%v", err)
	}
	clientSession := exchangeStartupToken(t, client, clientStartup.URL("127.0.0.1:18080"))
	clientCookie := clientSession.Cookies()[0]
	clientSession.Body.Close()

	clientPage := doGetWithCookie(t, client, clientCookie, "/ui/access/")
	clientBody := readResponseBody(t, clientPage)
	if clientPage.StatusCode != http.StatusOK || !strings.Contains(clientBody, "权限分组、配对、电脑与 MCP 访问令牌在中心机管理") {
		t.Fatalf("电脑访问区域应只有中心机提示，状态码=%d 页面：\n%s", clientPage.StatusCode, clientBody)
	}
	for _, target := range []string{
		"/ui/access/profiles", "/ui/access/profiles/p-1/grants", "/ui/access/pairing",
	} {
		resp := doGetWithCookie(t, client, clientCookie, target)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("电脑不应有访问数据页面，%s 状态码=%d", target, resp.StatusCode)
		}
	}
	clientNotice := doGetWithCookie(t, client, clientCookie, "/ui/access/")
	clientNoticeBody := readResponseBody(t, clientNotice)
	clientCSRF := hiddenInputMetaOrHiddenValue(t, clientNoticeBody)
	for _, target := range []string{
		"/ui/access/profiles", "/ui/access/profiles/delete", "/ui/access/profiles/p-1/grants",
	} {
		resp := postAccessWrite(t, client, clientCookie, target, url.Values{}, "http://127.0.0.1:18080", clientCSRF)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("电脑访问写路由 %s 应返回 404，状态码=%d", target, resp.StatusCode)
		}
	}

	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password", now: time.Unix(1800000000, 0)}
	server, _, err := NewAuthority(Config{
		Role:         RoleServer,
		Servers:      &stubServerSource{},
		Access:       &stubAccessStore{},
		Auth:         auth,
		AllowedHosts: []string{"127.0.0.1"},
		Port:         7879,
		Now:          func() time.Time { return auth.now },
	})
	if err != nil {
		t.Fatalf("构造中心机 Web UI Handler 失败：%v", err)
	}
	serverCookie := authoritySuccessfulLogin(t, server, "127.0.0.1:7879", "correct-password")
	serverPage := authorityGet(t, server, "127.0.0.1:7879", "/ui/authorization/profiles", serverCookie)
	serverBody := readResponseBody(t, serverPage)
	if serverPage.StatusCode != http.StatusOK || !strings.Contains(serverBody, "权限分组（Profile）") {
		t.Fatalf("中心机应打开权限分组页，状态码=%d 页面：\n%s", serverPage.StatusCode, serverBody)
	}
}

func TestAccessNavigationFollowsRoleCapabilities(t *testing.T) {
	standalonePage := loginAndGetList(t, RoleStandalone, []ServerRow{{Name: "web-1"}}, "")
	if !strings.Contains(standalonePage, `href="/ui/assistants/"`) || !strings.Contains(standalonePage, ">AI 助手<") {
		t.Fatalf("单机导航应显示 AI 助手标签：\n%s", standalonePage)
	}
	if strings.Contains(standalonePage, `href="/ui/authorization/"`) || strings.Contains(standalonePage, ">授权<") {
		t.Fatalf("单机一级导航不应显示授权标签：\n%s", standalonePage)
	}
	if strings.Contains(standalonePage, "/ui/access/pairing") || strings.Contains(standalonePage, "/ui/access/device-codes") {
		t.Fatalf("单机导航不应显示配对或设备码入口：\n%s", standalonePage)
	}

	clientPage := loginAndGetList(t, RoleClient, []ServerRow{{Name: "web-1"}}, "")
	if strings.Contains(clientPage, `>授权<`) {
		t.Fatalf("客户端导航不应显示授权标签：\n%s", clientPage)
	}
	if !strings.Contains(clientPage, `href="/ui/assistants/"`) || !strings.Contains(clientPage, ">AI 助手<") {
		t.Fatalf("客户端导航应显示 AI 助手标签：\n%s", clientPage)
	}
	if strings.Contains(clientPage, `<a href="/ui/access/profiles">Profile</a>`) {
		t.Fatalf("电脑导航不应显示 Profile 数据入口：\n%s", clientPage)
	}

	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password", now: time.Unix(1800000000, 0)}
	server, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: &stubServerSource{}, Access: &stubAccessStore{}, Auth: auth,
		AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
		Now: func() time.Time { return auth.now },
	})
	if err != nil {
		t.Fatalf("构造中心机 Web UI Handler 失败：%v", err)
	}
	cookie := authoritySuccessfulLogin(t, server, "127.0.0.1:7879", "correct-password")
	serverPageResponse := authorityGet(t, server, "127.0.0.1:7879", "/ui/authorization/profiles", cookie)
	serverPage := readResponseBody(t, serverPageResponse)
	if !strings.Contains(serverPage, `href="/ui/more/" aria-current="page"`) || !strings.Contains(serverPage, ">电脑<") {
		t.Fatalf("中心机授权子页应归入“更多”导航：\n%s", serverPage)
	}
	if strings.Contains(serverPage, ">授权<") {
		t.Fatalf("中心机一级导航不应显示授权标签：\n%s", serverPage)
	}
}

func TestProfilePageListsGrantsAndReferences(t *testing.T) {
	handler, startup, err := New(Config{
		Role: RoleStandalone,
		Servers: &stubServerSource{rows: []ServerRow{
			{Name: "web-1"}, {Name: "db-1"}, {Name: "bastion"},
		}},
		Access: &stubAccessStore{profiles: []AccessProfileSummary{{
			ID:          "profile-1",
			Name:        "运维",
			Servers:     []AccessServerRef{{ID: "server-web", Name: "web-1"}},
			Projects:    []AccessReference{{Name: "项目甲", Status: "active"}},
			DeviceCodes: []AccessReference{{Name: "笔记本", Status: "active"}},
		}}, clients: []ClientSummary{{
			ID: "client-1", Name: "笔记本", ProfileID: "profile-1", ProfileName: "运维",
		}}},
		Port: 18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI Handler 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	response := doGetWithCookie(t, handler, cookie, "/ui/authorization/profiles")
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("权限分组（Profile）页状态码=%d 页面：\n%s", response.StatusCode, body)
	}
	for _, want := range []string{
		"运维", "1 台服务器", "1 台电脑", "新建分组",
		`href="/ui/authorization/profiles/profile-1"`, `value="profile-1"`,
		`<button type="submit" class="danger-link">删除</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("权限分组（Profile）页应包含 %q：\n%s", want, body)
		}
	}
	for _, forbidden := range []string{"项目令牌", "设备码", "站点", "网络成员", "登录条目", "兜底主机", "cache token"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("权限分组（Profile）页不应出现 %q：\n%s", forbidden, body)
		}
	}
}

func TestProfilePageAddsProfileThroughAccessStore(t *testing.T) {
	store := &stubAccessStore{}
	handler, startup, err := New(Config{
		Role:    RoleStandalone,
		Servers: &stubServerSource{},
		Access:  store,
		Port:    18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI Handler 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	response := postStandaloneForm(t, handler, cookie, "/ui/access/profiles", url.Values{
		"name": {"team-a"},
	})
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/ui/authorization/profiles" {
		t.Fatalf("新增 profile 应回到列表，状态码=%d 跳转=%q 页面：\n%s", response.StatusCode, response.Header.Get("Location"), body)
	}
	if store.addName != "team-a" {
		t.Fatalf("新增请求应传给访问管理来源，实际 name=%q", store.addName)
	}
	if store.addSrc.RemoteAddress != "198.51.100.9" {
		t.Fatalf("新增请求应带来源地址，实际 %+v", store.addSrc)
	}
}

func TestProfilePageDeletesProfileThroughAccessStore(t *testing.T) {
	store := &stubAccessStore{}
	handler, startup, err := New(Config{
		Role:    RoleStandalone,
		Servers: &stubServerSource{},
		Access:  store,
		Port:    18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI Handler 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	response := postStandaloneForm(t, handler, cookie, "/ui/access/profiles/delete", url.Values{
		"profile_id": {"profile-1"},
	})
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/ui/authorization/profiles" {
		t.Fatalf("删除 profile 应回到列表，状态码=%d 跳转=%q 页面：\n%s", response.StatusCode, response.Header.Get("Location"), body)
	}
	if store.deleteID != "profile-1" || store.deleteSrc.RemoteAddress != "198.51.100.9" {
		t.Fatalf("删除请求应传给访问管理来源，实际 id=%q source=%+v", store.deleteID, store.deleteSrc)
	}
}

func TestProfilePageShowsReferencedProfileDeleteRefusal(t *testing.T) {
	store := &stubAccessStore{
		profiles: []AccessProfileSummary{{ID: "profile-1", Name: "运维"}},
		deleteInUse: &AccessProfileInUse{
			ProfileName: "运维",
			Projects:    []string{"项目甲"},
			DeviceCodes: []string{"笔记本"},
		},
	}
	handler, startup, err := New(Config{
		Role:    RoleStandalone,
		Servers: &stubServerSource{},
		Access:  store,
		Port:    18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI Handler 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	response := postStandaloneForm(t, handler, cookie, "/ui/access/profiles/delete", url.Values{
		"profile_id": {"profile-1"},
	})
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/ui/authorization/profiles" {
		t.Fatalf("被引用的 profile 删除应回到列表并显示拒绝原因，状态码=%d 跳转=%q 页面：\n%s",
			response.StatusCode, response.Header.Get("Location"), body)
	}
	list := doGetWithCookie(t, handler, cookie, "/ui/authorization/profiles")
	listBody := readResponseBody(t, list)
	for _, want := range []string{"仍被引用，不能删除", "运维"} {
		if !strings.Contains(listBody, want) {
			t.Fatalf("删除被拒后的列表应包含 %q：\n%s", want, listBody)
		}
	}
}

func TestGrantFormPrechecksCurrentServers(t *testing.T) {
	handler, startup, err := New(Config{
		Role: RoleStandalone,
		Servers: &stubServerSource{rows: []ServerRow{
			{ID: "server-web", Name: "web-1"}, {ID: "server-db", Name: "db-1"},
		}},
		Access: &stubAccessStore{profiles: []AccessProfileSummary{{
			ID:      "profile-1",
			Name:    "运维",
			Servers: []AccessServerRef{{ID: "server-web", Name: "web-1"}},
		}}},
		Port: 18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI Handler 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	response := doGetWithCookie(t, handler, cookie, "/ui/access/profiles/profile-1/grants")
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusSeeOther ||
		response.Header.Get("Location") != "/ui/authorization/profiles/profile-1/servers" {
		t.Fatalf("旧授权表单地址应重定向到服务器勾选页，状态码=%d 跳转=%q 页面：\n%s",
			response.StatusCode, response.Header.Get("Location"), body)
	}
	selection := doGetWithCookie(t, handler, cookie, "/ui/authorization/profiles/profile-1/servers")
	body = readResponseBody(t, selection)
	if selection.StatusCode != http.StatusOK {
		t.Fatalf("服务器勾选页状态码=%d 页面：\n%s", selection.StatusCode, body)
	}
	for _, want := range []string{
		`<input type="checkbox" name="server" value="server-web" checked>`,
		`<input type="checkbox" name="server" value="server-db">`,
		`<input type="hidden" name="expected" value="server-web">`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("服务器勾选页应包含 %q：\n%s", want, body)
		}
	}
	_ = body
}

func TestGrantFormSubmitsFullSetAndShowsSummary(t *testing.T) {
	store := &stubAccessStore{profiles: []AccessProfileSummary{{
		ID:      "profile-1",
		Name:    "运维",
		Servers: []AccessServerRef{{ID: "server-web", Name: "web-1"}},
	}}}
	store.grantResult = AccessGrantChange{
		Added:   []AccessServerRef{{ID: "server-db", Name: "db-1"}},
		Removed: []AccessServerRef{{ID: "server-web", Name: "web-1"}},
	}
	handler, startup, err := New(Config{
		Role: RoleStandalone,
		Servers: &stubServerSource{rows: []ServerRow{
			{ID: "server-web", Name: "web-1"}, {ID: "server-db", Name: "db-1"},
		}},
		Access: store,
		Port:   18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI Handler 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	response := postStandaloneForm(t, handler, cookie, "/ui/access/profiles/profile-1/grants", url.Values{
		"expected": {"server-web"}, "server": {"server-db"},
	})
	body := readResponseBody(t, response)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/ui/authorization/profiles" {
		t.Fatalf("提交授权应回到列表，状态码=%d 跳转=%q 页面：\n%s", response.StatusCode, response.Header.Get("Location"), body)
	}
	if store.grantProfileID != "profile-1" ||
		strings.Join(store.grantExpected, ",") != "server-web" ||
		strings.Join(store.grantDesired, ",") != "server-db" ||
		store.grantSrc.RemoteAddress != "198.51.100.9" {
		t.Fatalf("授权提交参数不正确：%+v", store)
	}

	list := doGetWithCookie(t, handler, cookie, "/ui/authorization/profiles")
	listBody := readResponseBody(t, list)
	if !strings.Contains(listBody, "已保存 运维 的授权：新增 1 台，移除 1 台") {
		t.Fatalf("授权提交后应显示结果摘要：\n%s", listBody)
	}
}

func TestGrantConflictRendersLatestServerSet(t *testing.T) {
	store := &stubAccessStore{profiles: []AccessProfileSummary{{
		ID:      "profile-1",
		Name:    "运维",
		Servers: []AccessServerRef{{ID: "server-web", Name: "web-1"}},
	}}}
	store.grantConflict = &AccessGrantConflict{
		ProfileName: "运维",
		Current:     []AccessServerRef{{ID: "server-db", Name: "db-1"}},
	}
	handler, startup, err := New(Config{
		Role: RoleStandalone,
		Servers: &stubServerSource{rows: []ServerRow{
			{ID: "server-web", Name: "web-1"}, {ID: "server-db", Name: "db-1"},
		}},
		Access: store,
		Port:   18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI Handler 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	response := postStandaloneForm(t, handler, cookie, "/ui/access/profiles/profile-1/grants", url.Values{
		"expected": {"server-web"}, "server": {"server-db"},
	})
	body := readResponseBody(t, response)
	conflictTarget := "/ui/authorization/profiles/profile-1/servers?conflict=1"
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != conflictTarget {
		t.Fatalf("授权冲突应回到勾选页重新核对，状态码=%d 跳转=%q 页面：\n%s",
			response.StatusCode, response.Header.Get("Location"), body)
	}
	selection := doGetWithCookie(t, handler, cookie, conflictTarget)
	selectionBody := readResponseBody(t, selection)
	for _, want := range []string{
		"授权已被其他入口修改", `<input type="checkbox" name="server" value="server-web" checked>`,
	} {
		if !strings.Contains(selectionBody, want) {
			t.Fatalf("授权冲突后的勾选页应包含 %q：\n%s", want, selectionBody)
		}
	}
}

func TestAuthorityGrantAdditionRequiresReverifyAndPreservesSelection(t *testing.T) {
	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password", now: time.Unix(1800000000, 0)}
	store := &stubAccessStore{profiles: []AccessProfileSummary{{
		ID:      "profile-1",
		Name:    "运维",
		Servers: []AccessServerRef{{ID: "server-web", Name: "web-1"}},
	}}}
	handler, _, err := NewAuthority(Config{
		Role: RoleServer,
		Servers: &stubServerSource{rows: []ServerRow{
			{ID: "server-web", Name: "web-1"}, {ID: "server-db", Name: "db-1"},
		}},
		Access:                 store,
		Auth:                   auth,
		AllowedHosts:           []string{"127.0.0.1"},
		Port:                   7879,
		CertificateFingerprint: "sha256:0123456789abcdef",
		Now:                    func() time.Time { return auth.now },
	})
	if err != nil {
		t.Fatalf("构造中心机 Web UI Handler 失败：%v", err)
	}
	cookie := authoritySuccessfulLogin(t, handler, "127.0.0.1:7879", "correct-password")
	auth.now = auth.now.Add(6 * time.Minute)

	grantsPage := authorityGet(t, handler, "127.0.0.1:7879", "/ui/authorization/profiles/profile-1/servers", cookie)
	grantsBody := readResponseBody(t, grantsPage)
	resumePath := "/ui/authorization/profiles/profile-1/servers?" + url.Values{
		"server": {"server-web", "server-db"}, "mode": {"add"}, "return_to": {"/ui/servers/"},
	}.Encode()
	csrfToken := hiddenInputValue(t, grantsBody, "csrf_token")

	rejected := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/access/profiles/profile-1/grants", url.Values{
		"csrf_token": {csrfToken}, "expected": {"server-web"}, "server": {"server-db"},
		"mode": {"add"}, "return_to": {"/ui/servers/"},
	}, cookie)
	rejectedBody := readResponseBody(t, rejected)
	rejectedReverifyLink := `/ui/reverify?next=` + url.QueryEscape(resumePath)
	if rejected.StatusCode != http.StatusSeeOther || rejected.Header.Get("Location") != rejectedReverifyLink {
		t.Fatalf("含新增授权的提交应先重新验证，状态码=%d 跳转=%q 页面：\n%s", rejected.StatusCode, rejected.Header.Get("Location"), rejectedBody)
	}
	if store.grantProfileID != "" {
		t.Fatalf("未重新验证时不应调用访问管理模块，实际调用 profile=%q", store.grantProfileID)
	}

	reverifyPage := authorityGet(t, handler, "127.0.0.1:7879", "/ui/reverify?next="+url.QueryEscape(resumePath), cookie)
	reverifyBody := readResponseBody(t, reverifyPage)
	reverifyCSRF := hiddenInputValue(t, reverifyBody, "csrf_token")
	reverified := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/reverify", url.Values{
		"csrf_token": {reverifyCSRF}, "password": {"correct-password"}, "next": {resumePath},
	}, cookie)
	reverifiedBody := readResponseBody(t, reverified)
	if reverified.StatusCode != http.StatusSeeOther || reverified.Header.Get("Location") != resumePath {
		t.Fatalf("重新验证后应回到保留选择的授权表单，状态码=%d 跳转=%q 页面：\n%s", reverified.StatusCode, reverified.Header.Get("Location"), reverifiedBody)
	}

	resumed := authorityGet(t, handler, "127.0.0.1:7879", resumePath, cookie)
	resumedBody := readResponseBody(t, resumed)
	if !strings.Contains(resumedBody, `<input type="checkbox" name="server" value="server-db" checked>`) ||
		!strings.Contains(resumedBody, `<input type="checkbox" name="server" value="server-web" checked>`) ||
		!strings.Contains(resumedBody, "新增 1 台、移除 0 台") {
		t.Fatalf("重新验证后应按追加模式保留原服务器：\n%s", resumedBody)
	}
	resumedCSRF := hiddenInputValue(t, resumedBody, "csrf_token")
	store.grantResult = AccessGrantChange{Added: []AccessServerRef{{ID: "server-db", Name: "db-1"}}}
	accepted := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/access/profiles/profile-1/grants", url.Values{
		"csrf_token": {resumedCSRF}, "expected": {"server-web"}, "server": {"server-db"},
		"mode": {"add"}, "return_to": {"/ui/servers/"},
	}, cookie)
	acceptedBody := readResponseBody(t, accepted)
	if accepted.StatusCode != http.StatusSeeOther || store.grantProfileID != "profile-1" {
		t.Fatalf("重新验证后应提交授权，状态码=%d 调用=%q 页面：\n%s", accepted.StatusCode, store.grantProfileID, acceptedBody)
	}
	if strings.Join(store.grantDesired, ",") != "server-web,server-db" || accepted.Header.Get("Location") != "/ui/servers/" {
		t.Fatalf("追加模式重新验证后应保存并集并回服务器列表，desired=%v Location=%q",
			store.grantDesired, accepted.Header.Get("Location"))
	}
}

func TestAuthorityProfileReverificationRules(t *testing.T) {
	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password", now: time.Unix(1800000000, 0)}
	store := &stubAccessStore{profiles: []AccessProfileSummary{{
		ID:      "profile-1",
		Name:    "运维",
		Servers: []AccessServerRef{{ID: "server-web", Name: "web-1"}, {ID: "server-db", Name: "db-1"}},
	}}}
	handler, _, err := NewAuthority(Config{
		Role: RoleServer,
		Servers: &stubServerSource{rows: []ServerRow{
			{ID: "server-web", Name: "web-1"}, {ID: "server-db", Name: "db-1"},
		}},
		Access:                 store,
		Auth:                   auth,
		AllowedHosts:           []string{"127.0.0.1"},
		Port:                   7879,
		CertificateFingerprint: "sha256:0123456789abcdef",
		Now:                    func() time.Time { return auth.now },
	})
	if err != nil {
		t.Fatalf("构造中心机 Web UI Handler 失败：%v", err)
	}
	cookie := authoritySuccessfulLogin(t, handler, "127.0.0.1:7879", "correct-password")
	auth.now = auth.now.Add(6 * time.Minute)
	profilesPage := authorityGet(t, handler, "127.0.0.1:7879", "/ui/authorization/profiles", cookie)
	profilesBody := readResponseBody(t, profilesPage)
	csrfToken := hiddenInputValue(t, profilesBody, "csrf_token")

	added := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/access/profiles", url.Values{
		"csrf_token": {csrfToken}, "name": {"team-a"},
	}, cookie)
	addedBody := readResponseBody(t, added)
	addRedirect := `/ui/reverify?next=` + url.QueryEscape("/ui/authorization/profiles")
	if added.StatusCode != http.StatusSeeOther || added.Header.Get("Location") != addRedirect || store.addName != "" {
		t.Fatalf("新增 profile 应先重新验证，状态码=%d 跳转=%q 调用=%q 页面：\n%s",
			added.StatusCode, added.Header.Get("Location"), store.addName, addedBody)
	}

	addReverifyPage := authorityGet(t, handler, "127.0.0.1:7879", addRedirect, cookie)
	addReverifyBody := readResponseBody(t, addReverifyPage)
	addReverified := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/reverify", url.Values{
		"csrf_token": {hiddenInputValue(t, addReverifyBody, "csrf_token")},
		"password":   {"correct-password"}, "next": {"/ui/authorization/profiles"},
	}, cookie)
	if addReverified.StatusCode != http.StatusSeeOther {
		t.Fatalf("新增 profile 重新验证失败，状态码=%d：%s", addReverified.StatusCode, readResponseBody(t, addReverified))
	}
	added = authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/access/profiles", url.Values{
		"csrf_token": {csrfToken}, "name": {"team-a"},
	}, cookie)
	addedBody = readResponseBody(t, added)
	if added.StatusCode != http.StatusSeeOther || store.addName != "team-a" {
		t.Fatalf("重新验证后应能新增 profile，状态码=%d 调用=%q 页面：\n%s", added.StatusCode, store.addName, addedBody)
	}

	auth.now = auth.now.Add(6 * time.Minute)
	revoked := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/access/profiles/profile-1/grants", url.Values{
		"csrf_token": {csrfToken}, "expected": {"server-web", "server-db"}, "server": {"server-web"},
	}, cookie)
	revokedBody := readResponseBody(t, revoked)
	revokeRedirect := `/ui/reverify?next=` + url.QueryEscape("/ui/authorization/profiles/profile-1/servers?server=server-web")
	if revoked.StatusCode != http.StatusSeeOther || revoked.Header.Get("Location") != revokeRedirect || store.grantProfileID != "" {
		t.Fatalf("纯撤销授权也应先重新验证，状态码=%d 跳转=%q 调用=%q 页面：\n%s",
			revoked.StatusCode, revoked.Header.Get("Location"), store.grantProfileID, revokedBody)
	}

	grantReverifyPage := authorityGet(t, handler, "127.0.0.1:7879", revokeRedirect, cookie)
	grantReverifyBody := readResponseBody(t, grantReverifyPage)
	grantReverified := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/reverify", url.Values{
		"csrf_token": {hiddenInputValue(t, grantReverifyBody, "csrf_token")},
		"password":   {"correct-password"}, "next": {"/ui/authorization/profiles/profile-1/servers?server=server-web"},
	}, cookie)
	if grantReverified.StatusCode != http.StatusSeeOther {
		t.Fatalf("撤销授权重新验证失败，状态码=%d：%s", grantReverified.StatusCode, readResponseBody(t, grantReverified))
	}
	revoked = authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/access/profiles/profile-1/grants", url.Values{
		"csrf_token": {csrfToken}, "expected": {"server-web", "server-db"}, "server": {"server-web"},
	}, cookie)
	revokedBody = readResponseBody(t, revoked)
	if revoked.StatusCode != http.StatusSeeOther || store.grantProfileID != "profile-1" {
		t.Fatalf("重新验证后应能撤销授权，状态码=%d 调用=%q 页面：\n%s", revoked.StatusCode, store.grantProfileID, revokedBody)
	}

	auth.now = auth.now.Add(6 * time.Minute)
	store.deleteID = ""
	deleteRejected := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/access/profiles/delete", url.Values{
		"csrf_token": {csrfToken}, "profile_id": {"profile-1"},
	}, cookie)
	deleteRejectedBody := readResponseBody(t, deleteRejected)
	resumePath := "/ui/authorization/profiles?reverify_delete=profile-1"
	wantRedirect := `/ui/reverify?next=` + url.QueryEscape(resumePath)
	if deleteRejected.StatusCode != http.StatusSeeOther || deleteRejected.Header.Get("Location") != wantRedirect || store.deleteID != "" {
		t.Fatalf("删除 profile 应先重新验证，状态码=%d 跳转=%q 调用=%q 页面：\n%s", deleteRejected.StatusCode, deleteRejected.Header.Get("Location"), store.deleteID, deleteRejectedBody)
	}

	reverifyPage := authorityGet(t, handler, "127.0.0.1:7879", wantRedirect, cookie)
	reverifyBody := readResponseBody(t, reverifyPage)
	reverifyCSRF := hiddenInputValue(t, reverifyBody, "csrf_token")
	reverified := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/reverify", url.Values{
		"csrf_token": {reverifyCSRF}, "password": {"correct-password"}, "next": {resumePath},
	}, cookie)
	reverifiedBody := readResponseBody(t, reverified)
	if reverified.StatusCode != http.StatusSeeOther || reverified.Header.Get("Location") != resumePath {
		t.Fatalf("重新验证后应回到权限分组页，状态码=%d 跳转=%q 页面：\n%s", reverified.StatusCode, reverified.Header.Get("Location"), reverifiedBody)
	}

	resumed := authorityGet(t, handler, "127.0.0.1:7879", resumePath, cookie)
	resumedBody := readResponseBody(t, resumed)
	if !strings.Contains(resumedBody, "删除权限分组前需要重新验证管理密码") {
		t.Fatalf("重新验证返回页应提示删除表单已可提交：\n%s", resumedBody)
	}
	deleted := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/access/profiles/delete", url.Values{
		"csrf_token": {csrfToken}, "profile_id": {"profile-1"},
	}, cookie)
	deletedBody := readResponseBody(t, deleted)
	if deleted.StatusCode != http.StatusSeeOther || store.deleteID != "profile-1" {
		t.Fatalf("重新验证后应能删除 profile，状态码=%d 调用=%q 页面：\n%s", deleted.StatusCode, store.deleteID, deletedBody)
	}
}

func TestAuthorityServerProfileAuthorizationConfirmRequiresReverify(t *testing.T) {
	auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password", now: time.Unix(1800000000, 0)}
	store := &stubAccessStore{}
	handler, _, err := NewAuthority(Config{
		Role: RoleServer, Servers: &stubServerSource{}, Access: store, Auth: auth,
		AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
		Now: func() time.Time { return auth.now },
	})
	if err != nil {
		t.Fatalf("构造中心机 Web UI Handler 失败：%v", err)
	}
	cookie := authoritySuccessfulLogin(t, handler, "127.0.0.1:7879", "correct-password")
	auth.now = auth.now.Add(6 * time.Minute)
	csrfToken := hiddenInputMetaOrHiddenValue(t, readResponseBody(t,
		authorityGet(t, handler, "127.0.0.1:7879", "/ui/", cookie)))

	form := url.Values{
		"csrf_token": {csrfToken}, "server_id": {"server-web"},
		"profile": {"profile-1"}, "summary": {"summary"},
	}
	rejected := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/servers/profile-authorization/confirm", form, cookie)
	wantRedirect := `/ui/reverify?next=` + url.QueryEscape("/ui/servers/server-web")
	if rejected.StatusCode != http.StatusSeeOther || rejected.Header.Get("Location") != wantRedirect || store.serverProfileServerID != "" {
		t.Fatalf("确认权限分组授权应先重新验证，状态码=%d 跳转=%q 调用=%q 页面：\n%s",
			rejected.StatusCode, rejected.Header.Get("Location"), store.serverProfileServerID, readResponseBody(t, rejected))
	}

	reverifyPage := authorityGet(t, handler, "127.0.0.1:7879", wantRedirect, cookie)
	reverifyBody := readResponseBody(t, reverifyPage)
	reverified := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/reverify", url.Values{
		"csrf_token": {hiddenInputValue(t, reverifyBody, "csrf_token")},
		"password":   {"correct-password"}, "next": {"/ui/servers/server-web"},
	}, cookie)
	if reverified.StatusCode != http.StatusSeeOther {
		t.Fatalf("重新验证失败，状态码=%d：%s", reverified.StatusCode, readResponseBody(t, reverified))
	}
	applied := authorityPostForm(t, handler, "127.0.0.1:7879", "/ui/servers/profile-authorization/confirm", form, cookie)
	appliedBody := readResponseBody(t, applied)
	if applied.StatusCode != http.StatusOK || store.serverProfileServerID != "server-web" {
		t.Fatalf("重新验证后应能保存 profile 授权，状态码=%d 调用=%q 页面：\n%s",
			applied.StatusCode, store.serverProfileServerID, appliedBody)
	}
}

func TestAccessWriteRoutesRequireOriginAndCSRFToken(t *testing.T) {
	handler, startup, err := New(Config{
		Role:    RoleStandalone,
		Servers: &stubServerSource{},
		Access:  &stubAccessStore{},
		Port:    18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI Handler 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()
	page := doGetWithCookie(t, handler, cookie, "/ui/authorization/profiles")
	pageBody := readResponseBody(t, page)
	csrfToken := hiddenInputValue(t, pageBody, "csrf_token")

	routes := []struct {
		target string
		form   url.Values
	}{
		{"/ui/access/profiles", url.Values{"name": {"team-a"}}},
		{"/ui/access/profiles/delete", url.Values{"profile_id": {"profile-1"}}},
		{"/ui/access/profiles/profile-1/grants", url.Values{"expected": {"server-web"}, "server": {"server-db"}}},
		{"/ui/servers/profile-authorization/preview", url.Values{"server_id": {"server-web"}}},
		{"/ui/servers/profile-authorization/confirm", url.Values{"server_id": {"server-web"}, "summary": {"summary"}}},
		{"/ui/access/device-codes", url.Values{"name": {"laptop"}, "profile": {"profile-1"}}},
		{"/ui/access/device-codes/device-1/revoke", url.Values{}},
	}
	for _, route := range routes {
		missing := postAccessWrite(t, handler, cookie, route.target, route.form, "http://127.0.0.1:18080", "")
		missingBody := readResponseBody(t, missing)
		if missing.StatusCode != http.StatusForbidden {
			t.Fatalf("%s 缺少防跨站请求伪造令牌应返回 403，状态码=%d 页面：\n%s", route.target, missing.StatusCode, missingBody)
		}
		wrongOrigin := postAccessWrite(t, handler, cookie, route.target, route.form, "https://evil.example", csrfToken)
		wrongOriginBody := readResponseBody(t, wrongOrigin)
		if wrongOrigin.StatusCode != http.StatusForbidden {
			t.Fatalf("%s 来源不对应返回 403，状态码=%d 页面：\n%s", route.target, wrongOrigin.StatusCode, wrongOriginBody)
		}
	}
}

func TestWritableRolesRequireAccessStore(t *testing.T) {
	_, _, err := New(Config{
		Role:    RoleStandalone,
		Servers: &stubServerSource{},
		Port:    18080,
	})
	if err == nil || !strings.Contains(err.Error(), "访问管理来源") {
		t.Fatalf("单机缺少访问管理来源应报错，实际：%v", err)
	}

	_, _, err = NewAuthority(Config{
		Role:         RoleServer,
		Servers:      &stubServerSource{},
		Auth:         &fakeAuthorityAuth{},
		AllowedHosts: []string{"127.0.0.1"},
		Port:         7879,
	})
	if err == nil || !strings.Contains(err.Error(), "访问管理来源") {
		t.Fatalf("中心机缺少访问管理来源应报错，实际：%v", err)
	}

	_, _, err = New(Config{
		Role:    RoleClient,
		Servers: &stubServerSource{},
		Port:    18080,
	})
	if err != nil {
		t.Fatalf("电脑不需要访问管理数据，构造不应报错：%v", err)
	}
}

func postAccessWrite(t *testing.T, handler http.Handler, cookie *http.Cookie, target string, form url.Values, origin, csrfToken string) *http.Response {
	t.Helper()
	if csrfToken != "" {
		form.Set("csrf_token", csrfToken)
	}
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Host = "127.0.0.1:18080"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Result()
}

func doGetWithCookie(t *testing.T, handler http.Handler, cookie *http.Cookie, target string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Host = "127.0.0.1:18080"
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Result()
}

func readResponseBody(t *testing.T, response *http.Response) string {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatalf("读取响应正文失败：%v", err)
	}
	return string(body)
}

func postStandaloneForm(t *testing.T, handler http.Handler, cookie *http.Cookie, target string, form url.Values) *http.Response {
	t.Helper()
	page := doGetWithCookie(t, handler, cookie, "/ui/authorization/profiles")
	pageBody := readResponseBody(t, page)
	match := regexp.MustCompile(`<input type="hidden" name="csrf_token" value="([^"]+)"`).FindStringSubmatch(pageBody)
	if match == nil {
		t.Fatalf("权限分组（Profile）页缺少防跨站请求伪造令牌：\n%s", pageBody)
	}
	form.Set("csrf_token", match[1])
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Host = "127.0.0.1:18080"
	req.RemoteAddr = "198.51.100.9:45678"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://127.0.0.1:18080")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Result()
}

func hiddenInputValue(t *testing.T, body, name string) string {
	t.Helper()
	pattern := regexp.MustCompile(`<input type="hidden" name="` + regexp.QuoteMeta(name) + `" value="([^"]*)">`)
	match := pattern.FindStringSubmatch(body)
	if match == nil {
		t.Fatalf("页面缺少隐藏字段 %q：\n%s", name, body)
	}
	return match[1]
}

func hiddenInputMetaOrHiddenValue(t *testing.T, body string) string {
	t.Helper()
	match := regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)">`).FindStringSubmatch(body)
	if match == nil {
		t.Fatalf("页面缺少防跨站请求伪造令牌：\n%s", body)
	}
	return match[1]
}
