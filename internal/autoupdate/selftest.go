package autoupdate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"ssh-manager-mcp/internal/updater"
)

const selfTestEnv = "SSHMGR_UPDATE_SELFTEST"
const selfTestTimeout = 30 * time.Second
const selfTestTotalTimeout = 60 * time.Second
const selfTestMaxAttempts = 3
const selfTestRetryInterval = time.Second
const selfTestStderrLimit = 2 << 10
const selfTestLineLimit = 16 << 20

func runSelfTest(ctx context.Context, cfg Config, staged, targetVersion string) error {
	ctx, cancel := context.WithTimeout(ctx, selfTestTotalTimeout)
	defer cancel()
	return runSelfTestWithRetry(ctx, cfg, staged, targetVersion, runSelfTestOnce, selfTestRetryInterval)
}

func runSelfTestWithRetry(
	ctx context.Context,
	cfg Config,
	staged, targetVersion string,
	attempt func(context.Context, Config, string, string) error,
	retryInterval time.Duration,
) error {
	for attemptNumber := 1; attemptNumber <= selfTestMaxAttempts; attemptNumber++ {
		err := attempt(ctx, cfg, staged, targetVersion)
		if err == nil {
			return nil
		}
		if !selfTestShouldRetry(err) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if attemptNumber == selfTestMaxAttempts {
			return err
		}
		timer := time.NewTimer(retryInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}

func selfTestShouldRetry(err error) bool {
	if err == nil {
		return false
	}
	var mismatch selfTestVersionMismatch
	if errors.As(err, &mismatch) || errors.Is(err, errSelfTestNoTools) {
		return false
	}
	return true
}

func runSelfTestOnce(ctx context.Context, cfg Config, staged, targetVersion string) (returnErr error) {
	// 单次上限从升级的 ctx 派生：桥退出或换手取消升级时，自检子进程立即终止。
	attemptCtx, cancel := context.WithTimeout(ctx, selfTestTimeout)
	defer cancel()
	var stderr *selfTestStderrBuffer
	defer func() {
		if returnErr != nil {
			output := ""
			if stderr != nil {
				output = strings.TrimSpace(stderr.String())
			}
			if output != "" {
				returnErr = selfTestErrorWithOutput(fmt.Errorf(
					"%w\n桥自检错误输出(最后 %d 字节):\n%s",
					returnErr, selfTestStderrLimit, output,
				), cfg.Token)
				return
			}
			returnErr = selfTestErrorWithOutput(returnErr, cfg.Token)
		}
	}()
	cmd := selfTestCommand(attemptCtx, cfg, staged, targetVersion)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr = &selfTestStderrBuffer{limit: selfTestStderrLimit}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	scanner := newSelfTestScanner(stdout)
	waited := false
	defer func() {
		_ = stdin.Close()
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()

	if _, err := stdin.Write(selfTestRequest(1, "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "sshmgr-automatic-update-self-test", "version": "0"},
	})); err != nil {
		return err
	}
	bridgeVersion, err := readSelfTestResponse(scanner, 1)
	if err != nil {
		return err
	}
	if _, err := stdin.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")); err != nil {
		return err
	}
	if _, err := stdin.Write(selfTestRequest(2, "tools/list", map[string]any{})); err != nil {
		return err
	}
	response, err := readSelfToolsResponse(scanner, 2)
	if err != nil {
		return err
	}
	if len(response.Tools) == 0 {
		return errSelfTestNoTools
	}
	if updater.NormalizeVersionOutput(bridgeVersion) != updater.NormalizeVersionOutput(targetVersion) {
		return selfTestVersionMismatch{actual: bridgeVersion, target: targetVersion}
	}
	if err := stdin.Close(); err != nil {
		return err
	}
	waited = true
	return cmd.Wait()
}

var errSelfTestNoTools = errors.New("tools/list returned no tools")

type selfTestVersionMismatch struct {
	actual string
	target string
}

func (e selfTestVersionMismatch) Error() string {
	return fmt.Sprintf("bridge version %q does not match target %q", e.actual, e.target)
}

type selfTestStderrBuffer struct {
	limit int
	data  []byte
}

func (b *selfTestStderrBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return len(p), nil
	}
	b.data = append(b.data, p...)
	if len(b.data) > b.limit {
		b.data = append([]byte(nil), b.data[len(b.data)-b.limit:]...)
	}
	return len(p), nil
}

func (b *selfTestStderrBuffer) String() string {
	return string(b.data)
}

type redactedSelfTestError struct {
	cause   error
	message string
}

func (e *redactedSelfTestError) Error() string { return e.message }
func (e *redactedSelfTestError) Unwrap() error { return e.cause }

func selfTestErrorWithOutput(err error, token string) error {
	if err == nil {
		return nil
	}
	return &redactedSelfTestError{
		cause:   err,
		message: redactSelfTestText(err.Error(), token),
	}
}

func redactSelfTestText(text, token string) string {
	if token == "" {
		return text
	}
	return strings.ReplaceAll(text, token, "[已替换的项目令牌]")
}

func selfTestCommand(ctx context.Context, cfg Config, staged, targetVersion string) *exec.Cmd {
	_ = targetVersion
	args := []string{"mcp", "--cache"}
	if cfg.Instance != "" {
		args = append(args, "--instance", cfg.Instance)
	}
	cmd := exec.CommandContext(ctx, staged, args...)
	cmd.Env = selfTestEnvironment(cfg)
	applyHiddenWindow(cmd)
	return cmd
}

func selfTestEnvironment(cfg Config) []string {
	out := make([]string, 0, len(os.Environ())+5)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "SSHMGR_HOTSWAP_") ||
			strings.HasPrefix(entry, "SSHMGR_CACHE_DIR=") ||
			strings.HasPrefix(entry, "SSHMGR_MCP_INSTANCE=") {
			continue
		}
		out = append(out, entry)
	}
	if cfg.CacheDir != "" && cfg.Instance == "" {
		out = append(out, "SSHMGR_CACHE_DIR="+cfg.CacheDir)
	}
	out = append(out,
		selfTestEnv+"=1",
		"SSHMGR_TOKEN="+cfg.Token,
		"SSHMGR_NO_AUTO_UPDATE=1",
	)
	return out
}

func selfTestRequest(id int, method string, params any) []byte {
	blob, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id, "method": method, "params": params,
	})
	return append(blob, '\n')
}

type selfTestResponse struct {
	ID     *int            `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type selfTestInitializeResult struct {
	ServerInfo struct {
		Version string `json:"version"`
	} `json:"serverInfo"`
}

type selfTestToolsResult struct {
	Tools []struct {
		Name string `json:"name"`
	} `json:"tools"`
}

// newSelfTestScanner 建立整个自检共用的读取器。每次应答都新建扫描器会把
// 后续应答读进上一个扫描器的私有缓冲，第二次读取就永远等不到。
func newSelfTestScanner(reader io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64<<10), selfTestLineLimit)
	return scanner
}

func readSelfTestResponse(scanner *bufio.Scanner, id int) (string, error) {
	response, err := scanSelfTestResponse(scanner, id)
	if err != nil {
		return "", err
	}
	if response.Error != nil {
		return "", fmt.Errorf("initialize failed: %s", response.Error.Message)
	}
	var result selfTestInitializeResult
	if err := json.Unmarshal(response.Result, &result); err != nil {
		return "", err
	}
	if result.ServerInfo.Version == "" {
		return "", errors.New("initialize result has no bridge version")
	}
	return result.ServerInfo.Version, nil
}

func readSelfToolsResponse(scanner *bufio.Scanner, id int) (selfTestToolsResult, error) {
	response, err := scanSelfTestResponse(scanner, id)
	if err != nil {
		return selfTestToolsResult{}, err
	}
	if response.Error != nil {
		return selfTestToolsResult{}, fmt.Errorf("tools/list failed: %s", response.Error.Message)
	}
	var result selfTestToolsResult
	if err := json.Unmarshal(response.Result, &result); err != nil {
		return selfTestToolsResult{}, err
	}
	return result, nil
}

// scanSelfTestResponse 跳过没有 id 或 id 不符的消息（例如通知），直到读到
// 这次请求的应答。
func scanSelfTestResponse(scanner *bufio.Scanner, id int) (selfTestResponse, error) {
	for scanner.Scan() {
		var response selfTestResponse
		if err := json.Unmarshal(scanner.Bytes(), &response); err != nil {
			continue
		}
		if response.ID == nil || *response.ID != id {
			continue
		}
		return response, nil
	}
	if err := scanner.Err(); err != nil {
		return selfTestResponse{}, err
	}
	return selfTestResponse{}, errors.New("bridge self test closed output before answering")
}
