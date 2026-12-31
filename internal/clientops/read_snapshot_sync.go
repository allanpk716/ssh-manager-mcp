package clientops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"ssh-manager-mcp/internal/mcpserver"
)

// SnapshotRevisionSyncer 统一执行「查询权威端快照修订号，必要时拉取并热加载」。
// 读工具调用前的同步检查与后台轮询共用同一个对象，串行执行网络请求，避免
// 两个入口同时发现落后后重复下载同一份快照。
type SnapshotRevisionSyncer struct {
	instance    string
	readEnabled bool
	logw        io.Writer

	// syncMu 串行化真正的修订号查询与全量拉取。后台轮询和读工具调用都可能
	// 拿到同一个对象；后进入的一方会在锁内重新比较内存修订号，因此不会重复
	// 下载。用容量为 1 的通道当锁，等待可以随 ctx 超时放弃。
	syncSlot chan struct{}

	// stateMu 管理读工具调用前的节流与合并。后台轮询仍按自己的间隔执行，
	// 但会把成功或失败结果写入这个共享窗口，避免两个入口重复核对。
	stateMu       sync.Mutex
	lastCheck     time.Time
	lastFailure   time.Time
	active        bool
	activeWaiters []chan struct{}
}

var (
	errNoPullCredential = errors.New("no pull credential")
	errSnapshotSyncBusy = errors.New("another snapshot sync is still running")
)

// NewSnapshotRevisionSyncerFor 构造给定实例的修订号同步器。readEnabled 为
// false 时读工具调用前不核对；后台轮询仍可复用同一个同步器。拉取凭据在每
// 次核对时重新读取，桥启动后才写入的凭据也能被后续核对使用。
func NewSnapshotRevisionSyncerFor(instance string, readEnabled bool) *SnapshotRevisionSyncer {
	return &SnapshotRevisionSyncer{syncSlot: make(chan struct{}, 1), instance: instance, readEnabled: readEnabled, logw: os.Stderr}
}

// SetLogOutput 设置诊断日志出口，主要供测试保持输出干净。
func (s *SnapshotRevisionSyncer) SetLogOutput(w io.Writer) {
	if s == nil {
		return
	}
	s.syncSlot <- struct{}{}
	defer func() { <-s.syncSlot }()
	s.logw = w
}

// Revoked 报告本进程是否已经确认被中心机移除。实现 mcpserver 的会话停用
// 判据接口；工具中间件据此拒绝之后的所有工具调用。
func (s *SnapshotRevisionSyncer) Revoked() bool {
	if s == nil {
		return false
	}
	return cacheQuarantinedFlag.Load()
}

// SetRevokedHandler 注册确认被移除时立即执行的回调。可在后台轮询确认后
// 直接触发会话收尾，不必等到下一次工具调用。
func (s *SnapshotRevisionSyncer) SetRevokedHandler(fn func()) {
	if s == nil {
		return
	}
	registerQuarantineHook(fn)
}

// SyncBeforeRead 在指定读工具调用前同步快照。所有失败都静默沿用当前快照；
// 不可达或旧权威端缺少修订号接口时，60 秒内不再让读工具调用等待。并发调用
// 会合并成一次核对。
func (s *SnapshotRevisionSyncer) SyncBeforeRead(ctx context.Context, refresher mcpserver.CacheRefresher) {
	if s == nil || !s.readEnabled || refresher == nil {
		return
	}
	if cacheQuarantinedFlag.Load() {
		return
	}
	s.stateMu.Lock()
	if s.active {
		waiter := make(chan struct{})
		s.activeWaiters = append(s.activeWaiters, waiter)
		s.stateMu.Unlock()
		select {
		case <-waiter:
		case <-ctx.Done():
		}
		return
	}
	now := time.Now()
	if now.Sub(s.lastCheck) < 5*time.Second || now.Sub(s.lastFailure) < 60*time.Second {
		s.stateMu.Unlock()
		return
	}
	s.active = true
	s.stateMu.Unlock()

	_, err := s.sync(ctx, refresher, 2*time.Second)

	s.stateMu.Lock()
	s.active = false
	if err == nil {
		s.lastCheck = time.Now()
		s.lastFailure = time.Time{}
	} else if !errors.Is(err, errNoPullCredential) {
		s.lastFailure = time.Now()
		s.lastCheck = time.Time{}
	}
	waiters := s.activeWaiters
	s.activeWaiters = nil
	s.stateMu.Unlock()
	for _, waiter := range waiters {
		close(waiter)
	}
}

// syncForPoll 供后台轮询调用，不加读工具调用的节流。返回错误由轮询循环按
// 原有语义记录并决定是否继续。
func (s *SnapshotRevisionSyncer) syncForPoll(ctx context.Context, refresher mcpserver.CacheRefresher) error {
	if s == nil || refresher == nil {
		return fmt.Errorf("snapshot revision sync is not configured")
	}
	_, err := s.sync(ctx, refresher, LazyPullTimeout)
	return err
}

func (s *SnapshotRevisionSyncer) noteReadSyncResult(err error) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	now := time.Now()
	if err == nil {
		s.lastCheck = now
		s.lastFailure = time.Time{}
		return
	}
	s.lastFailure = now
	s.lastCheck = time.Time{}
}

// sync 查询权威端修订号；不同时先看共享缓存，仍落后才全量拉取，最后经统一
// 换快照入口热加载。changed 表示本次曾热加载或拉取过快照。
func (s *SnapshotRevisionSyncer) sync(
	ctx context.Context, refresher mcpserver.CacheRefresher, queryTimeout time.Duration,
) (changed bool, err error) {
	// 读工具等锁最多 3 秒：中心机连不上时后台轮询可能占着锁直到自己超时。
	wait := time.NewTimer(queryTimeout + time.Second)
	defer wait.Stop()
	select {
	case s.syncSlot <- struct{}{}:
		defer func() { <-s.syncSlot }()
	case <-wait.C:
		return false, errSnapshotSyncBusy
	case <-ctx.Done():
		return false, ctx.Err()
	}
	// 后台轮询与读工具调用共用这个结果记录：任意一方刚成功核对过，读工具
	// 在 5 秒成功窗口内不再重复核对；任意一方刚失败过，读工具按 60 秒退避。
	defer func() {
		if !errors.Is(err, errNoPullCredential) {
			s.noteReadSyncResult(err)
		}
	}()

	cred, err := ReadCacheCredFor(s.instance)
	if err != nil {
		return false, err
	}
	if cred == nil {
		return false, errNoPullCredential
	}
	code, pin := deviceCodeAndPin(*cred)
	if pin == "" {
		return false, fmt.Errorf("pull credential has no pin; refusing plaintext revision queries")
	}
	queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	remoteRevision, _, err := querySnapshotVersion(queryCtx, cred.URL, code, pin, queryTimeout)
	if err != nil && !errors.Is(err, errSnapshotVersionUnauthorized) {
		return false, err
	}
	if err == nil {
		if remoteRevision == refresher.CurrentRevision() {
			return false, nil
		}

		if cacheRevision, present, cacheErr := cachedSnapshotRevision(s.instance); cacheErr == nil &&
			present && cacheRevision >= remoteRevision {
			refresher.ReloadNow()
			if current := refresher.CurrentRevision(); current < remoteRevision {
				return true, fmt.Errorf("snapshot hot reload did not reach revision %d (current %d)", remoteRevision, current)
			}
			return true, nil
		}
	}

	pullCtx, pullCancel := context.WithTimeout(ctx, LazyPullTimeout)
	defer pullCancel()
	if _, err := DoPull(cred.URL, code, pin, PullOpts{
		Timeout: LazyPullTimeout, StatusOut: s.logw, Instance: s.instance, Context: pullCtx,
	}); err != nil {
		if errors.Is(err, ErrCacheQuarantined) {
			markCacheQuarantined()
		}
		return false, err
	}
	refresher.ReloadNow()
	if current := refresher.CurrentRevision(); current < remoteRevision {
		return true, fmt.Errorf("snapshot hot reload did not reach revision %d (current %d)", remoteRevision, current)
	}
	return true, nil
}
