package proberesults

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"ssh-manager-mcp/internal/models"
)

func observationAt(origin, target, network, address string, port int, ok bool, category models.ProbeErrorCategory, observedAt time.Time, source string) Observation {
	return Observation{
		OriginDeviceID: origin, TargetDeviceID: target, Network: network,
		Address: address, Port: port, OK: ok, Category: category,
		Duration: 3 * time.Millisecond, ObservedAt: observedAt, Source: source,
	}
}

// TestFileProbeResultsDialKeepsLastProbeTiming: 真实 SSH 连接写下的观察会
// 覆盖记录本身，但必须保留最近一次测速的耗时与时间，排序才能继续用测
// 速结果比较线路快慢。
func TestFileProbeResultsDialKeepsLastProbeTiming(t *testing.T) {
	results := NewFileProbeResults(filepath.Join(t.TempDir(), "probe-results.json"))
	probeAt := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	dialAt := probeAt.Add(time.Hour)
	probe := observationAt("device-self", "device-nas", "家A局域网", "192.0.2.10", 445, true, models.ProbeErrorNone, probeAt, "probe")
	probe.Duration = 64 * time.Millisecond
	if err := results.Record(probe); err != nil {
		t.Fatal(err)
	}
	dial := observationAt("device-self", "device-nas", "家A局域网", "192.0.2.10", 445, true, models.ProbeErrorNone, dialAt, "dial")
	dial.Duration = 600 * time.Microsecond
	if err := results.Record(dial); err != nil {
		t.Fatal(err)
	}
	got, err := results.List("device-self", "device-nas")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("observations = %+v", got)
	}
	item := got[0]
	if item.Source != "dial" || !item.ObservedAt.Equal(dialAt) || item.Duration != 600*time.Microsecond {
		t.Fatalf("最新记录应是真实连接观察 = %+v", item)
	}
	if item.LastProbeDuration != 64*time.Millisecond || !item.LastProbeObservedAt.Equal(probeAt) {
		t.Fatalf("真实连接写入后最近一次测速应保留 = %+v", item)
	}
}

// TestFileProbeResultsStoresMicroseconds: 文件同时保存整毫秒旧字段与微秒
// 新字段；局域网 0.6 毫秒的耗时不会再变成 0。
func TestFileProbeResultsStoresMicroseconds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probe-results.json")
	results := NewFileProbeResults(path)
	observedAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	observation := observationAt("device-self", "device-nas", "家A局域网", "192.0.2.10", 445, true, models.ProbeErrorNone, observedAt, "probe")
	observation.Duration = 600 * time.Microsecond
	if err := results.Record(observation); err != nil {
		t.Fatal(err)
	}
	blob, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state fileState
	if err := json.Unmarshal(blob, &state); err != nil {
		t.Fatal(err)
	}
	item, ok := state.Observations[observation.key()]
	if !ok {
		t.Fatalf("记录缺失：%s", observation.key())
	}
	if item.DurationMilliseconds != 0 || item.DurationMicroseconds != 600 {
		t.Fatalf("耗时字段 = %d/%d，想要旧字段 0、微秒字段 600", item.DurationMilliseconds, item.DurationMicroseconds)
	}
	got, err := results.List("device-self", "device-nas")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Duration != 600*time.Microsecond {
		t.Fatalf("读回耗时 = %+v", got)
	}
}

// TestFileProbeResultsKeepsLoginAddressSeparate: 登录地址与某个已登记成员
// 地址相同时，固定登录地址标识下的观察与登记网络里的观察各自保存，互不
// 覆盖。
func TestFileProbeResultsKeepsLoginAddressSeparate(t *testing.T) {
	results := NewFileProbeResults(filepath.Join(t.TempDir(), "probe-results.json"))
	observedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	for _, network := range []string{"家A局域网", models.LoginAddressObservationNetwork} {
		observation := observationAt(
			"device-self", "device-nas", network, "192.0.2.10", 22, true,
			models.ProbeErrorNone, observedAt, SourceProbe,
		)
		if err := results.Record(observation); err != nil {
			t.Fatalf("record %q: %v", network, err)
		}
	}
	got, err := results.List("device-self", "device-nas")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("observations = %+v, want both registered network and login address", got)
	}
	networks := map[string]bool{}
	for _, observation := range got {
		networks[observation.Network] = true
	}
	if !networks["家A局域网"] || !networks[models.LoginAddressObservationNetwork] {
		t.Fatalf("networks = %+v, want both records kept", networks)
	}
}

// TestFileProbeResultsReadsOldFileWithoutProbeFields: 老版本文件没有最近
// 一次测速字段，读回时记录本身就是成功的测速结果，直接沿用它的耗时与
// 时间；整毫秒旧字段照常可读。
func TestFileProbeResultsReadsOldFileWithoutProbeFields(t *testing.T) {
	observedAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	state := fileState{Version: 1, Observations: map[string]fileObservation{
		"old\x1fkey": {
			OriginDeviceID: "device-self", TargetDeviceID: "device-nas", Network: "家A局域网",
			Address: "192.0.2.10", Port: 445, OK: true,
			DurationMilliseconds: 4, ObservedAt: observedAt, Source: SourceProbe,
		},
	}}
	path := filepath.Join(t.TempDir(), "probe-results.json")
	blob, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, blob, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := NewFileProbeResults(path).ListReadOnly("device-self", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("observations = %+v", got)
	}
	item := got[0]
	if item.Duration != 4*time.Millisecond {
		t.Fatalf("旧文件耗时 = %v", item.Duration)
	}
	if item.LastProbeDuration != 4*time.Millisecond || !item.LastProbeObservedAt.Equal(observedAt) {
		t.Fatalf("老文件的成功测速记录应补上最近一次测速字段 = %+v", item)
	}
}

// TestFileProbeResultsKeepsLatestPerKey: 同一个「起点设备/目标设备/网络/
// 地址/端口」键只保留最新一条观察；任一键成员不同都是另一条记录。
func TestFileProbeResultsKeepsLatestPerKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probe-results.json")
	results := NewFileProbeResults(path)
	// 时间相对当前时刻，避免写死日期随 7 天清理过期。
	second := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	first := second.Add(-time.Hour)
	if err := results.Record(observationAt("device-self", "device-nas", "家A局域网", "192.0.2.10", 445, false, models.ProbeErrorTimeout, first, "probe")); err != nil {
		t.Fatal(err)
	}
	if err := results.Record(observationAt("device-self", "device-nas", "家A局域网", "192.0.2.10", 445, true, models.ProbeErrorNone, second, "probe")); err != nil {
		t.Fatal(err)
	}
	// 端口不同是另一个键。
	if err := results.Record(observationAt("device-self", "device-nas", "家A局域网", "192.0.2.10", 22, false, models.ProbeErrorConnectionRefused, second, "dial")); err != nil {
		t.Fatal(err)
	}

	got, err := results.List("device-self", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("observations = %+v, want one record per key", got)
	}
	latestFound := false
	for _, item := range got {
		if item.Port != 445 {
			continue
		}
		if !item.OK || !item.ObservedAt.Equal(second) || item.Source != "probe" {
			t.Fatalf("port 445 observation = %+v, want the newest success record", item)
		}
		latestFound = true
	}
	if !latestFound {
		t.Fatalf("port 445 observation missing: %+v", got)
	}
}

// TestFileProbeResultsListFiltersByOriginAndTarget: 读取接口按起点设备过滤，
// 可选再按目标设备过滤，供后续拓扑查询工具使用。
func TestFileProbeResultsListFiltersByOriginAndTarget(t *testing.T) {
	results := NewFileProbeResults(filepath.Join(t.TempDir(), "probe-results.json"))
	now := time.Now().UTC().Add(-time.Hour)
	records := []Observation{
		observationAt("device-self", "device-nas", "家A局域网", "192.0.2.10", 445, true, models.ProbeErrorNone, now, "probe"),
		observationAt("device-self", "device-workstation", "NetBird", "100.64.10.5", 22, false, models.ProbeErrorTimeout, now, "probe"),
		observationAt("device-server", "device-nas", "家A局域网", "192.0.2.11", 445, true, models.ProbeErrorNone, now, "dial"),
	}
	for _, record := range records {
		if err := results.Record(record); err != nil {
			t.Fatal(record, err)
		}
	}

	fromSelf, err := results.List("device-self", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(fromSelf) != 2 {
		t.Fatalf("origin filter = %+v, want two observations", fromSelf)
	}
	fromSelfToNAS, err := results.List("device-self", "device-nas")
	if err != nil {
		t.Fatal(err)
	}
	if len(fromSelfToNAS) != 1 || fromSelfToNAS[0].TargetDeviceID != "device-nas" {
		t.Fatalf("origin+target filter = %+v, want only the NAS observation", fromSelfToNAS)
	}
}

// TestFileProbeResultsCleanupAndFileHygiene: 读写都会清理超过 7 天的观察；
// 文件带版本号、只给当前用户读写，并有独立锁文件，写法与成功地址缓存一致。
func TestFileProbeResultsCleanupAndFileHygiene(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "probe-results.json")
	results := NewFileProbeResults(path)
	fresh := time.Now().UTC().Add(-time.Hour)
	old := fresh.Add(-ProbeResultRetention - 24*time.Hour)
	if err := results.Record(observationAt("device-self", "device-nas", "家A局域网", "192.0.2.10", 445, true, models.ProbeErrorNone, old, "probe")); err != nil {
		t.Fatal(err)
	}
	if err := results.Record(observationAt("device-self", "device-nas", "NetBird", "100.64.10.5", 445, true, models.ProbeErrorNone, fresh, "probe")); err != nil {
		t.Fatal(err)
	}

	got, err := results.List("device-self", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Network != "NetBird" {
		t.Fatalf("after cleanup = %+v, want only the fresh observation", got)
	}

	blob, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(blob, &envelope); err != nil || envelope.Version != 1 {
		t.Fatalf("file %s must be version 1 JSON: %v %v", path, envelope.Version, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %o, want 0600", info.Mode().Perm())
	}
	if _, err := os.Stat(path + ".lock"); err != nil {
		t.Fatalf("lock file missing: %v", err)
	}
}

// TestFileProbeResultsConcurrentWritesStayParseable: 多个写入者并发记录时，
// 文件锁保证最终文件仍是带版本号的完整 JSON。
func TestFileProbeResultsConcurrentWritesStayParseable(t *testing.T) {
	results := NewFileProbeResults(filepath.Join(t.TempDir(), "probe-results.json"))
	var group sync.WaitGroup
	for writer := 0; writer < 8; writer++ {
		group.Add(1)
		go func(writer int) {
			defer group.Done()
			address := "192.0.2.1" + string(rune('0'+writer))
			if err := results.Record(observationAt("device-self", "device-nas", "家A局域网", address, 445, true, models.ProbeErrorNone, time.Now(), "probe")); err != nil {
				t.Errorf("writer %d: %v", writer, err)
			}
		}(writer)
	}
	group.Wait()

	got, err := results.List("device-self", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 8 {
		t.Fatalf("observations = %d, want eight intact records", len(got))
	}
}
