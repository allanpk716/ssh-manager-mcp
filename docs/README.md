# ssh-manager-mcp 使用文档（中文）

这是一份面向**操作者（你）**的实操手册：怎么把你的 SSH 服务器接进来、怎么管、怎么授权给 AI agent（Claude Code / Cursor / 任何 MCP 客户端）去安全地操作它们。

> 仓库根目录的 [README](../README.md) 是项目首页，讲它是什么、怎么装、怎么开始用。全部工具、命令和安全模型的汇总在 [reference.md](./reference.md)。

---

## 两个角色，不要混淆

| 角色 | 是谁 | 用什么 | 能看到凭据吗 |
|---|---|---|---|
| **Owner（你）** | 人类操作者 | `sshmgr` 命令行（owner CLI） | 能（持有 master key，可解锁保险柜） |
| **Agent（AI）** | Claude Code / Cursor 等 | MCP 工具（`list_servers` / `exec_command` / …）；教程：[agent-quickstart.md](./agent-quickstart.md) | **永远不能**（只拿到命令输出 / 文件字节 / 转发端口） |

核心安全模型（**铁律**）：凭据（密码 / 私钥）只存在加密保险柜里；agent 用一个 **project token** 认证到 MCP server（即 broker），broker 自己开 SSH 连接，只把**结果**返回给 agent——**凭据字节永远不会出现在任何工具返回里**。Agent 自己的 `ssh`（就算它有 shell）也登不进去，因为 `~/.ssh` 和 `ssh-agent` 里根本没有它能用的凭据。

详细的安全模型与授权机制见 [agent-access.md](./agent-access.md)。

---

## 目录

| 文档 | 解决什么 |
|---|---|
| [quickstart-single-machine.md](./quickstart-single-machine.md) | **单机版新手教程（图文 + 视频）**：第一次用先看这篇。从下载、启动、添加服务器到让 AI 真正查一次，全程用浏览器页面操作，不需要任何基础。 |
| [quickstart-multi-machine.md](./quickstart-multi-machine.md) | **多台电脑共用新手教程（图文 + 视频）**：一台机器当中心机保存服务器和密码，其他电脑批准后加入，全程用浏览器页面操作。 |
| [advanced-single-machine.md](./advanced-single-machine.md) | **单机版高级教程（图文 + 视频）**：危险命令保护、密码与密钥、后台任务、传大文件、共享存储、软件清单、备份——每个功能解决什么问题、怎么用。 |
| [advanced-multi-machine.md](./advanced-multi-machine.md) | **多台电脑共用高级教程（图文 + 视频）**：在中心机上设一次，所有电脑生效——权限分组、规则、密钥、共享、清单、备份。 |
| [agent-install.md](./agent-install.md) | **给 AI agent 的安装教程**：让你手上的 AI 帮你下载、校验、启动，密码由你自己在页面里填。 |
| [agent-quickstart.md](./agent-quickstart.md) | **给 AI agent 的使用教程**：两分钟读完，讲清楚用哪个工具、哪些事不能做、报错怎么办，附可贴进 CLAUDE.md 的规则。 |
| [deployment-modes.md](./deployment-modes.md) | **部署形态全景（选型总览）**：单机 / 多机部署 + 管理面——一共几种部署方案、各自优劣、怎么选。第一次选部署方式先看这篇。 |
| [getting-started.md](./getting-started.md) | **从零到跑通**：装好 → 解锁 → 加第一台服务器 → 建 profile + project → 配进 Claude Code → 让 agent 跑第一个任务。喜欢用命令行、想了解全部选项的看这篇。 |
| [managing-servers.md](./managing-servers.md) | **新增 / 编辑 / 维护 / 删除服务器**：`servers add` / `edit` / `ls` / `rm`、`import` 批量导入、`gc` 的全部用法，含换密钥、sudo、tags、备注（description）。 |
| [agent-access.md](./agent-access.md) | **授权 AI agent**：project token 怎么生成、`.mcp.json` 怎么配进 Claude Code / Cursor、token 轮换 / 暂停 / 吊销的断连语义、多 agent 隔离、紧急处置。 |
| [scenarios.md](./scenarios.md) | **应用场景与示例**：GPU 巡检装包、读 root-only 日志、上传部署、端口转发连数据库、拉日志排查、多环境隔离、token 泄露处置、owner 自己直连。 |
| [multi-machine.md](./multi-machine.md) | **多机部署 + 离线只读缓存（Plan 12）+ 配对入网（Plan 42）+ 主机密钥锚定（Plan 48）**：多台机器共用一份服务器清单——一台 VLAN 服务器常驻权威 vault，工作机 `sshmgr pair` 一条龙入网（UDP 发现 → SAS 批准 → 凭据下发）、agent 用本地只读缓存干活（只读 + 执行）；「仅缓存客户端可达」目标的首次信任走锚定转发 / 带外锚定。架构 / 配置 / 多实例 / runbook。 |
| [broker-host-agent.md](./broker-host-agent.md) | **在 broker（serve）主机上也跑 agent**：零距离 client 走桥（pair 入网 / 手工路径）+ 应急附录（stdio 直开 vault，不推荐）。 |
| [backup-restore.md](./backup-restore.md) | **备份与迁移（export / import）**：把整个 vault 导出成口令加密的便携文件（跨机、可恢复）——备份 / 迁移 / 灾难恢复；安全模型（KeePass 式）、限制、与复制 store.db 的对比。**定时加密备份（本地目录）+ NUC10 部署 runbook（Plan 49）**：`backup create` 加密模式、`backup.json` 三字段、计划任务安装与 A1–A8 验收表；与 Plan 13 NAS 明文备份两条路线并列、边界写清。 |
| [web-ui-single-machine.md](./web-ui-single-machine.md) | **单机 Web UI 教程**（浏览器表单操作，逐步附命令行等价命令）：初始化向导走查、页面参考、典型任务与排错。 |
| [web-ui-multi-machine.md](./web-ui-multi-machine.md) | **多台电脑共用的管理页面说明**：中心机与电脑两边每个页面的用途、`serve setup` 选项、对应命令、排错。 |
| [reference.md](./reference.md) | **详细参考**：全部 MCP 工具、命令行、安全模型、多机部署、环境变量的汇总。 |
| [agent-tools.md](./agent-tools.md) | **给 AI agent 的完整工具手册**：铁律、逐工具语义、错误对照、部署形态与吊销三路径、行为依据表。 |
| [compat-matrix.md](./compat-matrix.md) | **client↔serve 版本兼容矩阵**：已验证组合 / 破坏性变更 / 升级顺序铁律（含 Plan 42 批1 三步迁移 + v0.13.0 四项 breaking 面/迁移总册）。升级任何一端之前先看这篇。 |
| [backlog.md](./backlog.md) | **欠账清单（活跃面 = P2 四条 + 测试自助化 + 明确不做留痕；已销项条目归档在后）**：后续 plan 的取货架。2026-08-21 grilling 缺口分析排期的 P0/P1 已全数销项归档。 |
| [acceptance/](./acceptance/README.md) | **真机验收册**：发版后真机验收的正式手册（前置条件 + 步骤 + 取证要求 + 通过判据）。执行者分工、人工保留面（SAS 比对 / 观感 / 物理操作）、破坏性演练一次性靶子护栏见其总则（ADR 0003）。 |

---

## 三条心智主线（贯穿所有文档）

1. **Server**：一台被记录的目标机器，**自带它的凭据**（密码或私钥，外加可选的 sudo 密码）。
2. **Profile**：服务器的**分组**。把若干 server “grant” 到一个 profile 里。
3. **Project**：一个**绑定到某个 profile 的 token**。一个 agent 拿一个 project token → 只能看到 / 碰到**那个 profile 里的 server**。跨 profile 访问会被 broker 拒绝（这条已被对抗测试覆盖）。

一句话：**Server 是资产，Profile 是分组，Project 是给某个 agent 的“门禁卡”，卡只能开它绑定的那道门。**

> 注：本目录里的 `superpowers/`、`ssh-conformance/`、`eval/` 子目录是**内部文档**（设计 spec、实现计划、SSH 一致性测试、agent 评测记录），不属于使用教程，日常操作无需阅读。

---

## 需要帮忙？

- 命令记不全：每个子命令都支持 `--help`，例如 `sshmgr servers add --help`、`sshmgr projects --help`；不想记命令就运行 `sshmgr ui` 用浏览器页面操作。
- 报错“vault locked”：回到 [getting-started.md](./getting-started.md) 的“Step 1：解锁保险柜”一节。
- 机器重启后还要做什么吗？：**不用启动任何东西**——它不是 daemon，MCP 客户端（Claude Code / Cursor）会在你需要时自动 spawn 它。见 [getting-started.md](./getting-started.md) 的“重启 / 关机后”一节。
- agent 报“server is not in your profile”：说明你让它操作的 server 不在它 project 绑定的 profile 里，见 [agent-access.md](./agent-access.md) 的“隔离与排错”。
