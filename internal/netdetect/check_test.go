package netdetect

import (
	"testing"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
)

func TestCheckRegistrationFindsIssues(t *testing.T) {
	st, _ := seedRealWorldRegistration(t)
	view := loadTestView(t, st)
	issues := CheckRegistration(view)
	titles := make([]string, 0, len(issues))
	for _, issue := range issues {
		titles = append(titles, issue.DeviceName+"|"+string(issue.Code)+"|"+issue.Address)
	}
	expectations := []struct {
		device  string
		code    RegistrationIssueCode
		address string
	}{
		{"desk-mac", IssueDuplicateAddress, "192.168.60.137"},
		{"minipc", IssueAddressBelongsToOtherNetwork, "100.90.212.206"},
		{"build-vm", IssueInvalidAddress, "172.26.200.47:18022(经虚拟机宿主DNAT)"},
		{"code-host", IssueAddressOutsideNetwork, "192.168.70.46"},
		{"vm-host", IssueEntryAddressInNetwork, ""},
		{"gpu-old", IssueEntryAddressInNetwork, ""},
	}
	for _, want := range expectations {
		found := false
		for _, issue := range issues {
			if issue.DeviceName == want.device && issue.Code == want.code && issue.Address == want.address {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("缺少登记检查问题：%s %s %q；实际：%v", want.device, want.code, want.address, titles)
		}
	}
	// 非法地址的问题应能直接转成删除建议。
	for _, issue := range issues {
		if issue.Code == IssueInvalidAddress && issue.SuggestionID == "" {
			t.Errorf("非法地址问题应带上对应建议：%+v", issue)
		}
	}
	// 已经登记正常的机器不应出现在问题里。
	for _, issue := range issues {
		if issue.DeviceName == "soft-router" {
			t.Errorf("soft-router 只是没有登记网络与地点之外没有别的问题：%+v", issue)
		}
	}
}

func TestCheckRegistrationReportsMostUsefulIssuePerAddress(t *testing.T) {
	st, _ := seedRealWorldRegistration(t)
	view := loadTestView(t, st)
	issues := CheckRegistration(view)
	issueCountByDevice := make(map[string]int)
	for _, issue := range issues {
		issueCountByDevice[issue.DeviceName]++
	}
	for _, deviceName := range []string{"vm-host", "gpu-old"} {
		if issueCountByDevice[deviceName] != 1 {
			t.Fatalf("%s 应只报一条最有用的问题，实际 %d 条：%+v", deviceName, issueCountByDevice[deviceName], issues)
		}
	}
	for _, issue := range issues {
		if issue.DeviceName != "desk-mac" || issue.Address != "192.168.60.137" {
			continue
		}
		if issue.Code != IssueDuplicateAddress {
			t.Fatalf("同一地址同时写在两个网络时应优先报重复登记：%+v", issue)
		}
	}
	for _, issue := range issues {
		if issue.DeviceName != "minipc" || issue.Address != "100.90.212.206" {
			continue
		}
		if issue.Code != IssueAddressBelongsToOtherNetwork {
			t.Fatalf("地址属于另一个已登记网络时应优先报归属错误：%+v", issue)
		}
	}
}

func TestCheckRegistrationSkipsDeviceWithoutServerOrSharedStorage(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddDevice("empty", "", ""); err != nil {
		t.Fatal(err)
	}
	view := loadTestView(t, st)
	if issues := CheckRegistration(view); len(issues) != 0 {
		t.Fatalf("没有服务器登记也没有共享存储的设备不应报「什么都没登记」：%+v", issues)
	}
}

func TestCheckRegistrationReportsSharedStorageDeviceWithoutRegistration(t *testing.T) {
	st := newNetDetectTestStore(t)
	device, err := st.AddDevice("nas", "", "")
	if err != nil {
		t.Fatal(err)
	}
	view := loadTestView(t, st)
	view.SharedStorageProviderDeviceIDs = []string{device.ID}
	issues := CheckRegistration(view)
	if len(issues) != 1 || issues[0].Code != IssueDeviceWithoutNetworkOrSite {
		t.Fatalf("提供共享存储但什么都没登记的设备应报一个问题：%+v", issues)
	}
}

func TestCheckRegistrationCleanDeviceHasNoIssue(t *testing.T) {
	st := newNetDetectTestStore(t)
	if _, err := st.AddSite("办公室", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{Name: "办公室局域网", Type: models.NetworkPhysical, SiteName: "办公室", NetworkRange: "10.9.0.0/24"}); err != nil {
		t.Fatal(err)
	}
	addDetectServer(t, st, "clean", "clean-a", models.ShellPOSIX)
	if _, err := st.AddNetworkMembership("clean", "办公室局域网", "10.9.0.5"); err != nil {
		t.Fatal(err)
	}
	site := "办公室"
	if _, err := st.EditDevice("clean", store.DeviceChanges{Site: &site}); err != nil {
		t.Fatal(err)
	}
	view := loadTestView(t, st)
	if issues := CheckRegistration(view); len(issues) != 0 {
		t.Fatalf("登记正常的设备不应有问题：%+v", issues)
	}
}
