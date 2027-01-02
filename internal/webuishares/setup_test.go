package webuishares

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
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

type shareReachCheckerStub struct {
	forms   []webui.ShareReachForm
	outcome func(form webui.ShareReachForm) []webui.ShareReachServerResult
	err     error
}

func (checker *shareReachCheckerStub) CheckShareReach(
	_ context.Context, form webui.ShareReachForm,
) ([]webui.ShareReachServerResult, error) {
	checker.forms = append(checker.forms, form)
	return checker.outcome(form), checker.err
}

func newShareReachTestHandler(
	t *testing.T, st *store.Store, checker *shareReachCheckerStub,
) sessionHandler {
	t.Helper()
	return startIntegrationHandler(t, st, func(config *webui.Config) {
		config.SharesReachCheck = checker
	})
}

func TestShareSetupReachCheckBlocksUnreachableAndForceSaves(t *testing.T) {
	st := newIntegrationStore(t)
	if _, err := st.AddDevice("linux 设备", "", ""); err != nil {
		t.Fatal(err)
	}
	serverID := mustServerToDevice(t, st, "linux-web", models.ShellPOSIX, "linux 设备")
	checker := &shareReachCheckerStub{
		outcome: func(form webui.ShareReachForm) []webui.ShareReachServerResult {
			return []webui.ShareReachServerResult{{
				ServerID: serverID, ServerName: "linux-web",
				Outcome: webui.ShareReachOutcomeUnreachable,
				Reason:  "无路由", Conclusion: "连不上：这台服务器和网络硬盘不在一个局域网。",
			}}
		},
	}
	h := newShareReachTestHandler(t, st, checker)
	form := url.Values{
		"csrf_token": {csrfToken(t, h)}, "setup": {"1"},
		"address": {"192.0.2.30"}, "name": {"datasets"},
		"user": {"mount-user"}, "password": {"mount-password"},
		"note": {"训练数据集"}, "server": {serverID},
	}

	blocked := h.do(http.MethodPost, "/ui/shares/new", form)
	blockedBody := body(t, blocked)
	if blocked.StatusCode != http.StatusBadRequest {
		t.Fatalf("连不上时应拦截保存，状态码=%d 页面：\n%s", blocked.StatusCode, blockedBody)
	}
	for _, want := range []string{
		"有服务器连不上网络硬盘，确认后再保存。", "连不上的服务器：linux-web", "仍然保存", "只给能连上的服务器用",
	} {
		if !strings.Contains(blockedBody, want) {
			t.Fatalf("拦截页面缺少 %q：\n%s", want, blockedBody)
		}
	}
	advice := "给网络硬盘和这台服务器都装上同一个虚拟局域网软件（例如 Tailscale 或 NetBird），点一次『自动整理』，再填网络硬盘的虚拟局域网地址"
	if count := strings.Count(blockedBody, advice); count != 1 {
		t.Fatalf("连不上的处理办法应只写一次，实际 %d 次：\n%s", count, blockedBody)
	}
	if strings.Contains(blockedBody, "mount-password") {
		t.Fatalf("拦截页面不得包含密码：%s", blockedBody)
	}
	if _, err := st.GetSharedStorage("datasets"); err == nil {
		t.Fatal("连不上且未确认前不应保存共享存储")
	}

	forceForm := url.Values{}
	for key, values := range form {
		forceForm[key] = values
	}
	forceForm.Set("force_save", "1")
	forced := h.do(http.MethodPost, "/ui/shares/new", forceForm)
	forcedBody := body(t, forced)
	if forced.StatusCode != http.StatusSeeOther {
		t.Fatalf("仍然保存应跳转，状态码=%d 页面：\n%s", forced.StatusCode, forcedBody)
	}
	if len(checker.forms) != 2 {
		t.Fatalf("「仍然保存」也必须由后端重新检查，实际检查次数=%d", len(checker.forms))
	}
	for _, checkedForm := range checker.forms {
		if checkedForm.Address != "192.0.2.30" ||
			len(checkedForm.ServerIDs) != 1 || checkedForm.ServerIDs[0] != serverID {
			t.Fatalf("检查输入不正确：%+v", checkedForm)
		}
	}
	share, err := st.GetSharedStorage("datasets")
	if err != nil || len(share.MountableServers) != 1 || share.MountableServers[0].ID != serverID {
		t.Fatalf("仍然保存后的登记不正确：%v %+v", err, share)
	}
}

func TestShareSetupReachableOnlyKeepsReachableAndUncheckedServers(t *testing.T) {
	st := newIntegrationStore(t)
	if _, err := st.AddDevice("linux 设备", "", ""); err != nil {
		t.Fatal(err)
	}
	reachableID := mustServerToDevice(t, st, "reachable-web", models.ShellPOSIX, "linux 设备")
	unreachableID := mustServerToDevice(t, st, "unreachable-web", models.ShellPOSIX, "linux 设备")
	uncheckedID := mustServerToDevice(t, st, "unchecked-web", models.ShellPOSIX, "linux 设备")
	byID := map[string]string{
		reachableID:   webui.ShareReachOutcomeReachable,
		unreachableID: webui.ShareReachOutcomeUnreachable,
		uncheckedID:   webui.ShareReachOutcomeUnchecked,
	}
	checker := &shareReachCheckerStub{
		outcome: func(form webui.ShareReachForm) []webui.ShareReachServerResult {
			results := make([]webui.ShareReachServerResult, 0, len(form.ServerIDs))
			for _, id := range form.ServerIDs {
				result := webui.ShareReachServerResult{
					ServerID: id, Outcome: byID[id], SuccessAddress: "192.0.2.30",
					Conclusion: "能直接连 · 局域网 · 1.0 毫秒",
				}
				if byID[id] == webui.ShareReachOutcomeUnreachable {
					result.Conclusion = "连不上：这台服务器和网络硬盘不在一个局域网。"
				}
				if byID[id] == webui.ShareReachOutcomeUnchecked {
					result.SuccessAddress = ""
					result.Conclusion = "没法检查：这台服务器现在登录不上。"
				}
				results = append(results, result)
			}
			return results
		},
	}
	h := newShareReachTestHandler(t, st, checker)
	response := h.do(http.MethodPost, "/ui/shares/new", url.Values{
		"csrf_token": {csrfToken(t, h)}, "setup": {"1"},
		"address": {"192.0.2.30"}, "name": {"datasets"},
		"user": {"mount-user"}, "password": {"mount-password"},
		"note": {"训练数据集"}, "reachable_only": {"1"},
		"server": {reachableID, unreachableID, uncheckedID},
	})
	responseBody := body(t, response)
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("只给能连上的服务器保存应跳转，状态码=%d 页面：\n%s",
			response.StatusCode, responseBody)
	}
	share, err := st.GetSharedStorage("datasets")
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]bool, len(share.MountableServers))
	for _, server := range share.MountableServers {
		got[server.ID] = true
	}
	if len(got) != 2 || !got[reachableID] || !got[uncheckedID] || got[unreachableID] {
		t.Fatalf("只给能连上的服务器保存后范围不正确：%+v", share.MountableServers)
	}
}

func TestShareSetupUncheckedDoesNotBlockSave(t *testing.T) {
	st := newIntegrationStore(t)
	if _, err := st.AddDevice("linux 设备", "", ""); err != nil {
		t.Fatal(err)
	}
	serverID := mustServerToDevice(t, st, "linux-web", models.ShellPOSIX, "linux 设备")
	checker := &shareReachCheckerStub{
		outcome: func(_ webui.ShareReachForm) []webui.ShareReachServerResult {
			return []webui.ShareReachServerResult{{
				ServerID: serverID, ServerName: "linux-web",
				Outcome: webui.ShareReachOutcomeUnchecked,
				Reason:  "服务器登录不上", Conclusion: "没法检查：这台服务器现在登录不上。",
			}}
		},
	}
	h := newShareReachTestHandler(t, st, checker)
	response := h.do(http.MethodPost, "/ui/shares/new", url.Values{
		"csrf_token": {csrfToken(t, h)}, "setup": {"1"},
		"address": {"192.0.2.30"}, "name": {"datasets"},
		"user": {"mount-user"}, "password": {"mount-password"},
		"note": {"训练数据集"}, "server": {serverID},
	})
	responseBody := body(t, response)
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("没法检查不应拦截保存，状态码=%d 页面：\n%s",
			response.StatusCode, responseBody)
	}
	if _, err := st.GetSharedStorage("datasets"); err != nil {
		t.Fatalf("没法检查时仍应保存：%v", err)
	}
}

func TestShareReachEndpointDoesNotSendPasswordOrSave(t *testing.T) {
	st := newIntegrationStore(t)
	if _, err := st.AddDevice("linux 设备", "", ""); err != nil {
		t.Fatal(err)
	}
	serverID := mustServerToDevice(t, st, "linux-web", models.ShellPOSIX, "linux 设备")
	checker := &shareReachCheckerStub{
		outcome: func(form webui.ShareReachForm) []webui.ShareReachServerResult {
			return []webui.ShareReachServerResult{{
				ServerID: form.ServerIDs[0], ServerName: "linux-web",
				Outcome: webui.ShareReachOutcomeReachable, SuccessAddress: "192.0.2.30",
				Conclusion: "能直接连 · 局域网 · 1.0 毫秒",
				Lines: []webui.ShareReachLine{{
					Route: "same-lan", RouteLabel: "局域网", Reachable: true,
					MedianMilli: 1, Recommended: true, Label: "能连 · 局域网 · 1.0 毫秒 · 推荐",
				}},
			}}
		},
	}
	h := newShareReachTestHandler(t, st, checker)
	response := h.do(http.MethodPost, "/ui/shares/new/reach", url.Values{
		"csrf_token": {csrfToken(t, h)}, "setup": {"1"},
		"address": {"192.0.2.30"}, "name": {"datasets"},
		"user": {"mount-user"}, "password": {"mount-password"},
		"note": {"训练数据集"}, "server": {serverID},
	})
	page := body(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("检查端点状态码=%d 页面：\n%s", response.StatusCode, page)
	}
	for _, want := range []string{
		"能连，走局域网，1.0 毫秒", "检查只用来确认能不能连上，不会保存任何内容；密码框已清空",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("检查页面缺少 %q：\n%s", want, page)
		}
	}
	if strings.Contains(page, "mount-password") {
		t.Fatalf("检查页面不得回显密码：%s", page)
	}
	if _, err := st.GetSharedStorage("datasets"); err == nil {
		t.Fatal("检查端点不应保存共享存储")
	}
	if len(checker.forms) != 1 {
		t.Fatalf("检查次数=%d", len(checker.forms))
	}
}

func TestShareReachEndpointShowsCheckerError(t *testing.T) {
	st := newIntegrationStore(t)
	if _, err := st.AddDevice("linux 设备", "", ""); err != nil {
		t.Fatal(err)
	}
	serverID := mustServerToDevice(t, st, "linux-web", models.ShellPOSIX, "linux 设备")
	checker := &shareReachCheckerStub{
		err: errors.New("connection timed out"),
		outcome: func(_ webui.ShareReachForm) []webui.ShareReachServerResult {
			return nil
		},
	}
	h := newShareReachTestHandler(t, st, checker)
	response := h.do(http.MethodPost, "/ui/shares/new/reach", url.Values{
		"csrf_token": {csrfToken(t, h)}, "setup": {"1"},
		"address": {"192.0.2.30"}, "name": {"datasets"},
		"user": {"mount-user"}, "password": {"mount-password"},
		"note": {"训练数据集"}, "server": {serverID},
	})
	page := body(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("检查失败也应回到表单，状态码=%d 页面：\n%s", response.StatusCode, page)
	}
	if !strings.Contains(page, "检查能不能连上失败，请稍后重试。") {
		t.Fatalf("检查失败页面缺少提示：\n%s", page)
	}
	if strings.Contains(page, "mount-password") {
		t.Fatalf("检查失败页面不得回显密码：%s", page)
	}
	if _, err := st.GetSharedStorage("datasets"); err == nil {
		t.Fatal("检查失败时不应保存共享存储")
	}
}
