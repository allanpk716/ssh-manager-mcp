package cli

import (
	"context"
	"strings"
	"testing"

	"ssh-manager-mcp/internal/webui"
)

func TestNormalizeComputerNameUsesLegalCharacters(t *testing.T) {
	tests := []struct{ raw, want string }{
		{"Allan 的 MacBook Pro", "allan-macbook-pro"},
		{"workstation-01", "workstation-01"},
		{"我的电脑", "my-computer"},
	}
	for _, test := range tests {
		got := normalizeComputerName(test.raw)
		if got != test.want {
			t.Fatalf("normalizeComputerName(%q) = %q, want %q", test.raw, got, test.want)
		}
	}
}

func TestClientUIJoinerRejectsSecondConcurrentRequest(t *testing.T) {
	joiner := newClientUIJoiner(context.Background())
	joiner.running = true
	_, err := joiner.StartJoin(webui.JoinStart{
		ComputerName: "laptop",
		Address:      "https://192.0.2.10:7878#sha256:" + strings.Repeat("a", 64),
	})
	if err == nil || !strings.Contains(err.Error(), "已有一次加入申请") {
		t.Fatalf("并发申请应被拒绝，实际：%v", err)
	}
}
