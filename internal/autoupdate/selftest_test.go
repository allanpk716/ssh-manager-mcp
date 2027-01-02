package autoupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func selfTestJSONLine(id any, result any) string {
	blob, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	if err != nil {
		panic(err)
	}
	return string(blob)
}

func TestReadSelfTestResponsesShareOneBuffer(t *testing.T) {
	initialize := selfTestJSONLine(1, map[string]any{
		"serverInfo": map[string]any{"version": "0.2.0"},
	})
	tools := selfTestJSONLine(2, map[string]any{
		"tools": []map[string]any{{"name": "list_servers"}},
	})
	// 两个应答一次性可读：第一次扫描若把第二行读进私有缓冲，第二次读取
	// 就会丢失它。
	reader := strings.NewReader(initialize + "\n" + tools + "\n")
	scanner := newSelfTestScanner(reader)
	version, err := readSelfTestResponse(scanner, 1)
	if err != nil {
		t.Fatalf("read initialize response: %v", err)
	}
	if version != "0.2.0" {
		t.Fatalf("initialize version = %q, want 0.2.0", version)
	}
	toolsResult, err := readSelfToolsResponse(scanner, 2)
	if err != nil {
		t.Fatalf("read tools response: %v", err)
	}
	if len(toolsResult.Tools) != 1 || toolsResult.Tools[0].Name != "list_servers" {
		t.Fatalf("tools response = %+v", toolsResult)
	}
}

func TestSelfTestStderrBufferKeepsLastTwoKiB(t *testing.T) {
	buffer := &selfTestStderrBuffer{limit: 2048}
	prefix := "old-output-"
	suffix := strings.Repeat("b", 2048)
	if _, err := buffer.Write([]byte(prefix + suffix)); err != nil {
		t.Fatal(err)
	}
	got := buffer.String()
	if len(got) != len(suffix) || got != suffix {
		t.Fatalf("buffer = %q, want %q", got, suffix)
	}
}

func TestSelfTestErrorRedactsProjectToken(t *testing.T) {
	token := "project-token-value"
	cause := errors.New("child failed with " + token)
	err := selfTestErrorWithOutput(fmt.Errorf("self test: %w", cause), token)
	if err == nil {
		t.Fatal("self test error must be returned")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("self test error must not contain the project token: %s", err)
	}
	if !strings.Contains(err.Error(), "[已替换的项目令牌]") {
		t.Fatalf("self test error must mark the replacement: %s", err)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("the original error must stay wrapped: %v", err)
	}
}

func TestSelfTestRetryStopsAtThreeAttempts(t *testing.T) {
	calls := 0
	attempt := func(context.Context, Config, string, string) error {
		calls++
		return errors.New("transient self test failure")
	}
	err := runSelfTestWithRetry(context.Background(), Config{}, "staged", "0.2.0", attempt, 0)
	if err == nil {
		t.Fatal("a persistent failure must be returned")
	}
	if calls != selfTestMaxAttempts {
		t.Fatalf("self test attempts = %d, want %d", calls, selfTestMaxAttempts)
	}
}

func TestSelfTestDoesNotRetryVersionMismatch(t *testing.T) {
	calls := 0
	attempt := func(context.Context, Config, string, string) error {
		calls++
		return selfTestVersionMismatch{actual: "0.1.0", target: "0.2.0"}
	}
	start := time.Now()
	err := runSelfTestWithRetry(context.Background(), Config{}, "staged", "0.2.0", attempt, time.Hour)
	if err == nil {
		t.Fatal("a version mismatch must fail")
	}
	if calls != 1 {
		t.Fatalf("version mismatch attempts = %d, want 1", calls)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("a deterministic failure must not wait, took %v", elapsed)
	}
}

func TestSelfTestDoesNotRetryNoTools(t *testing.T) {
	calls := 0
	attempt := func(context.Context, Config, string, string) error {
		calls++
		return errSelfTestNoTools
	}
	err := runSelfTestWithRetry(context.Background(), Config{}, "staged", "0.2.0", attempt, time.Hour)
	if !errors.Is(err, errSelfTestNoTools) {
		t.Fatalf("error = %v, want no-tools error", err)
	}
	if calls != 1 {
		t.Fatalf("no-tools attempts = %d, want 1", calls)
	}
}

func TestSelfTestDoesNotRetryWhenContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	attempt := func(context.Context, Config, string, string) error {
		calls++
		return errors.New("transient self test failure")
	}
	err := runSelfTestWithRetry(ctx, Config{}, "staged", "0.2.0", attempt, time.Hour)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if calls != 1 {
		t.Fatalf("cancelled self test attempts = %d, want 1", calls)
	}
}

func TestReadSelfTestSkipsNotificationsAndMismatchedIDs(t *testing.T) {
	notification := `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	other := selfTestJSONLine(2, map[string]any{
		"tools": []map[string]any{{"name": "list_servers"}},
	})
	initialize := selfTestJSONLine(1, map[string]any{
		"serverInfo": map[string]any{"version": "0.2.0"},
	})
	reader := strings.NewReader(notification + "\n" + other + "\n" + initialize + "\n")
	scanner := newSelfTestScanner(reader)
	version, err := readSelfTestResponse(scanner, 1)
	if err != nil {
		t.Fatalf("read initialize response: %v", err)
	}
	if version != "0.2.0" {
		t.Fatalf("initialize version = %q, want 0.2.0", version)
	}
}

func TestSelfTestScannerAcceptsLargeLines(t *testing.T) {
	big := selfTestJSONLine(1, map[string]any{
		"serverInfo": map[string]any{"version": "0.2.0"},
		"padding":    strings.Repeat("x", 1500*1024),
	})
	scanner := newSelfTestScanner(strings.NewReader(big + "\n"))
	if _, err := readSelfTestResponse(scanner, 1); err != nil {
		t.Fatalf("a 1.5 MiB line must be accepted: %v", err)
	}
}

func TestRunSelfTestHonoursParentContext(t *testing.T) {
	cfg := baseConfig(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// 用真实存在的程序:Windows 会先报「找不到文件」,盖住取消。
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = runSelfTest(ctx, cfg, program, "0.2.0")
	if err == nil {
		t.Fatal("a cancelled self test must fail")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("cancellation must be immediate, took %v", elapsed)
	}
}
