package store

import (
	"testing"

	"ssh-manager-mcp/internal/models"
)

func TestAddSecretWithServersRollsBackWhenAuthorizationFails(t *testing.T) {
	s := newTestStore(t)
	serverID, err := s.AddServer(&models.Server{
		Name: "web-1", Host: "192.0.2.10", Port: 22, User: "user", AuthMethod: models.AuthPassword,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = s.AddSecretWithServers(
		"PAY_API_KEY", "支付接口密钥", "PAY_API_KEY", []byte("secret-value"),
		[]string{serverID + "-missing"}, CLISource(),
	)
	if err == nil {
		t.Fatal("服务器不存在时应失败")
	}
	views, err := s.ListSecretsInScope(ScopeAllServers())
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 0 {
		t.Fatalf("授权失败后机密项应回滚：%+v", views)
	}
}
