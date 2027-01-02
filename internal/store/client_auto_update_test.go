package store

import (
	"encoding/json"
	"time"

	"testing"
)

func TestServeProgramVersionChangeBumpsSnapshotRevisionOnce(t *testing.T) {
	s := newTestStore(t)
	before, err := s.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}
	changed, err := s.EnsureServedProgramVersion("0.28.0")
	if err != nil {
		t.Fatalf("record first program version: %v", err)
	}
	if !changed {
		t.Fatal("first program version must be recorded as changed")
	}
	afterFirst, err := s.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}
	if afterFirst != before+1 {
		t.Fatalf("revision after version change = %d, want %d", afterFirst, before+1)
	}

	changed, err = s.EnsureServedProgramVersion("0.28.0")
	if err != nil {
		t.Fatalf("record same program version: %v", err)
	}
	if changed {
		t.Fatal("same program version must not change the record")
	}
	afterSecond, err := s.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}
	if afterSecond != afterFirst {
		t.Fatalf("revision after same version = %d, want %d", afterSecond, afterFirst)
	}
}

func TestOldSnapshotDecoderIgnoresClientAutoUpdateField(t *testing.T) {
	var oldShape struct {
		Version            int    `json:"version"`
		SnapshotRevision   int64  `json:"snapshot_revision"`
		RecommendedVersion string `json:"recommended_version"`
	}
	blob := []byte(`{"version":1,"snapshot_revision":7,"recommended_version":"0.30.0","client_auto_update":true}`)
	if err := json.Unmarshal(blob, &oldShape); err != nil {
		t.Fatalf("old client must ignore unknown snapshot fields: %v", err)
	}
	if oldShape.Version != 1 || oldShape.SnapshotRevision != 7 || oldShape.RecommendedVersion != "0.30.0" {
		t.Fatalf("old snapshot fields = %+v", oldShape)
	}
}

func TestClientAutoUpdateSettingChangeBumpsSnapshotRevision(t *testing.T) {
	s := newTestStore(t)
	before, err := s.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSettingAndBumpSnapshotRevision(ClientAutoUpdateSettingKey, "false"); err != nil {
		t.Fatalf("disable client auto update: %v", err)
	}
	after, err := s.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}
	if after != before+1 {
		t.Fatalf("revision after setting change = %d, want %d", after, before+1)
	}
	if err := s.SetSettingAndBumpSnapshotRevision(ClientAutoUpdateSettingKey, "false"); err != nil {
		t.Fatalf("write same setting: %v", err)
	}
	same, err := s.SnapshotRevision()
	if err != nil {
		t.Fatal(err)
	}
	if same != after {
		t.Fatalf("writing the same setting must not change revision: %d, want %d", same, after)
	}
}

func TestSnapshotForProfileCarriesClientAutoUpdate(t *testing.T) {
	s := newTestStore(t)
	profileID, err := s.AddProfile("team-a")
	if err != nil {
		t.Fatal(err)
	}
	snap, err := s.ExportSnapshotForProfile(profileID, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if !snap.ClientAutoUpdate {
		t.Fatal("default profile snapshot must enable client automatic update")
	}
	if err := s.SetSettingAndBumpSnapshotRevision(ClientAutoUpdateSettingKey, "false"); err != nil {
		t.Fatal(err)
	}
	snap, err = s.ExportSnapshotForProfile(profileID, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if snap.ClientAutoUpdate {
		t.Fatal("disabled setting must disable client automatic update in profile snapshot")
	}
}

func TestCacheTokenProbeRecordsOnlyChanges(t *testing.T) {
	s := newTestStore(t)
	profileID, err := s.AddProfile("team-a")
	if err != nil {
		t.Fatal(err)
	}
	id, token, err := s.AddCacheToken("laptop", profileID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.TouchCacheToken(id, "0.27.0", ""); err != nil {
		t.Fatal(err)
	}
	before, err := s.ListCacheTokens()
	if err != nil {
		t.Fatal(err)
	}
	beforeUpdated := before[0].UpdatedAt
	beforePull := before[0].LastPullAt

	if err := s.RecordCacheTokenProbe(id, "0.27.0", ""); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListCacheTokens()
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].UpdatedAt != beforeUpdated {
		t.Fatal("unchanged values must not write the device-code row")
	}

	if err := s.RecordCacheTokenProbe(id, "0.28.0", "download_failed"); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ListCacheTokens()
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].ClientVersion != "0.28.0" || rows[0].UpdateStatus != "download_failed" {
		t.Fatalf("changed values were not recorded: %+v", rows[0])
	}
	if rows[0].LastPullAt != beforePull {
		t.Fatalf("version endpoint must not update last pull time: got %v want %v", rows[0].LastPullAt, beforePull)
	}
	_ = token
}

func TestCacheTokenWritesDoNotUpdateUpdatedAt(t *testing.T) {
	s := newTestStore(t)
	profileID, err := s.AddProfile("team-a")
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := s.AddCacheToken("laptop", profileID)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Unix(1000, 0).UTC()
	if _, err := s.db.Exec(
		`UPDATE cache_tokens SET updated_at=?, client_version=?, client_update_status=?, last_pull_at=? WHERE id=?`,
		old.Unix(), "0.27.0", "download_failed", old, id,
	); err != nil {
		t.Fatal(err)
	}

	if err := s.TouchCacheToken(id, "0.28.0", ""); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListCacheTokens()
	if err != nil {
		t.Fatal(err)
	}
	if !rows[0].UpdatedAt.Equal(old) {
		t.Fatalf("TouchCacheToken must not update updated_at: got %v want %v", rows[0].UpdatedAt, old)
	}
	if rows[0].ClientVersion != "0.28.0" || rows[0].UpdateStatus != "" {
		t.Fatalf("TouchCacheToken must still record pull values: %+v", rows[0])
	}

	if err := s.RecordCacheTokenProbe(id, "0.29.0", "verify_failed"); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ListCacheTokens()
	if err != nil {
		t.Fatal(err)
	}
	if !rows[0].UpdatedAt.Equal(old) {
		t.Fatalf("RecordCacheTokenProbe must not update updated_at: got %v want %v", rows[0].UpdatedAt, old)
	}
	if rows[0].ClientVersion != "0.29.0" || rows[0].UpdateStatus != "verify_failed" {
		t.Fatalf("RecordCacheTokenProbe must still record changed values: %+v", rows[0])
	}
}

func TestClientAutoUpdateEnabledTreatsEmptyAndUnknownAsUnset(t *testing.T) {
	for _, value := range []string{"", "maybe"} {
		t.Run("stored value "+value, func(t *testing.T) {
			s := newTestStore(t)
			if _, err := s.db.Exec(
				`INSERT INTO settings(key,value,updated_at) VALUES(?,?,?)`,
				ClientAutoUpdateSettingKey, value, time.Now().Unix(),
			); err != nil {
				t.Fatal(err)
			}
			enabled, err := s.ClientAutoUpdateEnabled()
			if err != nil {
				t.Fatalf("empty or unknown values must fall back to the default, err=%v", err)
			}
			if !enabled {
				t.Fatalf("empty or unknown values must keep automatic update enabled, value=%q", value)
			}
		})
	}
}
