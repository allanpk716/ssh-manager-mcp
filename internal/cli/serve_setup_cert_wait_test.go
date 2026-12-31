package cli

import (
	"errors"
	"io"
	"testing"
	"time"
)

// 刚启动的服务还没生成证书时，安装流程必须继续等，而不是报错退出。
func TestServeSetupServiceWaitsForCertificate(t *testing.T) {
	old := serveSetupDependencies
	t.Cleanup(func() { serveSetupDependencies = old })
	calls := 0
	serveSetupDependencies.OperatingSystem = func() string { return "darwin" }
	serveSetupDependencies.ServiceStatus = func() (serveSetupServiceState, error) { return serveSetupServiceState{}, nil }
	serveSetupDependencies.InstallService = func(string) error { return nil }
	serveSetupDependencies.Now = time.Now
	serveSetupDependencies.Sleep = func(time.Duration) {}
	serveSetupDependencies.CertificateFingerprint = func() (string, error) {
		if calls++; calls < 3 {
			return "", errors.New("serve cert not initialized")
		}
		return "sha256:ab", nil
	}
	serveSetupDependencies.ProbeWebUI = func(_ string, _ int, fingerprint string) bool { return fingerprint == "sha256:ab" }
	if err := runServeSetupService(io.Discard, nil, serveSetupOptions{Addr: "0.0.0.0:7878"}, serveSetupListen{Port: 7879}, 7878, "0.0.0.0"); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("读取证书次数=%d，应为 3", calls)
	}
}
