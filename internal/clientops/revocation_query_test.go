package clientops

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func resetQuarantineFlag(t *testing.T) {
	t.Helper()
	ResetCacheQuarantineForTest()
	t.Cleanup(ResetCacheQuarantineForTest)
}

func cacheBinExists(t *testing.T, dir string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, "cache.bin"))
	if err == nil {
		return true
	}
	if os.IsNotExist(err) {
		return false
	}
	t.Fatalf("查看缓存文件失败：%v", err)
	return false
}

func TestQuerySnapshotVersionPinned401IsIdentifiable(t *testing.T) {
	a := newRevisionAuthority(t)
	a.versionCode.Store(401)
	_, _, err := querySnapshotVersion(context.Background(), a.url, "device-code", a.pin, time.Second)
	if !errors.Is(err, errSnapshotVersionUnauthorized) {
		t.Fatalf("固定证书连接上的 401 应返回可识别错误，实际：%v", err)
	}

	a.versionCode.Store(500)
	if _, _, err := querySnapshotVersion(context.Background(), a.url, "device-code", a.pin, time.Second); err == nil || errors.Is(err, errSnapshotVersionUnauthorized) {
		t.Fatalf("500 不应被当成 401，实际：%v", err)
	}

	plain := newPlainSnapshotServer(t, 401)
	if _, _, err := querySnapshotVersion(context.Background(), plain.URL, "device-code", "sha256:"+strings.Repeat("0", 64), time.Second); err == nil || errors.Is(err, errSnapshotVersionUnauthorized) {
		t.Fatalf("明文连接不应被当成固定证书连接上的 401，实际：%v", err)
	}

	if _, _, err := querySnapshotVersion(context.Background(), a.url, "device-code", "sha256:"+strings.Repeat("0", 64), time.Second); err == nil || errors.Is(err, errSnapshotVersionUnauthorized) {
		t.Fatalf("TLS 失败不应被当成 401，实际：%v", err)
	}
}

func TestMaybeLazyPull_Version401FallsBackToDoPullAndQuarantines(t *testing.T) {
	resetQuarantineFlag(t)
	f := newRevisionCacheFixture(t)
	f.ageCache(t, time.Minute)
	f.a.revoked.Store(true)

	err := MaybeLazyPullFor("", time.Minute)
	if !errors.Is(err, ErrCacheQuarantined) {
		t.Fatalf("查询修订号得到 401 后应继续走 DoPull 并返回 ErrCacheQuarantined，实际：%v", err)
	}
	if got := f.a.snapshotHits.Load(); got != 2 {
		t.Fatalf("全量快照请求次数 = %d，应为 2（初次拉取 + 401 后的确认拉取）", got)
	}
	if cacheBinExists(t, f.dir) {
		t.Fatal("确认被拒绝后本机缓存副本应被销毁")
	}
	if !cacheQuarantinedFlag.Load() {
		t.Fatal("确认被拒绝后进程级隔离标记应为真")
	}
}

func TestMaybeLazyPull_Version401ButPullSucceedsKeepsCache(t *testing.T) {
	resetQuarantineFlag(t)
	f := newRevisionCacheFixture(t)
	f.ageCache(t, time.Minute)
	f.a.versionCode.Store(401)

	if err := MaybeLazyPullFor("", time.Minute); err != nil {
		t.Fatalf("修订号接口返回 401 但全量拉取成功时应按拉取结果返回成功，实际：%v", err)
	}
	if !cacheBinExists(t, f.dir) {
		t.Fatal("全量拉取成功时缓存副本必须保留")
	}
	if cacheQuarantinedFlag.Load() {
		t.Fatal("全量拉取成功时不应标记为已隔离")
	}
	if got := f.a.snapshotHits.Load(); got != 2 {
		t.Fatalf("全量快照请求次数 = %d，应为 2", got)
	}
}

func TestMaybeLazyPull_NonRevocationFailuresKeepCache(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, f *revisionCacheFixture)
	}{
		{
			name: "服务器错误",
			setup: func(_ *testing.T, f *revisionCacheFixture) {
				f.a.versionCode.Store(500)
			},
		},
		{
			name: "明文地址",
			setup: func(t *testing.T, f *revisionCacheFixture) {
				if err := WriteCacheCred(&CacheCred{URL: "http://127.0.0.1:1", Token: "device-code", Pin: f.a.pin}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "没有固定证书",
			setup: func(t *testing.T, f *revisionCacheFixture) {
				if err := WriteCacheCred(&CacheCred{URL: f.a.url, Token: "device-code"}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "证书指纹不符",
			setup: func(t *testing.T, f *revisionCacheFixture) {
				if err := WriteCacheCred(&CacheCred{URL: f.a.url, Token: "device-code", Pin: "sha256:0000000000000000000000000000000000000000000000000000000000000000"}); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetQuarantineFlag(t)
			f := newRevisionCacheFixture(t)
			f.ageCache(t, time.Minute)
			tc.setup(t, f)

			err := MaybeLazyPullFor("", time.Minute)
			if err == nil {
				t.Fatal("查询失败应返回错误")
			}
			if errors.Is(err, ErrCacheQuarantined) {
				t.Fatalf("非吊销类失败不能返回 ErrCacheQuarantined：%v", err)
			}
			if !cacheBinExists(t, f.dir) {
				t.Fatal("非吊销类失败必须保留本机副本")
			}
			if _, lerr := LoadCacheSnapshot(); lerr != nil {
				t.Fatalf("本机副本应继续可读：%v", lerr)
			}
			if got := f.a.snapshotHits.Load(); got != 1 {
				t.Fatalf("非吊销类失败不应触发全量拉取，实际次数 = %d", got)
			}
			if cacheQuarantinedFlag.Load() {
				t.Fatal("非吊销类失败不应设置隔离标记")
			}
		})
	}
}

func TestSync_Version401FallsBackToDoPullAndQuarantines(t *testing.T) {
	resetQuarantineFlag(t)
	f := newRevisionCacheFixture(t)
	f.a.revoked.Store(true)
	syncer := NewSnapshotRevisionSyncerFor("", true)
	syncer.SetLogOutput(io.Discard)

	_, err := syncer.sync(context.Background(), fixedRefresher{revision: f.a.revision(t)}, time.Second)
	if !errors.Is(err, ErrCacheQuarantined) {
		t.Fatalf("查询修订号得到 401 后应继续走 DoPull 并返回 ErrCacheQuarantined，实际：%v", err)
	}
	if got := f.a.snapshotHits.Load(); got != 2 {
		t.Fatalf("全量快照请求次数 = %d，应为 2", got)
	}
	if cacheBinExists(t, f.dir) {
		t.Fatal("确认被拒绝后本机缓存副本应被销毁")
	}
	if !cacheQuarantinedFlag.Load() || !syncer.Revoked() {
		t.Fatal("确认被拒绝后进程级隔离标记和同步器停用判据应为真")
	}
}

func TestSync_NonRevocationFailuresKeepCache(t *testing.T) {
	type testCase struct {
		name         string
		queryTimeout time.Duration
		setup        func(t *testing.T, f *revisionCacheFixture)
	}
	cases := []testCase{
		{
			name:         "服务器错误",
			queryTimeout: time.Second,
			setup: func(_ *testing.T, f *revisionCacheFixture) {
				f.a.versionCode.Store(500)
			},
		},
		{
			name:         "明文地址",
			queryTimeout: time.Second,
			setup: func(t *testing.T, f *revisionCacheFixture) {
				if err := WriteCacheCred(&CacheCred{URL: "http://127.0.0.1:1", Token: "device-code", Pin: f.a.pin}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:         "没有固定证书",
			queryTimeout: time.Second,
			setup: func(t *testing.T, f *revisionCacheFixture) {
				if err := WriteCacheCred(&CacheCred{URL: f.a.url, Token: "device-code"}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:         "查询超时",
			queryTimeout: 50 * time.Millisecond,
			setup: func(_ *testing.T, f *revisionCacheFixture) {
				f.a.versionDelay.Store(int64(2 * time.Second))
			},
		},
		{
			name:         "证书指纹不符",
			queryTimeout: time.Second,
			setup: func(t *testing.T, f *revisionCacheFixture) {
				if err := WriteCacheCred(&CacheCred{URL: f.a.url, Token: "device-code", Pin: "sha256:0000000000000000000000000000000000000000000000000000000000000000"}); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetQuarantineFlag(t)
			f := newRevisionCacheFixture(t)
			tc.setup(t, f)
			syncer := NewSnapshotRevisionSyncerFor("", true)
			syncer.SetLogOutput(io.Discard)

			_, err := syncer.sync(context.Background(), fixedRefresher{revision: f.a.revision(t)}, tc.queryTimeout)
			if err == nil {
				t.Fatal("查询失败应返回错误")
			}
			if errors.Is(err, ErrCacheQuarantined) {
				t.Fatalf("非吊销类失败不能返回 ErrCacheQuarantined：%v", err)
			}
			if !cacheBinExists(t, f.dir) {
				t.Fatal("非吊销类失败必须保留本机副本")
			}
			if _, lerr := LoadCacheSnapshot(); lerr != nil {
				t.Fatalf("本机副本应继续可读：%v", lerr)
			}
			if got := f.a.snapshotHits.Load(); got != 1 {
				t.Fatalf("非吊销类失败不应触发全量拉取，实际次数 = %d", got)
			}
			if cacheQuarantinedFlag.Load() {
				t.Fatal("非吊销类失败不应设置隔离标记")
			}
		})
	}
}
