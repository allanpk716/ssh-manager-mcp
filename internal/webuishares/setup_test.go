package webuishares

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

func TestShareSetupOnePageCreatesShareAndRollsBackOnFailure(t *testing.T) {
	st := newIntegrationStore(t)
	if _, err := st.AddDevice("linux 设备", "", ""); err != nil {
		t.Fatal(err)
	}
	serverID := mustServerToDevice(t, st, "linux-web", models.ShellPOSIX, "linux 设备")
	h := newIntegrationHandler(t, st, RemoteTasksFromStore(openStoreForTest(st)))

	formPage := body(t, h.do(http.MethodGet, "/ui/shares/new", nil))
	for _, want := range []string{
		"网络硬盘的地址", "共享文件夹的名字", "哪些服务器要用它", "里面放的是什么",
		`name="server" value="` + serverID + `"`, `value="Z"`,
		"安装 cifs-utils", "禁止同一 IP 多个连接",
	} {
		if !strings.Contains(formPage, want) {
			t.Fatalf("一页新建表单缺少 %q：\n%s", want, formPage)
		}
	}

	added := h.do(http.MethodPost, "/ui/shares/new", url.Values{
		"csrf_token": {csrfToken(t, h)}, "setup": {"1"},
		"address": {`\\192.0.2.30\datasets`}, "name": {""},
		"user": {"mount-user"}, "password": {"mount-password"},
		"note": {"训练数据集"}, "server": {serverID},
	})
	addedBody := body(t, added)
	if added.StatusCode != http.StatusSeeOther || !strings.Contains(added.Header.Get("Location"), "?saved=1") {
		t.Fatalf("一页新建应进入详情页，状态码=%d 跳转=%q 页面：\n%s",
			added.StatusCode, added.Header.Get("Location"), addedBody)
	}
	if strings.Contains(addedBody, "mount-password") {
		t.Fatalf("一页新建响应不得包含密码：%s", addedBody)
	}

	detail := body(t, h.do(http.MethodGet, added.Header.Get("Location"), nil))
	for _, want := range []string{"已保存", "下一步", "能用它的服务器", "挂上", "复制"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("新建后的详情页缺少 %q：\n%s", want, detail)
		}
	}
	if strings.Contains(detail, "mount-password") {
		t.Fatalf("详情页不得包含密码：%s", detail)
	}

	share, err := st.GetSharedStorage("datasets")
	if err != nil {
		t.Fatal(err)
	}
	if share.DeviceName != "192.0.2.30" || share.PasswordSecretName != "SHARE_DATASETS_PASSWORD" {
		t.Fatalf("一页新建后的登记不正确：%+v", share)
	}
	secretViews, err := st.ListSecretsInScope(store.ScopeAllServers())
	if err != nil || len(secretViews) != 1 || len(secretViews[0].AllowedServers) != 1 {
		t.Fatalf("一页新建后的密码授权不正确：%v %+v", err, secretViews)
	}
	rows, err := st.QueryAudit(store.AuditFilter{Source: store.AuditSourceWebUI})
	if err != nil {
		t.Fatal(err)
	}
	actions := make(map[string]bool, len(rows))
	for _, row := range rows {
		actions[row.Action] = true
		if strings.Contains(row.Command, "mount-password") {
			t.Fatalf("审计不得包含密码：%s", row.Command)
		}
	}
	for _, action := range []string{"site.add", "network.add", "secret-add", "secret-allow", "share-add"} {
		if !actions[action] {
			t.Fatalf("一页新建的审计缺少 %s：%v", action, actions)
		}
	}

	failed := h.do(http.MethodPost, "/ui/shares/new", url.Values{
		"csrf_token": {csrfToken(t, h)}, "setup": {"1"},
		"address": {"192.0.2.31"}, "name": {"datasets"},
		"user": {"mount-user"}, "password": {"second-password"},
		"note": {"重复名字"}, "server": {serverID},
	})
	failedBody := body(t, failed)
	if failed.StatusCode != http.StatusBadRequest || !strings.Contains(failedBody, "共享名已存在") {
		t.Fatalf("中途失败应停在表单并给中文原因，状态码=%d 页面：\n%s", failed.StatusCode, failedBody)
	}
	secretViews, err = st.ListSecretsInScope(store.ScopeAllServers())
	if err != nil || len(secretViews) != 1 {
		t.Fatalf("失败后密码应整体回滚：%v %+v", err, secretViews)
	}
	devices, err := st.ListDevices(store.DeviceFilter{})
	if err != nil || len(devices) != 2 {
		t.Fatalf("失败后新设备应整体回滚：%v %+v", err, devices)
	}
}

func TestAuthorityShareSetupRequiresRecentReverify(t *testing.T) {
	st := newIntegrationStore(t)
	if _, err := st.AddDevice("linux 设备", "", ""); err != nil {
		t.Fatal(err)
	}
	serverID := mustServerToDevice(t, st, "linux-web", models.ShellPOSIX, "linux 设备")
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.Local)
	h := newShareAuthorityHandler(t, st, &now)
	now = now.Add(6 * time.Minute)

	response := h.do(http.MethodPost, "/ui/shares/new", url.Values{
		"csrf_token": {authorityPageCSRF(t, h, "/ui/shares/new")},
		"setup":      {"1"}, "address": {"192.0.2.30"}, "name": {"datasets"},
		"user": {"mount-user"}, "password": {"mount-password"},
		"note": {"训练数据集"}, "server": {serverID},
	})
	page := body(t, response)
	if response.StatusCode != http.StatusSeeOther ||
		!strings.HasPrefix(response.Header.Get("Location"), "/ui/reverify?next=") {
		t.Fatalf("未重新验证的一页新建应先跳转重新验证，状态码=%d 跳转=%q 页面：\n%s",
			response.StatusCode, response.Header.Get("Location"), page)
	}
	if _, err := st.GetSharedStorage("datasets"); err == nil {
		t.Fatal("未重新验证前不应登记共享存储")
	}
}

func TestShareSetupLegacyDeviceAndPasswordFieldsStillWork(t *testing.T) {
	st := newIntegrationStore(t)
	serverID := mustServer(t, st, "linux-web", models.ShellPOSIX)
	_, err := st.AddDevice("NAS", "网络硬盘", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddSecret("NAS_MOUNT_PASSWORD", "共享存储挂载密码", []byte("mount-password"), store.CLISource()); err != nil {
		t.Fatal(err)
	}
	if err := st.AllowSecrets([]string{"NAS_MOUNT_PASSWORD"}, []string{"linux-web"}, store.CLISource()); err != nil {
		t.Fatal(err)
	}
	h := newIntegrationHandler(t, st)

	added := h.do(http.MethodPost, "/ui/shares/new", url.Values{
		"csrf_token": {csrfToken(t, h)},
		"name":       {"datasets"}, "device": {"NAS"},
		"user": {"mount-user"}, "password_secret": {"NAS_MOUNT_PASSWORD"},
		"drive": {"Z"}, "note": {"旧表单字段"},
	})
	addedBody := body(t, added)
	if added.StatusCode != http.StatusSeeOther {
		t.Fatalf("旧字段表单应继续有效，状态码=%d 页面：\n%s", added.StatusCode, addedBody)
	}
	share, err := st.GetSharedStorage("datasets")
	if err != nil || share.DeviceName != "NAS" || share.PasswordSecretName != "NAS_MOUNT_PASSWORD" {
		t.Fatalf("旧字段写入结果不正确：%v %+v", err, share)
	}
	if len(share.MountableServers) != 1 || share.MountableServers[0].ID != serverID {
		t.Fatalf("旧字段写入后的可挂载服务器不正确：%+v", share.MountableServers)
	}
}
