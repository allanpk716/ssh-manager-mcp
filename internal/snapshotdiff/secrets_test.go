package snapshotdiff

import (
	"strings"
	"testing"

	"ssh-manager-mcp/internal/store"
)

func TestDefaultHintSecretChanges(t *testing.T) {
	const (
		secretID  = "secret-1"
		serverID1 = "server-1"
		serverID2 = "server-2"
		oldValue  = "snapshot-diff-old-value"
		newValue  = "snapshot-diff-new-value"
	)

	baseSnapshot := func() *store.Snapshot {
		return &store.Snapshot{
			SnapshotRevision: 10,
			Servers: []store.SnapshotServer{
				{ID: serverID1, Name: "gpu"},
				{ID: serverID2, Name: "web"},
			},
		}
	}
	secret := func(version int64) store.SnapshotSecret {
		value := []byte(oldValue)
		if version > 1 {
			value = []byte(newValue)
		}
		return store.SnapshotSecret{
			ID: secretID, Name: "DB_PASSWORD", Value: value,
			PreviousValue: []byte(oldValue), ValueVersion: version,
		}
	}
	allows := func(serverIDs ...string) []store.SnapshotSecretAllow {
		out := make([]store.SnapshotSecretAllow, 0, len(serverIDs))
		for _, id := range serverIDs {
			out = append(out, store.SnapshotSecretAllow{SecretID: secretID, ServerID: id})
		}
		return out
	}

	tests := []struct {
		name  string
		old   func(*store.Snapshot)
		fresh func(*store.Snapshot)
		want  string
	}{
		{
			name: "新增机密项",
			old:  func(snap *store.Snapshot) {},
			fresh: func(snap *store.Snapshot) {
				snap.Secrets = []store.SnapshotSecret{secret(1)}
				snap.SecretAllows = allows(serverID1)
			},
			want: "权威端配置已更新（修订号 10 → 11）：新增机密项 DB_PASSWORD",
		},
		{
			name: "删除机密项",
			old: func(snap *store.Snapshot) {
				snap.Secrets = []store.SnapshotSecret{secret(1)}
				snap.SecretAllows = allows(serverID1)
			},
			fresh: func(snap *store.Snapshot) {},
			want:  "权威端配置已更新（修订号 10 → 11）：不能再用机密项 DB_PASSWORD（已删除，或权限已收回），引用它的模板将被拒绝",
		},
		{
			name: "更换机密项值",
			old: func(snap *store.Snapshot) {
				snap.Secrets = []store.SnapshotSecret{secret(1)}
				snap.SecretAllows = allows(serverID1)
			},
			fresh: func(snap *store.Snapshot) {
				snap.Secrets = []store.SnapshotSecret{secret(2)}
				snap.SecretAllows = allows(serverID1)
			},
			want: "权威端配置已更新（修订号 10 → 11）：机密项 DB_PASSWORD 的值已更改，用到它的文件需要重新部署",
		},
		{
			name: "可写入服务器列表变化",
			old: func(snap *store.Snapshot) {
				snap.Secrets = []store.SnapshotSecret{secret(1)}
				snap.SecretAllows = allows(serverID2)
			},
			fresh: func(snap *store.Snapshot) {
				snap.Secrets = []store.SnapshotSecret{secret(1)}
				snap.SecretAllows = allows(serverID1)
			},
			want: "权威端配置已更新（修订号 10 → 11）：机密项 DB_PASSWORD 的可写入服务器列表已变化：新增 gpu、删除 web",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			old := baseSnapshot()
			test.old(old)
			fresh := baseSnapshot()
			fresh.SnapshotRevision = 11
			test.fresh(fresh)

			got := Default().Hint(old, fresh)
			if got != test.want {
				t.Fatalf("变更提示 = %q，应为 %q", got, test.want)
			}
			if strings.Contains(got, oldValue) || strings.Contains(got, newValue) {
				t.Fatalf("变更提示绝不应包含机密项值：%q", got)
			}
		})
	}
}

func TestDefaultHintUnrelatedSecretChangeProducesNoHint(t *testing.T) {
	old := &store.Snapshot{SnapshotRevision: 10}
	fresh := &store.Snapshot{SnapshotRevision: 11}
	if got := Default().Hint(old, fresh); got != "" {
		t.Fatalf("与本客户端无关的机密项变化不应产生提示，实际为 %q", got)
	}
}

func TestDefaultHintSecretEnvironmentNameChanges(t *testing.T) {
	const secretValue = "snapshot-diff-environment-secret-value"
	snapshot := func(revision int64, environmentName string) *store.Snapshot {
		return &store.Snapshot{
			SnapshotRevision: revision,
			Servers:          []store.SnapshotServer{{ID: "server-1", Name: "gpu"}},
			Secrets: []store.SnapshotSecret{{
				ID: "secret-1", Name: "DB_PASSWORD", Value: []byte(secretValue),
				ValueVersion: 1, EnvironmentName: environmentName,
			}},
			SecretAllows: []store.SnapshotSecretAllow{{SecretID: "secret-1", ServerID: "server-1"}},
		}
	}

	tests := []struct {
		name         string
		previousName string
		currentName  string
		wantSentence string
	}{
		{
			name:         "设置环境变量名",
			previousName: "",
			currentName:  "HF_TOKEN",
			wantSentence: "机密项 DB_PASSWORD 的环境变量名设为 HF_TOKEN",
		},
		{
			name:         "修改环境变量名",
			previousName: "MODEL_TOKEN",
			currentName:  "HF_TOKEN",
			wantSentence: "机密项 DB_PASSWORD 的环境变量名由 MODEL_TOKEN 改为 HF_TOKEN",
		},
		{
			name:         "清除环境变量名",
			previousName: "HF_TOKEN",
			currentName:  "",
			wantSentence: "机密项 DB_PASSWORD 不再注入环境变量 HF_TOKEN",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := Default().Hint(snapshot(10, test.previousName), snapshot(11, test.currentName))
			want := "权威端配置已更新（修订号 10 → 11）：" + test.wantSentence
			if got != want {
				t.Fatalf("变更提示 = %q，应为 %q", got, want)
			}
			if strings.Contains(got, secretValue) {
				t.Fatalf("变更提示绝不应包含机密项值：%q", got)
			}
		})
	}
}

func TestDefaultHintSecretRecreatedWithSameNameAndVersionReportsValueChange(t *testing.T) {
	const (
		oldValue = "snapshot-diff-recreated-old-value"
		newValue = "snapshot-diff-recreated-new-value"
	)
	snapshot := func(revision int64, secretID string, value []byte) *store.Snapshot {
		return &store.Snapshot{
			SnapshotRevision: revision,
			Servers: []store.SnapshotServer{
				{ID: "server-1", Name: "gpu"},
			},
			Secrets: []store.SnapshotSecret{{
				ID: secretID, Name: "DB_PASSWORD", Value: value, ValueVersion: 1,
			}},
			SecretAllows: []store.SnapshotSecretAllow{{SecretID: secretID, ServerID: "server-1"}},
		}
	}

	got := Default().Hint(snapshot(10, "secret-old", []byte(oldValue)), snapshot(11, "secret-new", []byte(newValue)))
	want := "权威端配置已更新（修订号 10 → 11）：机密项 DB_PASSWORD 的值已更改，用到它的文件需要重新部署"
	if got != want {
		t.Fatalf("同名机密项删除后重建的变更提示 = %q，应为 %q", got, want)
	}
	if strings.Contains(got, oldValue) || strings.Contains(got, newValue) {
		t.Fatalf("变更提示绝不应包含机密项值：%q", got)
	}
}
