package ops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"ssh-manager-mcp/internal/updater"
)

func TestUpdateRunAutoUpdateRechecksDiskVersionAfterProgramLock(t *testing.T) {
	tests := []struct {
		name        string
		diskVersion string
		diskErr     error
		wantSkip    bool
	}{
		{name: "disk already at target", diskVersion: "0.2.0", wantSkip: true},
		{name: "disk higher with mismatch error", diskVersion: "0.3.0", diskErr: fmt.Errorf("staged check: version mismatch"), wantSkip: true},
		{name: "disk lower with mismatch error", diskVersion: "0.1.5", diskErr: fmt.Errorf("staged check: version mismatch")},
		{name: "disk unstartable", diskVersion: "", diskErr: errors.New("cannot run")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, self, original := writeFakeSelf(t)
			site.baseURL(t)
			var lockAcquired atomic.Bool
			var releaseCalls atomic.Int64
			var downloadCalls atomic.Int64
			diskVersion, diskErr := test.diskVersion, test.diskErr
			service := NewUpdateService(UpdateDependencies{
				SelfPath:       func() (string, error) { return self, nil },
				CurrentVersion: func() string { return "0.1.0" },
				ProgramLock: func(path string) (*updater.ProgramUpdateLock, error) {
					lock, err := updater.AcquireProgramUpdateLock(path)
					if err == nil {
						lockAcquired.Store(true)
					}
					return lock, err
				},
				StagedVersionCheck: func(string, string) (string, error) {
					if !lockAcquired.Load() {
						t.Error("the on-disk program version must be read after acquiring the program lock")
					}
					return diskVersion, diskErr
				},
				ReleaseByTag: func(context.Context, string) (*updater.Release, error) {
					releaseCalls.Add(1)
					return nil, errors.New("release site must not be reached")
				},
				DownloadAsset: func(context.Context, string, string, string) (string, error) {
					downloadCalls.Add(1)
					return "", errors.New("asset must not be downloaded")
				},
			})
			result, err := service.Run(context.Background(), UpdateRunRequest{
				WantTag:                    "v0.2.0",
				Source:                     AutoUpdateSource(),
				Output:                     func(string, ...any) {},
				AutoUpdateDiskVersionCheck: true,
			})
			if test.wantSkip {
				if err != nil {
					t.Fatalf("an up-to-date disk program must return without error: %v", err)
				}
				if result.Replaced || result.TargetVersion != "v0.2.0" {
					t.Fatalf("result = %+v, want not replaced at v0.2.0", result)
				}
				if releaseCalls.Load() != 0 || downloadCalls.Load() != 0 {
					t.Fatalf("no network request is allowed, releaseCalls=%d downloadCalls=%d", releaseCalls.Load(), downloadCalls.Load())
				}
			} else if releaseCalls.Load() != 1 {
				t.Fatalf("a lower disk version must continue to the release site, calls=%d", releaseCalls.Load())
			}
			kept, readErr := os.ReadFile(self)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if string(kept) != string(original) {
				t.Fatal("the disk check must never replace the program")
			}
		})
	}
}

type staleTempFixture struct {
	dir         string
	self        string
	staleDirs   []string
	freshDirs   []string
	keptEntries []string
	decoyDir    string
}

func newStaleTempFixture(t *testing.T) *staleTempFixture {
	t.Helper()
	fixture := &staleTempFixture{}
	fixture.dir, fixture.self, _ = writeFakeSelf(t)
	old := time.Now().Add(-2 * time.Hour)
	makeDir := func(name string, age time.Time) string {
		path := filepath.Join(fixture.dir, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, age, age); err != nil {
			t.Fatal(err)
		}
		return path
	}
	fixture.staleDirs = []string{
		makeDir(".sshmgr-update-tmp-old", old),
		makeDir(".sshmgr-auto-update-check-old", old),
	}
	fixture.freshDirs = []string{
		makeDir(".sshmgr-update-tmp-fresh", time.Now()),
		makeDir(".sshmgr-auto-update-check-fresh", time.Now()),
	}
	fixture.keptEntries = []string{
		makeDir(".sshmgr-update-tmx-old", old),
	}
	regular := filepath.Join(fixture.dir, ".sshmgr-update-tmp-file")
	if err := os.WriteFile(regular, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(regular, old, old); err != nil {
		t.Fatal(err)
	}
	fixture.keptEntries = append(fixture.keptEntries, regular)
	fixture.decoyDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(fixture.decoyDir, "decoy.txt"), []byte("decoy"), 0o600); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func (f *staleTempFixture) assertCleanup(t *testing.T) {
	t.Helper()
	for _, path := range f.staleDirs {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale update directory %s must be removed, err=%v", path, err)
		}
	}
	for _, path := range f.freshDirs {
		if info, err := os.Lstat(path); err != nil || !info.IsDir() {
			t.Fatalf("fresh update directory %s must be kept, err=%v", path, err)
		}
	}
	for _, path := range f.keptEntries {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("similarly named entry %s must be kept: %v", path, err)
		}
	}
}

func (f *staleTempFixture) addSymlink(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	link := filepath.Join(f.dir, ".sshmgr-update-tmp-link")
	if err := os.Symlink(f.decoyDir, link); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(link, old, old); err != nil {
		t.Fatal(err)
	}
	f.keptEntries = append(f.keptEntries, link)
}

func (f *staleTempFixture) assertDecoyIntact(t *testing.T) {
	t.Helper()
	blob, err := os.ReadFile(filepath.Join(f.decoyDir, "decoy.txt"))
	if err != nil || string(blob) != "decoy" {
		t.Fatalf("cleanup must not follow symlinks, err=%v blob=%q", err, blob)
	}
}

func TestUpdateRunCleansStaleUpdateTempDirectories(t *testing.T) {
	fixture := newStaleTempFixture(t)
	fixture.addSymlink(t)
	site.baseURL(t)
	service := NewUpdateService(UpdateDependencies{
		SelfPath:       func() (string, error) { return fixture.self, nil },
		CurrentVersion: func() string { return "0.1.0" },
		ReleaseByTag: func(context.Context, string) (*updater.Release, error) {
			return nil, errors.New("stop after cleanup")
		},
	})
	_, _ = service.Run(context.Background(), UpdateRunRequest{
		WantTag: "v0.2.0",
		Source:  AutoUpdateSource(),
		Output:  func(string, ...any) {},
	})
	fixture.assertCleanup(t)
	fixture.assertDecoyIntact(t)
}

func TestUpdateApplyCleansStaleUpdateTempDirectories(t *testing.T) {
	fixture := newStaleTempFixture(t)
	fixture.addSymlink(t)
	service := NewUpdateService(UpdateDependencies{
		SelfPath:       func() (string, error) { return fixture.self, nil },
		CurrentVersion: func() string { return "0.1.0" },
		LatestRelease: func(context.Context) (*updater.Release, error) {
			return nil, errors.New("stop after cleanup")
		},
	})
	_, _ = service.Apply(context.Background(), UpdateApplyRequest{Source: AutoUpdateSource()})
	fixture.assertCleanup(t)
	fixture.assertDecoyIntact(t)
}

func TestUpdateRunPassesContextToBridgeSelfTest(t *testing.T) {
	site.baseURL(t)
	site.addRelease(t, "v0.2.0", testBinaryPayload(t))
	site.setLatest(t, "v0.2.0")
	withStagedVersion(t, "0.2.0")
	_, self, _ := writeFakeSelf(t)

	var gotCtx atomic.Value
	service := NewUpdateService(UpdateDependencies{
		SelfPath:       func() (string, error) { return self, nil },
		CurrentVersion: func() string { return "0.1.0" },
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := service.Run(ctx, UpdateRunRequest{
		Source: AutoUpdateSource(),
		Output: func(string, ...any) {},
		BridgeSelfTest: func(selfTestCtx context.Context, staged, target string) error {
			gotCtx.Store(selfTestCtx)
			return nil
		},
	}); err != nil {
		t.Fatalf("run: %v", err)
	}
	selfTestCtx, ok := gotCtx.Load().(context.Context)
	if !ok || selfTestCtx == nil {
		t.Fatal("the bridge self test must receive the update context")
	}
	cancel()
	if selfTestCtx.Err() == nil {
		t.Fatal("the bridge self test must receive a context derived from the update context")
	}
}
