# 详细参考

这一篇汇总全部 MCP 工具、命令行、安全模型、多机部署和环境变量，供查阅，大部分是英文。第一次使用请看[单机版新手教程](./quickstart-single-machine.md)，返回[项目首页](../README.md)。

**目录**：[MCP 工具](#what-the-agent-gets-the-mcp-tools) · [安全模型](#the-security-model-the-iron-rule) · [命令行快速开始](#quickstart) · [管理服务器和令牌](#managing-servers--projects-owner-cli) · [Web 管理界面](#web-管理界面sshmgr-ui) · [多机部署](#multi-machine-bridge-posture-on-a-vlan) · [环境变量](#environment-variables) · [不支持的功能](#whats-not-supported-deliberate-scope) · [验证情况](#proven) · [版本历史](#status)

---

## What the agent gets (the MCP tools)

The MCP server exposes these tools — **ssh-functional-equivalent for operating a server** (interactive shell is intentionally not provided):

| Tool | Like | What it does |
|---|---|---|
| `list_servers` | — | List the servers the agent may use (`id` / `name` / `host` (`"hidden"` by default; owner opts in per server) / `user` / `has_sudo`, plus owner-provided context: role, services, hardware, caveats, tags, description, and machine-map registration fields `device` / `site` (the machine's registered location, full path) / `networks`). Registration fields only describe the machine map and do not mean a server is currently reachable. Always call first — the agent learns real server ids here. Never includes credentials or machine-map addresses. |
| `query_topology` | — | Read-only neighborhood view from one registered origin. `from` accepts `self` (the device of the current sshmgr instance) or an authorized server id. The result lists the origin's networks, then neighbors in the same physical local-area network, devices in linked local-area networks (a directed link from an origin network to a physical local-area network), virtual-local-area-network-only neighbors, devices with no known route, and unregistered authorized servers. Each reachable line shows its route basis (`同一局域网` / `互通的局域网` / `虚拟局域网`) and the latest locally stored probe observation; routes default to same physical LAN, linked LAN, then virtual LAN and are reordered by measured connect times (clearly slower routes and routes that failed within the last 10 minutes go last). With `to`, the tool lists every known route and marks the one real dialing would try first (`实际会选`) or the recommended route (for unmanaged devices); a target with no known route prints `没有已知线路，不可达。可以让 owner 在机器地图里点自动整理`. The query itself never probes, opens SSH, writes audit records, or changes the snapshot revision. When `from=self` and this machine is not set as a machine-map device yet, the tool returns `还不知道这台电脑是机器地图里的哪台设备。请 owner 打开管理页面的「机器地图」点「自动整理」，或运行 sshmgr devices local set。`. Alternatively, `from` may be an authorized server id and `to` exactly one SMB shared address (`\\server\share\path` or `smb://server/share/path`); the tool returns that server's agreed local path and whether it may mount the shared storage, without exposing mount addresses or credentials. |
| `probe_connectivity` | — | Probe TCP connect reachability and connect duration from `self` or an authorized server id to registered devices on ports (default: the server entry's port for server ids, otherwise 22; at most 10 targets after deduplication). It only probes addresses with a known route: a shared network, or a registered link from the origin network to the target's physical local-area network (same physical LAN, linked LAN, then virtual LAN by default, reordered by local measurements); targets with no known route report `没有已知线路，未探测`, and a server entry's fallback host is never probed. Duration means TCP connect time, not bandwidth. After the first reachability check, a probe run on a managed server measures each reachable address three more times sequentially and takes the median (the local origin measures once; stored with microsecond precision, remote fixed commands report whole milliseconds; display keeps one decimal below 10 ms and prints `不到 1 毫秒` below 1 ms). Probes open TCP connections only and never send login information, SMB accounts, or passwords. Results are compact, never include addresses, and are stored only in the local probe-results file of the instance that ran them. When `from` is a server id, the fixed command runs on that server without the command policy but writes an audit row. Default per-address timeout is 1.5 s (`SSHMGR_SSH_ADDRESS_TIMEOUT` overrides), total deadline 30 s, at most 5 targets concurrently; interrupted addresses are marked `探测未完成`. |
| `list_secrets` | — | Read-only discovery of secrets the agent may reference. Each compact line carries only the secret name, note, and the server names it may write to within the agent's authorization; values, value metadata, timestamps, and out-of-scope servers never appear. Optional `query` and `server` filters are combined when both are given. The future reference syntax is `{{sshmgr-secret:NAME}}`; this version does not provide writing secret values. |
| `list_shares` | — | Read-only list of the registered SMB shared storages visible in the session, with the agreed per-server mount points (PowerShell/cmd servers use the fixed drive letter like `Z:`, others use `/mnt/sshmgr/<share name>`). Each share carries its name, provider device, owner note, directory agreements, drive letter, registration version, change note, and the in-scope servers that may mount it. Each server entry carries `route` — the best registered route to the provider device: `same-lan`, `linked-lan`, `virtual-lan`, or `none` (registration only, no network access) — and, only when `route` is `none`, `route_notes` with a safe English explanation and next step (register a common network, register a linked LAN, or install the same virtual LAN software on both sides; never an address, domain name, or secret). By default, mount points are registration agreements only and the tool performs no network or SSH action; optional `live_check` runs read-only Linux/macOS mount checks (Windows is reported as not checked), and `check_server` narrows that check to one server. It never includes mount passwords, and no agent tool can register or modify shared storages. |
| `mount_share` | — | Persistently mount one registered SMB shared storage on a Linux or macOS server. sshmgr probes the provider device's TCP port 445 from the target server for each candidate address (three connects per address, median), orders candidates by same physical LAN, linked LAN, then virtual LAN by default, and then reorders by the measured results (routes clearly slower — more than twice the fastest and at least 10 ms slower — go behind; routes that failed within the last 10 minutes go last). When the target device and provider device have no known route (neither a shared network nor a registered link), the tool probes nothing, writes no configuration, and fails with an error listing both sides' networks and pointing the owner to machine-map auto-organize, the same virtual LAN software on both sides, or a shared virtual LAN address; the same applies to `shares reselect`. It writes the persistent configuration and mount password through its privileged fixed command path, and verifies the mount. The call is idempotent and never returns addresses or credentials. If a revocation marker is at least as new as the snapshot's shared-storage version, the call refuses to remount; after reauthorization, a successful mount removes that marker. The tool never unmounts, revokes, or reselects an address — those are owner CLI operations. Windows servers are rejected because command-session drive injection already covers them. |
| `exec_command` | `ssh host cmd` | Run a shell command on a server. On a POSIX, PowerShell, or cmd server's normal shell layer, owner-authorized secret environment variables are exported before your command, so you can reference `$NAME`, `$env:NAME`, or `%NAME%` respectively; values never enter the command text, policy input, audit text, or errors. `sudo=true` runs `sudo -S` for you (do **not** prepend `sudo` yourself) — the **whole** line, every `;`/`&&`/`\|` segment, executes elevated (v0.10.1+; before that only the first segment did — see compat-matrix). The result carries `sudo: {outcome, uid}`: elevation is observable, and the did-NOT-run outcomes (`auth-failed` / `sudo-start-failed` / `wrap-failed`) come back as tool errors. Command text is never rewritten; use `query_topology` to translate a shared address to the server-local path first. |
| `download_file` | `scp host:path .` | Download a remote file (size-capped; truncated output is flagged). |
| `upload_file` | `scp -r . host:path` | Upload a local file **or directory** (recursive) to the server. |
| `upload_content` | — | Write inline content (a string the agent holds) to a remote file — the **cross-machine** upload path (`upload_file` reads the broker's own filesystem; a remote-serve agent pushes its own configs/scripts here). `text` / `base64` (byte-exact) encodings, 8 MiB decoded cap, parent dirs auto-created, existing file overwritten. Filled secret placeholders trigger a best-effort delivery record after the write; the result says whether it was registered, and offline authority failures can leave gaps without rolling back the file. Content without placeholders returns no delivery-record fields. |
| `exec_context` | — | Capture the exec channel's TRUE context in one round: uid/gid/groups, tty, uid_map, LSM label, SSH provenance, process tree — call it BEFORE hypothesizing about identities or "mystery permission denied" (e.g. when sudo returns uid=0 yet a path stays EACCES). |
| `query_software_inventory` | — | Read-only query of the observed software inventory: per device, measured software items with exact versions, listening ports with exposure levels, source, collection time, and the device's collection status (including whether its inventory is stale). Eight optional filters: device, name (case-insensitive substring), exact_version (trimmed case-sensitive verbatim equality), site (including descendant sites), network (registered physical or virtual network name), minimum exposure level, category, and include_system_packages (name or exact_version includes system packages; otherwise default false). format=csv returns the same filtered result as flat CSV table text (one row per software item, UTF-8 with byte order mark, CRLF line endings). Visibility follows your profile; unmanaged devices never appear. On a cache client this queries the authority online and never falls back to local data. |
| `collect_software_inventory` | — | Request immediate collection for one profile-visible device. If the authority (or standalone instance) is the collector, it runs the fixed read-only command set and returns the report; if a client instance is the collector, it only registers the immediate-collection request for that instance. On a cache client the tool forwards through the authority and fails closed when the authority is unreachable. |
| `forward_port` | `ssh -L` | Open a local port forwarding to a remote service — returns `<listen_host>:<port>` (default `127.0.0.1`; non-loopback listen hosts are rejected fail-closed — multi-machine clients are loopback-only by design). |
| `close_port` | — | Close a forward when done (idle tunnels auto-close after ~10 min of no traffic; the owner can emergency-kill any tunnel, and revoke/disable tears open tunnels down within ~15s). |
| `exec_background` | — | Start a long-running command (builds, training, log tails) in the background and get a `task_id` immediately — 24h run cap, 32 tasks per project, records live only in the broker process (a broker restart loses them all). Command text is never rewritten; use `query_topology` to translate a shared address to the server-local path first. |
| `exec_output` | — | Poll a background task's incremental output (absolute byte-offset cursors per channel, long-poll `wait_seconds`, text/base64 encoding — use base64 for GBK/non-UTF-8 logs). |
| `exec_stop` | — | Stop a background task (returns immediately; kill = session close → remote SIGHUP, so `nohup`'d remote processes survive). |
| `relay_file` | — (Broker-specific — `scp serverA:file serverB:` approximates the shape but is two direct connections with credentials on both ends; the broker proxies with vault-held credentials the agent never sees) | Relay a LARGE file server-to-server through the broker, from the broker's own disk to a server, or between an ordinary server path and one SMB shared address. Ordinary paths use the resumable streaming relay through broker memory (partial + manifest; re-running completes missing chunks; destination sftp must support `posix-rename@openssh.com`). When the other endpoint is an authorized Linux or macOS server that has actually mounted the shared storage, the shared-address mode runs `cp` on that server, writes a partial file, renames it on success, and must restart from byte 0 after any interruption; it never auto-mounts and never exposes mount credentials. When that other endpoint cannot mount the shared storage, sshmgr selects an authorized, actually mounted Linux or macOS server to expose the shared address (`via` can override the physical-local-network-then-name ordering) and reuses the resumable streaming relay; Windows cannot serve as that fallback endpoint because its mapped drive exists only in a command session. Both modes return `task_id` for the `exec_output`/`exec_stop` trio and share running-destination conflict protection. |
| `reload_self` | — (bridge self-upgrade, not a server tool) | The stdio bridge's own hot-upgrade: reports this bridge process's version status (current / on-disk generation written by `sshmgr update` / latest GitHub release — one live query per call) and, when the disk holds a newer generation (upgrade or downgrade alike — the trigger is the generation counter, never a version comparison) and the bridge is idle, hot-swaps into the new binary without dropping the MCP session (busy → declined with the active list; successor fails to start → old bridge keeps serving, reason returned). Also fires on its own every ~30 s when idle. stdio bridge faces only (`sshmgr mcp` / `mcp --cache`) — the remote serve face does not carry it. Behavior details: [docs/agent-access.md](agent-access.md#桥热升级reload_self). |

Every server-touching tool is **profile-gated** (the agent only reaches servers you granted its project) and **audited** (each call logged with project, server, action, status); `exec_output` / `exec_stop` are in-process task operations (no server access, no audit row — stop 触发的终态仍由任务侧落 exec-bg-end 生命周期行). Credential bytes never appear in any tool result.

> **v0.9.0 破坏性变更**：`list_servers` 的 host 默认掩码为 `"hidden"`（`servers edit <name> --expose-host` 逐台放开）；错误文本不再包含主机地址。详见 [docs/compat-matrix.md](compat-matrix.md)。

> **v0.10.0 纯增量**：新增后台任务三件套 `exec_background` / `exec_output` / `exec_stop`（长活命令后台跑、按 offset 轮询增量、停止；任务表在 broker 进程内，重启即失）；前台 `exec_command` 新增 `effective_timeout_seconds` 回显字段（超时钳制从静默改为响式回显）。无破坏性变更——详见 [docs/compat-matrix.md](compat-matrix.md)。

---

## The security model (the iron rule)

- **Credentials** (passwords / private keys) are stored only in an **encrypted vault** — AES-256-GCM with a per-record key derived (HKDF) from a master key. The master key lives in a **fixed-path plaintext file with hardened ACL** (`master.key.plain`, Win `C:\ProgramData\ssh-manager\` / Unix `/var/lib/ssh-manager/`). This is the **L1+ threat model** (Plan 16): protects against same-machine non-privileged process accidental read; does **not** protect against admin/root or offline disk access. Applicable only for single-user, trusted-machine deployments. See [docs/threat-model.md](threat-model.md).
- The agent authenticates to the MCP with a **project token**, not a credential. The MCP server (the *broker*) holds the master key, opens the SSH connections itself, and returns only command output / file bytes / a forwarded port — **never credentials**.
- The agent's own `ssh` (if it even has a shell) **cannot log in** — there are no creds in `~/.ssh` or `ssh-agent` for it to use, so it's forced through the MCP. A residual-key guardrail warns if stray SSH credential files are detected on the host that could undermine this isolation.
- **Profiles** group servers; a **project** (token) is bound to one profile. The agent sees + reaches only its profile's servers — cross-profile access is rejected by the broker (tested adversarially against a top-tier model).

---

## Quickstart

> Fastest path: the two quickstart docs — **[single-machine](quickstart-single-machine.md)** / **[multi-machine](quickstart-multi-machine.md)**. The inline steps below are the single-machine stdio path.

Build once; then point your AI agent at it. Prefer a browser? `sshmgr ui` opens the
first-run wizard (choose this machine's role, create the vault) and then the regular
management pages — every wizard step has the command-line equivalent shown below.

```bash
# 1. Build — or skip this: grab a prebuilt binary from Releases
#          https://github.com/allanpk716/ssh-manager-mcp/releases
go build -o sshmgr ./cmd/sshmgr        # or: go install ./cmd/sshmgr

# 2. Initialize this machine as standalone (writes role.json + master key + vault; also reachable via `sshmgr ui` → 单机)
sshmgr init --role standalone

# 3. Add a server + its credential (one of --password / --key, mutually exclusive —
#    or neither for a credential-less server; optional sudo)
sshmgr servers add --name gpu-1 --host 192.168.50.10 --user deploy \
    --password '...'                 # OR: --key ~/.ssh/id_ed25519 [--key-passphrase '...]
    --sudo-password '...'            # optional: enables sudo=true on exec_command

# 4. Create a profile + grant the server to it
sshmgr profiles add team-a
sshmgr profiles grant team-a gpu-1

# 5. Create a project — prints a ONE-TIME token + the .mcp.json snippet
sshmgr projects add my-agent --profile team-a
#   Token (shown once): <TOKEN>
#   .mcp.json snippet:
#   {"mcpServers":{"ssh":{"command":"sshmgr","args":["mcp"],"env":{"SSHMGR_TOKEN":"<TOKEN>"}}}}
```

Drop that snippet into your agent's MCP config (Claude Code: `.mcp.json`; Cursor / other MCP clients: per their setup). The agent now has the SSH tools listed above plus the bridge self-upgrade tool `reload_self` (see [docs/agent-access.md](agent-access.md)), scoped to the `team-a` profile's servers.

**Settings and role inspection:** `settings ls` / `settings get <key>` / `settings set <key> <value>` / `settings unset <key>` manage the known vault settings with the same validation as the Web UI settings page; `role show` displays this machine's role, setup state, and `role.json` path. Every settings change writes a `setting.set` or `setting.unset` audit row.

**Other commands:** `servers ls` / `servers rm`, `profiles ls`, `projects ls`, `gc` (find/delete orphan credential rows — dry-run by default), `lock`, `clear` (role teardown — wipes the machine back to first-run), `doctor` (local self-check — prints a PASS/WARN/FAIL report; the vault decrypt probe first WAL-checkpoints the store via a bare keyless connection so its byte-copy is complete; exit `0` = no FAIL findings, `1` = at least one FAIL), `policy` (command policy — the [ADR 0007](adr/0007-command-policy-client-enforced-guardrail.md) guardrail that judges every agent-issued command *before* any connection is made (block / confirmation-required / allow; a backstop against catastrophic agent mistakes, not a security boundary): `policy ls` lists the rules in effect, `add` / `rm` manage custom rules, `disable` / `enable` toggle built-in default rules by id, `policy test --shell posix "…"` dry-runs the judgement — full-function on the authoritative machine, read-only listing/testing on cache clients, with `--instance <name>` to pick a named cache instance), `version`, `pair` (multi-machine one-shot enrollment — LAN discovery → SAS pairing → credentials delivered; see "Multi-machine" below). Tunnel governance (owner, on the machine holding the vault): `tunnels ls` / `tunnels kill <tunnel_id>` / `tunnels kill --project <name>` (emergency stop for live tunnels — teardown within one ~15s control tick; `kill` is surgical and does not revoke the token, `--project` only tears down what exists now — use `projects disable/revoke` to stop re-opening). Audit forensics (owner, on the machine holding the vault): `audit` reads the vault audit log, newest first (owner-only) — `--since 30m|7d|RFC3339|date`, `--server/--project <name|id>`, `--owner`, `--action/--status`, `--source/--source-ip`, `--before <audit id>`, `--limit` (0 = all), `--json` for JSONL.

**Owner access** (you, not the agent) — full access to every server using the stored creds directly:
```bash
sshmgr ssh gpu-1 nvidia-smi        # run ONE command (single, non-interactive)
```
The owner path runs a **single non-interactive command** (connect + exec share one 120-second deadline; output is uncapped; a non-zero remote exit makes the CLI exit non-zero (the code value appears in the error message)). No command → explicit error. Interactive shells are intentionally not provided — for a terminal, use your own SSH client with credentials you already hold or provision separately (they may live only in this vault).

```bash
# Audit forensics — what every agent (and owner) did, newest first
sshmgr audit --since 24h --project my-agent --status error
sshmgr audit --json --limit 0 > audit.jsonl   # twelve fields, sidecar-compatible
# On a client machine: the local audit sidecar next to one cache instance
sshmgr cache audit --instance laptop           # newest first; --limit / --json
```

Known filter values: `action` = `exec` / `download` / `upload` / `upload-content` / `forward` / `close-forward` / `exec-bg-start` / `exec-bg-end` / `relay-bg-start` / `relay-bg-end` / `exec-blocked` / `exec-confirm-required` / `exec-confirmed` / `exec-bg-blocked` / `exec-bg-confirm-required` / `exec-bg-confirmed` (command-policy verdicts on agent-issued commands) + owner-side `project.add` / `project.rotate` / `project.disable` / `project.enable` / `project.revoke` / `project.delete` / `policy-rule.add` / `policy-rule.rm` / `policy-rule.disable` / `policy-rule.enable`; `status` = `ok` / `error` / `timeout` / `cancelled` / `denied` / `auth_error` / `hostkey_mismatch` / `connect_error` / `no_credential` / `no_sudo` / `bind_denied` (command-policy rows `exec-blocked` / `exec-confirm-required` / `exec-confirmed` and their `exec-bg-*` twins carry the hit **rule id** in the `status` column instead). The sets evolve across versions; unknown filter values silently match nothing (empty result, never an error).

Human-mode output notes: the server / project columns render four ways — the entity's name, `(none)` (no server context, e.g. project-level owner actions), `(owner)` (no project = an owner action), or `id…(deleted)` for a row that has outlived its entity. Dynamic text (commands, entity names) is escape-notated for the terminal: control / invisible characters render as `\n`, `\x1b`, `\u202e`-style sequences, and a literal backslash becomes `\\` (the notation is reversible); seeing a bidi escape such as `\u202e` means the original command carried a direction override — don't trust the visual order of that line. `exit=0` is ambiguous by design: a failure that never produced an exit code (connect-time) and a command that ran and exited 0 both display `exit=0` — read the `status` column to tell them apart. `--limit 0` prints a stderr warning that `audit_log` has no auto-cleanup and the output may be large; when rows are truncated, stderr gets `showing first N rows (more exist) — use --limit 0 for full output` (JSON mode emits rows only, no stderr chatter).

---

## Managing servers & projects (owner CLI)

The owner CLI is how you record servers, group them, and grant an agent access. Each server carries structured metadata (`--role` / `--services` / `--hardware` / `--special-handling`) plus free-text `--description` and `--tags` — **all shown to the agent** via `list_servers` so it can act on each box safely. Where a machine lives is expressed by its machine-map location, not server metadata. ⚠️ Never put secrets in these fields: they enter the agent's context (and the upstream LLM provider) on every call. As a backstop, every metadata write path (add / edit / import / Web UI) prints a **non-blocking advisory warning** when a field matches one of 9 known secret shapes (8 token prefixes like `sk-` / `ghp_` / `AKIA` + a tightened PEM rule) — a hint, not a verdict, and it never echoes the content. See [`docs/managing-servers.md`](managing-servers.md).

```bash
# Edit a server in place: pass any subset of fields — the server id + profile bindings are preserved.
sshmgr servers edit gpu-1 --hardware "8x A100 80GB, CUDA 12"   # structured field (agent-visible)
sshmgr servers edit gpu-1 --host 192.168.50.20 --port 2222     # re-point host/port
sshmgr servers edit gpu-1 --password '...'                     # re-credential (or --key)
sshmgr servers edit gpu-1 --clear-credential                   # strip credentials → credential-less (exclusive action)
sshmgr servers ls                                                # lists name + role + caveats

# Bulk-import your existing ~/.ssh/config instead of typing servers one by one
sshmgr servers import --dry-run            # preview: what would be imported / skipped
sshmgr servers import --profile team-a     # import + grant every imported server in one go

# See what an agent can reach, and manage its lifecycle.
sshmgr projects show my-agent        # agent → profile → granted servers (no secrets)
sshmgr projects rotate my-agent      # re-key the token (old token dies; prints a new one + .mcp.json)
sshmgr projects disable my-agent     # suspend (token rejected until enable)
sshmgr projects enable  my-agent     # resume
sshmgr projects revoke  my-agent     # permanent (token rejected; hidden from ls)
sshmgr projects ls [--all]           # status column; --all includes revoked
```

**Lifecycle:** `rotate` / `disable` / `enable` / `revoke` take effect **at the agent's next `mcp` spawn in stdio mode** (`VerifyToken` admits only `active` projects — a currently-running local session keeps access until Claude Code restarts its MCP child, by design); on multi-machine clients a revoked project disappears with the next snapshot refresh (≤30min) and a revoked device code triggers local cache destruction on the next pull (pinned-401 quarantine). Already-open `forward_port` tunnels are torn down within ~15s of `disable`/`revoke` (one control tick — Plan 35; the owner also has the `tunnels kill` emergency stop). Offline caches: once a device code is revoked, the device's next pull (≤30min lazy cadence, pinned-401) **destroys its local cache in place** (Plan 34 — DEK + device code + snapshot + meta, quarantine trace left behind); a device that never comes back online is cut by the `max_offline` hard cap (pair-issued default 24h) and can only be fully cut by rotating the server credentials themselves. Full breakdown: `docs/agent-access.md` 断连语义 + `docs/agent-tools.md` 吊销三路径. `rotate` keeps the same project id + profile; only the token changes. `revoke` is a soft delete — the token is dead and the project is hidden from `ls`, but the audit row is kept. Every lifecycle action is written to the audit log.

### Machine map and network links (`networks`, `sites`, `devices` owner CLI)

The machine map (`机器地图`) groups machines by location and physical local-area network. It replaces the old draggable topology map and merges the old 地点与网络 and 网络拓扑图 entries. In the web UI it is opened from 更多 → 机器地图; `sshmgr sites`, `sshmgr networks`, and `sshmgr devices` manage locations, networks, memberships, linked local-area networks, and unmanaged devices from the command line. Writes require the standalone or authoritative machine; a cache client is rejected.

```bash
sshmgr networks detect                          # read-only: log in to each server, identify addresses/gateways, suggest registrations and links
sshmgr networks detect --apply-defaults         # also write suggestions checked by default
sshmgr networks detect web-1 db-1 gpu-1 --apply-defaults
sshmgr networks link add --from 公司局域网 --to 机房局域网 --note "专线"   # directed: 公司局域网 can reach 机房局域网
sshmgr networks link add --from 公司局域网 --to 机房局域网 --both           # both directions in one transaction
sshmgr networks link ls                         # list directed linked-LAN registrations
sshmgr networks link rm --from 公司局域网 --to 机房局域网 --both
```

- `networks detect` logs in to each machine with fixed read-only commands and reads interface addresses, the default gateway, and the gateway's hardware address. It suggests add/move/remove address, create network, fill location, and linked-LAN registration changes; nothing is written unless `--apply-defaults` is given, and only default-checked suggestions are written. Link suggestions that depend on a new network whose suggestion is not selected are skipped. Machines with the same subnet but different gateway hardware addresses are treated as different local-area networks. Example addresses: `192.168.50.20` (office LAN), `10.20.0.20` (lab LAN), `100.64.0.20` (virtual LAN).
- `networks link add --from A --to B` registers that machines in A can directly reach B; `--to` must be a physical local-area network, A may be physical or virtual, and `--both` registers both directions atomically. `ls` prints the directed links (and notes). `rm` removes the given direction, or both with `--both`.

### Shared storages (`shares` owner CLI)

Shared-storage mounts are owner-managed. The mount tool available to agents can mount or update a mount, but cannot unmount it, revoke permission, or reselect its address. The commands below require this machine to hold the unlocked writable vault (standalone or the authoritative machine); a cache client is rejected.

```bash
sshmgr shares add datasets --device nas --address 192.168.50.30 \
  --user smbuser --password-secret nas-password --drive D --note "训练数据集" \
  --server web-1 --server db-1                          # one-page setup: checks 445 from each server before saving
sshmgr shares add datasets --device nas --address 10.20.0.30 \
  --user smbuser --password-secret nas-password --drive D --note "训练数据集" \
  --server gpu-1 --skip-check                           # skip the pre-save reach check
sshmgr shares unmount datasets web-1 --yes              # remove persistent config, then unmount
sshmgr shares revoke datasets web-1 --unmount --yes     # revoke permission, clean config, unmount
sshmgr shares revoke datasets web-1 --unmount \
  --new-password-from-file <path-to-new-password-file> --yes
sshmgr shares reselect datasets web-1 --yes             # prefer a reachable physical local-area-network address again
sshmgr shares residue datasets                            # read-only leftover check for one share
sshmgr shares residue                                     # read-only leftover check for every share
```

- `shares add --server` is the command-line equivalent of the web one-page setup. With one or more `--server` entries it checks TCP port 445 from each selected server to the network-drive address before saving (5 servers concurrently, 15 s each), prints each server's conclusion and recommended route, and refuses to save if any server is unreachable unless `--skip-check` is given. A reachable server with no shared network or registered link causes the measured linked-LAN registration to be saved in the same transaction. `--address` gives the network-drive address for this flow; when omitted it uses the first registered address of `--device`. Without `--server` the command registers the share without a reach check.
- `shares reselect` and the agent's `mount_share` now select the same way: default candidate order is same physical local-area network, linked local-area network, then virtual local-area network (registration order for ties), then the server-side TCP 445 measurements reorder candidates — routes that take more than twice the fastest route's duration and at least 10 ms longer go behind, and routes that failed within the last 10 minutes go last. When there is no known route, the command reports no known route with both sides' networks and writes no configuration.
- `unmount` affects Linux and macOS only. It deletes the sshmgr credential/configuration entry first. On macOS it reloads autofs immediately after deleting the map entry, then attempts to unmount `/mnt/sshmgr/<share>`; on Linux it unmounts after deleting `/etc/fstab` and the credential file. If no configuration entry exists, it still cleans a leftover credential file, configuration entry, or mount for that share; only an entry, credential, and mount that are all absent are reported as not managed. If processes keep the mount busy, their process IDs, users, and command names are listed and the mount is preserved; add `--force` to force unmounting. If the server is still in the share's mountable range, an agent may mount it again — revoke permission for a durable removal. If the server is out of range or the registration was deleted, sshmgr writes a secret-free revocation marker.
- `revoke` first removes the server from the mount password secret's writable-server list in one transaction. After that commit it attempts to remove Linux/macOS persistent configuration and write the revocation marker; a server that was never mounted also receives the marker. `--unmount` additionally unmounts (again with busy-process reporting and optional `--force`). Connection failure is reported immediately with a structured failed result and a non-zero exit status, but the registration change remains and the command still prints the `shares residue` / `shares unmount` follow-up and all password-change reminders. A new password may be supplied only from standard input (`--new-password-stdin`) or a file (`--new-password-from-file`); changing it in the same transaction bumps the shared-storage version once and prints which remaining Linux/macOS servers need an agent-driven `mount_share` update.
- Revoking on Windows makes no SSH connection. Clients stop injecting the registered drive letter after snapshot synchronization (online clients by the next default refresh within five minutes; an executing command keeps its injected drive until it finishes; a long-offline client keeps injecting until it synchronizes). Stopping injection is a guardrail, not a security boundary — changing the shared-storage mount password is the real revocation action, and manually added desktop connections also need the new password.
- `reselect` works only on a Linux/macOS server that remains mountable. It evaluates candidates exactly as `mount_share` does (same physical local-area network, linked local-area network, virtual local-area network, registration order for ties, then the measured Server Message Block TCP port 445 reachability from the target). It reports “best address unchanged” when no change is needed, preserves the old address/configuration/mount when the mount is busy, and uses `--force` to unmount forcibly and mount again.
- `residue` is read-only and covers every Linux/macOS server entry in the vault (at most four servers concurrently). It reports credentials, configuration, mounts, and revocation markers for shares that are unregistered or no longer mountable on that server, and prints the full `shares unmount` cleanup command for each actual leftover. A marker-only result is the expected state after revocation; unreachable servers are listed as unchecked, and Windows servers are skipped because sshmgr leaves nothing persistent there.
- `shares rm` removes only the registration and does not contact servers. Afterward, use `shares residue` and `shares unmount` to find and clean leftovers. Deleting the provider device through `devices rm` performs the remote revocation step for listed Linux/macOS mountable servers whose entries survive the deletion (without forcing); Windows servers stop injection after snapshot synchronization. A server entry deleted together with the provider device is marked “not cleaned” because it can no longer be dialed — the preview tells the owner to run `shares unmount <share> <server>` first if cleanup is needed. Remote failures do not roll back the registration deletion.

**Back up / migrate the whole vault:** `sshmgr export` / `import` — a portable, passphrase-encrypted file (backup / migration / disaster recovery). Full guide (中文): [`docs/backup-restore.md`](backup-restore.md).

---

## Web 管理界面（`sshmgr ui`）

一条命令的浏览器管理界面：初始化向导、服务器 / 访问授权 / 机密项 / 运维页面、权威端**配对批准**都在里面。同一个二进制，按本机状态自动决定去向；每一步人工操作都有命令行等价面。各页面 / 设备码 / token 谁是谁的**概念模型图解**（仓库隐喻，中文）：[`docs/concepts.md`](concepts.md)。

### 首次初始化（空机器）

```bash
sshmgr ui
```

空机器运行后，会在本机回环地址的随机端口启动**初始化向导**（终端打印带一次性启动令牌的网址并自动打开浏览器；只监听 `127.0.0.1`，命令退出即停）。第一步选角色：**单机**（一台机器自持 vault） / **权威端**（多机部署里常驻权威 vault） / **客户端**（只持本地只读快照）。

- 选**单机**：创建本机数据并提示备份密钥文件，然后进入主页，按「添加服务器 → 连接 AI 助手 → 试一下」三步走完即可用；权限分组、密码与密钥等高级功能收在「更多」里，用法见 [`docs/advanced-single-machine.md`](advanced-single-machine.md)。走查见 [`docs/web-ui-single-machine.md`](web-ui-single-machine.md)。
- 选**把这台设为中心机**（权威端）：页面显示一条带程序绝对路径的提权命令 `serve setup`，在终端里运行它完成全部安装；页面检测到服务运行后显示管理页面的网址，`sshmgr ui` 随即退出。
- 选**加入已有的中心机**（客户端）：在页面里搜索中心机（或粘贴加入地址）→ 申请 → 中心机批准 → 核对 6 位数字 → 选 AI 工具自动写好配置，全程不用终端。

每步的命令行等价命令（无显示器机器 / agent 用）：

| 向导步骤 | 命令行 |
|---|---|
| 单机：建 vault | `sshmgr init --role standalone` |
| 权威端：一条命令安装（建 vault、设管理密码、决定管理页面开放范围、注册并启动系统服务；可重复运行） | `sudo sshmgr serve setup`；无人值守：`--yes --password-stdin`，选项见 [web-ui-multi-machine.md](web-ui-multi-machine.md#安装serve-setup) |
| 权威端：分步安装（与上一行等价） | `sshmgr init --role server` → `sshmgr serve admin set` → `sudo <sshmgr 绝对路径> serve install --addr 0.0.0.0:7878` |
| 客户端加入 | `sshmgr pair --instance <名字>`，或 `--url '<加入地址>'`（加入地址形如 `https://主机:7878#sha256:<证书公钥指纹>`，不用再写 `--pin`） |

中途关掉浏览器是安全暂停：再次运行 `sshmgr ui` 从未完成的步骤继续。单机正式页面的运维区另有「升级为权威端」入口（等价于 `sshmgr init --role server`，之后按提示设管理员口令并安装 serve）。

### 已初始化机器的去向

- **单机 / 客户端**：`sshmgr ui` 在本机回环地址的随机端口启动正式页面（一次性启动令牌换取会话；命令退出即停）。单机全功能可写；客户端只读查看本地快照（含连接状态、快照修订号与推荐版本），外加立即同步、切换缓存实例，修改 vault 一律到权威端 Web UI 做。
- **权威端**：正式 Web UI 由 `serve` 进程的独立 HTTPS 监听提供（管理员口令登录；尚未设口令时登录页提示在权威端主机运行 `sshmgr serve admin set`）。已初始化的权威端运行 `sshmgr ui` 不另起监听，只打印 Web UI 地址与状态。

### 旧命令 `sshmgr tui`

TUI 已删除。`sshmgr tui` 保留为隐藏命令：不论带什么参数，只打印「TUI 已删除，人工操作请用 `sshmgr ui`，命令行等价命令见 `sshmgr --help`」并以退出码 1 结束，不打开浏览器、不监听端口。

### 安全面

- **回环模式只监听 `127.0.0.1`**：单机与客户端的页面（含初始化向导）不出本机，入口网址带一次性启动令牌，并沿用 Host 检查、来源检查与 CSRF 校验。
- **凭据永不回显**：密码 / key / sudo 密码的输入框全程掩码；已设凭据只显示「已设置」，输入新值即更换，不为确认而回显旧值。
- **token / 设备码一次性展示**：显示一次，关闭后不可再查（与 CLI 的 shown-once 语义一致）。
- **客户端零远程写**：客户端页面的任何操作都不会写权威端。

页面走查与典型任务见 [docs/web-ui-single-machine.md](web-ui-single-machine.md) / [docs/web-ui-multi-machine.md](web-ui-multi-machine.md)。

---

## Multi-machine: bridge posture (on a VLAN)

> **Quickstart:** [`docs/quickstart-multi-machine.md`](quickstart-multi-machine.md) · **Full guide (中文):** [`docs/multi-machine.md`](multi-machine.md) · **Mode overview:** [`docs/deployment-modes.md`](deployment-modes.md)

By default the broker runs **in-process** inside the MCP server the agent spawns (no daemon). For **several machines sharing one authoritative vault** — e.g. you work across multiple boxes on a home/VLAN network — run the authoritative vault as a resident service on one trusted host and enroll each work machine with **`sshmgr pair`** (one command: LAN discovery → SAS pairing → credentials delivered → first pull → ready-to-paste `.mcp.json` artifact).

```bash
# On the trusted VLAN host (the authoritative vault):
sshmgr serve --addr 0.0.0.0:7878
# → sshmgr serve: listening on 0.0.0.0:7878 (tls=auto)
# → auto-TLS cert (self-signed). client pin: sha256:...
# → sshmgr serve: discovery: udp/7878 (on)

# On each work machine (after installing the binary):
sshmgr pair --instance laptop
# → owner approves in the authoritative Web UI Pairing page (or `serve pair approve laptop --profile team-a`)
# → done: agent runs from a local read-only cache
```

- **The serve is narrowed to: authoritative vault + `/snapshot` + `/pair` + the Web UI.** There is **no remote MCP surface** (the old `"type": "http"` + bearer-header direct connection was **removed** in Plan 42 批1 — non-`/snapshot`//`/pair` paths answer 404). Work-machine agents always run **locally from a read-only cache** (`mcp --cache`) and dial target servers themselves; writes (add/edit servers, approvals) belong to the **management plane**: Web UI / `serve pair` command line.
- **Auto-TLS + fingerprint pinning (no cert hassle).** On first start `serve` **auto-generates a self-signed ed25519 cert** and forces TLS from then on — no openssl, no CA distribution, no trust-store config. The cert's **SPKI fingerprint** rides the discovery offer and the sealed pairing envelope automatically; `cache pull` pins it too (first-connect verification, zero MITM window — the HPKP/Tailscale model). Pass `--tls-cert`/`--tls-key` only if you want your own cert.
- **Pairing is human-gated.** The client shows `name @ url SAS <6 digits>`; the approver compares the client-screen SAS against the approval row's name@url in the Web UI Pairing page (or with `serve pair approve`), while the serve **mechanically verifies** that the client's declared target address is actually this machine (mismatch → ⚠ + explicit override required). A direct `--url` pairing without a pin **refuses by default** (`--allow-tofu` is the explicit, unanchored escape hatch — see threat-model R12). No-pin `cache pull` hard-fails the same way; `--allow-plaintext` is the debug-only opt-out.
- **Several agents on ONE machine — named cache instances (Plan 40; lifecycle management Plan 46).** Each agent gets its own offline cache: enroll with `sshmgr pair --instance <name>` (one device code per agent). Inspect every slot with `sshmgr cache status` or `sshmgr cache instances ls` (per-row artifact/DEK existence + age, half-state and DEK-orphan slots flagged), switch slots in the client Web UI (per session, `sshmgr ui --instance <name>`), **remove an instance** with `sshmgr cache instances rm <name>` (double-root cleanup: slot dir + per-instance DEK; typed-name confirm; idempotent — the broker-side device code revoke stays a separate, manual step), and persist each instance's offline cap independently with `sshmgr cache config [--instance <name>] --max-offline 24h` (priority env > file > off). Instances live under `instances/<name>/` with a **per-instance DEK** — one instance's leaked material does not decrypt another's cache. Full guide (中文): [`docs/multi-machine.md`](multi-machine.md) 「多实例（同机多 agent）」.
- **First trust for broker-unreachable targets (Plan 48).** A target only a work machine can reach (the broker has no route to it) no longer deadlocks on first connect: the cache client **forwards** the presented host key to the broker (`POST /pin-hostkey` — same device-code gate, insert-only, audited), the anchor lands in the authoritative vault, and the handshake completes on the first try. With the broker unreachable it fails closed with the presented fingerprint and two remedies (retry while online, or the owner pins out-of-band: `sshmgr servers pin-hostkey <name> --fingerprint SHA256:…`). Owner forensics: `servers pin-hostkey --list` (orphan anchors flagged) / `--clear` / `--clear --hostport`. Mixed-version note: an old (< v0.15.0) client reports a legitimate fingerprint anchor as "possible MITM" — upgrading fixes it. Full guide (中文): [`docs/multi-machine.md`](multi-machine.md) 「主机密钥锚定」.
- **Shutdown.** `Ctrl+C` (`SIGINT`) / `SIGTERM` → graceful drain.

> **⚠️ Breaking change / migration order (Plan 42 批1).** The serve no longer accepts MCP-over-HTTP: old `"type": "http"` `.mcp.json` entries answer **404** after the upgrade. Migrate existing setups in **three steps**: ① migrate each legacy machine to the bridge posture **on the old serve** (manual path: `cache-tokens add` + `projects add` + `cache pull` + hand-written `.mcp.json` — clients ≥ v0.10.1 first); ② upgrade serve (precondition: all clients already bridged); ③ from then on every new machine uses `sshmgr pair`. The iron rule stands: **upgrade all clients first, restart serve last.** Full runbooks in [`docs/multi-machine.md`](multi-machine.md) + [`docs/compat-matrix.md`](compat-matrix.md).

---

## Environment variables

目前定义的用户可配环境变量：

| 变量 | 默认 / 语法 | 说明 |
|---|---|---|
| `SSHMGR_CACHE_MAX_OFFLINE` | Go duration（≥1h；unset/`0` 关，**默认关**） | 离线缓存到龄自废：超龄的下次 load/spawn 销毁本地 cache（服务器 Date 锚 + 1h 时钟容差）。优先级 env > `cache.config.json` > 关——v0.11 起可 `cache pull --max-offline 24h` 把上限持久化进每实例的 `cache.config.json`。详见 docs/multi-machine.md |
| `SSHMGR_UPDATE_BASE` | 默认 `https://api.github.com`；自定义基址 = 换信任白名单（镜像须照搬 GitHub 的 URL 路径布局）；非环回强制 https，环回 http 仅测试假源 | 自更新基址（`sshmgr update`，Plan 44）：镜像/内网换源 seam；生效 base 恒在 update 证据行显示，非默认时醒目标记 |
| `SSHMGR_TRANSFER_CHUNK` | 缺省 `268435456`（256 MiB）；可解析十进制字节值，合法域 `[16777216, 1073741824]`（[16 MiB, 1 GiB]） | relay_file 块大小（Plan 47）：非法/越界 → **broker 拒绝启动**（fail-closed）。续传两端块网格必须一致——改过此值的重跑会被拒（指引还原或 `fresh=true`） |
| `SSHMGR_TRANSFER_PARALLEL` | 只接受缺省/unset 或 `1` | relay_file 并行块传输 seam（Plan 47）：**v1 单流，非 `1` → broker 拒绝启动**（"reserved for a future version"）；名称与 v2 终态钳域 `[1,8]` 已冻结，放开零迁移 |

---

## Do I need an LLM API key?

**No.** ssh-manager-mcp is a **credential broker**, not an LLM client — it never calls any LLM API. It only needs the master key (to unlock the vault) + a project token (so the agent authenticates). The LLM key is the **agent's** business (your Claude Code / Cursor already has its own) and is entirely unrelated to this project.

---

## What's NOT supported (deliberate scope)

- **Interactive shell** (`ssh -t`) — the broker is one-command-per-call. Chain commands with `&&` / `;` if you need a sequence. The agent's value is automatable operations, not a terminal session.
- **Recursive directory download** — `download_file` is single-file. For a directory tree, `exec_command` a `tar` on the remote and download the tar.
- **Remote (`-R`) / dynamic (`-D`) port forwarding** — only local (`-L`) is provided.

---

## Proven

- **Layer 1 — SSH-client conformance (spec §13):** the broker's handcrafted SSH client (built on `golang.org/x/crypto/ssh`) is **byte-for-byte equivalent to OpenSSH** across auth methods (password / RSA / Ed25519 / ECDSA / encrypted), sudo (`sudo -S`), host-key handling, and — as of Plan 6 — **file transfer + local port forwarding**. Verified by differential tests against real `openssh` in Docker (`upload` vs `scp -r`; `forward` vs `ssh -L`). See [`docs/ssh-conformance/`](ssh-conformance/).
- **Layer 2 — Agent usability (spec §12):** a real **Claude Code agent** (driven headless via `claude -p`) completes server-operation tasks through the tools, with the iron rule **holding against a top-tier model** (claude-fable-5): zero credential leaks through the broker tool surface, zero cross-profile escapes, across the full task suite (check GPU, install packages, read root-owned logs, transfer files, resist prompt injection). See [`docs/eval/`](eval/).

---

## Status

Plans 1–6 delivered: encrypted vault → in-process SSH broker → MCP server with profile enforcement → §13 SSH conformance → §12 agent-usability eval (judge + regression gate + nightly CI) → SFTP download → **upload (`scp -r`) + local port forward (`-L`)**.

Carry-forwards (deferred, non-blocking): `context.Context` cancellation threaded through the broker; a server-side exec-timeout cap.

**Plan 10 — `serve` mode:** run the broker as an authenticated HTTP MCP server so agents on other VLAN machines share one authoritative vault. Phase 1 of multi-machine support (remote live access). **Plan 12 — offline read-only cache:** each work machine pulls an encrypted read-only snapshot of its bound profile's authorized servers (`cache pull`, scoped per device code since Plan 39) and can run the broker from it (`mcp --cache`) when the server is unreachable. Vault replication and Synology backup are later phases. See "Multi-machine" above and [`docs/multi-machine.md`](multi-machine.md#离线只读缓存plan-12).

**v0.7.0 (Plan 20) — ssh-config import & hygiene hardening:**

- **`servers import`** — bulk-import `~/.ssh/config` hosts (CLI `--file` / `--dry-run` / `--profile`; Web UI 服务器页「导入 SSH 配置」): vault-conflict skips make it idempotent, identical key files within one batch mint **one** credential row, encrypted keys import as-is with a needs-passphrase ⚠, and the Web UI walks a per-server supplement loop after import. See [`docs/managing-servers.md`](managing-servers.md#批量导入servers-import).
- **Credential-less server model** — `servers add` / import may record a server with **no** credential (`--password` / `--key` optional, still mutually exclusive); `exec_command` on such a server fails **before** connecting with an error carrying the `servers edit` fix hint (audit `no_credential`); the Web UI flags them 「需要注意」 (filter with 「只看需要注意」).
- **`SSHMGR_TOKEN` env channel** — the project token can now ride the environment instead of argv (flag parity: `--token` still works); every `.mcp.json` generator (`projects add` / `rotate`, Web UI, wizard) now emits the `env` form. **Snippet shape changed**: previously copied `--token`-in-`args` snippets keep working, but regenerate when you next rotate.
- **`gc`** — find (and with `--apply`, delete) credential rows no server references via either column; dry-run by default; servers, host keys, and cache tokens are never touched.
- **Tunnel half-close** — `forward_port` tunnels propagate a directional EOF (`CloseWrite`) instead of tearing down both directions, so half-closing protocols (e.g. `shutdown(SHUT_WR)`) no longer kill the peer's reply.
- **`SSHMGR_SSH_HOST_KEY_ALGORITHMS` knob** — opt into legacy host-key algorithms (`ssh-rsa`, …) for old boxes; typo = fail-closed before any connect. See [`docs/managing-servers.md`](managing-servers.md#连老机器需要-ssh-rsa).
- **Single build-version source** — CLI `version` and the MCP `serverInfo` now report the same ldflags-injected version.

Design spec: [`docs/superpowers/specs/2026-08-08-ssh-key-manager-mcp-design.md`](superpowers/specs/2026-08-08-ssh-key-manager-mcp-design.md).
