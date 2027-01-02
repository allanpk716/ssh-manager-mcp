// testsshd 启动只接受指定私钥的本机 SSH 测试服务。它把私钥写到命令行指
// 定路径，向标准输出打印实际监听地址，供 Playwright 测试进程读取；标准
// 输入管道关闭或收到 SIGINT/SIGTERM 时关监听退出，不会脱离管理常驻。
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "用法：testsshd <私钥输出路径>")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(keyPath string) error {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		return err
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		return err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateDER})
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return err
	}

	configuration := &ssh.ServerConfig{}
	configuration.AddHostKey(signer)
	allowedKey := signer.PublicKey().Marshal()
	configuration.PublicKeyCallback = func(_ ssh.ConnMetadata, presented ssh.PublicKey) (*ssh.Permissions, error) {
		if string(presented.Marshal()) == string(allowedKey) {
			return nil, nil
		}
		return nil, io.EOF
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	fmt.Println(listener.Addr().String())
	_ = os.Stdout.Sync()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stop
		_ = listener.Close()
	}()
	watchStandardInputClose(listener)
	handshakeDelay := time.Duration(0)
	if delayText := os.Getenv("SSHMGR_E2E_TEST_SSHD_DELAY_MS"); delayText != "" {
		delayMilliseconds, err := strconv.Atoi(delayText)
		if err != nil || delayMilliseconds < 0 {
			return fmt.Errorf("SSHMGR_E2E_TEST_SSHD_DELAY_MS 必须是非负整数毫秒数")
		}
		handshakeDelay = time.Duration(delayMilliseconds) * time.Millisecond
	}
	for {
		connection, err := listener.Accept()
		if err != nil {
			return nil
		}
		go serve(connection, configuration, handshakeDelay)
	}
}

// watchStandardInputClose 在标准输入是管道时监视它关闭：测试助手直接拉起
// 本工具并把标准输入接在自己的管道上，测试进程退出（无论正常收尾还是崩
// 溃）后管道关闭，这里立即关监听让本工具自行退出。没有这条路径，测试进
// 程意外终止时本工具会脱离管理常驻并继续监听端口（#318）。
func watchStandardInputClose(listener net.Listener) {
	information, err := os.Stdin.Stat()
	if err != nil || information.Mode()&os.ModeNamedPipe == 0 {
		return
	}
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		_ = listener.Close()
	}()
}

func serve(connection net.Conn, configuration *ssh.ServerConfig, handshakeDelay time.Duration) {
	defer connection.Close()
	if handshakeDelay > 0 {
		time.Sleep(handshakeDelay)
	}
	server, channels, requests, err := ssh.NewServerConn(connection, configuration)
	if err != nil {
		return
	}
	defer server.Close()
	go ssh.DiscardRequests(requests)
	for channel := range channels {
		if channel.ChannelType() != "session" {
			_ = channel.Reject(ssh.UnknownChannelType, "只支持会话通道")
			continue
		}
		accepted, requests, err := channel.Accept()
		if err != nil {
			continue
		}
		go serveSession(accepted, requests)
	}
}

func serveSession(channel ssh.Channel, requests <-chan *ssh.Request) {
	defer channel.Close()
	done := make(chan struct{})
	go func() {
		for request := range requests {
			if request.WantReply {
				_ = request.Reply(request.Type == "exec" || request.Type == "shell", nil)
			}
			if request.Type == "exec" {
				if output := fixedDetectOutput(request); output != "" {
					_, _ = channel.Write([]byte(output))
				} else {
					var payload struct{ Command string }
					if err := ssh.Unmarshal(request.Payload, &payload); err == nil {
						writeProbeResponse(channel, payload.Command)
					}
				}
				_, _ = channel.Write(nil)
				_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
				close(done)
				break
			}
		}
	}()
	<-done
}

// fixedDetectOutput 在环境变量 SSHMGR_E2E_TEST_SSHD_NET_OUTPUT 设置了固
// 定识别输出时，对网络地址识别命令返回这份输出，供机器地图自动整理的
// 浏览器测试使用。识别命令的固定输出协议以 SSHMGR-NET 标记开头，这里只
// 识别这个标记，不解析命令内容。
func fixedDetectOutput(request *ssh.Request) string {
	output := strings.TrimSpace(os.Getenv("SSHMGR_E2E_TEST_SSHD_NET_OUTPUT"))
	if output == "" {
		return ""
	}
	var payload struct {
		Command string
	}
	if err := ssh.Unmarshal(request.Payload, &payload); err != nil {
		return ""
	}
	if !strings.Contains(payload.Command, "SSHMGR-NET") {
		return ""
	}
	return output + "\n"
}

// writeProbeResponse lets browser tests exercise the real share-reach command
// path without binding privileged TCP port 445. When the environment maps that
// port to an unprivileged local listener, this minimal responder dials the
// listener and emits the fixed probe protocol.
func writeProbeResponse(channel ssh.Channel, command string) {
	targetPort := strings.TrimSpace(os.Getenv("SSHMGR_E2E_TEST_SSHD_SHARE_REACH_TARGET_PORT"))
	probeOK := strings.TrimSpace(os.Getenv("SSHMGR_E2E_TEST_SSHD_PROBE_OK")) == "1"
	if (!probeOK && targetPort == "") ||
		!strings.Contains(command, "sshmgr_probe_one ") {
		return
	}
	var output strings.Builder
	for _, line := range strings.Split(command, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 5 {
			continue
		}
		var index, requestedPort, timeoutMilliseconds string
		var host string
		switch {
		case fields[0] == "sshmgr_probe_one" && len(fields) >= 5:
			index, host, requestedPort = fields[1], fields[2], fields[3]
			timeoutMilliseconds = probeTimeoutMilliseconds(fields[4])
		default:
			continue
		}
		if probeOK {
			fmt.Fprintf(&output, "SSHMGR-PROBE %s ok 1 \n", index)
			continue
		}
		if requestedPort != "445" {
			continue
		}
		if strings.HasPrefix(host, "127.") {
			host = "127.0.0.1"
		}
		timeout, err := time.ParseDuration(timeoutMilliseconds + "ms")
		if err != nil || timeout <= 0 {
			timeout = time.Second
		}
		start := time.Now()
		connection, dialErr := net.DialTimeout(
			"tcp", net.JoinHostPort(host, targetPort), timeout,
		)
		if dialErr == nil {
			_ = connection.Close()
			fmt.Fprintf(&output, "SSHMGR-PROBE %s ok %d \n", index, time.Since(start).Milliseconds())
			continue
		}
		category := "other"
		if strings.Contains(dialErr.Error(), "connection refused") {
			category = "connection-refused"
		} else if strings.Contains(dialErr.Error(), "i/o timeout") {
			category = "timeout"
		}
		fmt.Fprintf(&output, "SSHMGR-PROBE %s fail %d %s\n",
			index, time.Since(start).Milliseconds(), category)
	}
	_, _ = channel.Write([]byte(output.String()))
}

func probeTimeoutMilliseconds(secondsText string) string {
	seconds, err := strconv.ParseFloat(secondsText, 64)
	if err != nil || seconds <= 0 {
		return "1000"
	}
	return strconv.FormatInt(int64(seconds*1000), 10)
}
