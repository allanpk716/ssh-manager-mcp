//go:build unix

package hotswap

import (
	"os"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestFeederIdlePeekCountIsBounded 防回归:空闲输入不能靠 2 毫秒轮询
// 窥视来维持转发循环。测试只替换窥视调用来计数,替换函数仍调用真实的
// 零超时 poll,避免为了统计而改变窥视行为。
func TestFeederIdlePeekCountIsBounded(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		t.Fatal(err)
	}
	b, err := NewBridgeIO(inR, outW, true)
	if err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		t.Fatal(err)
	}

	original := pollPipeReadableFunc
	var peeks atomic.Int32
	setPollPipeReadable(func(fds []unix.PollFd) (int, error) {
		peeks.Add(1)
		return unix.Poll(fds, 0)
	})
	t.Cleanup(func() {
		setPollPipeReadable(original)
		b.Close()
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
	})

	time.Sleep(500 * time.Millisecond)

	// 100 毫秒有界等待下应是几个窥视;15 给慢机器留余量。旧行为约每
	// 2 毫秒窥视一次,会远超这个上限。
	got := peeks.Load()
	t.Logf("idle peek calls in 500ms = %d", got)
	if got > 15 {
		t.Fatalf("idle peek calls in 500ms = %d, want at most 15", got)
	}
}
