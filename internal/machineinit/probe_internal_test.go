package machineinit

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestServeWebUIAddressProbesConfirmFingerprintAndTimeout(t *testing.T) {
	probe := func(address string, port int) (bool, string) {
		if port != 12345 {
			t.Errorf("探测端口 = %d，应为 12345", port)
		}
		switch address {
		case "192.0.2.10":
			return true, "fingerprint-a"
		case "192.0.2.11":
			return true, "fingerprint-b"
		case "192.0.2.12":
			time.Sleep(50 * time.Millisecond)
			return true, "fingerprint-a"
		default:
			return false, ""
		}
	}

	got := confirmedServeWebUIAddressesWithProbe(
		12345,
		"fingerprint-a",
		[]string{"192.0.2.10", "192.0.2.11", "192.0.2.12"},
		probe,
		20*time.Millisecond,
	)
	want := []string{"192.0.2.10", "127.0.0.1"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("探测结果 = %v，应为 %v", got, want)
	}
}

func TestServeWebUIAddressProbesRunInParallel(t *testing.T) {
	const candidateCount = 3
	var active atomic.Int32
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	probe := func(string, int) (bool, string) {
		if active.Add(1) == candidateCount {
			releaseOnce.Do(func() { close(release) })
		}
		<-release
		return true, "fingerprint-a"
	}

	started := time.Now()
	got := confirmedServeWebUIAddressesWithProbe(
		12345,
		"fingerprint-a",
		[]string{"192.0.2.10", "192.0.2.11", "192.0.2.12"},
		probe,
		200*time.Millisecond,
	)
	if len(got) != candidateCount+1 || got[candidateCount] != "127.0.0.1" {
		t.Fatalf("并行探测应返回全部地址和回环地址，实际 %v", got)
	}
	if elapsed := time.Since(started); elapsed >= 200*time.Millisecond {
		t.Fatalf("探测应并行完成，实际耗时 %v", elapsed)
	}
}

func TestServeWebUIProbeTimeoutIsShort(t *testing.T) {
	if serveWebUIProbeTimeout > time.Second {
		t.Fatalf("探测超时为 %v，不应超过 1 秒", serveWebUIProbeTimeout)
	}
}

func TestHTTPSAddressIdentityRequiresManagementPageMarker(t *testing.T) {
	managementPage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html><body><h1>管理员登录</h1><p>sshmgr 管理界面</p></body></html>"))
	}))
	defer managementPage.Close()
	_, portText, err := net.SplitHostPort(managementPage.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	accepted, fingerprint := httpsAddressIdentity("127.0.0.1", port)
	if !accepted || fingerprint == "" {
		t.Fatalf("管理页面应被识别并返回证书公钥指纹，实际 accepted=%t fingerprint=%q", accepted, fingerprint)
	}

	otherPage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html><body>other page</body></html>"))
	}))
	defer otherPage.Close()
	_, otherPortText, err := net.SplitHostPort(otherPage.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	otherPort, err := strconv.Atoi(otherPortText)
	if err != nil {
		t.Fatal(err)
	}
	accepted, _ = httpsAddressIdentity("127.0.0.1", otherPort)
	if accepted {
		t.Fatal("不是 sshmgr 管理页面的 HTTPS 服务不应被识别")
	}
}
