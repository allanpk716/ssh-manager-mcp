package main

import (
	"bufio"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// TestStandardInputCloseStopsServer 验证 #318 的自清理路径：标准输入管道
// 关闭（父进程退出或崩溃）时服务自行关监听退出。子进程用测试二进制本身
// 扮演，靠 TESTSSHD_CHILD 环境变量区分，进入真实 run()。
func TestStandardInputCloseStopsServer(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "test-key.pem")
	child := exec.Command(os.Args[0], "-test.run=TestStandardInputCloseChildProcess")
	child.Env = append(os.Environ(), "TESTSSHD_CHILD=1", "TESTSSHD_KEY_PATH="+keyPath)
	standardInput, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer standardInput.Close()
	standardOutput, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() {
		exited <- child.Wait()
	}()
	address := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(standardOutput).ReadString('\n')
		address <- strings.TrimSpace(line)
	}()
	select {
	case line := <-address:
		if !strings.HasPrefix(line, "127.0.0.1:") {
			t.Fatalf("子进程应先打印监听地址，实际输出首行：%q", line)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("等待子进程打印监听地址超时")
	}
	if err := standardInput.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("标准输入关闭后子进程应以退出码 0 退出，实际：%v", err)
		}
	case <-time.After(10 * time.Second):
		_ = child.Process.Kill()
		t.Fatal("标准输入关闭后子进程 10 秒内没有自行退出")
	}
}

// TestStandardInputCloseChildProcess 只在子进程模式运行：调用真实 run()，
// 阻塞在 Accept 循环里，直到父测试进程关闭标准输入管道。
func TestStandardInputCloseChildProcess(t *testing.T) {
	if os.Getenv("TESTSSHD_CHILD") != "1" {
		t.Skip("只作为 TestStandardInputCloseStopsServer 的子进程运行")
	}
	if err := run(os.Getenv("TESTSSHD_KEY_PATH")); err != nil {
		t.Fatal(err)
	}
}

// TestShareReachProbeResponder 验证连通检查用例使用的本机 SSH 服务能真实
// 执行固定探测命令，并把本机测试端口映射成网络硬盘的 445 端口。
func TestShareReachProbeResponder(t *testing.T) {
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	targetAddress, ok := target.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("测试目标地址类型错误：%T", target.Addr())
	}

	keyPath := filepath.Join(t.TempDir(), "test-key.pem")
	child := exec.Command(os.Args[0], "-test.run=TestStandardInputCloseChildProcess")
	child.Env = append(os.Environ(), "TESTSSHD_CHILD=1", "TESTSSHD_KEY_PATH="+keyPath,
		fmt.Sprintf("SSHMGR_E2E_TEST_SSHD_SHARE_REACH_TARGET_PORT=%d", targetAddress.Port))
	standardInput, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer standardInput.Close()
	standardOutput, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = standardInput.Close()
		_ = child.Wait()
	}()
	line, err := bufio.NewReader(standardOutput).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	address := strings.TrimSpace(line)

	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		t.Fatal("测试私钥不是 PEM 格式")
	}
	privateKey, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	client, err := ssh.Dial("tcp", address, &ssh.ClientConfig{
		User: "owner", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	output, err := session.Output("sshmgr_probe_one 0 127.0.0.1 445 1\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(output), "SSHMGR-PROBE 0 ok ") {
		t.Fatalf("探测输出不正确：%q", string(output))
	}
	legacySession, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer legacySession.Close()
	legacyOutput, err := legacySession.Output("probe-one 0 127.0.0.1 445 1\n")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(legacyOutput)) != "" {
		t.Fatalf("旧的 probe-one 分支已删除，不应再返回结果：%q", string(legacyOutput))
	}
}
