package webui

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestMoreNavigationHighlightsAdvancedPagesForAllRoles(t *testing.T) {
	commonPaths := []string{
		"/ui/authorization/profiles",
		"/ui/secrets/",
		"/ui/shares/",
		"/ui/command-policy/",
		"/ui/software-inventory/",
		"/ui/more/locations-networks/",
		"/ui/topology/",
		"/ui/ops/access-tokens",
		"/ui/ops/backup",
		"/ui/ops/settings",
	}
	clientPaths := []string{
		"/ui/command-policy/",
		"/ui/topology/",
		"/ui/ops/update",
		"/ui/ops/client-audit",
	}

	cases := []struct {
		role  Role
		paths []string
	}{
		{role: RoleStandalone, paths: commonPaths},
		{role: RoleServer, paths: commonPaths},
		{role: RoleClient, paths: clientPaths},
	}
	for _, tc := range cases {
		if tc.role == RoleServer {
			auth := &fakeAuthorityAuth{passwordSet: true, password: "correct-password"}
			server, _, err := NewAuthority(Config{
				Role: RoleServer, Servers: &stubServerSource{}, Access: &stubAccessStore{},
				Secrets: authorizationSecretSource{}, Shares: authorizationShareSource{},
				CommandPolicy: &stubCommandPolicySource{}, SoftwareInventory: &stubSoftwareInventorySource{},
				Topology: &stubTopologySource{data: &TopologyData{}}, Ops: &stubOpsStore{}, Auth: auth,
				AllowedHosts: []string{"127.0.0.1"}, Port: 7879,
				Now: func() time.Time { return auth.now },
			})
			if err != nil {
				t.Fatalf("构造中心机 Web UI 失败：%v", err)
			}
			authorityCookie := authoritySuccessfulLogin(t, server, "127.0.0.1:7879", "correct-password")
			for _, path := range tc.paths {
				response := authorityGet(t, server, "127.0.0.1:7879", path, authorityCookie)
				body := readResponseBody(t, response)
				if response.StatusCode != http.StatusOK {
					t.Fatalf("角色 %d 打开 %s 失败，状态码=%d：\n%s", tc.role, path, response.StatusCode, body)
				}
				if !strings.Contains(body, `href="/ui/more/" aria-current="page"`) {
					t.Fatalf("角色 %d 在 %s 应高亮“更多”导航：\n%s", tc.role, path, body)
				}
			}
			continue
		}

		ui, startup, err := New(Config{
			Role: tc.role, Servers: &stubServerSource{}, Access: &stubAccessStore{},
			Secrets: authorizationSecretSource{}, Shares: authorizationShareSource{},
			CommandPolicy: &stubCommandPolicySource{}, SoftwareInventory: &stubSoftwareInventorySource{},
			Topology: &stubTopologySource{data: &TopologyData{}}, Ops: &stubOpsStore{}, Port: 18080,
		})
		if err != nil {
			t.Fatalf("构造 Web UI 失败：%v", err)
		}
		session := exchangeStartupToken(t, ui, startup.URL("127.0.0.1:18080"))
		sessionCookie := session.Cookies()[0]
		session.Body.Close()
		for _, path := range tc.paths {
			response := doGetWithCookie(t, ui, sessionCookie, path)
			body := readResponseBody(t, response)
			if response.StatusCode != http.StatusOK {
				t.Fatalf("角色 %d 打开 %s 失败，状态码=%d：\n%s", tc.role, path, response.StatusCode, body)
			}
			if !strings.Contains(body, `href="/ui/more/" aria-current="page"`) {
				t.Fatalf("角色 %d 在 %s 应高亮“更多”导航：\n%s", tc.role, path, body)
			}
		}
	}
}
