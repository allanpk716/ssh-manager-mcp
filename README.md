# ssh-manager-mcp

**让 Claude Code、Codex、Cursor 帮你操作服务器，但不用把密码和私钥交给它。**

你说一句「看看 web-1 的磁盘还剩多少」，AI 就能登录服务器去查，再告诉你结果。密码和私钥加密保存在你自己的电脑上，由本项目的程序 `sshmgr` 代为登录，AI 从头到尾看不到。

```mermaid
flowchart LR
  A["AI 助手<br/>只说要做什么"] -->|"查一下磁盘"| B["sshmgr（在你的电脑上）<br/>加密保存密码和私钥"]
  B -->|"登录并执行"| C["你的服务器"]
  C -->|"结果"| B
  B -->|"结果"| A
```

- **能做什么**：执行命令、查日志、排查故障、上传下载文件、部署程序、转发端口。
- **你来控制**：每个 AI 助手能用哪些服务器由你勾选，随时可以取消；它执行过什么都有记录。
- **很轻**：只有一个程序文件，支持 Windows、macOS、Linux，不需要管理员权限，也不需要大模型的 API key。

> **如果你是 AI agent**：来安装的，读 [docs/agent-install.md](docs/agent-install.md) 并照做；已经能看到 `list_servers` 工具、要操作服务器的，读 [docs/agent-quickstart.md](docs/agent-quickstart.md)。不用先读其他文档。

## 视频教程

只有一台电脑，看这个。6 分 24 秒，从下载、启动到让 AI 真正查一次服务器：

https://github.com/user-attachments/assets/7f6a1724-4293-452f-b663-9922d6ca3a99

看不清或打不开，可以[下载 1080p 版](https://github.com/allanpk716/ssh-manager-mcp/releases/download/v0.26.0/sshmgr-tutorial.mp4)（19 MB）。喜欢看图文，看[单机版新手教程](docs/quickstart-single-machine.md)，内容一样。

## 几台电脑一起用

有好几台电脑？选一台当**中心机**保存服务器清单和密码，其他电脑经你批准后加入，上面的 AI 就能直接用，不用每台都添加一遍：

```bash
sudo ./sshmgr serve setup     # 在中心机上运行一次，其余都在网页里点
```

照着[多台电脑共用新手教程](docs/quickstart-multi-machine.md)做，大约 15 分钟。也可以看视频，6 分 18 秒：

https://github.com/user-attachments/assets/080730b9-ffdd-4b04-a5dc-a71f4e05d2b7

看不清或打不开，可以[下载 1080p 版](https://github.com/allanpk716/ssh-manager-mcp/releases/download/v0.27.0/sshmgr-server-tutorial.mp4)（17 MB）。只有一台电脑，继续往下看。

## 安装

先准备好一台服务器的登录信息：地址、用户名，以及密码或私钥文件。然后二选一。

### 方法一：自己装

1. 打开[发布页](https://github.com/allanpk716/ssh-manager-mcp/releases/latest)，下载对应的压缩包，解压到一个**固定的文件夹**，以后不要移动：

   | 你的电脑 | 选文件名里带这几个字的 |
   |---|---|
   | 大多数 Windows 电脑 | `windows_amd64.zip` |
   | 苹果电脑，M 系列芯片 | `darwin_arm64.tar.gz` |
   | 苹果电脑，英特尔芯片 | `darwin_amd64.tar.gz` |
   | Linux，大多数电脑 | `linux_amd64.tar.gz` |

2. 启动，浏览器会自动打开管理页面：
   - **Windows**：双击 `sshmgr.exe`。弹出「Windows 已保护你的电脑」时，点「更多信息」→「仍要运行」。
   - **苹果电脑**：在终端进入那个文件夹，先运行 `xattr -d com.apple.quarantine sshmgr` 解除系统拦截，再运行 `./sshmgr ui`。
   - **Linux**：在终端进入那个文件夹，运行 `./sshmgr ui`。

### 方法二：让 AI 帮你装

把这段话发给你手上能执行命令的 AI 工具（Claude Code、Codex、Cursor 等）：

```text
请在这台电脑上安装 sshmgr，让你以后能帮我操作服务器。
先完整阅读 https://raw.githubusercontent.com/allanpk716/ssh-manager-mcp/master/docs/agent-install.md
然后按里面的步骤执行，每一步检查通过了再做下一步。

能自己做的直接做。需要我在浏览器页面里操作时停下来，告诉我具体点哪里。
不要让我把服务器密码或私钥发给你。
```

它负责下载、校验和启动；填密码、选择 AI 能用哪些服务器，由你在页面里完成。

## 三步用起来

在打开的页面里选「只在这台电脑上用」，然后：

1. **添加服务器**：填地址、用户名和密码（或选私钥文件），点「保存并测试连接」。
2. **连接 AI 助手**：选你在用的 AI 工具，勾选它能用哪些服务器，点「连接」。
3. **试一次**：把 AI 工具完全退出再重新打开，对它说：

   > 列出我可以用的服务器

   > 看看 web-1 的磁盘还剩多少

   > web-1 上的网站最近有没有报错？先别改，告诉我原因

![AI 列出服务器并查到磁盘空间](docs/images/tutorial/09-chat.png)

能回答就成功了。管理页面可以关掉，AI 照样能用。中间哪一步没成功，看[新手教程的「遇到问题」](docs/quickstart-single-machine.md#遇到问题)。

## 高级功能

装好、用顺了以后再看。每个功能解决一个具体问题，不设置也不影响使用：

| 你遇到的问题 | 用这个功能 |
|---|---|
| 怕 AI 误操作，想让它先问你 | 危险命令保护 |
| 程序要用密钥，又不想让 AI 看到 | 密码与密钥 |
| 服务器要用网络硬盘里的文件 | 共享存储 |
| 记不住哪台服务器装了什么 | 软件清单 |
| 几台电脑要给不同的权限 | 权限分组 |
| 怕电脑坏了、东西丢了 | 备份 |

**只有一台电脑**，看[单机版高级教程](docs/advanced-single-machine.md)，或者看视频，5 分 8 秒：

https://github.com/user-attachments/assets/437f7b97-f650-40c5-941e-ff950abbb32a

**几台电脑共用中心机**，看[多台电脑共用高级教程](docs/advanced-multi-machine.md)，或者看视频，4 分 34 秒：

https://github.com/user-attachments/assets/6975b073-422d-40c1-b955-8babb0302bea

看不清或打不开，可以下载 1080p 版：[单机版](https://github.com/allanpk716/ssh-manager-mcp/releases/download/v0.28.0/sshmgr-advanced-tutorial.mp4)（16 MB）、[多台电脑共用版](https://github.com/allanpk716/ssh-manager-mcp/releases/download/v0.28.0/sshmgr-advanced-server-tutorial.mp4)（15 MB）。

## 使用前要知道的三件事

1. **AI 看不到密码，但真的能在服务器上执行命令。** 重要的服务器可以先不勾选，或者给它一个权限比较小的账号。
2. **备份主密钥文件。** 第一次打开时页面会显示它的位置。丢了它，保存的服务器信息就打不开了。
3. **能完全控制这台电脑的人，也能打开这些数据。** 只在你信任的电脑上使用，细节见[安全说明](docs/threat-model.md)。

## 更多文档

| 想做什么 | 看这里 |
|---|---|
| 看 AI 还能帮你做哪些事 | [应用场景](docs/scenarios.md) |
| 了解管理页面的每个功能 | [管理页面说明](docs/web-ui-single-machine.md) |
| 备份，或者搬到另一台电脑 | [备份与恢复](docs/backup-restore.md) |
| 用命令行操作 | [命令行教程](docs/getting-started.md) |
| 几台电脑共用一份服务器清单 | [多台电脑共用新手教程](docs/quickstart-multi-machine.md)、[管理页面说明](docs/web-ui-multi-machine.md) |
| 让 AI agent 学会正确使用 | [给 agent 的使用教程](docs/agent-quickstart.md)、[完整工具手册](docs/agent-tools.md) |
| 查全部工具、命令、安全模型、环境变量 | [详细参考](docs/reference.md) |
| 浏览所有文档 | [文档目录](docs/README.md) |
