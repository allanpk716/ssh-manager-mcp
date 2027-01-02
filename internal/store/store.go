package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ssh-manager-mcp/internal/clientfeatures"
	"ssh-manager-mcp/internal/paths"

	_ "modernc.org/sqlite"
)

// readRand is a seam for tests (not overridden in production).
var readRand = func(b []byte) (int, error) { return rand.Read(b) }

// openMu 把同一进程内的 vault 打开、结构检查与结构迁移串行化。多个连接
// 并发打开同一个 SQLite 文件时，结构检查本身可能短暂相遇并报数据库锁定。
var openMu sync.Mutex

// newID returns a short random base64url id.
func newID() string {
	for {
		b := make([]byte, 8)
		if _, err := io.ReadFull(rand.Reader, b); err != nil {
			panic(err)
		}
		// 以 - 开头的 ID 会被命令行解析成参数开关。整次随机结果丢弃后
		// 重新生成，不改动其余字符，保持每个候选 ID 仍是完整 64 位随机数。
		id := base64.RawURLEncoding.EncodeToString(b)
		if !strings.HasPrefix(id, "-") {
			return id
		}
	}
}

func now() int64 { return time.Now().Unix() }

// Store is the encrypted credential vault. masterKey lives in memory while open.
// In read-only mode (offline cache), every mutation method returns ErrReadOnly and
// WriteAudit appends to auditSidecar instead of touching db. Set via SetReadOnly,
// AFTER ImportSnapshot during cache hydration.
type Store struct {
	db        *sql.DB
	masterKey []byte
	// path is the store.db path Open was given — EnsureSidecarACL targets the
	// WAL sidecars that live next to it.
	path         string
	readOnly     bool
	auditSidecar *os.File
	// forwardDevice 是 ApplyForwardedEntryPin 写入本地缓存锚时携带的设备码名字
	// into pin_device, so a locally-recorded forwarded anchor carries the same
	// metadata as the broker's authoritative row (Plan 48 §2.3). Set once by
	// the cache hydration path alongside SetReadOnly; empty on server stores.
	forwardDevice string
	// cacheRecommendedVersion 是客户端缓存快照携带的权威端推荐版本。只在
	// 缓存导入路径随只读模式一起设置；空串表示快照来自不写推荐版本的旧
	// 权威端，需要按 ADR 0014 降级的工具据此报错。
	cacheRecommendedVersion string
	// sharedStorageDeviceNames 保存客户端缓存里设备行被 profile 裁剪掉的
	// 共享存储提供方名字。权威端与单机部署的设备行总是存在，不使用这张表。
	sharedStorageDeviceNames map[string]string
	// NowFn 是可注入时钟，供配对时间判断与机密项时间戳使用。取值为空时
	// 使用真实时钟；生产代码不设置它，测试可以注入固定时钟。其余时间戳
	// 继续使用包内的 now 辅助函数。
	NowFn func() time.Time
	// secretValuesForMaskingVersion 只服务进程内输出遮蔽：机密项值或可写入
	// 范围成功变化后加一。后台任务写缓冲前需要频繁判断值集合是否变化，
	// 这个内存计数避免每次写输出都查询数据库和解密全部机密项。
	secretValuesForMaskingVersion atomic.Uint64
}

// nowTime is the Store-scoped clock read: honors the injected NowFn when set.
func (s *Store) nowTime() time.Time {
	if s.NowFn != nil {
		return s.NowFn()
	}
	return time.Now()
}

// NowTime 返回存储对象使用的当前时间，让调用方不必读取测试时钟字段。
func (s *Store) NowTime() time.Time { return s.nowTime() }

// nowUnix is nowTime as unix seconds — the form every pairing time predicate uses.
func (s *Store) nowUnix() int64 { return s.nowTime().Unix() }

// SecretValuesForMaskingVersion 返回机密项遮蔽值集合的进程内变化计数。
// 它只用于缓存遮蔽器，不进入快照、日志或任何工具结果。
func (s *Store) SecretValuesForMaskingVersion() uint64 {
	return s.secretValuesForMaskingVersion.Load()
}

// ErrReadOnly is returned by every mutation method when the store is in read-only
// (offline-cache) mode. The cache is a pulled snapshot — mutations belong on the server.
var ErrReadOnly = errors.New("store is read-only (offline cache); connect to the server to mutate")

// SetReadOnly puts the store in read-only mode: every mutation returns ErrReadOnly, and
// WriteAudit appends JSONL to auditSidecar (if non-nil) instead of inserting into audit_log.
// Called by cache hydration AFTER ImportSnapshot. auditSidecar may be nil (audit writes then
// return ErrReadOnly too).
func (s *Store) SetReadOnly(auditSidecar *os.File) {
	s.readOnly = true
	s.auditSidecar = auditSidecar
}

// IsReadOnly reports whether this store rejects mutations (offline hydrated
// cache store). Tunnel control-loop duties 3/4/5 and mirror writes key off it.
func (s *Store) IsReadOnly() bool { return s.readOnly }

// SetForwardDevice 记录 ApplyForwardedEntryPin 写锚时携带的设备码名字
// stamps into pin_device (Plan 48 §2.3). Metadata only — touches no DB row and
// is intentionally NOT gated by read-only mode: the cache hydration path sets
// it on the temp store right after SetReadOnly.
func (s *Store) SetForwardDevice(name string) { s.forwardDevice = name }

// SetCacheRecommendedVersion 记录客户端缓存快照携带的权威端推荐版本。
// 与 SetForwardDevice 一样只写进程内元数据，不触数据库行，缓存导入路径
// 在设只读模式后调用。
func (s *Store) SetCacheRecommendedVersion(version string) {
	s.cacheRecommendedVersion = version
}

// CacheRecommendedVersion 返回客户端缓存快照携带的权威端推荐版本；非
// 缓存形态与旧权威端快照都返回空串。
func (s *Store) CacheRecommendedVersion() string { return s.cacheRecommendedVersion }

// CacheAuthorityTooOld 判断当前只读客户端缓存是否来自旧权威端。非缓存
// 形态本机就是权威端或单机部署，恒为否。版本号查询接口返回 404 不参与
// 这个判断。
func (s *Store) CacheAuthorityTooOld() bool {
	return s != nil && s.readOnly && clientfeatures.AuthorityTooOld(s.cacheRecommendedVersion)
}

// DefaultStorePath returns the on-disk vault location (program-fixed, spec §3.1/§5.1).
// SSHMGR_STORE overrides (test/migrate). Falls back to paths pkg (Win
// C:\ProgramData\ssh-manager\store.db; Unix /var/lib/ssh-manager/store.db).
func DefaultStorePath() (string, error) {
	return paths.StorePath()
}

// Open opens (or creates) the vault at path and ensures the schema. The master key decrypts credentials.
func Open(path string, masterKey []byte) (*Store, error) {
	openMu.Lock()
	defer openMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// Detect first-creation BEFORE sql.Open (modernc creates the file lazily on
	// first query, so we snapshot existence up front). HardenACL must run only
	// when THIS Open creates store.db — not on every open. Re-running HardenACL
	// on an existing store.db from a different account (e.g. serve runs as
	// LocalSystem but the file was created by the interactive user) would
	// rewrite the DACL under the service account's token: currentUserSID()
	// returns LocalSystem, which collides with the SYSTEM ACE (dedup'd by
	// SET_ACCESS), silently dropping the original user's ACE. That broke
	// §5.2's "store.db shares the master.key ACL" contract on NUC10 (F1).
	_, statErr := os.Stat(path)
	isNew := errors.Is(statErr, fs.ErrNotExist)
	// Enable foreign_keys (OFF by default in SQLite — otherwise ON DELETE CASCADE
	// and FK constraints are dead code). busy_timeout is deliberately the first
	// connection parameter so it covers every later statement. Transactions use
	// BEGIN IMMEDIATE: SQLite does not invoke the busy handler when a deferred
	// read transaction tries to upgrade to a write transaction, so separate CLI
	// processes could otherwise fail immediately with SQLITE_BUSY. WAL mode
	// still lets readers proceed while one writer commits.
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite single-writer; serializes access and avoids "database is locked"
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := initSchema(db); err != nil {
		db.Close()
		return nil, err
	}
	// 票 #58：旧「主机:端口」锚迁移到按服务器条目存放。必须排在
	// initSchema 之后：迁移要写审计行，也要读新建的按条目锚表。
	if err := migrateEntryPins(db); err != nil {
		db.Close()
		return nil, err
	}
	// 票 #126：旧库里的现有服务器条目一次性生成设备。它必须排在锚迁移
	// 之后，合并规则要读取按服务器条目存放的主机密钥指纹。
	if err := migrateServerDevices(db); err != nil {
		db.Close()
		return nil, err
	}
	// 票 #295：地点改为多级树、机器直接登记地点。它排在设备生成迁移
	// 之后，因为旧数据里机器的地点要从它物理局域网的归属回填。
	if err := migrateSiteTreeAndDeviceSites(db); err != nil {
		db.Close()
		return nil, err
	}
	// 票 #296：取消服务器元数据的 Location 字段。旧文本并入说明后删除
	// 该列；必须排在修订号触发器更新之后，删列才不被旧触发器阻塞。
	if err := migrateServerLocationIntoDescription(db); err != nil {
		db.Close()
		return nil, err
	}
	// HardenACL ONLY on first creation (Plan 16 F1 fix, spec §5.2 xcheck codex
	// P6). On an existing store.db the ACL was set at creation time by whoever
	// first created it (interactive user or service account); re-running it
	// here under a different token would corrupt the DACL (see isNew note above).
	if isNew {
		if err := HardenACL(path); err != nil {
			db.Close()
			return nil, fmt.Errorf("harden ACL on store %q: %w", path, err)
		}
	}
	// Bring the SQLite WAL sidecars (-shm / -wal) that exist into DACL PARITY
	// with store.db whenever Open runs (see hardenWALSidecars). Sidecars are
	// created ON DEMAND by SQLite at first write (not by store.Open), under
	// whatever process first writes, so the ones that exist at Open time were
	// born under SOME identity's default DACL — parity makes the identity
	// irrelevant (Plan 50; supersedes Plan 16 F2's same-identity HardenACL).
	// NOTE the ordering dependency: this runs AFTER the creation-time
	// HardenACL above, so a FRESH store's sidecars mirror the just-hardened
	// canonical DACL, not the pre-write default. Do not move it earlier.
	hardenWALSidecars(path)
	mk := make([]byte, len(masterKey))
	copy(mk, masterKey)
	return &Store{db: db, masterKey: mk, path: path}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

// EnsureSidecarACL deterministically materializes the WAL sidecars under the
// CURRENT process's identity and then brings them to DACL parity with
// store.db (hardenWALSidecars). Called by both serve entry points right
// after OpenStore:
//
// hardenWALSidecars-at-Open only catches sidecars that already exist, but on
// the broker SQLite creates them at first WRITE — typically a minute after
// boot when the first client request lands, long after serve's Open returned
// (NUC10: boot 11:12:27, store.db-shm first observed 11:13:23). One real
// write NOW (a serve-start audit row) makes the sidecars appear under serve's
// token at a moment we control, and the immediately-following parity mirror
// stamps store.db's canonical DACL onto them — so on every boot the sidecars
// are born already carrying the interactive user's grant, and no non-elevated
// CLI open can be locked out by the creation race again.
//
// Read-only stores (client cache hydration) skip: the offline cache has no
// multi-identity WAL posture worth guarding.
func (s *Store) EnsureSidecarACL() error {
	if s.readOnly {
		return nil
	}
	if err := insertAuditRow(s.db, AuditRow{
		TS:      s.nowTime(),
		Action:  "serve-start",
		Command: "ensure-sidecar-acl",
		Status:  "ok",
	}); err != nil {
		return fmt.Errorf("ensure sidecar ACL: materialize WAL sidecars: %w", err)
	}
	hardenWALSidecars(s.path)
	return nil
}

// hardenWALSidecars brings the SQLite WAL sidecar files (-shm, -wal) that
// exist next to storePath into DACL PARITY with store.db: MirrorDACL copies
// store.db's canonical access set onto each sidecar (Windows; no-op
// elsewhere).
//
// Why parity and not HardenACL (Plan 16 F2's fix): HardenACL stamps the
// CURRENT process identity into the "current user" slot. The broker's store
// is opened by two identities — serve as LocalSystem (whose service
// auto-start wins the post-reboot sidecar-creation race) and the interactive
// user (CLI, non-elevated). Whichever identity HardenACL ran under, the
// OTHER was locked out of the -shm index SQLite requires every connection to
// write → "attempt to write a readonly database" → surfaced in the terminal
// era as
// "本机 vault 存在但锁定或不可读" (NUC10 incident 2026-10-02..06). store.db's
// DACL — frozen at creation, never rewritten (Plan 16 F1) — already names
// BOTH principals; mirroring it is identity-independent.
//
// Best-effort, non-fatal: an opener without WRITE_DAC on a foreign-owned
// sidecar (the non-elevated user on a SYSTEM-owned file) skips, the next
// privileged Open retries, and doctor's store-sidecar row surfaces the gap
// (worst case a concurrent process gets "readonly database", not a security
// exposure — the sidecars contain no plaintext credentials, only the WAL
// frame index / shared-memory page map). Plan 16 F2 → Plan 50.
func hardenWALSidecars(storePath string) {
	for _, suffix := range []string{"-shm", "-wal"} {
		sidecar := storePath + suffix
		if _, err := os.Stat(sidecar); err == nil {
			// File exists — copy store.db's DACL over it.
			_ = MirrorDACL(storePath, sidecar)
		}
	}
}

// Checkpoint forces a WAL checkpoint (TRUNCATE) so the main database file
// contains every committed transaction and the -wal sidecar is empty. Used by
// callers that need a self-contained store.db for byte-level copying (the
// migrate-path command copies store.db between locations and must NOT miss
// transactions still buffered in the WAL). Safe to call on a WAL or rollback-
// journal store; idempotent.
func (s *Store) Checkpoint() error {
	_, err := s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	return err
}

func initSchema(db *sql.DB) error {
	// 快照修订号的表、初始行和触发器拼接在既有结构之后:旧库第一次打开
	// 时在这里完成迁移,后续打开全部是无操作。
	// 放进一个事务只落一次盘;自动提交下新库每条语句各落一次,Windows 上明显变慢。
	// 服务器条目更新触发器如需替换，迁移函数会在同一个事务里删除并重
	// 建；这里的 IF NOT EXISTS 在重复打开时不会改动数据库文件。
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if _, err = tx.Exec(schemaSQL + deviceLayoutSchema + containerLayoutSchema + softwareInventorySchema + softwareCollectionSchema + softwareChangeHistorySchema + serverConnectionTestSchema + snapshotRevisionSchema()); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// migrate evolves the schema from prior pre-release shapes. host_keys was keyed by
// host only (PRIMARY KEY host); it is now keyed by host:port so same-host-different-
// port servers (host sshd:22 + container:2222) don't collide/clobber. Legacy host-only
// rows are port-ambiguous and are NOT secrets (regenerated via TOFU on next connect),
// so we drop and let CREATE rebuild. Idempotent: no-op on fresh and already-migrated DBs.
func migrate(db *sql.DB) error {
	// 旧版快照修订号触发器指向 host_keys。新导出只读取按条目存放的
	// entry_host_keys，因此先删除旧触发器；即使下面的旧结构迁移删除
	// host_keys 表，这里也不会再尝试重建它们。
	for _, trigger := range snapshotRevisionRetiredTriggers {
		if _, err := db.Exec(`DROP TRIGGER IF EXISTS ` + trigger); err != nil {
			return err
		}
	}
	// 规格 #141：审计行补「来源」与「来源 IP」。旧记录两列保持空值，
	// 查询面继续按旧行为展示为未标记来源。
	if err := addColumnIfMissing(db, "audit_log", "source", "TEXT"); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "audit_log", "source_ip", "TEXT"); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "audit_log", "injected_environment_names", "TEXT"); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "audit_log", "injected_share_names", "TEXT"); err != nil {
		return err
	}
	// 规格 #326：连接测试结果补「可操作提示」列。旧库自动加列，旧行提示
	// 为空；新保存的结果整体覆盖这一列。
	if err := addColumnIfMissing(db, "server_connection_test_results", "hint", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	rows, err := db.Query(`PRAGMA table_info(host_keys)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	hasHostCol := false
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == "host" {
			hasHostCol = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if hasHostCol {
		if _, err := db.Exec(`DROP TABLE host_keys`); err != nil {
			return err
		}
	}
	// Plan 8: owner-notes (servers.description) + project lifecycle (projects.status).
	// CREATE TABLE IF NOT EXISTS does not evolve existing tables, so these ship as guarded
	// ALTER TABLE migrations; ADD COLUMN with DEFAULT back-fills existing rows (NULL would
	// break scanServer, which scans these into a Go string — see migrate_null_test.go).
	if err := addColumnIfMissing(db, "servers", "description", "TEXT DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "servers", "hardware", "TEXT DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "servers", "services", "TEXT DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "servers", "role", "TEXT DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "servers", "caveats", "TEXT DEFAULT ''"); err != nil {
		return err
	}
	// Plan 31: servers.expose_host (host masking opt-in). Must run BEFORE the
	// rebuildServersNullable check below — the rebuild's INSERT..SELECT
	// references this column, so on a legacy DB that triggers the rebuild the
	// source table must already have it (spec §2; mechanism proven by the
	// same-shaped SQL experiment).
	if err := addColumnIfMissing(db, "servers", "expose_host", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// Repair any rows that already carry NULL in these columns. Pre-DEFAULT migrations
	// (the buggy release) left existing rows with SQL NULL here, and rows inserted after
	// a downgrade would too. Idempotent: UPDATE ... WHERE IS NULL is a no-op once clean.
	// Gated on the table existing: migrate() runs BEFORE initSchema on a fresh DB, so the
	// servers table may not yet exist — in that case skip (initSchema creates it WITH the
	// DEFAULT '' baked in, so no back-fill is ever needed there).
	serversExists, err := tableExists(db, "servers")
	if err != nil {
		return err
	}
	if serversExists {
		for _, col := range []string{"description", "hardware", "services", "role", "caveats"} {
			if _, err := db.Exec(fmt.Sprintf("UPDATE servers SET %s = '' WHERE %s IS NULL", col, col)); err != nil {
				return err
			}
		}
	}
	if err := addColumnIfMissing(db, "projects", "status", "TEXT NOT NULL DEFAULT 'active'"); err != nil {
		return err
	}
	// Plan 42: projects.pair_generated marks agent identities minted BY the SAS
	// pairing flow ("pair-<name>"). Only flag+profile-consistent rows are reused
	// (rotated) at re-pair; owner-created same-name projects are never hijacked.
	if err := addColumnIfMissing(db, "projects", "pair_generated", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// Plan 39: device codes bind to a profile (scopes /snapshot to the bound
	// profile's authorization set). Nullable — pre-Plan-39 rows migrate to NULL
	// (= unbound; serve refuses their pulls with 403 until `cache-tokens bind`).
	// ALTER ADD COLUMN with REFERENCES is legal here precisely because the
	// default is NULL (SQLite restriction), which is also the semantic we want.
	if err := addColumnIfMissing(db, "cache_tokens", "profile_id", "TEXT REFERENCES profiles(id)"); err != nil {
		return err
	}
	// 票 #90：设备码表记录最近一次拉取快照声明的客户端版本。空值表示
	// 没有声明版本；旧行迁移为空值，即按旧版客户端显示。
	if err := addColumnIfMissing(db, "cache_tokens", "client_version", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	// 客户端自动升级状态只允许固定枚举。旧库加列后空值表示没有失败。
	if err := addColumnIfMissing(db, "cache_tokens", "client_update_status", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	// 票 #161：机密项增加可选环境变量名。原始大小写与用于大小写不敏感
	// 唯一约束的比较值分开保存；空值表示不注入。
	if err := addColumnIfMissing(db, "secrets", "env_name", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "secrets", "env_name_lower", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	// 2026-09-01 SAS 落行(撤销 rev4:69 降级勘误):serve 在 enroll 时算好 6 位
	// SAS 写入本列,批准面(Web UI/CLI)经同一张表读到真值做双屏比对。
	// 落库的仅是 ~20bit 比对码(本就印在人眼屏幕上);priv/kAck/kCreds 仍只在
	// serve 进程内存。旧行迁移为 ''(旧 serve 写的行——批准面按无 SAS 警示处理)。
	if err := addColumnIfMissing(db, "pairing_pending", "sas", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	// Plan 48: host_keys pin metadata — format (blob|fingerprint), source
	// (tofu|forward|manual), forwarding device name. The DEFAULTs back-fill
	// existing rows to exactly their old meaning (every pre-Plan-48 anchor is
	// a TOFU blob), so the sourced/dual-mode vocabulary degrades losslessly.
	// ImportSnapshot additionally normalizes EMPTY snapshot values: ADD COLUMN
	// DEFAULT constrains existing rows, never explicit inserts.
	if err := addColumnIfMissing(db, "host_keys", "pin_format", "TEXT NOT NULL DEFAULT 'blob'"); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "host_keys", "pin_source", "TEXT NOT NULL DEFAULT 'tofu'"); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "host_keys", "pin_device", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	// 指纹锚可以记录算法族，连接时用它约束主机密钥算法。旧锚为空表示算
	// 法未知；完整公钥锚读取时能推导算法，不需要重写旧数据。
	if err := addColumnIfMissing(db, "entry_host_keys", "key_algorithm", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	// Plan 51: servers.revision — the monotonic optimistic-lock token for
	// metadata edits (every UPDATE servers path bumps it; see metadata.go).
	// DEFAULT 0 back-fills legacy rows losslessly ("never written").
	if err := addColumnIfMissing(db, "servers", "revision", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// 规格 #144（票 #145）：projects.profile_id 改为可空。删除 profile 时，
	// 已吊销项目令牌的绑定和已吊销设备码一样只是惰性绑定：置空后随
	// profile 一并退场，不再阻塞删除；未吊销项目令牌仍阻塞。SQLite 无法
	// 原地放宽 NOT NULL，走与 servers.credential_id 相同的受守卫表重建。
	projectsExists, err := tableExists(db, "projects")
	if err != nil {
		return err
	}
	if projectsExists {
		profileIDPresent, err := columnPresent(db, "projects", "profile_id")
		if err != nil {
			return err
		}
		profileNullable := false
		if profileIDPresent {
			if profileNullable, err = columnNullable(db, "projects", "profile_id"); err != nil {
				return err
			}
		}
		if profileIDPresent && !profileNullable {
			if err := rebuildProjectsProfileIDNullable(db); err != nil {
				return err
			}
		}
	}
	// Plan 20 C0: servers.credential_id becomes nullable (credential-less
	// servers — e.g. ssh-config imports of hosts without IdentityFile).
	// SQLite can't relax NOT NULL in place, so this is a guarded table rebuild.
	// serversExists was computed above: on a fresh DB migrate() runs BEFORE
	// initSchema, so the servers table may not exist yet — initSchema creates
	// it already nullable, nothing to rebuild.
	if serversExists {
		nullable, err := columnNullable(db, "servers", "credential_id")
		if err != nil {
			return err
		}
		if !nullable {
			// 触发这次重建的旧库可能早于 location 列；重建的复制语句仍读
			// 该列，先补上空列，升级迁移随后把非空文本并入说明并删列。
			if err := addColumnIfMissing(db, "servers", "location", "TEXT DEFAULT ''"); err != nil {
				return err
			}
			if err := rebuildServersNullable(db); err != nil {
				return err
			}
		}
	}
	// 命令策略(ticket #14): servers.shell_type —— 服务器条目标注的 shell
	// 类型(连接信息的一员,默认 POSIX)。DEFAULT 'posix' 回填存量行为
	// POSIX。必须排在 credential_id 可空化表重建之后:重建的 CREATE 表定义
	// 不含本列,先加列会被随后的重建整表丢弃,下一次 Open 才补回。
	if err := ensureServerShellTypeColumn(db); err != nil {
		return err
	}
	if err := migrateServerSnapshotRevisionTrigger(db); err != nil {
		return err
	}
	if err := migrateNetworkMembershipRegistrationOrder(db); err != nil {
		return err
	}
	// 票 #353：软件清单第 3 版补充设备级采集字段，并让实测条目表接受
	// 「容器」类别。状态表的三列可以原地补充；条目表的外键子表会引用
	// 它，类别约束变化必须固定连接并重建表。
	if err := addColumnIfMissing(db, "software_collection_status", "distro_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "software_collection_status", "distro_version_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumnIfMissing(db, "software_collection_status", "unused_images", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// 票 #354：软件清单状态表补充待装安全更新列（JSON 文本：明细与缓存时
	// 间；空串表示未知）。
	if err := addColumnIfMissing(db, "software_collection_status", "pending_updates", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := migrateSoftwareObservedItemsContainerCategory(db); err != nil {
		return err
	}
	if err := migrateSoftwareDeclarationsContainerCategory(db); err != nil {
		return err
	}
	return nil
}

// migrateSoftwareObservedItemsContainerCategory 把旧版实测条目表重建为可
// 保存「容器」类别的结构。重建期间关闭外部键并固定一个数据库连接，避免
// 删除旧表时级联删除监听端口子表。
func migrateSoftwareObservedItemsContainerCategory(db *sql.DB) error {
	var definition string
	err := db.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='software_observed_items'`,
	).Scan(&definition)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if strings.Contains(definition, `'container'`) {
		return nil
	}

	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		return err
	}
	defer func() { _, _ = conn.ExecContext(ctx, `PRAGMA foreign_keys=ON`) }()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	statements := []string{
		`CREATE TABLE software_observed_items_new (
  id TEXT PRIMARY KEY,
  device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  stable_key TEXT NOT NULL,
  category TEXT NOT NULL CHECK(category IN ('operating_system','service_program','container','container_image','driver_firmware','system_package','unidentified_process')),
  name TEXT NOT NULL,
  name_lower TEXT NOT NULL,
  version TEXT NOT NULL DEFAULT '',
  package_url TEXT NOT NULL DEFAULT '',
  belongs_to TEXT NOT NULL DEFAULT '',
  architecture TEXT NOT NULL DEFAULT '',
  container_tag TEXT NOT NULL DEFAULT '',
  container_digest TEXT NOT NULL DEFAULT '',
  container_running INTEGER NOT NULL DEFAULT 0,
  container_name TEXT NOT NULL DEFAULT '',
  image_pullability TEXT NOT NULL DEFAULT '',
  executable_path TEXT NOT NULL DEFAULT '',
  process_name TEXT NOT NULL DEFAULT '',
  process_id INTEGER NOT NULL DEFAULT 0,
  collected_at INTEGER NOT NULL,
  UNIQUE(device_id, stable_key)
)`,
		`INSERT INTO software_observed_items_new (
  id,device_id,stable_key,category,name,name_lower,version,package_url,belongs_to,
  architecture,container_tag,container_digest,container_running,container_name,
  image_pullability,executable_path,process_name,process_id,collected_at
) SELECT id,device_id,stable_key,category,name,name_lower,version,package_url,
  belongs_to,architecture,container_tag,container_digest,container_running,'','',
  executable_path,process_name,process_id,collected_at FROM software_observed_items`,
		`DROP TABLE software_observed_items`,
		`ALTER TABLE software_observed_items_new RENAME TO software_observed_items`,
		`CREATE INDEX IF NOT EXISTS software_observed_items_device_category
  ON software_observed_items(device_id, category, name_lower, version)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild software observed items: %w", err)
		}
	}
	return tx.Commit()
}

// migrateSoftwareDeclarationsContainerCategory 把旧版声明表重建为可保存
// 「容器」类别的结构。声明端口子表引用声明表，重建时同样固定连接并关闭
// 外部键，避免子表被级联删除。
func migrateSoftwareDeclarationsContainerCategory(db *sql.DB) error {
	var definition string
	err := db.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='software_declarations'`,
	).Scan(&definition)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if strings.Contains(definition, `'container'`) {
		return nil
	}

	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		return err
	}
	defer func() { _, _ = conn.ExecContext(ctx, `PRAGMA foreign_keys=ON`) }()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	statements := []string{
		`CREATE TABLE software_declarations_new (
  id TEXT PRIMARY KEY,
  device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  category TEXT NOT NULL CHECK(category IN ('operating_system','service_program','container','container_image','driver_firmware','system_package','unidentified_process')),
  name TEXT NOT NULL,
  name_lower TEXT NOT NULL,
  version TEXT NOT NULL,
  package_url TEXT NOT NULL DEFAULT '',
  cpe TEXT NOT NULL DEFAULT '',
  belongs_to TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  claimed_observed_key TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active','draft')),
  confirmed_at INTEGER NOT NULL,
  created_source TEXT NOT NULL DEFAULT '',
  last_source TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
)`,
		`INSERT INTO software_declarations_new (
  id,device_id,category,name,name_lower,version,package_url,cpe,belongs_to,note,
  claimed_observed_key,status,confirmed_at,created_source,last_source,created_at,updated_at
) SELECT id,device_id,category,name,name_lower,version,package_url,cpe,belongs_to,note,
  claimed_observed_key,status,confirmed_at,created_source,last_source,created_at,updated_at
  FROM software_declarations`,
		`DROP TABLE software_declarations`,
		`ALTER TABLE software_declarations_new RENAME TO software_declarations`,
		`CREATE INDEX IF NOT EXISTS software_declarations_device_category_name
  ON software_declarations(device_id, category, name_lower, version)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild software declarations: %w", err)
		}
	}
	return tx.Commit()
}

// ensureServerShellTypeColumn 补齐服务器条目标注的 shell 类型列。它必须排
// 在 credential_id 可空化表重建之后，否则重建会丢弃刚补的列。
func ensureServerShellTypeColumn(db *sql.DB) error {
	exists, err := tableExists(db, "servers")
	if err != nil || !exists {
		return err
	}
	rows, err := db.Query(`PRAGMA table_info(servers)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	hasShellType := false
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		switch name {
		case "shell_type":
			hasShellType = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !hasShellType {
		if _, err := db.Exec(`ALTER TABLE servers ADD COLUMN shell_type TEXT NOT NULL DEFAULT 'posix'`); err != nil {
			return err
		}
	}
	return nil
}

// migrateServerSnapshotRevisionTrigger 检查服务器表快照修订号更新触发器
// 是否已经是最新定义；不是的话，先补齐触发器依赖的所属设备引用列，再在
// 同一个事务里替换触发器。最新定义已在位时不写数据库。
func migrateServerSnapshotRevisionTrigger(db *sql.DB) error {
	var definition string
	err := db.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type='trigger' AND name=?`,
		"snapshot_revision_servers_update",
	).Scan(&definition)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		definition = ""
	case err != nil:
		return err
	}
	if snapshotRevisionServerUpdateTriggerIsCurrent(definition) {
		return nil
	}
	exists, err := tableExists(db, "servers")
	if err != nil {
		return err
	}
	if !exists {
		// 全新库还没有服务器条目表；结构初始化稍后会连同条件触发器一起创建。
		return nil
	}
	hasDeviceID, err := serverColumnExists(db, "servers", "device_id")
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if !hasDeviceID {
		if _, err := tx.Exec(`ALTER TABLE servers ADD COLUMN device_id TEXT REFERENCES devices(id)`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DROP TRIGGER IF EXISTS snapshot_revision_servers_update`); err != nil {
		return err
	}
	if _, err := tx.Exec(snapshotRevisionServerUpdateTrigger()); err != nil {
		return err
	}
	return tx.Commit()
}

// snapshotRevisionServerUpdateTriggerIsCurrent 判断数据库里的服务器条目
// 修订号更新触发器是否已经与当前生成函数完全一致。
func snapshotRevisionServerUpdateTriggerIsCurrent(definition string) bool {
	return normalizeServerRevisionTriggerSQL(definition) ==
		normalizeServerRevisionTriggerSQL(snapshotRevisionServerUpdateTrigger())
}

// normalizeServerRevisionTriggerSQL 把结构初始化语句与 SQLite 保存的触发
// 器定义归一到同一形态：忽略空白差异、可选的 IF NOT EXISTS 与结尾分号。
func normalizeServerRevisionTriggerSQL(definition string) string {
	definition = strings.ToUpper(strings.Join(strings.Fields(definition), " "))
	definition = strings.TrimPrefix(definition, "CREATE TRIGGER IF NOT EXISTS ")
	definition = strings.TrimPrefix(definition, "CREATE TRIGGER ")
	return strings.TrimSuffix(definition, ";")
}

// serverColumnExists 判断表里是否已有指定列。
func serverColumnExists(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// columnNullable reports whether table.column exists and lacks the NOT NULL flag.
func columnNullable(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return notnull == 0, nil
		}
	}
	return false, rows.Err()
}

// rebuildServersNullable recreates servers with a nullable credential_id inside
// one transaction (SQLite ALTER-rename dance: create new → copy → drop old →
// rename). The new table is the CURRENT schemaSQL servers definition verbatim
// with two deliberate differences: credential_id loses NOT NULL, and shell_type
// is absent — migrate() re-adds the column (with its DEFAULT back-fill) right
// AFTER this dance, so ordering there is load-bearing.
//
// FK enforcement is disabled for the dance: with foreign_keys ON, DROP TABLE
// servers performs an implicit DELETE FROM servers that would cascade-delete
// profile_servers grant rows (ON DELETE CASCADE). PRAGMA foreign_keys is
// PER-CONNECTION and database/sql pools connections, so the OFF/ON pair and
// the transaction MUST run pinned to ONE connection — otherwise the PRAGMA
// lands on one pooled conn while the tx runs on another and the dance dies on
// (or is cascade-damaged by) FK enforcement. The DSN pragma
// (store.go Open: _pragma=foreign_keys(1)) sets the flag for every NEW
// connection, so only this pinned conn needs the OFF/ON restore.
func rebuildServersNullable(db *sql.DB) error {
	ctx := context.Background()
	conn, err := db.Conn(ctx) // pin ONE pooled conn for the whole dance
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		return err
	}
	// Restore enforcement on the pinned conn no matter how the dance ends
	// (deferred runs after tx.Rollback/commit handling, before conn.Close).
	defer func() { _, _ = conn.ExecContext(ctx, `PRAGMA foreign_keys=ON`) }()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // no-op after Commit
	stmts := []string{
		`CREATE TABLE servers_new (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  host TEXT NOT NULL,
  port INTEGER NOT NULL,
  user TEXT NOT NULL,
  auth_method TEXT NOT NULL,
  credential_id TEXT REFERENCES credentials(id),
  sudo_credential_id TEXT,
  tags TEXT,
  description TEXT DEFAULT '',
  location TEXT DEFAULT '',
  hardware TEXT DEFAULT '',
  services TEXT DEFAULT '',
  role TEXT DEFAULT '',
  caveats TEXT DEFAULT '',
  expose_host INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  revision INTEGER NOT NULL DEFAULT 0
)`,
		`INSERT INTO servers_new (id,name,host,port,user,auth_method,credential_id,sudo_credential_id,tags,description,location,hardware,services,role,caveats,expose_host,created_at,updated_at,revision)
SELECT id,name,host,port,user,auth_method,credential_id,sudo_credential_id,tags,description,location,hardware,services,role,caveats,expose_host,created_at,updated_at,revision FROM servers`,
		`DROP TABLE servers`,
		`ALTER TABLE servers_new RENAME TO servers`,
	}
	for _, s := range stmts {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("rebuild servers: %w", err)
		}
	}
	return tx.Commit()
}

// columnPresent 报告 table.column 是否存在（columnNullable 把「列不存在」
// 与「列存在但不可空」折叠成同一个返回值，重建迁移需要区分两者）。
func columnPresent(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// rebuildProjectsProfileIDNullable 在一个事务里重建 projects 表，唯一变化
// 是 profile_id 去掉 NOT NULL（规格 #144 票 #145：已吊销项目令牌的绑定可
// 置空）。外部键关闭与恢复、连接固定等事项与 rebuildServersNullable 相
// 同：DROP TABLE 的隐式删除在开启外部键时会触发子表级联或约束失败。
func rebuildProjectsProfileIDNullable(db *sql.DB) error {
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		return err
	}
	defer func() { _, _ = conn.ExecContext(ctx, `PRAGMA foreign_keys=ON`) }()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmts := []string{
		`CREATE TABLE projects_new (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  token_hash BLOB NOT NULL,
  token_salt BLOB NOT NULL,
  token_prefix TEXT NOT NULL,
  profile_id TEXT REFERENCES profiles(id),
  status TEXT NOT NULL DEFAULT 'active',
  pair_generated INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
)`,
		`INSERT INTO projects_new (id,name,token_hash,token_salt,token_prefix,profile_id,status,pair_generated,created_at,updated_at)
SELECT id,name,token_hash,token_salt,token_prefix,profile_id,status,pair_generated,created_at,updated_at FROM projects`,
		`DROP TABLE projects`,
		`ALTER TABLE projects_new RENAME TO projects`,
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("rebuild projects: %w", err)
		}
	}
	return tx.Commit()
}

// addColumnIfMissing adds a column to a table iff the table exists and lacks the column
// (idempotent — safe to run every Open). On a fresh DB migrate() runs BEFORE initSchema,
// so the table may not exist yet; in that case skip (initSchema will create it WITH the
// column). Only an existing table missing the column gets ALTERed.
func addColumnIfMissing(db *sql.DB, table, column, decl string) error {
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return err
	}
	defer rows.Close()
	sawAny := false
	for rows.Next() {
		sawAny = true
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil // already present
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !sawAny {
		return nil // table absent (pre-initSchema on fresh DB) — initSchema creates it with the column
	}
	_, err = db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, column, decl))
	return err
}

// tableExists reports whether a table is present in the DB. Used by migrate() to gate
// back-fill UPDATEs that would otherwise error on a fresh DB (where initSchema, which
// runs after migrate(), has not yet created the table).
func tableExists(db *sql.DB, table string) (bool, error) {
	var tmp int
	err := db.QueryRow(`SELECT 1 FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&tmp)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS credentials (
  id TEXT PRIMARY KEY,
  type TEXT NOT NULL,
  secret_blob BLOB NOT NULL,
  passphrase_blob BLOB,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sites (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  name_lower TEXT NOT NULL,
  -- parent_id 不声明外部键：全量快照按标识符顺序恢复地点，下级可能先
  -- 于上级写入；完整性由写入事务的上级解析与删除守卫保证。
  parent_id TEXT,
  note TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS networks (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  name_lower TEXT NOT NULL UNIQUE,
  type TEXT NOT NULL CHECK(type IN ('physical','virtual')),
  site_id TEXT REFERENCES sites(id),
  note TEXT NOT NULL DEFAULT '',
  cidr TEXT NOT NULL DEFAULT '',
  bandwidth_mbps INTEGER NOT NULL DEFAULT 0,
  metered INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  CHECK ((type='physical' AND site_id IS NOT NULL) OR (type='virtual' AND site_id IS NULL))
);
CREATE TABLE IF NOT EXISTS devices (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  name_lower TEXT NOT NULL UNIQUE,
  note TEXT NOT NULL DEFAULT '',
  site_id TEXT REFERENCES sites(id),
  client_token_id TEXT UNIQUE,
  client_name TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS network_memberships (
  device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  network_id TEXT NOT NULL REFERENCES networks(id) ON DELETE CASCADE,
  address TEXT NOT NULL,
  address_lower TEXT NOT NULL,
  registration_order INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (device_id, network_id),
  UNIQUE (network_id, address_lower)
);
CREATE TABLE IF NOT EXISTS network_links (
  from_network_id TEXT NOT NULL REFERENCES networks(id) ON DELETE CASCADE,
  to_network_id TEXT NOT NULL REFERENCES networks(id) ON DELETE CASCADE,
  note TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (from_network_id, to_network_id)
);
CREATE TRIGGER IF NOT EXISTS network_links_target_type_guard
BEFORE UPDATE OF type ON networks
FOR EACH ROW WHEN
  OLD.type='physical' AND NEW.type='virtual' AND
  EXISTS(SELECT 1 FROM network_links WHERE to_network_id=OLD.id)
BEGIN
  SELECT RAISE(ABORT, '物理局域网已是互通的局域网目标，不能改成虚拟局域网');
END;
CREATE TABLE IF NOT EXISTS servers (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  host TEXT NOT NULL,
  port INTEGER NOT NULL,
  user TEXT NOT NULL,
  auth_method TEXT NOT NULL,
  credential_id TEXT REFERENCES credentials(id),
  sudo_credential_id TEXT,
  shell_type TEXT NOT NULL DEFAULT 'posix',
  tags TEXT,
  description TEXT DEFAULT '',
  hardware TEXT DEFAULT '',
  services TEXT DEFAULT '',
  role TEXT DEFAULT '',
  caveats TEXT DEFAULT '',
  expose_host INTEGER NOT NULL DEFAULT 0,
  device_id TEXT REFERENCES devices(id),
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  revision INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS profiles (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS profile_servers (
  profile_id TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
  server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
  PRIMARY KEY (profile_id, server_id)
);
CREATE TABLE IF NOT EXISTS projects (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  token_hash BLOB NOT NULL,
  token_salt BLOB NOT NULL,
  token_prefix TEXT NOT NULL,
  profile_id TEXT REFERENCES profiles(id),
  status TEXT NOT NULL DEFAULT 'active',
  pair_generated INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS cache_tokens (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  token_hash BLOB NOT NULL,
  token_salt BLOB NOT NULL,
  token_prefix TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'active',
  profile_id TEXT REFERENCES profiles(id),
  client_version TEXT NOT NULL DEFAULT '',
  client_update_status TEXT NOT NULL DEFAULT '',
  last_pull_at INTEGER,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS audit_log (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  ts INTEGER NOT NULL,
  project_id TEXT,
  server_id TEXT,
  action TEXT NOT NULL,
  command TEXT,
  sudo INTEGER NOT NULL DEFAULT 0,
  status TEXT,
  exit_code INTEGER,
  duration_ms INTEGER,
  source TEXT,
  source_ip TEXT,
  injected_environment_names TEXT,
  injected_share_names TEXT
);
CREATE TABLE IF NOT EXISTS web_admin_auth (
  singleton INTEGER PRIMARY KEY CHECK(singleton=1),
  password_hash TEXT NOT NULL,
  session_generation INTEGER NOT NULL,
  login_state TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS host_keys (
  host_port TEXT PRIMARY KEY,
  key_blob BLOB NOT NULL,
  created_at INTEGER NOT NULL,
  pin_format TEXT NOT NULL DEFAULT 'blob',
  pin_source TEXT NOT NULL DEFAULT 'tofu',
  pin_device TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS entry_host_keys (
  server_id TEXT PRIMARY KEY REFERENCES servers(id),
  key_blob BLOB NOT NULL,
  created_at INTEGER NOT NULL,
  pin_format TEXT NOT NULL DEFAULT 'blob',
  pin_source TEXT NOT NULL DEFAULT 'tofu',
  pin_device TEXT NOT NULL DEFAULT '',
  handshake_addr TEXT NOT NULL DEFAULT '',
  key_algorithm TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS secrets (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  name_lower TEXT NOT NULL UNIQUE,
  note TEXT NOT NULL DEFAULT '',
  env_name TEXT NOT NULL DEFAULT '',
  env_name_lower TEXT NOT NULL DEFAULT '',
  value_blob BLOB NOT NULL,
  previous_value_blob BLOB,
  value_version INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL,
  value_updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS secrets_env_name_lower_unique
  ON secrets(env_name_lower) WHERE env_name_lower <> '';
CREATE TABLE IF NOT EXISTS secret_server_allow (
  secret_id TEXT NOT NULL REFERENCES secrets(id) ON DELETE CASCADE,
  server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
  PRIMARY KEY (secret_id, server_id)
);
CREATE TABLE IF NOT EXISTS secret_delivery_records (
  id TEXT PRIMARY KEY,
  server_id TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
  path TEXT NOT NULL,
  path_key TEXT NOT NULL,
  template BLOB NOT NULL,
  file_sha256 TEXT NOT NULL,
  written_at INTEGER NOT NULL,
  initiating_device_name TEXT NOT NULL,
  initiating_instance_name TEXT NOT NULL,
  recorded_at INTEGER NOT NULL,
  UNIQUE (server_id, path_key)
);
CREATE TABLE IF NOT EXISTS secret_delivery_record_secrets (
  record_id TEXT NOT NULL REFERENCES secret_delivery_records(id) ON DELETE CASCADE,
  secret_id TEXT NOT NULL,
  secret_name TEXT NOT NULL,
  value_version INTEGER NOT NULL CHECK(value_version > 0),
  PRIMARY KEY (record_id, secret_id)
);
CREATE TABLE IF NOT EXISTS shared_storages (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  name_lower TEXT NOT NULL UNIQUE,
  device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  mount_user TEXT NOT NULL,
  password_secret_id TEXT NOT NULL REFERENCES secrets(id),
  drive TEXT NOT NULL UNIQUE,
  note TEXT NOT NULL DEFAULT '',
  directories TEXT NOT NULL DEFAULT '[]',
  version INTEGER NOT NULL DEFAULT 1 CHECK(version > 0),
  change_note TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TRIGGER IF NOT EXISTS shared_storage_version_secret_value
AFTER UPDATE OF value_version ON secrets
FOR EACH ROW WHEN OLD.value_version IS NOT NEW.value_version
BEGIN
  UPDATE shared_storages
     SET version=version+1, change_note='', updated_at=NEW.value_updated_at
   WHERE password_secret_id=OLD.id;
END;
CREATE TRIGGER IF NOT EXISTS shared_storage_version_member_add
AFTER INSERT ON network_memberships
BEGIN
  UPDATE shared_storages
     SET version=version+1, change_note='', updated_at=NEW.updated_at
   WHERE device_id=NEW.device_id;
END;
CREATE TRIGGER IF NOT EXISTS shared_storage_version_member_edit
AFTER UPDATE ON network_memberships
FOR EACH ROW WHEN
  OLD.device_id IS NOT NEW.device_id OR OLD.network_id IS NOT NEW.network_id OR
  OLD.address IS NOT NEW.address OR OLD.address_lower IS NOT NEW.address_lower
BEGIN
  UPDATE shared_storages
     SET version=version+1, change_note='', updated_at=NEW.updated_at
   WHERE device_id IN (OLD.device_id, NEW.device_id);
END;
CREATE TRIGGER IF NOT EXISTS shared_storage_version_member_remove
AFTER DELETE ON network_memberships
BEGIN
  UPDATE shared_storages
     SET version=version+1, change_note='', updated_at=OLD.updated_at
   WHERE device_id=OLD.device_id;
END;
CREATE TRIGGER IF NOT EXISTS shared_storage_version_secret_allow_add
AFTER INSERT ON secret_server_allow
BEGIN
  UPDATE shared_storages
     SET version=version+1, change_note='',
         updated_at=CAST(strftime('%s','now') AS INTEGER)
   WHERE password_secret_id=NEW.secret_id;
END;
CREATE TRIGGER IF NOT EXISTS shared_storage_version_secret_allow_remove
AFTER DELETE ON secret_server_allow
BEGIN
  UPDATE shared_storages
     SET version=version+1, change_note='',
         updated_at=CAST(strftime('%s','now') AS INTEGER)
   WHERE password_secret_id=OLD.secret_id;
END;
CREATE TABLE IF NOT EXISTS forward_bind_hosts (
  ip         TEXT PRIMARY KEY,
  created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS tunnel_orders (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  tunnel_id  TEXT,
  project_id TEXT,
  created_by TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  applied_at INTEGER,
  outcome    TEXT,
  CHECK ((tunnel_id IS NULL) <> (project_id IS NULL))
);
CREATE TABLE IF NOT EXISTS tunnel_registry (
  tunnel_id    TEXT PRIMARY KEY,
  project_id   TEXT NOT NULL,
  server_id    TEXT NOT NULL,
  remote       TEXT NOT NULL,
  local_addr   TEXT NOT NULL,
  listen_host  TEXT NOT NULL,
  opened_at    INTEGER NOT NULL,
  last_renewed INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS settings (
  key        TEXT PRIMARY KEY,
  value      TEXT NOT NULL,
  updated_at INTEGER
);
CREATE TABLE IF NOT EXISTS serve_runtime (
  singleton INTEGER PRIMARY KEY CHECK(singleton=1),
  last_program_version TEXT NOT NULL DEFAULT ''
);
INSERT OR IGNORE INTO serve_runtime(singleton, last_program_version) VALUES (1, '');
CREATE TABLE IF NOT EXISTS policy_rules (
  id            TEXT PRIMARY KEY,
  shells        TEXT NOT NULL DEFAULT '[]',
  commands      TEXT NOT NULL DEFAULT '[]',
  args          TEXT NOT NULL DEFAULT '[]',
  path_category TEXT NOT NULL DEFAULT '',
  regex         TEXT NOT NULL DEFAULT '',
  disposition   TEXT NOT NULL,
  explanation   TEXT NOT NULL DEFAULT '',
  alternative   TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS policy_disabled_defaults (
  rule_id    TEXT PRIMARY KEY,
  created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS pairing_pending (
  id BLOB PRIMARY KEY, name TEXT NOT NULL, target_url TEXT NOT NULL,
  client_pub BLOB NOT NULL, cnonce BLOB NOT NULL, server_pub BLOB, snonce BLOB, sig BLOB,
  profile_hint TEXT NOT NULL DEFAULT '', replace_inactive INTEGER NOT NULL DEFAULT 0,
  state TEXT NOT NULL DEFAULT 'pending', profile TEXT NOT NULL DEFAULT '', source_ip TEXT NOT NULL DEFAULT '',
  enroll_deadline INTEGER NOT NULL, approved_deadline INTEGER NOT NULL DEFAULT 0,
  delivered_sealed BLOB, replay_count INTEGER NOT NULL DEFAULT 0,
  sas TEXT NOT NULL DEFAULT ''
);
`
