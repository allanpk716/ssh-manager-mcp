package sshbroker

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/testsshd"
)

// TestConnectServerEntryDialerUnknownTriesOtherRegisteredAddress: 本机没有登
// 记为设备时，服务器条目的主地址失败后仍要尝试目标设备登记的另一个地址。
func TestConnectServerEntryDialerUnknownTriesOtherRegisteredAddress(t *testing.T) {
	fixtureAddr, hostKey, cleanup := testsshd.Start(t, testsshd.Options{Password: "pw"})
	defer cleanup()
	srv := entryAt("srv-a", "192.168.50.10", portOf(fixtureAddr))
	st := &fakeHostKeyStore{pins: map[string]*store.Pin{
		srv.ID: {Blob: hostKey.Marshal(), Format: store.PinFormatBlob},
	}}
	cache := NewFileDialSuccessCache(t.TempDir() + "/ssh-dial-successes.json")

	var attempted []string
	original := lowLevelDial
	lowLevelDial = func(ctx context.Context, host string, port int, user string, auth ssh.AuthMethod, hostKeyCb ssh.HostKeyCallback, ka keepAliveSpec, _ []string) (*Client, error) {
		attempted = append(attempted, host)
		if host == "192.168.50.10" {
			return nil, errors.New("dial 192.168.50.10: connection refused")
		}
		return connectWith(ctx, hostOf(fixtureAddr), portOf(fixtureAddr), user, auth, hostKeyCb, ka, nil)
	}
	t.Cleanup(func() { lowLevelDial = original })

	cli, result, err := ConnectServerEntryWithResult(context.Background(), ServerDialRequest{
		Server: srv, Auth: PasswordAuth("pw"), HostKeys: st, SuccessCache: cache,
		Topology: StaticDialTopology{
			TargetMemberships: []*models.NetworkMembership{
				membershipAt("web-1", "physical", "物理局域网", models.NetworkPhysical, "192.168.50.10", 1),
				membershipAt("web-1", "virtual", "虚拟局域网", models.NetworkVirtual, "100.64.7.10", 2),
			},
		},
	})
	if err != nil {
		t.Fatalf("registered address must connect after fallback fails: %v", err)
	}
	defer cli.Close()
	if strings.Join(attempted, ",") != "192.168.50.10,100.64.7.10" {
		t.Fatalf("attempted addresses = %v, want fallback then registered", attempted)
	}
	if result.SuccessAddress != "100.64.7.10" || result.SuccessNetworkName != "虚拟局域网" ||
		result.SuccessSource != models.DialAddressSourceRegistered {
		t.Fatalf("success = %+v, want the registered virtual-network address", result)
	}

	attempted = nil
	lowLevelDial = func(_ context.Context, host string, _ int, _ string, _ ssh.AuthMethod, _ ssh.HostKeyCallback, _ keepAliveSpec, _ []string) (*Client, error) {
		attempted = append(attempted, host)
		return nil, errors.New("unavailable")
	}
	_, _, _ = ConnectServerEntry(context.Background(), ServerDialRequest{
		Server: srv, Auth: PasswordAuth("pw"), HostKeys: st, SuccessCache: cache,
		Topology: StaticDialTopology{
			TargetMemberships: []*models.NetworkMembership{
				membershipAt("web-1", "physical", "物理局域网", models.NetworkPhysical, "192.168.50.10", 1),
				membershipAt("web-1", "virtual", "虚拟局域网", models.NetworkVirtual, "100.64.7.10", 2),
			},
		},
	})
	if strings.Join(attempted, ",") != "100.64.7.10,192.168.50.10" {
		t.Fatalf("second attempt order = %v, want the last successful registered address first", attempted)
	}
}

// TestConnectServerEntryOtherRegisteredAddressWrongHostDoesNotSendPassword:
// 其他地址上恰好是另一台机器时，主机密钥不同会让这个地址被跳过；在核对
// 通过前，登录密码不会发给那台机器。
func TestConnectServerEntryOtherRegisteredAddressWrongHostDoesNotSendPassword(t *testing.T) {
	wrongSigner := fixedSigner(t)
	var authRequests atomic.Int64
	wrongAddr, _, cleanup := testsshd.Start(t, testsshd.Options{
		HostKey: wrongSigner, Password: "pw", AuthRequests: &authRequests,
	})
	defer cleanup()
	pinned := testPublicKey(t)
	srv := entryAt("srv-a", "192.168.50.10", portOf(wrongAddr))
	st := &fakeHostKeyStore{pins: map[string]*store.Pin{
		srv.ID: {Blob: pinned.Marshal(), Format: store.PinFormatBlob},
	}}

	original := lowLevelDial
	lowLevelDial = func(ctx context.Context, host string, port int, user string, auth ssh.AuthMethod, hostKeyCb ssh.HostKeyCallback, ka keepAliveSpec, _ []string) (*Client, error) {
		if host == "192.168.50.10" {
			return nil, errors.New("dial 192.168.50.10: connection refused")
		}
		return connectWith(ctx, hostOf(wrongAddr), portOf(wrongAddr), user, auth, hostKeyCb, ka, nil)
	}
	t.Cleanup(func() { lowLevelDial = original })

	_, result, err := ConnectServerEntryWithResult(context.Background(), ServerDialRequest{
		Server: srv, Auth: PasswordAuth("pw"), HostKeys: st,
		Topology: StaticDialTopology{
			TargetMemberships: []*models.NetworkMembership{
				membershipAt("web-1", "physical", "物理局域网", models.NetworkPhysical, "192.168.50.10", 1),
				membershipAt("web-1", "virtual", "虚拟局域网", models.NetworkVirtual, "100.64.7.10", 2),
			},
		},
	})
	if !strings.Contains(err.Error(), "虚拟局域网 第1个地址：") {
		t.Fatalf("error must name the skipped address class: %v", err)
	}
	if result.Hint != otherRegisteredAddressesTriedHint {
		t.Fatalf("hint = %q, want %q", result.Hint, otherRegisteredAddressesTriedHint)
	}
	if authRequests.Load() != 0 {
		t.Fatalf("wrong host must not receive password authentication requests, got %d", authRequests.Load())
	}
}

// TestConnectServerEntryLoginAddressWrongHostDoesNotSendPassword: 服务器条目的
// 登录地址上恰好是另一台机器时，主机密钥核对不通过就跳过；登录密码不会
// 发给那台机器。
func TestConnectServerEntryLoginAddressWrongHostDoesNotSendPassword(t *testing.T) {
	wrongSigner := fixedSigner(t)
	var authRequests atomic.Int64
	wrongAddr, _, cleanup := testsshd.Start(t, testsshd.Options{
		HostKey: wrongSigner, Password: "pw", AuthRequests: &authRequests,
	})
	defer cleanup()
	pinned := testPublicKey(t)
	srv := entryAt("srv-a", "192.168.50.10", portOf(wrongAddr))
	st := &fakeHostKeyStore{pins: map[string]*store.Pin{
		srv.ID: {Blob: pinned.Marshal(), Format: store.PinFormatBlob},
	}}

	original := lowLevelDial
	lowLevelDial = func(ctx context.Context, host string, port int, user string, auth ssh.AuthMethod, hostKeyCb ssh.HostKeyCallback, ka keepAliveSpec, _ []string) (*Client, error) {
		if host == "192.168.50.20" {
			return nil, errors.New("dial 192.168.50.20: connection refused")
		}
		return connectWith(ctx, hostOf(wrongAddr), portOf(wrongAddr), user, auth, hostKeyCb, ka, nil)
	}
	t.Cleanup(func() { lowLevelDial = original })

	_, result, err := ConnectServerEntryWithResult(context.Background(), ServerDialRequest{
		Server: srv, Auth: PasswordAuth("pw"), HostKeys: st,
		Topology: StaticDialTopology{
			TargetMemberships: []*models.NetworkMembership{
				membershipAt("web-1", "physical", "物理局域网", models.NetworkPhysical, "192.168.50.20", 1),
			},
			DialerMemberships: []*models.NetworkMembership{
				membershipAt("laptop", "physical", "物理局域网", models.NetworkPhysical, "192.168.50.21", 2),
			},
			DialerKnown: true,
		},
	})
	if !strings.Contains(err.Error(), "主地址：") {
		t.Fatalf("error must name the login address: %v", err)
	}
	if result.SuccessAddress != "" {
		t.Fatalf("wrong host must not be recorded as success: %+v", result)
	}
	if authRequests.Load() != 0 {
		t.Fatalf("wrong host must not receive password authentication requests, got %d", authRequests.Load())
	}
}

// TestConnectServerEntrySingleUnreachableAddressHonorsEnvironmentTimeout:
// 只有一个不可达地址时，显式设置的环境变量必须约束建立连接到主机密钥校
// 验的时间，测试进程不能等默认 15 秒。
func TestConnectServerEntrySingleUnreachableAddressHonorsEnvironmentTimeout(t *testing.T) {
	t.Setenv(AddressTimeoutEnv, "20ms")
	srv := entryAt("srv-a", "192.168.50.10", 2202)
	original := lowLevelDial
	lowLevelDial = func(ctx context.Context, _ string, _ int, _ string, _ ssh.AuthMethod, _ ssh.HostKeyCallback, _ keepAliveSpec, _ []string) (*Client, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	t.Cleanup(func() { lowLevelDial = original })

	started := time.Now()
	_, result, err := ConnectServerEntryWithResult(context.Background(), ServerDialRequest{
		Server: srv, Auth: PasswordAuth("pw"),
		HostKeys: &fakeHostKeyStore{pins: map[string]*store.Pin{
			srv.ID: {Blob: []byte("anchor"), Format: store.PinFormatBlob},
		}},
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unreachable single address must return connection timeout, got %v", err)
	}
	if len(result.Attempts) != 1 || result.Attempts[0].FailureReason != models.ConnectionTestFailureTimeout {
		t.Fatalf("failure classification = %+v, want connection timeout", result.Attempts)
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("single address returned after %s, want the explicit 20ms environment timeout", elapsed)
	}
}
