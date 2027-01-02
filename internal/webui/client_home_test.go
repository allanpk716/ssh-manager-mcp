package webui

import (
	"errors"
	"strings"
	"testing"
	"time"
)

type failingClientServerSource struct{}

func (failingClientServerSource) Servers(string) ([]ServerRow, error) {
	return nil, errors.New("cache quarantined by server rejection")
}

func (failingClientServerSource) ServerList(string, bool) ([]ServerListEntry, error) {
	return nil, errors.New("cache quarantined by server rejection; owner 在 broker 侧处理")
}

func (failingClientServerSource) ServerDetail(string, string) (*ServerDetailView, error) {
	return nil, nil
}

func TestClientHomeShowsConnectionServersAndAssistantStep(t *testing.T) {
	ops := &stubClientOpsStore{stubOpsStore: &stubOpsStore{}}
	ops.statusFunc = func(string) (OpsClientStatus, error) {
		return OpsClientStatus{
			Instance: "laptop", AuthorityURL: "https://192.0.2.10:7878",
			PulledAt: time.Now().Add(-5 * time.Minute), ServerCount: 1,
		}, nil
	}
	handler, startup, err := New(Config{
		Role: RoleClient, Port: 18080, ClientInstance: "laptop",
		Servers: &stubServerSource{rows: []ServerRow{{ID: "srv-1", Name: "web"}}},
		Ops:     ops, Topology: &stubTopologySource{data: &TopologyData{}},
	})
	if err != nil {
		t.Fatalf("构造客户端 Web UI 失败：%v", err)
	}
	response := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := response.Cookies()[0]
	response.Body.Close()
	page := getWithCookie(t, handler, cookie, "/ui/")

	for _, want := range []string{
		"已加入中心机", "192.0.2.10:7878", "laptop", "5 分钟前", "立即同步",
		"还差一步：连接 AI 助手", "能用的服务器", "web",
		`<a href="/ui/servers/srv-1">web</a>`,
		">AI 助手<", ">更多<",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("客户端主页应包含 %q：\n%s", want, page)
		}
	}
	for _, banned := range []string{">客户端<", "实例", "权威端", "快照"} {
		if strings.Contains(page, banned) {
			t.Fatalf("客户端主页不应出现 %q：\n%s", banned, page)
		}
	}
	// 只读说明只出现在服务器列表与详情页，主页与更多页不再挂黄色提示条。
	for _, path := range []string{"/ui/", "/ui/more/"} {
		body := getWithCookie(t, handler, cookie, path)
		if strings.Contains(body, "这台电脑只能使用服务器；添加、修改请到中心机的管理页面。") {
			t.Fatalf("电脑 %s 不应显示只读提示条：\n%s", path, body)
		}
	}
}

func TestClientHomeQuarantineShowsRejoinInsteadOfErrorPage(t *testing.T) {
	ops := &stubClientOpsStore{stubOpsStore: &stubOpsStore{}}
	ops.statusFunc = func(string) (OpsClientStatus, error) {
		return OpsClientStatus{}, errors.New("cache quarantined by server rejection; owner 在 broker 侧处理")
	}
	handler, startup, err := New(Config{
		Role: RoleClient, Port: 18080, Servers: failingClientServerSource{}, Ops: ops,
	})
	if err != nil {
		t.Fatalf("构造客户端 Web UI 失败：%v", err)
	}
	response := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := response.Cookies()[0]
	response.Body.Close()
	page := getWithCookie(t, handler, cookie, "/ui/")
	for _, want := range []string{
		"中心机已经不承认这台电脑了。", "重新加入", "技术细节", "owner 在 broker 侧处理",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("隔离后的主页应包含 %q：\n%s", want, page)
		}
	}
	for _, banned := range []string{"<h2>已加入中心机</h2>", "还差一步", "能用的服务器"} {
		if strings.Contains(page, banned) {
			t.Fatalf("需要重新加入时主页不应显示 %q：\n%s", banned, page)
		}
	}
	if strings.Contains(page, "owner 在 中心机 侧") {
		t.Fatalf("技术细节应保留原文，不应做词语替换：\n%s", page)
	}
	if strings.Contains(page, "读取主页数据失败") {
		t.Fatalf("隔离后的主页不应是错误页：\n%s", page)
	}
}

func TestClientHomeHidesAssistantStepAfterAgentAudit(t *testing.T) {
	handler, startup, err := New(Config{
		Role: RoleClient, Port: 18080, ClientInstance: "laptop",
		Servers: &stubServerSource{rows: []ServerRow{{ID: "srv-1", Name: "web"}}},
		Ops: &stubOpsStore{clientRows: []OpsAuditRow{{
			TS: time.Now(), Action: "exec", Command: "uptime", Source: "agent",
		}}},
	})
	if err != nil {
		t.Fatalf("构造客户端 Web UI 失败：%v", err)
	}
	response := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := response.Cookies()[0]
	response.Body.Close()
	page := getWithCookie(t, handler, cookie, "/ui/")
	if strings.Contains(page, "还差一步：连接 AI 助手") {
		t.Fatalf("本机审计已有 AI 操作时主页不应再显示连接 AI 助手卡片：\n%s", page)
	}
}

func TestClientHomeUsesRecentUpdateFailureToOfferRejoin(t *testing.T) {
	handler, startup, err := New(Config{
		Role: RoleClient, Port: 18080, ClientInstance: "laptop",
		Servers: &stubServerSource{rows: []ServerRow{{ID: "srv-1", Name: "web"}}},
		Ops: &stubOpsStore{clientRows: []OpsAuditRow{{
			TS: time.Now(), Action: "cache.pull", Command: `{"detail":"server returned 403"}`,
			Status: "error", Source: "web_ui",
		}}},
	})
	if err != nil {
		t.Fatalf("构造客户端 Web UI 失败：%v", err)
	}
	response := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := response.Cookies()[0]
	response.Body.Close()
	page := getWithCookie(t, handler, cookie, "/ui/")
	for _, want := range []string{"中心机拒绝了这台电脑的访问。", "重新加入"} {
		if !strings.Contains(page, want) {
			t.Fatalf("最近更新被拒绝后主页应包含 %q：\n%s", want, page)
		}
	}
}

func TestClientMorePageListsPlainEntries(t *testing.T) {
	handler, startup, err := New(Config{
		Role: RoleClient, Port: 18080, Servers: &stubServerSource{}, Ops: &stubOpsStore{},
		Topology: &stubTopologySource{data: &TopologyData{}},
	})
	if err != nil {
		t.Fatalf("构造客户端 Web UI 失败：%v", err)
	}
	response := exchangeStartupToken(t, handler, startup.URL("127.0.0.1:18080"))
	cookie := response.Cookies()[0]
	response.Body.Close()
	page := getWithCookie(t, handler, cookie, "/ui/more/")
	for _, want := range []string{
		"连接详情", "看中心机地址、电脑名和更新时间。", "检查更新", "操作记录",
		"重新加入中心机", "机器地图",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("客户端更多页应包含 %q：\n%s", want, page)
		}
	}
	for _, banned := range []string{"客户端本机审计", "实例", "权威端", "快照"} {
		if strings.Contains(page, banned) {
			t.Fatalf("客户端更多页不应出现 %q：\n%s", banned, page)
		}
	}
}
