package cli

import (
	"bytes"
	"errors"
	"testing"
)

// TestServeInstallRefusesUserLevelVaultBeforeAnyWrite: the location guard runs
// before the master-key probe, the executable lookup and the service manager.
func TestServeInstallRefusesUserLevelVaultBeforeAnyWrite(t *testing.T) {
	refusal := errors.New("多机部署的中心机（权威端）必须把数据放在系统目录")
	previous := serveValidateAuthorityVaultLocation
	serveValidateAuthorityVaultLocation = func() error { return refusal }
	t.Cleanup(func() { serveValidateAuthorityVaultLocation = previous })

	out := &bytes.Buffer{}
	err := installServeService("127.0.0.1:7878", "", "", out)
	if !errors.Is(err, refusal) {
		t.Fatalf("serve install 应原样返回位置校验错误，实际：%v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("拒绝发生在任何写入或安装输出之前，实际输出：\n%s", out.String())
	}
}
