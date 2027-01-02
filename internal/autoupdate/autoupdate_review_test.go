package autoupdate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ssh-manager-mcp/internal/ops"
	"ssh-manager-mcp/internal/roles"
)

func TestStopPreventsLaterTriggerAndWaitsForRunOnce(t *testing.T) {
	cfg := baseConfig(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int64
	cfg.RunUpdate = func(ctx context.Context, _ RunRequest) error {
		calls.Add(1)
		close(started)
		<-release
		<-ctx.Done()
		return nil
	}
	manager := New(cfg)
	manager.Trigger()
	<-started

	stopReturned := make(chan struct{})
	go func() {
		manager.Stop()
		close(stopReturned)
	}()
	select {
	case <-stopReturned:
		t.Fatal("Stop must wait for the running update to leave")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-stopReturned:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not return after the update finished")
	}

	manager.Trigger()
	if got := calls.Load(); got != 1 {
		t.Fatalf("Trigger after Stop must be a no-op, calls=%d", got)
	}
}

func TestRunOnceSharesTriggerLifecycle(t *testing.T) {
	cfg := baseConfig(t)
	started := make(chan struct{})
	release := make(chan struct{})
	cfg.RunUpdate = func(context.Context, RunRequest) error {
		close(started)
		<-release
		return nil
	}
	manager := New(cfg)
	done := make(chan struct{})
	go func() {
		_, _ = manager.RunOnce(context.Background())
		close(done)
	}()
	<-started

	stopReturned := make(chan struct{})
	go func() {
		manager.Stop()
		close(stopReturned)
	}()
	select {
	case <-stopReturned:
		t.Fatal("Stop must wait for a synchronous RunOnce to leave")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-stopReturned:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not return after RunOnce finished")
	}
	<-done
}

func TestRunOnceAllowsStandaloneAndMissingRoleButSkipsServerAndCorruptRole(t *testing.T) {
	tests := []struct {
		name    string
		role    roles.Role
		roleErr error
		wantRun bool
	}{
		{name: "standalone runs because the cache bridge is center-connected", role: roles.RoleStandalone, wantRun: true},
		{name: "missing role file runs", role: "", wantRun: true},
		{name: "server skips", role: roles.RoleServer},
		{name: "corrupt role file skips", role: roles.RoleClient, roleErr: errors.New("role.json corrupt")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := baseConfig(t)
			role, roleErr := test.role, test.roleErr
			cfg.Role = func() (roles.Role, error) { return role, roleErr }
			called := false
			cfg.RunUpdate = func(context.Context, RunRequest) error {
				called = true
				return nil
			}
			manager := New(cfg)
			_, err := manager.RunOnce(context.Background())
			if wantErr := test.roleErr != nil; wantErr && err == nil {
				t.Fatal("a corrupt role file must be reported")
			} else if !wantErr && err != nil {
				t.Fatalf("RunOnce: %v", err)
			}
			if called != test.wantRun {
				t.Fatalf("RunUpdate called=%v, want %v", called, test.wantRun)
			}
		})
	}
}

func TestRunOnceDoesNotRecordFailureWhenContextIsCancelled(t *testing.T) {
	cfg := baseConfig(t)
	cfg.RunUpdate = func(context.Context, RunRequest) error {
		// 下载层可能没有包装 context.Canceled；这里返回一个普通错误。
		return errors.New("download interrupted")
	}
	manager := New(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := manager.RunOnce(ctx); err == nil {
		t.Fatal("the original error should still be returned")
	}
	if _, err := os.Stat(cfg.StatePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a cancelled update must not be recorded as failure, state file: %v", err)
	}
}

func TestRunOnceUsesDiskVersionEvenWhenStagedCheckReportsMismatch(t *testing.T) {
	cfg := baseConfig(t)
	cfg.DiskVersion = func(string, string) (string, error) {
		return "0.3.0", fmt.Errorf("staged check: version mismatch: staged reports %q, want %q", "0.3.0", "0.2.0")
	}
	called := false
	cfg.RunUpdate = func(context.Context, RunRequest) error {
		called = true
		return nil
	}
	manager := New(cfg)
	result, err := manager.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if result.Ran || called {
		t.Fatalf("a higher on-disk program must skip the update, result=%+v called=%v", result, called)
	}
}

func TestFailureStatusChecksPermissionBeforeStep(t *testing.T) {
	permissionErr := fmt.Errorf("create update temp directory: %w", os.ErrPermission)
	if failureStatus(permissionErr) != StatusNoPermission {
		t.Fatalf("an operating-system permission error must map to %q", StatusNoPermission)
	}
	wrapped := &ops.UpdateError{Step: ops.UpdateStepDownload, Err: permissionErr}
	if got := failureStatus(wrapped); got != StatusNoPermission {
		t.Fatalf("permission must win over the download step, got %q", got)
	}
}

func TestFailureStatusStagedStepIsSelfTestFailure(t *testing.T) {
	err := &ops.UpdateError{Step: ops.UpdateStepStaged, Err: errors.New("staged trial run failed")}
	if got := failureStatus(err); got != StatusSelfTestFailed {
		t.Fatalf("the staged trial-run step must map to %q, got %q", StatusSelfTestFailed, got)
	}
}

func TestSelfTestReceivesUpdateContext(t *testing.T) {
	cfg := baseConfig(t)
	var gotCtx context.Context
	var mutex sync.Mutex
	cfg.RunUpdate = func(ctx context.Context, req RunRequest) error {
		mutex.Lock()
		gotCtx = ctx
		mutex.Unlock()
		return req.BridgeSelfTest(ctx, "unused-staged", "0.2.0")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	manager := New(cfg)
	if _, err := manager.RunOnce(ctx); err == nil {
		t.Fatal("a cancelled self test must fail")
	}
	mutex.Lock()
	defer mutex.Unlock()
	if gotCtx == nil || gotCtx.Err() == nil {
		t.Fatal("the update context must be passed to the bridge self test")
	}
}

func TestManagerStopCancelsSelfTest(t *testing.T) {
	cfg := baseConfig(t)
	started := make(chan struct{})
	selfTestCtx := make(chan context.Context, 1)
	cfg.RunUpdate = func(ctx context.Context, req RunRequest) error {
		close(started)
		return req.BridgeSelfTest(ctx, "unused-staged", "0.2.0")
	}
	cfg.SelfTest = func(ctx context.Context, staged, target string) error {
		selfTestCtx <- ctx
		<-ctx.Done()
		return ctx.Err()
	}
	manager := New(cfg)
	manager.Trigger()
	<-started
	select {
	case ctx := <-selfTestCtx:
		go manager.Stop()
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("Stop must cancel the running self test")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("self test did not start")
	}
	manager.Stop()
}

func TestRunOnceChecksDiskVersionBeforePermission(t *testing.T) {
	cfg := baseConfig(t)
	cfg.DiskVersion = func(string, string) (string, error) { return "0.2.0", nil }
	cfg.CheckWritable = func(string) error { return os.ErrPermission }
	called := false
	cfg.RunUpdate = func(context.Context, RunRequest) error {
		called = true
		return nil
	}
	manager := New(cfg)
	result, err := manager.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if result.Status != "" || called {
		t.Fatalf("an up-to-date program must skip before the permission check, result=%+v called=%v", result, called)
	}
}
