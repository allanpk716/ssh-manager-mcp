package cli

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ssh-manager-mcp/internal/buildinfo"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/updater"
)

type autoUpdateE2E struct {
	oldBinary    string
	oldBinaryRaw []byte
	newBinary    string
	newBinaryRaw []byte
}

func buildAutoUpdateBinaries(t *testing.T) *autoUpdateE2E {
	t.Helper()
	dir := t.TempDir()
	oldBinary := filepath.Join(dir, "sshmgr")
	newBinary := filepath.Join(dir, "sshmgr-new")
	if runtime.GOOS == "windows" {
		oldBinary += ".exe"
		newBinary += ".exe"
	}
	build := func(version, output string) {
		t.Helper()
		cmd := exec.Command("go", "build", "-trimpath",
			"-ldflags", "-X ssh-manager-mcp/internal/buildinfo.Version="+version,
			"-o", output, "ssh-manager-mcp/cmd/sshmgr")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", version, err, output)
		}
	}
	build("0.29.0", oldBinary)
	build("0.30.0", newBinary)
	newBytes, err := os.ReadFile(newBinary)
	if err != nil {
		t.Fatal(err)
	}
	oldBytes, err := os.ReadFile(oldBinary)
	if err != nil {
		t.Fatal(err)
	}
	return &autoUpdateE2E{oldBinary: oldBinary, oldBinaryRaw: oldBytes, newBinary: newBinary, newBinaryRaw: newBytes}
}

func autoUpdateArchive(t *testing.T, payload []byte) []byte {
	t.Helper()
	asset, err := updater.AssetName("v0.30.0", runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if strings.HasSuffix(asset, ".zip") {
		writer := zip.NewWriter(&buf)
		header := &zip.FileHeader{Name: "sshmgr.exe", Method: zip.Store}
		header.SetMode(0o755)
		file, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	gzipWriter := gzip.NewWriter(&buf)
	tarWriter := tar.NewWriter(gzipWriter)
	if err := tarWriter.WriteHeader(&tar.Header{Name: "sshmgr", Mode: 0o755, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tarWriter.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type autoUpdateReleaseSite struct {
	server         *httptest.Server
	requests       atomic.Int64
	assetDownloads atomic.Int64
}

func startAutoUpdateRelease(t *testing.T, archive []byte, corruptChecksum bool) *autoUpdateReleaseSite {
	t.Helper()
	asset, err := updater.AssetName("v0.30.0", runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive)
	checksum := fmt.Sprintf("%x  %s\n", sum, asset)
	if corruptChecksum {
		checksum = strings.Repeat("0", 64) + "  " + asset + "\n"
	}
	site := &autoUpdateReleaseSite{}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+buildinfo.Owner+"/"+buildinfo.Repo+"/releases/tags/v0.30.0", func(w http.ResponseWriter, _ *http.Request) {
		site.requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"tag_name":"v0.30.0","assets":[`+
			`{"name":%q,"browser_download_url":%q},`+
			`{"name":"checksums.txt","browser_download_url":%q}]}`,
			asset, site.server.URL+"/"+asset, site.server.URL+"/checksums.txt")
	})
	mux.HandleFunc("/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
		site.requests.Add(1)
		_, _ = io.WriteString(w, checksum)
	})
	mux.HandleFunc("/"+asset, func(w http.ResponseWriter, _ *http.Request) {
		site.requests.Add(1)
		site.assetDownloads.Add(1)
		_, _ = w.Write(archive)
	})
	site.server = httptest.NewServer(mux)
	t.Cleanup(site.server.Close)
	return site
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

type autoUpdateServeProcess struct {
	cmd      *exec.Cmd
	url      string
	pin      string
	lines    chan string
	logMu    sync.Mutex
	log      []string
	stopped  bool
	waitDone chan error
	stateMu  sync.Mutex
	waitErr  error
	exit     atomic.Bool
}

func startAutoUpdateServe(t *testing.T, binary string, port int, env map[string]string) *autoUpdateServeProcess {
	t.Helper()
	cmd := exec.Command(binary, "serve",
		"--addr", fmt.Sprintf("127.0.0.1:%d", port),
		"--pairing=false", "--discovery=false")
	cmd.Env = environmentWith(env)
	cmd.Stdout = io.Discard
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitDone := make(chan error, 1)
	process := &autoUpdateServeProcess{cmd: cmd, lines: make(chan string, 64), waitDone: waitDone}
	go func() {
		err := cmd.Wait()
		process.setWaitErr(err)
		process.exit.Store(true)
		waitDone <- err
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanner := bufio.NewScanner(stderr)
		scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for scanner.Scan() {
			process.logMu.Lock()
			process.log = append(process.log, scanner.Text())
			process.logMu.Unlock()
			select {
			case process.lines <- scanner.Text():
			default:
			}
		}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for process.url == "" || process.pin == "" {
		select {
		case line := <-process.lines:
			if strings.Contains(line, "sshmgr serve: listening on ") {
				fields := strings.Fields(line)
				for _, field := range fields {
					if strings.HasPrefix(field, "127.0.0.1:") {
						process.url = "https://" + field
					}
				}
			}
			if strings.Contains(line, "client pin: ") {
				process.pin = strings.TrimSpace(strings.SplitN(line, "client pin:", 2)[1])
			}
		case <-time.After(time.Until(deadline)):
			t.Fatalf("serve did not start in time; url=%q pin=%q", process.url, process.pin)
		}
	}
	go func() { <-done }()
	connection, dialErr := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if dialErr != nil {
		t.Fatalf("serve listener is not reachable: %v\n%s", dialErr, process.stderrText(t))
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	second, dialErr := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if dialErr != nil {
		t.Fatalf("serve listener closed after startup: %v\n%s", dialErr, process.stderrText(t))
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	return process
}

func (p *autoUpdateServeProcess) stop(t *testing.T) {
	t.Helper()
	if p == nil || p.stopped {
		return
	}
	p.stopped = true
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
	p.setWaitErr(<-p.waitDone)
}

func (p *autoUpdateServeProcess) setWaitErr(err error) {
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	p.waitErr = err
}

func (p *autoUpdateServeProcess) waitError() error {
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	return p.waitErr
}

func (p *autoUpdateServeProcess) stderrText(t *testing.T) string {
	t.Helper()
	p.logMu.Lock()
	defer p.logMu.Unlock()
	return strings.Join(p.log, "\n")
}

func environmentWith(overrides map[string]string) []string {
	out := make([]string, 0, len(os.Environ())+len(overrides))
	for _, entry := range os.Environ() {
		key := entry
		if index := strings.IndexByte(entry, '='); index >= 0 {
			key = entry[:index]
		}
		if _, overridden := overrides[key]; overridden {
			continue
		}
		if strings.HasPrefix(key, "SSHMGR_") {
			continue
		}
		out = append(out, entry)
	}
	for key, value := range overrides {
		out = append(out, key+"="+value)
	}
	return out
}

type autoUpdateMCPProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	lines  chan string
	stderr *os.File
}

func startAutoUpdateMCP(t *testing.T, binary string, env map[string]string) *autoUpdateMCPProcess {
	t.Helper()
	cmd := exec.Command(binary, "mcp", "--cache", "--instance", "laptop")
	cmd.Env = environmentWith(env)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderrPath := filepath.Join(t.TempDir(), "mcp.stderr")
	stderrFile, err := os.Create(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = stderrFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	process := &autoUpdateMCPProcess{
		cmd: cmd, stdin: stdin, lines: make(chan string, 128), stderr: stderrFile,
	}
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
		for scanner.Scan() {
			select {
			case process.lines <- scanner.Text():
			default:
			}
		}
	}()
	t.Cleanup(func() {
		stopAutoUpdateMCP(t, process)
	})
	return process
}

func stopAutoUpdateMCP(t *testing.T, process *autoUpdateMCPProcess) {
	t.Helper()
	if process == nil {
		return
	}
	_ = process.stdin.Close()
	waitDone := make(chan error, 1)
	go func() { waitDone <- process.cmd.Wait() }()
	select {
	case <-waitDone:
	case <-time.After(5 * time.Second):
		if process.cmd.Process != nil {
			_ = process.cmd.Process.Kill()
		}
		<-waitDone
	}
	_ = process.stderr.Close()
}

func waitAutoUpdateCacheAuditReleased(t *testing.T, env map[string]string) {
	t.Helper()
	root := env["SSHMGR_CONFIG_ROOT"]
	if root == "" {
		return
	}
	path := filepath.Join(root, "ssh-manager", "instances", "laptop", "cache-audit.log")
	if _, err := os.Stat(path); err != nil {
		return
	}
	deadline := time.Now().Add(10 * time.Second)
	var lastErr error
	for {
		renamed := path + ".rename-check"
		lastErr = os.Rename(path, renamed)
		if lastErr == nil {
			if restoreErr := os.Rename(renamed, path); restoreErr != nil {
				t.Errorf("恢复实例审计日志 %s 失败：%v", path, restoreErr)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("10 秒内实例审计日志仍被接手的进程占用：%v", lastErr)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (p *autoUpdateMCPProcess) sendJSON(value any) error {
	blob, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = p.stdin.Write(append(blob, '\n'))
	return err
}

func (p *autoUpdateMCPProcess) request(id int64, method string, params any) (json.RawMessage, error) {
	if err := p.sendJSON(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	deadline := time.After(15 * time.Second)
	for {
		select {
		case line := <-p.lines:
			var response struct {
				ID     *int64          `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(line), &response); err != nil {
				continue
			}
			if response.ID == nil || *response.ID != id {
				continue
			}
			if response.Error != nil {
				return nil, errors.New(response.Error.Message)
			}
			return response.Result, nil
		case <-deadline:
			return nil, fmt.Errorf("timed out waiting for MCP response %d", id)
		}
	}
}

func (p *autoUpdateMCPProcess) callTool(id int64, name string) (json.RawMessage, error) {
	return p.request(id, "tools/call", map[string]any{"name": name, "arguments": map[string]any{}})
}

func (p *autoUpdateMCPProcess) handshake(t *testing.T) {
	t.Helper()
	if _, err := p.request(1, "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "auto-update-e2e", "version": "0"},
	}); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if err := p.sendJSON(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.request(2, "tools/list", map[string]any{}); err != nil {
		t.Fatalf("tools/list: %v", err)
	}
}

func (p *autoUpdateMCPProcess) waitReloadSelfVersion(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	var last json.RawMessage
	for id := int64(3); time.Now().Before(deadline); id++ {
		result, err := p.callTool(id, "reload_self")
		if err != nil {
			t.Fatalf("reload_self: %v", err)
		}
		last = result
		var envelope struct {
			StructuredContent struct {
				Version string `json:"version"`
			} `json:"structuredContent"`
		}
		if err := json.Unmarshal(result, &envelope); err != nil {
			t.Fatalf("decode reload_self: %v (%s)", err, result)
		}
		if updater.NormalizeVersionOutput(envelope.StructuredContent.Version) == updater.NormalizeVersionOutput(want) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("same MCP session did not answer from version %s; last reload_self: %s\nstderr:\n%s", want, last, p.stderrText(t))
}

func (p *autoUpdateMCPProcess) stderrText(t *testing.T) string {
	t.Helper()
	_, _ = p.stderr.Seek(0, io.SeekStart)
	blob, err := io.ReadAll(p.stderr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = p.stderr.Seek(0, io.SeekEnd)
	return string(blob)
}

type autoUpdateAuthority struct {
	env          map[string]string
	clientEnv    map[string]string
	projectToken string
	cacheToken   string
	dbPath       string
	masterKey    []byte
}

func setupAutoUpdateAuthority(t *testing.T, disable bool) *autoUpdateAuthority {
	t.Helper()
	root := t.TempDir()
	authorityRoot := filepath.Join(root, "authority")
	clientRoot := filepath.Join(root, "client")
	for _, dir := range []string{authorityRoot, clientRoot} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	storePath := filepath.Join(authorityRoot, "authority.db")
	masterKey, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	var projectToken, cacheToken string
	t.Setenv("SSHMGR_STORE", storePath)
	t.Setenv("SSHMGR_MASTERKEY_HEX", hex.EncodeToString(masterKey))
	authorityStore, err := store.Open(storePath, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	serverID, err := authorityStore.AddServer(&models.Server{Name: "target", Host: "192.0.2.10", Port: 22, User: "u"})
	if err != nil {
		t.Fatal(err)
	}
	profileID, err := authorityStore.AddProfile("team-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := authorityStore.GrantServers(profileID, []string{serverID}); err != nil {
		t.Fatal(err)
	}
	_, projectToken, err = authorityStore.AddProject("agent", profileID)
	if err != nil {
		t.Fatal(err)
	}
	_, cacheToken, err = authorityStore.AddCacheToken("laptop", profileID)
	if err != nil {
		t.Fatal(err)
	}
	if err := authorityStore.SetSetting("serve.ui_listen", "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if err := authorityStore.SetSetting("serve.ui_port", fmt.Sprint(freeLocalPort(t))); err != nil {
		t.Fatal(err)
	}
	if disable {
		if err := authorityStore.SetSetting(store.ClientAutoUpdateSettingKey, "false"); err != nil {
			t.Fatal(err)
		}
	}
	if err := authorityStore.Close(); err != nil {
		t.Fatal(err)
	}
	if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}

	authorityEnv := map[string]string{
		"SSHMGR_STORE":         storePath,
		"SSHMGR_MASTERKEY_HEX": hex.EncodeToString(masterKey),
		"SSHMGR_CONFIG_ROOT":   authorityRoot,
		"SSHMGR_SERVE_CERT":    filepath.Join(authorityRoot, "serve-cert.pem"),
		"SSHMGR_SERVE_KEY":     filepath.Join(authorityRoot, "serve-key.pem"),
		"SSHMGR_SERVE_MARKER":  filepath.Join(authorityRoot, "serve-marker"),
	}

	clientConfig := filepath.Join(clientRoot, "ssh-manager")
	if err := os.MkdirAll(clientConfig, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSHMGR_CONFIG_ROOT", clientRoot)
	t.Setenv("SSHMGR_STORE", filepath.Join(clientRoot, "absent-local-vault.db"))
	if err := roles.Save(roles.State{Role: roles.RoleClient, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	clientEnv := map[string]string{
		"SSHMGR_CONFIG_ROOT":   clientRoot,
		"SSHMGR_STORE":         filepath.Join(clientRoot, "absent-local-vault.db"),
		"SSHMGR_CACHE_DEK_DIR": filepath.Join(clientRoot, "cache-dek"),
	}
	return &autoUpdateAuthority{
		env:          authorityEnv,
		clientEnv:    clientEnv,
		projectToken: projectToken,
		cacheToken:   cacheToken,
		dbPath:       storePath,
		masterKey:    masterKey,
	}
}

// deviceRecord opens the authority database and returns the laptop device
// code's reported client version and automatic-update status.
func (a *autoUpdateAuthority) deviceRecord(t *testing.T) (version, status string) {
	t.Helper()
	st, err := store.Open(a.dbPath, a.masterKey)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tokens, err := st.ListCacheTokens()
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range tokens {
		if token.Name == "laptop" {
			return token.ClientVersion, token.UpdateStatus
		}
	}
	t.Fatal("laptop device code not found")
	return "", ""
}

// authorityRequest is one client request recorded by the recording reverse
// proxy in front of the authority process.
type authorityRequest struct {
	at      time.Time
	path    string
	version string
	status  string
}

type authorityProbe struct {
	mu       sync.Mutex
	requests []authorityRequest
}

func (p *authorityProbe) record(req *http.Request) {
	p.mu.Lock()
	p.requests = append(p.requests, authorityRequest{
		at:      time.Now(),
		path:    req.URL.Path,
		version: req.Header.Get(buildinfo.ClientVersionHeader),
		status:  req.Header.Get(buildinfo.UpdateStatusHeader),
	})
	p.mu.Unlock()
}

func (p *authorityProbe) countWhere(match func(authorityRequest) bool) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for _, request := range p.requests {
		if match(request) {
			count++
		}
	}
	return count
}

func (p *authorityProbe) waitForCount(t *testing.T, what string, want int, match func(authorityRequest) bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if got := p.countWhere(match); got >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待 %s 达到 %d 超时，当前 %d；请求总数 %d（/snapshot %d、/snapshot/version %d）",
				what, want, p.countWhere(match), p.countWhere(func(authorityRequest) bool { return true }),
				p.countWhere(func(request authorityRequest) bool { return request.path == "/snapshot" }),
				p.countWhere(func(request authorityRequest) bool { return request.path == "/snapshot/version" }))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (p *authorityProbe) waitForTrue(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等待 %s 超时", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// timeOfNth returns the time of the nth recorded request matching match. The
// caller must first waitForCount for at least n matches.
func (p *authorityProbe) timeOfNth(t *testing.T, n int, match func(authorityRequest) bool) time.Time {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := 0
	for _, request := range p.requests {
		if !match(request) {
			continue
		}
		seen++
		if seen == n {
			return request.at
		}
	}
	t.Fatalf("没有第 %d 个匹配的权威端请求", n)
	return time.Time{}
}

// startAutoUpdateProxy runs a TLS reverse proxy on its own port using the
// authority process's certificate and key, so the client pin still matches.
// Every request is recorded for the tests.
func startAutoUpdateProxy(t *testing.T, targetURL, certFile, keyFile string) (*authorityProbe, string) {
	t.Helper()
	for _, path := range []string{certFile, keyFile} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("权威端证书还没有就绪：%v", err)
		}
	}
	target, err := url.Parse(targetURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} // 本机转发
	probe := &authorityProbe{}
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			probe.record(r)
			proxy.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- server.ServeTLS(listener, certFile, keyFile) }()
	t.Cleanup(func() {
		_ = server.Close()
		select {
		case <-errCh:
		case <-time.After(time.Second):
			t.Errorf("反向代理没有退出")
		}
	})
	return probe, "https://" + listener.Addr().String()
}

// autoUpdateE2ERun carries one end-to-end scenario: an old client binary
// pulled its cache through a recording proxy, the authority is about to be
// restarted with the new binary, and the bridge(s) must discover, download,
// install, and hand over without any manual cache pull.
type autoUpdateE2ERun struct {
	e2e          *autoUpdateE2E
	authority    *autoUpdateAuthority
	release      *autoUpdateReleaseSite
	probe        *authorityProbe
	proxyURL     string
	clientEnv    map[string]string
	clientBinary string
	servePort    int
	oldServe     *autoUpdateServeProcess
	newServe     *autoUpdateServeProcess
}

func startAutoUpdateE2ERun(t *testing.T, e2e *autoUpdateE2E, corruptChecksum, disable, removeRoleFile bool) *autoUpdateE2ERun {
	t.Helper()
	archive := autoUpdateArchive(t, e2e.newBinaryRaw)
	release := startAutoUpdateRelease(t, archive, corruptChecksum)
	authority := setupAutoUpdateAuthority(t, disable)
	port := freeLocalPort(t)
	oldServe := startAutoUpdateServe(t, e2e.oldBinary, port, authority.env)
	probe, proxyURL := startAutoUpdateProxy(t, oldServe.url, authority.env["SSHMGR_SERVE_CERT"], authority.env["SSHMGR_SERVE_KEY"])

	clientBinary := filepath.Join(t.TempDir(), "sshmgr")
	if runtime.GOOS == "windows" {
		clientBinary += ".exe"
	}
	if err := os.WriteFile(clientBinary, e2e.oldBinaryRaw, 0o755); err != nil {
		t.Fatal(err)
	}

	pullEnv := cloneStringMap(authority.clientEnv)
	pullEnv["SSHMGR_UPDATE_BASE"] = release.server.URL
	pull := exec.Command(clientBinary, "cache", "pull",
		"--url", proxyURL, "--token", authority.cacheToken+":"+oldServe.pin, "--instance", "laptop")
	pull.Env = environmentWith(pullEnv)
	if output, err := pull.CombinedOutput(); err != nil {
		t.Fatalf("initial cache pull: %v\n%s", err, output)
	}
	if removeRoleFile {
		if err := os.Remove(filepath.Join(authority.clientEnv["SSHMGR_CONFIG_ROOT"], "ssh-manager", "role.json")); err != nil {
			t.Fatal(err)
		}
	}

	// 清理按登记的相反顺序执行:这一步登记在启动会话之前,所以在全部会话都
	// 关闭之后才运行。几个会话共用同一个审计日志,不能逐个会话检查。
	if runtime.GOOS == "windows" {
		t.Cleanup(func() { waitAutoUpdateCacheAuditReleased(t, authority.clientEnv) })
	}
	// 失败时留下现场:状态文件、审计记录、程序目录内容。
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		instanceDir := filepath.Join(authority.clientEnv["SSHMGR_CONFIG_ROOT"], "ssh-manager", "instances", "laptop")
		for _, path := range []string{
			filepath.Join(instanceDir, "auto-update-state.json"),
			filepath.Join(instanceDir, "cache-audit.log"),
			updater.SignalPath(clientBinary),
		} {
			blob, err := os.ReadFile(path)
			t.Logf("%s: err=%v\n%s", filepath.Base(path), err, blob)
		}
		entries, _ := os.ReadDir(filepath.Dir(clientBinary))
		for _, entry := range entries {
			t.Logf("程序目录：%s", entry.Name())
		}
	})

	return &autoUpdateE2ERun{
		e2e:          e2e,
		authority:    authority,
		release:      release,
		probe:        probe,
		proxyURL:     proxyURL,
		clientEnv:    pullEnv,
		clientBinary: clientBinary,
		servePort:    port,
		oldServe:     oldServe,
	}
}

func (r *autoUpdateE2ERun) mcpEnv() map[string]string {
	env := cloneStringMap(r.clientEnv)
	env["SSHMGR_TOKEN"] = r.authority.projectToken
	env["SSHMGR_TEST_AUTO_UPDATE_INTERVAL_MS"] = "100"
	env["SSHMGR_TEST_AUTOSWAP_INTERVAL_MS"] = "100"
	return env
}

// restartAuthorityWithNewBinary upgrades the authority in place. It must NOT
// run a manual second cache pull: the online bridge has to discover the new
// recommended version by itself.
func (r *autoUpdateE2ERun) restartAuthorityWithNewBinary(t *testing.T) time.Time {
	t.Helper()
	// 从“开始重启”计时：桥可能在新中心机完全就绪前几百毫秒就完成核对，
	// 这也算“已经与新中心机核对”。
	restartBegin := time.Now()
	r.oldServe.stop(t)
	if !r.oldServe.exit.Load() {
		t.Fatal("old authority process did not exit before restart")
	}
	r.newServe = startAutoUpdateServe(t, r.e2e.newBinary, r.servePort, r.authority.env)
	t.Cleanup(func() { r.newServe.stop(t) })
	if r.newServe.pin != r.oldServe.pin {
		t.Fatalf("authority restart changed certificate pin: old %s new %s", r.oldServe.pin, r.newServe.pin)
	}
	return restartBegin
}

func (r *autoUpdateE2ERun) waitForDiskReplacement(t *testing.T, session *autoUpdateMCPProcess) {
	t.Helper()
	// 留足试运行(最多 30 秒)与试启动的时间。
	deadline := time.Now().Add(90 * time.Second)
	for {
		// 先等替换完成后才写的代际信号,再读一次程序文件。Windows 替换时要先
		// 改名旧文件再放入新文件,中间有一瞬文件不存在;反复读取程序文件还会
		// 占用它,反过来挡住替换。
		if _, ok := updater.ReadGenerationSignal(r.clientBinary); ok {
			onDisk, err := os.ReadFile(r.clientBinary)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(onDisk, r.e2e.newBinaryRaw) {
				t.Fatal("已写代际信号，但程序文件不是 0.30.0")
			}
			return
		}
		if time.Now().After(deadline) {
			exitNote := "still running"
			if r.newServe.exit.Load() {
				exitNote = "exited: " + fmt.Sprint(r.newServe.waitError())
			}
			statePath := filepath.Join(r.clientEnv["SSHMGR_CONFIG_ROOT"], "ssh-manager", "instances", "laptop", "auto-update-state.json")
			stateBlob, _ := os.ReadFile(statePath)
			t.Fatalf("程序文件没有换成 0.30.0；权威端 %s\nstate:%s\nserve:\n%s\nproxy 请求：%d\nrelease 请求：%d\n客户端错误输出：\n%s", exitNote, stateBlob, r.newServe.stderrText(t), r.probe.countWhere(func(authorityRequest) bool { return true }), r.release.requests.Load(), session.stderrText(t))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r *autoUpdateE2ERun) assertDiskUnchanged(t *testing.T, session *autoUpdateMCPProcess) {
	t.Helper()
	onDisk, err := os.ReadFile(r.clientBinary)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(onDisk, r.e2e.oldBinaryRaw) {
		t.Fatalf("程序文件被替换了；客户端错误输出：\n%s", session.stderrText(t))
	}
}

func (r *autoUpdateE2ERun) statePath() string {
	return filepath.Join(r.clientEnv["SSHMGR_CONFIG_ROOT"], "ssh-manager", "instances", "laptop", "auto-update-state.json")
}

func TestClientAutoUpdateE2E(t *testing.T) {
	e2e := buildAutoUpdateBinaries(t)

	t.Run("success", func(t *testing.T) {
		run := startAutoUpdateE2ERun(t, e2e, false, false, false)
		session := startAutoUpdateMCP(t, run.clientBinary, run.mcpEnv())
		session.handshake(t)
		run.restartAuthorityWithNewBinary(t)

		run.waitForDiskReplacement(t, session)
		session.waitReloadSelfVersion(t, "0.30.0")

		// 审查项 3：首代退位为纯字节泵后必须停掉后台任务。继任桥会继续
		// 轮询。以第 10 次继任轮询为界，再等 10 次（约 1 秒），给没停干净
		// 的旧进程足够机会暴露，然后确认界后没有任何来自 0.29.0 旧版本的
		// 权威端请求。
		successorPoll := func(request authorityRequest) bool {
			return request.version == "0.30.0" && request.path == "/snapshot/version"
		}
		run.probe.waitForCount(t, "继任桥的轮询请求", 20, successorPoll)
		cutoff := run.probe.timeOfNth(t, 10, successorPoll)
		oldVersionRequests := run.probe.countWhere(func(request authorityRequest) bool {
			return request.version == "0.29.0" && !request.at.Before(cutoff)
		})
		if oldVersionRequests != 0 {
			t.Fatalf("退位后的旧进程仍在以旧版本号请求权威端，之后共有 %d 次", oldVersionRequests)
		}

		if _, err := session.callTool(20, "list_servers"); err != nil {
			t.Fatalf("same session tool call after update attempt: %v\nstderr:\n%s", err, session.stderrText(t))
		}
	})

	t.Run("switch disabled", func(t *testing.T) {
		run := startAutoUpdateE2ERun(t, e2e, false, true, false)
		session := startAutoUpdateMCP(t, run.clientBinary, run.mcpEnv())
		session.handshake(t)
		restartedAt := run.restartAuthorityWithNewBinary(t)

		// 正面证据：旧版本桥已经与新中心机核对并拉到新快照（推荐版本
		// 变成 0.30.0）。
		run.probe.waitForCount(t, "换新中心机后的全量快照拉取", 1, func(request authorityRequest) bool {
			return request.path == "/snapshot" && request.version == "0.29.0" && !request.at.Before(restartedAt)
		})
		syncedAt := run.probe.timeOfNth(t, 1, func(request authorityRequest) bool {
			return request.path == "/snapshot" && request.version == "0.29.0" && !request.at.Before(restartedAt)
		})
		// 再经过至少 10 个轮询周期。
		run.probe.waitForCount(t, "核对后的轮询周期", 10, func(request authorityRequest) bool {
			return request.path == "/snapshot/version" && request.version == "0.29.0" && !request.at.Before(syncedAt)
		})

		if run.release.requests.Load() != 0 {
			t.Fatalf("开关关闭时假发布站点不应收到请求，收到 %d 次", run.release.requests.Load())
		}
		run.assertDiskUnchanged(t, session)
		if _, err := session.callTool(20, "list_servers"); err != nil {
			t.Fatalf("same session tool call after update attempt: %v\nstderr:\n%s", err, session.stderrText(t))
		}
	})

	t.Run("bad checksum", func(t *testing.T) {
		run := startAutoUpdateE2ERun(t, e2e, true, false, false)
		session := startAutoUpdateMCP(t, run.clientBinary, run.mcpEnv())
		session.handshake(t)
		run.restartAuthorityWithNewBinary(t)

		// 等状态文件出现 verify_failed。
		deadline := time.Now().Add(20 * time.Second)
		for {
			blob, err := os.ReadFile(run.statePath())
			if err == nil && strings.Contains(string(blob), `"verify_failed"`) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("自动升级状态文件没有出现 verify_failed：%v\nserve:\n%s\n客户端错误输出：\n%s", err, run.newServe.stderrText(t), session.stderrText(t))
			}
			time.Sleep(20 * time.Millisecond)
		}
		// 等中心机库里的设备码状态也变成 verify_failed。
		run.probe.waitForTrue(t, "中心机记录 verify_failed", func() bool {
			version, status := run.authority.deviceRecord(t)
			return status == "verify_failed" && version == "0.29.0"
		})

		baseline := run.release.requests.Load()
		// 退避期内（第一次失败后是 10 分钟）：桥继续轮询，但不再访问发布站点。
		run.probe.waitForCount(t, "失败后的轮询周期", 10, func(request authorityRequest) bool {
			return request.status == "verify_failed" && request.version == "0.29.0"
		})
		if after := run.release.requests.Load(); after != baseline {
			t.Fatalf("退避期内假发布站点请求数从 %d 增加到 %d", baseline, after)
		}
		run.assertDiskUnchanged(t, session)
		if _, err := session.callTool(20, "list_servers"); err != nil {
			t.Fatalf("same session tool call after update attempt: %v\nstderr:\n%s", err, session.stderrText(t))
		}
	})

	t.Run("three bridges share one download", func(t *testing.T) {
		run := startAutoUpdateE2ERun(t, e2e, false, false, false)
		sessions := make([]*autoUpdateMCPProcess, 3)
		for i := range sessions {
			sessions[i] = startAutoUpdateMCP(t, run.clientBinary, run.mcpEnv())
			sessions[i].handshake(t)
		}
		run.restartAuthorityWithNewBinary(t)

		for i, session := range sessions {
			session.waitReloadSelfVersion(t, "0.30.0")
			if _, err := session.callTool(int64(20+i), "list_servers"); err != nil {
				t.Fatalf("会话 %d 换手后工具调用失败：%v\nstderr:\n%s", i, err, session.stderrText(t))
			}
		}
		if downloads := run.release.assetDownloads.Load(); downloads != 1 {
			t.Fatalf("三个桥同时在线时安装包应只下载一次，实际 %d 次", downloads)
		}
		auditPath := filepath.Join(run.clientEnv["SSHMGR_CONFIG_ROOT"], "ssh-manager", "instances", "laptop", "cache-audit.log")
		if successes := countSuccessfulUpdateAudits(t, auditPath); successes != 1 {
			t.Fatalf("三个桥同时在线时应只完成一次安装（也只写一次代际信号），审计里成功安装 %d 次", successes)
		}
	})

	t.Run("no role file", func(t *testing.T) {
		run := startAutoUpdateE2ERun(t, e2e, false, false, true)
		session := startAutoUpdateMCP(t, run.clientBinary, run.mcpEnv())
		session.handshake(t)
		run.restartAuthorityWithNewBinary(t)

		run.waitForDiskReplacement(t, session)
		session.waitReloadSelfVersion(t, "0.30.0")
		if _, err := session.callTool(20, "list_servers"); err != nil {
			t.Fatalf("same session tool call after update attempt: %v\nstderr:\n%s", err, session.stderrText(t))
		}
	})
}

func countSuccessfulUpdateAudits(t *testing.T, path string) int {
	t.Helper()
	blob, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取实例审计日志 %s: %v", path, err)
	}
	count := 0
	for _, line := range strings.Split(string(blob), "\n") {
		if line == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			continue
		}
		if action, _ := row["action"].(string); action != "update.apply" {
			continue
		}
		if command, _ := row["command"].(string); strings.Contains(command, `"result":"ok"`) {
			count++
		}
	}
	return count
}

func cloneStringMap(source map[string]string) map[string]string {
	out := make(map[string]string, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}
