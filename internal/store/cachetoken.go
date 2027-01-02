package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"ssh-manager-mcp/internal/instname"
	"ssh-manager-mcp/internal/models"
)

// AddCacheToken creates a device-authorization code for offline-cache pulls, bound
// to profileID (Plan 39: /snapshot serves only that profile's authorized servers
// + their credentials), returning its id and the ONE-TIME plaintext token.
// Mirrors AddProject's token model but is disjoint from project tokens and never
// carried in a Snapshot. The plaintext is shown only here — store only the hash,
// exactly like project tokens. profileID must reference an existing profile (the
// store API cannot mint unbound codes; unbound exists only via legacy-DB migration).
//
// Same-name REVOKED rows are reclaimed first (in the same tx) so a device name can be re-issued
// after a revoke: Lazy soft-delete otherwise keeps the row and UNIQUE(name) blocks the INSERT.
// Active same-name rows are deliberately left untouched so a duplicate-active INSERT still fails
// UNIQUE (guards against accidentally issuing two active codes for one device).
//
// The whole body runs as ONE transaction via addCacheTokenTx (Plan 42 T4 extraction):
// the public signature is the single-tx wrapper, behavior-identical.
func (s *Store) AddCacheToken(name, profileID string) (string, string, error) {
	if s.readOnly {
		return "", "", ErrReadOnly
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback() // no-op after Commit
	id, token, err := addCacheTokenTx(tx, name, profileID)
	if err != nil {
		return "", "", err
	}
	if err := tx.Commit(); err != nil {
		return "", "", err
	}
	return id, token, nil
}

// addCacheTokenTx is the transaction-parameterized form of AddCacheToken: the
// identical validation (profile binding, Plan 40 name discipline) + revoke-reclaim +
// casefold-variant reservation + INSERT, running on the CALLER's tx so
// MintPairingCredentials can fold code minting into the finish transaction
// (Plan 42 §3.3-6 step ③).
func addCacheTokenTx(tx *sql.Tx, name, profileID string) (string, string, error) {
	if profileID == "" {
		return "", "", errors.New("device code requires a profile binding (profileID is empty)")
	}
	if err := requireProfile(tx, profileID); err != nil {
		return "", "", err
	}
	if verr := instname.Valid(name); verr != nil {
		return "", "", verr
	}
	token, err := GenerateToken()
	if err != nil {
		return "", "", err
	}
	salt := newSalt()
	hash := HashToken([]byte(token), salt)
	id := newID()
	ts := now()
	// Reclaim any same-name revoked rows so the name is free for re-issue. Active rows are
	// left in place — a duplicate-active INSERT must still hit UNIQUE.
	if _, err := tx.Exec(
		`DELETE FROM cache_tokens WHERE name=? AND status=?`,
		name, string(models.CacheTokenRevoked),
	); err != nil {
		return "", "", err
	}
	// Plan 40 §2.1: casefold variants of a device name are reserved for the
	// name's LIFETIME (revoked rows included) — a re-issued variant would collide
	// with the residual instance dir / per-instance DEK on the client. The exact
	// same-name revoked rows were just reclaimed above, so any remaining
	// lower(name) match is a true variant. In-tx = the cross-process double-open
	// backstop (MaxOpenConns(1) already serializes in-process).
	var variants int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM cache_tokens WHERE lower(name)=lower(?) AND name<>?`, name, name).Scan(&variants); err != nil {
		return "", "", err
	}
	if variants > 0 {
		return "", "", fmt.Errorf("device name %q collides case-insensitively with an existing or revoked device name — variants of a name are reserved for its lifetime; pick a different name", name)
	}
	if _, err := tx.Exec(
		`INSERT INTO cache_tokens (id,name,token_hash,token_salt,token_prefix,status,profile_id,created_at,updated_at)
		 VALUES (?,?,?,?,?,?,?,?,?)`,
		id, name, hash, salt, tokenPrefix(token), string(models.CacheTokenActive), profileID, ts, ts,
	); err != nil {
		return "", "", err
	}
	return id, token, nil
}

// BindCacheToken re-binds an ACTIVE device code to profileID (Plan 39's legacy
// repair path: pre-Plan-39 rows migrate as unbound/NULL and their pulls are
// refused with 403 until bound). Unknown device name or unknown profile errors.
func (s *Store) BindCacheToken(name, profileID string) error {
	if s.readOnly {
		return ErrReadOnly
	}
	if err := requireProfile(s.db, profileID); err != nil {
		return err
	}
	if verr := instname.Valid(name); verr != nil {
		return verr
	}
	var variants int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM cache_tokens WHERE lower(name)=lower(?) AND name<>?`, name, name).Scan(&variants); err != nil {
		return err
	}
	if variants > 0 {
		return fmt.Errorf("device name %q collides case-insensitively with another device name", name)
	}
	res, err := s.db.Exec(
		`UPDATE cache_tokens SET profile_id=?, updated_at=? WHERE name=? AND status=?`,
		profileID, now(), name, string(models.CacheTokenActive),
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("active cache token %q not found", name)
	}
	return nil
}

// GetCacheToken resolves a device code row by id (owner-facing fields only — never
// the hash). Mirrors GetProject: the serve layer re-queries the binding after auth
// hands it only the token id (TokenInfo.UserID). Returns (nil, nil) when absent.
func (s *Store) GetCacheToken(id string) (*models.CacheToken, error) {
	var (
		ct       models.CacheToken
		status   string
		lastPull sql.NullInt64
		created  int64
		updated  int64
	)
	err := s.db.QueryRow(
		`SELECT id,name,token_prefix,status,COALESCE(profile_id,''),COALESCE(client_version,''),COALESCE(client_update_status,''),last_pull_at,created_at,updated_at
		 FROM cache_tokens WHERE id=?`, id,
	).Scan(&ct.ID, &ct.Name, &ct.TokenPrefix, &status, &ct.ProfileID, &ct.ClientVersion, &ct.UpdateStatus, &lastPull, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ct.Status = models.CacheTokenStatus(status)
	if lastPull.Valid {
		ct.LastPullAt = time.Unix(lastPull.Int64, 0)
	}
	ct.CreatedAt = time.Unix(created, 0)
	ct.UpdatedAt = time.Unix(updated, 0)
	return &ct, nil
}

// DeviceIDForCacheToken returns the topology device identifier associated with
// an active device code. An empty identifier means the owner has not yet
// associated this client instance with a device.
func (s *Store) DeviceIDForCacheToken(id string) (string, error) {
	var deviceID sql.NullString
	err := s.db.QueryRow(`
		SELECT devices.id
		FROM devices
		JOIN cache_tokens ON cache_tokens.id=devices.client_token_id
		WHERE devices.client_token_id=? AND cache_tokens.status='active'`,
		id,
	).Scan(&deviceID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return deviceID.String, nil
}

// VerifyCacheToken returns the active cache token matching the plaintext, or (nil, nil) if none.
// Only status='active' admits — a revoked device code is rejected even with the correct secret
// (Lazy: takes effect on the next /snapshot fetch). Prefiltered by token_prefix so Argon2id
// (64 MiB) only runs on true candidates, mirroring VerifyToken.
func (s *Store) VerifyCacheToken(token string) (*models.CacheToken, error) {
	prefix := tokenPrefix(token)
	rows, err := s.db.Query(
		`SELECT id,name,token_hash,token_salt,token_prefix,status,COALESCE(profile_id,''),COALESCE(client_version,''),COALESCE(client_update_status,''),last_pull_at FROM cache_tokens WHERE token_prefix=? AND status='active'`,
		prefix,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			ct       models.CacheToken
			hash     []byte
			salt     []byte
			status   string
			lastPull sql.NullInt64
		)
		if err := rows.Scan(&ct.ID, &ct.Name, &hash, &salt, &ct.TokenPrefix, &status, &ct.ProfileID, &ct.ClientVersion, &ct.UpdateStatus, &lastPull); err != nil {
			return nil, err
		}
		if verifyTokenHash([]byte(token), salt, hash) {
			ct.Status = models.CacheTokenStatus(status)
			if lastPull.Valid {
				ct.LastPullAt = time.Unix(lastPull.Int64, 0)
			}
			return &ct, nil
		}
	}
	return nil, rows.Err()
}

// ListCacheTokens returns every device code (owner-facing fields only — never the hash).
func (s *Store) ListCacheTokens() ([]*models.CacheToken, error) {
	rows, err := s.db.Query(`SELECT id,name,token_prefix,status,COALESCE(profile_id,''),COALESCE(client_version,''),COALESCE(client_update_status,''),last_pull_at,created_at,updated_at FROM cache_tokens ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.CacheToken
	for rows.Next() {
		var (
			ct       models.CacheToken
			status   string
			lastPull sql.NullInt64
			created  int64
			updated  int64
		)
		if err := rows.Scan(&ct.ID, &ct.Name, &ct.TokenPrefix, &status, &ct.ProfileID, &ct.ClientVersion, &ct.UpdateStatus, &lastPull, &created, &updated); err != nil {
			return nil, err
		}
		ct.Status = models.CacheTokenStatus(status)
		if lastPull.Valid {
			ct.LastPullAt = time.Unix(lastPull.Int64, 0)
		}
		ct.CreatedAt = time.Unix(created, 0)
		ct.UpdatedAt = time.Unix(updated, 0)
		out = append(out, &ct)
	}
	return out, rows.Err()
}

// RevokeCacheToken permanently revokes a device code by name (Lazy: next /snapshot fetch rejected).
// Errors if the name is absent.
func (s *Store) RevokeCacheToken(name string) error {
	if s.readOnly {
		return ErrReadOnly
	}
	res, err := s.db.Exec(`UPDATE cache_tokens SET status=?, updated_at=? WHERE name=?`, string(models.CacheTokenRevoked), now(), name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("cache token %q not found", name)
	}
	return nil
}

// revokeCacheTokenTx is the transaction-parameterized form of RevokeCacheToken for
// in-transaction callers (MintPairingCredentials' auto-revoke rides the finish tx —
// Plan 42 §3.3-6): identical semantics, error when the name has no row.
func revokeCacheTokenTx(tx *sql.Tx, name string) error {
	res, err := tx.Exec(`UPDATE cache_tokens SET status=?, updated_at=? WHERE name=?`, string(models.CacheTokenRevoked), now(), name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("cache token %q not found", name)
	}
	return nil
}

// TouchCacheToken 记录一次成功拉取:更新 last_pull_at,把 client_version
// 设置为这次声明的客户端版本,并记录固定枚举的自动升级状态;未声明时传入空值,
// 因此降级后的下一次拉取会覆盖旧值。updateStatus 非空时必须是合法枚举。
// updated_at 表示登记本身被修改的时间,拉取不修改它。设备码不存在时返回错误。
func (s *Store) TouchCacheToken(id, clientVersion, updateStatus string) error {
	if s.readOnly {
		return ErrReadOnly
	}
	if updateStatus != "" && !validCacheTokenUpdateStatus(updateStatus) {
		return fmt.Errorf("invalid client update status %q", updateStatus)
	}
	res, err := s.db.Exec(
		`UPDATE cache_tokens SET last_pull_at=?, client_version=?, client_update_status=? WHERE id=?`,
		now(), clientVersion, updateStatus, id,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("cache token id %q not found", id)
	}
	return nil
}

// RecordCacheTokenProbe 记录修订号接口返回的客户端版本与自动升级状态。
// 它不更新 last_pull_at，也不更新 updated_at（拉取与探测都不是修改登记）；
// 只有客户端版本或合法状态变化时才写库。客户端版本为空表示旧客户端，
// 此时保持旧值，维持旧客户端行为不变。
func (s *Store) RecordCacheTokenProbe(id, clientVersion, updateStatus string) error {
	if s.readOnly {
		return ErrReadOnly
	}
	var oldVersion, oldStatus string
	err := s.db.QueryRow(
		`SELECT COALESCE(client_version,''),COALESCE(client_update_status,'') FROM cache_tokens WHERE id=?`, id,
	).Scan(&oldVersion, &oldStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("cache token id %q not found", id)
	}
	if err != nil {
		return err
	}
	if updateStatus != "" && !validCacheTokenUpdateStatus(updateStatus) {
		updateStatus = oldStatus
	}
	if clientVersion == "" || (clientVersion == oldVersion && updateStatus == oldStatus) {
		return nil
	}
	_, err = s.db.Exec(
		`UPDATE cache_tokens SET client_version=?, client_update_status=? WHERE id=?`,
		clientVersion, updateStatus, id,
	)
	return err
}

func validCacheTokenUpdateStatus(status string) bool {
	switch status {
	case "no_permission", "download_failed", "verify_failed", "selftest_failed", "replace_failed":
		return true
	default:
		return false
	}
}

// RevokedCacheTokenNameByPrefix reports the name of the most-recently-updated
// REVOKED cache token whose token_prefix matches (Plan 34 rev4 §1: the /snapshot
// 401 reason is observability-only — prefix collisions can mislabel unknown as
// revoked, which is accepted; the client never branches on the reason).
func (s *Store) RevokedCacheTokenNameByPrefix(prefix string) (string, bool, error) {
	var name string
	err := s.db.QueryRow(
		`SELECT name FROM cache_tokens WHERE token_prefix=? AND status=? ORDER BY updated_at DESC LIMIT 1`,
		prefix, string(models.CacheTokenRevoked),
	).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return name, true, nil
}

// ScanCacheTokenNameAnomalies checks every ACTIVE device-code row for Plan-40
// name discipline violations: whitelist-invalid names (free-text era legacy)
// and casefold collisions between two active rows. Revoked rows are excluded —
// revoke is the repair path. Empty slice = clean.
func (s *Store) ScanCacheTokenNameAnomalies() ([]string, error) {
	rows, err := s.db.Query(`SELECT name FROM cache_tokens WHERE status='active' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var anomalies []string
	seen := map[string]string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if verr := instname.Valid(name); verr != nil {
			anomalies = append(anomalies, fmt.Sprintf("invalid device name %q (%v) — revoke and re-add with a valid name", name, verr))
			continue
		}
		f := instname.Fold(name)
		if prev, ok := seen[f]; ok {
			anomalies = append(anomalies, fmt.Sprintf("case-insensitive collision %q vs %q — revoke one and re-add under a distinct name", prev, name))
			continue
		}
		seen[f] = name
	}
	return anomalies, rows.Err()
}
