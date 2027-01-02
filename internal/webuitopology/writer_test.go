package webuitopology

// 地点、网络与互通写入口适配器的测试：断言只看公开接口返回的提示、错
// 误分类与存储里的网络成员、网络、互通登记与审计行，全部写操作必须与
// 命令行走同一套存储语义。

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/webui"
)

// openStoreForTest 在临时目录里打开一个全新的加密存储。
func openStoreForTest(t *testing.T) *store.Store {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("SSHMGR_STORE", filepath.Join(dir, "store.db"))
	masterKey, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatalf("生成主密钥失败：%v", err)
	}
	st, err := store.Open(filepath.Join(dir, "store.db"), masterKey)
	if err != nil {
		t.Fatalf("打开存储失败：%v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func newWriterTestStore(t *testing.T) *store.Store {
	t.Helper()
	st := openStoreForTest(t)
	if _, err := st.AddSite("家A", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSite("机房", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{Name: "家A局域网", Type: models.NetworkPhysical, SiteName: "家A"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{Name: "机房局域网", Type: models.NetworkPhysical, SiteName: "机房"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetwork(models.Network{Name: "虚拟网", Type: models.NetworkVirtual}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddDevice("工作站", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddDevice("NAS", "", ""); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestTopologyWriterAddsNetworkMembership(t *testing.T) {
	st := newWriterTestStore(t)
	writer := WriterFromStore(st)
	source := webui.TopologyWriteSource{RemoteAddress: "192.0.2.9"}

	message, err := writer.AddNetworkMembership("工作站", "家A局域网", "192.168.1.20", source)
	if err != nil {
		t.Fatalf("新增网络成员失败：%v", err)
	}
	if message != "已把设备 工作站 加入网络 家A局域网：192.168.1.20" {
		t.Fatalf("新增网络成员提示与命令行不一致：%q", message)
	}
	rows, err := st.QueryAudit(store.AuditFilter{Actions: []string{"device.member-add"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Source != store.AuditSourceWebUI || rows[0].SourceIP != "192.0.2.9" {
		t.Fatalf("新增网络成员应写既有审计行：%+v", rows)
	}
}

// TestTopologyWriterIncludesPhysicalVirtualAddressWarning 覆盖成员写入冲
// 突时的完整警告：保存成功，返回提示里附带警告。
func TestTopologyWriterIncludesPhysicalVirtualAddressWarning(t *testing.T) {
	source := webui.TopologyWriteSource{RemoteAddress: "192.0.2.9"}
	assertMessage := func(t *testing.T, message string) {
		t.Helper()
		if !strings.Contains(message, "100.64.0.1") || !strings.Contains(message, "家A局域网") {
			t.Fatalf("提示应包含冲突地址与网络：%q", message)
		}
	}
	t.Run("地址冲突", func(t *testing.T) {
		st := newWriterTestStore(t)
		if _, err := st.AddNetworkMembership("工作站", "虚拟网", "100.64.0.1"); err != nil {
			t.Fatal(err)
		}
		message, err := WriterFromStore(st).AddNetworkMembership(
			"工作站", "家A局域网", "100.64.0.1", source)
		if err != nil {
			t.Fatalf("地址冲突时应保存成功并附警告：%v", err)
		}
		assertMessage(t, message)
	})
}

func TestTopologyWriterClassifiesNameNotFoundAndValidationErrors(t *testing.T) {
	st := newWriterTestStore(t)
	writer := WriterFromStore(st)

	_, err := writer.AddNetworkMembership("不存在的设备", "家A局域网", "192.168.1.20", webui.TopologyWriteSource{})
	var notFound *webui.TopologyNameNotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("设备不存在应映射为名称不存在错误：%v", err)
	}
	if notFound.Message == "" || !strings.Contains(notFound.Message, "不存在的设备") {
		t.Fatalf("名称不存在错误应保留存储层的可读提示：%q", notFound.Message)
	}

	_, err = writer.AddNetworkMembership("工作站", "不存在的网络", "192.168.1.20", webui.TopologyWriteSource{})
	if !errors.As(err, &notFound) {
		t.Fatalf("网络不存在应映射为名称不存在错误：%v", err)
	}

	if _, err := writer.AddNetworkMembership("工作站", "家A局域网", "192.168.1.20", webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.AddNetworkMembership("NAS", "家A局域网", "192.168.1.20", webui.TopologyWriteSource{}); err == nil {
		t.Fatal("地址冲突应返回错误")
	} else if !strings.Contains(err.Error(), "已被设备 工作站 占用") {
		t.Fatalf("地址冲突提示应指出占用设备：%v", err)
	} else if errors.As(err, &notFound) {
		t.Fatalf("地址冲突不应按名称不存在分类：%v", err)
	}

	_, err = writer.AddManagedNetworkLink("工作站", "不存在的网络", false, webui.TopologyWriteSource{})
	if !errors.As(err, &notFound) {
		t.Fatalf("互通的网络不存在应映射为名称不存在错误：%v", err)
	}
	_, err = writer.RemoveManagedNetworkLink("家A局域网", "机房局域网", webui.TopologyWriteSource{})
	if !errors.As(err, &notFound) {
		t.Fatalf("删除不存在的互通应映射为名称不存在错误：%v", err)
	}
	_, err = writer.AddManagedNetworkLink("家A局域网", "家A局域网", false, webui.TopologyWriteSource{})
	var invalid *webui.TopologyInvalidInputError
	if !errors.As(err, &invalid) {
		t.Fatalf("互通两端同网络应按校验错误返回：%v", err)
	}
}

func TestTopologyWriterAddsAndRemovesNetworkLinks(t *testing.T) {
	st := newWriterTestStore(t)
	writer := WriterFromStore(st)
	source := webui.TopologyWriteSource{RemoteAddress: "192.0.2.9"}

	message, err := writer.AddManagedNetworkLink("家A局域网", "机房局域网", false, source)
	if err != nil {
		t.Fatalf("登记单方向互通失败：%v", err)
	}
	if message != "已登记互通：家A局域网 → 机房局域网。" {
		t.Fatalf("单方向互通提示错误：%q", message)
	}
	links, err := st.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].FromNetworkName != "家A局域网" || links[0].ToNetworkName != "机房局域网" {
		t.Fatalf("应写入单方向互通：%+v", links)
	}

	_, err = writer.AddManagedNetworkLink("家A局域网", "机房局域网", true, source)
	var invalid *webui.TopologyInvalidInputError
	if !errors.As(err, &invalid) {
		t.Fatalf("重复方向应按校验错误返回：%v", err)
	}
	if _, err := writer.RemoveManagedNetworkLink("家A局域网", "机房局域网", source); err != nil {
		t.Fatalf("删除互通失败：%v", err)
	}
	if _, err := writer.AddManagedNetworkLink("机房局域网", "家A局域网", true, source); err != nil {
		t.Fatalf("登记双向互通失败：%v", err)
	}
	links, err = st.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 2 {
		t.Fatalf("双向互通应写两个方向：%+v", links)
	}
	rows, err := st.QueryAudit(store.AuditFilter{Actions: []string{"network-link.add", "network-link.remove"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("互通写操作应各写一条审计：%+v", rows)
	}
	for _, row := range rows {
		if row.Source != store.AuditSourceWebUI || row.SourceIP != "192.0.2.9" {
			t.Fatalf("互通审计来源错误：%+v", row)
		}
	}
}

func TestTopologyWriterFromOpenerOpensStorePerRequest(t *testing.T) {
	st := newWriterTestStore(t)
	opened := 0
	writer := WriterFromOpener(func() (*store.Store, func(), error) {
		opened += 1
		return st, func() {}, nil
	})
	if _, err := writer.AddNetworkMembership("工作站", "家A局域网", "192.168.1.20", webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.AddManagedNetworkLink("家A局域网", "机房局域网", false, webui.TopologyWriteSource{}); err != nil {
		t.Fatal(err)
	}
	if opened != 2 {
		t.Fatalf("每次写请求都应重新打开存储，实际 %d 次", opened)
	}
}
