package clientops

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadFileWithTransientRetryRetriesInjectedTransientError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.meta.json")
	calls := 0
	transient := errors.New("injected sharing conflict")
	read := func(string) ([]byte, error) {
		calls++
		if calls < 3 {
			return nil, transient
		}
		return []byte("complete"), nil
	}
	blob, err := readFileWithTransientRetry(read, path, func(err error) bool {
		return errors.Is(err, transient)
	})
	if err != nil {
		t.Fatalf("retrying read: %v", err)
	}
	if string(blob) != "complete" {
		t.Fatalf("read body = %q", blob)
	}
	if calls != 3 {
		t.Fatalf("read calls = %d, want 3", calls)
	}
}

func TestReadFileWithTransientRetryReturnsOtherErrorsImmediately(t *testing.T) {
	missing := os.ErrNotExist
	calls := 0
	read := func(string) ([]byte, error) {
		calls++
		return nil, missing
	}
	start := time.Now()
	if _, err := readFileWithTransientRetry(read, "unused", func(error) bool { return false }); !errors.Is(err, missing) {
		t.Fatalf("error = %v, want missing-file error", err)
	}
	if calls != 1 {
		t.Fatalf("read calls = %d, want 1", calls)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("a non-transient error must return immediately, took %v", elapsed)
	}
}

func TestReadAtomicallyReplacedFileReturnsMissingFileImmediately(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent")
	if _, err := readAtomicallyReplacedFile(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error = %v, want missing-file error", err)
	}
}
