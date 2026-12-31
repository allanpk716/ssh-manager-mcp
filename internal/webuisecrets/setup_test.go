package webuisecrets

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/secretmanage"
	"ssh-manager-mcp/internal/store"
)

func TestSecretSetupOnePageCreatesSecretAndServersTogether(t *testing.T) {
	st := newIntegrationStore(t)
	serverID := mustServer(t, st, "web-1")
	h := newIntegrationHandler(t, st)

	formPage := body(t, h.do(http.MethodGet, "/ui/secrets/new", nil))
	for _, want := range []string{
		"名字", "内容", "这是做什么用的", "哪些服务器可以用",
		`name="server" value="` + serverID + `"`,
		"保存后谁也看不到原文", "环境变量名",
	} {
		if !strings.Contains(formPage, want) {
			t.Fatalf("一页新建表单缺少 %q：\n%s", want, formPage)
		}
	}

	created := h.do(http.MethodPost, "/ui/secrets/new", url.Values{
		"csrf_token": {csrfToken(t, h)},
		"name":       {"PAY_API_KEY"}, "note": {"支付接口的密钥"},
		"value": {"web-secret-value"}, "server": {serverID},
	})
	createdBody := body(t, created)
	if created.StatusCode != http.StatusSeeOther || !strings.Contains(created.Header.Get("Location"), "?saved=1") {
		t.Fatalf("一页新建应进入详情页，状态码=%d 跳转=%q 页面：\n%s",
			created.StatusCode, created.Header.Get("Location"), createdBody)
	}
	if strings.Contains(createdBody, "web-secret-value") {
		t.Fatalf("创建响应不得包含内容原文：%s", createdBody)
	}

	detail := body(t, h.do(http.MethodGet, created.Header.Get("Location"), nil))
	for _, want := range []string{
		"已保存", "怎么用", "在 web-1 上运行 /srv/app/check.sh，它需要 PAY_API_KEY",
		"把 PAY_API_KEY 写进 web-1 的 /srv/app/config.env，替换 API_KEY 那一行", "路径换成你自己的", "复制", "1 台服务器能用",
	} {
		if !strings.Contains(detail, want) {
			t.Fatalf("创建后的详情页缺少 %q：\n%s", want, detail)
		}
	}
	if strings.Contains(detail, "web-secret-value") {
		t.Fatalf("详情页不得包含内容原文：%s", detail)
	}

	manager := secretmanage.New(st)
	views, err := manager.List(secretmanage.ListFilter{})
	if err != nil || len(views) != 1 ||
		views[0].EnvironmentName != "PAY_API_KEY" || len(views[0].AllowedServers) != 1 {
		t.Fatalf("一页新建后的密码与密钥或授权不正确：%v %+v", err, views)
	}
	rows, err := st.QueryAudit(store.AuditFilter{Source: store.AuditSourceWebUI})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if strings.Contains(row.Command, "web-secret-value") {
			t.Fatalf("审计不得包含内容原文：%s", row.Command)
		}
	}
}

func TestSecretSetupAutoEnvironmentConflictShowsChineseError(t *testing.T) {
	st := newIntegrationStore(t)
	mustServer(t, st, "web-1")
	manager := secretmanage.New(st)
	if err := manager.AddSecret("OLD_KEY", "旧密钥", "PAY_API_KEY", []byte("old-secret-value"), secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	h := newIntegrationHandler(t, st)

	response := h.do(http.MethodPost, "/ui/secrets/new", url.Values{
		"csrf_token": {csrfToken(t, h)},
		"name":       {"PAY_API_KEY"}, "note": {"支付接口的密钥"},
		"value": {"web-secret-value"},
	})
	page := body(t, response)
	if response.StatusCode != http.StatusBadRequest ||
		!strings.Contains(page, "环境变量名已被其他密码与密钥使用") ||
		!strings.Contains(page, "请换一个") {
		t.Fatalf("自动环境变量名冲突应给出清楚中文提示，状态码=%d 页面：\n%s", response.StatusCode, page)
	}
	if strings.Contains(page, "web-secret-value") {
		t.Fatalf("错误页面不得包含内容原文：%s", page)
	}
	views, err := manager.List(secretmanage.ListFilter{})
	if err != nil || len(views) != 1 {
		t.Fatalf("失败后不应留下新密码与密钥：%v %+v", err, views)
	}
}

func TestSecretsListShowsPurposeAndServerSummary(t *testing.T) {
	st := newIntegrationStore(t)
	var serverNames []string
	for _, name := range []string{"web-1", "web-2", "web-3", "web-4"} {
		mustServer(t, st, name)
		serverNames = append(serverNames, name)
	}
	manager := secretmanage.New(st)
	if err := manager.AddSecret("PAY_API_KEY", "支付接口密钥", "", []byte("web-secret-value"), secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddSecret("EMPTY_KEY", "没有授权", "", []byte("empty-secret-value"), secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := manager.AllowSecrets([]string{"PAY_API_KEY"}, serverNames, secretmanage.CLISource()); err != nil {
		t.Fatal(err)
	}
	h := newIntegrationHandler(t, st)

	page := body(t, h.do(http.MethodGet, "/ui/secrets/", nil))
	for _, want := range []string{
		"PAY_API_KEY", "支付接口密钥", "web-1", "web-2", "web-3", "等 1 台",
		"EMPTY_KEY", "没有授权", "还没有服务器能用它",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("列表应显示用途与最多三台服务器：缺少 %q\n%s", want, page)
		}
	}
	if strings.Contains(page, "web-secret-value") || strings.Contains(page, "empty-secret-value") {
		t.Fatalf("列表不得显示内容原文：%s", page)
	}
}
