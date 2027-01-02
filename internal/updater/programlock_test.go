package updater

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProgramUpdateLockIsNonBlockingAndReusable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sshmgr")
	if err := os.WriteFile(path, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	first, err := AcquireProgramUpdateLock(path)
	if err != nil {
		t.Fatalf("acquire first: %v", err)
	}
	_, err = AcquireProgramUpdateLock(path)
	if !errors.Is(err, ErrProgramUpdateBusy) {
		t.Fatalf("second acquire = %v, want busy", err)
	}
	first.Unlock()
	second, err := AcquireProgramUpdateLock(path)
	if err != nil {
		t.Fatalf("acquire after unlock: %v", err)
	}
	second.Unlock()
}

func TestProgramUpdateLockReleasedWhenHolderProcessDies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sshmgr")
	if err := os.WriteFile(path, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(os.Args[0], "-test.run=TestProgramUpdateLockHelperProcess")
	helper.Env = append(os.Environ(), "SSHMGR_UPDATER_LOCK_HELPER="+path)
	stdout, err := helper.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	line := make([]byte, 128)
	n, err := stdout.Read(line)
	if err != nil || !strings.HasPrefix(string(line[:n]), "locked") {
		_ = helper.Process.Kill()
		_ = helper.Wait()
		t.Fatalf("wait helper lock: read=%d err=%v", n, err)
	}
	if err := helper.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = helper.Wait()

	deadline := time.Now().Add(3 * time.Second)
	for {
		lock, err := AcquireProgramUpdateLock(path)
		if err == nil {
			lock.Unlock()
			return
		}
		if !errors.Is(err, ErrProgramUpdateBusy) {
			t.Fatalf("acquire after holder death: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatal("lock was not released after holder process died")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestProgramUpdateLockHelperProcess(t *testing.T) {
	path := os.Getenv("SSHMGR_UPDATER_LOCK_HELPER")
	if path == "" {
		return
	}
	lock, err := AcquireProgramUpdateLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	_, _ = os.Stdout.WriteString("locked\n")
	for {
		time.Sleep(time.Hour)
	}
}
