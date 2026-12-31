package clientops

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReadPairProjectToken(t *testing.T) {
	configRoot := t.TempDir()
	withEnv(t, map[string]string{"SSHMGR_CONFIG_ROOT": configRoot})
	directory := filepath.Join(configRoot, "ssh-manager", "instances", "laptop")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	content := `{"mcpServers":{"ssh-manager":{"command":"sshmgr","args":["mcp","--cache","--instance","laptop"],"env":{"SSHMGR_TOKEN":"pair-token"}}}}`
	if err := os.WriteFile(filepath.Join(directory, "pair.laptop.mcp.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	token, err := ReadPairProjectToken("laptop")
	if err != nil {
		t.Fatalf("ReadPairProjectToken failed: %v", err)
	}
	if token != "pair-token" {
		t.Fatalf("token = %q", token)
	}
}

func TestReadPairProjectTokenMissingAndInvalid(t *testing.T) {
	configRoot := t.TempDir()
	withEnv(t, map[string]string{"SSHMGR_CONFIG_ROOT": configRoot})
	if _, err := ReadPairProjectToken("missing"); !errors.Is(err, ErrPairArtifactMissing) {
		t.Fatalf("missing artifact error = %v", err)
	}

	directory := filepath.Join(configRoot, "ssh-manager", "instances", "broken")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "pair.broken.mcp.json"), []byte(`{"mcpServers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPairProjectToken("broken"); err == nil || err.Error() == "" {
		t.Fatalf("invalid artifact must return a non-empty error, got %v", err)
	}
}
