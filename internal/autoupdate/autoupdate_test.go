package autoupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/store"
)

func baseConfig(t *testing.T) Config {
	t.Helper()
	dir := t.TempDir()
	return Config{
		Instance:  "laptop",
		Token:     "project-token",
		StatePath: filepath.Join(dir, "auto-update.json"),
		Snapshot: func() (*store.Snapshot, error) {
			return &store.Snapshot{RecommendedVersion: "0.2.0", ClientAutoUpdate: true}, nil
		},
		CurrentVersion: func() string { return "0.1.0" },
		SelfPath:       func() (string, error) { return filepath.Join(dir, "sshmgr"), nil },
		DiskVersion:    func(string, string) (string, error) { return "0.1.0", nil },
		Role:           func() (roles.Role, error) { return roles.RoleClient, nil },
		CheckWritable:  func(string) error { return nil },
		Now:            func() time.Time { return time.Unix(1000, 0) },
		RunUpdate:      func(context.Context, RunRequest) error { return nil },
	}
}

func TestRunOnceSatisfiesEverySkipCondition(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"authority disabled", func(c *Config) {
			c.Snapshot = func() (*store.Snapshot, error) { return &store.Snapshot{RecommendedVersion: "0.2.0"}, nil }
		}},
		{"current version unparsable", func(c *Config) { c.CurrentVersion = func() string { return "dev" } }},
		{"recommended version unparsable", func(c *Config) {
			c.Snapshot = func() (*store.Snapshot, error) {
				return &store.Snapshot{ClientAutoUpdate: true, RecommendedVersion: "dev"}, nil
			}
		}},
		{"recommended version not newer", func(c *Config) { c.CurrentVersion = func() string { return "0.2.0" } }},
		{"machine is authority", func(c *Config) { c.Role = func() (roles.Role, error) { return roles.RoleServer, nil } }},
		{"environment disables", func(c *Config) { c.Getenv = func(string) string { return "true" } }},
		{"directory not writable", func(c *Config) { c.CheckWritable = func(string) error { return os.ErrPermission } }},
		{"disk already current", func(c *Config) { c.DiskVersion = func(string, string) (string, error) { return "0.2.0", nil } }},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			cfg := baseConfig(t)
			testCase.mutate(&cfg)
			called := false
			cfg.RunUpdate = func(context.Context, RunRequest) error { called = true; return nil }
			manager := New(cfg)
			result, err := manager.RunOnce(context.Background())
			if err != nil {
				t.Fatalf("RunOnce: %v", err)
			}
			if result.Ran || called {
				t.Fatalf("this condition must skip automatic update: %+v called=%v", result, called)
			}
			if testCase.name == "directory not writable" && result.Status != StatusNoPermission {
				t.Fatalf("no-permission status = %q, want %q", result.Status, StatusNoPermission)
			}
		})
	}
}

func TestBackoffScheduleTargetChangeAndCorruptState(t *testing.T) {
	cfg := baseConfig(t)
	now := time.Unix(1000, 0)
	cfg.Now = func() time.Time { return now }
	manager := New(cfg)
	for _, status := range []Status{StatusDownloadFailed, StatusDownloadFailed, StatusDownloadFailed} {
		if err := manager.recordFailure(status); err != nil {
			t.Fatal(err)
		}
		now = now.Add(10*time.Minute + time.Second)
	}
	result, err := manager.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Ran {
		t.Fatal("third failure should enter the 30-minute backoff interval")
	}
	now = now.Add(2*time.Hour + time.Second)
	result, err = manager.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !result.Ran {
		t.Fatal("backoff interval should be elapsed")
	}

	state, err := readState(cfg.StatePath)
	if err != nil || state != nil {
		t.Fatalf("success must clear state: state=%+v err=%v", state, err)
	}

	if err := writeState(cfg.StatePath, persistedState{TargetVersion: "v0.2.0", Count: 9, LastAttempt: now, Status: StatusNoPermission}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Hour)
	result, err = manager.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Ran {
		t.Fatal("no-permission backoff must last six hours")
	}

	if err := os.WriteFile(cfg.StatePath, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	result, err = manager.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !result.Ran {
		t.Fatal("corrupt state must be treated as absent")
	}
}

func TestStatusWhitelistAndDisplayReason(t *testing.T) {
	if !ValidStatus(StatusNoPermission) || !ValidStatus(StatusDownloadFailed) ||
		!ValidStatus(StatusVerifyFailed) || !ValidStatus(StatusSelfTestFailed) ||
		!ValidStatus(StatusReplaceFailed) {
		t.Fatal("all documented statuses must be valid")
	}
	if ValidStatus("owner says everything is fine") {
		t.Fatal("free text must not be a valid status")
	}
	for _, status := range []Status{StatusNoPermission, StatusDownloadFailed, StatusVerifyFailed, StatusSelfTestFailed, StatusReplaceFailed} {
		if StatusText(status) == "" || StatusText(status) == string(status) {
			t.Fatalf("status %q must have a Chinese explanation", status)
		}
	}
}

func TestRunOnceReportsFailureStatusAndNeverRunsWhenUpdateFails(t *testing.T) {
	cfg := baseConfig(t)
	calls := 0
	cfg.RunUpdate = func(context.Context, RunRequest) error { calls++; return errors.New("network failed") }
	manager := New(cfg)
	_, err := manager.RunOnce(context.Background())
	if err == nil || !strings.Contains(err.Error(), "network failed") {
		t.Fatalf("RunOnce must return the update error: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	state, err := readState(cfg.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	if state == nil || state.Status != StatusDownloadFailed || state.TargetVersion != "v0.2.0" || state.Count != 1 {
		t.Fatalf("failure state = %+v err=%v", state, err)
	}
	if manager.Status() != string(StatusDownloadFailed) {
		t.Fatalf("Status = %q, want %q", manager.Status(), StatusDownloadFailed)
	}
}

func TestRunOnceStateLockCoversConcurrentManagers(t *testing.T) {
	cfg := baseConfig(t)
	var calls atomic.Int64
	cfg.RunUpdate = func(context.Context, RunRequest) error {
		calls.Add(1)
		return errors.New("network failed")
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		manager := New(cfg)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _ = manager.RunOnce(context.Background())
		}()
	}
	close(start)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("two managers sharing one state file must run only one update, calls=%d", calls.Load())
	}
	state, err := readState(cfg.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	if state == nil || state.Count != 1 || state.Status != StatusDownloadFailed {
		t.Fatalf("failure state = %+v, want exactly one recorded failure", state)
	}
}

func TestSelfTestCommandKeepsTokenOutOfArgumentsAndLogs(t *testing.T) {
	cfg := baseConfig(t)
	cmd := selfTestCommand(context.Background(), cfg, "/tmp/staged", "v0.2.0")
	if cmd == nil {
		t.Fatal("self test command must be constructed")
	}
	joined := strings.Join(cmd.Args, " ")
	if strings.Contains(joined, cfg.Token) {
		t.Fatalf("token must never be in command-line arguments: %s", joined)
	}
	tokenInEnv := false
	for _, entry := range cmd.Env {
		if entry == "SSHMGR_TOKEN="+cfg.Token {
			tokenInEnv = true
		}
		if strings.HasPrefix(entry, "SSHMGR_HOTSWAP_") {
			t.Fatalf("hot handover environment leaked: %q", entry)
		}
	}
	if !tokenInEnv {
		t.Fatal("token must be passed in the environment")
	}
}

func TestTriggerRunsOnlyOneUpdate(t *testing.T) {
	cfg := baseConfig(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var mutex sync.Mutex
	calls := 0
	cfg.RunUpdate = func(context.Context, RunRequest) error {
		mutex.Lock()
		calls++
		mutex.Unlock()
		close(started)
		<-release
		return nil
	}
	manager := New(cfg)
	manager.Trigger()
	<-started
	manager.Trigger()
	close(release)
	manager.Stop()
	if calls != 1 {
		t.Fatalf("second trigger must not start another update, calls=%d", calls)
	}
}
