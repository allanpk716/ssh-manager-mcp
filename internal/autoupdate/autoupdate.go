// Package autoupdate implements the client-side automatic program update. It
// reuses the existing update chain and the existing bridge hot handover; this
// package only decides when an update is allowed and records failures.
package autoupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ssh-manager-mcp/internal/buildinfo"
	"ssh-manager-mcp/internal/clientops"
	"ssh-manager-mcp/internal/ops"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/updater"
)

// Status is the fixed enum reported to the authority. Never accept free text.
type Status string

const (
	StatusNoPermission   Status = "no_permission"
	StatusDownloadFailed Status = "download_failed"
	StatusVerifyFailed   Status = "verify_failed"
	StatusSelfTestFailed Status = "selftest_failed"
	StatusReplaceFailed  Status = "replace_failed"
)

func ValidStatus(status Status) bool {
	switch status {
	case StatusNoPermission, StatusDownloadFailed, StatusVerifyFailed, StatusSelfTestFailed, StatusReplaceFailed:
		return true
	default:
		return false
	}
}

func ValidStatusString(status string) bool { return ValidStatus(Status(status)) }

func StatusText(status Status) string {
	return updater.ClientAutoUpdateStatusText(string(status))
}

// RunRequest is passed to the injected update runner.
type RunRequest struct {
	Instance string
	WantTag  string
	Source   ops.Source
	// BridgeSelfTest 是自动升级专用的桥自检。ctx 来自这次自动升级，桥退出
	// 或换手取消它时子进程立即终止。
	BridgeSelfTest func(ctx context.Context, stagedPath, targetVersion string) error
}

// Result describes one synchronous automatic-update attempt.
type Result struct {
	Ran    bool
	Status Status
	Target string
	Reason string
}

// Config carries injectable dependencies. Zero values are filled by New.
type Config struct {
	Instance  string
	Token     string
	CacheDir  string
	StatePath string

	Snapshot       func() (*store.Snapshot, error)
	SelfPath       func() (string, error)
	CurrentVersion func() string
	DiskVersion    func(programPath, wantVersion string) (string, error)
	Role           func() (roles.Role, error)
	ServicePath    func() (string, bool, error)
	CheckWritable  func(programPath string) error
	Getenv         func(name string) string
	Now            func() time.Time
	RunUpdate      func(context.Context, RunRequest) error
	SelfTest       func(ctx context.Context, stagedPath, targetVersion string) error
	LogOutput      io.Writer
	// UpdateService lets the caller inject the shared service with role, audit,
	// and self-path dependencies. It is used only by the default RunUpdate.
	UpdateService *ops.UpdateService
}

type Manager struct {
	cfg Config

	mu      sync.Mutex
	stopped bool
	running bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

func New(cfg Config) *Manager {
	if cfg.Instance == "" && cfg.StatePath == "" {
		// The production constructor receives an explicit instance. Keep this
		// fallback for direct library users and tests.
		cfg.Instance = ""
	}
	if cfg.Snapshot == nil {
		instance := cfg.Instance
		cfg.Snapshot = func() (*store.Snapshot, error) {
			return clientops.LoadCacheSnapshotReadOnlyFor(instance)
		}
	}
	if cfg.SelfPath == nil {
		cfg.SelfPath = defaultSelfPath
	}
	if cfg.CurrentVersion == nil {
		cfg.CurrentVersion = func() string { return buildinfo.Version }
	}
	if cfg.DiskVersion == nil {
		cfg.DiskVersion = updater.StagedVersionCheck
	}
	if cfg.Role == nil {
		cfg.Role = defaultRole
	}
	if cfg.ServicePath == nil {
		cfg.ServicePath = defaultServicePath
	}
	if cfg.CheckWritable == nil {
		cfg.CheckWritable = checkProgramDirectoryWritable
	}
	if cfg.Getenv == nil {
		cfg.Getenv = os.Getenv
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.RunUpdate == nil {
		service := cfg.UpdateService
		if service == nil {
			service = ops.NewUpdateService(ops.UpdateDependencies{})
		}
		cfg.RunUpdate = func(ctx context.Context, req RunRequest) error {
			_, err := service.Run(ctx, ops.UpdateRunRequest{
				Instance:                   req.Instance,
				WantTag:                    req.WantTag,
				Source:                     req.Source,
				Output:                     func(string, ...any) {},
				BridgeSelfTest:             req.BridgeSelfTest,
				AutoUpdateDiskVersionCheck: true,
			})
			return err
		}
	}
	if cfg.SelfTest == nil {
		cfg.SelfTest = func(ctx context.Context, staged, target string) error {
			return runSelfTest(ctx, cfg, staged, target)
		}
	}
	if cfg.StatePath == "" {
		instance := cfg.Instance
		cfg.StatePath = func() string {
			dir, _, _, _, err := clientops.CachePathsFor(instance)
			if err != nil {
				return ""
			}
			return filepath.Join(dir, "auto-update-state.json")
		}()
	}
	if cfg.LogOutput == nil {
		cfg.LogOutput = io.Discard
	}
	return &Manager{cfg: cfg}
}

func defaultSelfPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

func defaultRole() (roles.Role, error) {
	state, err := roles.Load()
	if err != nil {
		return "", err
	}
	if state == nil {
		return "", nil
	}
	return state.Role, nil
}

func defaultServicePath() (string, bool, error) {
	result := updater.ProbeService(buildinfo.ServeServiceName)
	switch result.State {
	case updater.ProbeInstalled:
		path, err := updater.RegisteredBinaryPath(buildinfo.ServeServiceName)
		return path, true, err
	case updater.ProbeNotInstalled:
		return "", false, nil
	default:
		// A service manager that cannot answer is treated as no registered
		// service. Role detection remains the primary authority-machine guard.
		return "", false, nil
	}
}

func checkProgramDirectoryWritable(programPath string) error {
	dir := filepath.Dir(programPath)
	temp, err := os.MkdirTemp(dir, ".sshmgr-auto-update-check-*")
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return err
		}
		return fmt.Errorf("检查程序目录可写性: %w", err)
	}
	return os.Remove(temp)
}

// Trigger starts one asynchronous update. A bridge allows only one at a time;
// a second call while one is running is ignored. After Stop, Trigger is a
// no-op: a retired first-generation process must never start another update.
func (m *Manager) Trigger() {
	m.start(context.Background(), nil)
}

// Stop cancels the current update, waits for it to leave, and permanently
// closes the manager. Once the replacement itself has started, the existing
// update chain finishes it.
func (m *Manager) Stop() {
	m.mu.Lock()
	m.stopped = true
	cancel := m.cancel
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
}

// RunOnce executes the checks and, when allowed, the update synchronously. It
// shares Trigger's lifecycle path, so Stop can cancel and wait for it too.
func (m *Manager) RunOnce(ctx context.Context) (Result, error) {
	done := make(chan runOutcome, 1)
	if !m.start(ctx, done) {
		return Result{}, nil
	}
	outcome := <-done
	return outcome.result, outcome.err
}

type runOutcome struct {
	result Result
	err    error
}

// start registers one update attempt under the manager lock. The WaitGroup
// increment happens while the lock is held, so Stop's Wait can never race
// with a Trigger that is still registering.
func (m *Manager) start(ctx context.Context, notify chan<- runOutcome) bool {
	m.mu.Lock()
	if m.stopped || m.running {
		m.mu.Unlock()
		return false
	}
	m.wg.Add(1)
	runCtx, cancel := context.WithCancel(ctx)
	m.running = true
	m.cancel = cancel
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		result, err := m.runOnce(runCtx)
		// 释放派生上下文的资源；Stop 里的重复取消是安全的。
		cancel()
		m.mu.Lock()
		m.running = false
		m.cancel = nil
		m.mu.Unlock()
		if notify != nil {
			notify <- runOutcome{result: result, err: err}
		}
	}()
	return true
}

func (m *Manager) runOnce(ctx context.Context) (Result, error) {
	cfg := m.cfg
	snap, err := cfg.Snapshot()
	if err != nil || snap == nil {
		return Result{}, err
	}
	current, currentErr := updater.ParseVersion(cfg.CurrentVersion())
	recommended, recommendedErr := updater.ParseVersion(snap.RecommendedVersion)
	if currentErr != nil || recommendedErr != nil || !snap.ClientAutoUpdate {
		return Result{}, nil
	}
	if updater.CompareVersions(recommended, current) <= 0 || autoUpdateDisabledByEnvironment(cfg.Getenv) {
		return Result{}, nil
	}
	role, roleErr := cfg.Role()
	// 运行 `mcp --cache` 本身就说明这台电脑连着中心机；单机角色不跳过。
	// 只有权威端本机跳过；角色文件损坏时也跳过。
	if roleErr != nil || role == roles.RoleServer {
		return Result{}, roleErr
	}
	self, selfErr := cfg.SelfPath()
	if selfErr != nil {
		return Result{}, selfErr
	}
	if servicePath, installed, serviceErr := cfg.ServicePath(); serviceErr == nil && installed && updater.SameBinaryPath(servicePath, self) {
		return Result{}, nil
	} else if serviceErr != nil {
		return Result{}, serviceErr
	}

	target := withLeadingV(snap.RecommendedVersion)
	if cfg.StatePath == "" {
		return Result{Target: target}, errors.New("automatic update state path is empty")
	}
	stateLock, lockErr := updater.AcquireProgramUpdateLock(cfg.StatePath)
	if lockErr != nil {
		if errors.Is(lockErr, updater.ErrProgramUpdateBusy) {
			return Result{Target: target}, nil
		}
		return Result{Target: target}, lockErr
	}
	defer stateLock.Unlock()

	if state, stateErr := readState(cfg.StatePath); stateErr == nil && state != nil && state.TargetVersion != target {
		_ = os.Remove(cfg.StatePath)
	} else if stateErr != nil {
		return Result{}, stateErr
	} else if state != nil && !backoffElapsed(*state, cfg.Now()) {
		return Result{Target: target}, nil
	}

	// StagedVersionCheck 在版本不一致时会同时返回实际版本和错误，所以
	// 判断的依据是返回的版本非空，而不是错误是否为空；盘上版本更高时
	// 错误正是“与目标不一致”。
	diskVersion, _ := cfg.DiskVersion(self, strings.TrimPrefix(target, "v"))
	if diskVersion != "" {
		if disk, diskParseErr := updater.ParseVersion(diskVersion); diskParseErr == nil && updater.CompareVersions(disk, recommended) >= 0 {
			_ = os.Remove(cfg.StatePath)
			return Result{Target: target}, nil
		}
	}

	if writableErr := cfg.CheckWritable(self); writableErr != nil {
		result := Result{Target: target, Status: StatusNoPermission, Reason: writableErr.Error()}
		if recordErr := m.recordFailure(StatusNoPermission); recordErr != nil {
			return result, recordErr
		}
		return result, nil
	}

	runErr := cfg.RunUpdate(ctx, RunRequest{
		Instance:       cfg.Instance,
		WantTag:        target,
		Source:         ops.AutoUpdateSource(),
		BridgeSelfTest: cfg.SelfTest,
	})
	if runErr == nil {
		if err := os.Remove(cfg.StatePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Result{Ran: true, Target: target}, err
		}
		return Result{Ran: true, Target: target}, nil
	}
	// 先看取消：下载层可能没有把 context.Canceled 包装进返回错误。
	if ctx.Err() != nil || errors.Is(runErr, context.Canceled) || errors.Is(runErr, updater.ErrProgramUpdateBusy) {
		return Result{Target: target}, runErr
	}
	fmt.Fprintf(cfg.LogOutput, "sshmgr: client automatic update failed: %v\n", runErr)
	status := failureStatus(runErr)
	if recordErr := m.recordFailure(status); recordErr != nil {
		return Result{Ran: true, Target: target, Status: status}, recordErr
	}
	return Result{Ran: true, Target: target, Status: status}, runErr
}

func autoUpdateDisabledByEnvironment(getenv func(string) string) bool {
	switch strings.ToLower(strings.TrimSpace(getenv("SSHMGR_NO_AUTO_UPDATE"))) {
	case "1", "true":
		return true
	default:
		return false
	}
}

func withLeadingV(version string) string {
	if strings.HasPrefix(version, "v") {
		return version
	}
	return "v" + version
}

func failureStatus(err error) Status {
	if errors.Is(err, updater.ErrProgramUpdateNoPermission) || errors.Is(err, os.ErrPermission) {
		return StatusNoPermission
	}
	var updateErr *ops.UpdateError
	if errors.As(err, &updateErr) {
		switch updateErr.Step {
		case ops.UpdateStepDownload:
			return StatusDownloadFailed
		case ops.UpdateStepVerify:
			return StatusVerifyFailed
		case ops.UpdateStepStaged, ops.UpdateStepSelfTest:
			return StatusSelfTestFailed
		case ops.UpdateStepReplace:
			return StatusReplaceFailed
		}
	}
	return StatusDownloadFailed
}

// Status returns the current fixed-enum failure for authority requests. It
// hides failures after the running version reaches the target or the authority
// recommends a different target.
func (m *Manager) Status() string {
	state, err := readState(m.cfg.StatePath)
	if err != nil || state == nil || !ValidStatus(state.Status) {
		return ""
	}
	snap, snapErr := m.cfg.Snapshot()
	if snapErr != nil || snap == nil {
		return ""
	}
	current, currentErr := updater.ParseVersion(m.cfg.CurrentVersion())
	target, targetErr := updater.ParseVersion(state.TargetVersion)
	if currentErr != nil || targetErr != nil || updater.CompareVersions(current, target) >= 0 {
		return ""
	}
	if _, recommendedErr := updater.ParseVersion(snap.RecommendedVersion); recommendedErr != nil ||
		updater.NormalizeVersionOutput(state.TargetVersion) != updater.NormalizeVersionOutput(snap.RecommendedVersion) {
		return ""
	}
	return string(state.Status)
}

// FailureText returns the user-facing explanation for the current fixed-enum
// failure, or an empty string when automatic update has no failure to report.
func (m *Manager) FailureText() string {
	status := Status(m.Status())
	if !ValidStatus(status) {
		return ""
	}
	return StatusText(status)
}

// FailureTextForInstance reads the persisted state for a cache instance and
// returns its user-facing failure explanation. It is used by command-line and
// Web UI diagnostics that do not own a bridge manager.
func FailureTextForInstance(instance string) string {
	manager := New(Config{Instance: instance})
	return manager.FailureText()
}

func (m *Manager) recordFailure(status Status) error {
	if !ValidStatus(status) {
		return fmt.Errorf("invalid automatic update status %q", status)
	}
	cfg := m.cfg
	state, err := readState(cfg.StatePath)
	if err != nil {
		return err
	}
	if state == nil {
		state = &persistedState{TargetVersion: "", Count: 0, LastAttempt: cfg.Now(), Status: status}
	}
	if state.TargetVersion == "" {
		snap, snapErr := cfg.Snapshot()
		if snapErr != nil {
			return snapErr
		}
		state.TargetVersion = withLeadingV(snap.RecommendedVersion)
	}
	state.Count++
	state.LastAttempt = cfg.Now()
	state.Status = status
	return writeState(cfg.StatePath, *state)
}
