package mcpserver

import (
	"context"
	"crypto"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/crypto/ssh"

	"ssh-manager-mcp/internal/buildinfo"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/ops"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/store"
)

// cacheTokenNominalTTL is a synthetic far-future expiration attached to every
// TokenInfo solely to satisfy the SDK auth verifier's non-zero-Expiration
// requirement (auth.go:120-126). Device codes have no real expiry — their
// lifecycle is governed by VerifyCacheToken (status='active': revoke).
const cacheTokenNominalTTL = 100 * 365 * 24 * time.Hour

// clientVersionMaxLength 是设备码表保存客户端版本的最大字符数。
const clientVersionMaxLength = 64

// scopedServer is a project-scoped MCP server + its tunnel manager + its
// background-task manager, cached per project so concurrent sessions of the
// same project share one instance (per-Server TaskManager = cross-project
// background-task isolation, structural like tunnels — Plan 32 spec §1).
type scopedServer struct {
	srv     *mcp.Server
	tunnels *TunnelManager
	tasks   *TaskManager
}

// ServeRunner is the stateful core of `sshmgr serve`: it holds the shared
// store. The per-project scoped-server cache (ServerForProject) is a leftover
// of the removed ②a MCP-over-HTTP surface — since Plan 42 批1 it has no HTTP
// caller (the only authenticated route, /snapshot, never touches it) and
// awaits the serve-side agent-execution-surface retirement (spec §3.1-2).
type ServeRunner struct {
	st    *store.Store
	mu    sync.Mutex
	cache map[string]*scopedServer // keyed by project ID
	// Three-state switch machinery (Plan 42 批1 T2, switches.go): the
	// injected explicit env/flag inputs and the ≤5s memoized resolve of
	// pairing/discovery. Both lock-free via atomic.Pointer.
	switchIn atomic.Pointer[switchInputs]
	switches atomic.Pointer[switchCache]

	// Pairing key state (Plan 42 批1 T5, pairserve.go): the /pair surface's
	// ephemeral X25519 private keys live ONLY here — never on disk, never in
	// the store. Keyed by the raw 32-byte pairing id. Entries are dropped when
	// their row reaches a terminal state or pairKeyMaxAgeSec passes; a serve
	// restart empties the map by construction (the pending rows become
	// unfinishable and expire through the store's time predicates).
	pairMu   sync.Mutex
	pairKeys map[[32]byte]pairKeyEntry
	// pairSigner is the serve cert's private key (ed25519, ECDSA P-256 or RSA;
	// the long-term identity that signs each pairing transcript — F5); pairSPKI is the
	// cert's SPKI fingerprint handed to the client inside the sealed
	// envelope so it pins the same key it is paired with. Both are set once
	// at RunServe startup (nil/"" = pairing signing unavailable).
	pairSigner crypto.Signer
	pairSPKI   string
	// per-IP rate limiters + pending-queue quotas (frozen env seams, read at
	// construction — restart-effective).
	pairLimits        pairLimits
	pairPendingPerIP  int
	pairPendingGlobal int
	// uploadContentCap is the effective upload_content cap resolved once when
	// the authoritative process starts. Secret delivery registration reuses it
	// so template validation and the request-body ceiling cannot drift apart.
	uploadContentCap           int64
	secretDeliveryMaxBodyBytes int64
}

// NewServeRunner constructs a runner over an already-open store. The caller owns st.Close().
func NewServeRunner(st *store.Store) (*ServeRunner, error) {
	uploadContentCap, err := resolveUploadContentCap()
	if err != nil {
		return nil, err
	}
	// Plan 47 T2 (spec §4): serve-side startup VALIDATION of the relay env
	// seams — fail-fast before RunServe binds. Per-project scoped servers
	// re-resolve at their own construction time (NewServerFromSource, the
	// 接线口径); this only refuses a bad value at process start.
	if _, err := resolveRelayChunk(); err != nil {
		return nil, err
	}
	if _, err := resolveRelayParallel(); err != nil {
		return nil, err
	}
	// Plan 40 §2.1 legacy detection: active device-code names are about to be
	// emitted as X-Sshmgr-Device-Name and used as client directory names — a
	// casefold collision or an illegal legacy name must stop the serve BEFORE it
	// serves, not mid-flight. Repair = revoke + re-add (never auto-rename).
	if anomalies, aerr := st.ScanCacheTokenNameAnomalies(); aerr != nil {
		return nil, fmt.Errorf("serve startup: device-code name scan failed: %w", aerr)
	} else if len(anomalies) > 0 {
		return nil, formatNameAnomalies(anomalies)
	}
	if _, err := st.EnsureServedProgramVersion(buildinfo.Version); err != nil {
		return nil, fmt.Errorf("serve startup: record program version: %w", err)
	}
	r := &ServeRunner{
		st: st, cache: make(map[string]*scopedServer), pairKeys: make(map[[32]byte]pairKeyEntry),
		uploadContentCap:           uploadContentCap,
		secretDeliveryMaxBodyBytes: uploadContentCap + uploadContentCap/3 + 64<<10,
	}
	r.pairLimits, r.pairPendingPerIP, r.pairPendingGlobal = pairLimitsFromEnv()
	return r, nil
}

// formatNameAnomalies builds the fail-closed startup refusal for Plan 40 §2.1
// legacy detection. Pure so the wording is unit-testable without a dirty DB
// (which cannot be built through the public API — the add gate refuses every
// illegal/colliding name).
func formatNameAnomalies(anomalies []string) error {
	plural := "ies"
	if len(anomalies) == 1 {
		plural = "y"
	}
	return fmt.Errorf("serve refusing to start: %d device-code name anomal%s:\n  - %s\nrepair on this machine: `sshmgr cache-tokens revoke <name>` then `cache-tokens add --name <new-name> --profile <profile>`",
		len(anomalies), plural, strings.Join(anomalies, "\n  - "))
}

// ServerForProject returns the cached scoped server for project, building it on first use.
// NewServer is the existing project-scoped constructor — same one RunStdio uses
// (Plan 32: it now also returns the project's TaskManager, held here + closed in Close).
func (r *ServeRunner) ServerForProject(project *models.Project) (*mcp.Server, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.cache[project.ID]; ok {
		return s.srv, nil
	}
	srv, tunnels, tasks, err := NewServer(r.st, "", project.ID)
	if err != nil {
		return nil, err
	}
	r.cache[project.ID] = &scopedServer{srv: srv, tunnels: tunnels, tasks: tasks}
	return srv, nil
}

// Close tears down every cached server's tunnel manager and background-task
// manager (SIGINT/server-shutdown).
func (r *ServeRunner) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.cache {
		s.tunnels.CloseAll()
		s.tasks.CloseAll()
	}
}

// verifyCacheToken is the auth.TokenVerifier for the /snapshot route: it validates a
// device-auth code via VerifyCacheToken and returns a TokenInfo whose UserID is the
// cache-token id (used by handleSnapshot to TouchCacheToken). Post-Plan-42-批1 it
// gates the ONLY authenticated HTTP route serve exposes (/snapshot) — the device-code
// gate is the only remote credential, and it is never bridged to anything else.
func (r *ServeRunner) verifyCacheToken(ctx context.Context, token string, req *http.Request) (*auth.TokenInfo, error) {
	ct, err := r.st.VerifyCacheToken(token)
	if err != nil || ct == nil {
		// Plan 34 rev4 §1: the 401 reason is observability-only (revoked vs
		// unknown via an 8-char-prefix lookup; collisions can mislabel —
		// accepted). The client NEVER branches on this text.
		reason := "unknown"
		prefix := token
		if len(prefix) > 8 {
			prefix = prefix[:8]
		}
		if name, ok, nerr := r.st.RevokedCacheTokenNameByPrefix(prefix); nerr == nil && ok {
			reason = "revoked"
			fmt.Fprintf(os.Stderr, "sshmgr serve: cache token rejected: revoked (device %s, prefix %.8s)\n", name, token)
		} else {
			if nerr != nil {
				// Plan 34 T6: a failed lookup archives as unknown (the reason is
				// observability-only) but is never silent — the owner's log keeps it.
				fmt.Fprintf(os.Stderr, "sshmgr serve: cache token revoked-prefix lookup failed: %v (archived as unknown)\n", nerr)
			}
			fmt.Fprintf(os.Stderr, "sshmgr serve: cache token rejected: unknown (prefix %.8s)\n", token)
		}
		return nil, fmt.Errorf("%w: invalid cache token: %s", auth.ErrInvalidToken, reason)
	}
	// SDK's verify() requires a non-zero, non-expired Expiration (auth.go:120-126).
	// Our device codes are long-lived; the real lifecycle is VerifyCacheToken's
	// status='active' filter (revoke), NOT this nominal expiry. The far-future
	// expiration solely satisfies the SDK check.
	return &auth.TokenInfo{
		UserID:     ct.ID,
		Expiration: time.Now().Add(cacheTokenNominalTTL),
	}, nil
}

// The two-gates keystone narrows in v0.11.0: a project token is no longer a REMOTE MCP
// credential at all (the MCP-over-HTTP route is gone) — it survives only as the
// client-side spawn gate, validated by `mcp --cache` against the snapshot's projects.
// The device-code gate on /snapshot is unchanged and remains the only remote credential.
func (r *ServeRunner) HTTPHandler() http.Handler {
	cacheAuth := auth.RequireBearerToken(r.verifyCacheToken, &auth.RequireBearerTokenOptions{})
	versionHandler := cacheAuth(http.HandlerFunc(r.handleSnapshotVersion))
	snapshotHandler := cacheAuth(http.HandlerFunc(r.handleSnapshot))
	// Plan 48 §1: /pin-hostkey rides the SAME cacheAuth instance — one
	// listener, one device-code gate, zero new authentication forms.
	pinHandler := cacheAuth(http.HandlerFunc(r.handlePinHostkey))
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/snapshot/version" {
			versionHandler.ServeHTTP(w, req)
			return
		}
		if req.URL.Path == "/snapshot" {
			snapshotHandler.ServeHTTP(w, req)
			return
		}
		if req.URL.Path == "/pin-hostkey" {
			pinHandler.ServeHTTP(w, req)
			return
		}
		// Plan 51 §1: /server-metadata rides the SAME cacheAuth instance —
		// one listener, one device-code gate, zero new authentication forms.
		metaHandler := cacheAuth(http.HandlerFunc(r.handleServerMetadata))
		if req.URL.Path == "/server-metadata" {
			metaHandler.ServeHTTP(w, req)
			return
		}
		// 票 #185：/software-inventory 同样挂在同一个设备码认证上，只读查询
		// 权威端的软件清单。
		softwareInventoryHandler := cacheAuth(http.HandlerFunc(r.handleSoftwareInventory))
		if req.URL.Path == "/software-inventory" {
			softwareInventoryHandler.ServeHTTP(w, req)
			return
		}
		// 票 #187：采集分派与结果上交同样使用设备码认证。
		softwareInventoryAssignmentHandler := cacheAuth(http.HandlerFunc(r.handleSoftwareInventoryAssignments))
		if req.URL.Path == "/software-inventory/assignments" {
			softwareInventoryAssignmentHandler.ServeHTTP(w, req)
			return
		}
		softwareInventoryResultHandler := cacheAuth(http.HandlerFunc(r.handleSoftwareInventoryResults))
		if req.URL.Path == "/software-inventory/results" {
			softwareInventoryResultHandler.ServeHTTP(w, req)
			return
		}
		softwareInventoryImmediateHandler := cacheAuth(
			http.HandlerFunc(r.handleSoftwareInventoryImmediateCollection),
		)
		if req.URL.Path == "/software-inventory/collect" {
			softwareInventoryImmediateHandler.ServeHTTP(w, req)
			return
		}
		// 票 #188：「提交声明草稿」是受审计转发写的新成员，同样挂在设
		// 备码认证上；只写草稿，owner 确认后才生效。
		softwareDeclarationDraftsHandler := cacheAuth(http.HandlerFunc(r.handleSoftwareDeclarationDrafts))
		if req.URL.Path == "/software-declaration-drafts" {
			softwareDeclarationDraftsHandler.ServeHTTP(w, req)
			return
		}
		// 票 #232：下发记录登记同样挂在同一个设备码认证上；权威端在单个
		// 事务里完成授权校验、落库与审计。
		secretDeliveryHandler := cacheAuth(http.HandlerFunc(r.handleSecretDeliveryRecord))
		if req.URL.Path == "/secret-delivery-records" {
			secretDeliveryHandler.ServeHTTP(w, req)
			return
		}
		if strings.HasPrefix(req.URL.Path, "/pair/") {
			r.handlePair(w, req) // unauthenticated SAS pairing surface (Plan 42 §3.3) — self-gated
			return
		}
		http.NotFound(w, req) // 其余一律 404
	})
}

// handleSnapshot writes the authorization-scoped vault Snapshot for the device
// code's BOUND profile (Plan 39, via store.ExportSnapshotForProfile): exactly
// the granted servers + their referenced credentials, the profile/grants, the
// same-profile projects, and those servers' host keys — NO audit rows. Cache
// tokens are NEVER in the Snapshot (server-side only — ExportSnapshot does not
// read the cache_tokens table). 响应体写完后用 TouchCacheToken 记录最后拉取
// 时间和这次请求声明的客户端版本;记录失败只写日志,不影响已经成功的拉取。
// 状态请求头为 none、未知值或缺失时,设备码的自动升级状态一律清为空串:
// 客户端已经回来核对,旧失败不再成立。
//
// An UNBOUND device code (pre-Plan-39 legacy migration state) is refused with
// 403 — deliberately NOT 401: a pinned 401 is the Plan-34 quarantine trigger
// (the client destroys its local cache on it). 403 keeps the client's cache
// intact and names the owner-side repair (`cache-tokens bind`).
func (r *ServeRunner) handleSnapshot(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ti := auth.TokenInfoFromContext(req.Context())
	if ti == nil || ti.UserID == "" {
		http.Error(w, "no authenticated cache token", http.StatusForbidden) // fail closed
		return
	}
	ct, err := r.st.GetCacheToken(ti.UserID)
	if err != nil {
		// A store fault is NOT an authorization verdict — 403 here would send
		// the owner chasing a pointless `cache-tokens bind` while the real DB
		// error stays buried (code-review #5). 500 + stderr, like the export
		// branch below.
		fmt.Fprintf(os.Stderr, "sshmgr serve: cache token lookup %s: %v\n", ti.UserID, err)
		http.Error(w, "cache token lookup failed", http.StatusInternalServerError)
		return
	}
	if ct == nil {
		http.Error(w, "no authenticated cache token", http.StatusForbidden) // fail closed
		return
	}
	if ct.ProfileID == "" {
		fmt.Fprintf(os.Stderr, "sshmgr serve: cache token %s unbound (device %s) — refusing snapshot; owner: cache-tokens bind\n", ct.ID, ct.Name)
		http.Error(w, "device code not bound to a profile — owner: run `sshmgr cache-tokens bind "+ct.Name+" <profile>` on the server", http.StatusForbidden)
		return
	}
	deviceID, err := r.st.DeviceIDForCacheToken(ct.ID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sshmgr serve: device association lookup %s: %v\n", ct.ID, err)
		http.Error(w, "device association lookup failed", http.StatusInternalServerError)
		return
	}
	clientVersion := req.Header.Get(buildinfo.ClientVersionHeader)
	updateStatus := snapshotUpdateStatus(req.Header.Get(buildinfo.UpdateStatusHeader))
	snap, err := r.st.ExportSnapshotForProfile(ct.ProfileID, clientVersion != "", ct.ID)
	if err != nil {
		http.Error(w, "snapshot unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	// Plan 39 provenance: this response IS the bound-profile-cropped snapshot.
	// DoPull records it in cache.meta (scoped=true) so `cache status` / the
	// client header can tell a cropped cache from a pre-Plan-39 whole-vault
	// one (identical snapshot SHAPE when the vault has one profile — the
	// header is the only discriminator). Old clients ignore it.
	w.Header().Set("X-Sshmgr-Snapshot-Scope", "profile")
	// Plan 40 §2.3: the device code's NAME rides the same trusted channel — the
	// client uses it to route/verify instance identity (instances/<name>/). Not a
	// security boundary (the name is not a secret; pinned TLS blocks tampering);
	// old clients ignore it.
	w.Header().Set("X-Sshmgr-Device-Name", ct.Name)
	if deviceID != "" {
		w.Header().Set("X-Sshmgr-Device-ID", deviceID)
	}
	// The snapshot body is the decrypted credential dump — never let an
	// intermediary (CDN/proxy/HTTP cache) store it. no-store + no-cache (the
	// latter also forbids reading a cached copy without revalidation).
	w.Header().Set("Cache-Control", "no-store, no-cache")
	if err := json.NewEncoder(w).Encode(snap); err != nil {
		return // client gone; nothing more to do
	}
	if err := r.st.TouchCacheToken(ti.UserID, normalizedClientVersion(clientVersion), updateStatus); err != nil {
		fmt.Fprintf(os.Stderr, "sshmgr serve: cache-tokens touch %s: %v\n", ti.UserID, err)
	}
}

// handleSnapshotVersion 只返回当前的全库快照修订号。
// 它与 /snapshot 复用同一个设备码认证;未绑定 profile 的设备码同样返回
// 403。这个查询是轻量探针:不导出快照,不更新设备码的最后拉取时间;只在
// 客户端版本或固定枚举的自动升级状态变化时写库,所以重复轮询不会刷表。
// 只有状态请求头存在且为合法值(含 none)时才写库;没有该头(旧客户端)或
// 未知值时完全不写。none 存为空串。
func (r *ServeRunner) handleSnapshotVersion(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ti := auth.TokenInfoFromContext(req.Context())
	if ti == nil || ti.UserID == "" {
		http.Error(w, "no authenticated cache token", http.StatusForbidden) // fail closed
		return
	}
	ct, err := r.st.GetCacheToken(ti.UserID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sshmgr serve: cache token lookup %s: %v\n", ti.UserID, err)
		http.Error(w, "cache token lookup failed", http.StatusInternalServerError)
		return
	}
	if ct == nil {
		http.Error(w, "no authenticated cache token", http.StatusForbidden) // fail closed
		return
	}
	if ct.ProfileID == "" {
		fmt.Fprintf(os.Stderr, "sshmgr serve: cache token %s unbound (device %s) — refusing snapshot version; owner: cache-tokens bind\n", ct.ID, ct.Name)
		http.Error(w, "device code not bound to a profile — owner: run `sshmgr cache-tokens bind "+ct.Name+" <profile>` on the server", http.StatusForbidden)
		return
	}
	revision, err := r.st.SnapshotRevision()
	if err != nil {
		http.Error(w, "snapshot revision unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store, no-cache")
	clientVersion := req.Header.Get(buildinfo.ClientVersionHeader)
	updateStatus, record := snapshotVersionUpdateStatus(req.Header.Get(buildinfo.UpdateStatusHeader))
	if record {
		if err := r.st.RecordCacheTokenProbe(ti.UserID, normalizedClientVersion(clientVersion), updateStatus); err != nil {
			fmt.Fprintf(os.Stderr, "sshmgr serve: cache token probe %s: %v\n", ti.UserID, err)
		}
	}
	_ = json.NewEncoder(w).Encode(struct {
		SnapshotRevision int64 `json:"snapshot_revision"`
	}{revision})
}

// validClientUpdateStatus 只承认客户端自动升级状态的固定枚举，防止客户端
// 自由文本进入数据库或页面。
func validClientUpdateStatus(status string) bool {
	switch status {
	case "no_permission", "download_failed", "verify_failed", "selftest_failed", "replace_failed":
		return true
	default:
		return false
	}
}

// snapshotUpdateStatus 校验 /snapshot 拉取携带的状态请求头。none、未知值
// 与缺失都返回空串，把设备码的旧失败清掉。
func snapshotUpdateStatus(status string) string {
	if validClientUpdateStatus(status) {
		return status
	}
	return ""
}

// snapshotVersionUpdateStatus 校验修订号探针携带的状态请求头。只有存在且
// 合法（含 none）才允许写库；none 归一化为空串，其余原样返回。
func snapshotVersionUpdateStatus(status string) (string, bool) {
	switch {
	case status == buildinfo.UpdateStatusNone:
		return "", true
	case validClientUpdateStatus(status):
		return status, true
	default:
		return "", false
	}
}

// normalizedClientVersion 清洗设备码表要保存的客户端版本：先去掉不可
// 打印字符，再截断到 64 个字符。调用方判断「是否声明」必须用原始请求头
// 是否非空，不能用这里的返回值替代。
func normalizedClientVersion(version string) string {
	var cleaned strings.Builder
	characters := 0
	for _, character := range version {
		if !unicode.IsPrint(character) {
			continue
		}
		if characters == clientVersionMaxLength {
			break
		}
		cleaned.WriteRune(character)
		characters++
	}
	return cleaned.String()
}

// ---- Plan 48: POST /pin-hostkey — anchored forwarding (spec §1) ----

// pinMaxBodyBytes is the POST /pin-hostkey request-body cap (Plan 48 §1.1: a
// NEW 64 KiB constant; the repo precedent is /pair's 1 KiB — a forwarded SSH
// wire-format public key is two orders of magnitude smaller, so this bounds
// memory with generous headroom).
const pinMaxBodyBytes = 64 << 10

// pinHostKeyRequest is the request body（票 #58）：条目标识符、握手地址，
// 以及客户端回调看到的 SSH 公钥序列化字节的 base64。缺少条目标识符即为
// 旧格式请求。
type pinHostKeyRequest struct {
	ServerID      string `json:"server_id"`
	HandshakeAddr string `json:"handshake_addr"`
	KeyBlob       string `json:"key_blob"`
}

// The §1.1 response bodies — verbatim field contracts (the client's §2.1
// branch table keys off exactly these shapes; the 409 NEVER carries a
// fingerprint).
type pinHostKeyResponse struct {
	Fingerprint string `json:"fingerprint"`
	ServerName  string `json:"server_name"`
}

type pinConflictResponse struct {
	Error string `json:"error"`
	Equal bool   `json:"equal"`
}

type pinErrorResponse struct {
	Error string `json:"error"`
}

// writePinJSON emits one of the §1.1 JSON bodies with its status header.
func writePinJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// handlePinHostkey lands a device-forwarded host-key anchor. The guard
// sequence is ①–⑥ nailed by spec §1.2; every request leaves ONE stderr line
// (the deferred log) — a rejected probe (403/400/409) is otherwise completely
// traceless, and that line is the minimum detection surface (rev3).
//
// 401 semantics stay pure RequireBearerToken: the Plan-34 cache quarantine
// lives only on the pull path — a bad token on THIS route is an ordinary
// failure and must never destroy the client's local cache (§1.2).
func (r *ServeRunner) handlePinHostkey(w http.ResponseWriter, req *http.Request) {
	serverID, handshake := "", ""
	device := "-"
	status := http.StatusInternalServerError
	defer func() {
		// %q on both request-provided fields: an authenticated rogue device can
		// send arbitrary bytes, and this line is the probe forensics surface —
		// without quoting, embedded newlines forge service-log lines.
		fmt.Fprintf(os.Stderr, "sshmgr serve: pin-hostkey entry=%q handshake=%q -> %d (device %q)\n", serverID, handshake, status, device)
	}()

	// ① 形状检查：方法、请求体上限、JSON 解码、字段齐全。缺少条目标识符
	// 即为旧格式请求（票 #58）：拒绝并提示升级客户端，不去猜它对应哪个
	// 条目。全部排在访问 vault 之前。
	if req.Method != http.MethodPost {
		status = http.StatusMethodNotAllowed
		http.Error(w, "method not allowed", status)
		return
	}
	if req.ContentLength > pinMaxBodyBytes {
		status = http.StatusRequestEntityTooLarge
		http.Error(w, "request body too large", status)
		return
	}
	req.Body = http.MaxBytesReader(w, req.Body, pinMaxBodyBytes)
	var in pinHostKeyRequest
	if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			status = http.StatusRequestEntityTooLarge
			http.Error(w, "request body too large", status)
			return
		}
		status = http.StatusBadRequest
		writePinJSON(w, status, pinErrorResponse{Error: "unparseable key_blob"})
		return
	}
	if in.ServerID == "" {
		status = http.StatusBadRequest
		writePinJSON(w, status, pinErrorResponse{Error: "old-format pin forwarding request: no server entry id — upgrade the client, then retry"})
		return
	}
	if in.HandshakeAddr == "" || in.KeyBlob == "" {
		status = http.StatusBadRequest
		writePinJSON(w, status, pinErrorResponse{Error: "unparseable key_blob"})
		return
	}
	serverID, handshake = in.ServerID, in.HandshakeAddr

	// ② 设备码行与 profile 绑定（与 /snapshot 同一套闸）。
	ti := auth.TokenInfoFromContext(req.Context())
	if ti == nil || ti.UserID == "" {
		status = http.StatusForbidden
		http.Error(w, "no authenticated cache token", status)
		return
	}
	ct, err := r.st.GetCacheToken(ti.UserID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sshmgr serve: cache token lookup %s: %v\n", ti.UserID, err)
		status = http.StatusInternalServerError
		http.Error(w, "cache token lookup failed", status)
		return
	}
	if ct == nil {
		status = http.StatusForbidden
		http.Error(w, "no authenticated cache token", status)
		return
	}
	device = ct.Name
	if ct.ProfileID == "" {
		status = http.StatusForbidden
		http.Error(w, "device code not bound to a profile — owner: run `sshmgr cache-tokens bind "+ct.Name+" <profile>` on the server", status)
		return
	}

	// ③ 条目存在且在设备码绑定的 profile 内。未知条目与未授权条目共用同一
	// 条模糊文案：设备码不应从拒绝响应里学到库的形状。
	srv, err := r.st.GetServer(in.ServerID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		fmt.Fprintf(os.Stderr, "sshmgr serve: pin-hostkey server lookup %s: %v\n", in.ServerID, err)
		status = http.StatusInternalServerError
		http.Error(w, "server lookup failed", status)
		return
	}
	granted, err := r.st.ServersForProfile(ct.ProfileID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sshmgr serve: pin-hostkey grant walk %s: %v\n", ct.ProfileID, err)
		status = http.StatusInternalServerError
		http.Error(w, "grant walk failed", status)
		return
	}
	inProfile := false
	for _, id := range granted {
		if id == in.ServerID {
			inProfile = true
			break
		}
	}
	if srv == nil || !inProfile {
		status = http.StatusForbidden
		http.Error(w, fmt.Sprintf("pin forwarding refused for %s — the server entry is not granted to this device's bound profile; ask the owner to grant the entry (or rebind via cache-tokens bind) and cache pull again", in.HandshakeAddr), status)
		return
	}

	// ④ 握手地址必须是该条目的候选地址之一；条目有虚拟局域网地址时，
	// 首次锚定只接受虚拟局域网地址。
	candidates, err := r.st.EntryCandidateAddresses(srv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sshmgr serve: pin-hostkey candidate lookup %s: %v\n", in.ServerID, err)
		status = http.StatusInternalServerError
		http.Error(w, "candidate lookup failed", status)
		return
	}
	if !store.ContainsSSHAddress(candidates, in.HandshakeAddr, srv.Port) {
		status = http.StatusBadRequest
		writePinJSON(w, status, pinErrorResponse{Error: fmt.Sprintf("handshake address %s is not a candidate address of the server entry — cache pull and retry", in.HandshakeAddr)})
		return
	}
	vlan, err := r.st.EntryVirtualLanAddresses(srv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sshmgr serve: pin-hostkey virtual LAN lookup %s: %v\n", in.ServerID, err)
		status = http.StatusInternalServerError
		http.Error(w, "virtual LAN lookup failed", status)
		return
	}
	if len(vlan) > 0 && !store.ContainsSSHAddress(vlan, in.HandshakeAddr, srv.Port) {
		if store.ContainsSSHAddress([]string{store.EntryFallbackAddr(srv)}, in.HandshakeAddr, srv.Port) {
			status = http.StatusBadRequest
			writePinJSON(w, status, pinErrorResponse{Error: "the client submitted the fallback address; upgrade the client and retry over a virtual LAN address"})
			return
		}
		status = http.StatusBadRequest
		writePinJSON(w, status, pinErrorResponse{Error: "handshake address must be a virtual LAN address of the server entry — cache pull and retry"})
		return
	}

	// ⑤ 密钥字节必须能解析为 SSH 公钥；落库的是重新序列化后的规范形式。
	raw, err := base64.StdEncoding.DecodeString(in.KeyBlob)
	if err != nil {
		status = http.StatusBadRequest
		writePinJSON(w, status, pinErrorResponse{Error: "unparseable key_blob"})
		return
	}
	pub, err := ssh.ParsePublicKey(raw)
	if err != nil {
		status = http.StatusBadRequest
		writePinJSON(w, status, pinErrorResponse{Error: "unparseable key_blob"})
		return
	}
	canonical := pub.Marshal()
	fp := ssh.FingerprintSHA256(pub)

	// 审计行在这里构造，由存储原语在插入事务里写入：锚与历史同进同退。
	// 握手地址进审计与锚的来源信息（票 #58 用户故事 20）。
	audit := store.AuditRow{
		TS:       time.Now(),
		ServerID: srv.ID,
		Action:   "pin-forward",
		Command: fmt.Sprintf("entry=%s(%s) handshake=%s fingerprint=%s device=%s via=forward",
			srv.Name, srv.ID, in.HandshakeAddr, fp, ct.Name),
		Status: "ok",
	}

	// ⑥ 仅可新增的原子落库。存储层按插入影响行数返回 inserted：只有本次
	// 请求确实插入才回答 201；否则读取现有锚并用等价语义判断 equal。
	inserted, err := r.st.InsertForwardedEntryPin(srv, in.HandshakeAddr, canonical, ct.Name, audit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sshmgr serve: pin-hostkey insert entry=%q: %v\n", srv.ID, err)
		status = http.StatusInternalServerError
		http.Error(w, "pin landing failed", status)
		return
	}
	if !inserted {
		landed, err := r.st.GetEntryPin(srv)
		if err != nil || landed == nil {
			fmt.Fprintf(os.Stderr, "sshmgr serve: pin-hostkey confirm entry=%q: %v\n", srv.ID, err)
			status = http.StatusInternalServerError
			http.Error(w, "pin landing failed", status)
			return
		}
		status = http.StatusConflict
		writePinJSON(w, status, pinConflictResponse{Error: "already pinned", Equal: landed.Matches(canonical)})
		return
	}
	status = http.StatusCreated
	writePinJSON(w, status, pinHostKeyResponse{Fingerprint: fp, ServerName: srv.Name})
}

// ServeOpts carries the explicitly-set CLI flag inputs for the serve switches
// (Plan 42 批1 T6): a non-nil field = the flag was passed and carries that
// value; nil = the flag is absent (defer to env → store → default). The env
// seams are read INSIDE RunServe via envSwitch, so the foreground and the
// service-managed paths behave identically (the service re-runs the same
// `serve --flags...` command line, so flags ride along automatically).
type ServeOpts struct {
	DiscoveryFlag *bool
	PairingFlag   *bool
	// MetadataEditFlag (Plan 51) gates POST /server-metadata the same way.
	MetadataEditFlag *bool
	// ServiceRestarterFactory 由命令行注入，复用现有系统服务抽象构造
	// serve 服务的重启句柄；测试可以换成桩，不触碰本机服务管理器。
	ServiceRestarterFactory func() (ops.ServiceRestarter, error)
	// mainListener 与 webUIListener 是包内测试注入点：监听器由测试先在
	// 系统分配端口上打开，RunServe 直接使用，避免“先关端口再重绑”的竞态。
	// 空值保持正式运行的地址绑定路径不变。
	mainListener  net.Listener
	webUIListener net.Listener
	// discoveryAddress 是包内测试注入点；空值使用正式发现的固定端口。
	discoveryAddress string
}

// RunServe runs the serve HTTP server until ctx is cancelled (SIGINT/SIGTERM,
// wired by the caller). Post-Plan-42-批1 the served surface is the
// authenticated /snapshot route plus the unauthenticated SAS pairing surface
// /pair/* (Plan 42 §3.3; the MCP-over-HTTP agent surface was removed — see
// HTTPHandler). The listener is created synchronously so bind errors surface
// before serving.
// TLS is ALWAYS used: if tlsCert is the operator's explicit --tls-cert, that
// cert is served (backward compat); if tlsCert is empty, RunServe auto-generates
// + loads a self-signed cert (LoadOrCreateServeCert) and serves that, logging
// its fingerprint so the operator can distribute the pin to clients. A
// LoadOrCreateServeCert failure is returned (serve refuses to start — never
// silently downgrades to plaintext). Returns nil on clean ctx-cancelled shutdown.
//
// Startup side effects (Plan 42 批1): in-flight pairing rows are expired (the
// in-memory X25519 keys died with the previous process — a stale client poll
// must get the frozen 410), the injected switch inputs are resolved (ServeOpts
// flags + env seams), and the UDP discovery responder is started on ctx (an
// enhancement surface — it never fails the serve).
func RunServe(ctx context.Context, st *store.Store, addr, tlsCert, tlsKey string, opts ServeOpts) error {
	listener := opts.mainListener
	if listener != nil {
		addr = listener.Addr().String()
	}
	runner, err := NewServeRunner(st)
	if err != nil {
		return err
	}
	defer runner.Close()

	// T5→T6 移交:serve 重启后内存 X25519 私钥已丢,in-flight 配对行永远
	// finish 不完 — 启动时统一过期,stale client 的 finish poll 立刻得到冻结
	// 的 410(ErrPairingWindow)。失败只记一行(表卫生性质,不拦 serve)。
	if err := st.ExpireInFlightPairings(); err != nil {
		fmt.Fprintf(os.Stderr, "sshmgr serve: expire in-flight pairings: %v\n", err)
	}

	// 开关注入(Plan 42 批1 T2/T6):显式 env 在此读取(前台/服务路径一致),
	// 显式 flag 由 CLI 经 ServeOpts 注入;store/缺省两层由 switch 机制解析。
	runner.RefreshSwitches(envSwitch(envServePairing), opts.PairingFlag,
		envSwitch(envServeDiscovery), opts.DiscoveryFlag,
		envSwitch(envServeMetadataEdit), opts.MetadataEditFlag)

	// Cert resolution: if the operator did not pass an explicit --tls-cert,
	// auto-generate + load a self-signed cert. After this block tlsCert is
	// guaranteed non-empty (the auto-TLS error path returns). This means serve
	// ALWAYS serves TLS — there is no plaintext path.
	autoTLSFingerprint := ""
	serveCertFingerprint := ""
	if tlsCert == "" {
		certPath, keyPath, fp, err := LoadOrCreateServeCert()
		if err != nil {
			return fmt.Errorf("serve auto-TLS: %w", err)
		}
		tlsCert, tlsKey = certPath, keyPath
		autoTLSFingerprint = fp
		serveCertFingerprint = fp
	} else {
		fp, err := ServeCertificateFingerprint(tlsCert, tlsKey)
		if err != nil {
			return fmt.Errorf("serve TLS certificate: %w", err)
		}
		serveCertFingerprint = fp
	}

	// Pairing signature state (Plan 42 批1 T5): the serve cert's private key
	// signs every pairing transcript with its own key family and its SPKI pin
	// rides the sealed envelope. A load failure (a cert whose key family
	// cannot sign) is logged and serve continues — /pair enroll answers 500,
	// the TLS surface is unaffected (LoadPairingSigner doc).
	if err := runner.LoadPairingSigner(tlsCert, tlsKey); err != nil {
		fmt.Fprintf(os.Stderr, "sshmgr serve: /pair disabled: serve key unusable for pairing signatures: %v\n", err)
	}

	var webUIListeners *webUIListenerManager
	machineIsAuthority := currentMachineIsServer()
	if machineIsAuthority {
		webUIListeners, err = startWebUIListenerManager(ctx, st, tlsCert, tlsKey, serveCertFingerprint, addr, opts)
		if err != nil {
			return fmt.Errorf("serve web UI: %w", err)
		}
	}
	defer func() {
		if webUIListeners != nil {
			_ = webUIListeners.Close()
		}
	}()

	if listener == nil {
		listener, err = net.Listen("tcp", addr)
		if err != nil {
			return err
		}
	}
	ln := listener
	// Emit the "listening" line only AFTER a successful bind so a bind failure
	// (the early return above) never prints a misleading "listening" line.
	// TLS is always on post-auto-TLS; "auto" denotes the self-signed case.
	tlsLabel := "true"
	if autoTLSFingerprint != "" {
		tlsLabel = "auto"
	}
	fmt.Fprintf(os.Stderr, "sshmgr serve: listening on %s (tls=%s)\n", addr, tlsLabel)
	if autoTLSFingerprint != "" {
		fmt.Fprintf(os.Stderr, "auto-TLS cert (self-signed). client pin: %s\n", autoTLSFingerprint)
	}

	// UDP discovery (Plan 42 批1 T6/T7): the state line sits next to the
	// listening line; the responder's lifecycle rides ctx (stop is deferred as
	// well, since stop and the ctx hookup are the same idempotent Once).
	// StartDiscovery binds the socket regardless of the switch state (T7) —
	// off is answered per packet, so an off→on flip needs no restart.
	discName := ""
	if v, ok, gerr := st.GetSetting(settingDiscoveryName); gerr == nil && ok {
		discName = v // 缺省(未设/读失败)由 StartDiscovery 兜底到 hostname
	}
	tcpPort := discoveryPort
	if ta, ok := ln.Addr().(*net.TCPAddr); ok {
		tcpPort = ta.Port // offer 带 TCP 真实端口(测试/非常规 --addr 端口都对)
	}
	discLabel := "off"
	if runner.DiscoveryEnabled() {
		discLabel = "on"
	}
	var stopDiscovery func()
	if opts.discoveryAddress == "" {
		fmt.Fprintf(os.Stderr, "sshmgr serve: discovery: udp/%d (%s)\n", discoveryPort, discLabel)
		stopDiscovery = StartDiscovery(ctx, discName, tcpPort, runner.pairSPKI, runner.DiscoveryEnabled)
	} else {
		var discoveryLocalAddress *net.UDPAddr
		var discoveryErr error
		stopDiscovery, discoveryLocalAddress, discoveryErr = StartDiscoveryAt(
			ctx,
			opts.discoveryAddress,
			discName,
			tcpPort,
			runner.pairSPKI,
			runner.DiscoveryEnabled,
		)
		if discoveryErr != nil {
			return fmt.Errorf("serve discovery: %w", discoveryErr)
		}
		fmt.Fprintf(os.Stderr, "sshmgr serve: discovery: %s (%s)\n", discoveryLocalAddress, discLabel)
	}
	defer stopDiscovery()

	// 软件清单采集调度（规格 #177「采集调度」）：权威端启动即执行一轮，
	// 补上停机期间错过的，之后周期检查到期设备；单机由 owner 用系统计
	// 划任务调用「采集分派给本实例的设备」子命令，serve 不启动。
	if machineIsAuthority {
		if stopScheduler := startSoftwareCollectionScheduler(ctx, st); stopScheduler != nil {
			defer stopScheduler()
		}
	}

	// Start heartbeat goroutine to keep the serve log fresh. Plan 16 T7 dropped
	// the old serve.log marker-scan (vaultUnlockedFromLog was Windows-specific
	// and does not generalize across kardianos's per-platform log sinks). The
	// heartbeat remains useful: it gives any platform's log sink (Windows EventLog,
	// systemd journald, launchd syslog) a periodic liveness marker so an operator
	// inspecting logs can distinguish a hung serve from a merely idle one.
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				fmt.Fprintf(os.Stderr, "heartbeat: still listening on %s at %s\n", addr, time.Now().Format(time.RFC3339))
			}
		}
	}()

	srv := &http.Server{Handler: runner.HTTPHandler()}

	errCh := make(chan error, 1)
	go func() {
		if tlsCert != "" {
			errCh <- srv.ServeTLS(ln, tlsCert, tlsKey)
		} else {
			// Defensive only — unreachable post-auto-TLS: the cert-resolution
			// block above guarantees tlsCert is non-empty. Kept so a future
			// refactor that drops auto-TLS has a single, obvious seam to
			// audit; if reached today it would serve plaintext (NOT safe),
			// which is why the auto-TLS block above is load-bearing.
			errCh <- srv.Serve(ln)
		}
	}()

	select {
	case <-ctx.Done():
		return srv.Shutdown(context.Background())
	case err := <-errCh:
		return err
	}
}

func currentMachineIsServer() bool {
	state, err := roles.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "sshmgr serve: 读取本机角色失败，不启动 Web UI：%v\\n", err)
		return false
	}
	return state != nil && state.Role == roles.RoleServer
}
