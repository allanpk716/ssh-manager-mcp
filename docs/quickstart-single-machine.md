# 单机版新手教程

> 让 Claude Code、Codex、Cursor 这类 AI 工具帮你操作服务器，**又不用把密码和私钥交给它**。
> 不需要任何基础，跟着做一遍大约 10 分钟。

**喜欢看视频？** 6 分 24 秒，内容和这篇一样：

https://github.com/user-attachments/assets/7f6a1724-4293-452f-b663-9922d6ca3a99

看不清或打不开，可以[下载 1080p 版](https://github.com/allanpk716/ssh-manager-mcp/releases/download/v0.26.0/sshmgr-tutorial.mp4)（19 MB）。

## 它是怎么工作的

```text
AI 助手  ──「查一下磁盘」──▶  sshmgr（在你的电脑上）  ──登录并执行──▶  服务器
         ◀──── 结果 ─────    密码、私钥加密保存在这里
```

AI 只说要做什么，由 sshmgr 代为登录和执行，再把结果交回去。AI 从头到尾看不到密码。

## 开始之前，准备三样东西

1. 一台电脑：Windows、macOS、Linux 都可以。
2. 一台服务器的登录信息：地址、用户名，以及密码或私钥文件。
3. 一个你平时在用的 AI 工具：Claude Code、Codex、Cursor 或其他支持 MCP 的工具。

---

## 安装

### 1. 下载对应的压缩包

打开[发布页](https://github.com/allanpk716/ssh-manager-mcp/releases/latest)，往下找到文件列表：

| 你的电脑 | 选文件名里带这几个字的 |
|---|---|
| 大多数 Windows 电脑 | `windows_amd64.zip` |
| 苹果电脑，M 系列芯片 | `darwin_arm64.tar.gz` |
| 苹果电脑，英特尔芯片 | `darwin_amd64.tar.gz` |
| Linux，大多数电脑 | `linux_amd64.tar.gz` |

![发布页的文件列表](images/tutorial/01-release.png)

解压后，把里面的程序放到一个**固定的文件夹**，例如 Windows 的 `C:\Tools\sshmgr`、苹果电脑的 `~/sshmgr`。以后 AI 工具要从这里启动它，不要随便移动。

### 2. 启动

**Windows**

双击 `sshmgr.exe`。如果弹出蓝色的「Windows 已保护你的电脑」，先点「更多信息」，再点「仍要运行」。

会出现一个黑色窗口，浏览器随后自动打开。用管理页面的时候，黑色窗口要一直开着。

**苹果电脑**

打开「终端」，依次运行：

```bash
cd ~/sshmgr                                # 换成你放程序的文件夹
xattr -d com.apple.quarantine sshmgr       # 解除系统拦截，只需要做一次
./sshmgr ui
```

第二条提示 `No such xattr` 也没关系，说明本来就没有被拦截。

**Linux**

```bash
./sshmgr ui
```

> **为什么系统会拦截？** 程序没有购买微软和苹果的开发者签名，从网上下载的这类程序都会被提醒。想确认文件没被改过，可以用发布页里的 `checksums.txt` 核对校验值。

### 3. 第一次打开

选「只在这台电脑上用」，点「开始使用」。

![欢迎页](images/tutorial/02-welcome.png)

几秒钟就准备好了。留意页面上的**主密钥文件位置**：它是打开已保存密码的钥匙，丢了它，保存的服务器就打不开了。

![准备好了，显示主密钥文件位置](images/tutorial/03-ready.png)

---

## 三步用起来

### 第 1 步：添加服务器

填地址、用户名和密码，端口一般不用改。用私钥登录的，在「登录方式」里选「私钥文件」。想起个好记的名字，就展开「更多选项」填写。

![添加服务器](images/tutorial/04-add-server.png)

点「保存并测试连接」。**没连上也不要紧**，页面会告诉你原因，点「返回修改」改好再测一次，不会重复添加。

![连接失败时说明原因](images/tutorial/05-test-failed.png)

看到绿色的「已连上」就可以了，接着点「下一步：连接 AI 助手」。

![连接成功](images/tutorial/06-test-ok.png)

### 第 2 步：连接 AI 助手

选你在用的 AI 工具，勾选它能用哪些服务器，点「连接」。没有勾选的服务器，它完全用不了。

![选择 AI 工具和服务器](images/tutorial/07-connect-assistant.png)

- 显示「已检测到」的工具，保持勾选「帮我自动写好配置」，不用自己改任何文件。
- 没有自动写好的，页面会给出要粘贴的内容：Codex 是一条命令，Cursor 是一段配置，照着页面的步骤做就行。

> 这段内容里带着访问令牌，不要发给别人，也不要提交到代码仓库。

![连接完成](images/tutorial/08-connected.png)

### 第 3 步：让 AI 试一次

把 AI 工具**完全退出，再重新打开**，然后对它说：

> 列出我可以用的服务器

> 看看 web-1 的磁盘还剩多少

![AI 查到了服务器和磁盘空间](images/tutorial/09-chat.png)

能回答就成功了。管理页面这时可以关掉，AI 照样能用。

**再试一个实际的问题：**

> web-1 上的网站最近有没有报错？先别改，告诉我原因

它会自己翻日志、看服务状态，再告诉你问题在哪里。「先别改」这句话很有用：先看清楚原因，再决定要不要让它动手。

![AI 查出网站报错的原因](images/tutorial/10-chat-diagnose.png)

---

## 日常会用到的

| 我想…… | 去哪里 |
|---|---|
| 再加一台服务器 | 「服务器」→「添加服务器」，最后勾选哪些 AI 助手能用它 |
| 电脑上已有 `~/.ssh/config`，一次加入多台 | 「服务器」→「导入 SSH 配置」 |
| 不让 AI 再碰某台服务器 | 「AI 助手」→「更换可用服务器」，取消勾选并保存，马上生效 |
| 让某个 AI 暂时停下来 | 「AI 助手」→「暂停」，随时可以恢复 |
| 看 AI 执行过什么 | 「更多」→「操作记录」 |
| 备份 | 「更多」→「备份」，说明见 [backup-restore.md](./backup-restore.md) |
| 检查新版本 | 「更多」→「检查更新」 |

![AI 助手页面](images/tutorial/11-assistants.png)

「更多」里的其他功能**不设置也能正常用**。想让 AI 做某些事之前先问你、让程序用上密钥又不给 AI 看、查哪台装了什么软件，看[单机版高级教程](./advanced-single-machine.md)（图文 + 视频）。

## 三件要记住的事

1. **AI 看不到密码，但真的能在服务器上执行命令。** 重要的服务器可以先不勾选，或者给它一个权限比较小的账号。
2. **数据和主密钥都在这台电脑上。** 换电脑、重装系统之前先备份。能完全控制这台电脑的人也能打开它，细节见 [threat-model.md](./threat-model.md)。
3. **不要移动程序。** 如果移动了，到「AI 助手」点「重新生成配置」。

## 遇到问题

| 现象 | 怎么办 |
|---|---|
| 双击后系统不让运行 | 见上面「启动」一节 |
| 浏览器没有自动打开 | 把窗口里显示的网址完整复制到浏览器 |
| 网页打不开、提示网址失效 | 网址只能用一次，关掉程序重新启动 |
| AI 说没有这个工具 | 完全退出 AI 工具再打开；还不行就看程序是不是被移动过，是的话到「AI 助手」点「重新生成配置」 |
| AI 看不到某台服务器 | 「AI 助手」→「更换可用服务器」，勾上它 |
| 其他情况 | 在终端运行检查命令：Windows 是 `.\sshmgr.exe doctor`，苹果电脑和 Linux 是 `./sshmgr doctor`。它会逐项检查 |

---

## 更喜欢命令行

```bash
sshmgr init --role standalone
sshmgr servers add --name web-1 --host 203.0.113.10 --user root --password '…'   # 或 --key ~/.ssh/id_ed25519
sshmgr profiles add my-servers && sshmgr profiles grant my-servers web-1
sshmgr projects add my-agent --profile my-servers    # 打印一次性令牌和配置片段
```

全部命令与选项见 [getting-started.md](./getting-started.md)；界面的完整说明见 [web-ui-single-machine.md](./web-ui-single-machine.md)；多台电脑共用见 [quickstart-multi-machine.md](./quickstart-multi-machine.md)。
