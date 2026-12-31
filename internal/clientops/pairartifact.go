package clientops

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrPairArtifactMissing 表示配对生成的 MCP 配置文件不存在。错误文字不包含
// 项目令牌，可以安全显示给用户。
var ErrPairArtifactMissing = errors.New("pair MCP configuration file is missing")

type pairArtifactFile struct {
	MCPServers map[string]struct {
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env"`
	} `json:"mcpServers"`
}

// ReadPairProjectToken reads the real project token from
// pair.<name>.mcp.json. The command line artifact keeps its frozen bare
// command; callers that configure AI tools decide which executable path to use.
func ReadPairProjectToken(instance string) (string, error) {
	directory, _, _, _, err := CachePathsFor(instance)
	if err != nil {
		return "", err
	}
	path := filepath.Join(directory, "pair."+instance+".mcp.json")
	blob, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ErrPairArtifactMissing
		}
		return "", fmt.Errorf("read pair MCP configuration file: %w", err)
	}
	var artifact pairArtifactFile
	if err := json.Unmarshal(blob, &artifact); err != nil {
		return "", fmt.Errorf("parse pair MCP configuration file: %w", err)
	}
	server := artifact.MCPServers[pairMCPServerName]
	if server.Env == nil || server.Env["SSHMGR_TOKEN"] == "" {
		return "", errors.New("pair MCP configuration file has no project token")
	}
	return server.Env["SSHMGR_TOKEN"], nil
}
