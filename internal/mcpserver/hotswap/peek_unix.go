//go:build unix

package hotswap

import (
	"errors"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// peek_unix.go — 窥视与等待读端的平台实现(POSIX:poll)。

// pollPipeReadableFunc 是可替换的 poll 调用,测试用它注入「先被信号中断、
// 后成功」的返回序列;锁保护它与其他测试遗留的输入转发循环并发访问。
var (
	pollPipeReadableMu   sync.RWMutex
	pollPipeReadableFunc = func(fds []unix.PollFd) (int, error) {
		return unix.Poll(fds, 0)
	}
)

func pollPipeReadable(fds []unix.PollFd) (int, error) {
	pollPipeReadableMu.RLock()
	call := pollPipeReadableFunc
	pollPipeReadableMu.RUnlock()
	return call(fds)
}

func setPollPipeReadable(call func(fds []unix.PollFd) (int, error)) {
	pollPipeReadableMu.Lock()
	defer pollPipeReadableMu.Unlock()
	pollPipeReadableFunc = call
}

// peekReadable 窥视读端:POLLIN/POLLHUP/POLLERR 任一置位即「发起读会
// 立即返回」(数据或 EOF)。ok=false 表示窥视不可用(调用方退回阻塞读)。
func peekReadable(f *os.File) (readable, ok bool) {
	rc, err := f.SyscallConn()
	if err != nil {
		return false, false
	}
	var pollFd int32 = -1
	if err := rc.Control(func(fd uintptr) { pollFd = int32(fd) }); err != nil || pollFd < 0 {
		return false, false
	}
	for {
		n, err := pollPipeReadable([]unix.PollFd{{Fd: pollFd, Events: unix.POLLIN}})
		if err == nil {
			return n > 0, true
		}
		if !errors.Is(err, unix.EINTR) {
			return false, false
		}
		// poll 被信号打断是瞬时状态;重试同一句柄,不把可窥视误判成不可窥视。
	}
}

// waitReadablePollLimit 是输入转发循环一次 poll 等待的上限。数据或对端
// 关闭会让 poll 立即返回,因此请求不会被这段等待延迟;Park 和 Close 最
// 多等这个上限后回到循环顶部的检查点。
const waitReadablePollLimit = 100 * time.Millisecond

// waitReadable 阻塞等待真实输入可读。这里直接调用带超时的 poll,与
// peekReadable 的零超时窥视分开;poll 出错时不让循环变忙循环,先睡
// feederIdlePoll。等待被信号打断时直接返回,让循环重新检查状态。
// idle 参数供没有 poll 的平台计算退避;Unix 的等待时长不随连续空闲时长
// 变化,统一使用清晰的上限。
func waitReadable(f *os.File, idle time.Duration) {
	rc, err := f.SyscallConn()
	if err != nil {
		time.Sleep(feederIdlePoll)
		return
	}
	var pollFd int32 = -1
	if err := rc.Control(func(fd uintptr) { pollFd = int32(fd) }); err != nil || pollFd < 0 {
		time.Sleep(feederIdlePoll)
		return
	}
	fds := []unix.PollFd{{Fd: pollFd, Events: unix.POLLIN}}
	if _, err := unix.Poll(fds, int(waitReadablePollLimit/time.Millisecond)); err != nil {
		if errors.Is(err, unix.EINTR) {
			return
		}
		time.Sleep(feederIdlePoll)
	}
}
