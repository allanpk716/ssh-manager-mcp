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
const selfTestLineLimit = 16 << 20

func runSelfTest(ctx context.Context, cfg Config, staged, targetVersion string) error {
	// 上限从升级的 ctx 派生：桥退出或换手取消升级时，自检子进程立即终止。
	ctx, cancel := context.WithTimeout(ctx, selfTestTimeout)
	defer cancel()
	cmd := selfTestCommand(ctx, cfg, staged, targetVersion)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = io.Discard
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
		return errors.New("tools/list returned no tools")
	}
	if updater.NormalizeVersionOutput(bridgeVersion) != updater.NormalizeVersionOutput(targetVersion) {
		return fmt.Errorf("bridge version %q does not match target %q", bridgeVersion, targetVersion)
	}
	if err := stdin.Close(); err != nil {
		return err
	}
	waited = true
	return cmd.Wait()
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
