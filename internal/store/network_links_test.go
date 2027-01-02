package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/models"
)

func newNetworkLinkStore(t *testing.T) *Store {
	t.Helper()
	st := newTestStore(t)
	if _, err := st.AddSite("家A", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSite("公司", ""); err != nil {
		t.Fatal(err)
	}
	for _, network := range []models.Network{
		{Name: "家A局域网", Type: models.NetworkPhysical, SiteName: "家A"},
		{Name: "公司局域网", Type: models.NetworkPhysical, SiteName: "公司"},
		{Name: "虚拟网", Type: models.NetworkVirtual},
	} {
		if _, err := st.AddNetwork(network); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func TestNetworkLinkAddValidatesDirectionAndTargetType(t *testing.T) {
	st := newNetworkLinkStore(t)
	if _, err := st.AddNetworkLink("家A局域网", "虚拟网", "", WriteSource{}); err == nil ||
		!strings.Contains(err.Error(), "互通目标必须是物理局域网") {
		t.Fatalf("目标为虚拟局域网应被拒绝，got %v", err)
	}
	if _, err := st.AddNetworkLink("家A局域网", "家A局域网", "", WriteSource{}); err == nil ||
		!strings.Contains(err.Error(), "同一个网络") {
		t.Fatalf("两端相同应被拒绝，got %v", err)
	}
	if _, err := st.AddNetworkLink("不存在的网络", "公司局域网", "", WriteSource{}); !errors.Is(err, ErrNetworkNotFound) {
		t.Fatalf("起点不存在应返回明确错误，got %v", err)
	}
	link, err := st.AddNetworkLink("虚拟网", "公司局域网", "专线", CLISource())
	if err != nil {
		t.Fatal(err)
	}
	if link.FromNetworkName != "虚拟网" || link.ToNetworkName != "公司局域网" || link.Note != "专线" {
		t.Fatalf("互通登记字段错误：%+v", link)
	}
	if _, err := st.AddNetworkLink("虚拟网", "公司局域网", "再次", WriteSource{}); !errors.Is(err, ErrNetworkLinkExists) {
		t.Fatalf("重复登记应返回明确错误，got %v", err)
	}
	if _, err := st.AddNetworkLink("公司局域网", "虚拟网", "", WriteSource{}); err == nil {
		t.Fatal("反向登记仍必须满足目标为物理局域网的规则")
	}
}

func TestNetworkLinkDirectionAndCascadeDelete(t *testing.T) {
	st := newNetworkLinkStore(t)
	if _, err := st.AddNetworkLink("家A局域网", "公司局域网", "", WriteSource{}); err != nil {
		t.Fatal(err)
	}
	links, err := st.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].FromNetworkName != "家A局域网" ||
		links[0].ToNetworkName != "公司局域网" {
		t.Fatalf("互通登记有方向，且反方向不应自动成立：%+v", links)
	}
	if _, err := st.DeleteNetwork("公司局域网"); err != nil {
		t.Fatal(err)
	}
	links, err = st.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 0 {
		t.Fatalf("删除目标网络应级联删除互通登记：%+v", links)
	}
}

func TestNetworkLinkAuditRevisionAndPhysicalTargetTypeGuard(t *testing.T) {
	st := newNetworkLinkStore(t)
	before, err := st.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNetworkLink("家A局域网", "公司局域网", "专线", WebUISource("192.0.2.9")); err != nil {
		t.Fatal(err)
	}
	afterAdd, err := st.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}
	if afterAdd <= before {
		t.Fatalf("新增互通登记应推进快照修订号：%d -> %d", before, afterAdd)
	}
	rows, err := st.QueryAudit(AuditFilter{Actions: []string{"network-link.add"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !strings.Contains(rows[0].Command, "家A局域网") ||
		!strings.Contains(rows[0].Command, "公司局域网") ||
		rows[0].Source != AuditSourceWebUI || rows[0].SourceIP != "192.0.2.9" {
		t.Fatalf("互通登记新增审计不正确：%+v", rows)
	}
	if err := st.RemoveNetworkLink("家A局域网", "公司局域网", CLISource()); err != nil {
		t.Fatal(err)
	}
	afterRemove, err := st.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}
	if afterRemove <= afterAdd {
		t.Fatalf("删除互通登记应推进快照修订号：%d -> %d", afterAdd, afterRemove)
	}
	rows, err = st.QueryAudit(AuditFilter{Actions: []string{"network-link.remove"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Source != AuditSourceCLI {
		t.Fatalf("互通登记删除审计不正确：%+v", rows)
	}

	if _, err := st.AddNetworkLink("家A局域网", "公司局域网", "", WriteSource{}); err != nil {
		t.Fatal(err)
	}
	networks, err := st.ListNetworks(NetworkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var companyID string
	for _, network := range networks {
		if network.Name == "公司局域网" {
			companyID = network.ID
		}
	}
	_, err = st.db.Exec(`UPDATE networks SET type='virtual',site_id=NULL WHERE id=?`, companyID)
	if err == nil || !strings.Contains(err.Error(), "互通的局域网目标") {
		t.Fatalf("把互通目标改成虚拟局域网应被拒绝，got %v", err)
	}
}

func TestNetworkLinkSnapshotBackupAndAuthorizationClipping(t *testing.T) {
	st := newNetworkLinkStore(t)
	if _, err := st.AddNetworkLink("家A局域网", "公司局域网", "专线", WriteSource{}); err != nil {
		t.Fatal(err)
	}
	profileID, err := st.AddProfile("授权分组")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := st.ExportSnapshotForProfile(profileID, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.NetworkLinks) != 1 ||
		snapshot.NetworkLinks[0].FromNetworkID == "" ||
		snapshot.NetworkLinks[0].ToNetworkID == "" ||
		snapshot.NetworkLinks[0].Note != "专线" {
		t.Fatalf("客户端快照应携带两端网络都在裁剪结果里的互通登记：%+v", snapshot.NetworkLinks)
	}

	restorePath := filepath.Join(t.TempDir(), "restore.db")
	masterKey, err := GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	restore, err := Open(restorePath, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer restore.Close()
	if err := restore.ImportSnapshot(snapshot); err != nil {
		t.Fatal(err)
	}
	links, err := restore.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].FromNetworkName != "家A局域网" ||
		links[0].ToNetworkName != "公司局域网" || links[0].Note != "专线" {
		t.Fatalf("备份往返后互通登记错误：%+v", links)
	}
}

func TestImportSnapshotWithoutNetworkLinks(t *testing.T) {
	st := newNetworkLinkStore(t)
	snapshot, err := st.ExportSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	snapshot.NetworkLinks = nil
	restorePath := filepath.Join(t.TempDir(), "old-backup.db")
	masterKey, err := GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	restore, err := Open(restorePath, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer restore.Close()
	if err := restore.ImportSnapshot(snapshot); err != nil {
		t.Fatal(err)
	}
	links, err := restore.ListNetworkLinks()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 0 {
		t.Fatalf("旧备份缺少互通字段时应照常导入且不产生记录：%+v", links)
	}
}
