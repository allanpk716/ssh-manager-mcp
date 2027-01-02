package ops

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"ssh-manager-mcp/internal/updater"
)

func TestUpdateServiceProgramLockAllowsOnlyOneDownloader(t *testing.T) {
	site.baseURL(t)
	site.addRelease(t, "v0.2.0", testBinaryPayload(t))
	site.setLatest(t, "v0.2.0")
	withStagedVersion(t, "0.2.0")
	_, self, _ := writeFakeSelf(t)

	var downloads atomic.Int64
	newService := func(pause func()) *UpdateService {
		return NewUpdateService(UpdateDependencies{
			SelfPath:       func() (string, error) { return self, nil },
			CurrentVersion: func() string { return "0.1.0" },
			ClientState:    func(string) (UpdateClientState, error) { return UpdateClientState{}, nil },
			DownloadAsset: func(ctx context.Context, url, want, dir string) (string, error) {
				if want != "" {
					downloads.Add(1)
				}
				if pause != nil {
					pause()
				}
				return updater.DownloadAsset(ctx, url, want, dir)
			},
		})
	}
	release := make(chan struct{})
	first := newService(func() { <-release })
	first.downloadPause = func() { <-release }
	done := make(chan error, 1)
	go func() {
		_, err := first.Run(context.Background(), UpdateRunRequest{
			Source: CLISource(), Output: func(string, ...any) {},
		})
		done <- err
	}()

	deadline := time.Now().Add(2 * time.Second)
	for first.UpgradeInProgress() == false && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if first.UpgradeInProgress() == false {
		t.Fatal("first update did not start")
	}
	second := newService(nil)
	_, err := second.Run(context.Background(), UpdateRunRequest{
		Source: CLISource(), Output: func(string, ...any) {},
	})
	if !errors.Is(err, updater.ErrProgramUpdateBusy) {
		t.Fatalf("second update = %v, want program lock busy", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("first update: %v", err)
	}
	if downloads.Load() != 1 {
		t.Fatalf("downloads = %d, want 1", downloads.Load())
	}
}

func TestUpdateRunCancelBeforeReplaceLeavesBinaryUnchanged(t *testing.T) {
	site.baseURL(t)
	site.addRelease(t, "v0.2.0", testBinaryPayload(t))
	site.setLatest(t, "v0.2.0")
	withStagedVersion(t, "0.2.0")
	_, self, original := writeFakeSelf(t)

	ctx, cancel := context.WithCancel(context.Background())
	service := NewUpdateService(UpdateDependencies{
		SelfPath:       func() (string, error) { return self, nil },
		CurrentVersion: func() string { return "0.1.0" },
		ClientState:    func(string) (UpdateClientState, error) { return UpdateClientState{}, nil },
	})
	_, err := service.Run(ctx, UpdateRunRequest{
		Source: CLISource(),
		Output: func(string, ...any) {},
		Confirm: func(string) (bool, error) {
			cancel()
			return true, nil
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled run = %v, want context.Canceled", err)
	}
	kept, readErr := os.ReadFile(self)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(kept) != string(original) {
		t.Fatal("cancellation before replacement must not change the binary")
	}
}
