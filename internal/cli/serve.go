package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/kardianos/service"
	"github.com/spf13/cobra"

	"ssh-manager-mcp/internal/buildinfo"
	"ssh-manager-mcp/internal/mcpserver"
	"ssh-manager-mcp/internal/ops"
	"ssh-manager-mcp/internal/store"
	"ssh-manager-mcp/internal/updater"
	"ssh-manager-mcp/internal/vault"
)

// serve 证书诊断只读取服务注册记录；测试用这两个变量注入临时结果，不接触
// 开发机的真实 systemd、launchd 或 Windows 服务管理器记录。
var (
	serveServiceProbe       = updater.ProbeService
	registeredServeTLSFiles = updater.RegisteredServeTLSFiles
)

// serveServiceModeFlag is the internal flag that distinguishes a
// service-managed invocation from an interactive one. It is set by the
// kardianos-aware RunE below when service.Interactive() reports false (we
// were launched by the OS service manager, not from a shell). Purely a
// named bool for legibility — there is no cobra flag registered for it.
//
// (We do NOT register a `--service` cobra flag: the service manager invokes
// us with EXACTLY Config.Arguments = ["serve", "--addr", ...], and adding a
// visible flag to the operator-facing CLI would clutter `serve --help` with
// an internal concern. service.Interactive() is the cleaner seam.)

func newServeCmd() *cobra.Command {
	var addr, tlsCert, tlsKey string
	var pairing, discovery, metaEdit bool
	c := &cobra.Command{
		Use:   "serve",
		Short: "Run the authoritative vault server (/snapshot + /pair) for the multi-machine bridge posture",
		Long: `Run the authoritative vault as a resident server for the multi-machine
bridge posture. It serves exactly: the authenticated /snapshot endpoint
(device-code gated, profile-scoped cache pull), the SAS pairing surface
/pair/* (a new machine enrolls in one shot with 'sshmgr pair'), and —
in a later release — the web admin UI. There is NO remote MCP surface:
agents on work machines run locally from a read-only cache
('sshmgr mcp --cache'); the MCP stdio bridge posture is documented in
docs/multi-machine.md.

TLS is always on — without --tls-cert a self-signed cert is auto-generated
on first start. UDP discovery (udp/7878) answers LAN probes with a
non-sensitive offer (name + cert fingerprint + port). Both surfaces have
three-state switches (--pairing / --discovery; explicit env > explicit
flag > store setting > default on).

Default bind is loopback (127.0.0.1:7878) — safe. For multi-machine use,
set --addr to 0.0.0.0:7878 or a VLAN IP.

This command is ALSO the entry point used by ` + "`serve install`" + `: when
the OS service manager (Windows Service / systemd / launchd) starts the
registered binary, kardianos hands control to svc.Run() inside this RunE,
which invokes program.Start → mcpserver.RunServe in a goroutine. Interactive
invocations (an operator typing ` + "`sshmgr serve`" + `) run RunServe
directly in the foreground.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// === Service-vs-foreground mode (load-bearing — see serve_service.go) ===
			//
			// service.Interactive() returns false iff this process was launched
			// by the OS service manager (Windows SCM / systemd / launchd). In
			// that case we hand control to kardianos: svc.Run() blocks, calls
			// our program.Start (which spawns RunServe in a goroutine), and
			// returns after Stop fires when the manager signals stop.
			//
			// If Interactive() is true (operator typed `sshmgr serve` at a
			// shell) OR kardianos cannot decide (returns true on a null system),
			// we run RunServe directly in the foreground — the original path.
			if !service.Interactive() {
				return runServeAsService(addr, tlsCert, tlsKey, serveSwitchOpts(cmd))
			}

			// Foreground: open the vault, run RunServe until ctx is cancelled.
			st, err := vault.OpenStore(store.FileKeyProvider{})
			if err != nil {
				return err
			}
			defer st.Close()
			// Plan 50: materialize the WAL sidecars NOW under this process's
			// identity and mirror store.db's DACL onto them. Sidecars created
			// lazily by SQLite at first write would otherwise be born under
			// serve's token with no interactive-user grant, and every
			// non-elevated CLI open on this machine would fail at the -shm
			// index ("readonly database"-class, NUC10 2026-10 incident).
			if err := st.EnsureSidecarACL(); err != nil {
				return err
			}

			// Post-auto-TLS: RunServe ALWAYS serves TLS. With no --tls-cert it
			// generates a self-signed cert on first start; with --tls-cert it
			// uses the operator's cert. Either way the bearer token is on TLS,
			// so the old "plaintext on non-loopback" warning no longer applies.
			// (The only plaintext surface left is if a client explicitly omits
			// the server pin — that is a cache-pull client concern, warned there.)

			ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			// The "listening on" line is emitted by RunServe AFTER net.Listen
			// succeeds, so a bind failure no longer prints a misleading line.
			return mcpserver.RunServe(ctx, st, addr, tlsCert, tlsKey, serveSwitchOpts(cmd))
		},
	}
	c.Flags().StringVar(&addr, "addr", "127.0.0.1:7878", "listen address (use 0.0.0.0:port or a VLAN IP for remote agents)")
	c.Flags().StringVar(&tlsCert, "tls-cert", "", "path to a TLS cert (optional; if omitted, a self-signed cert is auto-generated on first start)")
	c.Flags().StringVar(&tlsKey, "tls-key", "", "path to a TLS key (required only when --tls-cert is set)")
	// Plan 42 批1 T6: explicit switch overrides. The VALUE only counts when
	// the flag was actually passed (Flags().Changed → non-nil *bool in
	// ServeOpts); otherwise env SSHMGR_SERVE_* → store serve.* → default(on)
	// decide. Defaults below are cosmetic (help text only).
	c.Flags().BoolVar(&pairing, "pairing", true, "explicitly enable/disable the SAS pairing surface (default resolved from env SSHMGR_SERVE_PAIRING, then store setting serve.pairing, then on)")
	c.Flags().BoolVar(&discovery, "discovery", true, "explicitly enable/disable UDP discovery on udp/7878 (default resolved from env SSHMGR_SERVE_DISCOVERY, then store setting serve.discovery, then on)")
	c.Flags().BoolVar(&metaEdit, "metadata-edit", true, "explicitly enable/disable client metadata editing via POST /server-metadata (default resolved from env SSHMGR_SERVE_METADATA_EDIT, then store setting serve.metadata_edit, then on)")

	// Subcommands (install/uninstall/status) wrap the foreground RunE above as
	// a managed background service via github.com/kardianos/service (Windows
	// Service / systemd / launchd). See serve_service.go. Cobra allows a
	// parent command with its own RunE to also have subcommands.
	// (`serve bind` retired with Plan 42 批1 T1: the tunnel-whitelist command
	// only served the ②a MCP-over-HTTP agent surface, which is removed.)
	c.AddCommand(newServeInstallCmd(), newServeUninstallCmd(), newServeStatusCmd(), newServeCertInfoCmd(), newServePairCmd(), newServeAdminCmd(), newServeSetupCmd())
	return c
}

// newServeCertInfoCmd prints the TLS certificate and private-key paths plus the
// certificate's SubjectPublicKeyInfo fingerprint that clients pin. An installed
// serve service registered with --tls-cert takes precedence; otherwise the
// default generated certificate is read (and created on first run).
func newServeCertInfoCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "cert-info",
		Short: "Print the TLS certificate fingerprint the serve service uses",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runServeCertInfo(cmd.OutOrStdout(), cmd.OutOrStderr())
		},
	}
}

func runServeCertInfo(out, warningOut io.Writer) error {
	if pr := serveServiceProbe(buildinfo.ServeServiceName); pr.State == updater.ProbeInstalled {
		certPath, keyPath, err := registeredServeTLSFiles(buildinfo.ServeServiceName)
		switch {
		case err != nil:
			fmt.Fprintf(warningOut, "警告: 读取服务 %s 的证书参数失败，改用默认证书路径：%v\n", buildinfo.ServeServiceName, err)
		case certPath != "":
			fp, err := mcpserver.ServeCertificateFingerprint(certPath, keyPath)
			if err != nil {
				return fmt.Errorf("读取服务自定义证书 %s 失败: %w", certPath, err)
			}
			fmt.Fprintf(out, "serve cert: %s\nserve key: %s\nfingerprint: %s\n", certPath, keyPath, fp)
			fmt.Fprintf(out, "服务使用自定义证书：%s\n", certPath)
			return nil
		}
	} else if pr.State == updater.ProbeMechanismErr {
		fmt.Fprintf(warningOut, "警告: 无法确认服务 %s 是否安装，改用默认证书路径：%s\n", buildinfo.ServeServiceName, pr.Desc)
	}

	certPath, keyPath, fp, err := mcpserver.LoadOrCreateServeCert()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "serve cert: %s\nserve key: %s\nfingerprint: %s\n", certPath, keyPath, fp)
	return nil
}

// serveSwitchOpts lifts --pairing/--discovery into mcpserver.ServeOpts
// (Plan 42 批1 T6): a flag passed on the command line (Flags().Changed) yields
// a non-nil *bool carrying its value; an absent flag yields nil so the env →
// store → default layers decide. This is the ONLY explicitness channel — the
// default value of a cobra bool flag must never count as "explicitly set".
func serveSwitchOpts(cmd *cobra.Command) mcpserver.ServeOpts {
	return mcpserver.ServeOpts{
		PairingFlag:             flagBoolIfChanged(cmd, "pairing"),
		DiscoveryFlag:           flagBoolIfChanged(cmd, "discovery"),
		MetadataEditFlag:        flagBoolIfChanged(cmd, "metadata-edit"),
		ServiceRestarterFactory: newServeServiceRestarter,
	}
}

// newServeServiceRestarter 复用 kardianos/service 现有抽象构造 serve 服务的
// 重启句柄；不在 Web UI 层写任何平台专属服务管理命令。
func newServeServiceRestarter() (ops.ServiceRestarter, error) {
	return serviceNew(&program{}, &service.Config{
		Name:   serveServiceName,
		Option: platformServiceOptions(),
	})
}

// flagBoolIfChanged returns the flag's value only when it was explicitly set
// on the command line.
func flagBoolIfChanged(cmd *cobra.Command, name string) *bool {
	f := cmd.Flags().Lookup(name)
	if f == nil || !f.Changed {
		return nil
	}
	v, err := strconv.ParseBool(f.Value.String())
	if err != nil {
		return nil // unreachable for cobra bool flags; defended anyway
	}
	return &v
}

// runServeAsService hands control to kardianos: it constructs the program with
// the cobra-supplied addr/tls, builds the service.Config, and calls svc.Run()
// which BLOCKS until the service manager signals stop (at which point
// program.Stop fires → RunServe's ctx is cancelled → RunServe returns →
// svc.Run returns → this function returns and the binary exits).
//
// The vault is opened INSIDE program.run (not here) because:
//  1. Start must return quickly (the service manager counts Start's return as
//     "service started"); opening the vault synchronously here would race the
//     manager's startup timeout if the keychain / DPAPI decrypt is slow.
//  2. A vault-open failure should be logged by the program goroutine (so it
//     lands in the service's log sink) rather than surfacing as a svc.Run
//     error code that the manager interprets as "failed to start".
//
// We do NOT consult SSHMGR_MASTERKEY_HEX here: the env is a dev/test affordance
// and a service-managed process inherits a clean environment from the service
// manager (no shell rc files), so the env tier is unreliable in this path.
// Production relies on the FileKeyProvider file (vault.OpenStore(program.run)).
func runServeAsService(addr, tlsCert, tlsKey string, opts mcpserver.ServeOpts) error {
	cfg := &service.Config{
		Name:        serveServiceName,
		DisplayName: serveDisplayName,
		Description: serveDescription,
		// Executable + Arguments are not needed at Run time — kardianos reads
		// them only for Install. We DO need Name + the platform Option keys so
		// the service is constructed against the right platform backend.
		Option: platformServiceOptions(),
	}
	prg := &program{addr: addr, tlsCert: tlsCert, tlsKey: tlsKey, opts: opts}
	s, err := service.New(prg, cfg)
	if err != nil {
		// No service system detected (e.g. Linux container without systemd
		// that somehow reached this branch — should not happen because
		// Interactive() returns true there, but defended anyway). Fall through
		// to the foreground path by returning a clear error.
		return fmt.Errorf("construct service: %w", err)
	}
	// svc.Run blocks until Stop. The returned error (if any) is the start/stop
	// error surfaced by the program's Start/Stop callbacks.
	return s.Run()
}
