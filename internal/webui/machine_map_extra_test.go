package webui

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestMachineMapAppliedNoticeListsSkippedTitles(t *testing.T) {
	deps := machineMapTestDeps{
		source: &stubTopologySource{data: machineMapFixture()},
		organizer: &stubTopologyOrganizer{
			applyResult: TopologyOrganizeApplyResult{
				Applied: 36, Skipped: 5,
				SkippedTitles: []string{"标题一", "标题二", "标题三", "标题四"},
			},
		},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	csrf := machineMapCSRF(t, handler, cookie)
	response := machineMapPost(t, handler, cookie, "/ui/topology/organize/apply", csrf, url.Values{
		"suggestion": {"add-address:NAS:net-1:192.0.2.60"},
	})
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("应用建议应跳转：%d", response.StatusCode)
	}
	location := response.Header.Get("Location")
	if !strings.Contains(location, "skipped=5") || strings.Count(location, "skipped_title=") != 3 {
		t.Fatalf("跳转地址应带跳过条数与前三个标题：%s", location)
	}
	body := machineMapGet(t, handler, cookie, location)
	want := "已登记 36 条，另外 5 条不用改：标题一、标题二、标题三 等 5 条（已经是这样了）。"
	if !strings.Contains(body, want) {
		t.Fatalf("页面缺少跳过说明 %q：\n%s", want, body)
	}

	deps.organizer.applyResult = TopologyOrganizeApplyResult{
		Applied: 36, Skipped: 1, SkippedTitles: []string{"NAS：重复地址"},
	}
	response = machineMapPost(t, handler, cookie, "/ui/topology/organize/apply", csrf, url.Values{
		"suggestion": {"add-address:NAS:net-1:192.0.2.60"},
	})
	body = machineMapGet(t, handler, cookie, response.Header.Get("Location"))
	want = "已登记 36 条，另外 1 条不用改：NAS：重复地址（已经是这样了）。"
	if !strings.Contains(body, want) {
		t.Fatalf("页面缺少单条跳过说明 %q：\n%s", want, body)
	}
}

func TestMachineMapAppliedNoticeReportsLocalDeviceError(t *testing.T) {
	deps := machineMapTestDeps{
		source: &stubTopologySource{data: machineMapFixture()},
		organizer: &stubTopologyOrganizer{
			applyResult: TopologyOrganizeApplyResult{
				Applied: 1, LocalDeviceError: "磁盘只读",
			},
		},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	csrf := machineMapCSRF(t, handler, cookie)
	response := machineMapPost(t, handler, cookie, "/ui/topology/organize/apply", csrf, url.Values{
		"suggestion": {"add-address:NAS:net-1:192.0.2.60"},
	})
	body := machineMapGet(t, handler, cookie, response.Header.Get("Location"))
	want := "设备已加入，但没能记住这台电脑是哪台设备：磁盘只读"
	if !strings.Contains(body, want) {
		t.Fatalf("页面缺少本机关联失败说明 %q：\n%s", want, body)
	}
}

func TestMachineMapAppliedNoticeReportsLoginAddressRecorded(t *testing.T) {
	deps := machineMapTestDeps{
		source: &stubTopologySource{data: machineMapFixture()},
		organizer: &stubTopologyOrganizer{
			applyResult: TopologyOrganizeApplyResult{
				Applied: 1,
				LoginAddressNotices: []string{
					"「甲」的登录地址已记为 172.24.200.47",
				},
			},
		},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	csrf := machineMapCSRF(t, handler, cookie)
	response := machineMapPost(t, handler, cookie, "/ui/topology/organize/apply", csrf, url.Values{
		"suggestion": {"remove-address:甲:net-1:172.24.200.47"},
	})
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("应用建议应跳转：%d", response.StatusCode)
	}
	location := response.Header.Get("Location")
	if !strings.Contains(location, "login_address=") {
		t.Fatalf("跳转地址应带上登录地址改动：%s", location)
	}
	body := machineMapGet(t, handler, cookie, location)
	want := "「甲」的登录地址已记为 172.24.200.47"
	if !strings.Contains(body, want) {
		t.Fatalf("页面缺少登录地址改动说明 %q：\n%s", want, body)
	}
}

func TestMachineMapUnknownLANSubtitleOnlyForAllPublicAddresses(t *testing.T) {
	fixture := machineMapFixture()
	// 在机房地点放一台没登记局域网、服务器条目是局域网地址的机器。
	fixture.Devices = append(fixture.Devices, TopologyDevice{
		ID: "device-private", Name: "内网机器", Kind: "server",
		SiteID: "site-2", LocationPath: "机房",
		Servers: []TopologyDeviceServer{{ID: "server-private", Name: "private-1", Host: "192.168.50.10", Port: 22}},
	})
	deps := machineMapTestDeps{
		source: &stubTopologySource{data: fixture},
	}
	handler, cookie := newMachineMapTestHandler(t, RoleStandalone, deps)
	body := machineMapGet(t, handler, cookie, "/ui/topology/")
	machineRoom := body[strings.Index(body, "<h2>机房</h2>"):strings.Index(body, "<h2>还没登记地点</h2>")]
	if strings.Contains(machineRoom, "只有公网地址") {
		t.Fatalf("组内有局域网登录地址时不应写「只有公网地址」：\n%s", machineRoom)
	}

	// 只有没有地址的机器时也留空。
	fixture = machineMapFixture()
	fixture.Devices = append(fixture.Devices, TopologyDevice{
		ID: "device-no-address", Name: "没有地址", Kind: "unmanaged",
		SiteID: "site-2", LocationPath: "机房",
	})
	deps.source.data = fixture
	body = machineMapGet(t, handler, cookie, "/ui/topology/")
	machineRoom = body[strings.Index(body, "<h2>机房</h2>"):strings.Index(body, "<h2>还没登记地点</h2>")]
	if strings.Contains(machineRoom, "只有公网地址") {
		t.Fatalf("组内有没地址的机器时不应写「只有公网地址」：\n%s", machineRoom)
	}
}
