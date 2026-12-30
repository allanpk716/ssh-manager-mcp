package webui

import (
	"strings"
	"testing"
)

func TestStandaloneServersDoNotShowNextSteps(t *testing.T) {
	access := &nextStepAccessStore{}
	handler, startup, err := New(Config{
		Role:    RoleStandalone,
		Servers: &stubServerSource{rows: []ServerRow{{ID: "srv-1", Name: "web"}}},
		Access:  access,
		Port:    18080,
	})
	if err != nil {
		t.Fatalf("构造单机 Web UI 失败：%v", err)
	}
	session := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := session.Cookies()[0]
	session.Body.Close()

	resp := doGetWithCookie(t, handler, cookie, "/ui/servers/")
	defer resp.Body.Close()
	body := readResponseBody(t, resp)
	if strings.Contains(body, "下一步引导") || strings.Contains(body, "建 Profile 并授权") ||
		strings.Contains(body, "建项目并取令牌") {
		t.Fatalf("单机服务器页不应显示旧下一步引导卡片：\n%s", body)
	}
}

func TestClientAndAuthorityHomeDoNotShowNextSteps(t *testing.T) {
	client, clientStartup, err := New(Config{
		Role:    RoleClient,
		Servers: &stubServerSource{rows: []ServerRow{{Name: "客户端服务器"}}},
		Port:    18080,
	})
	if err != nil {
		t.Fatalf("构造客户端 Web UI 失败：%v", err)
	}
	clientSession := exchangeStartupToken(t, client, clientStartup.URL("127.0.0.1:18080"))
	clientCookie := clientSession.Cookies()[0]
	clientSession.Body.Close()
	clientHome := readResponseBody(t, doGetWithCookie(t, client, clientCookie, "/ui/"))
	if strings.Contains(clientHome, "下一步引导") {
		t.Fatalf("客户端首页不应显示下一步引导：\n%s", clientHome)
	}

	authority, _, err := NewAuthority(Config{
		Role:         RoleServer,
		Servers:      &stubServerSource{rows: []ServerRow{{Name: "权威端服务器"}}},
		Access:       &stubAccessStore{},
		Auth:         &fakeAuthorityAuth{passwordSet: true, password: "correct-password"},
		AllowedHosts: []string{"127.0.0.1"},
		Port:         7879,
	})
	if err != nil {
		t.Fatalf("构造权威端 Web UI 失败：%v", err)
	}
	authorityCookie := authoritySuccessfulLogin(t, authority, "127.0.0.1:7879", "correct-password")
	authorityHome := readResponseBody(t, authorityGet(t, authority, "127.0.0.1:7879", "/ui/", authorityCookie))
	if strings.Contains(authorityHome, "下一步引导") {
		t.Fatalf("权威端首页不应显示下一步引导：\n%s", authorityHome)
	}
}

type nextStepAccessStore struct {
	*stubAccessStore
	profiles []AccessProfileSummary
	projects []AccessProjectSummary
}

func (s *nextStepAccessStore) ListProfiles() ([]AccessProfileSummary, error) {
	return s.profiles, nil
}

func (s *nextStepAccessStore) ListClients() ([]ClientSummary, error) {
	return nil, nil
}

func (s *nextStepAccessStore) ListProjects(bool) ([]AccessProjectSummary, error) {
	return s.projects, nil
}
