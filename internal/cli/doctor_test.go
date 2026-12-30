package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"ssh-manager-mcp/internal/mcpserver"
	"ssh-manager-mcp/internal/models"
	"ssh-manager-mcp/internal/roles"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/updater"
)

// withDoctorDirs isolates every filesystem/env location doctor READS —
// withClearDirs discipline (the dev machine REALLY runs sshmgr, so an
// unpinned check would inspect the operator's live vault). It adds the two
// cache-credential seams (SSHMGR_CACHE_URL / SSHMGR_CACHE_TOKEN) that clear
// never touched but doctor's env check enumerates, and — since T4 — pins the
// three serve-cert seams INTO the temp vault dir (not ""): "" falls back to
// the REAL vault dir, and the dev machine may genuinely have a serve cert
// there; the serve-cert check would read it.
func withDoctorDirs(t *testing.T) (vaultDir, userDir string) {
	t.Helper()
	vaultRoot := t.TempDir()
	vaultDir = filepath.Join(vaultRoot, "ssh-manager")
	userDir = t.TempDir()
	if err := os.MkdirAll(vaultDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSHMGR_VAULT_ROOT", vaultRoot)
	t.Setenv("SSHMGR_STORE", filepath.Join(vaultDir, "store.db"))
	t.Setenv("SSHMGR_FILEKEY_PATH", filepath.Join(vaultDir, "master.key.plain"))
	t.Setenv("SSHMGR_MASTERKEY_HEX", "")
	t.Setenv("SSHMGR_CACHE_DIR", "")
	t.Setenv("SSHMGR_CACHE_DEK", filepath.Join(vaultDir, "cache-dek.key"))
	t.Setenv("SSHMGR_SERVE_LOG", filepath.Join(vaultDir, "serve.log"))
	t.Setenv("SSHMGR_SERVE_CERT", filepath.Join(vaultDir, "serve-cert.pem"))
	t.Setenv("SSHMGR_SERVE_KEY", filepath.Join(vaultDir, "serve-key.pem"))
	t.Setenv("SSHMGR_SERVE_MARKER", filepath.Join(vaultDir, ".serve-cert-initialized"))
	t.Setenv("SSHMGR_CACHE_URL", "")
	t.Setenv("SSHMGR_CACHE_TOKEN", "")
	t.Setenv("APPDATA", userDir) // os.UserConfigDir on Windows
	t.Setenv("XDG_CONFIG_HOME", userDir)
	t.Setenv("SSHMGR_CONFIG_ROOT", userDir)
	return vaultDir, userDir
}

// driveDoctor runs `doctor` through cobra with captured output — driveClear's
// out-buffer pattern (Plan 27 T1).
func driveDoctor(t *testing.T) (string, error) {
	t.Helper()
	root := NewRootCmd()
	out := &bytes.Buffer{}
	root.SetOut(out)
	root.SetErr(out)
	root.SetArgs([]string{"doctor"})
	err := root.Execute()
	return out.String(), err
}

// TestDoctorExitCodes pins the three-state exit-code convention:
// nil → 0 (no FAIL; WARN never changes the code), errDoctorFindings → 1
// (≥1 FAIL), anything else → 2 (doctor internal error).
func TestDoctorExitCodes(t *testing.T) {
	// Pin the SCM seam for every leg: serve-svc must not query the host's
	// real service manager (T4). "Running" → a clean PASS row.
	stubServeServiceState(t, "Running")
	// State 1 — fresh machine: role.json missing is INFO (points at the
	// wizard), NOT a FAIL; no FAIL anywhere → runDoctor returns nil.
	withDoctorDirs(t)
	out, err := driveDoctor(t)
	if err != nil {
		t.Fatalf("fresh machine must have no FAIL (exit 0), got: %v\n%s", err, out)
	}
	for _, want := range []string{
		"sshmgr doctor (", // header carries buildinfo.Version
		"no role.json — fresh machine, run the initialization wizard (`sshmgr ui`)",
		"overall: 0 WARN, 0 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "fix:") {
		t.Fatalf("no fix lines expected without WARN/FAIL:\n%s", out)
	}

	// State 2 — a FAIL finding (corrupt role.json: the role check's FAIL
	// branch) → errDoctorFindings, rendered with a fix line and counted.
	vd, _ := withDoctorDirs(t)
	if err := os.WriteFile(filepath.Join(vd, "role.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = driveDoctor(t)
	if !errors.Is(err, errDoctorFindings) {
		t.Fatalf("≥1 FAIL must return errDoctorFindings, got: %v\n%s", err, out)
	}
	for _, want := range []string{
		"role:  FAIL",
		"fix:",
		"overall: 0 WARN, 1 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// State 3 — the wiring: findings (wrapped included) keep errors.Is AND
	// pin exit 1 via ExitCodeFor; a plain error maps to the generic 1.
	if !errors.Is(err, errDoctorFindings) {
		t.Fatalf("corrupt role leg must still return findings, got: %v", err)
	}
	if got := ExitCodeFor(err); got != 1 {
		t.Fatalf("findings must map to exit 1, got %d", got)
	}
	if got := ExitCodeFor(errors.New("boom")); got != 1 {
		t.Fatalf("plain error must map to generic 1, got %d", got)
	}
}

// TestDoctorEnvSeamsReported pins the env check's security contract: set
// seams are reported BY NAME ONLY (values may be keys/tokens), and the dev
// affordance SSHMGR_MASTERKEY_HEX is a WARN with remediation — never a FAIL.
func TestDoctorEnvSeamsReported(t *testing.T) {
	stubServeServiceState(t, "Running") // T4: serve-svc must not query the host SCM
	vd, _ := withDoctorDirs(t)
	t.Setenv("SSHMGR_MASTERKEY_HEX", strings.Repeat("41", 32))
	out, err := driveDoctor(t)
	if err != nil {
		t.Fatalf("WARN must not change the exit code, got: %v\n%s", err, out)
	}
	if !strings.Contains(out, "SSHMGR_MASTERKEY_HEX is set") {
		t.Fatalf("dev-affordance env must be flagged:\n%s", out)
	}
	if !strings.Contains(out, "dev/test affordance") {
		t.Fatalf("the affordance warning text must be present:\n%s", out)
	}
	// Values NEVER reach the output — neither the hex key itself...
	if strings.Contains(out, strings.Repeat("41", 32)) {
		t.Fatalf("SSHMGR_MASTERKEY_HEX VALUE leaked into the report:\n%s", out)
	}
	// ...nor any other seam's value (withDoctorDirs points SSHMGR_STORE at a
	// temp path; only the NAME may appear).
	if strings.Contains(out, filepath.Join(vd, "store.db")) {
		t.Fatalf("SSHMGR_STORE VALUE leaked into the report:\n%s", out)
	}
	for _, name := range []string{"SSHMGR_STORE", "SSHMGR_FILEKEY_PATH", "SSHMGR_CACHE_DEK", "SSHMGR_SERVE_LOG"} {
		if !strings.Contains(out, name) {
			t.Fatalf("set seam %s must be listed by name:\n%s", name, out)
		}
	}
	if !strings.Contains(out, "overall: 1 WARN, 0 FAIL") {
		t.Fatalf("masterkey WARN must be the only WARN:\n%s", out)
	}
}

// TestDoctorReportsVaultDirAndPathSeams pins the two fixes the task calls out:
// the path-changing SSHMGR_VAULT_ROOT / SSHMGR_CONFIG_ROOT variables must be
// listed, and the report must show the resolved vault directory with its level.
func TestDoctorReportsVaultDirAndPathSeams(t *testing.T) {
	stubServeServiceState(t, "Running")
	vd, _ := withDoctorDirs(t)
	out, err := driveDoctor(t)
	if err != nil {
		t.Fatalf("a resolvable vault location must not FAIL: %v\n%s", err, out)
	}
	for _, name := range []string{"SSHMGR_VAULT_ROOT", "SSHMGR_CONFIG_ROOT"} {
		if !strings.Contains(out, name) {
			t.Fatalf("path seam %s must be listed by name:\n%s", name, out)
		}
	}
	if !strings.Contains(out, "vault-dir:  PASS") {
		t.Fatalf("the vault location row must be present:\n%s", out)
	}
	if !strings.Contains(out, "vault dir: "+vd+" (system-level)") {
		t.Fatalf("the resolved vault directory and its level must be shown:\n%s", out)
	}
}

// TestDoctorRoleStates pins the role check's remaining states: incomplete
// wizard → WARN, completed role → PASS with the role value in Detail, and
// dual-location role.json residue → WARN. The vault is seeded up front so the
// T2 structural checks stay quiet — this test isolates the ROLE row (a
// server-role machine without store.db is a T2 FAIL by design, tested in
// TestDoctorVaultStructural).
func TestDoctorRoleStates(t *testing.T) {
	stubServeServiceState(t, "Running") // T4: serve-svc must not query the host SCM
	// Incomplete wizard: role.json saved with setup_complete=false.
	vd, _ := withDoctorDirs(t)
	seedDoctorVault(t, vd)
	if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: false}); err != nil {
		t.Fatal(err)
	}
	out, err := driveDoctor(t)
	if err != nil {
		t.Fatalf("WARN must not FAIL: %v\n%s", err, out)
	}
	if !strings.Contains(out, "wizard incomplete") || !strings.Contains(out, "role=server") {
		t.Fatalf("incomplete wizard must WARN with the role value in Detail:\n%s", out)
	}
	if !strings.Contains(out, "overall: 1 WARN, 0 FAIL") {
		t.Fatalf("expected exactly the role WARN:\n%s", out)
	}

	// Completed role → PASS with the role value in Detail.
	if err := roles.Save(roles.State{Role: roles.RoleStandalone, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("complete role must not FAIL: %v\n%s", err, out)
	}
	if !strings.Contains(out, "role:  PASS") || !strings.Contains(out, "role=standalone") {
		t.Fatalf("complete role must PASS with the role value in Detail:\n%s", out)
	}
	if !strings.Contains(out, "overall: 0 WARN, 0 FAIL") {
		t.Fatalf("healthy role must contribute no WARN:\n%s", out)
	}

	// Dual-location residue: BOTH role.json locations present → WARN.
	if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: true}); err != nil {
		t.Fatal(err) // vault-dir role.json
	}
	if err := roles.Save(roles.State{Role: roles.RoleClient, SetupComplete: true}); err != nil {
		t.Fatal(err) // user-config role.json — vault one stays on disk
	}
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("dual-role residue must not FAIL: %v\n%s", err, out)
	}
	if !strings.Contains(out, "dual-role residue") {
		t.Fatalf("both role.json locations present must WARN:\n%s", out)
	}
	if !strings.Contains(out, "overall: 1 WARN, 0 FAIL") {
		t.Fatalf("expected exactly the dual-role WARN:\n%s", out)
	}
}

// seedDoctorVault builds a REAL vault in the test's temp dir — seedClearVault
// precedent (clear_test.go): store.Open to create store.db (side effects are
// legal in TESTS; doctor itself only Stats/ReadFiles) + the 32-byte
// master.key.plain next to it, written via FileKeyProvider.Set so Windows
// ACL hardening actually runs (a raw os.WriteFile leaves the inherited broad
// DACL and would trip the new loose-ACL WARN on the windows lane; Unix stays
// 0600 — Set is CreateTemp+rename+MkdirAll 0700).
func seedDoctorVault(t *testing.T, vaultDir string) {
	t.Helper()
	mk, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(vaultDir, "store.db"), mk)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	fp := store.FileKeyProvider{Path: filepath.Join(vaultDir, "master.key.plain")}
	if err := fp.Set(mk); err != nil {
		t.Fatal(err)
	}
}

// TestDoctorVaultStructural pins the T2 vault structural checks: store.db /
// master.key presence per role, the 32-byte key-length contract, and — Unix
// only, guarded by runtime.GOOS (mode bits are not a protection layer on
// Windows) — the group/world-readable permission WARN.
func TestDoctorVaultStructural(t *testing.T) {
	stubServeServiceState(t, "Running") // T4: serve-svc must not query the host SCM (a NOT INSTALLED would WARN on the server-role legs)
	// Case 1 — healthy vault: real store.db + valid 32-byte master.key +
	// complete server role → both structural rows PASS with sizes in Detail.
	vd, _ := withDoctorDirs(t)
	seedDoctorVault(t, vd)
	if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	out, err := driveDoctor(t)
	if err != nil {
		t.Fatalf("healthy vault must not FAIL: %v\n%s", err, out)
	}
	for _, want := range []string{
		"store:  PASS",
		"store.db present (", // size in Detail
		"masterkey:  PASS",
		"master.key present (32 bytes)",
		"overall: 0 WARN, 0 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// Case 2 — wrong-length master.key (17 bytes, truncated/garbage) → FAIL
	// with the expected-32 contract in Detail; store.db itself stays PASS.
	vd, _ = withDoctorDirs(t)
	seedDoctorVault(t, vd)
	if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vd, "master.key.plain"), make([]byte, 17), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = driveDoctor(t)
	if !errors.Is(err, errDoctorFindings) {
		t.Fatalf("wrong-length master.key must FAIL (exit 1), got: %v\n%s", err, out)
	}
	for _, want := range []string{
		"store:  PASS",
		"masterkey:  FAIL",
		"master.key is 17 bytes, expected 32",
		"fix:",
		"overall: 0 WARN, 1 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// Case 3 — Unix only: a valid key with loose mode bits (0644) → WARN with
	// "group/world readable" in Detail, still exit 0. On Windows InspectFileACL
	// always reports Supported=true, so this mode-bit branch is unreachable
	// there — its cross-platform coverage lives in TestDoctorVaultKeyACLBranches
	// via the Supported=false stub (where Windows' synthesized 0666 perm drives
	// the WARN and Unix' real 0600 stays PASS).
	if runtime.GOOS == "windows" {
		t.Log("skipping permission-bit WARN on Windows (ACLs, not mode bits, are the protection layer)")
	} else {
		vd, _ = withDoctorDirs(t)
		seedDoctorVault(t, vd)
		if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: true}); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(vd, "master.key.plain"), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err = driveDoctor(t)
		if err != nil {
			t.Fatalf("a permission WARN must not change the exit code: %v\n%s", err, out)
		}
		for _, want := range []string{
			"masterkey:  WARN",
			"group/world readable",
			"overall: 1 WARN, 0 FAIL",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q in:\n%s", want, out)
			}
		}
	}

	// Case 4 — the missing-vault matrix: a vault-holding role (server) with NO
	// vault on disk → both rows FAIL with unlock/wizard remediation; a client
	// role with no vault → both INFO (cache-only is legitimate), exit 0.
	withDoctorDirs(t)
	if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	out, err = driveDoctor(t)
	if !errors.Is(err, errDoctorFindings) {
		t.Fatalf("missing vault on a server must FAIL (exit 1), got: %v\n%s", err, out)
	}
	for _, want := range []string{
		"store:  FAIL",
		"masterkey:  FAIL",
		"unlock",
		"overall: 0 WARN, 2 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	withDoctorDirs(t)
	if err := roles.Save(roles.State{Role: roles.RoleClient, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	// A real client machine has its offline cache — T4's client-cache row FAILs
	// a client without one, so seed a healthy one to keep this leg about the
	// store/masterkey rows.
	seedDoctorCache(t, t.TempDir(), time.Hour, false, false)
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("client without a local vault must stay exit 0: %v\n%s", err, out)
	}
	for _, want := range []string{
		"store:  INFO",
		"masterkey:  INFO",
		"overall: 0 WARN, 0 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

// probeTestSecret is a sentinel plaintext unique to the probe tests. Doctor's
// iron rule — output carries counts, sizes, and record IDs, NEVER secret
// values — is pinned by asserting every error and every report line fails to
// contain it.
const probeTestSecret = "PROBE-PLAINTEXT-NEVER-IN-OUTPUT"

// seedDoctorVaultWithData builds a REAL vault with one password server + its
// credential — export_import_smoke_test.go's minimal seeding (SetCredential →
// AddServer, pointing CredentialID at it) — so the decrypt probe has
// ciphertext to actually open. Side effects are legal in TESTS; the probe
// under test never touches these files beyond ReadFile. Returns
// (storePath, keyPath, masterKey).
func seedDoctorVaultWithData(t *testing.T, vaultDir string) (string, string, []byte) {
	t.Helper()
	mk, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(vaultDir, "store.db")
	st, err := store.Open(db, mk)
	if err != nil {
		t.Fatal(err)
	}
	cid, err := st.SetCredential(&models.Credential{Type: models.CredPassword, Secret: []byte(probeTestSecret)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddServer(&models.Server{
		Name:         "gpu",
		Host:         "192.0.2.10",
		User:         "deploy",
		AuthMethod:   models.AuthPassword,
		CredentialID: cid,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(vaultDir, "master.key.plain")
	// Set, not a raw os.WriteFile, for the same reason as seedDoctorVault:
	// doctor's new Windows loose-ACL WARN would otherwise trip on the temp
	// dir's inherited broad DACL (this machine's TEMP carries non-whitelisted
	// inheritable read ACEs) and skew these tests' overall-count assertions.
	if err := (store.FileKeyProvider{Path: key}).Set(mk); err != nil {
		t.Fatal(err)
	}
	return db, key, mk
}

// doctorScratchCount counts sshmgr-doctor-* dirs under root. The probe tests
// pin TMP/TEMP (Windows) and TMPDIR (Unix) at a private empty t.TempDir, so
// the cleanup assertion is a listing of a tiny directory: unrelated processes
// cannot perturb it (deterministic without t.Parallel concerns) and it costs
// microseconds — a raw glob of the machine's real %TEMP% measured ~1s here
// and spiked far higher under antivirus. Chosen over returning the scratch
// path from the probe (signature is pinned by the task) and over Stat-ing a
// known name (MkdirTemp names are randomized).
func doctorScratchCount(t *testing.T, root string) int {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(root, "sshmgr-doctor-*"))
	if err != nil {
		t.Fatalf("glob scratch dirs: %v", err)
	}
	return len(matches)
}

// pinScratchTemp points the OS temp resolution at a private empty dir so the
// probe's scratch copies land somewhere enumerable.
func pinScratchTemp(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("TMP", root)
	t.Setenv("TEMP", root)
	t.Setenv("TMPDIR", root)
	return root
}

// TestProbeVaultDecrypt pins the copy-to-scratch decrypt probe directly:
// ① correct key → counts match the seed, err nil, BOTH originals untouched
// (size+mtime identical), scratch dir removed; ② wrong (but structurally
// valid) key → err carries the decrypt failure class and never the plaintext;
// ③ missing store.db → err with explicit "not found" wording (os.ReadFile's
// raw message is platform-dependent, so the probe names the class itself).
func TestProbeVaultDecrypt(t *testing.T) {
	dir := t.TempDir()
	db, key, _ := seedDoctorVaultWithData(t, dir)
	scratchRoot := pinScratchTemp(t)

	// ① Correct key.
	beforeStore, err := os.Stat(db)
	if err != nil {
		t.Fatal(err)
	}
	beforeKey, err := os.Stat(key)
	if err != nil {
		t.Fatal(err)
	}
	servers, creds, perr := probeVaultDecrypt(db, key)
	if perr != nil {
		t.Fatalf("correct key must probe clean: %v", perr)
	}
	if servers != 1 || creds != 1 {
		t.Fatalf("counts must match the 1-server/1-credential seed, got %d/%d", servers, creds)
	}
	// Side-effect assertion: the probe only ReadFile'd the originals.
	for _, pair := range []struct {
		name          string
		before, after os.FileInfo
	}{{"store.db", beforeStore, mustStat(t, db)}, {"master.key.plain", beforeKey, mustStat(t, key)}} {
		if pair.after.Size() != pair.before.Size() || !pair.after.ModTime().Equal(pair.before.ModTime()) {
			t.Fatalf("%s changed by the probe: size %d→%d mtime %v→%v",
				pair.name, pair.before.Size(), pair.after.Size(), pair.before.ModTime(), pair.after.ModTime())
		}
	}
	if got := doctorScratchCount(t, scratchRoot); got != 0 {
		t.Fatalf("probe leaked %d scratch dir(s) under the pinned temp root", got)
	}

	// ② Same vault, WRONG key — the NUC10 FINDING A condition: HKDF derives a
	// different DEK, GCM authentication fails on the first credential.
	wrong := filepath.Join(dir, "wrong.key")
	mk2, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrong, mk2, 0o600); err != nil {
		t.Fatal(err)
	}
	servers, creds, perr = probeVaultDecrypt(db, wrong)
	if perr == nil {
		t.Fatalf("wrong key must fail the probe, got counts %d/%d", servers, creds)
	}
	if !strings.Contains(perr.Error(), "decrypt") {
		t.Fatalf("error must carry the decrypt failure class: %v", perr)
	}
	if strings.Contains(perr.Error(), probeTestSecret) {
		t.Fatalf("PLAINTEXT LEAKED through the probe error: %v", perr)
	}
	if got := doctorScratchCount(t, scratchRoot); got != 0 {
		t.Fatalf("failed probe leaked %d scratch dir(s) under the pinned temp root", got)
	}

	// ③ Missing store.db (fails before any scratch is created — still
	// asserted, the early-error path must not leak either).
	_, _, perr = probeVaultDecrypt(filepath.Join(dir, "missing.db"), key)
	if perr == nil || !strings.Contains(perr.Error(), "not found") {
		t.Fatalf("missing store.db must surface a not-found error, got: %v", perr)
	}
	if strings.Contains(perr.Error(), probeTestSecret) {
		t.Fatalf("PLAINTEXT LEAKED through the probe error: %v", perr)
	}
	if got := doctorScratchCount(t, scratchRoot); got != 0 {
		t.Fatalf("early-error probe leaked %d scratch dir(s) under the pinned temp root", got)
	}
}

// mustStat is the Stat twin of the t.Fatal-on-error seeding helpers, for the
// probe's side-effect (mtime/size) assertions.
func mustStat(t *testing.T, p string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// stubServeServiceState replaces the kardianos SCM-query seam with a constant
// (stubClearExternals precedent: direct package-internal assignment +
// t.Cleanup restore). Doctor tests must not touch the host's real service
// manager.
func stubServeServiceState(t *testing.T, state string) {
	t.Helper()
	prev := serveServiceState
	serveServiceState = func() string { return state }
	t.Cleanup(func() { serveServiceState = prev })
}

// stubCheckpointStoreWAL replaces the bare-connection WAL checkpoint seam with
// a failing constant (stubInspectFileACL precedent): drives the checkpoint-
// failure branch without seeding a real failure — a real TRUNCATE-checkpoint
// busy needs a racing reader holding the WAL open (and eats the 5s
// busy_timeout); a real busy is also mapped to an error inside
// checkpointWALBare (busy≠0 result row), so the seam stands in for BOTH
// failure shapes on the same degrade path.
func stubCheckpointStoreWAL(t *testing.T, err error) {
	t.Helper()
	prev := checkpointStoreWAL
	checkpointStoreWAL = func(string) error { return err }
	t.Cleanup(func() { checkpointStoreWAL = prev })
}

// seedDoctorServeCert generates a REAL serve cert into the pinned temp vault
// dir via mcpserver.LoadOrCreateServeCert — creating in TESTS is legal; the
// doctor code path under test only ever reads. Returns the fingerprint.
func seedDoctorServeCert(t *testing.T, vaultDir string) string {
	t.Helper()
	t.Setenv("SSHMGR_SERVE_CERT", filepath.Join(vaultDir, "serve-cert.pem"))
	t.Setenv("SSHMGR_SERVE_KEY", filepath.Join(vaultDir, "serve-key.pem"))
	t.Setenv("SSHMGR_SERVE_MARKER", filepath.Join(vaultDir, ".serve-cert-initialized"))
	_, _, fp, err := mcpserver.LoadOrCreateServeCert()
	if err != nil {
		t.Fatalf("seed serve cert: %v", err)
	}
	return fp
}

// seedDoctorCache writes a minimal client cache into cacheDir: cache.bin
// (mtime set back by age via os.Chtimes — the doctor row reports this age),
// the auto-refresh credential cache.auth.json, and the cache DEK at the
// SSHMGR_CACHE_DEK-pinned path. skipDEK/skipAuth let matrix legs delete one
// sidecar to pin its FAIL/WARN branch.
func seedDoctorCache(t *testing.T, cacheDir string, age time.Duration, skipDEK, skipAuth bool) {
	t.Helper()
	t.Setenv("SSHMGR_CACHE_DIR", cacheDir)
	bin := filepath.Join(cacheDir, "cache.bin")
	if err := os.WriteFile(bin, []byte("encrypted-snapshot"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-age)
	if err := os.Chtimes(bin, past, past); err != nil {
		t.Fatal(err)
	}
	if !skipAuth {
		if err := os.WriteFile(filepath.Join(cacheDir, "cache.auth.json"),
			[]byte(`{"url":"https://192.0.2.1:7878","token":"dev-token"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if !skipDEK {
		dek := os.Getenv("SSHMGR_CACHE_DEK") // pinned by withDoctorDirs to the temp vault dir
		if dek == "" {
			t.Fatal("SSHMGR_CACHE_DEK not pinned by withDoctorDirs")
		}
		if err := os.WriteFile(dek, make([]byte, 32), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestDoctorServeAndCache pins the T4 rows: serve-cert (read-only fingerprint
// PASS / F10 out-of-band FAIL / not-in-use INFO), serve-svc (the
// serveServiceState matrix, incl. NOT INSTALLED gated by role), and
// client-cache (PASS with age / client-missing FAIL / DEK-missing FAIL /
// auth-missing WARN / non-client INFO).
func TestDoctorServeAndCache(t *testing.T) {
	// Leg 1 — healthy serve on a server machine: REAL cert seeded (tests may
	// generate), service Running → serve-cert PASS with the fingerprint in
	// Detail (public info — every client receives it on connect), serve-svc
	// PASS, client-cache INFO (server role, no offline cache).
	vd, _ := withDoctorDirs(t)
	seedDoctorVault(t, vd)
	fp := seedDoctorServeCert(t, vd)
	if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	stubServeServiceState(t, "Running")
	out, err := driveDoctor(t)
	if err != nil {
		t.Fatalf("healthy serve must not FAIL: %v\n%s", err, out)
	}
	for _, want := range []string{
		"serve-cert:  PASS",
		fp, // fingerprint is public
		"serve-svc:  PASS",
		"serve service running",
		"client-cache:  INFO",
		"overall: 0 WARN, 0 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// Leg 2 — F10: marker present, cert deleted out-of-band → serve-cert FAIL
	// carrying the refusal text; exit 1 via errDoctorFindings.
	vd, _ = withDoctorDirs(t)
	seedDoctorVault(t, vd)
	seedDoctorServeCert(t, vd) // cert + key + marker...
	if err := os.Remove(filepath.Join(vd, "serve-cert.pem")); err != nil {
		t.Fatal(err)
	} // ...then the operator rm'd the cert, not the marker
	if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	stubServeServiceState(t, "Running")
	out, err = driveDoctor(t)
	if !errors.Is(err, errDoctorFindings) {
		t.Fatalf("F10 must FAIL (exit 1), got: %v\n%s", err, out)
	}
	for _, want := range []string{
		"serve-cert:  FAIL",
		"out-of-band",
		"overall: 0 WARN, 1 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// Legs 3a-3d — the serveServiceState matrix (no serve cert anywhere:
	// serve-cert is INFO, isolating the serve-svc row). Server-role legs seed
	// the vault so the T2 rows stay quiet.
	vd, _ = withDoctorDirs(t)
	seedDoctorVault(t, vd)
	if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	stubServeServiceState(t, "Stopped")
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("a Stopped WARN must not change the exit code: %v\n%s", err, out)
	}
	for _, want := range []string{
		"serve-svc:  WARN",
		"stopped",
		"serve-cert:  INFO",
		"serve not in use",
		"overall: 1 WARN, 0 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	stubServeServiceState(t, "NOT INSTALLED")
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("NOT INSTALLED on a server is a WARN, not a FAIL: %v\n%s", err, out)
	}
	for _, want := range []string{
		"serve-svc:  WARN",
		"not installed",
		"serve install",
		"overall: 1 WARN, 0 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// NOT INSTALLED on a non-server machine (standalone) → INFO, exit 0.
	vd, _ = withDoctorDirs(t)
	seedDoctorVault(t, vd)
	if err := roles.Save(roles.State{Role: roles.RoleStandalone, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	stubServeServiceState(t, "NOT INSTALLED")
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("NOT INSTALLED off-server must stay exit 0: %v\n%s", err, out)
	}
	if !strings.Contains(out, "serve-svc:  INFO") || !strings.Contains(out, "overall: 0 WARN, 0 FAIL") {
		t.Fatalf("NOT INSTALLED on a standalone machine must be INFO:\n%s", out)
	}

	// Indeterminate service state → WARN with the raw state string.
	vd, _ = withDoctorDirs(t)
	seedDoctorVault(t, vd)
	if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	stubServeServiceState(t, "Unknown (scm query failed: boom)")
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("an Unknown WARN must not change the exit code: %v\n%s", err, out)
	}
	for _, want := range []string{
		"serve-svc:  WARN",
		"indeterminate",
		"overall: 1 WARN, 0 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// Legs 4a-4e — the client-cache matrix on a client machine (no local
	// vault: store/masterkey/vault-open are all INFO by design).
	withDoctorDirs(t)
	if err := roles.Save(roles.State{Role: roles.RoleClient, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	cacheDir := t.TempDir()
	seedDoctorCache(t, cacheDir, 2*time.Hour+13*time.Minute, false, false)
	stubServeServiceState(t, "NOT INSTALLED") // client machine → serve-svc INFO
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("healthy cache must not FAIL: %v\n%s", err, out)
	}
	for _, want := range []string{
		"client-cache:  PASS",
		"cache.bin present (age 2h13m", // Duration.String() appends 0s — prefix match
		"overall: 0 WARN, 0 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// Client machine, cache.bin missing → FAIL with the `cache pull` fix.
	withDoctorDirs(t)
	if err := roles.Save(roles.State{Role: roles.RoleClient, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	stubServeServiceState(t, "NOT INSTALLED")
	out, err = driveDoctor(t)
	if !errors.Is(err, errDoctorFindings) {
		t.Fatalf("missing cache.bin on a client must FAIL (exit 1), got: %v\n%s", err, out)
	}
	for _, want := range []string{
		"client-cache:  FAIL",
		"cache pull",
		"overall: 0 WARN, 1 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// cache.bin present but the cache DEK missing → FAIL: the cache is
	// undecryptable (the client-side FINDING A class).
	withDoctorDirs(t)
	if err := roles.Save(roles.State{Role: roles.RoleClient, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	seedDoctorCache(t, t.TempDir(), time.Hour, true, false) // skipDEK
	stubServeServiceState(t, "NOT INSTALLED")
	out, err = driveDoctor(t)
	if !errors.Is(err, errDoctorFindings) {
		t.Fatalf("undecryptable cache must FAIL (exit 1), got: %v\n%s", err, out)
	}
	for _, want := range []string{
		"client-cache:  FAIL",
		"undecryptable",
		"overall: 0 WARN, 1 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// cache.bin + DEK present but cache.auth.json missing → WARN: the cache
	// works offline but never auto-refreshes (manual `cache pull` only).
	withDoctorDirs(t)
	if err := roles.Save(roles.State{Role: roles.RoleClient, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	seedDoctorCache(t, t.TempDir(), time.Hour, false, true) // skipAuth
	stubServeServiceState(t, "NOT INSTALLED")
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("a no-auto-refresh WARN must not change the exit code: %v\n%s", err, out)
	}
	for _, want := range []string{
		"client-cache:  WARN",
		"no auto-refresh credential (manual `cache pull` only)",
		"overall: 1 WARN, 0 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// Non-client machine (standalone) with no cache.bin → INFO: no offline
	// cache is expected there.
	vd, _ = withDoctorDirs(t)
	seedDoctorVault(t, vd)
	if err := roles.Save(roles.State{Role: roles.RoleStandalone, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	stubServeServiceState(t, "NOT INSTALLED")
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("no cache on a standalone machine must stay exit 0: %v\n%s", err, out)
	}
	if !strings.Contains(out, "client-cache:  INFO") || !strings.Contains(out, "overall: 0 WARN, 0 FAIL") {
		t.Fatalf("missing cache.bin off-client must be INFO:\n%s", out)
	}
}

// withDoctorInstanceEnv re-pins the DEK seams for named-instance diagnosis:
// the single-file SSHMGR_CACHE_DEK goes OFF (doctor skips instance rows while
// it is set — the override swallows the per-instance suffix), the whole-dir
// SSHMGR_CACHE_DEK_DIR goes ON pointing at the temp vault dir (per-instance
// cache-dek-<name>.key suffixes resolve correctly under it). The DEFAULT
// instance's DEK path is unchanged: cache-dek.key in the same dir.
func withDoctorInstanceEnv(t *testing.T) (vaultDir, userDir string) {
	t.Helper()
	vaultDir, userDir = withDoctorDirs(t)
	t.Setenv("SSHMGR_CACHE_DEK", "")
	t.Setenv("SSHMGR_CACHE_DEK_DIR", vaultDir)
	return vaultDir, userDir
}

// seedDoctorInstance seeds a NAMED cache instance under userDir's Plan-40
// instances tree (userDir/ssh-manager/instances/<name>/): cache.bin aged via
// os.Chtimes plus sidecars per flags. The DEK lands at
// vaultDir/cache-dek-<name>.key — the SSHMGR_CACHE_DEK_DIR layout, so callers
// must have run withDoctorInstanceEnv first (under the plain withDoctorDirs
// single-file seam doctor never diagnoses named instances at all). Returns the
// instance dir (for extra sidecars like cache.config.json).
func seedDoctorInstance(t *testing.T, userDir, vaultDir, name string, age time.Duration, skipDEK, skipAuth bool) string {
	t.Helper()
	instDir := filepath.Join(userDir, "ssh-manager", "instances", name)
	if err := os.MkdirAll(instDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(instDir, "cache.bin")
	if err := os.WriteFile(bin, []byte("encrypted-snapshot"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-age)
	if err := os.Chtimes(bin, past, past); err != nil {
		t.Fatal(err)
	}
	if !skipAuth {
		if err := os.WriteFile(filepath.Join(instDir, "cache.auth.json"),
			[]byte(`{"url":"https://192.0.2.1:7878","token":"dev-token"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if !skipDEK {
		if err := os.WriteFile(filepath.Join(vaultDir, "cache-dek-"+name+".key"), make([]byte, 32), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return instDir
}

// seedDoctorDefaultCache seeds the DEFAULT instance's cache dir in place
// (userDir/ssh-manager/, NO SSHMGR_CACHE_DIR override) — cache.bin aged, DEK
// at vaultDir/cache-dek.key, auth present. Used by the offline-cap legs where
// the DEFAULT row's overlay (not the override-dir row) is under test.
func seedDoctorDefaultCache(t *testing.T, userDir, vaultDir string, age time.Duration) string {
	t.Helper()
	dir := filepath.Join(userDir, "ssh-manager")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "cache.bin")
	if err := os.WriteFile(bin, []byte("encrypted-snapshot"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-age)
	if err := os.Chtimes(bin, past, past); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cache.auth.json"),
		[]byte(`{"url":"https://192.0.2.1:7878","token":"dev-token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vaultDir, "cache-dek.key"), make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestDoctorClientCacheInstances pins the Plan-40 named-instance awareness:
// the backlog false positive (client machine whose only cache is a named
// instance FAILed "cache.bin missing"), the per-instance sidecar matrix
// (DEK FAIL / auth WARN / offline-cap WARN), empty-slot vs broken-instance
// distinction, the single-slot-override skip row, and the two Plan-37/40 env
// seams (SSHMGR_CACHE_DEK_DIR / SSHMGR_CACHE_MAX_OFFLINE) the env row must
// now enumerate.
func TestDoctorClientCacheInstances(t *testing.T) {
	stubServeServiceState(t, "NOT INSTALLED") // client legs: serve-svc INFO

	// Leg 1 — the backlog false positive: client machine, ONLY cache is the
	// named instance agentA (healthy). Default row downgrades FAIL→INFO with
	// the pointer, agentA's row carries the PASS diagnosis, exit 0.
	vd, ud := withDoctorInstanceEnv(t)
	if err := roles.Save(roles.State{Role: roles.RoleClient, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	seedDoctorInstance(t, ud, vd, "agentA", time.Hour, false, false)
	out, err := driveDoctor(t)
	if err != nil {
		t.Fatalf("named-only client machine must not FAIL (the false positive), got: %v\n%s", err, out)
	}
	for _, want := range []string{
		"client-cache:  INFO",
		"no default-instance cache.bin",
		"1 named instance(s)",
		"client-cache[agentA]:  PASS",
		"instance agentA: cache.bin present (age 1h0m0s",
		"overall: 0 WARN, 0 FAIL",
		// Plan 40's env seam must be enumerated by name in the env row.
		"SSHMGR_CACHE_DEK_DIR",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// Leg 2 — all-empty machine: client role, one EMPTY instance slot, no
	// default cache. No instance holds cache.bin → the default FAIL survives
	// (no usable cache anywhere) and the slot INFOs as debris.
	vd, ud = withDoctorInstanceEnv(t)
	if err := roles.Save(roles.State{Role: roles.RoleClient, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ud, "ssh-manager", "instances", "agentB"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err = driveDoctor(t)
	if !errors.Is(err, errDoctorFindings) {
		t.Fatalf("no usable cache anywhere must stay a FAIL, got: %v\n%s", err, out)
	}
	for _, want := range []string{
		"client-cache:  FAIL",
		"cache.bin missing on a client machine",
		"client-cache[agentB]:  INFO",
		"empty slot",
		"overall: 0 WARN, 1 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// Leg 3 — instance cache.bin present but its DEK missing → FAIL (the
	// client-side FINDING A class, per-instance flavor); the --instance fix
	// must name the instance.
	vd, ud = withDoctorInstanceEnv(t)
	if err := roles.Save(roles.State{Role: roles.RoleClient, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	seedDoctorInstance(t, ud, vd, "agentA", time.Hour, true, false) // skipDEK
	out, err = driveDoctor(t)
	if !errors.Is(err, errDoctorFindings) {
		t.Fatalf("undecryptable named instance must FAIL (exit 1), got: %v\n%s", err, out)
	}
	for _, want := range []string{
		"client-cache[agentA]:  FAIL",
		"cache DEK is missing — cache undecryptable",
		"cache pull --instance agentA",
		"overall: 0 WARN, 1 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// Leg 4 — instance auth.json missing → WARN (offline works, never
	// auto-refreshes), exit 0.
	vd, ud = withDoctorInstanceEnv(t)
	if err := roles.Save(roles.State{Role: roles.RoleClient, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	seedDoctorInstance(t, ud, vd, "agentA", time.Hour, false, true) // skipAuth
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("an auth WARN must not change the exit code: %v\n%s", err, out)
	}
	for _, want := range []string{
		"client-cache[agentA]:  WARN",
		"no auto-refresh credential",
		"overall: 1 WARN, 0 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// Leg 5 — the Plan-37 offline cap (the owner's MAX_OFFLINE=24h posture):
	// a snapshot older than the effective cap self-destructs on next use —
	// doctor is the only place this state is visible BEFORE it bites.
	// 5a: cap from the instance's cache.config.json (file source).
	vd, ud = withDoctorInstanceEnv(t)
	if err := roles.Save(roles.State{Role: roles.RoleClient, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	instDir := seedDoctorInstance(t, ud, vd, "agentA", 25*time.Hour, false, false)
	if err := os.WriteFile(filepath.Join(instDir, "cache.config.json"),
		[]byte(`{"max_offline":"24h"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("an expiry WARN must not change the exit code: %v\n%s", err, out)
	}
	for _, want := range []string{
		"client-cache[agentA]:  WARN",
		"past its offline cap (max-offline 24h0m0s from file)",
		"destroyed on next use",
		"overall: 1 WARN, 0 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// 5b: cap from the env (SSHMGR_CACHE_MAX_OFFLINE overrides file) — the
	// DEFAULT row's overlay this time, pinning both the env precedence and
	// the symmetric default-row behavior.
	vd, ud = withDoctorInstanceEnv(t)
	if err := roles.Save(roles.State{Role: roles.RoleClient, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	seedDoctorDefaultCache(t, ud, vd, 25*time.Hour)
	t.Setenv("SSHMGR_CACHE_MAX_OFFLINE", "24h")
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("an expiry WARN must not change the exit code: %v\n%s", err, out)
	}
	for _, want := range []string{
		"client-cache:  WARN",
		"past its offline cap (max-offline 24h0m0s from env)",
		"overall: 1 WARN, 0 FAIL",
		// and the cap env seam is enumerated by name in the env row
		"SSHMGR_CACHE_MAX_OFFLINE",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	t.Setenv("SSHMGR_CACHE_MAX_OFFLINE", "") // do not leak the cap into later legs

	// Leg 6 — single-slot override: SSHMGR_CACHE_DEK set (plain withDoctorDirs)
	// → named instances are NOT diagnosed (one skip row instead), even with
	// instance material on disk; the default row keeps its own verdict.
	vd, ud = withDoctorDirs(t)
	if err := roles.Save(roles.State{Role: roles.RoleClient, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ud, "ssh-manager", "instances", "agentA"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ud, "ssh-manager", "instances", "agentA", "cache.bin"),
		[]byte("encrypted-snapshot"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = driveDoctor(t)
	if !errors.Is(err, errDoctorFindings) {
		t.Fatalf("override dir without cache.bin must still FAIL, got: %v\n%s", err, out)
	}
	for _, want := range []string{
		"client-cache-instances:  INFO",
		"single-slot cache override",
		"overall: 0 WARN, 1 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "client-cache[") {
		t.Fatalf("named-instance rows must not render under a single-slot override:\n%s", out)
	}

	// Leg 7 — non-client machine: a standalone box with instance material is
	// still diagnosed (broken cache material is broken regardless of role):
	// agentA bin-without-DEK FAILs, agentC's empty slot INFOs, agentB (bin
	// missing, non-client) INFOs.
	vd, ud = withDoctorInstanceEnv(t)
	seedDoctorVault(t, vd)
	if err := roles.Save(roles.State{Role: roles.RoleStandalone, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	seedDoctorInstance(t, ud, vd, "agentA", time.Hour, true, false) // skipDEK
	seedDoctorInstance(t, ud, vd, "agentB", time.Hour, false, false)
	if err := os.Remove(filepath.Join(ud, "ssh-manager", "instances", "agentB", "cache.bin")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ud, "ssh-manager", "instances", "agentC"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err = driveDoctor(t)
	if !errors.Is(err, errDoctorFindings) {
		t.Fatalf("bin-without-DEK must FAIL even off-client, got: %v\n%s", err, out)
	}
	for _, want := range []string{
		"client-cache[agentA]:  FAIL",
		"client-cache[agentB]:  INFO",
		"client-cache[agentC]:  INFO",
		"empty slot",
		"overall: 0 WARN, 1 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

// stubInspectFileACL replaces the store seam (serveServiceState precedent):
// drives the err→FAIL branch, which cannot be seeded for real (a hardened
// user mask carries READ_CONTROL, so SD reads succeed).
func stubInspectFileACL(t *testing.T, rep store.FileACLReport, err error) {
	t.Helper()
	prev := inspectFileACL
	inspectFileACL = func(p string) (store.FileACLReport, error) { return rep, err }
	t.Cleanup(func() { inspectFileACL = prev })
}

// TestDoctorVaultKeyACLBranches drives checkVaultKey's Windows-side branches
// through the seam (cross-platform — the seam, not the OS, decides).
func TestDoctorVaultKeyACLBranches(t *testing.T) {
	stubServeServiceState(t, "Running")
	vd, _ := withDoctorDirs(t)
	seedDoctorVault(t, vd)
	if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}

	// err → FAIL
	stubInspectFileACL(t, store.FileACLReport{}, errors.New("sd read denied"))
	out, err := driveDoctor(t)
	if !errors.Is(err, errDoctorFindings) {
		t.Fatalf("ACL unreadable must FAIL, got: %v\n%s", err, out)
	}
	for _, want := range []string{
		"masterkey:  FAIL",
		"master.key ACL unreadable",
		"overall: 0 WARN, 1 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// Supported=false → the Unix mode-bit path (file is 0600 → stays PASS).
	// On Windows Go synthesizes perm 0666 for every writable file, so the
	// same branch necessarily takes the mode-bit WARN there — pin both
	// outcomes; the seam, not the OS, decides which path runs.
	stubInspectFileACL(t, store.FileACLReport{Supported: false}, nil)
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("unsupported stub must not FAIL (mode bits WARN at most): %v\n%s", err, out)
	}
	if runtime.GOOS == "windows" {
		if !strings.Contains(out, "masterkey:  WARN") || !strings.Contains(out, "group/world readable (mode 666)") {
			t.Fatalf("synthesized 0666 must take the mode-bit WARN on Windows:\n%s", out)
		}
	} else if !strings.Contains(out, "masterkey:  PASS") {
		t.Fatalf("0600 key under stub must PASS:\n%s", out)
	}

	// TooLoose → WARN with the frozen §2.1 signal-3 clause.
	stubInspectFileACL(t, store.FileACLReport{
		Supported:              true,
		Protected:              true,
		UnexpectedReadGrantors: []string{"S-1-1-0"},
	}, nil)
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("a loose-ACL WARN must not change the exit code: %v\n%s", err, out)
	}
	for _, want := range []string{
		"masterkey:  WARN",
		"grants access to unexpected principals: S-1-1-0",
		"— the plaintext key is protected by this ACL alone",
		"/inheritance:r /remove:g",
		"*S-1-5-18:(F)",
		"overall: 1 WARN, 0 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// DaclNull-only → the §2.1 signal-1 clause (no empty-SIDs rendering).
	stubInspectFileACL(t, store.FileACLReport{Supported: true, DaclNull: true}, nil)
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("WARN must not FAIL: %v\n%s", err, out)
	}
	if !strings.Contains(out, "it has no DACL — every principal is allowed") {
		t.Fatalf("signal-1 clause must render:\n%s", out)
	}
	if strings.Contains(out, "unexpected principals: ") {
		t.Fatalf("signal-1 must not render an empty principals list:\n%s", out)
	}
	// No grantor/owner signals → the Fix must stay rebuild-only: neither the
	// /remove segment (grantor remediation) nor /setowner (owner remediation)
	// may render on a DaclNull-only report.
	if strings.Contains(out, "/remove") {
		t.Fatalf("DaclNull-only Fix must not contain /remove (no grantor signal):\n%s", out)
	}
	if strings.Contains(out, "/setowner") {
		t.Fatalf("DaclNull-only Fix must not contain /setowner (no owner signal):\n%s", out)
	}

	// Owner-only → the §2.1 signal-4 clause + /setowner fix.
	stubInspectFileACL(t, store.FileACLReport{
		Supported:       true,
		Protected:       true,
		OwnerSID:        "S-1-1-0",
		OwnerUnexpected: true,
	}, nil)
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("WARN must not FAIL: %v\n%s", err, out)
	}
	for _, want := range []string{
		"the file owner is S-1-1-0 — the owner can typically rewrite the DACL",
		"/setowner *S-1-5-32-544",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// Loose + inheritance alive → the advisory parenthetical.
	stubInspectFileACL(t, store.FileACLReport{
		Supported:              true,
		UnexpectedReadGrantors: []string{"S-1-1-0"},
	}, nil)
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("WARN must not FAIL: %v\n%s", err, out)
	}
	if !strings.Contains(out, "(inheritance also enabled)") {
		t.Fatalf("advisory parenthetical must render when !Protected:\n%s", out)
	}

	// Multi-signal combo: grantors + owner in ONE report → BOTH clauses render
	// and are joined by "; " (the exact junction substring is asserted), exit
	// code stays 0, and the Fix carries BOTH remediation halves in the frozen
	// order: /setowner BEFORE /inheritance:r, /remove:g BEFORE /grant:r.
	stubInspectFileACL(t, store.FileACLReport{
		Supported:              true,
		Protected:              true,
		UnexpectedReadGrantors: []string{"S-1-1-0"},
		OwnerSID:               "S-1-1-0",
		OwnerUnexpected:        true,
	}, nil)
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("a multi-signal WARN must not change the exit code: %v\n%s", err, out)
	}
	for _, want := range []string{
		"masterkey:  WARN",
		"grants access to unexpected principals: S-1-1-0",
		"the file owner is S-1-1-0 — the owner can typically rewrite the DACL",
		// The exact "; "-joined clause pair (keyBytes = 32 from the seeded vault):
		"master.key present (32 bytes) but its DACL grants access to unexpected principals: S-1-1-0; " +
			"master.key present (32 bytes) but the file owner is S-1-1-0 — the owner can typically rewrite the DACL",
		"/setowner *S-1-5-32-544",
		"/inheritance:r",
		"/remove:g <SIDs...>",
		"/grant:r",
		"overall: 1 WARN, 0 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if iSet, iInh := strings.Index(out, "/setowner *S-1-5-32-544"), strings.Index(out, "/inheritance:r"); iSet > iInh {
		t.Fatalf("Fix must place /setowner BEFORE /inheritance:r:\n%s", out)
	}
	if iRem, iGrant := strings.Index(out, "/remove:g <SIDs...>"), strings.Index(out, "/grant:r"); iRem > iGrant {
		t.Fatalf("Fix must place /remove:g BEFORE /grant:r:\n%s", out)
	}
}

// TestDoctorVaultOpen pins the vault-open doctor row end to end — the NUC10
// FINDING A detector (incident 2026-08-12: vault sealed under key B while the
// machine held key A; every structural check was green but the vault was
// undecryptable). Healthy vault → PASS with probe counts in Detail; FINDING A
// (both files present, right sizes, DIFFERENT key) → vault-open FAIL with
// backup-restore remediation while store/masterkey stay PASS; missing inputs →
// INFO skip (the T2 rows own reporting absence).
func TestDoctorVaultOpen(t *testing.T) {
	stubServeServiceState(t, "Running") // T4: serve-svc must not query the host SCM
	// Healthy vault: the probe decrypts the seeded server + credential.
	vd, _ := withDoctorDirs(t)
	_, key, _ := seedDoctorVaultWithData(t, vd)
	if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	out, err := driveDoctor(t)
	if err != nil {
		t.Fatalf("healthy vault must not FAIL: %v\n%s", err, out)
	}
	for _, want := range []string{
		"vault-open:  PASS",
		"copy-probe decrypted 1 servers / 1 credentials",
		"overall: 0 WARN, 0 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, probeTestSecret) {
		t.Fatalf("PLAINTEXT LEAKED into the doctor report:\n%s", out)
	}

	// FINDING A: replace master.key with a DIFFERENT valid 32-byte key. The
	// structural rows (store, masterkey) still PASS — only the decrypt probe
	// can see the mismatch. This is the exact incident signature.
	mk2, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, mk2, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = driveDoctor(t)
	if !errors.Is(err, errDoctorFindings) {
		t.Fatalf("FINDING A must FAIL (exit 1), got: %v\n%s", err, out)
	}
	for _, want := range []string{
		"store:  PASS", // structure intact — that is the point
		"masterkey:  PASS",
		"vault-open:  FAIL",
		"key/ciphertext mismatch",
		"docs/backup-restore.md",
		"overall: 0 WARN, 1 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, probeTestSecret) {
		t.Fatalf("PLAINTEXT LEAKED into the doctor report:\n%s", out)
	}

	// Missing inputs: INFO skip, one Detail for the whole row (the store and
	// masterkey T2 rows carry the actual FAIL verdicts).
	withDoctorDirs(t)
	if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}
	out, err = driveDoctor(t)
	if !errors.Is(err, errDoctorFindings) {
		t.Fatalf("server without a vault must still FAIL via the T2 rows, got: %v\n%s", err, out)
	}
	for _, want := range []string{
		"vault-open:  INFO",
		"skipped — store.db/master.key not both present",
		"overall: 0 WARN, 2 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

// TestDoctorVaultOpenCountMatchesListServers pins the Plan 48 rider 1 (spec
// rev3 §9.1, T12): with a live un-checkpointed WAL — the production shape of a
// long-lived broker connection, feedback #5's "doctor said 11, `servers ls`
// said 12" — the doctor copy-probe count must equal the `servers ls` count.
// The seed writes rows through the normal store API and LEAVES THE STORE OPEN:
// a clean close would auto-checkpoint the WAL and erase the mechanism under
// test (which is why every other doctor test can seed via seedDoctorVault*).
func TestDoctorVaultOpenCountMatchesListServers(t *testing.T) {
	stubServeServiceState(t, "Running") // T4: serve-svc must not query the host SCM
	vd, _ := withDoctorDirs(t)

	mk, err := store.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(vd, "store.db")
	st, err := store.Open(dbPath, mk)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cid, err := st.SetCredential(&models.Credential{Type: models.CredPassword, Secret: []byte(probeTestSecret)})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cache", "gpu"} {
		if _, err := st.AddServer(&models.Server{
			Name:         name,
			Host:         "192.0.2.10",
			User:         "deploy",
			AuthMethod:   models.AuthPassword,
			CredentialID: cid,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := (store.FileKeyProvider{Path: filepath.Join(vd, "master.key.plain")}).Set(mk); err != nil {
		t.Fatal(err)
	}
	if err := roles.Save(roles.State{Role: roles.RoleServer, SetupComplete: true}); err != nil {
		t.Fatal(err)
	}

	// Precondition: the committed rows really are un-checkpointed — otherwise
	// the assertion below would pass for the wrong reason.
	if info, err := os.Stat(dbPath + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("seed must leave un-checkpointed frames in the -wal sidecar (stat: %v)", err)
	}

	live, err := st.ListServers() // the `servers ls` count
	if err != nil {
		t.Fatal(err)
	}

	out, err := driveDoctor(t)
	if err != nil {
		t.Fatalf("healthy vault must not FAIL: %v\n%s", err, out)
	}
	wantLine := fmt.Sprintf("copy-probe decrypted %d servers / %d credentials", len(live), 1)
	if !strings.Contains(out, wantLine) {
		t.Fatalf("doctor copy-probe count must equal the servers ls count (%d servers):\n%s", len(live), out)
	}
	if strings.Contains(out, "WAL checkpoint skipped") {
		t.Fatalf("a successful fold-in must stay silent (no INFO note):\n%s", out)
	}
	if strings.Contains(out, probeTestSecret) {
		t.Fatalf("PLAINTEXT LEAKED into the doctor report:\n%s", out)
	}

	// Leg 2 — checkpoint failure degrades, it never invents a verdict (spec
	// Step 1: 现有降级路径不恶化,不假 PASS). Commit a third row (WAL-only)
	// and pin the degradation contract: the probe reads the older snapshot
	// (undercount — the documented pre-rider behavior, the row cannot claim
	// the new row), the row stays PASS with the INFO note visible, and the
	// exit code stays 0 — a busy broker is not a vault fault. The seam stub
	// stands in for BOTH real failure shapes that checkpointWALBare maps onto
	// this path: the SQL error AND the busy≠0 result row (see Finding 1 fix —
	// wal_checkpoint reports a blocked run in its result row, not as an
	// error).
	if _, err := st.AddServer(&models.Server{
		Name:         "orphan",
		Host:         "192.0.2.11",
		User:         "deploy",
		AuthMethod:   models.AuthPassword,
		CredentialID: cid,
	}); err != nil {
		t.Fatal(err)
	}
	stubCheckpointStoreWAL(t, errors.New("database is locked (simulated busy broker)"))
	out, err = driveDoctor(t)
	if err != nil {
		t.Fatalf("checkpoint failure must degrade, not FAIL: %v\n%s", err, out)
	}
	for _, want := range []string{
		"vault-open:  PASS", // degraded read, still a real decrypt of a real snapshot — not a fake PASS
		wantLine,            // older snapshot: the WAL-only row is absent
		"pre-copy WAL checkpoint skipped (database is locked (simulated busy broker))",
		"overall: 0 WARN, 0 FAIL",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, probeTestSecret) {
		t.Fatalf("PLAINTEXT LEAKED into the doctor report:\n%s", out)
	}
}

// TestDoctorStoreSidecarACL covers the store-sidecar row (Plan 50): absent
// sidecars PASS (checkpointed clean state), a write-grantor gap FAILs naming
// the SID with the elevated icacls repair, parity-unsupported platforms
// deliberately skip, and an unreadable descriptor FAILs. The real ACL walk is
// covered by the store package's acl_windows tests; here the sidecarACLGap
// seam drives the branches.
func TestDoctorStoreSidecarACL(t *testing.T) {
	prev := sidecarACLGap
	t.Cleanup(func() { sidecarACLGap = prev })

	dir := t.TempDir()
	vaultDir := filepath.Join(dir, "vault")
	if err := os.MkdirAll(vaultDir, 0o700); err != nil {
		t.Fatal(err)
	}
	storeP := filepath.Join(vaultDir, "store.db")
	withEnv(t, map[string]string{"SSHMGR_STORE": storeP})

	// No store.db at all → INFO skip.
	for _, r := range checkStoreSidecarACL() {
		if r.Name == "store-sidecar" && r.Status != statusInfo {
			t.Fatalf("no store.db must INFO-skip, got %+v", r)
		}
	}

	// store.db present, no sidecars → PASS (checkpointed clean state).
	if err := os.WriteFile(storeP, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := checkStoreSidecarACL()
	if len(rows) != 1 || rows[0].Status != statusPass {
		t.Fatalf("absent sidecars must PASS as clean state, got %+v", rows)
	}

	// Sidecar present + gap → FAIL naming the SID, Fix carrying the repair.
	if err := os.WriteFile(storeP+"-shm", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	sidecarACLGap = func(string, string) ([]string, error) { return []string{"S-1-1-0"}, nil }
	rows = checkStoreSidecarACL()
	if len(rows) != 1 || rows[0].Status != statusFail ||
		!strings.Contains(rows[0].Detail, "S-1-1-0") || !strings.Contains(rows[0].Fix, "icacls") {
		t.Fatalf("gap must FAIL naming the SID with the icacls repair, got %+v", rows)
	}

	// Parity unsupported (non-Windows shape) → INFO, not a verdict.
	sidecarACLGap = func(string, string) ([]string, error) { return nil, store.ErrACLParityUnsupported }
	rows = checkStoreSidecarACL()
	if len(rows) != 1 || rows[0].Status != statusInfo {
		t.Fatalf("parity-unsupported must INFO-skip, got %+v", rows)
	}

	// Read error → FAIL (unreadable security descriptor).
	sidecarACLGap = func(string, string) ([]string, error) { return nil, errors.New("boom") }
	rows = checkStoreSidecarACL()
	if len(rows) != 1 || rows[0].Status != statusFail {
		t.Fatalf("read error must FAIL, got %+v", rows)
	}
}

// withDoctorGenSignal controls the update-generation signal file next to the
// TEST binary (the check resolves os.Executable — under `go test` that is the
// cli test binary). Missing/corrupt/valid are the check's three inputs; each
// leg first removes whatever a previous leg (or test) left, since the file
// lives in the shared build directory.
func withDoctorGenSignal(t *testing.T, content string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := updater.SignalPath(exe)
	os.Remove(path)
	t.Cleanup(func() { os.Remove(path) })
	if content == "" {
		return // missing-file leg
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestDoctorUpdateGeneration pins the update-gen row (bridge hot-upgrade spec
// implementation decision 6): a valid on-disk signal → PASS carrying the
// generation and version; no signal → INFO (a binary `sshmgr update` has never
// replaced — normal); a present-but-corrupt file → WARN (consumers treat it as
// no signal, masking update propagation); and the row renders in the full
// report without touching the WARN/FAIL counts (zero network — the check reads
// one local file).
func TestDoctorUpdateGeneration(t *testing.T) {
	stubServeServiceState(t, "Running")

	// Leg 1 — no signal: INFO, honest "no signal" detail.
	withDoctorGenSignal(t, "")
	withDoctorDirs(t) // fresh machine: every other row quiet
	rows := checkUpdateGeneration()
	if len(rows) != 1 || rows[0].Name != "update-gen" || rows[0].Status != statusInfo {
		t.Fatalf("missing signal must INFO, got %+v", rows)
	}
	if !strings.Contains(rows[0].Detail, "no on-disk generation signal") {
		t.Fatalf("INFO detail must say no signal honestly: %+v", rows[0])
	}

	// Full report renders the row; INFO never moves the counts.
	out, err := driveDoctor(t)
	if err != nil {
		t.Fatalf("no-signal row must not FAIL: %v\n%s", err, out)
	}
	if !strings.Contains(out, "update-gen:  INFO") || !strings.Contains(out, "no on-disk generation signal") {
		t.Fatalf("update-gen row must render in the report:\n%s", out)
	}
	if !strings.Contains(out, "overall: 0 WARN, 0 FAIL") {
		t.Fatalf("fresh machine with no signal must stay 0/0:\n%s", out)
	}

	// Leg 2 — valid signal: PASS with the generation and version in Detail.
	withDoctorGenSignal(t, `{"gen": 1234567890123456789, "version": "v0.19.0-test", "time": "2026-10-08T12:00:00Z"}`)
	rows = checkUpdateGeneration()
	if len(rows) != 1 || rows[0].Status != statusPass {
		t.Fatalf("valid signal must PASS, got %+v", rows)
	}
	if !strings.Contains(rows[0].Detail, "v0.19.0-test") ||
		!strings.Contains(rows[0].Detail, "1234567890123456789") {
		t.Fatalf("PASS detail must carry generation and version: %+v", rows[0])
	}

	// Leg 3 — corrupt file: WARN (masked propagation), with a removal fix.
	withDoctorGenSignal(t, "{not json")
	rows = checkUpdateGeneration()
	if len(rows) != 1 || rows[0].Status != statusWarn {
		t.Fatalf("corrupt signal must WARN, got %+v", rows)
	}
	if !strings.Contains(rows[0].Detail, "unreadable") || rows[0].Fix == "" {
		t.Fatalf("corrupt signal must explain the masking and carry a fix: %+v", rows[0])
	}
}
