package cli

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"ssh-manager-mcp/internal/autoupdate"
	"ssh-manager-mcp/internal/clientops"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/store"
)

func TestStopCacheBackgroundTasksOnceIsIdempotentAndStopsManager(t *testing.T) {
	t.Setenv("SSHMGR_CONFIG_ROOT", t.TempDir())
	clientops.SetUpdateStatusProvider(func() string { return "download_failed" })
	t.Cleanup(func() { clientops.SetUpdateStatusProvider(nil) })

	started := make(chan struct{})
	release := make(chan struct{})
	var updateCalls atomic.Int64
	manager := autoupdate.New(autoupdate.Config{
		Instance: "laptop",
		Snapshot: func() (*store.Snapshot, error) {
			return &store.Snapshot{RecommendedVersion: "0.2.0", ClientAutoUpdate: true}, nil
		},
		CurrentVersion: func() string { return "0.1.0" },
		SelfPath:       func() (string, error) { return "/unused/sshmgr", nil },
		ServicePath:    func() (string, bool, error) { return "", false, nil },
		StatePath:      filepath.Join(t.TempDir(), "auto-update-state.json"),
		DiskVersion:    func(string, string) (string, error) { return "0.1.0", nil },
		Role:           func() (roles.Role, error) { return roles.RoleClient, nil },
		CheckWritable:  func(string) error { return nil },
		RunUpdate: func(ctx context.Context, _ autoupdate.RunRequest) error {
			updateCalls.Add(1)
			close(started)
			<-release
			<-ctx.Done()
			return nil
		},
	})
	manager.Trigger()
	<-started

	var pollerStops atomic.Int64
	stopper := stopCacheBackgroundTasksOnce(func() { pollerStops.Add(1) }, manager)
	var waitGroup sync.WaitGroup
	for i := 0; i < 2; i++ {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			stopper()
		}()
	}
	close(release)
	waitGroup.Wait()

	if pollerStops.Load() != 1 {
		t.Fatalf("后台停止函数必须只执行一次，执行了 %d 次", pollerStops.Load())
	}
	manager.Trigger()
	if updateCalls.Load() != 1 {
		t.Fatalf("停止后的 Trigger 必须是空操作，更新执行了 %d 次", updateCalls.Load())
	}
}
