package autoupdate

import (
	"context"
	"errors"
	"testing"

	"ssh-manager-mcp/internal/ops"
	"ssh-manager-mcp/internal/updater"
)

// 拿锁前检查时盘上还是旧版，等拿到锁时另一个会话已经装好了新版：默认的
// 升级执行函数必须在锁内再查一次盘上版本，不能重复下载、重复替换。
func TestDefaultRunnerRechecksDiskVersionUnderLock(t *testing.T) {
	cfg := baseConfig(t)
	cfg.RunUpdate = nil
	cfg.DiskVersion = func(string, string) (string, error) { return "0.0.1", nil }
	self, err := cfg.SelfPath()
	if err != nil {
		t.Fatal(err)
	}
	cfg.UpdateService = ops.NewUpdateService(ops.UpdateDependencies{
		SelfPath:           func() (string, error) { return self, nil },
		CurrentVersion:     cfg.CurrentVersion,
		StagedVersionCheck: func(_, want string) (string, error) { return want, nil },
		ReleaseByTag: func(context.Context, string) (*updater.Release, error) {
			t.Error("另一个会话已装好目标版本，不应再访问发布站点")
			return nil, errors.New("unexpected release lookup")
		},
	})
	result, err := New(cfg).RunOnce(context.Background())
	if err != nil || result.Status != "" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}
