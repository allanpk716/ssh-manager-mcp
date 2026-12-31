package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/store"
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

func TestClientUIJoinerEstimatesConfirmDeadlineFromApproval(t *testing.T) {
	joiner := newClientUIJoiner(context.Background())
	joiner.request = 7
	if !joiner.setCurrentPhaseApproved(7, "laptop", "https://192.0.2.10:7878", "482913") {
		t.Fatal("当前请求应能进入已批准阶段")
	}
	status := joiner.JoinStatus()
	if status.Phase != webui.JoinPhaseApproved {
		t.Fatalf("阶段=%q，应为已批准", status.Phase)
	}
	if !status.DeadlineEstimated {
		t.Fatalf("协议未返回截止时间时应标记为估算值：%#v", status)
	}
	if remaining := time.Until(status.ExpiresAt); remaining <= 0 || remaining > store.PairApprovedWindow() {
		t.Fatalf("完成加入的估算时限应在批准窗口内，剩余 %v", remaining)
	}
}
