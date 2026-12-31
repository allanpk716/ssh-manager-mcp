package store

import (
	"encoding/json"
	"testing"
)

// TestImportSnapshotKeepsPairGenerated 覆盖中心机从备份恢复后，电脑用原来的
// 名字重新加入：「由配对功能生成」的标记必须随备份回来，否则会被拒绝。
func TestImportSnapshotKeepsPairGenerated(t *testing.T) {
	source := newTestStore(t)
	profileID, err := source.AddProfile("全部服务器")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := source.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := addProjectTx(tx, "pair-laptop", profileID, true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"my-agent", "pair-manual"} {
		if _, _, err := source.AddProject(name, profileID); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := source.ExportSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	check := func(name string, snap *Snapshot, want map[string]bool) {
		t.Helper()
		target := newTestStore(t)
		if err := target.ImportSnapshot(snap); err != nil {
			t.Fatalf("%s：导入失败：%v", name, err)
		}
		projects, err := target.ListProjects()
		if err != nil || len(projects) != len(want) {
			t.Fatalf("%s：项目数=%d，错误=%v", name, len(projects), err)
		}
		for _, project := range projects {
			if project.PairGenerated != want[project.Name] {
				t.Errorf("%s：%s 的标记=%v，应为 %v", name, project.Name, project.PairGenerated, want[project.Name])
			}
		}
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var restored Snapshot
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	check("新备份", &restored, map[string]bool{"pair-laptop": true, "my-agent": false, "pair-manual": false})

	// 旧版本的备份没有这个字段，只能按项目名前缀判断。
	for i := range restored.Projects {
		restored.Projects[i].PairGenerated = nil
	}
	check("旧备份", &restored, map[string]bool{"pair-laptop": true, "my-agent": false, "pair-manual": true})
}
