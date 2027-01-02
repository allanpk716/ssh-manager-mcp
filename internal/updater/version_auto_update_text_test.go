package updater

import (
	"strings"
	"testing"
)

func TestClientAutoUpdateStatusTextIsPlainLanguage(t *testing.T) {
	selfTest := ClientAutoUpdateStatusText("selftest_failed")
	if selfTest != "新版本试启动没有通过，已继续使用旧版本，稍后会自动重试" {
		t.Fatalf("selftest_failed 文案 = %q", selfTest)
	}
	for _, status := range []string{"download_failed", "verify_failed", "selftest_failed", "replace_failed"} {
		text := ClientAutoUpdateStatusText(status)
		if text == "" {
			t.Fatalf("%s 没有文案", status)
		}
		if strings.Contains(text, "桥") || strings.Contains(text, "自检") {
			t.Fatalf("%s 文案不该使用「桥」或「自检」：%q", status, text)
		}
		if status != "no_permission" && !strings.Contains(text, "已继续使用旧版本，稍后会自动重试") {
			t.Fatalf("%s 文案必须说明会继续用旧版本并自动重试：%q", status, text)
		}
		if status != "no_permission" && strings.Contains(text, "sshmgr update") {
			t.Fatalf("%s 文案不该要求手动运行命令：%q", status, text)
		}
	}
	if !strings.Contains(ClientAutoUpdateStatusText("no_permission"), "sshmgr update") {
		t.Fatal("no_permission 文案必须给出管理员身份运行 sshmgr update 的出路")
	}
}

func TestVersionMismatchHintWithFailureMentionsCommandOnce(t *testing.T) {
	hint := VersionMismatchHintDetailed("0.1.0", "0.2.0", false, true, ClientAutoUpdateStatusText("no_permission"))
	if count := strings.Count(hint, "sshmgr update"); count != 1 {
		t.Fatalf("no_permission 提示只应出现一次命令，出现 %d 次：%q", count, hint)
	}
	for _, status := range []string{"download_failed", "verify_failed", "selftest_failed", "replace_failed"} {
		hint := VersionMismatchHintDetailed("0.1.0", "0.2.0", false, true, ClientAutoUpdateStatusText(status))
		if strings.Contains(hint, "sshmgr update") {
			t.Fatalf("%s 提示不该再要求手动命令：%q", status, hint)
		}
		if !strings.Contains(hint, "自动升级失败") {
			t.Fatalf("%s 提示必须包含失败说明：%q", status, hint)
		}
	}
}
