package webuishares

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

func TestShareReachListFormatAdviceAndNoDurationWhenUnreachable(t *testing.T) {
	st := newIntegrationStore(t)
	if _, err := st.AddDevice("linux 设备", "", ""); err != nil {
		t.Fatal(err)
	}
	dbID := mustServerToDevice(t, st, "db-1", models.ShellPOSIX, "linux 设备")
	gpu1ID := mustServerToDevice(t, st, "gpu-1", models.ShellPOSIX, "linux 设备")
	gpu2ID := mustServerToDevice(t, st, "gpu-2", models.ShellPOSIX, "linux 设备")
	checker := &shareReachCheckerStub{
		outcome: func(form webui.ShareReachForm) []webui.ShareReachServerResult {
			return []webui.ShareReachServerResult{
				{
					ServerID: dbID, ServerName: "db-1", Outcome: webui.ShareReachOutcomeReachable,
					Lines: []webui.ShareReachLine{{
						Route: "same-lan", Reachable: true, MedianMilli: 0, Recommended: true,
					}},
				},
				{
					ServerID: gpu1ID, ServerName: "gpu-1", Outcome: webui.ShareReachOutcomeReachable,
					Lines: []webui.ShareReachLine{
						{Route: "same-lan", Reachable: true, MedianMilli: 0, Recommended: true},
						{Route: "virtual-lan", NetworkName: "Tailscale", Reachable: true, MedianMilli: 12},
					},
				},
				{
					ServerID: gpu2ID, ServerName: "gpu-2", Outcome: webui.ShareReachOutcomeUnreachable,
					Reason: "连接超时", VirtualNetworkName: "Tailscale",
					Lines: []webui.ShareReachLine{{
						Route: "same-lan", Reachable: false, MedianMilli: 5006,
					}},
				},
			}
		},
	}
	h := newShareReachTestHandler(t, st, checker)
	response := h.do(http.MethodPost, "/ui/shares/new/reach", url.Values{
		"csrf_token": {csrfToken(t, h)}, "setup": {"1"},
		"address": {"192.0.2.30"}, "name": {"datasets"},
		"user": {"mount-user"}, "password": {"mount-password"},
		"note": {"训练数据集"}, "server": {dbID, gpu1ID, gpu2ID},
	})
	page := body(t, response)
	for _, want := range []string{
		"db-1　能连，走局域网，不到 1 毫秒",
		"gpu-1　能连，走局域网，不到 1 毫秒",
		"走虚拟局域网 Tailscale，12 毫秒",
		"推荐",
		"gpu-2　连不上（连接超时）",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("检查结果缺少 %q：\n%s", want, page)
		}
	}
	for _, banned := range []string{"还没登记互通", "5006"} {
		if strings.Contains(page, banned) {
			t.Fatalf("检查结果不应出现 %q：\n%s", banned, page)
		}
	}
	advice := "gpu-2 已经装了 Tailscale。给网络硬盘也装上 Tailscale，再把网络硬盘的虚拟局域网地址填进来就能用。"
	if count := strings.Count(page, advice); count != 1 {
		t.Fatalf("连不上的处理办法应只写一次，实际 %d 次：\n%s", count, page)
	}
}

func TestShareSetupCheckResultsCarriedToDetail(t *testing.T) {
	st := newIntegrationStore(t)
	if _, err := st.AddDevice("linux 设备", "", ""); err != nil {
		t.Fatal(err)
	}
	serverID := mustServerToDevice(t, st, "linux-web", models.ShellPOSIX, "linux 设备")
	checkedAt := time.Now()
	checker := &shareReachCheckerStub{
		outcome: func(form webui.ShareReachForm) []webui.ShareReachServerResult {
			return []webui.ShareReachServerResult{{
				ServerID: serverID, ServerName: "linux-web",
				Outcome:        webui.ShareReachOutcomeReachable,
				SuccessAddress: "192.0.2.30",
				Lines: []webui.ShareReachLine{{
					Route: "same-lan", Reachable: true, MedianMilli: 0, Recommended: true,
				}},
				CheckedAt: checkedAt.Format(time.RFC3339),
			}}
		},
	}
	tasks := RemoteTasksFromStore(openStoreForTest(st))
	h := startIntegrationHandler(t, st, func(config *webui.Config) {
		config.SharesReachCheck = checker
		config.SharesRemoteTasks = tasks
		config.ShareLatestChecks = tasks
		config.ShareLatestReach = tasks
	})
	response := h.do(http.MethodPost, "/ui/shares/new", url.Values{
		"csrf_token": {csrfToken(t, h)}, "setup": {"1"},
		"address": {"192.0.2.30"}, "name": {"datasets"},
		"user": {"mount-user"}, "password": {"mount-password"},
		"note": {"训练数据集"}, "server": {serverID},
	})
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("新建共享存储应跳转详情页：%d", response.StatusCode)
	}
	detail := body(t, h.do(http.MethodGet, response.Header.Get("Location"), nil))
	for _, want := range []string{
		"能连，走局域网，不到 1 毫秒",
		checkedAt.Local().Format("2006-01-02 15:04"),
	} {
		if !strings.Contains(detail, want) {
			t.Fatalf("详情页应带刚做过的检查结论与时间，缺少 %q：\n%s", want, detail)
		}
	}
	if strings.Contains(detail, "还没检查能不能连上") {
		t.Fatalf("详情页不应再显示「还没检查能不能连上」：\n%s", detail)
	}
}

func TestShareScopeCheckResultsCarriedToDetail(t *testing.T) {
	st := newIntegrationStore(t)
	linuxID := mustServer(t, st, "linux-web", models.ShellPOSIX)
	dbID := mustServer(t, st, "db-1", models.ShellPOSIX)
	if _, err := st.AddDevice("NAS", "", ""); err != nil {
		t.Fatal(err)
	}
	mustSecret(t, st, "DATASET_PASSWORD")
	if err := st.AllowSecrets(
		[]string{"DATASET_PASSWORD"}, []string{"linux-web"}, store.CLISource(),
	); err != nil {
		t.Fatal(err)
	}
	datasets, err := st.AddSharedStorage(store.SharedStorageInput{
		Name: "datasets", Device: "NAS", User: "mount-user",
		PasswordSecret: "DATASET_PASSWORD", Drive: "Z", Note: "共享数据集",
	}, store.CLISource())
	if err != nil {
		t.Fatal(err)
	}
	views, err := st.ListSecretsInScope(store.ScopeAllServers())
	if err != nil || len(views) != 1 {
		t.Fatalf("准备密码失败：%v %+v", err, views)
	}
	secretID := views[0].ID
	checkedAt := time.Now()
	checker := &shareReachCheckerStub{
		outcome: func(form webui.ShareReachForm) []webui.ShareReachServerResult {
			results := make([]webui.ShareReachServerResult, 0, len(form.ServerIDs))
			for _, id := range form.ServerIDs {
				name := "db-1"
				if id == linuxID {
					name = "linux-web"
				}
				results = append(results, webui.ShareReachServerResult{
					ServerID: id, ServerName: name,
					Outcome: webui.ShareReachOutcomeReachable,
					Lines: []webui.ShareReachLine{{
						Route: "same-lan", Reachable: true, MedianMilli: 0, Recommended: true,
					}},
					CheckedAt: checkedAt.Format(time.RFC3339),
				})
			}
			return results
		},
	}
	tasks := RemoteTasksFromStore(openStoreForTest(st))
	h := startIntegrationHandler(t, st, func(config *webui.Config) {
		config.SharesReachCheck = checker
		config.SharesRemoteTasks = tasks
		config.ShareLatestChecks = tasks
		config.ShareLatestReach = tasks
	})

	form := url.Values{
		"csrf_token":    {csrfToken(t, h)},
		"resource_kind": {"share"},
		"resource_id":   {datasets.ID},
		"return_to":     {"/ui/shares/" + datasets.ID},
		"server":        {linuxID, dbID},
	}
	preview := h.do(http.MethodPost, "/ui/authorization/selection/preview", form)
	page := body(t, preview)
	if preview.StatusCode != http.StatusOK {
		t.Fatalf("可挂载范围预览失败：%d\n%s", preview.StatusCode, page)
	}
	summary := pageHiddenValue(t, page, "summary")
	confirmForm := url.Values{
		"csrf_token": {csrfToken(t, h)}, "summary": {summary},
		"return_to": {"/ui/shares/" + datasets.ID},
		"target": {
			secretID + " " + linuxID + " 1",
			secretID + " " + dbID + " 1",
		},
		"authorization_view": {"share-scope"},
		"share_id":           {datasets.ID},
	}
	confirmed := h.do(http.MethodPost, "/ui/secrets/authorization/confirm", confirmForm)
	if confirmed.StatusCode != http.StatusOK {
		t.Fatalf("确认可挂载范围失败：%d\n%s", confirmed.StatusCode, body(t, confirmed))
	}
	detail := body(t, h.do(http.MethodGet, "/ui/shares/"+datasets.ID, nil))
	for _, want := range []string{
		"能连，走局域网，不到 1 毫秒",
		checkedAt.Local().Format("2006-01-02 15:04"),
	} {
		if !strings.Contains(detail, want) {
			t.Fatalf("详情页应带调整范围时的检查结论与时间，缺少 %q：\n%s", want, detail)
		}
	}
	if strings.Contains(detail, "还没检查能不能连上") {
		t.Fatalf("详情页不应再显示「还没检查能不能连上」：\n%s", detail)
	}
}
