# 多机部署（一台服务器常驻权威 vault，多台机器共用）

> **适用场景**：你在**多台电脑**上开发/办公（同一个内网或虚拟局域网 VLAN），想让所有机器上的 AI agent 共用**同一份** SSH 服务器清单——凭据只存在一台权威 broker 上，工作机只持本地只读缓存。
>
> **单台机器不需要本篇**——直接用默认的 stdio 模式（见 [getting-started.md](./getting-started.md)）。多机形态是给"多机共用"这个场景的可选项。
>
> **Plan 42 批1 起的形态**（随下个发版）：serve 收窄为**权威 vault + `/snapshot` 拉取 + `/pair` 配对**（另由 serve 进程的独立监听提供 Web UI 管理）——远程 MCP-over-HTTP（旧 ②a）已**移除**（根路径 404）。工作机 agent 一律走**本地只读缓存**（`mcp --cache`，只读 + 执行）；新机入网 = `sshmgr pair` 一条龙。多机 agent **只读 + 执行**，写操作只在管理面（权威端 Web UI / `serve pair` 命令行）。

---

## 该用哪种模式？（先看这张表）

| | **stdio（默认 · 单机）** | **多机部署（可选 · 多机）** |
|---|---|---|
| broker 跑在哪 | Claude Code **按需 spawn** 的本地子进程 | 你**手动启动并常驻**的一台 VLAN 服务器 |
| agent 怎么连 | 本地 stdio | **pair 一条龙入网 → 本地只读缓存**（`mcp --cache`）；无远程 MCP 面 |
| 凭据放在哪 | 本机（自包含） | **只在服务器上**；工作机仅加密只读快照（cache.bin+DEK） |
| agent 可写吗 | ✅（本机 vault） | ❌ **只读快照**（写操作 `ErrReadOnly`——写只在管理面） |
| 离线能用吗 | ✅ 是（本机自包含） | ✅ 是（缓存本就为断网兜底而设计；保鲜 ≤30min 需在线） |
| 重启后要管吗 | 不用（客户端自动拉起） | 要（你得让 serve 常驻 / 开机自启） |
| 适合 | 单台机器 | 多台机器共用一份清单 |
| 配置复杂度 | 最低 | 中（要常驻服务；工作机侧 = 一条 `pair` 命令） |

**默认选 stdio。** 只有"多台机器要共用同一份服务器清单"时才上多机形态。

> 一句话分辨：**broker 是"按需拉起的子进程"（stdio）还是"你常驻的服务"（多机桥）。** 这是两种模式最根本的运营差异，下面的架构会展开。

---

## 架构

```
   多机（经桥接入）                         单机（stdio · 默认）

 ┌──工作机 A──┐  ┌──工作机 B──┐         ┌───你的机器───┐
 │  Claude    │  │  Claude    │         │  Claude      │
 │  Code      │  │  Code      │         │  Code        │
 │ (mcp --cache)│ │ (mcp --cache)│      │ （spawn 子进程）│
 └─────┬──────┘  └─────┬──────┘         └───────┬───────┘
       │ pair 入网 + 保鲜拉取（TLS+指纹钉死）      │ stdio
       │ 命令执行不走这条线 ▼                    ▼
      ┌──────────────────┐            ┌──────────────────┐
      │ VLAN 服务器       │            │ 本机              │
      │ sshmgr serve │            │ sshmgr mcp   │
      │  （常驻进程）      │            │  （按需子进程）     │
      │  权威 vault+/snapshot │        │  ┌────────────┐  │
      │  +/pair（+批2 /ui）│           │  │ vault+DEK  │  │
      │  ┌────────────┐  │            │  └────────────┘  │
      │  │ vault+DEK  │  │            └──────────────────┘
      │  └────────────┘  │                     │
      └──────────────────┘                     ▼ SSH
               （serve 不在命令路径上——               ▼
                 两形态都由 agent 侧直拨）        目标服务器
                   ▼ SSH（工作机直拨）
              目标服务器们
```

**本质区别：**

- **stdio（单机）**：Claude Code 读 `.mcp.json` 里的 `command`，**自己 spawn** `sshmgr mcp` 子进程，broker 和 Claude Code 之间走 stdio。broker 的生死 Claude Code 管；机器自包含（vault 在本机）。详见 [getting-started.md 的"重启/关机后"](./getting-started.md#重启--关机后还要做什么吗不用mcp-客户端会自动拉起)。
- **多机部署**：你在 VLAN 一台服务器上**常驻** `sshmgr serve`（权威 vault）。各工作机经 **pair 一条龙**入网（SAS 人闸 → 凭据加密下发），持一份**本地加密只读快照**，agent 的子进程 `mcp --cache` 用它干活。**凭据只在服务器上**，工作机上只有只读快照；**命令从工作机直拨目标服务器**，serve 不在命令路径上。

**鉴权（两道独立的闸，永不互通）**：

- **设备码 → `/snapshot`**：拉取该设备绑定 profile 的授权裁剪快照（Plan 39），只进 `/snapshot` 这一条 HTTP 路由；吊销后 pinned 401 触发本地缓存销毁。
- **project token → 本地 spawn 闸**：`mcp --cache` 用 `SSHMGR_TOKEN` 对**快照内随行的 projects 表**校验后放行工具面——**它不再是任何远程 MCP 凭据**（Plan 42 批1 起 serve 无 MCP 面），也不进任何 HTTP 头。
- **铁律**（每条命令前重检 `serverID ∈ profileID`）和 stdio 完全一致——多机形态没有新增任何工具、没有动 agent 表面，只是把数据源换成本地只读快照。

---

## 配置与使用

### Step 1（服务器侧，一次性）：把清单建在这台机上

在 VLAN 那台将常驻 broker 的机器上，像单机一样把服务器/profile/project 建好（命令和 stdio 完全一样，详见 [getting-started.md](./getting-started.md)）：

```bash
sshmgr unlock                                  # master key → 固定路径裸文件 (master.key.plain)
sshmgr servers add --name gpu --host 192.0.2.10 --user deploy --password '...'
sshmgr profiles add team-a && sshmgr profiles grant team-a gpu
sshmgr projects add my-agent --profile team-a  # 打印一次性 token（工作机要用，记下来）
```

### Step 2（服务器侧）：启动常驻 broker

```bash
sshmgr serve --addr 0.0.0.0:7878
# → sshmgr serve: listening on 0.0.0.0:7878 (tls=auto)
# → auto-TLS cert (self-signed). client pin: sha256:abcd1234...
# → sshmgr serve: discovery: udp/7878 (on)
```

| 选项 | 说明 |
|---|---|
| `--addr` | 监听地址。默认 `127.0.0.1:7878`（**只本机**——远程用不了）。多机场景写 `0.0.0.0:7878` 或服务器的 VLAN IP。 |
| `--tls-cert` / `--tls-key` | **可选**。不挂时（默认）serve 首次启动**自动生成一张自签 ECDSA P-256 证书**（0.22.0 前为 ed25519；已存在的证书照常沿用），落 vault 固定目录（`serve-cert.pem` / `serve-key.pem`，ACL 与 `master.key.plain` 同级）。要用自己的证书才挂这两个 flag。 |
| `--pairing` / `--discovery` | **可选**。SAS 配对面（`/pair/*`）与 UDP 发现（udp/7878）的三态开关：显式置位才参与裁决，优先级 **显式 env（`SSHMGR_SERVE_PAIRING`/`SSHMGR_SERVE_DISCOVERY`）> 显式 flag > store 设置 > 缺省 true**；store 变更 ≤5s 生效，env/flag 变更需重启 serve。 |

**自签证书 + 指纹钉死 = 零证书分发。** 自签证书首次生成时，serve 把它的 **SPKI 指纹**（`sha256:...`）打印到启动日志（`client pin:` 那行）。客户端（`pair` / `cache pull` / 工作机）用这个指纹**钉死**对端 —— 连接时校验服务器证书公钥 == 钉死的指纹，不等即拒，**首次连接即校验（零 MITM 窗口）**。无需在每台客户端装根证书。

**指纹怎么交给工作机**：pair 时代它**自动交付**——discovery 的 offer 报文自带指纹、pair 信封内也封入 spki（client 钉的正是它配对的这把 key）。手工路径（`cache-tokens add`）仍会把指纹一并打印（默认编进 `cache pull` 示例命令，形态 `<设备码>:<指纹>`）。也可用 `sshmgr serve cert-info` 随时查当前指纹；装有 serve 服务的机器会优先读服务注册时的 `--tls-cert/--tls-key` 自定义证书，未安装服务或读不到注册参数时才读默认 `serve-cert.pem`。

> ⚠️ **客户端不带指纹 = 默认拒连（hard-fail）**：`cache pull` 在没拿到指纹（env / `--pin` / token 内嵌三处都没有）时，**默认拒绝拉取**（不再静默明文）——明文是 fail-open 隐患，已改为默认安全。pair 侧同理且更紧：`--url` 直连又不带 `--pin` 时**默认拒绝**（需显式 `--allow-tofu`，见 threat-model R12）。若确需明文（连旧明文 serve 调试），显式加 `--allow-plaintext` opt-in。详见下「离线只读缓存」节。

> **新装推荐一条命令**：`sudo sshmgr serve setup`（Windows 在管理员终端里运行，不加 `sudo`）一次完成建 vault、设管理密码、决定管理页面开放范围、注册并启动系统服务，可以重复运行；图文步骤见 [quickstart-multi-machine.md](./quickstart-multi-machine.md)。下面的分步做法用于自定义证书、排查问题等场景。

**让它常驻 + 开机自启**（serve 是个长驻进程，别在前台手跑就完事）：

- **Windows / Linux / macOS**：跑 `sshmgr serve install`——程序用 [`github.com/kardianos/service`](https://github.com/kardianos/service) 自己注册系统服务（Win=Windows Service、Linux=systemd unit、macOS=launchd plist），三平台一条命令，无需手写 XML / unit / plist。详见下面「`serve install` 三平台一条龙」小节。进阶用户若偏好第三方包（NSSM / 手写 systemd / 手写 launchd），见 [getting-started 的第三方服务包小节](./getting-started.md#第三方服务包可选给不想用内置-install-的进阶用户)。

#### `serve install` 三平台一条龙（Plan 16，kardianos）

```bash
# 在已经跑过 unlock（master.key.plain 已生成）的机器上（Windows 需 admin / Linux·macOS 需 sudo）：
sshmgr serve install --addr 0.0.0.0:7878
```

（`--tls-cert/--tls-key` 可选；不挂则服务自签证书，同 Step 2。）

程序会：

1. **precheck master.key**：`master.key.plain` 存在且可读。不存在就报错让你先 `unlock`（Plan 16：master.key 是裸文件 + ACL，service 账户需能读——Windows 默认 `LocalSystem` / Linux·macOS 默认 root，目录 ACL 已含这两个）。
2. **解析二进制**：`os.Executable` 取当前 sshmgr 路径 → service 配置里写"跑这个二进制 + `serve --addr ...` 参数"。**service 用的是同一份代码同一个二进制**。
3. **加固 vault 目录 ACL**（Windows，best-effort）：`master.key.plain` 的文件 ACL 已由 `unlock` 设好（`SYSTEM` + `Administrators` + 当前用户，移除 `Users`/`Authenticated Users`/`Everyone`，禁用继承）；这一步对**目录**再做一遍 defense-in-depth。
4. **注册 + 立即启动**：kardianos 调用各平台原生 service manager（Windows SCM / systemd / launchd），`RestartOnFailure` 用各平台原生概念表达（Win `OnFailure=restart`、Linux `Restart=on-failure`、macOS `KeepAlive=true`）。重装是**幂等**的（先 best-effort 注销旧的，再装新的——支持"升级二进制后重装"的常见流程）。

配套命令：

```bash
sshmgr serve status      # 四信号：service / process / http / vault
sshmgr serve uninstall   # 停 service + 注销（不删 vault 数据）
```

`serve status` 四路独立检查：

```
service:   Running (kardianos svc.Status() —— byte 枚举，非本地化文本)
process:   running
http:      responding (401/200 = auth working)
vault:     ok
overall:   HEALTHY
```

- **service**：kardianos `svc.Status()`（Running / Stopped / Unknown / NOT INSTALLED）。**locale-independent**（Plan 15 FINDING E 的修复沿用：旧的 PowerShell `Get-ScheduledTask.State` 文本解析在 zh-CN 下挂掉，byte 枚举无此问题）。
- **process**：是否有 sshmgr 进程在跑（Win `tasklist` / POSIX 扫 `/proc/comm`）。
- **http**：bound addr 是否响应（401/200 都算活——auth 闸在工作）。
- **vault**：`master.key.plain` 是否**存在 + 可读 + 是合法的 32 字节 key**（直接文件 probe，不扫日志——catch 到缺 key / 损坏 / 长度错的 key，那种"进程在跑但 boot 时会 crash-loop"的失败模式）。

`overall` 仅在四路全过时 `HEALTHY`——任一退化都有具体哪一路的提示。

#### service 账户 + 威胁模型（重要）

service 默认账户：

| 平台 | 默认账户 | 含义 |
|---|---|---|
| Windows | `LocalSystem` | 最高权限，能读 `master.key.plain` |
| Linux | root | 同上 |
| macOS | root（sudo 跑时） | 同上 |

> ⚠️ **R3 风险**：service 账户能读 master.key = service 账户 compromise 等同于 admin compromise（R1）。这是 L1+ 模型接受的代价。完整威胁模型（R1/R2/R3 + 适用前提 + 升级路径 U1/U2/U3）见 [threat-model.md](./threat-model.md)。

#### upgrade（从 Plan 14/15 升级到 Plan 16）

已有 Plan 14（user-scope DPAPI）或 Plan 15（machine-scope DPAPI）vault 的机器升级到 Plan 16（FileKeyProvider）——**旧 master.key 是 DPAPI blob，新版本读不了**。流程见 [backup-restore.md 的 Plan 16 迁移 Runbook](./backup-restore.md)。核心是两条路二选一：

- **migrate-path**（若旧 master.key 在当前 session 可解）：`sshmgr migrate-path --from <旧路径>`，自动搬 `store.db` + `master.key.plain` 到新固定路径 + N/N 自检 + 删旧。
- **export + import**（若旧 master.key 在当前 session 读不出——NUC10 的 sshd 现状）：在 RDP / 交互 session 跑 `export` 到 `.sme` → 新版本 `unlock` 建 new key → `import --passphrase-file` 导入新固定路径。

### Step 3（每台工作机）：`sshmgr pair` 一条龙入网

> 🧭 全流程细节（发现/SAS/机械地址校验/产物落盘）见下[「配对入网：`sshmgr pair`（Plan 42）」](#配对入网sshmgr-pairplan-42)节；本步是最短路径。

工作机装好 `sshmgr` 后：

```bash
sshmgr pair --instance laptop
# → 发现（或已提示用 --url 直指）→ 屏显三件套：laptop @ https://192.0.2.5:7878 SAS 482913
# → owner 在权威端 Web UI 配对页一屏对照实例名、目标地址与 client 屏 SAS，
#   选 profile 后批准（或用 serve pair approve laptop --profile team-a）
# → 批准后 300 秒内 client 完成 finish → 凭据加密下发 → 首拉落盘
# → 产物 pair.laptop.mcp.json（含真值 project token，0600）
```

> 不想用终端：工作机运行 `sshmgr ui`，选「加入已有的中心机」，搜索、申请、核对数字、写好 AI 工具配置都在页面里完成。

把产物里的片段抄进该机的 `.mcp.json`（或 pair 时用 `--write-mcp <path>` 直接落位）：

```json
{
  "mcpServers": {
    "ssh": {
      "command": "sshmgr",
      "args": ["mcp", "--cache"],
      "env": { "SSHMGR_TOKEN": "<项目token>" }
    }
  }
}
```

⚠️ `.mcp.json` 含 project token——**别提交 git**（和 stdio 一样）。机器失窃 = 设备码 + token 双吊销（见下「吊销三路径」）。

重启 Claude Code → 该机的 agent 就能用 SSH 工具了，范围 = 配对时绑定的 profile（**只读 + 执行**；加改删服务器去管理面）。

### Step 4：网络

服务器的 **TCP 7878**（`/snapshot` + `/pair/*`）与 **UDP 7878**（discovery 应答）只对**可信机器**开放。VLAN 内通常天然隔离；跨网段记得 ACL。serve 不内置 IP 白名单——网络层隔离 + TLS 指纹钉死 + SAS 人闸三层够了。

---

## 使用场景

### 场景 A：单人多机 / 家用 VLAN（典型）

一台常开的家用服务器 / NUC / 软路由 + 笔记本 + 台式机，都在同一个 VLAN。

- **服务器**：常驻 `sshmgr serve`（systemd 托管 + 自动 TLS）。所有服务器清单建在它上面。
- **笔记本 / 台式机**：各跑一条 `sshmgr pair --instance <名>`，owner 在权威端 Web UI 配对页批准即入网。任意一台上的 agent 都能用**同一份**清单的**自己的只读快照**。
- **授权范围（一机一码一 profile）**：pair 批准时 owner 选 profile——该机拉到的就是、且只是这个 profile 授权的服务器。要让某台机只看部分服务器，建一个专用 profile 授权那几台，批准时选它。

> serve 的授权是**按设备码 → profile 裁剪快照**（Plan 39）+ **project token → 本地 spawn 闸**两道独立闸路由的：一台 serve 同时服务多台工作机，互不串扰。

### 场景 B：单机（不需要本篇）

只用一台机器 → 用 stdio（[getting-started.md](./getting-started.md)）。serve 对你是多余开销（要常驻一个服务、要管 TLS、要在线）。

---

## 隧道与 owner 急停（Plan 42 后口径）

多机 agent 全部跑在各自工作机的本地 broker 子进程里——`forward_port` 的监听**恒在 agent 所在机器的环回地址**（缺省 `127.0.0.1`），随 ②a 移除，"隧道开在 serve 主机 + `serve bind` 白名单跨机共享"的拓扑已一并退役（`serve bind` 子命令已删除）。非环回监听仍被 fail-closed 拒绝（白名单表不再有管理入口，恒为空 = 环回 only）——被劫持 agent 无法把隧道 bind 到 VLAN 面。

- **owner 急停**：在权威 vault 所在机器（如 NUC10）上 `sshmgr tunnels ls` 看**共享该 vault 的 broker**（本机 stdio broker 等）的在线隧道（registry 镜像，≤45s 新鲜度），`tunnels kill <tunnel_id>` / `tunnels kill --project <name>` 拆（≤~15s 生效）；revoke/disable 亦级联拆除。**各工作机 cache 模式 client 的隧道不在此域**——不进 registry、不受 kill 单/级联管辖（机制性恒环回）；那台机离线时要拆隧道，去那台机上杀进程（或等它回连触发 cache 销毁，见「吊销」节）。
- **跨机用隧道**：笔记本想用某机开的端口 → 在那台机上直接用（环回），或让该机的 agent `exec_command` 起目标服务——不再有 serve 主机中转监听。

**审计取证去哪台机跑（Plan 36）**：`sshmgr audit` 读的是**本机** vault——serve 拓扑下 agent 的动作审计行落在**各自 client 机的 `cache-audit.log`**（本地 JSONL，不回传）；权威 vault 的 `audit_log` 记录的是**管理面动作**（发码/批准/吊销等）与共享该 vault 的 broker 行为。要看某台工作机 agent 的历史，去那台机上收 `cache-audit.log`。

---

## 限制（如实，必读）

1. **多机 agent 只读**：agent 的活动面 = 本地只读快照——能 exec / 传输 / 转发，**任何写都被拒**（`ErrReadOnly`）。加改删服务器 / 发码 / 批准配对去**管理面**（权威端 Web UI / `serve pair` 命令行）。没有"在线可写"的多机 agent 模式（②a 已移除，Plan 42 批1 起根路径 404）。唯一例外（Plan 48）：未知目标的首次信任走**锚定转发**——握手时把看到的主机密钥送 broker 落库（权威侧、带审计），不是本地可写层（见[「主机密钥锚定」](#主机密钥锚定锚定转发与带外锚定plan-48)节）。
2. **保鲜需在线**：正在运行的桥默认约 5 分钟轮询一次快照修订号；桥不在运行时，下次启动按最长 30 分钟的缓存有效期检查。服务器挂了 / VLAN 断了 / 笔记本带出门 = 停在旧快照上继续干活（功能不受影响，新授权/改动看不到）；重新连上后自动追平。
3. **服务器是单点**：服务器挂了 = 没人能入网/保鲜，存量缓存照常干活，直到它恢复。**自动备份 / 灾难恢复已落地**——[Plan 13](./backup-restore.md#plan-13--nas-定时明文备份backup-create--verify)（NAS 定时明文备份）+ [export/import](./backup-restore.md)（Plan 11，便携加密备份）。恢复手段：从 NAS 拷最新快照或 export 文件，在新机 `sshmgr import`（[见 backup-restore 的灾难恢复](./backup-restore.md#场景-③-灾难恢复)）。
4. **单 owner 设计**：多个人共用同一个 vault、按人隔离访问——**不在范围**。本方案是"一个人、多台机"。多人场景需要 per-user ACL + 审计隔离，是另一个量级的功能。
5. **两把钥匙都要管**：设备码（拉取权，可吊销、pinned 401 即销毁本机缓存）+ project token（spawn 闸，轮换/吊销见 [agent-access.md](./agent-access.md)）。都进密码管理器/0600 文件、别进 git。吊销生效语义见下「吊销」节与 [agent-tools.md](./agent-tools.md) 的「吊销三路径」。
6. **旧客户端不声明版本**：新客户端拉取快照时会声明自己的程序版本，权威端能按设备码看到最近版本；v0.22.0 之前的旧客户端不声明版本，也无法获得新功能。命令策略的检查仍发生在各台工作机自己的执行路径上，旧客户端拉到规则后仍照常执行一切命令。要让规则在某台工作机生效，仍需要把那台电脑升级到支持该规则的版本。

---

## 后续路线

多机支持历经：**Phase 1**（在线 live 远程访问，Plan 10）→ Plan 12 离线只读缓存 → **Plan 42 起收敛为经桥接入**（远程 MCP 面移除，缓存形态成为唯一多机接入方式）。**export/import（Plan 11，便携加密备份 / 迁移）已落地**（见 [backup-restore.md](./backup-restore.md)）。

| 计划 | 解决什么 | 状态 |
|---|---|---|
| Plan 11 · export/import | 整个 vault 口令加密便携文件：备份 / 迁移 / 灾难恢复 | ✅ 已做（[backup-restore.md](./backup-restore.md)） |
| Plan 12 · 离线只读缓存 | 工作机本地缓存加密 vault，断网时只读用、自动保鲜（内置，无需 OS 调度器） | ✅ 已做（本节[「离线只读缓存」](#离线只读缓存plan-12)） |
| Plan 13 · 群晖自动备份 | 服务器定时出明文快照到 NAS，灾难恢复 | ✅ 已做（[backup-restore.md Plan 13](./backup-restore.md#plan-13--nas-定时明文备份backup-create--verify)） |
| Plan 14/15 · Windows 生产部署 | DPAPI master key + `serve install` Task Scheduler | ⚠️ 已 Superseded by Plan 16 |
| Plan 16 · 固定路径 + FileKeyProvider | 三平台固定路径 + 裸文件 master key（L1+）+ kardianos 跨平台 `serve install` + `migrate-path` | ✅ 已做（本篇 + [threat-model.md](./threat-model.md) + [getting-started 第三方服务包](./getting-started.md#第三方服务包可选给不想用内置-install-的进阶用户)） |
| Plan 40 · 多实例（批1 + 批2） | 同机 N agent 各授权各 profile 的独立 cache 实例（目录 + per-instance DEK + `--instance` + MAX_OFFLINE 持久化）；批2 = 首次 enroll **自动归位** + 客户端 Web UI 实例切换 / 初始化向导指引 + `cache config` 子命令 | ✅ 已做（本篇[「多实例（同机多 agent）」](#多实例同机多-agent-plan-40-第一批)节；doctor 感知命名实例已另行落地，见下[「边界」](#边界如实批2-更新)节） |
| Plan 42 · 模式缩减 + 发现配对 | 4→2 模式收敛（②a 移除）；UDP 发现 + SAS 配对一条龙（`sshmgr pair`）；批2 = Web 管理 UI（手机优先，`/ui`） | ✅ 批1 已做（本篇）· 🔜 批2 |

**现在：多机 = 经桥接入（权威 vault 常驻 serve + 工作机 pair 一条龙入网 + 本地只读缓存干活）；备份 / 迁移已可（export/import + Plan 13 NAS + Plan 16 `migrate-path`）；写操作收敛到管理面（权威端 Web UI / `serve pair` 命令行）。**

---

## 离线只读缓存（Plan 12）

> **一句话**：每台工作机在本地持有一份**加密的只读** vault 快照，连不上 serve 服务器时 agent 照常跑（exec / download / upload / 转发），但**任何写都被拒**（`ErrReadOnly`）。

### 它解决什么

把**该设备绑定 profile 的授权集**加密拉到工作机本地（Plan 39 起按授权裁剪），agent 用这份缓存干活（只读 + 执行）——断网/服务器重启**照常工作**（Plan 42 起这就是多机的唯一工作方式，不再有"在线远程 MCP + 离线兜底"两态）。**不是双写、不是同步**——缓存是单向、只读、零合并的快照。

### 模型（两道独立的闸门）

```
 ┌──serve 服务器（owner 在这）─────────────────┐
 │  vault + master key                         │
 │  pair 批准铸发（或 cache-tokens add）        │       ① 发码：每台机一个、可吊销、
 │       --name laptop --profile team-a ──┐    │          绑定一个 profile（Plan 39）
 │                                     │       │
 │  GET /snapshot                      │       │   ② 拉取：设备授权码鉴权
 │   Authorization: Bearer <设备码> ◀──┼─拉─────┤   （和 project token 是
 │   → 该 profile 授权集的 Snapshot     │       │    两套不同的 verifier）
 │     JSON（授权服务器+其凭据）        │       │
 └─────────────────────────────────────┼───────┘
                                       │
 ┌──工作机（laptop）───────────────────▼────────┐
 │  pair 首拉 / cache pull                ──────►  DEK 加密落盘
 │   ↓                                            cache.bin (0600)
 │   cache-dek.key 裸文件（固定路径）       ──────►  cache.meta.json
 │                                                (url + pulled_at)
 │  mcp --cache 进程内（spawn 惰性拉取 + 每 30min    ③ 自动保鲜
 │   会话内拉取 + 热加载，无需 OS 调度器）          （进程内）
 │
 │  .mcp.json → mcp --cache + env SSHMGR_TOKEN（同一个 project token）
 │   ↓                                            ④ 断网照常
 │   读 cache.bin → 验 project token（铁律不变）→ broker 只读跑
 └────────────────────────────────────────────────┘
```

关键：**两道闸门，永不桥接**；拉取范围 = 设备码绑定的 profile 的授权集（Plan 39 起）——未授权的服务器及其凭据不出服务器。

| 闸门 | 鉴什么 | 进哪 |
|---|---|---|
| project token（pair 下发 / `projects add` 发的） | MCP 工具调用（exec / download / upload / forward） | **本地 spawn 闸**——`mcp --cache` 对快照内 projects 校验后放行（不再是任何远程 HTTP 凭据） |
| 设备授权码（pair 铸发 / `cache-tokens add` 发的，**绑定一个 profile**） | 拉取该 profile 授权集的 `/snapshot` | 只进 `/snapshot` |

一个 project token **不能** 拉 `/snapshot`（被 verifier 拒）；一个设备码**不能**驱动 MCP 工具；设备码拉到的也**只有它绑定 profile 的授权集**（Plan 39）。三套边界独立、从不互通——这是整个设计的**基石**（已被测试钉住：project token 打 `/snapshot` 必拒，设备码打 MCP 必拒，裁剪快照不含授权外服务器/凭据/audit）。

---

## 配对入网：`sshmgr pair`（Plan 42）

> **一句话**：新工作机从「装好二进制」到「agent 可用」= 一条 `sshmgr pair --instance <名>`——LAN 广播发现 broker → SAS 三件套人闸比对 → owner 批准 → 设备码 + project token + 指纹 + 时效上限**自动加密下发** → 首拉落盘 → `.mcp.json` 产物落盘。不再跨机手抄三串字符串。
>
> **指引页面**：以上流程的命令写法可在工作机 `sshmgr ui` 初始化向导选「客户端」时看到（含 `--url` / `--pin` / `--write-mcp` 的一句话说明与「到权威端 Web UI 的配对页批准」）；页面不执行配对。**重配** = 重跑 `sshmgr pair --force`（撞 419 设备名占用时，先由 owner 在权威端 `cache-tokens revoke` 旧码）；**被拒/过期** = 以相同参数重新申请。页面走查见 [web-ui-multi-machine.md](./web-ui-multi-machine.md)；`SSHMGR_PAIR_ASSUME_SAS` 自动化跳比对是**命令行专属**（页面永远提示人工逐位比对短认证码）。

### 全流程

1. **发现**（可跳过）：client 对本机所有非环回 IPv4 接口广播 UDP 7878 probe；serve **只单播回请求源**一条 offer（`name` + SPKI 指纹 + TCP 端口——零敏感字段）。多台 serve 同时在网时列清单供选（含 name@addr:port 与指纹前 16 字符）。拿不到 offer（防火墙挡 UDP/跨网段）就走 `--url` 直指。
2. **连接（pin 分级）**：pin 已知（discovery offer 自带 / `--pin` 显式）→ 全程 TLS 层 SPKI 硬校验（不匹配即中止，主防线）；`--url` 直连且无 `--pin` → **默认拒绝**，显式 `--allow-tofu` 才接受无锚通道（TOFU 逃生门，见 [threat-model.md](./threat-model.md) R12）。
3. **enroll → SAS 三件套**：client 生成临时密钥对 + 随机 id，`POST /pair/enroll`；serve 应答后 client **立即算出并在本屏显示**同一行三件套：`<name> @ <target_url> SAS <6位数字>`。**SAS 绑定整条 transcript 与密钥材料**——pin 已知通道（discovery / `--pin`）下，换钥型 MITM 在 TLS 握手期即被指纹校验拒断；TOFU 逃生通道（`--allow-tofu`）无此防护，仅受三件套人核与机械地址校验约束——受控环境专用（[threat-model.md](./threat-model.md) R12）。pending 队列存 store 表（跨进程共享，serve 重启即作废 in-flight）。
4. **批准（人闸 + 机械校验）**：owner 在**权威端 Web UI 的配对列表页**（或用 **`serve pair ls / approve / reject`** 命令行）一屏完成裁决。列表直接显示三件套 `<name> @ <target_url> SAS <6位>` 与剩余时间——serve 在 enroll 时就算好 SAS 落入行内（`pairing_pending.sas`，跨进程共享），列表直读真值；owner 将列表三项与 **client 屏的三项**逐位比对一致，勾选确认、选 profile 后批准或拒绝。只有一个 profile 时默认选中；配对批准与拒绝不要求近期重新输入管理员口令，但 Web UI 登录会话、防跨站请求伪造校验与审计仍在。行缺 SAS（serve 版本错配/旧行）→ ⚠ 警示并建议拒绝（绝不静默回退到对中间人无感的两件对照——name/url 是未认证的 enroll 输入，中间人转发时天然一致）。**机械地址校验**：serve 核对 client 声明的 `target_url` 是否属于本机地址集合（本机非环回地址 + 主机名 + `serve.public_addresses` 登记的对外地址）——不在集合内（疑似中继/假发现/错误网络）→ Web UI 大字警告且只给拒绝按钮，后端也拒绝批准；显式放行仅在命令行 `serve pair approve --allow-foreign-url`。owner 选 profile（`pair.default_profile` 预选）→ CAS 批准，开 **300 秒** finish 窗口（enroll 后 **10 分钟**内不批准即过期作废）。
5. **finish（凭据自动下发）**：client 2s 轮询到 approved 后确认 finish（300s 内）；serve 在**单个事务**里铸设备码 + 建/复用 project（`pair-<名>`）+ 签 token + 落审计行，以 AES-256-GCM 信封返回 `{spki, profile, device_code, project_token, max_offline}`。
6. **先落盘，后首拉**：client 把 `cache.auth.json`（url+设备码+pin）+ `cache.config.json`（`max_offline`，缺省 24h）+ **`pair.<名>.mcp.json`**（完整 `.mcp.json` 片段，env.SSHMGR_TOKEN = 真值，0600）全部落盘**之后**才首拉——落盘走临时文件+rename **原子写**（Plan 46：pair 产物与 `--write-mcp` 副本同改，失败不留半文件）。**首拉失败零丢失**：凭据已在盘，修复后重跑 `cache pull --instance <名>` 即补缓存；终端报错统一尾缀**双路径恢复指引**（Plan 46，如实——client 无法可靠分辨 serve 端状态）：直接重跑 `sshmgr pair --force`；若重跑报设备名占用（419），owner 在权威端执行 `sshmgr cache-tokens revoke <实例名>` 后再重跑。`.mcp.json` 从产物文件抄（或当初用 `--write-mcp <path>` 已直落）。终端**零完整凭据**（打印片段用 `<project-token>` 占位符，真值只在产物文件里）。
7. **收尾**：产物片段抄进 agent 的 `.mcp.json`（形态 = 下面「手工 enroll」Step 2 的 cache 形态；`--write-mcp` 则已就位），重启 Claude Code 即用。

### 命令速查

```bash
# 工作机（默认发现；或 --url 直指）：
sshmgr pair --instance laptop                                   # LAN 广播发现
sshmgr pair --instance laptop --url https://192.0.2.5:7878 --pin sha256:abcd...   # 直指 + 显式 pin
sshmgr pair --instance laptop --write-mcp /path/to/.mcp.json    # 产物片段直落 agent 配置
sshmgr pair --instance laptop --force                           # 同名重配对（Plan 46 零清理先行：失败旧槽完好，成功=新凭据原子覆盖；config 不动——换码口径）

# broker 机（批准）：
serve pair ls                                   # 待批准队列（name/@url/来源IP/hint/窗口/⚠标记）
serve pair approve laptop --profile team-a      # 批准（输出三件套 '<name> @ <url> SAS <6位>'）
serve pair approve laptop --profile team-a --allow-foreign-url   # 机械校验 ⚠ 时的显式覆盖
serve pair reject laptop                        # 拒绝（终态，该请求永远无法再 enroll）
sshmgr settings set serve.public_addresses 172.18.200.47:18178  # 登记端口映射等对外地址
```

`serve.public_addresses` 可写多个条目，用英文逗号分隔；条目格式为「主机」「主机:端口」「[IPv6 地址]」或「[IPv6 地址]:端口」。只写主机时任意端口都算本机；写了端口时目标端口必须相同。

- **`--instance` 必填** = 设备名 = 本地实例槽（Plan 40 三位一体：设备码 name = 实例名 = profile 授权单元）；命名纪律建议 `机器-实例`。
- **自动化免比对**：env `SSHMGR_PAIR_ASSUME_SAS=1` 跳过终端 SAS 确认（**STUB 大字警告**——无人值守 CI 专用，放弃人闸；机械地址校验与 TLS pin 仍在；**命令行专属**——Web UI 的配对指引页不读该 env，人工配对永远逐位比对短认证码）。
- **同名覆盖**：目标实例已有 `cache.auth.json` → 默认拒绝；`--force` 走 Plan 46 零清理先行时序——校验/确认屏/enroll 阶段失败旧槽一字不动，成功后新凭据原子覆盖（`cache.config.json` 不动，时效策略原地继承；`quarantine/` 于成功尾部清理，失败仅警告下次重清）。
- 全部 flags 以 `sshmgr pair --help` 为准；审计（enroll/批准/finish/拒绝）与状态变更**同事务**落权威 vault 的 `audit_log`，字段走脱敏白名单（永不落凭据值/token/设备码/pin/SAS/密文）。

---

## 手工 enroll（存量迁移官方路径 + CI 场景）

> **何时走手工**：① **存量 ②a 机器迁移**（serve 升 Plan 42 版本前的过渡，见 [compat-matrix.md](./compat-matrix.md) 三步迁移——旧 serve 上没有 `/pair`，只能手工）；② **CI / 无人值守自动化**（要把 enroll 做成可脚本化的两步，而非交互式 SAS 比对）。日常新机一律 `sshmgr pair`（工作机初始化向导的「客户端」分支只显示这条命令的指引）。
>
> 🧭 各页签 / 设备码 / token / 指纹谁是谁，一页图解见 [concepts.md](./concepts.md)（概念模型：仓库 · 货架 · 装箱单 · 钥匙 · 水管 · 防伪封条）。

### Step 1（服务器侧，一次性）：发一个绑定 profile 的设备授权码

在 serve 服务器上（同一台常驻 broker 的机器）：

```bash
sshmgr profiles grant team-a gpu          # 先配好该设备的授权集（装箱单）
sshmgr cache-tokens add --name laptop --profile team-a
# Authorization code for "laptop" (shown once): <一长串设备码>
# Server fingerprint (serve cert SPKI): sha256:abcd1234...
#
# On the work machine:
#   sshmgr cache pull --url https://192.0.2.5:7878 --token '<设备码>:sha256:abcd1234...'
#   # (or) set SSHMGR_SERVE_PIN=sha256:abcd1234... and pass --token <设备码>
```

> 也可在权威端 Web UI 的「设备码」页签发——表单里选绑定 profile，设备码 + 指纹 + `cache pull` 示例命令一次性显示（见 [详细参考的 Web 管理界面](./reference.md#web-管理界面sshmgr-ui)）。

- **`--profile` 必填（Plan 39）**：设备码绑定一个 profile，**该设备拉到的就是、且只是这个 profile 授权的服务器（含凭据）**——未授权服务器及其凭据不出服务器。一台机 = 一个码 = 一个 profile；要让某台机只看部分服务器，建一个专用 profile 授权那几台再绑它。
- **存量未绑码**（Plan 39 之前签发的）：拉取被拒（**403，不毁本地缓存**），owner 跑 `sshmgr cache-tokens bind <name> <profile>` 原地补绑（保留名字/状态/拉取历史）即可恢复。
- `--name` **必填**且在 **active** 码中唯一（比如 `laptop` / `desktop-2`）；**revoke 后可重发同名**（旧的 revoked 行会被自动清理），后续吊销靠它。
- 设备码**只显示一次**——当场拉、或记进密码管理器。
- **指纹是自动加密的关键**：设备码旁那行 `Server fingerprint` 是 serve 自签证书的 SPKI 指纹。`cache pull` 拿到它（任一形式：token 内嵌 `<码>:<指纹>`、`--pin`、或 `SSHMGR_SERVE_PIN`）就用 TLS + 指纹钉死连 serve；**拿不到则默认拒连**（hard-fail，需显式 `--allow-plaintext` 才明文）。指纹可随时用 `sshmgr serve cert-info` 重查；装有 serve 服务时该命令优先显示服务注册的 `--tls-cert` 自定义证书。另：有 pin 时 URL 必须是 `https://`（否则 hard-fail —— http 不协商 TLS 会让 pin 静默失效）。
- 其他管理命令：
  ```bash
  sshmgr cache-tokens ls          # name / id / prefix / status / profile / last_pull（不显示码）
  sshmgr cache-tokens bind laptop team-a   # 未绑码补绑（Plan 39 存量修复）
  sshmgr cache-tokens revoke laptop   # 位置参数，吊销（断拉新 + 回连销毁，见下「吊销」节）
  ```

### Step 2（工作机）：第一次拉缓存 + 配 `.mcp.json`

在工作机装好 `sshmgr` 后：

```bash
# 第一次拉（设备码 + 指纹一起给；之后由 `mcp --cache` 自动保鲜）
sshmgr cache pull --url https://192.0.2.5:7878 --token '<设备码>:sha256:abcd1234...'
# → pulled N servers / M credentials into <UserConfigDir>/ssh-manager/cache.bin

# 看缓存状态
sshmgr cache status
# cache:    <UserConfigDir>/ssh-manager/cache.bin
# age:      12m3s
# servers:  N
# creds:    M
# scope:    team-a        ← Plan 39 拉取的裁剪快照;未 re-pull 的旧快照显示 unverified
# source:   https://192.0.2.5:7878
```

| 选项 / 环境变量 | 说明 |
|---|---|
| `--url` / `SSHMGR_CACHE_URL` | serve broker 的 URL（`https://host:7878`）。必填 |
| `--token` / `SSHMGR_CACHE_TOKEN` | 设备授权码（`cache-tokens add` 发的那个）。可写成 `<设备码>:<指纹>` 把指纹一起带上。必填 |
| `--pin` / `SSHMGR_SERVE_PIN` | serve 证书 SPKI 指纹（`sha256:...`）。**任一处给了就走 TLS + 指纹钉死**；优先级 `SSHMGR_SERVE_PIN` > `--pin` > token 内嵌；三者都无 → **默认 hard-fail**（需 `--allow-plaintext` 才明文）。格式非法（给了但非 `sha256:<64hex>`）→ hard-fail（防打错别字静默降级）。`cache-tokens add` 默认把指纹打进输出。 |
| `--allow-plaintext` | 显式 opt-in 明文拉取（无 pin 时）。**不安全**，仅用于连旧明文 serve 调试/过渡。默认关。 |
| `SSHMGR_CACHE_DIR` | 缓存目录覆盖（默认 `UserConfigDir/ssh-manager`） |

> **缓存目录**：`cache.bin` / `cache.meta.json` / `cache-audit.log` 进 `SSHMGR_CACHE_DIR`（默认 `os.UserConfigDir()/ssh-manager/`，即 Linux `~/.config/ssh-manager/`、macOS `~/Library/Application Support/ssh-manager/`、Windows `%AppData%\ssh-manager\`）。**DEK** 存在 vault 固定路径下的 `cache-dek.key` 裸文件（Win `C:\ProgramData\ssh-manager\cache-dek.key` / Unix `/var/lib/ssh-manager/cache-dek.key`，Plan 16 T4 从 OS keychain/DPAPI 迁来）。
>
> 💡 工作机也可运行 `sshmgr ui` 打开客户端页面（只读）：查看连接状态（权威端地址 / 指纹 / profile / 服务器数 / 拉取时间）、手动「立即同步」（等价 `cache pull`）与实例切换（等价按 `--instance` 路由）；新机入网/换码 = `sshmgr pair`（走查见 [web-ui-multi-machine.md](./web-ui-multi-machine.md)）。
>
> ⚠️ **已知不一致**（Plan 16 T4 只迁了 DEK，未迁 `cache.bin` 路径）：`cache.bin` 在 `UserConfigDir`、`cache-dek.key` 在 vault 固定路径——两份不在同一目录。功能正常（DEK 文件能读、cache 能解），但离线拷盘需同时拿到两处。后续清理工作会收敛到同一目录。**威胁模型**：cache.bin + cache-dek.key 同机不同目录 → 同盘 → 离线拷盘可解 cache；cache 是只读快照非完整凭据，与 master.key 同等级（L1+，见 [threat-model.md](./threat-model.md)）。

`.mcp.json` 怎么配？只有一种形态——**本地缓存**（`mcp --cache`）；project token 走 `env`（pair 下发的与 `projects add` 发的是**同一个**东西）：

```json
{
  "mcpServers": {
    "ssh": {
      "command": "sshmgr",
      "args": ["mcp", "--cache"],
      "env": { "SSHMGR_TOKEN": "<项目token>" }
    }
  }
}
```

> 多机 agent 只读 + 执行；写操作去管理面（权威端 Web UI / `serve pair` 命令行）。旧的「在线为主（`.mcp.json` 指 serve URL + Bearer）」形态已随 ②a 移除（Plan 42 批1 起根路径 404）——存量 `"type": "http"` 配置请按 [compat-matrix.md](./compat-matrix.md) 三步迁移改写。
>
> 片段权威源 = 代码渲染器 + golden 测试（随生成该片段的命令输出守护）；文档片段如与之不符以代码为准。Web UI 操作教程见 [web-ui-multi-machine.md](./web-ui-multi-machine.md)。

### Step 3（工作机）：缓存自动保鲜（内置，默认无需 OS 调度器）

缓存现在**自己保鲜**——`mcp --cache` **进程内置**了整套拉取逻辑，默认无需配任何系统定时器：

- **spawn 惰性拉取**：Claude Code 启动 `mcp --cache` 时，若缓存超过 **30 分钟**（`--cache-max-age` 可调，`0` 关闭）且本机存过拉取凭据，会自动拉一次新缓存；失败静默用旧缓存。
- **后台轮询快照修订号**：保鲜不再只发生在启动和工具调用时——每个 `mcp --cache` 桥启动一个后台定时器，默认**每 5 分钟**查询一次权威端的轻量修订号接口 `GET /snapshot/version`（响应只有修订号，不计入一次快照拉取）；修订号与内存快照一致就结束本轮，**变了才拉全量快照**并热加载。因此权威端的配置改动（服务器增删、授权、命令策略）默认几分钟内就生效，不用等 30 分钟有效期。
- **多桥共享缓存**：同一台机器上指向同一实例的多个桥共用同一份加密缓存。一个桥发现修订号变化后先看共享缓存——别的桥已经拉到同样或更新的修订号就直接热加载，**不再重复下载**；即使两个桥同时拉取，原子替换也保证缓存不会写坏（不加跨进程文件锁）。
- **轮询失败不影响干活**：权威端不可达、超时或证书校验失败时只记诊断日志，继续用当前快照，下一轮再试；旧权威端（修订号接口返回 404）会让这个桥停止轮询，回到按有效期全量拉取的老做法。
- **轮询间隔配置**：`sshmgr cache config --snapshot-poll-interval <时长>` 写入实例级 `cache.config.json`（默认 `5m`，下限 `1m`，过小的值在写入时会被拒绝）；环境变量 `SSHMGR_CACHE_SNAPSHOT_POLL_INTERVAL` 临时覆盖，写法与离线上限 `max_offline` 相同。桥启动时读到非法值，会写一行告警并改用默认 5 分钟。单机部署（直接读本地 vault 的桥）不启动这个定时器。
- **会话内懒检查 + 热加载**：运行中的会话在**每次工具调用前**懒检查缓存是否超过 TTL（默认 30 分钟），到期时也是**先查修订号**——没变只刷新最后联系时间、不下载，变了才自动拉一次（空闲会话不刷新；同一 TTL 窗口内失败只试一次，退避到下个窗口）；新快照落盘后**下一次工具调用即生效**（hash 变化即换，未变不动）——无需重启 Claude Code。
- **凭据持久化**：首次 `cache pull` 成功后，拉取凭据（url + 设备码 + 归一后 pin）自动写入本机 `cache.auth.json`（0600，Windows 另加 ACL）；之后的自动拉取全靠它。
- 首次 `cache pull` 仍需手动（在线）执行一次。

#### 客户端自动升级（v0.30.0 起）

中心机升级到新版本并重启后，已经运行 `sshmgr mcp --cache` 的电脑会自动升级，无需 owner 到每台电脑操作：

1. 中心机启动时比较当前程序版本与上次运行的程序版本；版本变化时记录新值，并让快照修订号加一。
2. 客户端桥在下一轮快照核对中看到修订号变化，重新拉取快照，取得新的推荐版本与自动升级开关。
3. 客户端在核对成功后复用 `sshmgr update` 的下载、校验、试运行、替换与代际信号链路；下载地址仍来自 GitHub 发布信息，中心机不能指定下载地址，也不能分发程序文件。取得程序文件锁之后、发出任何网络请求之前会再读一次盘上程序版本；盘上已达到目标版本就不再下载。同一程序文件上多个桥同时在线时，安装包只下载一次，代际信号只写一次。
4. 替换前，新程序先以缓存桥形态完成一次本地自检；自检通过才替换，桥退出或换手取消升级时自检子进程立即终止。替换完成后，现有热升级在约 30 秒内把正在使用的会话切到新程序，宿主和会话不断开；交出会话的旧进程会停止快照轮询、软件清单采集、自动升级与状态上报，化为纯字节泵后不再访问中心机。

客户端在带设备码的中心机请求里始终携带自动升级状态，没有失败时值为 `none`；`/snapshot/version` 只有状态头存在且合法（含 none）时才记录，`none` 存为空串，`/snapshot` 拉取遇到 `none`、未知值或头缺失会把旧失败清掉。拉取与修订号探测不修改设备码的登记修改时间。升级入口还会在拿锁后清理程序目录里超过 1 小时的 `.sshmgr-update-tmp-*` 与 `.sshmgr-auto-update-check-*` 临时目录，不跟随符号链接，删除失败不影响升级。

总开关在中心机的设置页，也可以用命令行修改：

```bash
sshmgr settings set serve.client_auto_update false   # 关闭
sshmgr settings unset serve.client_auto_update       # 恢复默认开启
```

关闭后，客户端不会自动下载程序；关闭前已经开始的那一次升级会照常做完；已经装好新版的电脑不会退回旧版。

这些电脑不会自动升级：v0.30.0 之前的旧客户端、开发版本、客户端版本不低于推荐版本的电脑、中心机自身、没有程序目录写入权限的电脑、设置了 `SSHMGR_NO_AUTO_UPDATE=1` 或 `true` 的电脑，以及处于失败退避期的电脑。运行中版本仍低于推荐版本、但盘上程序已达标的电脑不会重复下载，只等热换手。旧客户端第一次进入 v0.30.0 仍需手动执行：

```bash
sshmgr update --version v0.30.0
```

##### 可选：系统定时器（给非 Claude 的消费方）—— legacy

> ⚠️ **legacy（v0.5.0+ 起基本用不上）**：`mcp --cache` 已**进程内自动保鲜**（spawn 惰性拉取 + 会话内按 TTL 懒检查 + 热加载，见上一节），Claude Code 一类经 MCP 的消费方**无需任何 OS 定时器**。下面三份模板只服务"别的程序直接读 `cache.bin`"的非 MCP 消费方。另外：Windows 下若你早年按本节配过计划任务 `ssh-manager-cache-refresh`，`sshmgr clear`（client 角色）会**顺带删除**它；Unix 的自建 unit 不由程序删，需自行清理。

若这台机上还有**别的程序直接读 `cache.bin`**（不经 `mcp --cache`，比如脚本自己解快照），它们享受不到上述进程内自动保鲜——可照旧配 OS 定时器跑 `cache pull`。建议 **30 min**（按你 vault 的变动频率调）。环境变量走 unit 的 `Environment=` 或独立配置文件（**0600 权限**，里面有设备码）。

**Linux（systemd timer）**：

```ini
# ~/.config/systemd/user/sshmgr-cache.service
[Unit]
Description=sshmgr offline cache refresh

[Service]
Type=oneshot
Environment=SSHMGR_CACHE_URL=https://192.0.2.5:7878
Environment=SSHMGR_CACHE_TOKEN=<设备码>
Environment=SSHMGR_SERVE_PIN=sha256:<指纹>   # 从 `serve cert-info` 或 `cache-tokens add` 输出取
ExecStart=/usr/local/bin/sshmgr cache pull
```

```ini
# ~/.config/systemd/user/sshmgr-cache.timer
[Unit]
Description=Refresh sshmgr offline cache every 30 min

[Timer]
OnBootSec=2min
OnUnitActiveSec=30min
Persistent=true

[Install]
WantedBy=timers.target
```

```bash
systemctl --user enable --now sshmgr-cache.timer
```

**Windows（任务计划，PowerShell）**：

```powershell
# 0600 配置文件存 URL + 设备码 + 指纹
@"
SSHMGR_CACHE_URL=https://192.0.2.5:7878
SSHMGR_CACHE_TOKEN=<设备码>
SSHMGR_SERVE_PIN=sha256:<指纹>
"@ | Set-Content -Path "$env:USERPROFILE\.ssh-manager\cache.env" -Encoding UTF8

$action  = New-ScheduledTaskAction -Execute "sshmgr.exe" `
            -Argument "cache pull"
$trigger = New-ScheduledTaskTrigger -Once -At (Get-Date) `
            -RepetitionInterval (New-TimeSpan -Minutes 30)
$set     = New-ScheduledTaskSettingsSet -StartWhenAvailable
Register-ScheduledTask -TaskName "ssh-manager-cache-refresh" `
            -Action $action -Trigger $trigger -Settings $set
```

> Windows 任务计划不直接读 `.env`——把环境变量设进任务（`Register-ScheduledTask … -Environment`）或写在机器/用户的系统环境变量里。

**macOS（launchd）**：

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>com.ssh-manager.cache-refresh</string>
    <key>ProgramArguments</key>
    <array>
        <string>/usr/local/bin/sshmgr</string>
        <string>cache</string>
        <string>pull</string>
    </array>
    <key>EnvironmentVariables</key>
    <dict>
        <key>SSHMGR_CACHE_URL</key>
        <string>https://192.0.2.5:7878</string>
        <key>SSHMGR_CACHE_TOKEN</key>
        <string>&lt;设备码&gt;</string>
        <key>SSHMGR_SERVE_PIN</key>
        <string>sha256:&lt;指纹&gt;</string>
    </dict>
    <key>StartInterval</key>
    <integer>1800</integer>
    <key>RunAtLoad</key>
    <true/>
</dict>
</plist>
```

```bash
launchctl load -w ~/Library/LaunchAgents/com.ssh-manager.cache-refresh.plist
```

⚠️ **设备码 = 钥匙**：任何机器拿到 `<设备码>` + 能连 serve = 能拉整份 vault 快照。所以：serve 默认**自签 TLS + 指纹钉死**（指纹 = serve 证书公钥，`cache pull` 钉死它防 MITM）；设备码进 0600 配置文件 / 密码管理器，**别进 git**；机器失窃 → 立刻 `cache-tokens revoke`（见下）。设备码持久化在 `cache.auth.json`（0600，Windows 另加 ACL）；证书轮换后手动带新 `--pin` 重拉一次即可覆盖。

> **指纹失配 ≠ 设备码泄露**。指纹失配意味着你连到的服务器公钥变了（可能是 serve 重装重生证书 = 正常；也可能是中间人 = 异常）。serve 重生证书（如重装、迁移到新机）后，用 `sshmgr serve cert-info` 拿新指纹，更新各客户端的 `SSHMGR_SERVE_PIN`。这是**指纹钉死**的预期代价：换 key 必须重新交接信任。

### 多机 agent 能做什么 / 不能做什么（cache 形态 = 唯一形态）

| | 多机 agent（`mcp --cache`，唯一形态） |
|---|---|
| `exec_command`（含 `sudo=true`） | ✅ 凭据从缓存取，本地 broker 直拨目标机 SSH |
| `download_file` / `upload_file` | ✅ 同上 |
| `forward_port`（`-L`） | ✅ 同上（监听恒本机环回） |
| `list_servers` | ✅（列出缓存里 profile 范围内的） |
| `list_secrets` | ✅（只读列出缓存里 profile 范围内的机密项名字、备注与可写入服务器；不返回值） |
| `query_software_inventory` | ✅（在线向权威端查询软件清单，范围按设备码绑定的 profile 计算；权威端不可达时报固定错误，不读本地数据——软件清单不随快照下发） |
| `collect_software_inventory` | ✅（经受审计转发写请求立即采集；权威端按设备码可见范围同步采集或登记客户端采集请求，POSIX 固定命令集由 `/bin/sh` 执行，权威端不可达时直接失败） |
| 加 / 改 / 删 server / profile / project / 凭据 | ❌ `ErrReadOnly`——写只在**管理面**（权威端 Web UI / `serve pair` 命令行） |
| 未知目标机 host key | ⚠️ broker 可达 = 自动**锚定转发**（首连一次成功，锚落权威 vault 带审计）；broker 不可达 = **fail-closed**（错误文案带呈现指纹 + 两条补救路径）——见[「主机密钥锚定」](#主机密钥锚定锚定转发与带外锚定plan-48)节 |

**铁律 + profile scoping 不变**：project token 的鉴权（验 token → 解析 project → profile → 只放行 `serverID ∈ profileID` 的命令）对快照内数据与对真实 vault 是**同一套**。多机形态只是把数据源换成本地只读副本，agent 的活动范围（profile）和能做的操作（只读 + 已授权的 exec / 传输 / 转发）与单机一致，唯独写操作被拒。

### 审计：本地 JSONL 边车，不回传、不合并

离线模式下，broker 的每次调用（exec / download / upload / forward / 被拒的写）都写进本机的 `cache-audit.log`（JSONL，每行一条）。**单向、零合并**——这份日志**不会**回传 serve 服务器，**不会**并进服务器的审计表，永远只在本机。

- 路径：`<UserConfigDir>/ssh-manager/cache-audit.log`（和 `cache.bin` 同目录；`cache-dek.key` 在 vault 固定路径——见上"已知不一致"）。
- 用途：操作者本机自查（谁在什么时候、用哪个 project / server、干了什么、成功没）。
- 如需集中审计：手工把各机的 `cache-audit.log` 收拢到你的日志系统（程序不代劳）。

### 吊销（机器失窃 / 设备码泄露）

**吊销生效三路径（owner 侧吊销后 client 侧何时失效，取决于吊销对象与设备在线状态）**：

| 吊销对象 | client 侧失效路径 | 时效 |
|---|---|---|
| **project token**（设备码仍活） | 下一次保鲜拉到的新快照已无该 project → 本地 spawn 闸拒绝 | 在线 ≤30min（保鲜 TTL） |
| **设备码** | 下一次 pull 收到 pinned 401 ⇒ **quarantine**（本地缓存四件销毁，见下） | 回连即断供（在线 ≤30min；期间旧快照里 project token 若未吊销仍可用——所以**失窃 = 双吊销**） |
| **永离线设备**（不 pull） | 旧快照 + 本地 project token 的可用窗口 = **`max_offline` 硬上限**（per-instance，pair 下发默认 24h；到期 `LoadCacheSnapshot` 拒载） | **不是 30 分钟**；窗口内失窃设备的最终兜底 = 轮换服务器凭据（见 §3.6 登记） |

设备失窃 / 设备码泄露 → 在服务器上：

```bash
sshmgr cache-tokens revoke laptop
# → revoked cache token laptop (status=revoked)
# → reminder: also revoke project tokens issued to that device if it may be compromised
```

**语义 = 断拉新 + 回连销毁**（Plan 34 起；此前只断"拉新"）。该码**下次 `cache pull`**（手动，或 `mcp --cache` 的自动保鲜——spawn 惰性 + 会话内懒检查，**≤30min** 内撞上）直接被拒（`status != active`）；且这次拒绝不再只是拉新失败——**pinned 401 = 通过指纹验证的权威服务器明确拒绝**，客户端随之把本地 cache 侧**四件销毁**：

1. **DEK**（`cache-dek.key`；`SSHMGR_CACHE_DEK` seam 路径优先）**物理删除**——钥匙先死：任何一步后崩溃，最坏状态 = 密文留在原地但 DEK 已亡（不可解），crash-safe；
2. `cache.auth.json`（设备码明文）**物理删除**；
3. `cache.bin` → `quarantine/cache.bin.quarantined-<unix秒>`（rename 隔离，单份保留）；
4. `cache.meta.json` **物理删除**。

销毁后该机 spawn `mcp --cache` / `cache status` 报**明确的 quarantined 归因报文**（不再静默失败），无凭据不再自动拉取；恢复 = 重新发码（`cache-tokens add`）+ `cache pull` 重新 enroll（全量重建）。**明文 pull 的 401、网络错误 / TLS 失败、非 401 状态码永不触发销毁**——只有 pinned 连接上的 401 才是权威判定（明文 HTTP 劫持可伪造 401，不采信）。

**DEGRADED / manifest 语义**：DEK / auth / bin 三步是关键步——任一出错（目标**已不存在**除外，那算幂等成功）→ 返回值、stderr 与 manifest 如实记 **`DEGRADED + 失败步骤清单`**（单步失败不阻断其余步骤，尽力而为但如实汇报；meta 删除为非关键步，失败仅日志）。`quarantine/manifest.json` 本身是 **best-effort 记录**（quarantine 目录建不了/磁盘满/权限 → 只记日志并继续，**绝不构成销毁的前置条件**）。spawn/status 的归因报文按**三级降级链**判定：manifest 可读且新鲜（时间戳晚于 `cache.meta.json` 的 pulled_at）→ 完整归因（`done` / `done+DEGRADED` / 中断态 `started`）；manifest 不可读但 `quarantine/` 目录存在 → 无细节归因；目录也不存在 → 维持通用 missing/decrypt 错误（不做 quarantine 归因，防误报）。时间约束同时是归因重置的崩溃安全：重新 enroll 成功 pull 后，旧 manifest 即使残留（重置失败）也因时间戳早于新 meta 而**永不误报**。

**quarantine 痕迹口径**：隔离目录里的 `cache.bin` 密文**不可解密**（DEK 已删）——保留价值是**痕迹/审计，不是数据恢复路径**；误隔离的恢复 = 设备码仍活则重新 `cache pull` 即全量重建。

> **双失败窗口（登记，保守残余）**：manifest 写失败与 `cache.meta.json` 删除失败**叠加**时，真实发生的隔离可能因 meta 仍在记录而被归因链保守判为通用错误（漏归因方向——只会少说、不会误报）。处置指引不变：尝试重新 pull，或直接查看 `quarantine/` 目录。

**换码打错的预期形态（fail-closed 代价）**：pinned 401 **不区分**"已 revoke"与"码本身不对"（服务端 401 的 reason 字段 revoked/unknown 纯供 owner 日志排查，客户端判定不依赖）——换新码时打错/用过期码 = 现有 cache 被销毁 + 用正确码重新 pull 恢复；非攻击场景（服务端数据丢失/重建）同样触发。安全优先的取舍。

**失窃处置 = 两个 token 都 revoke**：cache token（本条命令）+ 该设备上的 project token（`projects revoke` / `rotate`）。销毁清单**不含** project token——`.claude.json` 是用户自己的 agent 配置，客户端程序不改写它；`cache-tokens revoke` 的输出会附一行 reminder 提示。

> ⚠️ **永离线的失窃机，唯一根治仍是轮换服务器凭据**：销毁要"回连"才兑现——永不离线的机器持有"密文 + DEK + 二进制"三件套，没有任何服务端机制能远程废掉其本地解密能力。**视敏感度轮换该机接触过的服务器凭据**（`servers edit <name> --password/--key`），必要时 `projects rotate` 换 project token。详见 [threat-model.md §3.6](./threat-model.md)。

**Lazy 生效，运行中会话不断**：已从快照载入的 store 在内存继续服务至进程退出；隔离在 **spawn 边界**生效（与 revoke 懒语义一致）。

### 离线缓存到龄自废（SSHMGR_CACHE_MAX_OFFLINE）

笔记本侧设 `SSHMGR_CACHE_MAX_OFFLINE=168h`（Go duration 文法，**下限 1h**；unset/`0` = 关）即启用：
超龄缓存在**下次 load/spawn 边界**销毁（DEK/设备码删除、密文进 `quarantine/`），重新 `cache pull` 即恢复（设备码未被 revoke 就仍有效）。

> **持久化（v0.11 / Plan 40 起）**：该上限可持久化进实例目录的 `cache.config.json`（`cache pull --max-offline 24h`），优先级 env > config > 关——env 铺不满所有进程正是锚抹除 bug 的根因，config 是机器/实例属性。详见下「多实例（同机多 agent）」节的「MAX_OFFLINE 持久化」。

运维前提与语义边界：

- **首次启用需联网**：provenance 闸会拒绝一切非服务器锚的旧缓存（含本特性之前拉的）——开 B 后第一次使用前先 `cache pull` 建立服务器锚。
- **两端时钟需基本同步（NTP）**：pull 时 `|server Date − 本地钟| > 1h` 拒拉（skew 闸）；错钟**前跳**超过上限则触发销毁，恢复 = 联网 re-pull。
- **生产建议 ≥24h**：1h 是测试下限；server 钟落后接近 1h 时小上限的缓存可用期趋零（fail-closed 方向，宁可早废重拉）。
- **销毁只在下次运行本客户端时发生**：关机失窃的机器不会自动擦盘——盘上材料保留至下次运行（threat-model 残余清单）。

### 与 export/import 的关系

两套不同的工具，**别混**：

| | export / import（[Plan 11](./backup-restore.md)） | cache（Plan 12，本节） |
|---|---|---|
| 目的 | 便携**口令加密**备份 / 迁移 / 灾难恢复 | 工作机**只读缓存**，断网兜底 |
| 鉴权 | 你的**口令**（KeePass 式） | 设备授权码（owner 发、可吊销） |
| 落地的 vault 可写吗 | ✅ import 进一个**可写** vault | ❌ 只读（`ErrReadOnly`） |
| 怎么触发 | 手动 `export` / `import` | 设备码 + `mcp --cache` 内置自动拉取（spawn 惰性 + 会话内按 TTL 懒检查） |
| 格式 | `SSHMGRV1` 信封（Argon2id + AES-GCM）封 `Snapshot` JSON | 原始 key AES-GCM 封**同一份** `Snapshot` JSON |

两者**复用同一份 `store.Snapshot`**（Plan 11 打的地基）——序列化格式一致，加密信封不同（export 用口令派生 key，cache 用本机固定路径 `cache-dek.key` 裸文件的 DEK）。

### 限制（如实）

- **缓存只读**：离线能 exec / 传输 / 转发，但**任何写都被拒**（`ErrReadOnly`）。要加改删得连上 serve。（唯一例外：未知目标的锚定转发——broker **可达**时自动进行、只落锚不落凭据；broker 不可达时照旧 fail-closed，见[「主机密钥锚定」](#主机密钥锚定锚定转发与带外锚定plan-48)节。）
- **快照范围 = 绑定 profile 的授权集**（Plan 39）：client 机的 `cache.bin` 只含该设备绑定 profile 授权的服务器与凭据；owner 改动授权（增删 grant）后，**下次拉取生效**（TTL ≤30min 或手动 `[s]`）。一台机**一份缓存**绑定多个 profile 不支持——一个设备码一个 profile，要不同范围就发不同码：不同机器，或**同机多实例**（Plan 40，见下「多实例（同机多 agent）」节——每实例一个码一个 profile，目录/DEK/时效各自独立）。
- **授权边界是"服务器行"粒度，不是"凭据行"粒度**（如实）：若一台**未授权**服务器与已授权服务器**共用同一凭据**（如共享的 bastion/sudo 密码——`servers.go` 一等支持的概念），裁剪快照仍会携带该凭据（已授权服务器登录需要它），而它能登那台未授权服务器。要在凭据层面隔离授权，就别跨授权边界共享凭据——这是 owner 侧的建模决定，机制无法代劳。
- **bind 错配 footgun**：把设备码 bind 到一个**不含该机 project** 的 profile（`cache-tokens bind` 支持 rebind）→ pull 照常 200、在线照常，但离线栈搁浅：运行中的 `mcp --cache` 热加载验证 token 失败后**静默保留旧快照**，新 spawn 直接报 token 无效——错误不会指向错配本身。处置：把设备码 bind 回该机 project 所在的 profile，或在该 profile 下建 project 并换发 token。bind 前核对 `profiles ls`（授权集）与该机 `.mcp.json` 用的 project。
- **未绑码（Plan 39 前签发）拉取被拒 403**：本地缓存不毁，owner 跑 `cache-tokens bind` 补绑后即恢复。
- **自动保鲜是 `mcp --cache` 进程内置的**（spawn 惰性拉取 + 后台轮询快照修订号 + 会话内按 TTL 懒检查 + 热加载）——不是常驻 daemon，也无需 OS 调度器；权威端改配置默认 5 分钟内被轮询发现，断网时停在旧快照照常干活。
- **运行中的 `mcp --cache` 会热加载新缓存**（hash 变化即换）——拉取成功后下一次工具调用即生效，无需重启 Claude Code。在线的 serve 是每请求实时鉴权，没有这个问题。
- **离线审计分散在各机本地**：`cache-audit.log` 不回传、不合并——要集中视图得自己收。服务器的 `audit_log`（命令历史）**不进快照**，永远只在 server 侧。
- **首次 `cache pull` 必须在线**——缓存还没拉下来之前，`mcp --cache` 跑不起来（会报 `cache DEK not found` / `no such file`）（凭据文件 `cache.auth.json` 由首次成功 pull 自动写入）。
- **永离线的物理失窃 = 远程吊销解决不了**：见上"吊销"——revoke 的销毁要**回连**才兑现（≤30min lazy cadence，默认 `--cache-max-age`；`0` 关闭自动拉取，销毁则只发生在手动 pull）；永不离线的失窃机上"密文 + DEK + 二进制"三件仍在手，唯一根治 = 轮换服务器凭据。

### 自动 TLS 迁移 Runbook（从旧版明文 / 外部证书升级）

新版 serve **默认强制 TLS**（无 `--tls-cert` 时自签）。已部署的明文或外部证书部署切到指纹钉死。⚠️ **顺序铁律：先升全部工作机并配 pin，最后才升 serve**（升 serve 瞬间其变 TLS-only，旧明文 client 直连会断）：

1. **先升级【所有工作机】二进制**到含自动 TLS 的新版（serve 暂不动）。
2. **拿指纹**：在 serve 机跑 `sshmgr serve cert-info` —— 打印当前（或首次生成）的 SPKI 指纹 `sha256:...`。幂等。
3. **各工作机把指纹配上**（任一形式）：
   - 重新 `cache-tokens add`（默认把指纹打进设备码输出，形态 `<码>:<指纹>`）；或
   - 在调度器配置（systemd unit / 任务计划 / launchd plist）的 `Environment` / `EnvironmentVariables` 里加 `SSHMGR_SERVE_PIN=sha256:<指纹>`。
4. **【最后】重启 serve** → 从此强制 TLS，启动日志打印 `client pin: <指纹>`。
5. **各工作机手动 `cache pull` 带新 `--pin` 重拉一次**：迁移机**缺 cred（还没有 `cache.auth.json`）或仍持旧 pin** 的，都需要这一次手动重拉——自动拉取依赖已持久化的凭据（缺 cred 不会触发；持旧 pin 会因指纹失配而失败），替代不了这步收尾（也可走调度器：env 配好 `SSHMGR_SERVE_PIN` 后定时 `cache pull`）。成功后写入/更新 `cache.auth.json`（含新 pin）→ 走 TLS + 指纹钉死成功，自动拉取自此恢复正常。

> ⚠️ **新策略（默认安全）**：新 client **无 pin 默认 hard-fail**（拒连），不再静默明文回退。明文拉取需显式 `--allow-plaintext` opt-in（仅调试/连旧明文 serve 用）。所以迁移必须先把 pin 分发到所有工作机（第 3 步），不能依赖"自动回退"。

> ⚠️ **旧二进制 client（完全没有 pin 逻辑）对新版 serve（强制 TLS）**：旧 client 用明文 `http.DefaultClient` 打 TLS-only 的 serve，握手必败。**对策就是第 1 步：把每台工作机的二进制先升上来**。所以顺序铁律是 load-bearing 的 —— 别先升 serve。

### serve 证书密钥轮换 Runbook（私钥疑似泄露 / 迁移到新机）

serve 自签证书长生（不靠过期驱动轮换），但若私钥疑似泄露或迁移到新机，需重签 + 全量重新交接指纹：

1. 在 serve 机**同时删** cert + key + init-marker：
   `rm "<VaultDir>/serve-cert.pem" "<VaultDir>/serve-key.pem" "<VaultDir>/.serve-cert-initialized"`
   （⚠️ 必须三个一起删。只删 cert/key 而 marker 还在 → serve 拒启动，防误删静默重生。）
2. 重启 serve → 生成全新 ECDSA P-256 key + 新自签证书 + 新 marker。
3. `sshmgr serve cert-info` → 拿**新** SPKI 指纹。
4. **全量重新 enroll** 所有工作机：重新 `cache-tokens add` 发带新指纹的设备码，或更新各机 `SSHMGR_SERVE_PIN=<新指纹>`。旧 pin 全部失配（看起来像 MITM，属预期）。
5. 各工作机手动 `cache pull` 带新 `--pin`（会同时更新 `cache.auth.json` 里的 pin）→ 走新指纹成功；之后的自动拉取恢复正常。

> 注：重签 = 所有客户端 pin 失效（硬失败，不是静默泄露）。这是指纹钉死的预期代价：信任根是公钥，换 key 必须重新交接。

---

## 主机密钥锚定：锚定转发与带外锚定（Plan 48）

> **一句话**：首次信任一台目标服务器（把它的主机密钥锚进权威 vault）需要两样东西——**到目标的网络通路**和**可写的权威存储**。这两样常在不同机器上（工控网段只有笔记本一块网卡可达，broker 对目标没有路由）。Plan 48 给两条路：**锚定转发**——能连到目标的那台工作机首连时，把看到的主机密钥经 broker 落库（自动、带审计）；**带外锚定**——owner 拿到指纹后一条命令手工登记。护栏三条不可协商：**仅可新增**（已有锚绝不覆盖）、**仅在线转发**（broker 不可达即失败，不排队不留本地状态）、**全部落审计**。

### 前置条件：先想清楚两个问题

**① 目标首次连接的发起位置在哪里？** 锚落在「谁先连上目标」那一侧：

| 谁能连到目标 | 首次信任怎么完成 |
|---|---|
| broker 自己可达（常规内网） | owner 侧任何连接的首次信任照旧（vault 可写，直接落锚）——无需任何新操作 |
| 只有某台工作机可达（如工控网段只接了笔记本一块网卡） | 该机的 agent 首连时自动**锚定转发**（见下），零仪式 |
| 当前谁都连不上 / owner 想人工把关 | **带外锚定**：`sshmgr servers pin-hostkey <名> --fingerprint <指纹>` |

**② 首连时 broker 不可达怎么办？**（工作机与 broker 之间的链路断了，或 serve 停机）——首连失败，不留任何状态，错误文案逐字是：

```
host key for <host>:<port> is unknown and cannot be pinned here (presented fingerprint: <呈现指纹>). Retry while the broker is reachable — the pin is then forwarded and audited automatically — or ask the owner to run: sshmgr servers pin-hostkey <name> --fingerprint <呈现指纹>
```

两条补救路径都在文案里：**回网后重试**（broker 可达时重连，锚自动转发落库），或 owner 走**带外锚定**（指纹从目标机屏幕、`ssh-keyscan <目标>` 输出等带外渠道取得后登记）。

### 锚定转发：行为与边界

- **触发时机**：`mcp --cache` 的 agent 首次连接一台「尚无锚」的目标时，在握手回调里把**实际看到的**主机密钥 POST 给 broker（`/pin-hostkey`——与拉快照同一个设备码闸、同一 TLS 指纹钉死通道，不新增任何认证形态）。
- **三个前提**，缺一即拒（fail-closed，不留本地状态）：
  1. **broker 在线**（转发最多等 10 秒）——离线不是排队的理由；
  2. **pinned TLS**——拉取路径的明文逃生门（`--allow-plaintext`）对转发**不存在**（改锚是安全敏感变更通道，比拉取更严是有意为之）；
  3. **目标条目在该设备绑定 profile 的授予范围内**——未授权的条目转发被拒（403，文案指引：owner grant 后 `cache pull` 再试）。
- **成功形态**：broker 落锚（**仅可新增**）+ 同一事务写审计行（`pin-forward`：设备名 + 指纹 + 受影响条目清单），工作机本地同步落锚，**握手当场继续——首连一次成功**。owner 在 broker 侧 `sshmgr audit` 可见全过程；serve 日志对每次转发请求（含被拒的）都留一行。
- **目标已有锚**：与转发的密钥**不同** → 拒绝（409），客户端文案指引「`cache pull` 后重试」——拉到权威锚后连接自见分晓；**等值** → 自动放行（见下节）。
- **吊销设备的转发尝试不毁本地缓存**：转发收到 401（设备码无效/已吊销）只是当次失败；销毁缓存的隔离只发生在拉取路径——一次带错设备码的转发不会误杀整份缓存。

### 跨会话自动闭合：一次多余请求，零仪式

「本进程已转发过」只记在内存里——进程退出即失。所以工作机重启 agent 进程后（本地缓存还没保鲜到含新锚时）再连同一目标：再转发一次 → broker 回「已有等值锚」→ 客户端**自动放行**，握手继续。用户可见的全部代价 = 一次多余的内部请求，**不需要任何操作**。

### 锚的来源元数据（谁落的锚，快照里看得见）

每个锚带三个来源字段，随快照分发（`servers pin-hostkey --list` 与各机快照里都有）：

| 字段 | 取值 | 含义 |
|---|---|---|
| 来源（pin_source） | `tofu` / `forward` / `manual` | 自动首次信任 / 转发 / owner 手工登记 |
| 格式（pin_format） | `blob` / `fingerprint` | 存完整密钥字节 / 只存指纹串（两种比较安全等价） |
| 设备（pin_device） | 设备码名 | 转发来源的发起设备（其余来源为空） |

> ⚠️ **跨轮廓可见（有意）**：锚按「主机:端口」全局唯一——同地址**所有**持有条目的 profile（包括与发起设备毫无其他交集的 profile）都能从快照看到「这个地址曾被哪台设备名、何时首信过」。这是有意保留的：它是发现异常锚定的**主要检测面**（见下「清毒完整时序」）。

### owner 命令参考：`servers pin-hostkey` 六种形态

| 调用 | 作用 |
|---|---|
| `servers pin-hostkey <名>` | 显示该条目地址上的锚：指纹 + 格式 + 来源 + 设备 + 登记时间；无锚则明说 |
| `servers pin-hostkey --list` | 全量锚清单；**没有任何条目指向的锚标 `[orphan]`** |
| `servers pin-hostkey <名> --fingerprint SHA256:… [--force]` | 按指纹锚定（`ssh-keygen -lf` 打印的规范形态，解码必须恰 32 字节——打错字符当场拒）；已有锚且未指定 `--force` → 拒绝并显示现存指纹与来源 |
| `servers pin-hostkey <名> --from-keyscan <文件\|-> [--force]` | 从 known_hosts 行 / `ssh-keyscan` 输出锚定；同一主机出现**多个不同密钥**时拒绝（存储模型是一地址一锚，猜算法等于赌服务器下次呈现哪把钥——先首连触发转发，或从扫描输出选一把走 `--fingerprint`） |
| `servers pin-hostkey <名> --clear` | 删除该地址的锚（幂等；回到待首次信任态） |
| `servers pin-hostkey --clear --hostport <host>:<port>` | 按地址直达删锚——**条目已删/改址后的孤儿锚唯一清除通道** |

- 全部变更动作（锚定 / `--force` 覆盖 / 清除）落审计；`--force` 是覆盖既有锚的**唯一**通道（输出先显示事务内读到的旧指纹，再显示新指纹）。
- `--clear` 删的是**全局锚行**：共享该地址的全部条目一起回到待首次信任态——输出与审计都带受影响条目清单；无锚时清除是幂等成功、不落审计。

### 清毒完整时序（设备码失窃 / 疑似毒锚）

锚定转发把「落锚权」交给了持有设备码的那台设备——它若失窃，攻击者可能给任意地址落**毒锚**（用伪造的主机密钥登记锚，后续连接被导向冒充者）。完整消毒按下面的顺序，**每一步都不能省**：

1. **吊销设备码**：`sshmgr cache-tokens revoke <名>`（先断源；见[「吊销」](#吊销机器失窃--设备码泄露)节，失窃 = 设备码 + project token 双吊销）。
2. **找出它转发过的全部锚**：`sshmgr servers pin-hostkey --list`——按设备名列出它的转发锚；条目已删/改址的会标 `[orphan]`。
3. **逐条清除**：孤儿锚走 `--clear --hostport <host>:<port>`，活条目走 `servers pin-hostkey <名> --clear`；核对输出里的受影响条目清单与被删指纹（审计同步留痕）。
4. **合法重锚**：对每台受影响目标，用可信来源重新锚定——owner 从可靠渠道拿指纹走 `--fingerprint`，或让可信设备重新首连（触发锚定转发，走审计）。
5. **作用域内所有设备 pull 到位前，不算消毒完成**：`--clear` 只清权威 vault——锚随快照进了各工作机的 `cache.bin`，已拉走的毒锚拷贝**不会被收回**。未重新 pull 的设备对毒钥**继续放行**、对合法重锚钥**报假不匹配**。等作用域内每台设备 `cache pull`（或等 ≤30min 自动保鲜）拿到新快照，消毒才闭环。
6. **clear 完成之后才打备份**：毒化后、清除前打出的备份（NAS 定时快照或 export 文件）里含毒锚——日后「删库重建 + import」恢复时会原样带回，绕过全部审计。**先清毒（含重锚），后打新备份；毒化窗口内的更早备份弃用**（或明确标记不可用作恢复源）。

### 条目删除 / 改地址后的锚残留

锚的归属键是「主机:端口」——**删除条目或改条目地址，锚原地不动**（不迁移、不回收）。后果与补救：

- 同地址**重新录入**条目 → 静默继承旧锚：期间那台服务器若换过密钥，首连会报假性不匹配（错误文本带双指纹，核对后 `--clear` 重走首次信任）。
- 彻底废弃的地址 → 锚变成孤儿：`servers pin-hostkey --list` 找 `[orphan]` 行，`--clear --hostport <host>:<port>` 清除。

### 混布窗口：旧客户端的「possible MITM」假警报

**升级窗口内**（serve 已到 v0.15.0、部分工作机还是 v0.15.0 之前的版本）有个要知道的现象：带外锚定落的是「指纹锚」（只存指纹串）。旧版客户端不认识这个格式，把指纹串当密钥字节去比对——必然不匹配，于是把**完全合法的锚**报成「host key mismatch: possible MITM」。

- **现象范围**：只有旧设备连接「owner 用 `--fingerprint` 锚定过的目标」时告警；转发与自动首次信任落的锚（完整密钥字节）不受影响。
- **解法**：把该机的 sshmgr 升级到 v0.15.0 即解，别做其他操作。
- **别对告警脱敏**：这条假警报与真告警文本相同——正确处置不是「忽略它」，而是「核对目标是否刚做过带外锚定：是则升级客户端；否则按真中间人处置」。

---

## 客户端元数据编辑（Plan 51）

> **一句话**：工作机上的 agent（缓存模式）可以把它探明的服务器信息（硬件、
> 部署了什么、注意事项）直接写回权威 vault——不再需要 owner 登 NUC10 手工
> 维护。写受三重护栏：设备码认证 + 授权档（profile）授予集合、revision 乐观
> 锁（与 owner 编辑互踩必被拦）、单事务审计（旧值截断入行，写坏多半可手工改回）。

### 面向谁

- **agent**（缓存模式专属工具 `update_server_metadata`，权威端本机 agent 面没有
  此工具）：探完一台服务器，把验证过的发现记回去。语义=部分更新：省略字段=
  保持原值、空串=清空；`expected_revision` 取自 `list_servers` 输出的
  `revision`。
- **owner**：NUC10 上照旧 Web UI / 命令行编辑；两边的写共用同一把 revision 锁，互相
  踩踏会得到明确的 409 而不是静默覆盖。

### 服务端形态

- 路由 `POST /server-metadata`，与 `/snapshot`、`/pin-hostkey` 同一个设备码
  闸门；目标条目必须在该设备码绑定 profile 的授予集合内（越界 403，措辞故意
  含糊不泄露库形状）。
- 409 响应带当前 revision 与六字段现值——agent 一跳内合并重试，无需 cache
  pull（响应内容 ⊆ 该设备码下一次快照拉取可自算的内容，零新增泄露）。
- 审计行 `meta-edit`：设备名 + 改动字段清单 + 每字段旧值截断 200 字节。
- **全局开关默认开**（升级即生效）：`serve --metadata-edit=false` /
  环境变量 `SSHMGR_SERVE_METADATA_EDIT=false` / vault 设置
  `serve.metadata_edit=false`（显式环境变量 > 显式命令行参数 > vault 设置 >
  默认开）。关闭时该路由 403，工具报「owner 已关闭」。

### 混布与升级

旧 broker（无此路由）遇到新客户端的工具调用 → 404 → 工具错误指引 owner 升级
broker 后重试；新 broker 对旧客户端零影响（新路由/新列/新 JSON 字段全部可
忽略）。旧缓存快照里没有 `revision` 字段（一律读 0）：首次编辑若已被别人写过
会 409 一次，照错误里的现值重试即收敛。

---

## 多实例（同机多 agent Plan 40 第一批）

> **一句话**：同一台工作机上 N 个 agent（各持不同 project token / 设备码 / profile）各自拥有**独立的离线 cache 实例**——独立目录、独立 DEK、独立审计、独立 MAX_OFFLINE 时效，互不串扰、泄露不连坐。
>
> 实例 = 设备码 name = profile 授权单元（**三位一体**）：`cache-tokens add --name laptop-agentA` 发的名字就是实例名，该实例的拉取范围就是这个码绑定的 profile。命名纪律建议 `机器-实例`（如 `laptop-agentA`），与运维台账一一对应（不强制）。
>
> **空机器首次 enroll 自动归位（批2）**：真空机上裸 `cache pull` 连 `--instance` 都不用带——材料按响应头 name 直落 `instances/<name>/`。详见下「首次 enroll 自动归位」；收尾只差一步：手工 `.mcp.json` 里给 `mcp --cache` 补上 `--instance <name>`。

### 它解决什么

上面的单实例形态（Plan 12）一台工作机只有一份 cache——同机第二个 agent（不同 profile 的 project token）在 `mcp --cache` 的 token 验证处 spawn 即失败：fail-closed 不越权，但第二个 agent **没有离线能力**。Plan 40 把多实例做成一等公民：N 个 agent = N 个实例 = N 份独立 cache/DEK/设备码/审计/时效策略，谁的授权进谁的目录。

### 目录布局

```
<UserConfigDir>/ssh-manager/                    ← 默认实例（存量零变化）
├── cache.bin / cache.meta.json / cache.auth.json
├── cache-audit.log / cache.config.json / quarantine/
└── instances/<name>/                           ← 命名实例（每实例同构一套）
    ├── cache.bin / cache.meta.json / cache.auth.json
    ├── cache-audit.log / cache.config.json / quarantine/

<VaultDir>/                                     ← DEK 布局（保持与 cache 目录分离）
├── cache-dek.key                               ← 默认实例 DEK（现状）
└── cache-dek-<name>.key                        ← 命名实例 DEK（每实例一份）
```

- 实例目录：`UserConfigDir()/ssh-manager/instances/<name>/`（Windows `%AppData%\ssh-manager\instances\<name>\`）。
- **每实例独立 DEK**：`<VaultDir>/cache-dek-<name>.key`——A 实例的目录连同其 DEK 单独泄露，**解不开 B 实例的 cache.bin**（泄露不连坐）。`SSHMGR_CACHE_DEK_DIR` env 可整体重定位 DEK 目录（测试/迁移 seam，与 `--instance` 可共存）。
- **name 纪律**（owner 起名时即生效，双端校验）：`^[A-Za-z0-9]([A-Za-z0-9._-]{0,62}[A-Za-z0-9])?$`（1-64 字符，首尾必须字母数字）+ 首个 `.` 前的首段不得为 DOS 保留名（`CON`/`PRN`/`AUX`/`NUL`/`COM1-9`/`LPT1-9`，casefold 比对）+ **大小写变体终身唯一**（NTFS 目录名大小写不敏感，`agentA` 与 `AGENTA` 视为同名；revoke 后重发变体同样拒）。存量库若已有碰撞/非法 name，serve 升级后**拒绝启动**（见 [compat-matrix.md](./compat-matrix.md)）。

### enroll 双 agent 流程（例：agentA / agentB 同机）

**Step 1（服务器侧）**：发两个设备码，各绑各 profile——

```bash
sshmgr cache-tokens add --name laptop-agentA --profile team-a
# Authorization code for "laptop-agentA" (shown once): <设备码A>
# On the work machine:
#   sshmgr cache pull --url https://192.0.2.5:7878 --token '<设备码A>:<指纹>' --instance laptop-agentA

sshmgr cache-tokens add --name laptop-agentB --profile team-b   # 同上，得 <设备码B>
```

**Step 2（工作机）**：两次拉取，各进各实例——

```bash
sshmgr cache pull --url https://192.0.2.5:7878 --token '<设备码A>:<指纹>' --instance laptop-agentA
# → pulled N servers / M credentials into .../instances/laptop-agentA/cache.bin
sshmgr cache pull --url https://192.0.2.5:7878 --token '<设备码B>:<指纹>' --instance laptop-agentB
```

**Step 3（工作机）**：两个 agent 各配各的 `.mcp.json` 条目（stdio 形态）——每条 = 上面 Plan 12 的离线 `mcp --cache` 形态，`args` 里多一个 `--instance <name>`：

```json
"ssh-agentA": {
  "command": "sshmgr",
  "args": ["mcp", "--cache", "--instance", "laptop-agentA"],
  "env": { "SSHMGR_TOKEN": "<agentA 的项目token>" }
},
"ssh-agentB": {
  "command": "sshmgr",
  "args": ["mcp", "--cache", "--instance", "laptop-agentB"],
  "env": { "SSHMGR_TOKEN": "<agentB 的项目token>" }
}
```

（两条放同一份 `.mcp.json` 的 `mcpServers` 对象下、键名不同即可；单 agent 机器就一条。命令行直接跑 = `sshmgr mcp --cache --instance laptop-agentA`；token 也可 `--token` 传，`.mcp.json` 推荐 env 形态，理由同 [agent-access.md](./agent-access.md)——消除 argv/ps 暴露面。）

> **真空工作机的简化形态**（批2 起）：空机上第一次拉取的码**可以省掉 `--instance`**——裸 pull 自动归位进同名实例（见下节）；第二枚码再裸拉同样归到它自己的实例目录（归位后默认槽仍真空，逐码各自归位、互不干扰）。显式 `--instance` 永远可用，语义更直白。

### 首次 enroll 自动归位（批2）

**一句话**：满足全部条件的裸 `cache pull` / 向导首拉，把整套 cache 材料（bin/meta/audit/quarantine 解析 + auth 连动落槽）直接放进 `instances/<响应头 name>/`——"新机开箱即实例形态"，不再有"先落默认槽再手动搬"的中间窗口。

**触发条件（"真空 v4"，四条同时成立才归位）**：

| # | 条件 | 反例 |
|---|---|---|
| 1 | 无显式路由（不带 `--instance`；pair 首拉同享此路径） | 显式路由已是命名实例 |
| 2 | pinned TLS 且 serve 下发设备码 name 响应头（`X-Sshmgr-Device-Name`，serve ≥v0.11.0）且 name 过白名单校验（非法 → **拒写盘**，owner 改名重发） | plaintext 与老 serve 无头 |
| 3 | 默认槽 `cache.bin`、`cache.auth.json`、`cache.meta.json`、`cache.config.json` **四个文件均不存在** | meta/config 任一在场 = 该槽"曾有材料/曾配置"的**意图标记** |
| 4 | `SSHMGR_CACHE_DIR` 与 `SSHMGR_CACHE_DEK` 均**未设置** | 任一在场 = 单槽完全覆盖语义 |

条件不全即走老路径写默认目录——**不归位七态**一览：

| 不归位态 | 行为 |
|---|---|
| 老 serve（响应头缺失） | 默认目录 + 升级 WARNING |
| plaintext（`--allow-plaintext`，无头） | 默认目录 |
| auth 在而 bin 无（半写态恢复期） | 默认目录 + 门禁补记 |
| `cache.meta.json` 在场 | 默认目录（存量机器零迁移的根基——只要成功 pull 过一次就有 meta） |
| `cache.config.json` 在场 | 默认目录（MAX_OFFLINE 策略就地生效） |
| `SSHMGR_CACHE_DIR` 在场 | 写 override 目录 |
| `SSHMGR_CACHE_DEK` 在场 | 默认目录、材料用 env DEK |

（`SSHMGR_CACHE_DEK_DIR` 只整体搬 DEK 根目录，不在七态之列——归位照常，实例 DEK 落 env 目录。）

补充语义：

- **幂等**：归位后再裸 pull 同一码 → 认出同身份实例、原槽覆写放行，无 flag 刷新不需要任何 flag。
- **门禁照常**：目标实例目录已持他人身份（exact 比对）→ 拒且**零写盘、零新增目录、零新增 DEK**；目标目录在而无 bin（auth-only/空目录）→ 放行（fresh-slot，面板新实例 enroll 的闭合通路）。
- **CLI 归位提示行**（pull 输出末尾认这一行就知道发生了什么）：

  ```
  first enroll located to instance laptop-agentA — mcp --cache needs --instance laptop-agentA in .mcp.json (bare cache pull re-locates idempotently; only the agent's cache-mode launch is affected)
  ```

- **CLI-first 收尾一步（必读）**：CLI 路径没有向导接入卡——**手工 `.mcp.json` 必须自己补 `"args": ["mcp", "--cache", "--instance", "<name>"]`**。提示行的两层含义：继续裸 `cache pull` 刷新不受影响（幂等再归位），真正受影响的只是 agent 的 cache-mode 启动那条链。

### enroll 双 agent 全程形态（批2 picker · Plan 42 后口径）

同机双 agent 的少走命令形态（客户端 Web UI 可查看与切换实例；入网/换码 = `sshmgr pair`）：

1. **agentA**：`sshmgr pair --instance laptop-agentA`（批准时选 profile-a）→ 首拉自动归位进 `instances/laptop-agentA/`；产物 `pair.laptop-agentA.mcp.json` 的 `args` 自动带 `"--instance", "laptop-agentA"` 及注释行（`本机 cache 位于实例槽 instances/laptop-agentA/——args 必须带 --instance laptop-agentA。`），照抄即可。
2. **agentB**：再跑一条 `sshmgr pair --instance laptop-agentB`（批准时选 profile-b）→ 归位进自己的实例槽、产物各带各的 `--instance`。
3. `sshmgr ui` 打开客户端页面可随时在两实例间切换查看（「运维 → 客户端」实例表行内「切换」；命令行用 `--instance`）；「立即同步」只作用于当前选中实例。

### `--instance` 用法一览

| 命令 | 形态 |
|---|---|
| 拉取 | `sshmgr cache pull --url ... --token ... [--pin ...] --instance <name>` |
| 状态 | `sshmgr cache status --instance <name>`（单实例详情）；**无 flag = 列全部**（默认槽一行 + 每实例一行；单实例加载失败渲染为该行错误，不中断列表） |
| MCP | `sshmgr mcp --cache --instance <name>`（`.mcp.json` stdio 形态见上） |
| 配置时效 | `sshmgr cache config [--instance <name>] [--max-offline 24h]`（省略 `--max-offline` = 只读显示当前 cap 与来源；详见下「`cache config` 子命令」） |

- **env × flag 互斥**：`SSHMGR_CACHE_DIR` 或 `SSHMGR_CACHE_DEK` 显式设置**且**带 `--instance` → CLI 层报错（这两个 env 是单槽完全覆盖，混用会静默路由错实例 / 令多实例共享同一 DEK）。`SSHMGR_CACHE_DEK_DIR`（目录级 DEK seam）与 `--instance` **可共存**。
- **`mcp --cache` 无 flag 且默认目录无 cache 而 `instances/` 下有实例 → 报错列出实例清单**并指引 `--instance <name>`——读到哪个实例必须显式，不自动猜。`cache status` 不受限（列表命令，恒列全部）。
- **`--instance` 强一致校验**：serve 在 `/snapshot` 响应下发设备码 name（`X-Sshmgr-Device-Name` 头，pinned TLS 防篡改）；pull 时头 name ≠ flag name → **写盘前拒**（防 owner 发码张冠李戴——实例目录与授权错位）。**`--instance` 需要 serve ≥v0.11.0**：老 serve 无此头 → 拒 + 提示升级（"upgrade the serve, or drop --instance"）。
- **默认实例身份门禁**（无 flag 的 pull，写盘前生效）：默认目录已有 `cache.bin` 时，serve 下发的 name 与 meta 记录的 `device_name` 比对——**异码 → 拒**（三选一指引：这是第二台设备的码就改用 `--instance`；要换默认实例的码就走下方换码 runbook；owner 用 `cache-tokens ls` 核对发码）；**存量机器 meta 无 `device_name`**（字段随本设计新增）→ 放行 + 本次 pull 补记（零迁移零感知）；**meta 缺失/损坏但 bin 在 → 拒**（真异常态）。这关掉的是"异码静默覆盖"的**现状敞口**（该覆盖行为在旧版本即存在）。老 serve 拓扑（无头）下门禁跳过 + WARNING 提示升级。**残余（规格登记）**：降级拉取（明文 `--allow-plaintext`，或 Plan 40 前的老 serve 无 `X-Sshmgr-Device-Name` 头）不携带可信身份——门禁跳过、照常落盘，且本次写盘会把 `cache.meta.json` 的 `device_name` 重写为**空**，已登记身份即被抹除、跨码窗口重新打开，直到下一次 pinned pull 重新补记为止（前置条件是拿到本机 CLI 控制权，属同机威胁，见 [threat-model.md §1.1](./threat-model.md)）。

### 边界（如实·批2 更新）

- **多实例现状（TUI 删除后）**：客户端 Web UI 的实例表做会话内切换（材料齐全的实例才能切换）；`SSHMGR_CACHE_DIR` / `SSHMGR_CACHE_DEK` 单槽覆盖环境变量的语义仍只在缓存加载层生效；入网/换码 = `sshmgr pair`（`--force` 承接换码语义——Plan 46 起零清理先行，失败旧槽完好）；实例删除 = 命令行 `cache instances rm`（见下「实例删除」节——TUI 时代的 picker 删除入口已随 TUI 删除）。无人值守的批量刷新仍推荐计划任务 wrapper：每实例一条任务 + 各自的 env 文件（设备码是 per-instance 的；客户端页面的「立即同步」只管当前选中实例）。
- **自动归位只作用于真空机首次 enroll**：存量默认槽机器**永不自动迁移**（意图标记 meta/config 在场即不归位）——要进实例形态显式 `--instance` 重新 enroll，或按下方 runbook v2 清三件套后裸拉归位。
- **doctor 已感知命名实例**（2026-08-27 实现、2026-09-15 抢救合并，随下版发版生效）：`doctor` 枚举 `instances/<name>/` 逐实例诊断（行名 `client-cache[<name>]`，sidecar 矩阵与默认行同源：DEK 缺 → FAIL / auth 缺 → WARN / 超离线 cap → WARN「下次使用即自毁」/ 空 slot → INFO）。只有命名实例的机器，默认 `client-cache` 行不再误报"cache 缺失"——降级为 INFO 并指向下方实例行（全空机器仍 FAIL）。`SSHMGR_CACHE_DIR` / `SSHMGR_CACHE_DEK` 单槽覆盖生效时整组跳过（一行 INFO 可闻）。
- 存量单实例机器**零迁移**：无 flag 的 pull/mcp/status 行为与旧版一致（门禁对存量空 `device_name` 走补记分支）。

### 失窃响应（多实例口径）

- **吊销设备码**（`cache-tokens revoke laptop-agentA`）= 切断未来 pull + **销毁本机该实例材料**：该实例下次 pull（手动或自动保鲜 ≤30min）收到 pinned 401 → 四件销毁（DEK / `cache.auth.json` / `cache.bin`→隔离 / `cache.meta.json`）——**只毁这一个实例**，同机其他实例不受影响（销毁粒度 = 实例，见上「吊销」节的销毁语义）。
- **已可能外泄的凭据必须轮换**（server 端 re-credential，受影响 profile 的**全部**凭据）——吊销销毁的是"本机这份副本 + 未来的拉取权"，**不消除已发生的外泄**；永不离线的机器持有"密文 + DEK + 二进制"三件套，唯一根治仍是轮换服务器凭据（见上「吊销」节与 [threat-model.md §3.6](./threat-model.md)）。
- **吊销纪律（快速断 agent 的顺序）**：先吊 **device code**（该实例下次 pull 即销毁 cache，切断离线能力），再吊 **project token**（下次保鲜拉到的新快照已无该 project → 本地 spawn 闸拒绝；≤30min）。两个都吊 = 双保险——完整三路径见上「吊销」节。

### 默认实例换码 runbook（v2）

更换默认实例的设备码 = 清除默认目录 cache 材料**三件套**后重新 enroll：

```bash
# 在默认 cache 目录（<UserConfigDir>/ssh-manager/）删除三件：
#   cache.auth.json + cache.bin + quarantine/（整目录）
# ⚠️ cache.meta.json 与 cache.config.json 千万保留（见下）
sshmgr cache pull --url https://192.0.2.5:7878 --token '<新码>:<指纹>'
```

- **meta/config 是默认槽的意图标记，删了重 enroll 会被归位走**：两者任一在场 = "这个槽有主"，重 enroll 按老路径写回默认目录；两个都删（或 `rm -rf` 整目录）= **机器重置语义**——下次裸 pull 触发[自动归位](#首次-enroll-自动归位批2)，材料落 `instances/<响应头name>/`，手工 `.mcp.json` 的 `--instance <name>` 也得跟着改。日常换码**不要**这么干；要彻底重置时这反而顺手。
- 身份门禁拒绝文案同口径（三选一里的选项 2 原文）：清三件套重 enroll——"KEEP cache.meta.json and cache.config.json — they mark this as the DEFAULT slot; deleting them re-routes the re-enroll into instances/"。
- **保留的 meta 还带着旧 `device_name` 是特性不是残留**：bin 已删后门禁对该槽不生效，下次成功 pull 时 meta 随写盘覆盖刷新——无害痕迹，不必手工清理。
- **config 保留 = MAX_OFFLINE 策略原地继承**（时效是目录/槽位属性，不随设备码变化）；想连策略一起换用 `cache config --max-offline`（见下节）。
- 清三件套的语义 = 按目录/槽位：旧身份的隔离材料（`quarantine/`）一并清除，不留。
- 命名实例换码 = revoke 旧码 + `cache-tokens add` 同名（或新名）新码 + 该实例重新 `cache pull --instance <name>`（`--instance` 门禁保证同目录同身份；要彻底重来删该实例目录再 enroll 亦可——`sshmgr cache instances rm <名>` 一条命令清双根（见下「实例删除」节），注意此时裸拉也会归位回同名实例）。

### MAX_OFFLINE 持久化（cache.config.json）

MAX_OFFLINE（到龄自废上限，见上「离线缓存到龄自废」节）从**进程 env** 升级为可持久化的 **per-instance 配置文件**——env 是进程属性（"把 env 铺满所有进程"正是历史锚抹除 bug 的根因），config 是机器/实例属性：

```bash
sshmgr cache pull --url ... --token ... --max-offline 24h
# pinned pull 成功后写入该实例目录的 cache.config.json：{"max_offline":"24h"}
```

- **优先级：env `SSHMGR_CACHE_MAX_OFFLINE` > `cache.config.json` > 关**（env 保留为应急/测试 override）；env 在场时跑 `pull --max-offline` → 输出 WARNING（config 在 env 清除前不生效，防止误以为持久化已生效）。
- 校验与 env 完全同构（Go duration 文法，≥1h，非法 fail-closed）；明文存储（是策略不是凭据）；原子写。**明文 pull 不持久化该 flag**（明文拉不出时间锚，带了上限反而载不动）——给 WARNING 不静默。
- 不传 `--max-offline` 的 pull **不动**现有 config。config 进**每个实例自己的目录**（默认实例在默认目录、命名实例在 `instances/<name>/`）——时效 per-instance。独立查看/写入见下「`cache config` 子命令」。

### `cache config` 子命令

```bash
sshmgr cache config                                # 只读显示默认槽 cap + 来源
sshmgr cache config --instance laptop-agentA --max-offline 24h   # 给命名实例持久化上限
sshmgr cache config --max-offline 168h             # 给默认槽持久化上限
```

- **只读显示形态**：`instance: laptop-agentA (<目录>)` + `cap: 24h0m0s (source: file)`（Go duration 文法渲染）；来源三态 `env > file > off`，无上限渲染为 `cap: off (no offline limit)`。
- **仅对已存在实例可读可写**：目标实例目录不存在 → 报错含 enroll 指引（提示 `cache pull --instance <name>`），**不预配置、不预建目录**——config 永远落在真实材料旁边。
- **没有 `off` 开关**：撤销上限 = 手动删该实例目录下的 `cache.config.json`。⚠️ **默认槽的 config 别顺手删**——它和 `cache.meta.json` 一起构成默认槽意图标记，删了会改变重 enroll 的归位语义（见上[换码 runbook v2](#默认实例换码-runbookv2)）。
- 写入时 `SSHMGR_CACHE_MAX_OFFLINE` env 在场 → WARNING 提示"env 清除前持久化不生效"（既有语义）；`--instance` 与两个 override env 互斥；纯配置命令——不 pull、不触发归位、无 plaintext 语义。

### 实例删除（`cache instances ls` / `rm`，Plan 46）

实例生命周期补齐删除一等公民——此前"删一个实例"只能手工 `rm -rf` 槽目录再找到 vault 目录里对应的 DEK 文件，两根容易漏一根。现在：

```bash
sshmgr cache instances ls                  # 列全部实例槽:名字/产物存在性/DEK 存在性/缓存年龄
sshmgr cache instances rm laptop-agentA    # 删一个命名实例:槽目录 + DEK 双根清理(输实例名确认)
```

- **`ls` 是纯 stat（永不解密）**：每行 = 实例名 / 槽产物存在性 / DEK 存在性 / 缓存年龄，形态 `instance: <名>  auth=有 bin=有 meta=有 config=有 dek=有  age=12m3s`（缺件标 `缺`）；**DEK 孤儿**（DEK 文件在、槽目录已不在——崩溃残迹形态，行附 rm 命令）与**半态槽**（目录在、材料有缺，行附 `⚠ 半态槽(缺 …)`）显式标注；默认槽恒有一行（`(默认实例)`，无 rm 提示）；单槽覆盖 env（`SSHMGR_CACHE_DIR`/`SSHMGR_CACHE_DEK`）在场时拒绝执行。
- **`rm` = 双根清理**：`instances/<名>/` 整目录（bin/auth/meta/config/配对产物/quarantine 全在内）+ `<VaultDir>/cache-dek-<名>.key`。确认屏列出两根**真实落点**，**输入实例名**才执行；stdin 非 TTY 直接拒绝（防脚本误删）。实例名过白名单校验（traversal `../x` / 分隔符 / Windows 保留名 / 绝对路径全拒），用户参数绝不直拼删除。
- **幂等可重试**：任一根清理失败 → 报错含**残留物清单**；重跑同一条 `rm` 即可清完（已不存在 = 幂等成功）。
- **rm ≠ 吊销（两件事，别混）**：rm 只删**本机**材料；broker 侧设备码原封不动（client 无权远程吊销）。成功输出两件配套提示：① broker 侧执行 `sshmgr cache-tokens revoke <名>`（正式切断该设备的拉取权——见上「吊销」节）；② `--write-mcp` 写在**槽外**的 `.mcp.json` 副本**不随 rm 清理**——原因明说：该目标路径不持久化（`cache.config.json` 仅存 `max_offline`），rm 无从得知其位置，请自行删除。输出另附提醒：若有 Web UI / MCP 进程正使用该实例，重启对应进程后生效。
- **默认槽不可 rm**（它没有名字）——整机清空用 `sshmgr clear`。TUI 时代 picker 行 `d` 的删除入口已随 TUI 删除，删除一律走命令行 `sshmgr cache instances rm <名>`（见 [web-ui-multi-machine.md](./web-ui-multi-machine.md)）。
- **进程内互斥（如实）**：rm / force 清理进行中，同进程并发的 pull / pair 写盘**被拒绝**（明确报错——拒绝而非排队、不交错）；**跨进程**并发不由任何文件锁拦截，由原子写（临时文件+rename）+ rm 幂等可重跑兜底。

### 过渡期纪律（直到双端都 ≥v0.11.0）

本批同船的 P0 锚修复（pinned pull 恒记服务器锚——无 env 的 pull 进程不再抹掉 `server_anchored`，旧 TUI `[s]` 同步致 `mcp --cache` 瘫痪的 bug 根治）**部署完之前**（两端任一还是 v0.10.0 时）：

- 恢复只跑**带 env 的** pull 通道（计划任务 wrapper / 显式设了 `SSHMGR_CACHE_MAX_OFFLINE` 的 shell）；
- **禁用任何手动 pull**（Web UI「立即同步」与裸命令行 pull 都算——无 env 的 pull 会再抹一次锚 → `mcp --cache` 的 provenance 闸拒载 → 该机 agent 的 SSH 工具全消失）。

双端都升到 ≥v0.11.0 后此纪律作废（任何 pinned pull 都记锚）。

---

## 相关文档

- [deployment-modes.md](./deployment-modes.md)——部署形态全景（选型总览：① 单机 / ② 多机部署 + 管理面）。
- [quickstart-multi-machine.md](./quickstart-multi-machine.md)——多机速通（pair 一条龙版）。
- [getting-started.md](./getting-started.md)——单机 stdio 从零到跑通（**默认模式**，第一次用先看这篇）。
- [agent-access.md](./agent-access.md)——project token 生命周期；断连语义（stdio spawn 边界 / 离线缓存保鲜 / 到龄自废，见「断连语义」一节）。token 管理在同一台服务器上做。
- [managing-servers.md](./managing-servers.md)——服务器增删改查（在 serve 那台**服务器**上操作）。
- [broker-host-agent.md](./broker-host-agent.md)——broker 主机上自己跑 agent 的姿势（零距离 client + 应急附录）。
- [scenarios.md](./scenarios.md)——应用场景示例（GPU 巡检、部署、端口转发……，两种模式都适用）。
- [详细参考的 "Multi-machine"](./reference.md#multi-machine-bridge-posture-on-a-vlan) 节（英文概览）。
- [compat-matrix.md](./compat-matrix.md)——client↔serve 版本兼容矩阵（升级任何一端之前先看；含 Plan 42 三步迁移）。
